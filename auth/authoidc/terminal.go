package authoidc

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/auth"
)

// TerminalConfig is a terminal's sign-in through the issuer, as a deployment
// writes it for its command line:
//
//	auth:
//	  oidc:
//	    issuer: https://sso.example.com
//	    client_id: widget-cli
//	    audience: widget
//
// The client is a public one -- a terminal keeps no secret -- registered with
// the authorization code grant and `http://127.0.0.1/callback` as its
// redirect, any port (RFC 8252 §7.3), with the device grant (RFC 8628), and
// with refresh. The access tokens it is issued are for the app's API, which
// reads them with [New].
type TerminalConfig struct {
	// Issuer is the provider. HTTPS, or HTTP on a loopback address.
	Issuer string `yaml:"issuer"`

	// ClientId is the terminal's client at the issuer.
	ClientId string `yaml:"client_id"`

	// Audience is asked for as `audience`, as Hydra takes it: what the access
	// token is for, which is the app's [Config.Audience]. Empty asks for none.
	Audience string `yaml:"audience"`

	// Scopes asked for: `openid offline_access` when empty, and `openid` is
	// added when it is not among them. Without `offline_access` -- `offline`
	// at Hydra -- there is no refresh token, and the login lasts as long as
	// its first access token.
	Scopes []string `yaml:"scopes"`

	// File is where the login is kept: [DefaultLoginFile] of the app's name,
	// as a rule. Its directory is the login's own, and is held to 0700.
	File string `yaml:"file"`
}

// DefaultLoginFile is `<user config dir>/<app>/login.json`.
func DefaultLoginFile(app string) (string, error) {
	d, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}

	return filepath.Join(d, app, "login.json"), nil
}

// RefreshMargin is how long before its expiry an access token is renewed:
// one that has a minute left when a command reads it may not have it by the
// time a call that carries it is answered.
const RefreshMargin = time.Minute

// TerminalLoginTimeout is how long a sign-in waits for the person: to finish
// in the browser, or to approve the code.
const TerminalLoginTimeout = 10 * time.Minute

// Terminal is a terminal's sign-in through the issuer, its login file, and
// the access token a command presents.
//
//	t, _ := authoidc.NewTerminal(c)
//	_ = t.Login(ctx, authoidc.LoginOptions{Out: os.Stderr})   // `app login`
//	conn, _ := c.Client.Dial(grpc.WithPerRPCCredentials(t.Credentials())) // a config.ClientConfig
//	_, _ = t.Logout(ctx)                                       // `app logout`
//
// # Two ways in
//
// A browser on this machine: the issuer sends it back to a listener on
// loopback, on a port the system chose, with a code redeemed by PKCE (RFC
// 8252). The listener binds 127.0.0.1 or [::1] and nothing else, takes one
// callback that carries the state this sign-in made, and closes; a callback
// with another state is answered and the wait goes on, since the right one may
// still come. What the browser is shown says signed in or not -- once the
// login is kept, not when the code arrives -- and nothing a sign-in carries.
//
// No browser here -- over SSH, in a container: the device grant (RFC 8628). A
// code is shown, approved in a browser anywhere, and polled for no faster than
// the issuer's interval, five seconds slower each time it says `slow_down`.
// The address and the code shown are the issuer's answer, and are held as an
// endpoint is before they are: an address is HTTPS, or HTTP on loopback, and
// neither carries a control or format character. A
// device authorization takes `client_id`, `scope` and `audience` and nothing
// else; `max_age` above all is not sent, since the grant cannot demand a fresh
// sign-in and an issuer that takes it either refuses the request or ignores
// it. So a login made this way is as fresh as the person's sign-in at the
// issuer, which its `auth_time` says, and nothing here reads `auth_time` as
// the start of the login's life.
//
// # The device grant in two runs
//
// [Terminal.Login] waits for the approval. [Terminal.Begin] and
// [Terminal.Finish] are the same sign-in with the wait taken out, for whoever
// shows a command's output only once the command has ended -- an agent running
// it for a person, above all: one run begins and ends, the person approves, and
// a later run finishes. What is between them is in a file beside the login
// file, kept as the login file is. [Terminal.Forget] drops it.
//
// # What it keeps
//
// The access token, the refresh token and the ID token, in the login file,
// which is 0600, written whole, and never printed. An access token is renewed
// [RefreshMargin] before it ends, holding the file's lock, so that two
// commands at once spend the refresh token once; see [loginFile].
//
// # What it refuses
//
// An ID token where the access token belongs -- the same string in both, as
// an issuer answers that has no access tokens of its own -- since presenting
// it to the API is presenting the sign-in's proof as a credential; the API
// refuses it anyway ([Config.AcceptIdToken]), and refusing it here says why at
// the moment it can be fixed. And an ID token that does not verify, is for
// another client, carries another nonce than this sign-in's, or after a
// renewal names somebody else.
type Terminal struct {
	config TerminalConfig
	file   loginFile
	disc   *issuerDiscovery
	open   func(string) error

	now   func() time.Time
	sleep func(context.Context, time.Duration) error

	verifierOnce sync.Once
	verifier     *oidc.IDTokenVerifier
	verifierErr  error

	mu sync.Mutex

	// device is the pending request [Terminal.Begin] answered last here, and
	// first is when it may first be asked about, where this process began it.
	device string
	first  time.Time

	// revokesReplaced is [WithReplacedLoginRevoked].
	revokesReplaced bool
	replacement     LoginReplacement
}

