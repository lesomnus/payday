package authoidc_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/auth/authoidc"
	"github.com/lesomnus/payday/auth/authoidc/oidctest"
)

const (
	cliClient = "widget-cli"
	resource  = "widget"
)

// term is a terminal signing in, its issuer, and what it was told.
type term struct {
	t    *testing.T
	is   *oidctest.Issuer
	file string
	out  *bytes.Buffer

	// pages are what the browser was shown at the callback.
	mu      sync.Mutex
	pages   []string
	headers []http.Header
	codes   []int
}

// shown is what the browser was shown at the callback, once it was.
func (tm *term) shown() (string, http.Header, int) {
	var page string
	var h http.Header
	var code int
	require.Eventually(tm.t, func() bool {
		tm.mu.Lock()
		defer tm.mu.Unlock()
		if len(tm.pages) == 0 {
			return false
		}
		page, h, code = tm.pages[0], tm.headers[0], tm.codes[0]
		return true
	}, 5*time.Second, 10*time.Millisecond)
	return page, h, code
}

func newTerm(t *testing.T) *term {
	is := oidctest.New(t)
	is.SignInAs("alice")
	is.Register(oidctest.Client{Id: cliClient, Redirects: []string{"http://127.0.0.1/callback", "http://[::1]/callback"}, Audiences: []string{resource}})
	return &term{t: t, is: is, file: filepath.Join(t.TempDir(), "widget", "login.json"), out: &bytes.Buffer{}}
}

func (tm *term) config() authoidc.TerminalConfig {
	return authoidc.TerminalConfig{Issuer: tm.is.URL, ClientId: cliClient, Audience: resource, File: tm.file}
}

// browser is a browser on this machine: it opens the address and follows
// where the issuer sends it, back to the terminal's listener.
func (tm *term) browser(u string) error {
	go func() {
		res, err := http.Get(u)
		if err != nil {
			return
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		tm.mu.Lock()
		tm.pages = append(tm.pages, string(b))
		tm.headers = append(tm.headers, res.Header)
		tm.codes = append(tm.codes, res.StatusCode)
		tm.mu.Unlock()
	}()
	return nil
}

func (tm *term) terminal(opts ...authoidc.TerminalOption) *authoidc.Terminal {
	t, err := authoidc.NewTerminal(tm.config(), append([]authoidc.TerminalOption{authoidc.WithBrowser(tm.browser)}, opts...)...)
	require.NoError(tm.t, err)
	return t
}

// login signs in, and gives up well before a sign-in would: a callback that
// never comes is a failure here, not ten minutes of waiting.
func (tm *term) login(t *authoidc.Terminal) error {
	ctx, cancel := context.WithTimeout(tm.t.Context(), 30*time.Second)
	defer cancel()
	return t.Login(ctx, authoidc.LoginOptions{Out: tm.out})
}

// fakeTime is one clock for the terminal and the issuer, moved by the
// terminal's sleeping: a device grant polled without waiting, and held by the
// issuer to the interval as if it had waited.
type fakeTime struct {
	mu     sync.Mutex
	now    time.Time
	slept  []time.Duration
	onPoll func()
}

func (f *fakeTime) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *fakeTime) Sleep(ctx context.Context, d time.Duration) error {
	f.mu.Lock()
	f.now = f.now.Add(d)
	f.slept = append(f.slept, d)
	on := f.onPoll
	f.mu.Unlock()
	if on != nil {
		on()
	}
	return ctx.Err()
}

func (tm *term) deviceTerminal(opts ...authoidc.TerminalOption) (*authoidc.Terminal, *fakeTime) {
	ft := &fakeTime{now: time.Now()}
	tm.is.Clock(ft.Now)
	t := tm.terminal(opts...)
	authoidc.TerminalClock(t, ft.Now, ft.Sleep)
	return t, ft
}

func (tm *term) kept() map[string]any {
	b, err := os.ReadFile(tm.file)
	require.NoError(tm.t, err)
	var v map[string]any
	require.NoError(tm.t, json.Unmarshal(b, &v))
	return v
}

// api is the app's API, which takes access tokens for it and nothing else.
func (tm *term) api() auth.Handler {
	h, err := authoidc.New(tm.t.Context(), authoidc.Config{Issuer: tm.is.URL, Audience: resource})
	require.NoError(tm.t, err)
	return h
}

