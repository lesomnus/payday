// Package oidctest is an OpenID Connect issuer for a test: discovery, a key
// set, the authorization code grant with PKCE, the device authorization grant
// (RFC 8628), refresh with rotation, revocation (RFC 7009) and RP-initiated
// logout, on loopback: in the test's own process ([New]), or in one of its own
// for a test that drives a browser ([Start]).
//
// It is the issuer a relying party is tried against -- `authoidc`'s page and
// terminal sign-ins, and an app's own -- so it holds a client to what a real
// issuer holds it to rather than echoing whatever it is sent: a redirect that
// is not registered is refused, a code is spent once and only with the
// verifier its challenge was made from, a confidential client's secret is
// taken from the `Authorization` header and nowhere else, a device code is
// polled no faster than its interval, and a refresh token is spent once. An
// issuer that let any of those through would let a relying party that got one
// wrong pass its tests.
//
// And it misbehaves on request ([Fault]): a token with somebody else's nonce
// or audience, an expired one, one signed with a key it does not publish, an
// ID token where the access token belongs. A relying party's refusals are only
// tested by an issuer that sends what is to be refused.
//
// # Who signs in
//
// Nobody is asked. The authorization endpoint answers at once with a code for
// [Issuer.SignInAs]'s subject, as a browser that was already signed in at the
// issuer would get, so a test drives the whole round trip with an
// `http.Client` that follows redirects. There is no form to sign in with, and a
// request without `prompt=none` is answered with a code whoever is signed in;
// one with it is answered `login_required` while nobody is, which is
// `SignInAs("")`. A device code waits for [Issuer.Approve] -- or for the
// browser to open its verification address, which approves it the same way --
// or approves itself after [Issuer.ApproveAfter] polls.
package oidctest

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
)

// Client is one client the issuer knows.
type Client struct {
	// Id is the client's identifier, and the audience of the ID tokens it is
	// issued.
	Id string

	// Secret makes the client confidential. It authenticates with HTTP Basic
	// (`client_secret_basic`) and only so: a secret in a request body, or in a
	// query string, is refused as `invalid_client`, which is how a relying
	// party that sends it anywhere but the header is caught. Empty is a public
	// client, which names itself by `client_id` in the body and proves nothing.
	Secret string

	// Redirects are the redirect URIs registered for it, compared exactly --
	// no prefix, no wildcard, no loopback port left open. A loopback client
	// (RFC 8252 §7.3) registers `http://127.0.0.1/<path>` and any port is
	// taken for it, which is the one exception the RFC makes and the one this
	// makes.
	Redirects []string

	// PostLogout are the addresses a logout may send the browser back to,
	// compared exactly.
	PostLogout []string

	// Audiences are what the access tokens it is issued may be for: their
	// `aud`. A request names one with `audience`, as Hydra's do, and one it
	// may not ask for is refused; a request that names none gets the first.
	// Empty is the issuer's [Issuer.Resource] alone.
	Audiences []string
}

// Fault is a way for the issuer to misbehave. Each applies to every token it
// issues until [Issuer.Clear].
type Fault int

const (
	// WrongNonce answers an ID token carrying another nonce than the request
	// asked for.
	WrongNonce Fault = iota + 1

	// WrongAudience answers tokens for another client: the ID token's `aud`
	// and `azp`, and the access token's `aud`, name somebody else.
	WrongAudience

	// WrongIssuer answers tokens whose `iss` is not this issuer.
	WrongIssuer

	// WrongParty answers an ID token whose `aud` names the client and another
	// beside it, and whose `azp` -- the party it was issued to -- is the other.
	WrongParty

	// Expired answers tokens that ran out a minute ago.
	Expired

	// SeveralAudiences answers an ID token whose `aud` names the client and
	// another beside it, and that has no `azp` to say which it was issued to.
	SeveralAudiences

	// WrongAccessHash answers an ID token whose `at_hash` is not the access
	// token's.
	WrongAccessHash

	// IdTokenAsAccess answers the ID token in the `access_token` field, and
	// with no `at_hash`, as an issuer does that has no access tokens of its
	// own.
	IdTokenAsAccess

	// NoIdToken answers a token response without an ID token.
	NoIdToken

	// UnknownKey signs with a key the key set does not publish.
	UnknownKey

	// Deny answers an authorization request with `access_denied`, as an issuer
	// does whose user said no, and a device code with the same once it is
	// polled.
	Deny

	// NoIss answers an authorization response without `iss`, though discovery
	// says one is sent (RFC 9207 §3): a response that is not this issuer's,
	// or one an attacker took `iss` off. With [Issuer.AnnounceIss] false it is
	// an issuer from before RFC 9207 instead.
	NoIss
)

// Issuer is the issuer, and its server.
type Issuer struct {
	// URL is the issuer identifier, and where it is served: what a relying
	// party is configured with and what every `iss` says.
	URL string

	// Resource is the audience of an access token issued to a client that
	// names none of its own ([Client.Audience]). "api" unless set before the
	// first token.
	Resource string

	srv *httptest.Server

	mu       sync.Mutex
	clients  map[string]Client
	keys     []signer // published; the last signs
	unknown  signer   // never published, for UnknownKey
	faults   map[Fault]bool
	subject  string
	claims   map[string]any
	authTime time.Time
	lifetime time.Duration
	interval int
	approveN int
	slowDown int
	now      func() time.Time
	reuse    bool
	quietIss bool
	keep     bool
	untyped  bool

	codes   map[string]*grant
	devices map[string]*device // by device code
	users   map[string]*device // by user code
	refresh map[string]*refresh
	revoked map[string]bool // jti of an access token, or a refresh token
	family  map[string]bool // refresh families ended

	intercept func(http.ResponseWriter, *http.Request) bool

	authorizations []url.Values
	deviceAsks     []url.Values
	tokenRequests  []Request
	revocations    []url.Values
	logouts        []url.Values
	polls          int
	keyFetches     int
}