// TerminalOption is a choice of the app's about its terminal's sign-in.
type TerminalOption func(*Terminal)

// WithTerminalClient is the HTTP client the issuer is called with, held to
// [IssuerTimeout], [IssuerLimit] and HTTPS as any other.
func WithTerminalClient(c *http.Client) TerminalOption {
	return func(t *Terminal) { t.disc.client = issuerClient(c) }
}

// WithBrowser is how an address is opened in a browser; the system's opener
// when not said. An error is not a failed sign-in: the address was printed.
func WithBrowser(open func(url string) error) TerminalOption {
	return func(t *Terminal) { t.open = open }
}

// WithReplacedLoginRevoked has a sign-in revoke the login it writes over, as
// [Terminal.Logout] revokes one, when that login is this terminal's: of the
// same issuer and client. One of another issuer or client is written over and
// left alone, since it is not this client's to revoke. Without it a sign-in
// revokes nothing, and the login before it is held by nobody here and is good
// at the issuer until it ends there.
//
// It is the app's to say because how far one token's revocation reaches is
// the issuer's (RFC 7009 §2.1: it "may cause the revocation of related tokens
// and the underlying authorization grant"). Hydra ends the tokens of the one
// grant, which is the login replaced. An issuer that ended every login of the
// person at this client would end the one just made as well, and the person
// would find out at the next renewal. Nothing here can tell which it is
// talking to; the app, which chose its issuer, can.
//
// A refusal leaves the new login in place. [Terminal.Replacement] tells the
// command whether to warn the person about the previous login.
func WithReplacedLoginRevoked() TerminalOption {
	return func(t *Terminal) { t.revokesReplaced = true }
}

// NewTerminal is the sign-in for a terminal. Nothing is asked of the issuer
// until it is needed.
func NewTerminal(c TerminalConfig, opts ...TerminalOption) (*Terminal, error) {
	if err := checkIssuer(c.Issuer); err != nil {
		return nil, err
	}
	if c.ClientId == "" {
		return nil, errors.New("authoidc: client_id: the issuer has to know this terminal as something")
	}
	if c.File == "" {
		return nil, errors.New("authoidc: file: where the login is kept")
	}
	if len(c.Scopes) == 0 {
		c.Scopes = []string{oidc.ScopeOpenID, oidc.ScopeOfflineAccess}
	}
	if !slices.Contains(c.Scopes, oidc.ScopeOpenID) {
		c.Scopes = append([]string{oidc.ScopeOpenID}, c.Scopes...)
	}
	t := &Terminal{
		config: c,
		file:   loginFile{path: c.File},
		disc:   &issuerDiscovery{issuer: c.Issuer, client: issuerClient(nil)},
		open:   OpenBrowser,
		now:    time.Now,
		sleep: func(ctx context.Context, d time.Duration) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(d):
				return nil
			}
		},
	}
	for _, o := range opts {
		o(t)
	}

	return t, nil
}

