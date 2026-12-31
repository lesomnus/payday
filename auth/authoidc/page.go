package authoidc

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/lesomnus/xli/cfg/ref"
	"golang.org/x/oauth2"

	"github.com/lesomnus/payday/auth/authsession"
	"github.com/lesomnus/payday/frame"
)

// PageConfig is a page's sign-in through the issuer, as a deployment writes
// it -- in whichever block of its configuration the app puts it, `auth.oidc`
// say:
//
//	auth:
//	  oidc:
//	    issuer: https://sso.example.com
//	    client_id: widget
//	    client_secret: ${env:WIDGET_OIDC_SECRET}
//	    origin: https://widget.example.com
//
// The client is a confidential one with the authorization code grant,
// registered with `client_secret_basic`, `<origin><path>/callback` as its
// redirect and `<origin><post_logout>` as where a logout may come back to.
type PageConfig struct {
	// Issuer is the provider, as its `iss` spells it. HTTPS, or HTTP on a
	// loopback address.
	Issuer string `yaml:"issuer"`

	// ClientId is what the issuer knows this app as, and ClientSecret its
	// secret there: `${env:NAME}`, `${file:/path}` or the value. The secret is
	// sent in the `Authorization` header and nowhere else, and seals the
	// cookie a sign-in is carried across the issuer in.
	ClientId     string     `yaml:"client_id"`
	ClientSecret ref.String `yaml:"client_secret"`

	// Origin is where a browser reaches this app, scheme and host:
	// `https://widget.example.com`. It is configured rather than read off a
	// request because the redirect is compared exactly by the issuer and the
	// `Host` a request arrives with is whatever a proxy in front made of it.
	// `http://` only on a loopback address, for a checkout; the cookies are
	// then not `Secure`, as [authsession.Insecure]'s are not.
	Origin string `yaml:"origin"`

	// Path is where the three routes are mounted: `<path>/login`,
	// `<path>/callback`, `<path>/logout`. "/oidc" when empty.
	Path string `yaml:"path"`

	// PostLogout is where a browser lands after signing out, a path on Origin:
	// "/" when empty.
	PostLogout string `yaml:"post_logout"`

	// Scopes asked for. `openid` alone when empty -- who somebody is, which is
	// `sub`; an app reads the rest from its own rows. `openid` is added when
	// it is not among them.
	Scopes []string `yaml:"scopes"`

	// Audience is asked for as `audience` in the authorization request, as
	// Hydra takes it, for an app that keeps the access token to call an API
	// with ([PageSignedIn.Token]). Empty asks for none.
	Audience string `yaml:"audience"`

	// MaxAge asks the issuer for a sign-in no older than this (`max_age`), and
	// refuses an ID token whose `auth_time` is older or missing, as OIDC Core
	// §3.1.2.1 asks of a relying party that sent one. Zero asks nothing, and a
	// browser already signed in at the issuer comes back at once.
	MaxAge time.Duration `yaml:"max_age"`
}

// The page's two cookies. The flow's carries one round trip to the issuer and
// back; the session is [authsession]'s.
const (
	PageCookie         = "__Host-pd_oidc"
	PageCookieInsecure = "pd_oidc"
)

// PageFlowLifetime is how long a browser has between leaving for the issuer
// and coming back.
const PageFlowLifetime = 10 * time.Minute

// HeldIdToken is the [authsession.Session.Held] entry the ID token is kept in,
// for `id_token_hint` at sign-out and for nothing else: nothing reads it to
// decide who anybody is.
const HeldIdToken = "id_token"

// PageSignedIn is what a sign-in ended in: the ID token, verified, and the
// token response it came in.
type PageSignedIn struct {
	IdToken *oidc.IDToken
	Token   *oauth2.Token
}

// PageSession turns a sign-in into a session. What it answers needs
// [authsession.Session.Id] and may set the rest; [Page] fills
// DateAuthenticated from `auth_time` and keeps the ID token in Held. An error
// refuses the sign-in -- somebody the issuer knows and this app does not
// serve.
type PageSession func(ctx context.Context, s PageSignedIn) (authsession.Session, error)