// Request is one request to the token endpoint, as it arrived.
type Request struct {
	// Form is the body. A confidential client's secret is never in it, or the
	// request was refused.
	Form url.Values

	// Basic is the client the `Authorization` header named, and empty when it
	// named none.
	Basic string
}

type signer struct {
	kid string
	key *rsa.PrivateKey
}

// grant is one authorization code, and what it is held to: the client and
// redirect it was issued for, the challenge its verifier has to meet, and what
// the tokens it buys carry.
type grant struct {
	client    string
	redirect  string
	challenge string
	nonce     string
	scope     string
	resource  string
	subject   string
	authTime  time.Time
	spent     bool
	families  []string
}

type device struct {
	code     string
	user     string
	client   string
	scope    string
	resource string
	expires  time.Time
	approved string // the subject, once approved
	denied   bool
	last     time.Time
	interval int
	polls    int
	approveN int
	done     bool
}

type refresh struct {
	client   string
	scope    string
	resource string
	subject  string
	authTime time.Time
	family   string
	spent    bool
}

// New stands an issuer up on loopback over plain HTTP, closed when the test
// ends. A relying party that refuses an issuer that is not HTTPS takes one on
// a loopback address, which is what this is; [NewTLS] is the other.
func New(t testing.TB) *Issuer {
	t.Helper()
	is := must(t)
	is.srv = httptest.NewServer(is.handler())
	is.URL = is.srv.URL
	t.Cleanup(is.srv.Close)

	return is
}

// NewTLS is [New] over HTTPS, under a certificate [Issuer.HTTPClient] trusts
// and nothing else does.
func NewTLS(t testing.TB) *Issuer {
	t.Helper()
	is := must(t)
	is.srv = httptest.NewTLSServer(is.handler())
	is.URL = is.srv.URL
	t.Cleanup(is.srv.Close)

	return is
}

// Start stands an issuer up at an address, for a test whose issuer is a process
// of its own: a browser test's, which signs in through it from outside. It is
// [New] without a test to end it, so [Issuer.Close] does. What the test says to
// it as it goes, [Issuer.SignInAs] say, is through a control of the test's own.
//
// The address is a loopback IP and a port, `127.0.0.1:5556` or `[::1]:0`, and
// anything else is refused. This issuer signs in whoever it is told to and asks
// nobody for a password, so an app that trusts it lets in everybody who can
// reach it: it must not be reachable from another machine. A name is refused
// too, `localhost` among them, since what it leads to is the resolver's to say.
func Start(addr string) (*Issuer, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("oidctest: %w", err)
	}
	if !net.ParseIP(host).IsLoopback() {
		return nil, fmt.Errorf("oidctest: %q is not a loopback address: a fake issuer signs in anybody and must not be reachable; use 127.0.0.1 or [::1]", addr)
	}
	is, err := build()
	if err != nil {
		return nil, fmt.Errorf("oidctest: %w", err)
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("oidctest: %w", err)
	}

	// Before it serves: whoever waits for a port it chose is asking already, and
	// is told this address.
	is.URL = "http://" + l.Addr().String()
	is.srv = &httptest.Server{Listener: l, Config: &http.Server{Handler: is.handler()}}
	is.srv.Start()

	return is, nil
}

// Close stops serving. One from [New] or [NewTLS] is closed when its test ends.
func (is *Issuer) Close() { is.srv.Close() }

func must(t testing.TB) *Issuer {
	t.Helper()
	is, err := build()
	if err != nil {
		t.Fatalf("oidctest: %v", err)
	}

	return is
}

func build() (*Issuer, error) {
	is := &Issuer{
		Resource: "api",
		clients:  map[string]Client{},
		faults:   map[Fault]bool{},
		subject:  "subject",
		lifetime: 5 * time.Minute,
		interval: 1,
		now:      time.Now,
		reuse:    true,
		codes:    map[string]*grant{},
		devices:  map[string]*device{},
		users:    map[string]*device{},
		refresh:  map[string]*refresh{},
		revoked:  map[string]bool{},
		family:   map[string]bool{},
	}
	k, err := newSigner()
	if err != nil {
		return nil, err
	}
	is.keys = []signer{k}
	if is.unknown, err = newSigner(); err != nil {
		return nil, err
	}

	return is, nil
}

// 2048 because go-jose refuses less, and RS256 because it is what every
// relying party accepts without being told the algorithm.
func newSigner() (signer, error) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return signer{}, err
	}

	return signer{kid: random(), key: k}, nil
}

// HTTPClient is a client that trusts this issuer's certificate, for an issuer
// from [NewTLS]; for any other it is an ordinary client.
func (is *Issuer) HTTPClient() *http.Client { return is.srv.Client() }

// Register makes a client known, or replaces what was known of it.
func (is *Issuer) Register(c Client) {
	is.mu.Lock()
	defer is.mu.Unlock()
	is.clients[c.Id] = c
}

// SignInAs is who signs in from now on: the `sub` of every token, until said
// otherwise. "subject" when nothing was said. Empty is nobody: an authorization
// request with `prompt=none` is then answered `login_required`, and one without
// it a code whose tokens name nobody, there being no form to sign in with. A
// logout here does not change who it is.
func (is *Issuer) SignInAs(subject string) {
	is.mu.Lock()
	defer is.mu.Unlock()
	is.subject = subject
}

