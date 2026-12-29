package authoidc_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lesomnus/xli/cfg/ref"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/auth/authoidc"
	"github.com/lesomnus/payday/auth/authoidc/oidctest"
	"github.com/lesomnus/payday/auth/authsession"
)

const (
	pageClient = "widget"
	pageSecret = "widget's secret"
)

func secretRef(t *testing.T, v string) ref.String {
	var s ref.String
	require.NoError(t, s.UnmarshalText([]byte(v)))
	return s
}

// logs is what a page said, kept to be searched for what it must not say.
type logs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// app is an app with a page's sign-in on it, the issuer it signs in
// through, and what it said.
type app struct {
	t        *testing.T
	is       *oidctest.Issuer
	srv      *httptest.Server
	page     *authoidc.Page
	sessions *authsession.Sessions
	store    *authsession.MemStore
	logs     *logs
}

func newApp(t *testing.T, c authoidc.PageConfig, opts ...authoidc.PageOption) *app {
	t.Helper()
	a := &app{t: t, is: oidctest.New(t), store: authsession.NewMemStore(), logs: &logs{}}
	a.is.SignInAs("alice")

	mux := http.NewServeMux()
	a.srv = httptest.NewServer(mux)
	t.Cleanup(a.srv.Close)

	c.Issuer = a.is.URL
	c.ClientId = pageClient
	if c.ClientSecret.IsZero() {
		c.ClientSecret = secretRef(t, pageSecret)
	}
	c.Origin = a.srv.URL

	// Over plain HTTP on loopback, which is what httptest serves; the
	// cookies' names and attributes over HTTPS are TestThePagesCookies'.
	a.sessions = authsession.New(a.store, authsession.Insecure())
	opts = append([]authoidc.PageOption{authoidc.WithPageLogger(slog.New(slog.NewTextHandler(a.logs, nil)))}, opts...)
	p, err := authoidc.NewPage(c, a.sessions, opts...)
	require.NoError(t, err)
	a.page = p
	p.Mount(mux)

	path := c.Path
	if path == "" {
		path = "/oidc"
	}
	a.is.Register(oidctest.Client{
		Id: pageClient, Secret: pageSecret,
		Redirects:  []string{a.srv.URL + path + "/callback"},
		PostLogout: []string{a.srv.URL + "/"},
	})
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		v, err := a.sessions.Read(r.Context(), a.sessions.KeyOf(r.Header.Values("Cookie")))
		if err != nil {
			_, _ = io.WriteString(w, "nobody at "+r.URL.RequestURI())
			return
		}
		_, _ = io.WriteString(w, v.Id+" at "+r.URL.RequestURI())
	})
	return a
}

func defaultApp(t *testing.T) *app { return newApp(t, authoidc.PageConfig{}) }

// browser is a browser: a jar, following redirects.
func (a *app) browser() *http.Client {
	jar, err := cookiejar.New(nil)
	require.NoError(a.t, err)
	return &http.Client{Jar: jar}
}

// get follows an address to the end and answers where it ended and what it
// said there.
func (a *app) get(c *http.Client, to string) (int, string, *url.URL) {
	res, err := c.Get(to)
	require.NoError(a.t, err)
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	require.NoError(a.t, err)
	return res.StatusCode, strings.TrimSpace(string(b)), res.Request.URL
}

func (a *app) signIn(c *http.Client, next string) (int, string) {
	status, body, _ := a.get(c, a.srv.URL+"/oidc/login?next="+url.QueryEscape(next))
	return status, body
}