func TestATerminalSignsInThroughABrowserOnLoopback(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)
	term := tm.terminal()
	x.NoError(tm.login(term))

	asked := tm.is.Authorizations()
	x.Len(asked, 1)
	redirect, err := url.Parse(asked[0].Get("redirect_uri"))
	x.NoError(err)
	x.Equal("http", redirect.Scheme)
	x.Contains([]string{"127.0.0.1", "::1"}, redirect.Hostname(), "loopback and nothing else")
	x.NotEqual("0", redirect.Port())
	x.Equal("/callback", redirect.Path)
	x.Equal("S256", asked[0].Get("code_challenge_method"))
	x.NotEmpty(asked[0].Get("nonce"))
	x.Equal(resource, asked[0].Get("audience"))
	x.Contains(asked[0].Get("scope"), "offline_access")

	reqs := tm.is.TokenRequests()
	x.Len(reqs, 1)
	x.Empty(reqs[0].Basic)
	x.Equal(cliClient, reqs[0].Form.Get("client_id"))

	// The token is the API's.
	tok, err := term.Token(t.Context())
	x.NoError(err)
	who, err := tm.api().Handle(bearer(tok))
	x.NoError(err)
	x.Equal("alice", who.Id)

	// What the browser was shown says so, and nothing a sign-in carries.
	page, h, code := tm.shown()
	x.Equal(http.StatusOK, code)
	x.Equal(`<!doctype html><meta charset="utf-8"><title>Sign-in</title><p>Signed in. You can close this window and go back to the terminal.</p>`+"\n", page)
	x.Equal("no-store", h.Get("Cache-Control"))
	x.Equal("no-referrer", h.Get("Referrer-Policy"))
	x.Equal("text/html; charset=utf-8", h.Get("Content-Type"))
	x.NotContains(page, reqs[0].Form.Get("code"))
	x.NotContains(page, asked[0].Get("state"))
	x.NotContains(tm.out.String(), tok, "a token printed")

	// And the listener is gone.
	_, err = http.Get(redirect.Scheme + "://" + redirect.Host + "/callback")
	x.Error(err)
}

func TestTheLoginFileIsTheOwnersAlone(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)
	dir := filepath.Dir(tm.file)
	// A directory and a file that were there already, too open.
	x.NoError(os.MkdirAll(dir, 0o755))
	x.NoError(os.Chmod(dir, 0o755))
	x.NoError(os.WriteFile(tm.file, []byte("{}"), 0o644))

	x.NoError(tm.login(tm.terminal()))
	st, err := os.Stat(tm.file)
	x.NoError(err)
	x.Equal(os.FileMode(0o600), st.Mode().Perm())
	st, err = os.Stat(dir)
	x.NoError(err)
	x.Equal(os.FileMode(0o700), st.Mode().Perm())

	// Nothing beside it but its lock.
	es, err := os.ReadDir(dir)
	x.NoError(err)
	names := []string{}
	for _, e := range es {
		names = append(names, e.Name())
	}
	x.ElementsMatch([]string{"login.json", "login.json.lock"}, names)

	// Opened to others since, it is not read.
	x.NoError(os.Chmod(tm.file, 0o644))
	_, err = tm.terminal().Token(t.Context())
	x.ErrorContains(err, "read by others")
	x.NoError(os.Chmod(tm.file, 0o600))

	// Nor is a link at the path, to a file that would pass on its own.
	real := filepath.Join(t.TempDir(), "elsewhere.json")
	b, err := os.ReadFile(tm.file)
	x.NoError(err)
	x.NoError(os.WriteFile(real, b, 0o600))
	x.NoError(os.Remove(tm.file))
	x.NoError(os.Symlink(real, tm.file))
	_, err = tm.terminal().Token(t.Context())
	x.Error(err)
	x.NotErrorIs(err, authoidc.ErrNotSignedIn)

	// Nor a directory.
	x.NoError(os.Remove(tm.file))
	x.NoError(os.Mkdir(tm.file, 0o700))
	_, err = tm.terminal().Token(t.Context())
	x.ErrorContains(err, "not a file")
}