// Claims are carried by every ID token from now on, beside the ones the
// issuer writes; a claim here wins over the issuer's own.
func (is *Issuer) Claims(claims map[string]any) {
	is.mu.Lock()
	defer is.mu.Unlock()
	is.claims = claims
}

// SignedInAt is when the issuer remembers the person signing in: the
// `auth_time` of what it issues from now on, as an issuer answers whose
// browser session is older than the request. Zero, the default, is the moment
// of each request.
func (is *Issuer) SignedInAt(at time.Time) {
	is.mu.Lock()
	defer is.mu.Unlock()
	is.authTime = at
}

// Lifetime is how long the tokens it issues from now on are good for: five
// minutes unless said.
func (is *Issuer) Lifetime(d time.Duration) {
	is.mu.Lock()
	defer is.mu.Unlock()
	is.lifetime = d
}

// Interval is the polling interval, in seconds, a device code is issued with:
// 1 unless said. RFC 8628 has no smaller one.
func (is *Issuer) Interval(seconds int) {
	is.mu.Lock()
	defer is.mu.Unlock()
	is.interval = seconds
}

// ApproveAfter makes a device code issued from now on approve itself, as
// [Issuer.SignInAs]'s subject, at its n-th poll: the person who is slow to
// type the code. Zero, the default, waits for [Issuer.Approve].
func (is *Issuer) ApproveAfter(polls int) {
	is.mu.Lock()
	defer is.mu.Unlock()
	is.approveN = polls
}

// SlowDown answers the next n polls of any device code with `slow_down`,
// however long the client waited.
func (is *Issuer) SlowDown(n int) {
	is.mu.Lock()
	defer is.mu.Unlock()
	is.slowDown = n
}

// RefreshReuseEndsFamily is whether a refresh token presented a second time
// ends every token rotated from the same sign-in, which is what an issuer that
// detects reuse does (RFC 9700 §4.14.2) and the default. False only refuses
// the second presentation.
func (is *Issuer) RefreshReuseEndsFamily(v bool) {
	is.mu.Lock()
	defer is.mu.Unlock()
	is.reuse = v
}

// AnnounceIss is whether discovery says
// `authorization_response_iss_parameter_supported`, which binds a relying
// party to refuse an authorization response without `iss` (RFC 9207 §2.4).
// True unless said.
func (is *Issuer) AnnounceIss(v bool) {
	is.mu.Lock()
	defer is.mu.Unlock()
	is.quietIss = !v
}

// KeepRefreshToken is whether a refresh answers no new refresh token and the
// one presented stays good, as an issuer does that does not rotate them (RFC
// 6749 §6 lets it). False, the default, rotates: each refresh answers a new
// refresh token and spends the one presented.
func (is *Issuer) KeepRefreshToken(v bool) {
	is.mu.Lock()
	defer is.mu.Unlock()
	is.keep = v
}

// UntypedAccessToken is whether the access tokens it issues from now on are
// shaped as Ory Hydra's: typed `JWT` rather than at+jwt, `aud` an array, the
// scopes in an `scp` array and no `scope`, an empty `ext` and an `nbf`, and no
// `auth_time`. An API reads them with authoidc's `Config.UntypedAccessToken`,
// and refuses them without it. False, the default, is the RFC 9068 profile.
func (is *Issuer) UntypedAccessToken(v bool) {
	is.mu.Lock()
	defer is.mu.Unlock()
	is.untyped = v
}

// Clock replaces the issuer's clock, which stamps `iat`, `exp` and
// `auth_time` and expires device codes.
func (is *Issuer) Clock(now func() time.Time) {
	is.mu.Lock()
	defer is.mu.Unlock()
	is.now = now
}

// Fault makes the issuer misbehave in each of these ways, from now on.
func (is *Issuer) Fault(fs ...Fault) {
	is.mu.Lock()
	defer is.mu.Unlock()
	for _, f := range fs {
		is.faults[f] = true
	}
}

// Clear ends every [Fault].
func (is *Issuer) Clear() {
	is.mu.Lock()
	defer is.mu.Unlock()
	is.faults = map[Fault]bool{}
}

// Rotate makes a new signing key and publishes it beside the old ones, which
// stay published until [Issuer.Retire]. What it issues from now on is signed
// with the new one, under a `kid` a relying party has not seen.
func (is *Issuer) Rotate() {
	k, err := newSigner()
	if err != nil {
		panic(err)
	}
	is.mu.Lock()
	defer is.mu.Unlock()
	is.keys = append(is.keys, k)
}

// Retire stops publishing every key but the one that signs.
func (is *Issuer) Retire() {
	is.mu.Lock()
	defer is.mu.Unlock()
	is.keys = is.keys[len(is.keys)-1:]
}

// Intercept is asked about every request before the issuer answers it, and
// answers it instead when it says true: a stall, an answer too large, a status
// of a test's choosing. Nil, the default, intercepts nothing.
func (is *Issuer) Intercept(f func(w http.ResponseWriter, r *http.Request) bool) {
	is.mu.Lock()
	defer is.mu.Unlock()
	is.intercept = f
}

// Approve approves a device code by the user code it was shown with, as
// [Issuer.SignInAs]'s subject, and says whether there was one waiting. An
// empty user code is the newest one waiting.
func (is *Issuer) Approve(user string) bool {
	is.mu.Lock()
	defer is.mu.Unlock()
	d := is.waiting(user)
	if d == nil {
		return false
	}
	d.approved = is.subject

	return true
}