// stopped is a browser that stops at the first redirect, for a step taken by
// hand.
func stopped(jar http.CookieJar) *http.Client {
	return &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// begin starts a sign-in and answers the authorization request it was sent
// to the issuer with, without going.
func (a *app) begin(c *http.Client) url.Values {
	res, err := stopped(c.Jar).Get(a.srv.URL + "/oidc/login")
	require.NoError(a.t, err)
	res.Body.Close()
	require.Equal(a.t, http.StatusFound, res.StatusCode)
	u, err := url.Parse(res.Header.Get("Location"))
	require.NoError(a.t, err)
	return u.Query()
}

// codeFor asks the issuer for the code an authorization request would bring
// back, without the browser.
func (a *app) codeFor(asked url.Values) url.Values {
	res, err := stopped(nil).Get(a.is.URL + "/authorize?" + asked.Encode())
	require.NoError(a.t, err)
	res.Body.Close()
	u, err := url.Parse(res.Header.Get("Location"))
	require.NoError(a.t, err)
	return u.Query()
}

func (a *app) callback(c *http.Client, q url.Values) int {
	status, _, _ := a.get(c, a.srv.URL+"/oidc/callback?"+q.Encode())
	return status
}

func (a *app) held(t *testing.T) []authsession.Session {
	var out []authsession.Session
	_ = a.store.DelBy(context.Background(), func(v authsession.Session) bool {
		out = append(out, v)
		return false
	})
	return out
}

// clean is that nothing a sign-in carries was said: no JWT, no secret, no
// code, no verifier.
func (a *app) clean(t *testing.T) {
	t.Helper()
	said := a.logs.String()
	require.NotContains(t, said, "eyJ", "a token in the log")
	require.NotContains(t, said, pageSecret)
	for _, r := range a.is.TokenRequests() {
		for _, k := range []string{"code", "code_verifier", "refresh_token"} {
			if v := r.Form.Get(k); v != "" {
				require.NotContains(t, said, v, k+" in the log")
			}
		}
	}
}

func TestAPageSignsInThroughTheIssuer(t *testing.T) {
	x := require.New(t)
	at := time.Now().Add(-time.Hour).Truncate(time.Second)
	a := defaultApp(t)
	a.is.SignedInAt(at)
	c := a.browser()

	status, body := a.signIn(c, "/after?x=1")
	x.Equal(http.StatusOK, status)
	x.Equal("alice at /after?x=1", body)

	held := a.held(t)
	x.Len(held, 1)
	x.Equal("alice", held[0].Id)
	x.True(at.Equal(held[0].DateAuthenticated), "auth_time is when somebody signed in")
	x.NotEmpty(held[0].Held[authoidc.HeldIdToken], "kept for the sign-out's hint")

	asked := a.is.Authorizations()
	x.Len(asked, 1)
	x.Equal("S256", asked[0].Get("code_challenge_method"))
	x.NotEmpty(asked[0].Get("nonce"))
	x.NotEmpty(asked[0].Get("state"))
	x.Equal(a.page.Redirect(), asked[0].Get("redirect_uri"))
	x.False(asked[0].Has("max_age"))

	reqs := a.is.TokenRequests()
	x.Len(reqs, 1)
	x.Equal(pageClient, reqs[0].Basic, "the secret in the header")
	x.False(reqs[0].Form.Has("client_secret"))

	// The flow's cookie is gone; the session's is what is left.
	u, _ := url.Parse(a.srv.URL)
	names := []string{}
	for _, ck := range c.Jar.Cookies(u) {
		names = append(names, ck.Name)
	}
	x.Equal([]string{authsession.InsecureCookie}, names)
	a.clean(t)
}

// Every way a callback can be not this browser's own is one answer, and none
// of them is a session.
func TestACallbackIsThisBrowsersOwn(t *testing.T) {
	t.Run("a callback carried to another browser finds no flow there", func(t *testing.T) {
		// Somebody begins a sign-in, has the issuer answer it, and sends the
		// callback to somebody else: login CSRF, which would sign the second
		// person in as the first.
		x := require.New(t)
		a := defaultApp(t)
		q := a.codeFor(a.begin(a.browser()))
		victim := a.browser()
		x.Equal(http.StatusBadRequest, a.callback(victim, q))
		x.Empty(a.held(t))
		a.clean(t)
	})
	t.Run("another state", func(t *testing.T) {
		x := require.New(t)
		a := defaultApp(t)
		c := a.browser()
		q := a.codeFor(a.begin(c))
		q.Set("state", "another")
		x.Equal(http.StatusBadRequest, a.callback(c, q))
		x.Empty(a.held(t))
	})
	t.Run("no state", func(t *testing.T) {
		x := require.New(t)
		a := defaultApp(t)
		c := a.browser()
		q := a.codeFor(a.begin(c))
		q.Del("state")
		x.Equal(http.StatusBadRequest, a.callback(c, q))
		x.Empty(a.held(t))
	})
	t.Run("the response names another issuer", func(t *testing.T) {
		x := require.New(t)
		a := defaultApp(t)
		c := a.browser()
		q := a.codeFor(a.begin(c))
		q.Set("iss", "https://elsewhere.test")
		x.Equal(http.StatusBadRequest, a.callback(c, q))
		x.Empty(a.held(t))
	})
	t.Run("the response does not name the issuer, which says it always does", func(t *testing.T) {
		x := require.New(t)
		a := defaultApp(t)
		a.is.Fault(oidctest.NoIss)
		c := a.browser()
		q := a.codeFor(a.begin(c))
		x.False(q.Has("iss"))
		x.Equal(http.StatusBadRequest, a.callback(c, q))
		x.Empty(a.held(t))
		x.Empty(a.is.TokenRequests(), "its code is not redeemed")
	})
	t.Run("but may not name it, from an issuer that never said it would", func(t *testing.T) {
		x := require.New(t)
		a := defaultApp(t)
		a.is.Fault(oidctest.NoIss)
		a.is.AnnounceIss(false)
		c := a.browser()
		q := a.codeFor(a.begin(c))
		x.False(q.Has("iss"))
		x.Equal(http.StatusOK, a.callback(c, q))
		x.Len(a.held(t), 1)
	})
	t.Run("a flow is finished once", func(t *testing.T) {
		x := require.New(t)
		a := defaultApp(t)
		c := a.browser()
		q := a.codeFor(a.begin(c))
		u, _ := url.Parse(a.srv.URL)
		flowCookie := c.Jar.Cookies(u)
		x.Equal(http.StatusOK, a.callback(c, q))
		x.Len(a.held(t), 1)

		// The same callback again, with the flow's cookie put back.
		replay := a.browser()
		replay.Jar.SetCookies(u, flowCookie)
		x.Equal(http.StatusBadRequest, a.callback(replay, q))
		x.Len(a.held(t), 1)
		a.clean(t)
	})
	t.Run("a flow runs out", func(t *testing.T) {
		x := require.New(t)
		a := defaultApp(t)
		// Tokens that outlive the flow, so that the flow is what ran out.
		a.is.Lifetime(time.Hour)
		c := a.browser()
		q := a.codeFor(a.begin(c))
		authoidc.PageClock(a.page, func() time.Time { return time.Now().Add(authoidc.PageFlowLifetime + time.Second) })
		x.Equal(http.StatusBadRequest, a.callback(c, q))
		x.Empty(a.held(t))
	})
	t.Run("two flow cookies are none", func(t *testing.T) {
		// One this browser's, and one somebody set beside it for the whole
		// domain -- a flow of their own, whose callback they send along:
		// which the browser sends first is the browser's to say, and taking
		// either is signing somebody in as whoever planted the other.
		x := require.New(t)
		a := defaultApp(t)
		u, _ := url.Parse(a.srv.URL)
		victim := a.browser()
		a.begin(victim)
		mine := victim.Jar.Cookies(u)[0]
		mallory := a.browser()
		q := a.codeFor(a.begin(mallory))
		planted := mallory.Jar.Cookies(u)[0]
		req, err := http.NewRequest(http.MethodGet, a.srv.URL+"/oidc/callback?"+q.Encode(), nil)
		x.NoError(err)
		req.Header.Set("Cookie", mine.Name+"="+mine.Value+"; "+planted.Name+"="+planted.Value)
		res, err := http.DefaultClient.Do(req)
		x.NoError(err)
		res.Body.Close()
		x.Equal(http.StatusBadRequest, res.StatusCode)
		x.Empty(a.held(t))
	})
	t.Run("a flow cookie this page did not seal", func(t *testing.T) {
		x := require.New(t)
		a := defaultApp(t)
		c := a.browser()
		q := a.codeFor(a.begin(c))
		u, _ := url.Parse(a.srv.URL)
		cs := c.Jar.Cookies(u)
		// One character in the middle of the ciphertext changed: the last
		// ones may carry bits the decoding drops.
		v := []byte(cs[0].Value)
		if v[len(v)/2] == 'A' {
			v[len(v)/2] = 'B'
		} else {
			v[len(v)/2] = 'A'
		}
		cs[0].Value = string(v)
		c.Jar.SetCookies(u, cs)
		x.Equal(http.StatusBadRequest, a.callback(c, q))
		x.Empty(a.held(t))
	})
}

// Each thing an issuer can send that a relying party must refuse is refused.
func TestAnIdTokenIsHeldToEveryCheck(t *testing.T) {
	for name, f := range map[string]oidctest.Fault{
		"WrongNonce":       oidctest.WrongNonce,
		"WrongAudience":    oidctest.WrongAudience,
		"WrongIssuer":      oidctest.WrongIssuer,
		"WrongParty":       oidctest.WrongParty,
		"SeveralAudiences": oidctest.SeveralAudiences,
		"Expired":          oidctest.Expired,
		"WrongAccessHash":  oidctest.WrongAccessHash,
		"NoIdToken":        oidctest.NoIdToken,
		"UnknownKey":       oidctest.UnknownKey,
		"Deny":             oidctest.Deny,
	} {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)
			a := defaultApp(t)
			a.is.Fault(f)
			status, _ := a.signIn(a.browser(), "/")
			x.Equal(http.StatusBadRequest, status)
			x.Empty(a.held(t))
			a.clean(t)
		})
	}
}