// LoginOptions say how a sign-in goes.
type LoginOptions struct {
	// Out is where the person is told what to do: an address to open, a code
	// to approve. Never a token.
	Out io.Writer

	// Device signs in with the device grant. [Headless] is the usual reason.
	Device bool

	// NoBrowser does not open a browser, and prints the address alone.
	NoBrowser bool
}

// Headless says whether a browser here is unlikely: a session over SSH, or a
// Unix with no display.
func Headless() bool {
	if os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" {
		return true
	}
	switch runtime.GOOS {
	case "darwin", "windows":
		return false
	}

	return os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == ""
}

// Login signs in and keeps the login, replacing whatever was kept. What it
// replaces is revoked at the issuer where [WithReplacedLoginRevoked] says so
// and it was this terminal's; otherwise it is only forgotten here, and stays
// good at the issuer until it ends there.
func (t *Terminal) Login(ctx context.Context, o LoginOptions) error {
	if o.Out == nil {
		o.Out = io.Discard
	}
	ctx, cancel := context.WithTimeout(ctx, TerminalLoginTimeout)
	defer cancel()

	if o.Device {
		d, err := t.Begin(ctx)
		if err != nil {
			return err
		}
		to := d.VerificationUriComplete
		if to == "" {
			to = d.VerificationUri
		}
		fmt.Fprintf(o.Out, "Open this address in a browser, anywhere:\n\n  %s\n\nand approve the code %s\n\n", to, d.UserCode)

		return t.Finish(ctx, time.Time{})
	}

	if err := t.file.writable(); err != nil {
		return err
	}
	pub, err := t.disc.get(ctx)
	if err != nil {
		return err
	}
	tok, nonce, finish, err := t.loopback(ctx, pub, o)
	if err != nil {
		return err
	}
	// The browser is told how it ended once it has: signed in is the login
	// kept, not the code it carried.
	err = t.keep(ctx, pub, tok, nonce, "")
	finish(err)

	return err
}

// keep commits either grant. The device poll already holds both locks.
// The rename commits the login, even if deleting a pending request fails.
func (t *Terminal) keep(ctx context.Context, pub *published, tok *oauth2.Token, nonce, device string) error {
	v, err := t.accept(ctx, pub, tok, nonce, "")
	if err != nil {
		return t.unkept(ctx, pub, tok, err)
	}
	if device == "" {
		t.mu.Lock()
		defer t.mu.Unlock()
		unlock, err := t.file.lock(ctx)
		if err != nil {
			return t.unkept(ctx, pub, tok, err)
		}
		defer unlock()
	}
	v.Device = device
	var old login
	var readErr error
	if t.revokesReplaced {
		old, readErr = t.file.read()
	}
	if err := t.file.write(v); err != nil {
		return t.unkept(ctx, pub, tok, err)
	}
	t.replacement = t.replace(ctx, pub, old, v, readErr)
	if device != "" {
		return nil
	}
	// A code begun before is not to be approved into a second login, and it
	// is this process that ended it, not another command.
	t.device, t.first = "", time.Time{}
	return t.file.afterLogin()
}