// Refuse turns a device code away by its user code, as [Issuer.Approve] finds
// it.
func (is *Issuer) Refuse(user string) bool {
	is.mu.Lock()
	defer is.mu.Unlock()
	d := is.waiting(user)
	if d == nil {
		return false
	}
	d.denied = true

	return true
}

func (is *Issuer) waiting(user string) *device {
	if user != "" {
		d := is.users[user]
		if d == nil || d.done || d.approved != "" || d.denied {
			return nil
		}
		return d
	}
	var newest *device
	for _, d := range is.users {
		if d.done || d.approved != "" || d.denied {
			continue
		}
		if newest == nil || d.expires.After(newest.expires) {
			newest = d
		}
	}

	return newest
}

// Authorizations are the authorization requests it was sent, in order.
func (is *Issuer) Authorizations() []url.Values {
	is.mu.Lock()
	defer is.mu.Unlock()
	return slices.Clone(is.authorizations)
}

// DeviceAuthorizations are the device authorization requests it was sent.
func (is *Issuer) DeviceAuthorizations() []url.Values {
	is.mu.Lock()
	defer is.mu.Unlock()
	return slices.Clone(is.deviceAsks)
}

// TokenRequests are the requests its token endpoint was sent, refused ones
// included.
func (is *Issuer) TokenRequests() []Request {
	is.mu.Lock()
	defer is.mu.Unlock()
	return slices.Clone(is.tokenRequests)
}

// Revocations are the revocation requests it was sent.
func (is *Issuer) Revocations() []url.Values {
	is.mu.Lock()
	defer is.mu.Unlock()
	return slices.Clone(is.revocations)
}

// Logouts are the requests its end-session endpoint was sent.
func (is *Issuer) Logouts() []url.Values {
	is.mu.Lock()
	defer is.mu.Unlock()
	return slices.Clone(is.logouts)
}

// Polls is how many times a device code was polled for, all codes together.
func (is *Issuer) Polls() int {
	is.mu.Lock()
	defer is.mu.Unlock()
	return is.polls
}

// KeyFetches is how many times the key set was fetched, for a test of what a
// verifier keeps and how often it asks. One that [Issuer.Intercept] answered is
// not counted.
func (is *Issuer) KeyFetches() int {
	is.mu.Lock()
	defer is.mu.Unlock()
	return is.keyFetches
}

// Sign is a token of exactly these claims, under this protected `typ`, signed
// with the key that signs now: no `iss`, no `exp`, nothing filled in, and
// nothing kept of it. Of the faults, [UnknownKey] applies. It panics where the
// claims do not write as JSON.
func (is *Issuer) Sign(typ string, claims map[string]any) string {
	is.mu.Lock()
	defer is.mu.Unlock()
	v, err := is.sign(typ, claims)
	if err != nil {
		panic(fmt.Sprintf("oidctest: %v", err))
	}

	return v
}

// Live says whether a refresh token would still be taken.
func (is *Issuer) Live(token string) bool {
	is.mu.Lock()
	defer is.mu.Unlock()
	r := is.refresh[token]

	return r != nil && !r.spent && !is.revoked[token] && !is.family[r.family]
}

// Revoked says whether a token was revoked: a refresh token by its value, an
// access token by its `jti` or its value.
func (is *Issuer) Revoked(token string) bool {
	is.mu.Lock()
	defer is.mu.Unlock()
	if is.revoked[token] {
		return true
	}
	if r := is.refresh[token]; r != nil && is.family[r.family] {
		return true
	}
	if jti, ok := jtiOf(token); ok {
		return is.revoked[jti]
	}

	return false
}

// Paths on the server. Discovery names them; a relying party has no reason to.
const (
	pathAuthorize = "/authorize"
	pathToken     = "/token"
	pathKeys      = "/keys"
	pathDevice    = "/device_authorization"
	pathVerify    = "/device"
	pathRevoke    = "/revoke"
	pathEnd       = "/end_session"
)