func TestAnIdTokenThatNamesNobodyIsRefused(t *testing.T) {
	x := require.New(t)
	// A session func of the app's own, which would make somebody of anything.
	a := newApp(t, authoidc.PageConfig{}, authoidc.WithPageSession(func(context.Context, authoidc.PageSignedIn) (authsession.Session, error) {
		return authsession.Session{Id: "anybody"}, nil
	}))
	a.is.SignInAs("")
	status, _ := a.signIn(a.browser(), "/")
	x.Equal(http.StatusBadRequest, status)
	x.Empty(a.held(t))
}

func TestMaxAgeAsksForARecentSignInAndHoldsTheTokenToIt(t *testing.T) {
	x := require.New(t)
	a := newApp(t, authoidc.PageConfig{MaxAge: time.Hour})

	a.is.SignedInAt(time.Now().Add(-2 * time.Hour))
	status, _ := a.signIn(a.browser(), "/")
	x.Equal(http.StatusBadRequest, status, "an issuer that ignored max_age")
	x.Equal("3600", a.is.Authorizations()[0].Get("max_age"))
	x.Empty(a.held(t))

	a.is.SignedInAt(time.Time{})
	status, _ = a.signIn(a.browser(), "/")
	x.Equal(http.StatusOK, status)
}

func TestASignInLandsOnThisOriginOnly(t *testing.T) {
	for _, v := range []struct{ next, want string }{
		{"/after", "/after"},
		{"/after?x=1&y=2", "/after?x=1&y=2"},
		{"/a b", "/a%20b"},
		{"", "/"},
		{"after", "/"},
		{"https://elsewhere.test/", "/"},
		{"//elsewhere.test/", "/"},
		{"/\\elsewhere.test/", "/"},
		{"\\\\elsewhere.test/", "/"},
		{"/\t/elsewhere.test/", "/"},
		{"javascript:alert(1)", "/"},
		{"http:/elsewhere.test", "/"},
		{"/%2F/elsewhere.test", "/%2F/elsewhere.test"},
	} {
		require.Equal(t, v.want, authoidc.ReturnPath(v.next), v.next)
	}

	x := require.New(t)
	a := defaultApp(t)
	_, body := a.signIn(a.browser(), "//elsewhere.test/")
	x.Equal("alice at /", body)
}