func (t *Terminal) oauth(pub *published, redirect string) *oauth2.Config {
	// A public client: its id in the body, no secret anywhere. Said, not
	// probed, as for a page.
	ep := pub.endpoint
	ep.AuthStyle = oauth2.AuthStyleInParams

	return &oauth2.Config{ClientID: t.config.ClientId, Endpoint: ep, RedirectURL: redirect, Scopes: t.config.Scopes}
}

type callback struct {
	code, err, iss string
	hasIss         bool
}

// What the browser is shown at the loopback callback: nothing a sign-in
// carries, and whether it ended in a login only once it has.
const (
	loopbackSignedIn = "Signed in. You can close this window and go back to the terminal."
	loopbackFailed   = "The sign-in did not complete. Go back to the terminal."
	loopbackNotOurs  = "This is not the sign-in this terminal began."
	loopbackFinished = "This sign-in has already finished."
)

// loopback is RFC 8252: a listener on loopback, the browser sent to the
// issuer, and the one callback that carries this sign-in's state. finish
// tells the browser waiting on the callback how the sign-in ended and closes
// the listener; it is called once the token is kept or refused.
func (t *Terminal) loopback(ctx context.Context, pub *published, o LoginOptions) (tok *oauth2.Token, nonce string, finish func(error), err error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		if ln, err = net.Listen("tcp", "[::1]:0"); err != nil {
			return nil, "", nil, fmt.Errorf("authoidc: no loopback address to listen on: %w", err)
		}
	}
	host := ln.Addr().String()
	redirect := "http://" + host + "/callback"
	state, verifier := secretString(), oauth2.GenerateVerifier()
	nonce = secretString()

	got := make(chan callback, 1)
	outcome := make(chan error, 1)
	var once sync.Once
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		q := r.URL.Query()
		// The Host a browser was sent to, and not a name that resolves here:
		// a page elsewhere that rebinds its own name to 127.0.0.1 reaches
		// this listener with its own name in Host.
		if r.Method != http.MethodGet || r.Host != host ||
			subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, page(loopbackNotOurs))
			return
		}
		taken := false
		once.Do(func() {
			taken = true
			got <- callback{code: q.Get("code"), err: q.Get("error"), iss: q.Get("iss"), hasIss: q.Has("iss")}
		})
		if !taken {
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, page(loopbackFinished))
			return
		}
		var err error
		select {
		case err = <-outcome:
		case <-r.Context().Done():
			return
		}
		if err != nil && !errors.Is(err, ErrLoginKept) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, page(loopbackFailed))
			return
		}
		_, _ = io.WriteString(w, page(loopbackSignedIn))
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	var finished sync.Once
	stop := func(err error) {
		finished.Do(func() {
			outcome <- err
			// A moment for the page to reach the browser: closed at once,
			// the browser shows a connection error instead of the outcome.
			c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			_ = srv.Shutdown(c)
		})
	}
	defer func() {
		if err != nil {
			stop(err)
		}
	}()

	opts := []oauth2.AuthCodeOption{oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier)}
	if t.config.Audience != "" {
		opts = append(opts, oauth2.SetAuthURLParam("audience", t.config.Audience))
	}
	cfg := t.oauth(pub, redirect)
	to := cfg.AuthCodeURL(state, opts...)
	fmt.Fprintf(o.Out, "Sign in in the browser, at:\n\n  %s\n\n", to)
	if !o.NoBrowser && t.open != nil {
		_ = t.open(to)
	}

	var cb callback
	select {
	case <-ctx.Done():
		return nil, "", nil, fmt.Errorf("authoidc: nobody signed in in time: %w", ctx.Err())
	case cb = <-got:
	}
	q := url.Values{}
	if cb.hasIss {
		q.Set("iss", cb.iss)
	}
	if why := issResponse(q, t.config.Issuer, pub); why != "" {
		return nil, "", nil, errors.New("authoidc: " + why)
	}
	switch {
	case cb.err != "":
		return nil, "", nil, fmt.Errorf("authoidc: the issuer answered %s", safe(cb.err))
	case cb.code == "":
		return nil, "", nil, errors.New("authoidc: the issuer answered no code")
	}

	tok, err = cfg.Exchange(t.disc.context(ctx), cb.code, oauth2.VerifierOption(verifier))
	if err != nil {
		return nil, "", nil, errors.New("authoidc: the issuer did not exchange the code: " + retrieved(err))
	}

	return tok, nonce, stop, nil
}