func TestTheLoopbackListenerTakesOnlyThisSignInsCallback(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)

	// The browser is somebody's page first: it calls the listener with a
	// state of its own, then with the right state under another name for the
	// host. Neither ends the wait; the issuer's own redirect does.
	var tried []int
	term := tm.terminal(authoidc.WithBrowser(func(u string) error {
		au, _ := url.Parse(u)
		redirect, _ := url.Parse(au.Query().Get("redirect_uri"))
		go func() {
			res, err := http.Get(redirect.String() + "?state=another&code=planted")
			if err == nil {
				tried = append(tried, res.StatusCode)
				res.Body.Close()
			}
			req, _ := http.NewRequest(http.MethodGet, redirect.String()+"?state="+url.QueryEscape(au.Query().Get("state"))+"&code=planted", nil)
			req.Host = "rebound.example.test:" + redirect.Port()
			if res, err := http.DefaultClient.Do(req); err == nil {
				tried = append(tried, res.StatusCode)
				res.Body.Close()
			}
			_ = tm.browser(u)
		}()
		return nil
	}))
	x.NoError(tm.login(term))
	x.Equal([]int{http.StatusBadRequest, http.StatusBadRequest}, tried)
	x.Len(tm.is.TokenRequests(), 1, "only the issuer's code was redeemed")
}

// The issuer's callback twice at once -- a reload, or the same address sent
// again -- is taken once, and the second is told so. The first is answered
// once the login is kept.
func TestTheLoopbackListenerTakesTheCallbackOnce(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)

	// The exchange waits for one of the two to be answered, so that both
	// reach the listener before it closes.
	answered := make(chan struct{})
	tm.is.Intercept(func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/token" {
			select {
			case <-answered:
			case <-time.After(10 * time.Second):
			}
		}
		return false
	})
	statuses := make(chan int, 2)
	term := tm.terminal(authoidc.WithBrowser(func(u string) error {
		go func() {
			// Followed to the listener's address, and stopped there.
			c := &http.Client{CheckRedirect: func(r *http.Request, _ []*http.Request) error {
				if r.URL.Path == "/callback" {
					return http.ErrUseLastResponse
				}
				return nil
			}}
			res, err := c.Get(u)
			if err != nil {
				return
			}
			res.Body.Close()
			to := res.Header.Get("Location")
			var once sync.Once
			for range 2 {
				go func() {
					status := 0
					if res, err := http.Get(to); err == nil {
						res.Body.Close()
						status = res.StatusCode
					}
					statuses <- status
					once.Do(func() { close(answered) })
				}()
			}
		}()
		return nil
	}))
	x.NoError(tm.login(term))
	got := []int{<-statuses, <-statuses}
	x.Equal([]int{http.StatusConflict, http.StatusOK}, got)
}

// A callback that carries this sign-in's state but names another issuer is
// the answer of somebody else's issuer (RFC 9207), and its code is not
// redeemed here.
func TestALoopbackCallbackFromAnotherIssuerIsRefused(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)
	term := tm.terminal(authoidc.WithBrowser(func(u string) error {
		au, _ := url.Parse(u)
		go func() {
			res, err := http.Get(au.Query().Get("redirect_uri") + "?" + url.Values{
				"state": {au.Query().Get("state")}, "code": {"planted"}, "iss": {"https://elsewhere.example.test"},
			}.Encode())
			if err == nil {
				res.Body.Close()
			}
		}()
		return nil
	}))
	err := tm.login(term)
	x.ErrorContains(err, "another issuer")
	x.Empty(tm.is.TokenRequests())
}

// And one without `iss` from an issuer that says it always sends it.
func TestALoopbackCallbackThatDoesNotNameTheIssuerIsRefused(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)
	tm.is.Fault(oidctest.NoIss)
	err := tm.login(tm.terminal())
	x.ErrorContains(err, "does not name the issuer")
	x.Empty(tm.is.TokenRequests())

	// From an issuer that never said it would, it is taken.
	tm.is.AnnounceIss(false)
	x.NoError(tm.login(tm.terminal()))
}

// Each thing an issuer can answer that a terminal must refuse is refused, and
// nothing is kept.
func TestATerminalRefusesWhatAPageRefuses(t *testing.T) {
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
		"IdTokenAsAccess":  oidctest.IdTokenAsAccess,
		"Deny":             oidctest.Deny,
	} {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)
			tm := newTerm(t)
			tm.is.Fault(f)
			err := tm.login(tm.terminal())
			x.Error(err)
			x.NotContains(err.Error(), "eyJ", "a token in the error")
			_, err = os.Stat(tm.file)
			x.ErrorIs(err, os.ErrNotExist)

			// Nor is the browser told it signed in.
			page, _, code := tm.shown()
			x.Equal(http.StatusBadRequest, code)
			x.Contains(page, "The sign-in did not complete.")
		})
	}
}