func TestThePageChecksTheSealedReturnAddressBeforeRedirecting(t *testing.T) {
	x := require.New(t)
	a := defaultApp(t)
	normal := "/reports?filter=" + strings.Repeat("a", 1800)
	status, body := a.signIn(a.browser(), normal)
	x.Equal(http.StatusOK, status)
	x.Equal("alice at "+normal, body)

	// Report filters can expand during JSON and base64 encoding. A
	// limit on next alone would miss the shorter of these two addresses.
	for _, path := range []string{
		"/reports?filter=" + strings.Repeat("a", 3000),
		"/reports?a=" + strings.Repeat("x&", 550),
	} {
		resp, err := stopped(nil).Get(a.srv.URL + "/oidc/login?next=" + url.QueryEscape(path))
		x.NoError(err)
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		x.NoError(err)
		x.Equal(http.StatusRequestURITooLong, resp.StatusCode)
		x.Empty(resp.Header.Values("Set-Cookie"))
		x.Empty(resp.Header.Get("Location"))
		x.Equal("no-store", resp.Header.Get("Cache-Control"))
		x.Contains(string(b), "shorter")
		x.NotContains(string(b), "/reports")
		x.NotContains(a.logs.String(), "/reports")
	}
}

func TestThePagesCookies(t *testing.T) {
	x := require.New(t)
	sessions := authsession.New(authsession.NewMemStore())
	is := oidctest.New(t)
	p, err := authoidc.NewPage(authoidc.PageConfig{
		Issuer: is.URL, ClientId: pageClient, ClientSecret: secretRef(t, pageSecret),
		Origin: "https://widget.example.test",
	}, sessions)
	x.NoError(err)
	mux := http.NewServeMux()
	p.Mount(mux)

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://widget.example.test/oidc/login", nil))
	x.Equal(http.StatusFound, w.Code)
	cs := w.Result().Cookies()
	x.Len(cs, 1)
	c := cs[0]
	x.Equal(authoidc.PageCookie, c.Name)
	x.True(strings.HasPrefix(c.Name, "__Host-"))
	x.Equal("/", c.Path)
	x.Empty(c.Domain)
	x.True(c.Secure)
	x.True(c.HttpOnly)
	x.Equal(http.SameSiteLaxMode, c.SameSite)
	x.Equal("no-store", w.Header().Get("Cache-Control"))
	x.Equal("https://widget.example.test/oidc/callback", p.Redirect())
}