func page(text string) string {
	return `<!doctype html><meta charset="utf-8"><title>Sign-in</title><p>` + html.EscapeString(text) + "</p>\n"
}

// shownAddress is an address a person may be told to open: absolute, HTTPS or
// HTTP on loopback as [secureURL] holds an endpoint, and printable.
func shownAddress(v string) error {
	if !printable(v) {
		return errors.New("not text to show")
	}
	u, err := url.Parse(v)
	if err != nil || u.Host == "" {
		return errors.New("not an address")
	}

	return secureURL(u)
}

// printable is text with no control or format character in it: nothing a
// terminal reads as an instruction, and no direction override.
func printable(v string) bool {
	if !utf8.ValidString(v) {
		return false
	}
	for _, c := range v {
		if unicode.IsControl(c) || unicode.Is(unicode.Cf, c) {
			return false
		}
	}

	return true
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	IdToken      string `json:"id_token"`
}

func (r tokenResponse) token(now time.Time) *oauth2.Token {
	tok := &oauth2.Token{AccessToken: r.AccessToken, TokenType: r.TokenType, RefreshToken: r.RefreshToken}
	if r.ExpiresIn > 0 {
		tok.Expiry = now.Add(time.Duration(r.ExpiresIn) * time.Second)
	}
	if r.IdToken != "" {
		tok = tok.WithExtra(map[string]any{"id_token": r.IdToken})
	}

	return tok
}

// post is a form to the issuer, and its answer: the status, the OAuth error
// code of an error, and the body read into v when it is not one. Nothing the
// issuer said beyond the code is passed on.
func (t *Terminal) post(ctx context.Context, to string, form url.Values, v any) (int, string, error) {
	return t.postWithin(ctx, ctx, to, form, v)
}

// postWithin is post that waits for the answer to begin no longer than within
// lasts. An answer that has begun is read to its end, as ctx and the client's
// timeout allow: it may be the only copy there is of what it carries.
func (t *Terminal) postWithin(ctx, within context.Context, to string, form url.Values, v any) (int, string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	answered := context.AfterFunc(within, cancel)
	defer answered()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, to, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	res, err := t.disc.client.Do(req)
	answered()
	if err != nil {
		if errors.Is(err, ErrInsecureIssuer) {
			return 0, "", err
		}
		return 0, "", errors.New("authoidc: the issuer could not be asked")
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return 0, "", errors.New("authoidc: the issuer's answer could not be read")
	}
	if res.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(b, &e)
		return res.StatusCode, e.Error, nil
	}
	if v != nil && json.Unmarshal(b, v) != nil {
		return 0, "", errors.New("authoidc: the issuer's answer does not read")
	}

	return res.StatusCode, "", nil
}