// What a device authorization answers is printed for the person to act on,
// so it is held as an endpoint is: an address to sign in at is HTTPS (or HTTP
// on loopback), and nothing printed carries a control or format character.
// One that is not is refused before anything is printed or polled.
func TestADeviceAuthorizationIsHeldBeforeItIsShown(t *testing.T) {
	for name, answer := range map[string]map[string]any{
		"an address over HTTP":             {"verification_uri": "http://sso.example.test/device"},
		"an address that is not one":       {"verification_uri": "sso.example.test/device"},
		"an address with no host":          {"verification_uri": "https:sso.example.test/device"},
		"a script for an address":          {"verification_uri": "javascript:alert(1)"},
		"an escape in the address":         {"verification_uri": "https://sso.example.test/\x1b[2Jdevice"},
		"a complete address over HTTP":     {"verification_uri_complete": "http://sso.example.test/device?user_code=ABCD"},
		"a direction override in the URI":  {"verification_uri_complete": "https://sso.example.test/device?c=\u202eDCBA"},
		"an escape in the code":            {"user_code": "AB\x1b[31mCD"},
		"a line break in the code":         {"user_code": "ABCD\rEFGH"},
		"a direction override in the code": {"user_code": "AB\u202eCD"},
	} {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)
			tm := newTerm(t)
			term, _ := tm.deviceTerminal()
			tm.is.Intercept(func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != "/device_authorization" {
					return false
				}
				res := map[string]any{
					"device_code": "dc", "user_code": "ABCD-EFGH",
					"verification_uri": "https://sso.example.test/device",
					"expires_in":       600, "interval": 1,
				}
				for k, v := range answer {
					res[k] = v
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(res)
				return true
			})
			err := term.Login(t.Context(), authoidc.LoginOptions{Out: tm.out, Device: true})
			x.Error(err)
			x.Empty(tm.out.String(), "nothing printed")
			x.Zero(tm.is.Polls())
		})
	}
	t.Run("and one that is held to it is shown", func(t *testing.T) {
		x := require.New(t)
		tm := newTerm(t)
		term, _ := tm.deviceTerminal()
		tm.is.ApproveAfter(1)
		x.NoError(term.Login(t.Context(), authoidc.LoginOptions{Out: tm.out, Device: true}))
		x.Contains(tm.out.String(), tm.is.URL)
	})
}

func TestADeviceSignInIsPolledAtTheIssuersPace(t *testing.T) {
	t.Run("approved after a while, and asked for without max_age", func(t *testing.T) {
		x := require.New(t)
		tm := newTerm(t)
		term, ft := tm.deviceTerminal()
		tm.is.ApproveAfter(3)
		x.NoError(term.Login(t.Context(), authoidc.LoginOptions{Out: tm.out, Device: true}))

		asked := tm.is.DeviceAuthorizations()
		x.Len(asked, 1)
		keys := []string{}
		for k := range asked[0] {
			keys = append(keys, k)
		}
		x.ElementsMatch([]string{"client_id", "scope", "audience"}, keys)
		x.Equal(3, tm.is.Polls())
		x.Equal([]time.Duration{time.Second, time.Second, time.Second}, ft.slept)
		x.Contains(tm.out.String(), "approve the code")

		tok, err := term.Token(t.Context())
		x.NoError(err)
		_, err = tm.api().Handle(bearer(tok))
		x.NoError(err)
	})
	t.Run("five seconds slower for each slow_down", func(t *testing.T) {
		x := require.New(t)
		tm := newTerm(t)
		term, ft := tm.deviceTerminal()
		tm.is.SlowDown(2)
		tm.is.ApproveAfter(1)
		x.NoError(term.Login(t.Context(), authoidc.LoginOptions{Out: tm.out, Device: true}))
		x.Equal([]time.Duration{time.Second, 6 * time.Second, 11 * time.Second}, ft.slept)
	})
	t.Run("a sign-in the issuer remembers from long ago is a login all the same", func(t *testing.T) {
		x := require.New(t)
		tm := newTerm(t)
		term, _ := tm.deviceTerminal()
		tm.is.SignedInAt(time.Now().Add(-48 * time.Hour))
		tm.is.ApproveAfter(1)
		x.NoError(term.Login(t.Context(), authoidc.LoginOptions{Out: tm.out, Device: true}))
		_, err := term.Token(t.Context())
		x.NoError(err)
	})
	t.Run("turned away", func(t *testing.T) {
		x := require.New(t)
		tm := newTerm(t)
		term, ft := tm.deviceTerminal()
		ft.onPoll = func() { tm.is.Refuse("") }
		err := term.Login(t.Context(), authoidc.LoginOptions{Out: tm.out, Device: true})
		x.ErrorContains(err, "turned away")
		_, err = os.Stat(tm.file)
		x.ErrorIs(err, os.ErrNotExist)
	})
	t.Run("nobody approves it", func(t *testing.T) {
		x := require.New(t)
		tm := newTerm(t)
		term, _ := tm.deviceTerminal()
		err := term.Login(t.Context(), authoidc.LoginOptions{Out: tm.out, Device: true})
		x.ErrorContains(err, "expired")
	})
}