func TestSigningOutEndsTheSessionHereAndThenAtTheIssuer(t *testing.T) {
	x := require.New(t)
	a := defaultApp(t)
	c := a.browser()
	_, _ = a.signIn(c, "/")
	held := a.held(t)
	x.Len(held, 1)
	hint := held[0].Held[authoidc.HeldIdToken]

	post := func(c *http.Client, origin string) *http.Response {
		req, err := http.NewRequest(http.MethodPost, a.srv.URL+"/oidc/logout", nil)
		x.NoError(err)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		res, err := c.Do(req)
		x.NoError(err)
		res.Body.Close()
		return res
	}

	t.Run("not from another site", func(t *testing.T) {
		res := post(c, "https://elsewhere.test")
		require.Equal(t, http.StatusForbidden, res.StatusCode)
		require.Len(t, a.held(t), 1)
	})
	t.Run("not from a request that does not say where it came from", func(t *testing.T) {
		res := post(c, "")
		require.Equal(t, http.StatusForbidden, res.StatusCode)
		require.Len(t, a.held(t), 1)
	})
	t.Run("not by GET", func(t *testing.T) {
		// The app's own page answers it, which is all a GET reaches.
		_, body, _ := a.get(c, a.srv.URL+"/oidc/logout")
		require.Equal(t, "alice at /oidc/logout", body)
		require.Len(t, a.held(t), 1)
	})
	t.Run("from this app's own page, said by Sec-Fetch-Site", func(t *testing.T) {
		other := a.browser()
		_, _ = a.signIn(other, "/")
		require.Len(t, a.held(t), 2)
		req, err := http.NewRequest(http.MethodPost, a.srv.URL+"/oidc/logout", nil)
		require.NoError(t, err)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		res, err := stopped(other.Jar).Do(req)
		require.NoError(t, err)
		res.Body.Close()
		require.Equal(t, http.StatusSeeOther, res.StatusCode)
		require.Len(t, a.held(t), 1)
	})
	t.Run("from this app's own page", func(t *testing.T) {
		res := post(c, a.srv.URL)
		require.Equal(t, http.StatusOK, res.StatusCode)
		require.Equal(t, a.srv.URL+"/", res.Request.URL.String(), "back from the issuer")
		require.Empty(t, a.held(t))

		ended := a.is.Logouts()
		require.Len(t, ended, 1, "the other went no further than this app")
		last := ended[0]
		require.Equal(t, hint, last.Get("id_token_hint"))
		require.Equal(t, a.srv.URL+"/", last.Get("post_logout_redirect_uri"))
		require.Equal(t, pageClient, last.Get("client_id"))
	})
	a.clean(t)
}

func TestASignInEndsTheSessionTheBrowserHeldBefore(t *testing.T) {
	x := require.New(t)
	a := defaultApp(t)
	c := a.browser()
	_, _ = a.signIn(c, "/")
	before := a.held(t)
	x.Len(before, 1)

	a.is.SignInAs("bob")
	_, body := a.signIn(c, "/")
	x.Equal("bob at /", body)
	after := a.held(t)
	x.Len(after, 1)
	x.NotEqual(before[0].Key, after[0].Key)
}

func TestTheAppDecidesWhoItServes(t *testing.T) {
	x := require.New(t)
	a := newApp(t, authoidc.PageConfig{}, authoidc.WithPageSession(func(_ context.Context, s authoidc.PageSignedIn) (authsession.Session, error) {
		if s.IdToken.Subject != "alice" {
			return authsession.Session{}, errors.New("not one of ours")
		}
		return authsession.Session{Id: "holder-of-alice", TenantId: "tenant"}, nil
	}))
	_, body := a.signIn(a.browser(), "/")
	x.Equal("holder-of-alice at /", body)

	a.is.SignInAs("mallory")
	status, _ := a.signIn(a.browser(), "/")
	x.Equal(http.StatusForbidden, status)
	x.Len(a.held(t), 1)
}