// accept is a token response checked and made a login. `nonce` is this
// sign-in's, and empty where there is none (a device grant, a renewal);
// `subject` is who the login was before a renewal, and empty for a sign-in.
func (t *Terminal) accept(ctx context.Context, pub *published, tok *oauth2.Token, nonce, subject string) (login, error) {
	if tok.AccessToken == "" {
		return login{}, errors.New("authoidc: the issuer answered no access token")
	}
	if tt := tok.TokenType; tt != "" && !strings.EqualFold(tt, auth.BearerScheme) {
		return login{}, errors.New("authoidc: the issuer answered a token that is not a bearer token")
	}
	raw, _ := tok.Extra("id_token").(string)
	if raw != "" && raw == tok.AccessToken {
		return login{}, errors.New("authoidc: the issuer answered its ID token as the access token, which the API refuses; " +
			"the client needs access tokens for the API (an audience, or the issuer's access-token profile)")
	}
	if raw == "" && nonce != "" {
		return login{}, errors.New("authoidc: the issuer answered no ID token")
	}
	if raw != "" {
		id, err := t.verifyID(ctx, pub, raw)
		if err != nil {
			return login{}, err
		}
		if err := party(id, t.config.ClientId); err != nil {
			return login{}, refusedIdToken("authoidc: " + err.Error())
		}
		if nonce != "" && subtle.ConstantTimeCompare([]byte(id.Nonce), []byte(nonce)) != 1 {
			return login{}, refusedIdToken("authoidc: the ID token's nonce is not this sign-in's")
		}
		if id.AccessTokenHash != "" && id.VerifyAccessToken(tok.AccessToken) != nil {
			return login{}, refusedIdToken("authoidc: the ID token's at_hash is not the access token's")
		}
		if id.Subject == "" {
			return login{}, refusedIdToken("authoidc: the ID token names nobody")
		}
		// OIDC Core §12.2: a renewal is of the same person.
		if subject != "" && id.Subject != subject {
			return login{}, refusedIdToken("authoidc: the renewed ID token names somebody else")
		}
	}

	return login{
		Issuer:       t.config.Issuer,
		ClientId:     t.config.ClientId,
		AccessToken:  tok.AccessToken,
		TokenType:    tok.TokenType,
		RefreshToken: tok.RefreshToken,
		IdToken:      raw,
		Expiry:       tok.Expiry,
	}, nil
}

func subjectOf(raw string) string {
	if raw == "" {
		return ""
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return ""
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var c struct {
		Sub string `json:"sub"`
	}
	_ = json.Unmarshal(b, &c)
	return c.Sub
}

// Token is the access token to present: the one kept, or a renewed one when
// it has less than [RefreshMargin] left. [ErrNotSignedIn] when there is no
// login, or the issuer would not renew it -- in which case the file is
// removed, since what it holds will not work again. [ErrIssuerUnavailable]
// when the issuer could not be asked to renew it just now: it did not answer,
// or answered 5xx or `temporarily_unavailable`, or its signing keys could not be
// fetched to check what it answered. The login is kept for the next try.
//
// A ctx that ends before the issuer answers a renewal ends it. Once the answer
// has begun, it is read, checked and kept whatever becomes of ctx, each call to
// the issuer within [IssuerTimeout]: an issuer that rotates refresh tokens has
// spent the one in the file, and the answer is the only copy of the next.
func (t *Terminal) Token(ctx context.Context) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	v, err := t.kept()
	if err != nil {
		return "", err
	}
	if t.fresh(v) {
		return v.AccessToken, nil
	}

	unlock, err := t.file.lock(ctx)
	if err != nil {
		return "", err
	}
	defer unlock()

	// Again, under the lock: another command may have renewed it while this
	// one waited, and the refresh token this one read is spent.
	if v, err = t.kept(); err != nil {
		return "", err
	}
	if t.fresh(v) {
		return v.AccessToken, nil
	}
	if v.RefreshToken == "" {
		return "", ErrNotSignedIn
	}

	pub, err := t.disc.get(ctx)
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, ErrInsecureIssuer) {
			return "", err
		}
		return "", fmt.Errorf("%w: %w", ErrIssuerUnavailable, err)
	}
	tok, err := t.refresh(ctx, pub, v.RefreshToken)
	if err != nil {
		var re *oauth2.RetrieveError
		switch {
		case errors.As(err, &re) && re.ErrorCode == "invalid_grant":
			_ = t.file.remove()
			return "", ErrNotSignedIn
		case renewalUnavailable(ctx, err):
			return "", fmt.Errorf("%w: the login could not be renewed: %s", ErrIssuerUnavailable, retrieved(err))
		}
		return "", errors.New("authoidc: the login could not be renewed: " + retrieved(err))
	}
	// The issuer has answered: see refresh.
	ctx = context.WithoutCancel(ctx)
	// A refresh token the issuer did not rotate is the one there was.
	if tok.RefreshToken == "" {
		tok.RefreshToken = v.RefreshToken
	}
	nv, err := t.accept(ctx, pub, tok, "", subjectOf(v.IdToken))
	if err != nil {
		return "", t.failedRenewal(ctx, pub, tok, v, err)
	}
	if nv.IdToken == "" {
		nv.IdToken = v.IdToken
	}
	nv.Device = v.Device
	if err := t.file.write(nv); err != nil {
		// The file still says what it said, and an issuer that lets the token
		// there be used again renews it. Revoking would end that one too.
		return "", errors.Join(err, ErrRevocationUnconfirmed)
	}

	return nv.AccessToken, nil
}