func (is *Issuer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", is.discovery)
	mux.HandleFunc("GET "+pathKeys, is.jwks)
	mux.HandleFunc("GET "+pathAuthorize, is.authorize)
	mux.HandleFunc("POST "+pathToken, is.token)
	mux.HandleFunc("POST "+pathDevice, is.deviceAuthorize)
	mux.HandleFunc("GET "+pathVerify, is.verify)
	mux.HandleFunc("POST "+pathRevoke, is.revoke)
	mux.HandleFunc("GET "+pathEnd, is.endSession)
	mux.HandleFunc("POST "+pathEnd, is.endSession)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		is.mu.Lock()
		f := is.intercept
		is.mu.Unlock()
		if f != nil && f(w, r) {
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (is *Issuer) discovery(w http.ResponseWriter, _ *http.Request) {
	is.mu.Lock()
	announce := !is.quietIss
	is.mu.Unlock()
	reply(w, http.StatusOK, map[string]any{
		"authorization_response_iss_parameter_supported": announce,
		"issuer":                                     is.URL,
		"authorization_endpoint":                     is.URL + pathAuthorize,
		"token_endpoint":                             is.URL + pathToken,
		"jwks_uri":                                   is.URL + pathKeys,
		"device_authorization_endpoint":              is.URL + pathDevice,
		"revocation_endpoint":                        is.URL + pathRevoke,
		"end_session_endpoint":                       is.URL + pathEnd,
		"response_types_supported":                   []string{"code"},
		"subject_types_supported":                    []string{"public"},
		"id_token_signing_alg_values_supported":      []string{"RS256"},
		"code_challenge_methods_supported":           []string{"S256"},
		"token_endpoint_auth_methods_supported":      []string{"client_secret_basic", "none"},
		"revocation_endpoint_auth_methods_supported": []string{"client_secret_basic", "none"},
		"grant_types_supported": []string{
			"authorization_code", "refresh_token", "urn:ietf:params:oauth:grant-type:device_code",
		},
		"scopes_supported": []string{"openid", "offline_access", "offline", "profile", "email"},
	})
}

func (is *Issuer) jwks(w http.ResponseWriter, _ *http.Request) {
	is.mu.Lock()
	is.keyFetches++
	ks := jose.JSONWebKeySet{}
	for _, k := range is.keys {
		ks.Keys = append(ks.Keys, jose.JSONWebKey{Key: &k.key.PublicKey, KeyID: k.kid, Algorithm: string(jose.RS256), Use: "sig"})
	}
	is.mu.Unlock()
	reply(w, http.StatusOK, ks)
}

// authorize answers at once, by redirecting back with a code or an error, as
// an issuer whose browser is already signed in does. What it cannot redirect
// back to -- an unknown client, a redirect that is not registered -- it answers
// with a 400 and no redirect, as RFC 6749 §4.1.2.1 has it: a redirect there
// would be an open redirect on the issuer.
func (is *Issuer) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	is.mu.Lock()
	defer is.mu.Unlock()
	is.authorizations = append(is.authorizations, q)

	c, ok := is.clients[q.Get("client_id")]
	if !ok {
		http.Error(w, "unknown client", http.StatusBadRequest)
		return
	}
	redirect := q.Get("redirect_uri")
	if !registered(c.Redirects, redirect) {
		http.Error(w, "the redirect_uri is not registered for this client", http.StatusBadRequest)
		return
	}
	back := func(v url.Values) {
		u, _ := url.Parse(redirect)
		if s := q.Get("state"); s != "" {
			v.Set("state", s)
		}
		if !is.faults[NoIss] {
			v.Set("iss", is.URL) // RFC 9207
		}
		u.RawQuery = v.Encode()
		http.Redirect(w, r, u.String(), http.StatusFound)
	}
	refuse := func(code, why string) { back(url.Values{"error": {code}, "error_description": {why}}) }

	switch {
	case q.Get("response_type") != "code":
		refuse("unsupported_response_type", "only code")
		return
	case !slices.Contains(strings.Fields(q.Get("scope")), "openid"):
		refuse("invalid_scope", "openid is required")
		return
	case q.Get("code_challenge") == "" || q.Get("code_challenge_method") != "S256":
		// PKCE for every client, confidential ones too (RFC 9700 §2.1.1), and
		// S256 only: `plain` sends the verifier itself through the browser.
		refuse("invalid_request", "a code_challenge by S256 is required")
		return
	case is.faults[Deny]:
		refuse("access_denied", "the person said no")
		return
	case is.subject == "" && slices.Contains(strings.Fields(q.Get("prompt")), "none"):
		// OIDC Core §3.1.2.6: it may ask nobody, and there is nobody.
		refuse("login_required", "nobody is signed in")
		return
	}
	resource, ok := is.resourceOf(c, q.Get("audience"))
	if !ok {
		refuse("invalid_request", "this client may not ask for that audience")
		return
	}

	code := random()
	is.codes[code] = &grant{
		client:    c.Id,
		redirect:  redirect,
		challenge: q.Get("code_challenge"),
		nonce:     q.Get("nonce"),
		scope:     q.Get("scope"),
		resource:  resource,
		subject:   is.subject,
		authTime:  is.signedIn(),
	}
	back(url.Values{"code": {code}})
}

// registered is an exact match, or a loopback redirect whose port is the one
// part allowed to differ (RFC 8252 §7.3).
func registered(uris []string, v string) bool {
	if slices.Contains(uris, v) {
		return true
	}
	u, err := url.Parse(v)
	if err != nil || u.Scheme != "http" {
		return false
	}
	h := u.Hostname()
	if h != "127.0.0.1" && h != "::1" {
		return false
	}
	bare := *u
	bare.Host = h
	if h == "::1" {
		bare.Host = "[::1]"
	}

	return slices.Contains(uris, bare.String())
}

// resourceOf is the audience an access token for this client is issued for:
// the one asked for if the client may ask for it, else its first.
func (is *Issuer) resourceOf(c Client, asked string) (string, bool) {
	allowed := c.Audiences
	if len(allowed) == 0 {
		allowed = []string{is.Resource}
	}
	if asked == "" {
		return allowed[0], true
	}

	return asked, slices.Contains(allowed, asked)
}

func (is *Issuer) signedIn() time.Time {
	if !is.authTime.IsZero() {
		return is.authTime
	}
	return is.now()
}

// client is who a request to the token, revocation or device endpoint is
// from. A confidential client proves it in the header and only there.
func (is *Issuer) client(r *http.Request) (Client, string, bool) {
	if r.URL.Query().Has("client_secret") {
		return Client{}, "a client secret does not go in a URL", false
	}
	if r.PostForm.Has("client_secret") {
		return Client{}, "this issuer takes a client secret in the Authorization header only", false
	}
	if id, secret, ok := r.BasicAuth(); ok {
		// RFC 6749 §2.3.1: both halves are form-encoded before they are joined.
		id, err1 := url.QueryUnescape(id)
		secret, err2 := url.QueryUnescape(secret)
		c, known := is.clients[id]
		if err1 != nil || err2 != nil || !known || c.Secret == "" ||
			subtle.ConstantTimeCompare([]byte(secret), []byte(c.Secret)) != 1 {
			return Client{}, "the client did not authenticate", false
		}
		if body := r.PostForm.Get("client_id"); body != "" && body != id {
			return Client{}, "two clients named", false
		}
		return c, "", true
	}
	c, known := is.clients[r.PostForm.Get("client_id")]
	if !known {
		return Client{}, "unknown client", false
	}
	if c.Secret != "" {
		return Client{}, "a confidential client authenticates in the Authorization header", false
	}

	return c, "", true
}

func (is *Issuer) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "the body does not parse")
		return
	}
	is.mu.Lock()
	defer is.mu.Unlock()
	basic, _, _ := r.BasicAuth()
	is.tokenRequests = append(is.tokenRequests, Request{Form: cloneValues(r.PostForm), Basic: basic})

	c, why, ok := is.client(r)
	if !ok {
		oauthError(w, http.StatusUnauthorized, "invalid_client", why)
		return
	}

	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		is.exchange(w, r, c)
	case "refresh_token":
		is.refreshed(w, r, c)
	case "urn:ietf:params:oauth:grant-type:device_code":
		is.polled(w, r, c)
	default:
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type", "")
	}
}