func TestAnAccessTokenIsRenewedBeforeItEnds(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)
	tm.is.Lifetime(30 * time.Second) // inside the margin from the start
	term := tm.terminal()
	x.NoError(tm.login(term))
	first := tm.kept()

	tok, err := term.Token(t.Context())
	x.NoError(err)
	x.NotEqual(first["access_token"], tok)
	second := tm.kept()
	x.NotEqual(first["refresh_token"], second["refresh_token"], "rotated, and the rotation kept")
	x.False(tm.is.Live(first["refresh_token"].(string)))
	x.True(tm.is.Live(second["refresh_token"].(string)))

	tm.is.Lifetime(time.Hour)
	tok, err = term.Token(t.Context())
	x.NoError(err)
	third := tm.kept()
	x.Equal(third["access_token"], tok)
	tok2, err := term.Token(t.Context())
	x.NoError(err)
	x.Equal(tok, tok2, "a token with an hour left is not renewed")
}

// Commands run at once each find the token stale. One renews it; the others
// find what it wrote. Each terminal here is a process of its own -- nothing
// in memory is shared, only the file and its lock.
func TestCommandsAtOnceRenewOnce(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)
	tm.is.Lifetime(30 * time.Second)
	x.NoError(tm.login(tm.terminal()))
	tm.is.Lifetime(time.Hour)

	const n = 8
	terms := make([]*authoidc.Terminal, n)
	for i := range terms {
		terms[i] = tm.terminal()
	}
	var wg sync.WaitGroup
	errs := make([]error, n)
	toks := make([]string, n)
	for i := range terms {
		wg.Go(func() { toks[i], errs[i] = terms[i].Token(t.Context()) })
	}
	wg.Wait()
	for i := range errs {
		x.NoError(errs[i])
		x.Equal(toks[0], toks[i])
	}
	refreshes := 0
	for _, r := range tm.is.TokenRequests() {
		if r.Form.Get("grant_type") == "refresh_token" {
			refreshes++
		}
	}
	x.Equal(1, refreshes)
	x.True(tm.is.Live(tm.kept()["refresh_token"].(string)), "the sign-in still stands")
}

func TestALoginTheIssuerEndedIsForgotten(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)
	tm.is.Lifetime(30 * time.Second)
	term := tm.terminal()
	x.NoError(tm.login(term))

	// Ended at the issuer, by somebody else's revocation.
	req, err := http.NewRequest(http.MethodPost, tm.is.URL+"/revoke", strings.NewReader(url.Values{
		"token": {tm.kept()["refresh_token"].(string)}, "client_id": {cliClient},
	}.Encode()))
	x.NoError(err)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := http.DefaultClient.Do(req)
	x.NoError(err)
	res.Body.Close()

	_, err = term.Token(t.Context())
	x.ErrorIs(err, authoidc.ErrNotSignedIn)
	_, err = os.Stat(tm.file)
	x.ErrorIs(err, os.ErrNotExist)
}