// SubjectSession is the [PageSession] that reads `sub` as the actor, with
// the whole of what they may do: [Subject] for a session. It serves everybody
// the issuer signs in; see [Page] on who it serves.
func SubjectSession(_ context.Context, s PageSignedIn) (authsession.Session, error) {
	if s.IdToken.Subject == "" {
		return authsession.Session{}, fmt.Errorf("%s: the token names nobody", Method)
	}

	return authsession.Session{Id: s.IdToken.Subject, Grant: frame.Whole()}, nil
}

// Page is a page's sign-in through the issuer: three routes, and a session of
// [authsession]'s at the end of them.
//
//	GET  <path>/login?next=/somewhere   to the issuer: state, nonce, PKCE
//	GET  <path>/callback                the code exchanged, the ID token checked, a session
//	POST <path>/logout                  the session ended here, then at the issuer
//
// # What a sign-in is held to
//
// The round trip is carried in a cookie of its own, sealed under a key drawn
// from the client's secret: the state the issuer has to send back, the nonce
// the ID token has to carry, the PKCE verifier its code has to be redeemed
// with, and where to land. In the cookie rather than in this process, so the
// replica a browser comes back to need not be the one it left; and the cookie
// is the browser's, so a callback carried to another browser -- somebody's
// code, sent in a link -- finds no flow there to finish, which is what stops
// a login CSRF. The cookie is cleared by the callback whatever it answers,
// and the code it names is spent at the issuer, so a flow is finished once.
//
// It is one cookie per browser, and so one sign-in at a time: a second begun
// in another tab replaces the first's flow, and the first's callback, when it
// comes, is refused. The person signs in from the second tab, or again.
//
// The response is the issuer's by `iss` (RFC 9207): one that names another
// issuer is refused, and so is one without `iss` from an issuer whose
// discovery says `authorization_response_iss_parameter_supported`.
//
// The ID token is verified by go-oidc -- signature, issuer, audience, expiry
// -- and then here: `azp` is this client when it is present and must be when
// the token names more than one audience; the nonce is the flow's; `at_hash`,
// when present, is the access token's; `sub` names somebody; and with
// [PageConfig.MaxAge], `auth_time` is recent enough.
//
// # Who it serves
//
// Without [WithPageSession], everybody the issuer signs in is served, as
// their `sub`, with the whole grant ([SubjectSession]). That is right for an
// issuer that knows this app's people and nobody else's; an app behind an
// issuer it shares with other apps says who it serves with [WithPageSession],
// and refuses the rest there.
//
// # The issuer
//
// Discovery is asked when the first browser comes, and what it found is kept
// for the life of the process: keys rotate under it, since go-oidc fetches a
// key it has not seen, but an endpoint the issuer moves is found by a
// restart. An issuer that could not be asked is remembered as down for
// [IssuerRetry], and the sign-ins that arrive meanwhile are answered at once.
//
// # Signing out
//
// Two hops. The session here ends, then the browser goes to the issuer's
// end-session endpoint with the ID token as `id_token_hint` and comes back to
// [PageConfig.PostLogout]. Ended here alone, the next sign-in would find the
// issuer still remembering the browser and come back signed in without asking
// anybody -- a sign-out that did not stick.
//
// It is a POST, from this app's own origin. A sign-out by GET is one any page
// on the web can make a browser perform with an image tag.
type Page struct {
	config   PageConfig
	secret   string
	sessions *authsession.Sessions
	session  PageSession
	params   func(*http.Request) (url.Values, error)
	refused  func(http.ResponseWriter, *http.Request, error)
	others   []string
	log      *slog.Logger

	origin   string
	path     string
	redirect string
	cookie   string
	secure   bool
	aead     cipher.AEAD
	disc     *issuerDiscovery
	now      func() time.Time
}

// PageOption is a choice of the app's about its sign-in.
type PageOption func(*Page)

// WithPageSession is how a sign-in becomes a session; [SubjectSession] when
// not said, which serves everybody the issuer signs in. It is where an app
// finds who `sub` is in its own rows, and refuses somebody it does not serve
// -- which an app behind an issuer it shares with other apps has to.
func WithPageSession(f PageSession) PageOption { return func(p *Page) { p.session = f } }