func (is *Issuer) exchange(w http.ResponseWriter, r *http.Request, c Client) {
	g := is.codes[r.PostForm.Get("code")]
	switch {
	case g == nil || g.client != c.Id:
		oauthError(w, http.StatusBadRequest, "invalid_grant", "no such code")
		return
	case g.spent:
		// RFC 6749 §4.1.2: a code used twice is an attack, and what it bought
		// the first time is ended with it.
		for _, f := range g.families {
			is.family[f] = true
		}
		oauthError(w, http.StatusBadRequest, "invalid_grant", "the code was used")
		return
	}
	g.spent = true
	if r.PostForm.Get("redirect_uri") != g.redirect {
		oauthError(w, http.StatusBadRequest, "invalid_grant", "the redirect_uri is not the one the code was issued for")
		return
	}
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	if subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(g.challenge)) != 1 {
		oauthError(w, http.StatusBadRequest, "invalid_grant", "the code_verifier does not meet the code_challenge")
		return
	}

	family := random()
	g.families = append(g.families, family)
	is.issue(w, c, g.subject, g.scope, g.resource, g.nonce, g.authTime, family, true)
}

func (is *Issuer) refreshed(w http.ResponseWriter, r *http.Request, c Client) {
	token := r.PostForm.Get("refresh_token")
	v := is.refresh[token]
	switch {
	case v == nil || v.client != c.Id || is.revoked[token] || is.family[v.family]:
		oauthError(w, http.StatusBadRequest, "invalid_grant", "no such refresh token")
		return
	case v.spent:
		if is.reuse {
			is.family[v.family] = true
		}
		oauthError(w, http.StatusBadRequest, "invalid_grant", "the refresh token was used")
		return
	}
	v.spent = !is.keep
	scope := v.scope
	if s := r.PostForm.Get("scope"); s != "" {
		// Narrower or the same, never wider (RFC 6749 §6).
		for _, x := range strings.Fields(s) {
			if !slices.Contains(strings.Fields(v.scope), x) {
				oauthError(w, http.StatusBadRequest, "invalid_scope", "wider than the grant")
				return
			}
		}
		scope = s
	}
	is.issue(w, c, v.subject, scope, v.resource, "", v.authTime, v.family, !is.keep)
}

func (is *Issuer) polled(w http.ResponseWriter, r *http.Request, c Client) {
	is.polls++
	d := is.devices[r.PostForm.Get("device_code")]
	if d == nil || d.client != c.Id || d.done {
		oauthError(w, http.StatusBadRequest, "invalid_grant", "no such device code")
		return
	}
	now := is.now()
	if !now.Before(d.expires) {
		oauthError(w, http.StatusBadRequest, "expired_token", "")
		return
	}
	early := !d.last.IsZero() && now.Sub(d.last) < time.Duration(d.interval)*time.Second
	d.last = now
	if is.slowDown > 0 || early {
		if is.slowDown > 0 {
			is.slowDown--
		}
		// RFC 8628 §3.5: and the interval is five seconds longer from now on,
		// for this code, which is what a client is held to.
		d.interval += 5
		oauthError(w, http.StatusBadRequest, "slow_down", "")
		return
	}
	d.polls++
	if d.approveN > 0 && d.polls >= d.approveN && d.approved == "" && !d.denied {
		d.approved = is.subject
	}
	switch {
	case d.denied || is.faults[Deny]:
		d.done = true
		oauthError(w, http.StatusBadRequest, "access_denied", "")
		return
	case d.approved == "":
		oauthError(w, http.StatusBadRequest, "authorization_pending", "")
		return
	}
	d.done = true
	is.issue(w, c, d.approved, d.scope, d.resource, "", is.signedIn(), random(), true)
}