// A renewal the issuer could not answer is to be tried again, and the call it
// was for says so in a code gRPC keeps; one it refused is the end of the login,
// and is the error it was.
func TestARenewalTheIssuerCouldNotAnswerIsTriedAgain(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)
	tm.is.Lifetime(30 * time.Second)
	term := tm.terminal()
	x.NoError(tm.login(term))
	c := term.Credentials()

	answer := func(code int, body string) {
		tm.is.Intercept(func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/token" {
				return false
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_, _ = io.WriteString(w, body)
			return true
		})
	}
	for name, a := range map[string]struct {
		code int
		body string
	}{
		"5xx":                     {http.StatusServiceUnavailable, `{"error":"server_error"}`},
		"temporarily_unavailable": {http.StatusBadRequest, `{"error":"temporarily_unavailable"}`},
	} {
		answer(a.code, a.body)
		_, err := term.Token(t.Context())
		x.ErrorIs(err, authoidc.ErrIssuerUnavailable, name)
		_, err = c.GetRequestMetadata(t.Context())
		x.Equal(codes.Unavailable, status.Code(err), name)
		x.FileExists(tm.file, "the login is kept for the next try")
	}

	// Back, and the same login renews.
	tm.is.Intercept(nil)
	_, err := c.GetRequestMetadata(t.Context())
	x.NoError(err)

	// A refusal is not the issuer being away.
	tm.is.Lifetime(30 * time.Second)
	x.NoError(tm.login(term))
	answer(http.StatusUnauthorized, `{"error":"invalid_client"}`)
	_, err = c.GetRequestMetadata(t.Context())
	x.Error(err)
	x.NotErrorIs(err, authoidc.ErrIssuerUnavailable)
	_, isStatus := status.FromError(err)
	x.False(isStatus, "gRPC makes it Unauthenticated")
	answer(http.StatusBadRequest, `{"error":"invalid_grant"}`)
	_, err = c.GetRequestMetadata(t.Context())
	x.ErrorIs(err, authoidc.ErrNotSignedIn)
	x.Equal(codes.Unauthenticated, status.Code(err))
	x.EqualError(err, "not signed in; sign in again")
}

// An issuer that does not rotate refresh tokens answers none, and the one
// there was is kept for the next renewal.
func TestARefreshTokenTheIssuerDidNotRotateIsKept(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)
	tm.is.KeepRefreshToken(true)
	tm.is.Lifetime(30 * time.Second)
	term := tm.terminal()
	x.NoError(tm.login(term))
	first := tm.kept()

	for range 2 {
		_, err := term.Token(t.Context())
		x.NoError(err)
		x.Equal(first["refresh_token"], tm.kept()["refresh_token"])
	}
	x.NotEqual(first["access_token"], tm.kept()["access_token"])
}

// A login file another terminal's configuration wrote -- another issuer, or
// another client at it -- is not this one's to present or renew.
func TestALoginOfAnotherClientIsNotThisOnes(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)
	x.NoError(tm.login(tm.terminal()))

	tm.is.Register(oidctest.Client{Id: "other-cli", Audiences: []string{resource}})
	c := tm.config()
	c.ClientId = "other-cli"
	other, err := authoidc.NewTerminal(c)
	x.NoError(err)
	_, err = other.Token(t.Context())
	x.ErrorIs(err, authoidc.ErrNotSignedIn)

	other2 := oidctest.New(t)
	c = tm.config()
	c.Issuer = other2.URL
	other, err = authoidc.NewTerminal(c)
	x.NoError(err)
	_, err = other.Token(t.Context())
	x.ErrorIs(err, authoidc.ErrNotSignedIn)
}

func TestARenewalOfSomebodyElseIsRefused(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)
	tm.is.Lifetime(30 * time.Second)
	term := tm.terminal()
	x.NoError(tm.login(term))
	before := tm.kept()

	tm.is.Claims(map[string]any{"sub": "mallory"})
	_, err := term.Token(t.Context())
	x.Error(err)
	x.Equal(before["access_token"], tm.kept()["access_token"], "nothing written")
}

func TestSigningOutForgetsTheLoginAndRevokesIt(t *testing.T) {
	t.Run("revoked", func(t *testing.T) {
		x := require.New(t)
		tm := newTerm(t)
		term := tm.terminal()
		x.NoError(tm.login(term))
		kept := tm.kept()

		revoked, err := term.Logout(t.Context())
		x.NoError(err)
		x.True(revoked)
		_, err = os.Stat(tm.file)
		x.ErrorIs(err, os.ErrNotExist)
		x.True(tm.is.Revoked(kept["refresh_token"].(string)))
		x.True(tm.is.Revoked(kept["access_token"].(string)))
		_, err = term.Token(t.Context())
		x.ErrorIs(err, authoidc.ErrNotSignedIn)
	})
	t.Run("and forgotten whatever the issuer says", func(t *testing.T) {
		x := require.New(t)
		tm := newTerm(t)
		release := make(chan struct{})
		defer close(release)
		term := tm.terminal(authoidc.WithTerminalClient(&http.Client{Timeout: 200 * time.Millisecond}))
		x.NoError(tm.login(term))
		tm.is.Intercept(func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/revoke" {
				return false
			}
			<-release
			return true
		})
		began := time.Now()
		revoked, err := term.Logout(t.Context())
		x.NoError(err)
		x.False(revoked)
		x.Less(time.Since(began), 5*time.Second)
		_, err = os.Stat(tm.file)
		x.ErrorIs(err, os.ErrNotExist)
	})
	t.Run("signing out twice", func(t *testing.T) {
		x := require.New(t)
		tm := newTerm(t)
		revoked, err := tm.terminal().Logout(t.Context())
		x.NoError(err)
		x.False(revoked)
	})
}