// WithAuthParams adds parameters to the authorization request from the
// request that began it -- `connection=<the button pressed>`, `login_hint`,
// `prompt`. The ones a sign-in is held by are this package's, and a hook that
// names one of them refuses the sign-in: `client_id`, `redirect_uri`,
// `response_type`, `scope`, `state`, `nonce`, `code_challenge`,
// `code_challenge_method`, `max_age`, `audience`. So does a parameter given
// more than once, which an authorization request may not carry (RFC 6749
// §3.1) and an issuer reads as it pleases: the first, the last, or a refusal.
// A list is one value, spaced as the parameter says.
func WithAuthParams(f func(r *http.Request) (url.Values, error)) PageOption {
	return func(p *Page) { p.params = f }
}

// WithRefused answers a sign-in that did not end in a session, in place of a
// plain page that says only that. `err` is for the app to tell apart --
// [ErrPageFlowTooLarge], [ErrSignInRefused], [ErrIssuerUnavailable], or what
// its [PageSession] answered -- and not to show: which check a callback failed is something to
// tell whoever forged it least of all. A sign-in the issuer itself refused is
// a [Refused] besides, which says how and where the browser was going.
func WithRefused(f func(w http.ResponseWriter, r *http.Request, err error)) PageOption {
	return func(p *Page) { p.refused = f }
}

// Refused is the [ErrSignInRefused] of a sign-in that began in this browser and
// that the issuer answered with an error. [WithRefused]'s hook gets it by
// [errors.As]:
//
//	var no *authoidc.Refused
//	if errors.As(err, &no) && no.Code == "login_required" {
//		http.Redirect(w, r, no.Next, http.StatusSeeOther) // on, as nobody
//		return
//	}
//
// [Page] neither retries nor chooses `prompt=none`. An app that asks for it
// does so with [WithAuthParams], and sees to it that the page at Next does not
// begin the same sign-in again, which would go round for ever.
type Refused struct {
	// Code is the issuer's `error`: `login_required`, `access_denied`. It is
	// the issuer's text, to compare and not to put in a page as it is.
	Code string

	// Next is where the browser was going: a path on this origin, as a sign-in
	// that completed would have landed on.
	Next string
}

func (e *Refused) Error() string { return ErrSignInRefused.Error() + ": the issuer answered " + e.Code }

// Unwrap is [ErrSignInRefused], which is what this is to a hook that asks no
// more.
func (e *Refused) Unwrap() error { return ErrSignInRefused }

// WithPageOrigins also takes a sign-out posted from these origins, for a
// deployment whose pages are served from more than [PageConfig.Origin]. Each
// is written as Origin is, and one that is not an origin fails [NewPage].
//
// They are other hosts of the same site. The session's cookie is `Lax`, so a
// browser does not send it with a POST from another site, and a sign-out from
// there would find no session to end.
func WithPageOrigins(origins ...string) PageOption {
	return func(p *Page) { p.others = append(p.others, origins...) }
}

// WithPageClient is the HTTP client the issuer is called with, for an issuer
// under a certificate of a private CA. It is held to [IssuerTimeout],
// [IssuerLimit] and HTTPS as any other.
func WithPageClient(c *http.Client) PageOption {
	return func(p *Page) { p.disc.client = issuerClient(c) }
}

// WithPageLogger is where a refused sign-in is said, and why; the default
// logger when not said. Nothing a sign-in carries -- a code, a token, a
// verifier -- is in what it says.
func WithPageLogger(l *slog.Logger) PageOption { return func(p *Page) { p.log = l } }

// ErrSignInRefused is a callback that is not one: no flow, somebody else's
// state, an issuer that said no, a token that did not verify.
var ErrSignInRefused = errors.New("authoidc: the sign-in was refused")

// ErrPageFlowTooLarge means the sealed sign-in would exceed the browser's
// cookie budget. A shorter return address can fit. The default response is
// HTTP 414 and the browser has yet to visit the issuer.
var ErrPageFlowTooLarge = fmt.Errorf("%w: the sign-in cookie is too large", ErrSignInRefused)