func TestAnAppAddsParametersButNotTheOnesASignInIsHeldBy(t *testing.T) {
	x := require.New(t)
	a := newApp(t, authoidc.PageConfig{}, authoidc.WithAuthParams(func(r *http.Request) (url.Values, error) {
		v := url.Values{}
		if w := r.URL.Query().Get("with"); w != "" {
			v.Set("connection", w)
		}
		if r.URL.Query().Has("sneak") {
			v.Set("state", "chosen")
		}
		if r.URL.Query().Has("twice") {
			v["login_hint"] = []string{"alice", "mallory"}
		}
		return v, nil
	}))
	status, _, _ := a.get(a.browser(), a.srv.URL+"/oidc/login?with=google")
	x.Equal(http.StatusOK, status)
	x.Equal("google", a.is.Authorizations()[0].Get("connection"))

	status, _, _ = a.get(a.browser(), a.srv.URL+"/oidc/login?sneak")
	x.Equal(http.StatusBadRequest, status)
	x.Len(a.is.Authorizations(), 1)

	// Neither the first nor the last of two: an issuer reads them as it
	// pleases.
	status, _, _ = a.get(a.browser(), a.srv.URL+"/oidc/login?twice")
	x.Equal(http.StatusBadRequest, status)
	x.Len(a.is.Authorizations(), 1)
}

func TestAKeyTheIssuerRotatedIsFollowed(t *testing.T) {
	x := require.New(t)
	a := defaultApp(t)
	status, _ := a.signIn(a.browser(), "/")
	x.Equal(http.StatusOK, status)
	a.is.Rotate()
	status, _ = a.signIn(a.browser(), "/")
	x.Equal(http.StatusOK, status)
	x.Len(a.held(t), 2)
}

func TestAPageIsConfiguredToBeSafe(t *testing.T) {
	is := oidctest.New(t)
	sessions := authsession.New(authsession.NewMemStore())
	good := func() authoidc.PageConfig {
		return authoidc.PageConfig{Issuer: is.URL, ClientId: pageClient, ClientSecret: secretRef(t, pageSecret), Origin: "https://widget.example.test"}
	}
	_, err := authoidc.NewPage(good(), sessions)
	require.NoError(t, err)

	for name, bend := range map[string]func(*authoidc.PageConfig){
		"an issuer over HTTP":           func(c *authoidc.PageConfig) { c.Issuer = "http://sso.example.test" },
		"no client":                     func(c *authoidc.PageConfig) { c.ClientId = "" },
		"no secret":                     func(c *authoidc.PageConfig) { c.ClientSecret = ref.String{} },
		"an origin over HTTP":           func(c *authoidc.PageConfig) { c.Origin = "http://widget.example.test" },
		"an origin with a path":         func(c *authoidc.PageConfig) { c.Origin = "https://widget.example.test/app" },
		"a post-logout on another site": func(c *authoidc.PageConfig) { c.PostLogout = "//elsewhere.test/" },
		"a negative max_age":            func(c *authoidc.PageConfig) { c.MaxAge = -time.Second },
	} {
		c := good()
		bend(&c)
		_, err := authoidc.NewPage(c, sessions)
		require.Error(t, err, name)
	}
	_, err = authoidc.NewPage(good(), nil)
	require.Error(t, err, "no sessions")
}