// tokens are a kept login's refresh token and access token.
func tokens(v map[string]any) (refresh, access string) {
	return v["refresh_token"].(string), v["access_token"].(string)
}

// replaced holds that a second sign-in, the one in the file now, revoked the
// first.
func (tm *term) replaced(first map[string]any) {
	x := require.New(tm.t)
	r1, a1 := tokens(first)
	r2, a2 := tokens(tm.kept())
	x.NotEqual(r1, r2)
	x.True(tm.is.Revoked(r1), "the first login's refresh token")
	x.True(tm.is.Revoked(a1), "the first login's access token")
	x.True(tm.is.Live(r2), "the second login's refresh token")
	x.False(tm.is.Revoked(a2), "the second login's access token")
}

func TestASignInRevokesTheLoginItReplacesWhereTheAppSaysSo(t *testing.T) {
	t.Run("in a browser on loopback", func(t *testing.T) {
		x := require.New(t)
		tm := newTerm(t)
		term := tm.terminal(authoidc.WithReplacedLoginRevoked())
		x.NoError(tm.login(term))
		first := tm.kept()

		x.NoError(tm.login(term))
		tm.replaced(first)
		x.Len(tm.is.Revocations(), 2)
		for _, r := range tm.is.Revocations() {
			x.Equal(cliClient, r.Get("client_id"))
		}
	})
	t.Run("by the device grant", func(t *testing.T) {
		x := require.New(t)
		tm := newTerm(t)
		term, _ := tm.deviceTerminal(authoidc.WithReplacedLoginRevoked())
		tm.is.ApproveAfter(1)
		signIn := func() {
			_, err := term.Begin(t.Context())
			x.NoError(err)
			x.NoError(term.Finish(t.Context(), time.Time{}))
		}
		signIn()
		first := tm.kept()
		signIn()
		tm.replaced(first)
	})
	t.Run("and nothing where nothing was kept", func(t *testing.T) {
		x := require.New(t)
		tm := newTerm(t)
		x.NoError(tm.login(tm.terminal(authoidc.WithReplacedLoginRevoked())))
		x.Empty(tm.is.Revocations())
		x.True(tm.is.Live(tm.kept()["refresh_token"].(string)))
	})
	t.Run("and not where it does not", func(t *testing.T) {
		x := require.New(t)
		tm := newTerm(t)
		term := tm.terminal()
		x.NoError(tm.login(term))
		first := tm.kept()
		x.NoError(tm.login(term))
		x.Empty(tm.is.Revocations())
		x.True(tm.is.Live(first["refresh_token"].(string)), "held by nobody, and good at the issuer")
	})
	t.Run("nor a login of another client", func(t *testing.T) {
		x := require.New(t)
		tm := newTerm(t)
		tm.is.Register(oidctest.Client{Id: "other-cli", Redirects: []string{"http://127.0.0.1/callback", "http://[::1]/callback"}, Audiences: []string{resource}})
		c := tm.config()
		c.ClientId = "other-cli"
		other, err := authoidc.NewTerminal(c, authoidc.WithBrowser(tm.browser))
		x.NoError(err)
		x.NoError(tm.login(other))
		theirs := tm.kept()

		x.NoError(tm.login(tm.terminal(authoidc.WithReplacedLoginRevoked())))
		x.Empty(tm.is.Revocations())
		x.True(tm.is.Live(theirs["refresh_token"].(string)))
		x.Equal(cliClient, tm.kept()["client_id"])
	})
}