// ErrIssuerUnavailable is an issuer that could not be asked: what may answer
// otherwise when it is asked again. [Terminal.Token] answers it for a renewal
// the issuer did not answer, and [CredentialsError] makes it a status a client
// retries.
var ErrIssuerUnavailable = errors.New("authoidc: the issuer cannot be asked")

// NewPage is the sign-in for a page. Nothing is asked of the issuer until the
// first browser comes, so an app whose issuer is down still starts.
func NewPage(c PageConfig, sessions *authsession.Sessions, opts ...PageOption) (*Page, error) {
	if sessions == nil {
		return nil, errors.New("authoidc: a page's sign-in ends in a session, and there are no sessions")
	}
	if err := checkIssuer(c.Issuer); err != nil {
		return nil, err
	}
	if c.ClientId == "" {
		return nil, errors.New("authoidc: client_id: the issuer has to know this app as something")
	}
	secret, err := c.ClientSecret.Value()
	if err != nil {
		return nil, fmt.Errorf("authoidc: client_secret: %w", err)
	}
	if secret == "" {
		// A page's client is confidential: its code is redeemed by this
		// server, which can keep a secret, and the secret is what keys the
		// flow's cookie.
		return nil, errors.New("authoidc: client_secret: a page's client is a confidential one")
	}
	origin, secure, err := pageOrigin(c.Origin)
	if err != nil {
		return nil, err
	}
	path := strings.TrimSuffix(c.Path, "/")
	if path == "" {
		path = "/oidc"
	}
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#") {
		return nil, fmt.Errorf("authoidc: path: %q is not a path", c.Path)
	}
	if c.PostLogout == "" {
		c.PostLogout = "/"
	}
	if returnPath(c.PostLogout) != c.PostLogout {
		return nil, fmt.Errorf("authoidc: post_logout: %q is not a path on this origin", c.PostLogout)
	}
	if c.MaxAge < 0 {
		return nil, errors.New("authoidc: max_age: negative")
	}
	if !slices.Contains(c.Scopes, oidc.ScopeOpenID) {
		c.Scopes = append([]string{oidc.ScopeOpenID}, c.Scopes...)
	}

	cookie := PageCookie
	if !secure {
		cookie = PageCookieInsecure
	}
	redirect := origin + path + "/callback"
	key, err := hkdf.Key(sha256.New, []byte(secret), nil, "payday authoidc page flow", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	p := &Page{
		config:   c,
		secret:   secret,
		sessions: sessions,
		session:  SubjectSession,
		origin:   origin,
		path:     path,
		redirect: redirect,
		cookie:   cookie,
		secure:   secure,
		aead:     aead,
		disc:     &issuerDiscovery{issuer: c.Issuer, client: issuerClient(nil)},
		now:      time.Now,
	}
	for _, o := range opts {
		o(p)
	}
	for i, v := range p.others {
		if p.others[i], _, err = pageOrigin(v); err != nil {
			return nil, err
		}
	}
	if p.log == nil {
		p.log = slog.Default()
	}
	if p.refused == nil {
		p.refused = refusedPage
	}

	return p, nil
}

// pageOrigin is an origin a deployment may name, and whether it is served
// over HTTPS.
func pageOrigin(v string) (string, bool, error) {
	u, err := url.Parse(v)
	if err != nil || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", false, fmt.Errorf("authoidc: origin: %q is not an origin", v)
	}
	if err := secureURL(u); err != nil {
		return "", false, fmt.Errorf("authoidc: origin: %q: HTTPS, or HTTP on a loopback address", v)
	}

	return u.Scheme + "://" + u.Host, u.Scheme == "https", nil
}

// Redirect is the redirect URI the client is registered with.
func (p *Page) Redirect() string { return p.redirect }

// Mount puts the three routes on a mux, by method and path.
func (p *Page) Mount(mux interface{ Handle(string, http.Handler) }) {
	mux.Handle("GET "+p.path+"/login", http.HandlerFunc(p.login))
	mux.Handle("GET "+p.path+"/callback", http.HandlerFunc(p.callback))
	mux.Handle("POST "+p.path+"/logout", http.HandlerFunc(p.logout))
}