// deviceAuthorize starts a device grant. RFC 8628 §3.1 gives the request two
// parameters, `client_id` and `scope`, and Hydra a third, `audience`; anything
// an authorization request takes besides -- `max_age`, `prompt`, `nonce` -- is
// refused here, because a client
// that sends one believes it has asked for something the grant cannot give.
// `max_age` above all: a device grant cannot demand a fresh sign-in, so the
// person approving it may have signed in at the issuer long ago, and what it
// mints says so in `auth_time`.
func (is *Issuer) deviceAuthorize(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "the body does not parse")
		return
	}
	is.mu.Lock()
	defer is.mu.Unlock()
	is.deviceAsks = append(is.deviceAsks, cloneValues(r.PostForm))

	c, why, ok := is.client(r)
	if !ok {
		oauthError(w, http.StatusUnauthorized, "invalid_client", why)
		return
	}
	for k := range r.PostForm {
		if k != "client_id" && k != "scope" && k != "audience" {
			oauthError(w, http.StatusBadRequest, "invalid_request", k+" is not a device authorization parameter")
			return
		}
	}
	if !slices.Contains(strings.Fields(r.PostForm.Get("scope")), "openid") {
		oauthError(w, http.StatusBadRequest, "invalid_scope", "openid is required")
		return
	}
	resource, ok := is.resourceOf(c, r.PostForm.Get("audience"))
	if !ok {
		oauthError(w, http.StatusBadRequest, "invalid_request", "this client may not ask for that audience")
		return
	}

	d := &device{
		code:     random(),
		user:     userCode(),
		client:   c.Id,
		scope:    r.PostForm.Get("scope"),
		resource: resource,
		expires:  is.now().Add(10 * time.Minute),
		interval: is.interval,
		approveN: is.approveN,
	}
	is.devices[d.code] = d
	is.users[d.user] = d
	reply(w, http.StatusOK, map[string]any{
		"device_code":               d.code,
		"user_code":                 d.user,
		"verification_uri":          is.URL + pathVerify,
		"verification_uri_complete": is.URL + pathVerify + "?user_code=" + url.QueryEscape(d.user),
		"expires_in":                600,
		"interval":                  d.interval,
	})
}

// verify is the page a person opens to approve a device code: opening it with
// the code approves it, as [Issuer.SignInAs]'s subject.
func (is *Issuer) verify(w http.ResponseWriter, r *http.Request) {
	user := r.URL.Query().Get("user_code")
	if user == "" || !is.Approve(user) {
		http.Error(w, "no such code waiting", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("approved\n"))
}

// revoke is RFC 7009: 200 for a token it knows and for one it does not, since
// telling them apart says which strings were tokens. A refresh token ends with
// every token rotated from the same sign-in.
func (is *Issuer) revoke(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "the body does not parse")
		return
	}
	is.mu.Lock()
	defer is.mu.Unlock()
	is.revocations = append(is.revocations, cloneValues(r.PostForm))

	c, why, ok := is.client(r)
	if !ok {
		oauthError(w, http.StatusUnauthorized, "invalid_client", why)
		return
	}
	token := r.PostForm.Get("token")
	if v := is.refresh[token]; v != nil && v.client == c.Id {
		is.revoked[token] = true
		is.family[v.family] = true
	} else if jti, ok := jtiOf(token); ok {
		is.revoked[jti] = true
	}
	w.WriteHeader(http.StatusOK)
}

// endSession is RP-initiated logout 1.0. It sends the browser back only to an
// address registered for the client the request is from, and knows the client
// from `id_token_hint` -- one it signed, expired or not -- or from
// `client_id`. With neither, or with an address it does not know, it shows its
// own page and redirects nowhere.
func (is *Issuer) endSession(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "the request does not parse", http.StatusBadRequest)
		return
	}
	is.mu.Lock()
	defer is.mu.Unlock()
	is.logouts = append(is.logouts, cloneValues(r.Form))

	client := r.Form.Get("client_id")
	if hint := r.Form.Get("id_token_hint"); hint != "" {
		aud, ok := is.audienceOf(hint)
		if !ok || (client != "" && client != aud) {
			http.Error(w, "the id_token_hint is not one this issuer gave that client", http.StatusBadRequest)
			return
		}
		client = aud
	}
	back := r.Form.Get("post_logout_redirect_uri")
	c, known := is.clients[client]
	if back == "" || !known || !slices.Contains(c.PostLogout, back) {
		if back != "" {
			http.Error(w, "the post_logout_redirect_uri is not registered for this client", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("signed out\n"))
		return
	}
	u, _ := url.Parse(back)
	if s := r.Form.Get("state"); s != "" {
		v := u.Query()
		v.Set("state", s)
		u.RawQuery = v.Encode()
	}
	http.Redirect(w, r, u.String(), http.StatusSeeOther)
}

// audienceOf is the client an ID token this issuer signed was for, read
// without regard to its expiry: a hint is a hint after the token ran out.
func (is *Issuer) audienceOf(raw string) (string, bool) {
	sig, err := jose.ParseSigned(raw, []jose.SignatureAlgorithm{jose.RS256})
	if err != nil || len(sig.Signatures) != 1 {
		return "", false
	}
	for _, k := range is.keys {
		if k.kid != sig.Signatures[0].Header.KeyID {
			continue
		}
		b, err := sig.Verify(&k.key.PublicKey)
		if err != nil {
			return "", false
		}
		var c struct {
			Iss string `json:"iss"`
			Aud any    `json:"aud"`
		}
		if json.Unmarshal(b, &c) != nil || c.Iss != is.URL {
			return "", false
		}
		switch v := c.Aud.(type) {
		case string:
			return v, true
		case []any:
			if len(v) == 1 {
				s, ok := v[0].(string)
				return s, ok
			}
		}
		return "", false
	}

	return "", false
}