// renewalUnavailable says whether a renewal that failed failed of the issuer and
// not of the login: no answer, or one that says to come back. Asked again, it
// may renew; the other failures say the same each time.
func renewalUnavailable(ctx context.Context, err error) bool {
	var re *oauth2.RetrieveError
	switch {
	case ctx.Err() != nil || errors.Is(err, ErrInsecureIssuer):
		return false
	case !errors.As(err, &re):
		return true
	case re.Response != nil && re.Response.StatusCode >= 500:
		return true
	}

	return re.ErrorCode == "temporarily_unavailable"
}

// revoke asks the issuer to revoke v's tokens (RFC 7009), and says whether it
// took them: false where it publishes no revocation endpoint. A token that
// keep also carries is not revoked; a sane issuer never answers a new login
// with a token of the old one, and if it did the comparison is all it costs
// not to end the login just made.
func (t *Terminal) revoke(ctx context.Context, pub *published, v, keep login) bool {
	if pub.revocation == "" {
		return false
	}
	revoked := true
	// The refresh token first: it is the one that outlives the other.
	for _, tk := range []struct{ token, hint string }{{v.RefreshToken, "refresh_token"}, {v.AccessToken, "access_token"}} {
		if tk.token == "" || tk.token == keep.RefreshToken || tk.token == keep.AccessToken {
			continue
		}
		status, _, err := t.post(ctx, pub.revocation, url.Values{
			"token": {tk.token}, "token_type_hint": {tk.hint}, "client_id": {t.config.ClientId},
		}, nil)
		if err != nil || status != http.StatusOK {
			revoked = false
		}
	}

	return revoked
}

// kept is the login in the file, if it is this terminal's.
func (t *Terminal) kept() (login, error) {
	v, err := t.file.read()
	if err != nil {
		return login{}, err
	}
	if v.Issuer != t.config.Issuer || v.ClientId != t.config.ClientId || v.AccessToken == "" {
		return login{}, ErrNotSignedIn
	}

	return v, nil
}

func (t *Terminal) fresh(v login) bool {
	return v.Expiry.IsZero() || t.now().Add(RefreshMargin).Before(v.Expiry)
}

// LoginState is what a kept login says of itself; nothing in it is a
// credential.
type LoginState struct {
	Issuer, ClientId string
	Subject          string    // the ID token's `sub`, empty when none was kept
	Expiry           time.Time // of the access token; zero when the issuer gave none
	Renews           bool      // a refresh token is kept
}

// State is the login kept for this terminal, or [ErrNotSignedIn].
//
// It is what the file says, and nobody is asked: a login the issuer ended is
// still here until [Terminal.Token] tries to renew it, and one past its expiry
// that does not renew is answered with that expiry.
func (t *Terminal) State() (LoginState, error) {
	v, err := t.kept()
	if err != nil {
		return LoginState{}, err
	}

	return LoginState{
		Issuer:   v.Issuer,
		ClientId: v.ClientId,
		Subject:  subjectOf(v.IdToken),
		Expiry:   v.Expiry,
		Renews:   v.RefreshToken != "",
	}, nil
}