// The person asked to be signed in, and is, whether or not the issuer took
// the revocation of what was replaced.
func TestASignInWhoseReplacedLoginWasNotRevokedIsASignIn(t *testing.T) {
	t.Run("the issuer answers 5xx", func(t *testing.T) {
		x := require.New(t)
		tm := newTerm(t)
		term := tm.terminal(authoidc.WithReplacedLoginRevoked())
		x.NoError(tm.login(term))
		first := tm.kept()
		tm.is.Intercept(func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/revoke" {
				return false
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			return true
		})
		x.NoError(tm.login(term))
		second := tm.kept()
		x.NotEqual(first["access_token"], second["access_token"])
		x.True(tm.is.Live(second["refresh_token"].(string)))
		x.True(tm.is.Live(first["refresh_token"].(string)), "where it would have been")
	})
	t.Run("the issuer publishes no revocation endpoint", func(t *testing.T) {
		x := require.New(t)
		tm := newTerm(t)
		res, err := http.Get(tm.is.URL + "/.well-known/openid-configuration")
		x.NoError(err)
		var doc map[string]any
		x.NoError(json.NewDecoder(res.Body).Decode(&doc))
		res.Body.Close()
		x.Contains(doc, "revocation_endpoint")
		delete(doc, "revocation_endpoint")
		tm.is.Intercept(func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/.well-known/openid-configuration" {
				return false
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(doc)
			return true
		})

		term := tm.terminal(authoidc.WithReplacedLoginRevoked())
		x.NoError(tm.login(term))
		first := tm.kept()
		x.NoError(tm.login(term))
		second := tm.kept()
		x.NotEqual(first["access_token"], second["access_token"])
		x.Empty(tm.is.Revocations())
		x.True(tm.is.Live(first["refresh_token"].(string)))
	})
}

func TestTheCredentialIsTheAccessTokenOverTLSOnly(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)
	term := tm.terminal()
	x.NoError(tm.login(term))
	c := term.Credentials()
	x.True(c.RequireTransportSecurity())
	md, err := c.GetRequestMetadata(t.Context())
	x.NoError(err)
	tok, err := term.Token(t.Context())
	x.NoError(err)
	x.Equal(map[string]string{auth.Header: auth.BearerScheme + " " + tok}, md)

	_, err = tm.terminal().Logout(t.Context())
	x.NoError(err)
	_, err = c.GetRequestMetadata(t.Context())
	x.True(errors.Is(err, authoidc.ErrNotSignedIn))
}

// Hydra types its access tokens `JWT`, and an API behind it says so.
func TestATerminalsTokenFromAnIssuerThatDoesNotTypeItIsReadWhenTheAPISaysSo(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)
	tm.is.UntypedAccessToken(true)
	term := tm.terminal()
	x.NoError(tm.login(term))
	tok, err := term.Token(t.Context())
	x.NoError(err)

	_, err = tm.api().Handle(bearer(tok))
	x.ErrorContains(err, "typ at+jwt", "the default is RFC 9068's")

	var got authoidc.AccessClaims
	h, err := authoidc.New(t.Context(), authoidc.Config{
		Issuer: tm.is.URL, Audience: resource, UntypedAccessToken: true,
		Claims: func(_ context.Context, token *oidc.IDToken) (auth.Identity, error) {
			var err error
			got, err = authoidc.ReadAccess(token, resource)
			return auth.Identity{Id: token.Subject}, err
		},
	})
	x.NoError(err)
	who, err := h.Handle(bearer(tok))
	x.NoError(err)
	x.Equal("alice", who.Id)
	x.Equal(cliClient, got.ClientId)
	x.Equal([]string{"openid", "offline_access"}, got.Scope, "from scp")
	x.True(got.DateAuthenticated.IsZero())

	// And the ID token the same sign-in kept is still not the API's.
	_, err = h.Handle(bearer(tm.kept()["id_token"].(string)))
	x.Error(err)
}

func TestATerminalIsConfiguredToBeSafe(t *testing.T) {
	_, err := authoidc.NewTerminal(authoidc.TerminalConfig{Issuer: "http://sso.example.test", ClientId: cliClient, File: filepath.Join(t.TempDir(), "f")})
	require.ErrorIs(t, err, authoidc.ErrInsecureIssuer)
	_, err = authoidc.NewTerminal(authoidc.TerminalConfig{Issuer: "https://sso.example.test", File: filepath.Join(t.TempDir(), "f")})
	require.Error(t, err)
	_, err = authoidc.NewTerminal(authoidc.TerminalConfig{Issuer: "https://sso.example.test", ClientId: cliClient})
	require.Error(t, err)
}

func bearer(token string) context.Context { return with(auth.BearerScheme + " " + token) }