// What the issuer answers is read only as far as an answer goes, only from
// where discovery said, and only over HTTPS.
func TestTheIssuerIsCalledWithinBounds(t *testing.T) {
	t.Run("an endpoint published over HTTP is not called", func(t *testing.T) {
		x := require.New(t)
		a := defaultApp(t)
		a.is.Intercept(func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/.well-known/openid-configuration" {
				return false
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"issuer":"`+a.is.URL+`","authorization_endpoint":"`+a.is.URL+`/authorize",`+
				`"token_endpoint":"http://sso.example.test/token","jwks_uri":"`+a.is.URL+`/keys"}`)
			return true
		})
		status, _ := a.signIn(a.browser(), "/")
		x.Equal(http.StatusBadGateway, status)
		x.Empty(a.is.TokenRequests())
	})
	t.Run("an authorization endpoint published over HTTP is not sent to", func(t *testing.T) {
		x := require.New(t)
		a := defaultApp(t)
		a.is.Intercept(func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/.well-known/openid-configuration" {
				return false
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"issuer":"`+a.is.URL+`","authorization_endpoint":"http://sso.example.test/authorize",`+
				`"token_endpoint":"`+a.is.URL+`/token","jwks_uri":"`+a.is.URL+`/keys"}`)
			return true
		})
		res, err := stopped(nil).Get(a.srv.URL + "/oidc/login")
		x.NoError(err)
		res.Body.Close()
		x.Equal(http.StatusBadGateway, res.StatusCode)
	})
	t.Run("nothing is sent to an address over HTTP that is not loopback", func(t *testing.T) {
		// Refused before a connection is made: there is nothing listening at
		// this address, and the error says why it was not asked.
		_, err := authoidc.IssuerClient(nil).Get("http://sso.example.test/")
		require.ErrorIs(t, err, authoidc.ErrInsecureIssuer)
		_, err = authoidc.IssuerClient(nil).Get("http://[::1]:1/")
		require.NotErrorIs(t, err, authoidc.ErrInsecureIssuer)
	})
	t.Run("an answer too large is not read", func(t *testing.T) {
		x := require.New(t)
		a := defaultApp(t)
		a.is.Intercept(func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/.well-known/openid-configuration" {
				return false
			}
			// A good document, and then more than an answer could be.
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"issuer":"`+a.is.URL+`","authorization_endpoint":"`+a.is.URL+`/authorize",`+
				`"token_endpoint":"`+a.is.URL+`/token","jwks_uri":"`+a.is.URL+`/keys"}`)
			_, _ = w.Write(bytes.Repeat([]byte(" "), authoidc.IssuerLimit))
			return true
		})
		status, _ := a.signIn(a.browser(), "/")
		x.Equal(http.StatusBadGateway, status)
	})
	t.Run("a redirect is not followed", func(t *testing.T) {
		x := require.New(t)
		a := defaultApp(t)
		var followed bool
		a.is.Intercept(func(w http.ResponseWriter, r *http.Request) bool {
			switch r.URL.Path {
			case "/token":
				http.Redirect(w, r, a.is.URL+"/elsewhere", http.StatusTemporaryRedirect)
				return true
			case "/elsewhere":
				followed = true
				return true
			}
			return false
		})
		status, _ := a.signIn(a.browser(), "/")
		x.Equal(http.StatusBadRequest, status)
		x.False(followed)
		x.Empty(a.held(t))
	})
	t.Run("an issuer that does not answer is waited for so long", func(t *testing.T) {
		x := require.New(t)
		release := make(chan struct{})
		defer close(release)
		a := newApp(t, authoidc.PageConfig{}, authoidc.WithPageClient(&http.Client{Timeout: 200 * time.Millisecond}))
		a.is.Intercept(func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/token" {
				return false
			}
			<-release
			return true
		})
		began := time.Now()
		status, _ := a.signIn(a.browser(), "/")
		x.Equal(http.StatusBadGateway, status)
		x.Less(time.Since(began), 5*time.Second)
	})
	t.Run("and ten seconds when nothing was said", func(t *testing.T) {
		require.Equal(t, authoidc.IssuerTimeout, authoidc.IssuerClient(nil).Timeout)
		require.Equal(t, time.Second, authoidc.IssuerClient(&http.Client{Timeout: time.Second}).Timeout)
	})
}

// An issuer that does not answer is asked once for a burst of sign-ins, which
// all have its answer when it comes, and the ones that arrive within
// IssuerRetry of it are told at once. The first after asks again.
func TestAnIssuerThatIsDownIsAskedOnceForABurst(t *testing.T) {
	x := require.New(t)
	a := newApp(t, authoidc.PageConfig{}, authoidc.WithPageClient(&http.Client{Timeout: 300 * time.Millisecond}))
	var mu sync.Mutex
	now := time.Now()
	authoidc.DiscoveryClock(a.page, func() time.Time { mu.Lock(); defer mu.Unlock(); return now })

	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	var asked atomic.Int32
	down := atomic.Bool{}
	down.Store(true)
	a.is.Intercept(func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/.well-known/openid-configuration" {
			return false
		}
		asked.Add(1)
		if !down.Load() {
			return false
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
		return true
	})

	burst := func() time.Duration {
		const n = 20
		began := time.Now()
		var wg sync.WaitGroup
		statuses := make([]int, n)
		for i := range n {
			wg.Go(func() { statuses[i], _, _ = a.get(a.browser(), a.srv.URL+"/oidc/login") })
		}
		wg.Wait()
		for _, s := range statuses {
			x.Equal(http.StatusBadGateway, s)
		}
		return time.Since(began)
	}

	// One question, whose 300ms everybody shares -- not twenty in a line.
	x.Less(burst(), 3*time.Second)
	x.EqualValues(1, asked.Load())

	// Within IssuerRetry, answered without asking.
	x.Less(burst(), time.Second)
	x.EqualValues(1, asked.Load())

	// After it, asked again, and an issuer that came up is found.
	down.Store(false)
	mu.Lock()
	now = now.Add(authoidc.IssuerRetry)
	mu.Unlock()
	status, _ := a.signIn(a.browser(), "/")
	x.Equal(http.StatusOK, status)
	x.EqualValues(2, asked.Load())
	a.clean(t)
}

func TestTheHookIsToldHowTheIssuerRefusedAndWhereTheBrowserWasGoing(t *testing.T) {
	var got error
	a := newApp(t, authoidc.PageConfig{},
		authoidc.WithAuthParams(func(*http.Request) (url.Values, error) { return url.Values{"prompt": {"none"}}, nil }),
		authoidc.WithRefused(func(w http.ResponseWriter, r *http.Request, err error) {
			got = err
			var no *authoidc.Refused
			if errors.As(err, &no) && no.Code == "login_required" {
				http.Redirect(w, r, no.Next, http.StatusSeeOther)
				return
			}
			http.Error(w, "no", http.StatusBadRequest)
		}))

	t.Run("nobody is signed in there", func(t *testing.T) {
		x := require.New(t)
		a.is.SignInAs("")
		status, body := a.signIn(a.browser(), "/after?x=1")
		x.Equal(http.StatusOK, status)
		x.Equal("nobody at /after?x=1", body)
		x.ErrorIs(got, authoidc.ErrSignInRefused, "as it is to a hook that asks no more")
		x.Empty(a.held(t))
	})
	t.Run("where it was going is on this origin", func(t *testing.T) {
		_, body := a.signIn(a.browser(), "https://elsewhere.test/")
		require.Equal(t, "nobody at /", body)
	})
	t.Run("the person said no", func(t *testing.T) {
		x := require.New(t)
		a.is.SignInAs("alice")
		a.is.Fault(oidctest.Deny)
		t.Cleanup(a.is.Clear)
		status, _ := a.signIn(a.browser(), "/after")
		x.Equal(http.StatusBadRequest, status)
		var no *authoidc.Refused
		x.ErrorAs(got, &no)
		x.Equal(authoidc.Refused{Code: "access_denied", Next: "/after"}, *no)
	})
	t.Run("an error nobody here asked for is not the issuer's", func(t *testing.T) {
		// Another state, and no flow at all: whoever made the address up wrote
		// the code in it too.
		begun := a.browser()
		a.begin(begun)
		for _, c := range []*http.Client{begun, a.browser()} {
			x := require.New(t)
			got = nil
			x.Equal(http.StatusBadRequest, a.callback(c, url.Values{"error": {"login_required"}, "state": {"another"}, "iss": {a.is.URL}}))
			x.ErrorIs(got, authoidc.ErrSignInRefused)
			var no *authoidc.Refused
			x.False(errors.As(got, &no))
		}
	})
	t.Run("somebody is signed in there", func(t *testing.T) {
		_, body := a.signIn(a.browser(), "/after")
		require.Equal(t, "alice at /after", body)
	})
}

func TestWhereASignOutIsPostedFrom(t *testing.T) {
	const console = "https://console.example.test"
	a := newApp(t, authoidc.PageConfig{}, authoidc.WithPageOrigins(console, "https://admin.example.test/"))
	for _, tc := range []struct {
		name, origin, site string
		ok                 bool
	}{
		{"an origin the app named", console, "same-site", true},
		{"another it named, with a slash", "https://admin.example.test", "", true},
		{"one it did not name", "https://other.example.test", "same-site", false},
		{"a named host under another scheme", "http://console.example.test", "", false},
		{"null, and the browser says it is this origin", "null", "same-origin", true},
		{"null, and nothing said", "null", "", false},
		{"null, from another host of the site", "null", "same-site", false},
		{"null, from another site", "null", "cross-site", false},
		{"another origin, whatever else it says", "https://elsewhere.test", "same-origin", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)
			c := a.browser()
			_, _ = a.signIn(c, "/")
			before := len(a.held(t))
			req, err := http.NewRequest(http.MethodPost, a.srv.URL+"/oidc/logout", nil)
			x.NoError(err)
			req.Header.Set("Origin", tc.origin)
			if tc.site != "" {
				req.Header.Set("Sec-Fetch-Site", tc.site)
			}
			res, err := stopped(c.Jar).Do(req)
			x.NoError(err)
			res.Body.Close()
			if tc.ok {
				x.Equal(http.StatusSeeOther, res.StatusCode)
				x.Len(a.held(t), before-1)
			} else {
				x.Equal(http.StatusForbidden, res.StatusCode)
				x.Len(a.held(t), before)
			}
		})
	}
}

func TestAnOriginASignOutIsTakenFromIsAnOrigin(t *testing.T) {
	for _, v := range []string{"", "*", "null", "console.example.test", "https://console.example.test/path", "http://console.example.test"} {
		_, err := authoidc.NewPage(authoidc.PageConfig{
			Issuer: "https://sso.example.test", ClientId: pageClient, ClientSecret: secretRef(t, pageSecret),
			Origin: "https://widget.example.test",
		}, authsession.New(authsession.NewMemStore()), authoidc.WithPageOrigins(v))
		require.ErrorContains(t, err, "origin", v)
	}
}