// flow is one round trip, as the cookie carries it.
type flow struct {
	State    string `json:"s"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	Next     string `json:"x"`
	Expires  int64  `json:"e"`
}

// The cookie is sealed to this page's redirect as well as its key: a flow
// begun for one listener is no flow for another of the same client.
func (p *Page) seal(f flow) (string, error) {
	b, err := json.Marshal(f)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, p.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}

	return base64.RawURLEncoding.EncodeToString(p.aead.Seal(nonce, nonce, b, []byte(p.redirect))), nil
}

func (p *Page) open(v string) (flow, bool) {
	b, err := base64.RawURLEncoding.DecodeString(v)
	if err != nil || len(b) < p.aead.NonceSize() {
		return flow{}, false
	}
	plain, err := p.aead.Open(nil, b[:p.aead.NonceSize()], b[p.aead.NonceSize():], []byte(p.redirect))
	if err != nil {
		return flow{}, false
	}
	var f flow
	if json.Unmarshal(plain, &f) != nil {
		return flow{}, false
	}

	return f, true
}

func secretString() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}

	return base64.RawURLEncoding.EncodeToString(b)
}

// reserved are the authorization request's parameters this package sets and a
// sign-in is held by.
var reserved = []string{
	"client_id", "redirect_uri", "response_type", "scope", "state", "nonce",
	"code_challenge", "code_challenge_method", "max_age", "audience",
}

func (p *Page) login(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")

	extra := url.Values{}
	if p.params != nil {
		v, err := p.params(r)
		if err != nil {
			p.refuse(w, r, "the app refused the request", fmt.Errorf("%w: %w", ErrSignInRefused, err))
			return
		}
		for k, vs := range v {
			if slices.Contains(reserved, k) {
				p.refuse(w, r, "an app's parameter names one this package sets: "+k, ErrSignInRefused)
				return
			}
			if len(vs) > 1 {
				p.refuse(w, r, "an app's parameter is given more than once: "+k, ErrSignInRefused)
				return
			}
		}
		extra = v
	}

	pub, err := p.disc.get(ctx)
	if err != nil {
		p.refuse(w, r, err.Error(), ErrIssuerUnavailable)
		return
	}

	f := flow{
		State:    secretString(),
		Nonce:    secretString(),
		Verifier: oauth2.GenerateVerifier(),
		Next:     returnPath(r.URL.Query().Get("next")),
		Expires:  p.now().Add(PageFlowLifetime).Unix(),
	}
	sealed, err := p.seal(f)
	if err != nil {
		p.refuse(w, r, err.Error(), ErrIssuerUnavailable)
		return
	}

	opts := []oauth2.AuthCodeOption{oidc.Nonce(f.Nonce), oauth2.S256ChallengeOption(f.Verifier)}
	if p.config.MaxAge > 0 {
		opts = append(opts, oauth2.SetAuthURLParam("max_age", strconv.Itoa(int(p.config.MaxAge/time.Second))))
	}
	if p.config.Audience != "" {
		opts = append(opts, oauth2.SetAuthURLParam("audience", p.config.Audience))
	}
	for k, vs := range extra {
		if len(vs) > 0 {
			opts = append(opts, oauth2.SetAuthURLParam(k, vs[0]))
		}
	}

	cookie := &http.Cookie{
		Name:  p.cookie,
		Value: sealed,
		Path:  "/",

		// Lax and not Strict: the browser comes back from the issuer by a
		// redirect that is a top-level GET from another site, which carries a
		// Lax cookie and not a Strict one. Strict would be a flow cookie that
		// is never there when it is needed.
		SameSite: http.SameSiteLaxMode,
		HttpOnly: true,
		Secure:   p.secure,
		MaxAge:   int(PageFlowLifetime / time.Second),
	}
	// Count the final Set-Cookie value, including the name and attributes.
	// A browser that drops this cookie cannot complete the callback.
	if len(cookie.String()) > 4096 {
		p.refuse(w, r, "the return address is too long for the sign-in cookie", ErrPageFlowTooLarge)
		return
	}
	http.SetCookie(w, cookie)
	http.Redirect(w, r, p.oauth(pub).AuthCodeURL(f.State, opts...), http.StatusFound)
}

func (p *Page) oauth(pub *published) *oauth2.Config {
	// Said, not probed: x/oauth2 left to itself tries one way and keeps what
	// worked for the life of the process, so a registration changed under a
	// running app would go on being addressed the old way. And the header is
	// the only place the secret goes -- never the body, never a URL.
	ep := pub.endpoint
	ep.AuthStyle = oauth2.AuthStyleInHeader

	return &oauth2.Config{
		ClientID:     p.config.ClientId,
		ClientSecret: p.secret,
		Endpoint:     ep,
		RedirectURL:  p.redirect,
		Scopes:       p.config.Scopes,
	}
}

// flowOf is the flow cookie a request carries: exactly one of the name, as
// [authsession.Sessions.KeyOf] reads a session.
func (p *Page) flowOf(r *http.Request) string {
	v, n := "", 0
	for _, c := range r.Cookies() {
		if c.Name == p.cookie {
			v, n = c.Value, n+1
		}
	}
	if n != 1 {
		return ""
	}

	return v
}

// issResponse is why an authorization response is not the issuer's by its
// `iss` (RFC 9207), or nothing. One that names an issuer names this one, or it
// is another issuer's response mixed up with ours; and one from an issuer that
// said it always names itself has to, or `iss` was taken off it on the way.
func issResponse(q url.Values, issuer string, pub *published) string {
	switch {
	case q.Has("iss") && q.Get("iss") != issuer:
		return "the response names another issuer"
	case !q.Has("iss") && pub.issInResponse:
		return "the response does not name the issuer, which says it always does"
	}

	return ""
}

func (p *Page) callback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")

	// Cleared whatever follows: a flow is finished once, however it ends.
	http.SetCookie(w, &http.Cookie{Name: p.cookie, Path: "/", MaxAge: -1, HttpOnly: true, Secure: p.secure, SameSite: http.SameSiteLaxMode})

	q := r.URL.Query()
	f, ok := p.open(p.flowOf(r))
	switch {
	case !ok:
		p.refuse(w, r, "no flow in this browser", ErrSignInRefused)
		return
	case p.now().Unix() >= f.Expires:
		p.refuse(w, r, "the flow is older than "+PageFlowLifetime.String(), ErrSignInRefused)
		return
	case subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(f.State)) != 1:
		p.refuse(w, r, "the state is not this browser's flow's", ErrSignInRefused)
		return
	}

	pub, err := p.disc.get(ctx)
	if err != nil {
		p.refuse(w, r, err.Error(), ErrIssuerUnavailable)
		return
	}
	if why := issResponse(q, p.config.Issuer, pub); why != "" {
		p.refuse(w, r, why, ErrSignInRefused)
		return
	}
	switch {
	case q.Get("error") != "":
		no := &Refused{Code: safe(q.Get("error")), Next: f.Next}
		p.refuse(w, r, "the issuer answered "+no.Code, no)
		return
	case q.Get("code") == "":
		p.refuse(w, r, "no code", ErrSignInRefused)
		return
	}

	tok, err := p.oauth(pub).Exchange(p.disc.context(ctx), q.Get("code"), oauth2.VerifierOption(f.Verifier))
	if err != nil {
		why, cause := exchangeFailed(err)
		p.refuse(w, r, why, cause)
		return
	}
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		p.refuse(w, r, "the token response carried no ID token", ErrSignInRefused)
		return
	}
	id, err := p.verify(ctx, pub, raw, tok.AccessToken, f.Nonce)
	if err != nil {
		p.refuse(w, r, err.Error(), ErrSignInRefused)
		return
	}

	v, err := p.session(ctx, PageSignedIn{IdToken: id, Token: tok})
	if err != nil {
		p.refuse(w, r, "the app does not serve this subject", err)
		return
	}
	if v.Held == nil {
		v.Held = map[string]string{}
	}
	v.Held[HeldIdToken] = raw
	if v.DateAuthenticated.IsZero() {
		v.DateAuthenticated, _ = authenticatedDate(id)
	}

	// A session the browser held before is ended rather than left beside the
	// new one: whoever had its key -- set by somebody else, read off a shared
	// machine -- does not go on holding a session after the person signed in.
	if old := p.sessions.KeyOf(r.Header.Values("Cookie")); old != "" {
		_ = p.sessions.End(ctx, old)
	}
	_, c, err := p.sessions.Mint(ctx, v)
	if err != nil {
		if errors.Is(err, authsession.ErrNobody) {
			p.refuse(w, r, "the session names nobody", ErrSignInRefused)
		} else {
			p.refuse(w, r, "no session: "+err.Error(), ErrIssuerUnavailable)
		}
		return
	}
	http.SetCookie(w, c)
	http.Redirect(w, r, f.Next, http.StatusSeeOther)
}

// verify is the ID token checked: go-oidc's checks, and the ones it leaves to
// a relying party.
func (p *Page) verify(ctx context.Context, pub *published, raw, access, nonce string) (*oidc.IDToken, error) {
	// Verifier and not VerifierContext: the provider's one key set, fetched
	// with the client discovery was made with, and kept between sign-ins;
	// VerifierContext makes a key set for each call and fetches it again.
	id, err := pub.provider.Verifier(&oidc.Config{ClientID: p.config.ClientId, Now: p.now}).Verify(ctx, raw)
	if err != nil {
		return nil, fmt.Errorf("the ID token does not verify: %w", err)
	}
	if err := party(id, p.config.ClientId); err != nil {
		return nil, err
	}
	if id.Nonce == "" || subtle.ConstantTimeCompare([]byte(id.Nonce), []byte(nonce)) != 1 {
		return nil, errors.New("the ID token's nonce is not the flow's")
	}
	if id.AccessTokenHash != "" {
		if err := id.VerifyAccessToken(access); err != nil {
			return nil, errors.New("the ID token's at_hash is not the access token's")
		}
	}
	if id.Subject == "" {
		return nil, errors.New("the ID token names nobody")
	}
	if p.config.MaxAge > 0 {
		at, err := authenticatedDate(id)
		if err != nil || at.IsZero() {
			return nil, errors.New("max_age was asked and the ID token has no auth_time")
		}
		// A minute's skew, as go-oidc allows `iat`.
		if p.now().Sub(at) > p.config.MaxAge+time.Minute {
			return nil, errors.New("the sign-in is older than max_age")
		}
	}

	return id, nil
}

// party is OIDC Core §3.1.3.7 items 4 and 5: an ID token for more than one
// audience says which party it was issued to, and one that says so names
// this client. go-oidc checks only that the client is among the audiences.
func party(id *oidc.IDToken, client string) error {
	var c struct {
		Azp *string `json:"azp"`
	}
	if err := id.Claims(&c); err != nil {
		return errors.New("the ID token's claims do not read")
	}
	switch {
	case c.Azp != nil && *c.Azp != client:
		return errors.New("the ID token was issued to another party")
	case c.Azp == nil && len(id.Audience) > 1:
		return errors.New("the ID token names several audiences and not which party it is for")
	}

	return nil
}

// exchangeFailed says why a code was not exchanged, for the log, without what
// the issuer echoed: an error body is the issuer's text and may carry what was
// sent.
func exchangeFailed(err error) (string, error) {
	var re *oauth2.RetrieveError
	if errors.As(err, &re) && (re.Response == nil || re.Response.StatusCode < 500) {
		return "the issuer did not exchange the code: " + retrieved(err), ErrSignInRefused
	}

	return "the issuer did not exchange the code: " + retrieved(err), ErrIssuerUnavailable
}

// retrieved is a token request's failure as a status and an OAuth error code,
// and nothing else of what came back.
func retrieved(err error) string {
	var re *oauth2.RetrieveError
	if !errors.As(err, &re) {
		if errors.Is(err, ErrInsecureIssuer) {
			return ErrInsecureIssuer.Error()
		}
		return "the issuer could not be asked"
	}
	status := 0
	if re.Response != nil {
		status = re.Response.StatusCode
	}

	return fmt.Sprintf("%d %s", status, safe(re.ErrorCode))
}

// safe is a word an issuer sent, kept to what an error code is made of
// (RFC 6749 §5.2), so a log line is not somebody else's text.
func safe(v string) string {
	if len(v) > 64 {
		v = v[:64]
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\\' {
			return '?'
		}
		return r
	}, v)
}

func (p *Page) refuse(w http.ResponseWriter, r *http.Request, why string, err error) {
	p.log.WarnContext(r.Context(), "authoidc: a sign-in did not complete", "why", why)
	p.refused(w, r, err)
}

func refusedPage(w http.ResponseWriter, _ *http.Request, err error) {
	status := http.StatusBadRequest
	text := "The sign-in did not complete. Start again."
	switch {
	case errors.Is(err, ErrPageFlowTooLarge):
		status, text = http.StatusRequestURITooLong, "This address is too long for sign-in. Start from a shorter address."
	case errors.Is(err, ErrIssuerUnavailable):
		status, text = http.StatusBadGateway, "The sign-in service is not answering. Try again in a moment."
	case !errors.Is(err, ErrSignInRefused):
		status, text = http.StatusForbidden, "This account cannot sign in here."
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(text + "\n"))
}

// logout is the two hops: this session ends, and the browser is sent on to
// the issuer to end its own.
//
// Only from this app's own origin, or one [WithPageOrigins] names. The session cookie is Lax, so a POST from
// another site carries none -- but the answer would still clear the cookie in
// the browser, which is a sign-out any page can make happen. A browser says
// where a POST came from in `Origin`, and `Sec-Fetch-Site` where it sends no
// `Origin` or `null`; a request that says neither is not a browser's and has
// `DELETE /session` for itself.
func (p *Page) logout(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")
	if !p.sameOrigin(r) {
		http.Error(w, "a sign-out is posted from this app's own pages", http.StatusForbidden)
		return
	}

	hint := ""
	if key := p.sessions.KeyOf(r.Header.Values("Cookie")); key != "" {
		// Take and not Read: a session that ran out is still the one whose
		// sign-in at the issuer is to be ended.
		if v, err := p.sessions.Take(ctx, key); err == nil {
			hint = v.Held[HeldIdToken]
		}
		http.SetCookie(w, p.sessions.End(ctx, key))
	}

	to := p.origin + p.config.PostLogout
	if hint != "" {
		if pub, err := p.disc.get(ctx); err == nil && pub.endSession != "" {
			if u, err := url.Parse(pub.endSession); err == nil {
				v := u.Query()
				v.Set("client_id", p.config.ClientId)
				v.Set("id_token_hint", hint)
				v.Set("post_logout_redirect_uri", to)
				u.RawQuery = v.Encode()
				to = u.String()
			}
		}
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func (p *Page) sameOrigin(r *http.Request) bool {
	switch o := r.Header.Get("Origin"); o {
	case "", "null":
		// `null` is a browser that does not say, and not only another site's:
		// this app's own form is posted with it under `Referrer-Policy:
		// no-referrer`. A sandboxed frame's is too, so it is not taken for this
		// origin by itself; `Sec-Fetch-Site`, which no page can write, is what
		// tells the two apart.
		return r.Header.Get("Sec-Fetch-Site") == "same-origin"
	default:
		return o == p.origin || slices.Contains(p.others, o)
	}
}

// returnPath is where a browser may be sent after signing in: a path on this
// origin, or "/". Not a URL -- an absolute one is another site, and so is
// `//elsewhere` and `/\elsewhere`, which a browser reads as one. What comes
// back is the path and query as they were written, re-escaped.
func returnPath(v string) string {
	if !strings.HasPrefix(v, "/") || strings.HasPrefix(v, "//") || strings.ContainsAny(v, "\\") {
		return "/"
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return "/"
		}
	}
	u, err := url.Parse(v)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || u.Opaque != "" {
		return "/"
	}
	out := u.EscapedPath()
	if u.RawQuery != "" {
		out += "?" + u.RawQuery
	}
	if !strings.HasPrefix(out, "/") || strings.HasPrefix(out, "//") {
		return "/"
	}

	return out
}