// issue answers a token response: an access token in the RFC 9068 profile, or
// Hydra's with [Issuer.UntypedAccessToken], an ID token, and with
// `offline_access` -- or Hydra's `offline` -- a refresh token, each bent by
// whatever [Fault] is on.
func (is *Issuer) issue(w http.ResponseWriter, c Client, subject, scope, resource, nonce string, authTime time.Time, family string, refreshes bool) {
	now := is.now()
	exp := now.Add(is.lifetime)
	iat := now
	if is.faults[Expired] {
		iat, exp = now.Add(-10*time.Minute), now.Add(-time.Minute)
	}
	iss := is.URL
	if is.faults[WrongIssuer] {
		iss = is.URL + "/elsewhere"
	}
	aud, azp := []string{c.Id}, c.Id
	switch {
	case is.faults[WrongAudience]:
		aud, azp, resource = []string{"somebody-else"}, "somebody-else", "somebody-else"
	case is.faults[WrongParty]:
		aud, azp = []string{c.Id, "somebody-else"}, "somebody-else"
	case is.faults[SeveralAudiences]:
		aud, azp = []string{c.Id, "somebody-else"}, ""
	}

	jti := random()
	typ, at := "at+jwt", map[string]any{
		"iss": iss, "sub": subject, "aud": resource, "client_id": c.Id, "jti": jti,
		"scope": scope, "iat": iat.Unix(), "exp": exp.Unix(), "auth_time": authTime.Unix(),
	}
	if is.untyped {
		// Hydra v26's, claim for claim, as payday#487 records one: no
		// `auth_time`, which it writes in ID tokens alone. No scope is `[]`.
		typ, at = "JWT", map[string]any{
			"iss": iss, "sub": subject, "aud": []string{resource}, "client_id": c.Id, "jti": jti,
			"scp": append([]string{}, strings.Fields(scope)...), "ext": map[string]any{},
			"iat": iat.Unix(), "nbf": iat.Unix(), "exp": exp.Unix(),
		}
	}
	access, err := is.sign(typ, at)
	if err != nil {
		oauthError(w, http.StatusInternalServerError, "server_error", err.Error())
		return
	}

	claims := map[string]any{
		"iss": iss, "sub": subject, "aud": aud,
		"iat": iat.Unix(), "exp": exp.Unix(), "auth_time": authTime.Unix(),
		"at_hash": accessHash(access),
	}
	if azp != "" {
		claims["azp"] = azp
	}
	if nonce != "" {
		claims["nonce"] = nonce
	}
	if is.faults[WrongNonce] {
		claims["nonce"] = "not-" + nonce
	}
	if is.faults[WrongAccessHash] {
		claims["at_hash"] = accessHash(access + "x")
	}
	if is.faults[IdTokenAsAccess] {
		// An issuer with no access tokens of its own has none to hash.
		delete(claims, "at_hash")
	}
	for k, v := range is.claims {
		claims[k] = v
	}
	id, err := is.sign("JWT", claims)
	if err != nil {
		oauthError(w, http.StatusInternalServerError, "server_error", err.Error())
		return
	}

	res := map[string]any{
		"access_token": access,
		"token_type":   "Bearer",
		"expires_in":   int(time.Until(exp).Seconds()),
		"scope":        scope,
	}
	if is.faults[Expired] {
		res["expires_in"] = 0
	}
	if !is.faults[NoIdToken] {
		res["id_token"] = id
	}
	if is.faults[IdTokenAsAccess] {
		res["access_token"] = id
	}
	if fs := strings.Fields(scope); refreshes && (slices.Contains(fs, "offline_access") || slices.Contains(fs, "offline")) {
		rt := random()
		is.refresh[rt] = &refresh{client: c.Id, scope: scope, resource: resource, subject: subject, authTime: authTime, family: family}
		res["refresh_token"] = rt
	}
	w.Header().Set("Cache-Control", "no-store")
	reply(w, http.StatusOK, res)
}

func (is *Issuer) sign(typ string, claims map[string]any) (string, error) {
	k := is.keys[len(is.keys)-1]
	if is.faults[UnknownKey] {
		k = is.unknown
	}
	opts := (&jose.SignerOptions{}).WithType(jose.ContentType(typ)).WithHeader("kid", k.kid)
	s, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: k.key}, opts)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	o, err := s.Sign(b)
	if err != nil {
		return "", err
	}

	return o.CompactSerialize()
}

// accessHash is `at_hash` for RS256: the left half of the SHA-256 of the
// token, base64url (OIDC Core §3.1.3.6).
func accessHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return base64.RawURLEncoding.EncodeToString(sum[:len(sum)/2])
}

// jtiOf reads an access token's `jti` without verifying it: the issuer's own
// bookkeeping, about a token it signed.
func jtiOf(token string) (string, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", false
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", false
	}
	var c struct {
		Jti string `json:"jti"`
	}
	if json.Unmarshal(b, &c) != nil || c.Jti == "" {
		return "", false
	}

	return c.Jti, true
}

func random() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// userCode is eight letters from an alphabet without vowels or look-alikes,
// as RFC 8628 §6.1 suggests, written XXXX-XXXX.
func userCode() string {
	const alphabet = "BCDFGHJKLMNPQRSTVWXZ"
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}

	return fmt.Sprintf("%s-%s", b[:4], b[4:])
}

func cloneValues(v url.Values) url.Values {
	out := url.Values{}
	for k, vs := range v {
		out[k] = slices.Clone(vs)
	}
	return out
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func oauthError(w http.ResponseWriter, status int, code, why string) {
	v := map[string]string{"error": code}
	if why != "" {
		v["error_description"] = why
	}
	w.Header().Set("Cache-Control", "no-store")
	reply(w, status, v)
}