// Logout forgets the login, and asks the issuer to revoke it (RFC 7009). A
// device sign-in begun and not finished is forgotten with it.
//
// The file goes first and whatever the issuer says: a sign-out that hung on
// an issuer that is down, or that left the file because the issuer refused,
// would leave the person signed in here after they asked not to be. revoked
// says whether the issuer took the revocation; false is a login whose refresh
// token may still be good at the issuer until it expires.
func (t *Terminal) Logout(ctx context.Context) (revoked bool, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	unlock, err := t.file.lock(ctx)
	if err != nil {
		return false, err
	}
	defer unlock()

	v, rerr := t.kept()
	// The request this process began is ended here, and not by another command.
	t.device, t.first = "", time.Time{}
	// Both are tried: a request that will not go is no reason to stay signed in.
	if err := errors.Join(t.file.remove(), t.file.removePending()); err != nil {
		return false, err
	}
	if rerr != nil {
		return false, nil
	}

	ctx, cancel := context.WithTimeout(ctx, IssuerTimeout)
	defer cancel()
	pub, err := t.disc.get(ctx)
	if err != nil {
		return false, nil
	}

	return t.revoke(ctx, pub, v, login{}), nil
}

// Credentials are the access token on every call, renewed as [Token] renews
// it. They are sent over a connection with transport security only: a bearer
// token in the clear is anybody's on the way. gRPC counts plaintext to this
// machine as none; a connection `config.ClientConfig` dials there takes them.
//
// A call they cannot be had for fails `Unauthenticated`, as gRPC fails any, and
// one the issuer could not be asked for is `Unavailable` instead, which a
// client may try again; see [CredentialsError].
func (t *Terminal) Credentials() credentials.PerRPCCredentials { return perRPC{t} }

// CredentialsError preserves [ErrNotSignedIn] for the command that dialed
// with these credentials. An issuer outage still reports Unavailable so
// that a caller can distinguish a retry from a new sign-in.
func CredentialsError(err error) error {
	if errors.Is(err, ErrIssuerUnavailable) {
		return status.Error(codes.Unavailable, err.Error())
	}
	if errors.Is(err, ErrNotSignedIn) {
		return signedOut{}
	}

	return err
}

// gRPC passes a status from local credentials through to the command.
// An ordinary error would become a transport diagnostic and lose its
// identity. A refusal received from a server must remain distinct.
type signedOut struct{}

func (signedOut) Error() string { return "not signed in; sign in again" }
func (signedOut) Unwrap() error { return ErrNotSignedIn }
func (e signedOut) GRPCStatus() *status.Status {
	return status.New(codes.Unauthenticated, e.Error())
}

type perRPC struct{ t *Terminal }

func (p perRPC) GetRequestMetadata(ctx context.Context, _ ...string) (map[string]string, error) {
	tok, err := p.t.Token(ctx)
	if err != nil {
		return nil, CredentialsError(err)
	}

	return map[string]string{auth.Header: auth.BearerScheme + " " + tok}, nil
}

func (perRPC) RequireTransportSecurity() bool { return true }

// OpenBrowser opens url with the system's opener: what [Terminal.Login] does
// unless [WithBrowser] says otherwise. It answers once the opener is started,
// and an error is that it could not be; whether a browser came of it is not
// known here.
//
// It acts on the desktop of the person at this machine, so whether to is the
// caller's to decide; see [Headless]. The opener opens what it is given, a file
// or another program's scheme as well as a page, so give it an address that has
// been held to be one, as those of a [DeviceLogin] have.
func OpenBrowser(url string) error {
	var c *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		c = exec.Command("open", url)
	case "windows":
		c = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		c = exec.Command("xdg-open", url)
	}
	if err := c.Start(); err != nil {
		return err
	}
	// Waited for, so that nothing it started is left for nobody to reap.
	go func() { _ = c.Wait() }()

	return nil
}
