package oidctest_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
	"google.golang.org/grpc/metadata"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/auth/authoidc"
	"github.com/lesomnus/payday/auth/authoidc/oidctest"
)

const (
	page     = "page"
	secret   = "page's secret"
	callback = "https://app.example.test/oidc/callback"
	terminal = "terminal"
	loopback = "http://127.0.0.1/callback"
	signedIn = "https://app.example.test/"
)

// issuer is an issuer with a confidential client for a page and a public one
// for a terminal, as an app has.
func issuer(t *testing.T) *oidctest.Issuer {
	is := oidctest.New(t)
	is.Register(oidctest.Client{Id: page, Secret: secret, Redirects: []string{callback}, PostLogout: []string{signedIn}})
	is.Register(oidctest.Client{Id: terminal, Redirects: []string{loopback}})
	return is
}

func provider(t *testing.T, is *oidctest.Issuer) *oidc.Provider {
	p, err := oidc.NewProvider(t.Context(), is.URL)
	require.NoError(t, err)
	return p
}

func pageConfig(p *oidc.Provider) *oauth2.Config {
	ep := p.Endpoint()
	ep.AuthStyle = oauth2.AuthStyleInHeader
	return &oauth2.Config{ClientID: page, ClientSecret: secret, Endpoint: ep, RedirectURL: callback, Scopes: []string{oidc.ScopeOpenID, oidc.ScopeOfflineAccess}}
}

// visit follows an address as a browser would and answers where the issuer
// sent it back to, without following that.
func visit(t *testing.T, to string) (*url.URL, int) {
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Get(to)
	require.NoError(t, err)
	defer res.Body.Close()
	if res.StatusCode/100 != 3 {
		return nil, res.StatusCode
	}
	u, err := url.Parse(res.Header.Get("Location"))
	require.NoError(t, err)
	return u, res.StatusCode
}

// signIn is a page's round trip: the authorization request, the code back,
// and the exchange.
func signIn(t *testing.T, cfg *oauth2.Config, nonce string, opts ...oauth2.AuthCodeOption) (*oauth2.Token, error) {
	verifier := oauth2.GenerateVerifier()
	back, _ := visit(t, cfg.AuthCodeURL("the-state", append(opts, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier))...))
	require.NotNil(t, back)
	require.Equal(t, "the-state", back.Query().Get("state"))
	if e := back.Query().Get("error"); e != "" {
		return nil, errors.New(e)
	}
	return cfg.Exchange(t.Context(), back.Query().Get("code"), oauth2.VerifierOption(verifier))
}

func idToken(t *testing.T, tok *oauth2.Token) string {
	raw, ok := tok.Extra("id_token").(string)
	require.True(t, ok, "an ID token")
	return raw
}

func oauthCode(err error) string {
	var e *oauth2.RetrieveError
	if errors.As(err, &e) {
		return e.ErrorCode
	}
	return ""
}

// accessHandler is the API behind the issuer, taking access tokens only.
func accessHandler(t *testing.T, is *oidctest.Issuer) auth.Handler {
	h, err := authoidc.New(t.Context(), authoidc.Config{Issuer: is.URL, Audience: is.Resource})
	require.NoError(t, err)
	return h
}

func bearer(token string) context.Context {
	return metadata.NewIncomingContext(context.Background(), metadata.Pairs(auth.Header, auth.BearerScheme+" "+token))
}

func TestACodeIsExchangedForTokensARelyingPartyVerifies(t *testing.T) {
	x := require.New(t)
	is := issuer(t)
	is.SignInAs("alice")
	p := provider(t, is)

	tok, err := signIn(t, pageConfig(p), "the-nonce")
	x.NoError(err)

	id, err := p.Verifier(&oidc.Config{ClientID: page}).Verify(t.Context(), idToken(t, tok))
	x.NoError(err)
	x.Equal("alice", id.Subject)
	x.Equal("the-nonce", id.Nonce)
	x.NoError(id.VerifyAccessToken(tok.AccessToken))
	x.NotEmpty(tok.RefreshToken, "offline_access asked for a refresh token")

	// The access token is the API's, and the ID token is not.
	h := accessHandler(t, is)
	who, err := h.Handle(bearer(tok.AccessToken))
	x.NoError(err)
	x.Equal("alice", who.Id)
	_, err = h.Handle(bearer(idToken(t, tok)))
	x.Error(err)

	// The secret went in the header, and the issuer saw nothing else.
	reqs := is.TokenRequests()
	x.Len(reqs, 1)
	x.Equal(page, reqs[0].Basic)
	x.False(reqs[0].Form.Has("client_secret"))

	asked := is.Authorizations()
	x.Len(asked, 1)
	x.Equal("S256", asked[0].Get("code_challenge_method"))
}

func TestAnAuthorizationRequestIsHeldToItsRegistration(t *testing.T) {
	is := issuer(t)
	p := provider(t, is)

	t.Run("a redirect not registered is not redirected to", func(t *testing.T) {
		cfg := pageConfig(p)
		cfg.RedirectURL = "https://app.example.test/oidc/callback/elsewhere"
		back, status := visit(t, cfg.AuthCodeURL("s", oauth2.S256ChallengeOption(oauth2.GenerateVerifier())))
		require.Nil(t, back)
		require.Equal(t, http.StatusBadRequest, status)
	})
	t.Run("a loopback redirect is taken on any port", func(t *testing.T) {
		cfg := &oauth2.Config{ClientID: terminal, Endpoint: p.Endpoint(), RedirectURL: "http://127.0.0.1:49152/callback", Scopes: []string{oidc.ScopeOpenID}}
		back, _ := visit(t, cfg.AuthCodeURL("s", oauth2.S256ChallengeOption(oauth2.GenerateVerifier())))
		require.NotNil(t, back)
		require.NotEmpty(t, back.Query().Get("code"))

		cfg.RedirectURL = "http://127.0.0.1:49152/elsewhere"
		back, _ = visit(t, cfg.AuthCodeURL("s", oauth2.S256ChallengeOption(oauth2.GenerateVerifier())))
		require.Nil(t, back)
	})
	t.Run("no PKCE is refused", func(t *testing.T) {
		back, _ := visit(t, pageConfig(p).AuthCodeURL("s"))
		require.Equal(t, "invalid_request", back.Query().Get("error"))
	})
	t.Run("plain PKCE is refused", func(t *testing.T) {
		back, _ := visit(t, pageConfig(p).AuthCodeURL("s",
			oauth2.SetAuthURLParam("code_challenge", "x"), oauth2.SetAuthURLParam("code_challenge_method", "plain")))
		require.Equal(t, "invalid_request", back.Query().Get("error"))
	})
	t.Run("the authorization response names the issuer", func(t *testing.T) {
		back, _ := visit(t, pageConfig(p).AuthCodeURL("s", oauth2.S256ChallengeOption(oauth2.GenerateVerifier())))
		require.Equal(t, is.URL, back.Query().Get("iss"))
		var doc struct {
			Announced *bool `json:"authorization_response_iss_parameter_supported"`
		}
		require.NoError(t, provider(t, is).Claims(&doc))
		require.NotNil(t, doc.Announced)
		require.True(t, *doc.Announced, "and discovery says so")
	})
	t.Run("or does not, when told", func(t *testing.T) {
		is.Fault(oidctest.NoIss)
		defer is.Clear()
		back, _ := visit(t, pageConfig(p).AuthCodeURL("s", oauth2.S256ChallengeOption(oauth2.GenerateVerifier())))
		require.False(t, back.Query().Has("iss"))
		require.NotEmpty(t, back.Query().Get("code"))

		is.AnnounceIss(false)
		defer is.AnnounceIss(true)
		var doc struct {
			Announced bool `json:"authorization_response_iss_parameter_supported"`
		}
		require.NoError(t, provider(t, is).Claims(&doc))
		require.False(t, doc.Announced)
	})
	t.Run("an audience the client may not ask for is refused", func(t *testing.T) {
		back, _ := visit(t, pageConfig(p).AuthCodeURL("s", oauth2.S256ChallengeOption(oauth2.GenerateVerifier()), oauth2.SetAuthURLParam("audience", "another-api")))
		require.Equal(t, "invalid_request", back.Query().Get("error"))
	})
}

func TestACodeIsSpentOnceWithItsVerifier(t *testing.T) {
	x := require.New(t)
	is := issuer(t)
	cfg := pageConfig(provider(t, is))

	verifier := oauth2.GenerateVerifier()
	back, _ := visit(t, cfg.AuthCodeURL("s", oauth2.S256ChallengeOption(verifier)))
	code := back.Query().Get("code")

	_, err := cfg.Exchange(t.Context(), code, oauth2.VerifierOption(oauth2.GenerateVerifier()))
	x.Equal("invalid_grant", oauthCode(err), "another verifier")

	back, _ = visit(t, cfg.AuthCodeURL("s", oauth2.S256ChallengeOption(verifier)))
	code = back.Query().Get("code")
	tok, err := cfg.Exchange(t.Context(), code, oauth2.VerifierOption(verifier))
	x.NoError(err)
	x.True(is.Live(tok.RefreshToken))

	_, err = cfg.Exchange(t.Context(), code, oauth2.VerifierOption(verifier))
	x.Equal("invalid_grant", oauthCode(err), "the code a second time")
	x.False(is.Live(tok.RefreshToken), "and what it bought the first time is ended")
}

func TestACodeIsExchangedOnlyAtTheRedirectItWasIssuedFor(t *testing.T) {
	is := issuer(t)
	cfg := pageConfig(provider(t, is))
	verifier := oauth2.GenerateVerifier()
	back, _ := visit(t, cfg.AuthCodeURL("s", oauth2.S256ChallengeOption(verifier)))

	_, err := cfg.Exchange(t.Context(), back.Query().Get("code"), oauth2.VerifierOption(verifier),
		oauth2.SetAuthURLParam("redirect_uri", callback+"/elsewhere"))
	require.Equal(t, "invalid_grant", oauthCode(err))
}

// tokenBy posts a form to the token endpoint as it is, with Basic when id is
// not empty.
func tokenBy(t *testing.T, is *oidctest.Issuer, id, sec string, form url.Values) int {
	req, err := http.NewRequest(http.MethodPost, is.URL+"/token", strings.NewReader(form.Encode()))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if id != "" {
		req.SetBasicAuth(url.QueryEscape(id), url.QueryEscape(sec))
	}
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	res.Body.Close()
	return res.StatusCode
}

func TestAConfidentialClientsSecretIsTakenFromTheHeaderOnly(t *testing.T) {
	is := issuer(t)
	refresh := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"none"}}
	with := func(kv ...string) url.Values {
		v := url.Values{}
		for k, vs := range refresh {
			v[k] = vs
		}
		for i := 0; i < len(kv); i += 2 {
			v.Set(kv[i], kv[i+1])
		}
		return v
	}
	// The header alone gets as far as the grant, which is not a token.
	require.Equal(t, http.StatusBadRequest, tokenBy(t, is, page, secret, refresh))
	require.Equal(t, http.StatusUnauthorized, tokenBy(t, is, page, secret, with("client_secret", secret)), "the header, and the body too")
	require.Equal(t, http.StatusUnauthorized, tokenBy(t, is, "", "", with("client_id", page)), "a confidential client naming itself and proving nothing")
}

func TestAConfidentialClientsSecretIsRefusedAnywhereElse(t *testing.T) {
	x := require.New(t)
	is := issuer(t)
	cfg := pageConfig(provider(t, is))

	cfg.Endpoint.AuthStyle = oauth2.AuthStyleInParams
	_, err := signIn(t, cfg, "n")
	x.Equal("invalid_client", oauthCode(err), "in the body")

	cfg.Endpoint.AuthStyle = oauth2.AuthStyleInHeader
	cfg.Endpoint.TokenURL += "?client_secret=" + url.QueryEscape(secret)
	_, err = signIn(t, cfg, "n")
	x.Equal("invalid_client", oauthCode(err), "in the URL")

	cfg = pageConfig(provider(t, is))
	cfg.ClientSecret = "a guess"
	_, err = signIn(t, cfg, "n")
	x.Equal("invalid_client", oauthCode(err), "the wrong one")
}

func TestARefreshTokenIsSpentOnce(t *testing.T) {
	is := issuer(t)
	cfg := pageConfig(provider(t, is))
	refresh := func(rt string) (*oauth2.Token, error) {
		return cfg.TokenSource(t.Context(), &oauth2.Token{RefreshToken: rt}).Token()
	}

	t.Run("and a second use ends the family", func(t *testing.T) {
		x := require.New(t)
		first, err := signIn(t, cfg, "n")
		x.NoError(err)

		second, err := refresh(first.RefreshToken)
		x.NoError(err)
		x.NotEqual(first.RefreshToken, second.RefreshToken, "rotated")
		x.NotEmpty(idToken(t, second))

		_, err = refresh(first.RefreshToken)
		x.Equal("invalid_grant", oauthCode(err))
		x.False(is.Live(second.RefreshToken), "the reuse ended the one rotated from it")
		_, err = refresh(second.RefreshToken)
		x.Equal("invalid_grant", oauthCode(err))
	})
	t.Run("or only the second use, when told so", func(t *testing.T) {
		x := require.New(t)
		is.RefreshReuseEndsFamily(false)
		defer is.RefreshReuseEndsFamily(true)
		first, err := signIn(t, cfg, "n")
		x.NoError(err)
		second, err := refresh(first.RefreshToken)
		x.NoError(err)

		_, err = refresh(first.RefreshToken)
		x.Equal("invalid_grant", oauthCode(err))
		x.True(is.Live(second.RefreshToken))
	})
	t.Run("or is kept, when told so", func(t *testing.T) {
		x := require.New(t)
		is.KeepRefreshToken(true)
		defer is.KeepRefreshToken(false)
		first, err := signIn(t, cfg, "n")
		x.NoError(err)
		for range 2 {
			_, err := refresh(first.RefreshToken)
			x.NoError(err)
		}
		x.True(is.Live(first.RefreshToken))
		_, ok := is.TokenRequests()[len(is.TokenRequests())-1].Form["refresh_token"]
		x.True(ok)
	})
	t.Run("and keeps the time of the sign-in", func(t *testing.T) {
		x := require.New(t)
		at := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
		is.SignedInAt(at)
		defer is.SignedInAt(time.Time{})
		first, err := signIn(t, cfg, "n")
		x.NoError(err)
		second, err := refresh(first.RefreshToken)
		x.NoError(err)
		var c struct {
			AuthTime int64 `json:"auth_time"`
		}
		x.NoError(json.Unmarshal(payload(t, idToken(t, second)), &c))
		x.Equal(at.Unix(), c.AuthTime)
	})
}

func payload(t *testing.T, jwt string) []byte {
	parts := strings.Split(jwt, ".")
	require.Len(t, parts, 3)
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	require.NoError(t, err)
	return b
}

// device is the device grant spoken by hand, so that a test says exactly
// when it polls.
type device struct {
	t  *testing.T
	is *oidctest.Issuer
}

func (d device) post(path string, form url.Values) (int, map[string]any) {
	res, err := http.PostForm(d.is.URL+path, form)
	require.NoError(d.t, err)
	defer res.Body.Close()
	var v map[string]any
	require.NoError(d.t, json.NewDecoder(res.Body).Decode(&v))
	return res.StatusCode, v
}

func (d device) begin(form url.Values) (int, map[string]any) {
	return d.post("/device_authorization", form)
}

func (d device) poll(code string) string {
	_, v := d.post("/token", url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "client_id": {terminal}, "device_code": {code}})
	if e, ok := v["error"].(string); ok {
		return e
	}
	return "issued"
}

func TestADeviceCodeWaitsForItsApproval(t *testing.T) {
	is := issuer(t)
	var now time.Time
	is.Clock(func() time.Time { return now })
	d := device{t, is}
	start := func() (code, user string) {
		status, v := d.begin(url.Values{"client_id": {terminal}, "scope": {"openid offline_access"}})
		require.Equal(t, http.StatusOK, status, v)
		require.EqualValues(t, 1, v["interval"])
		return v["device_code"].(string), v["user_code"].(string)
	}
	tick := func() { now = now.Add(time.Second) }

	t.Run("max_age is not a device authorization parameter", func(t *testing.T) {
		status, v := d.begin(url.Values{"client_id": {terminal}, "scope": {"openid"}, "max_age": {"0"}})
		require.Equal(t, http.StatusBadRequest, status)
		require.Equal(t, "invalid_request", v["error"])
	})
	t.Run("pending, then approved, then spent", func(t *testing.T) {
		x := require.New(t)
		now = time.Now()
		code, user := start()
		tick()
		x.Equal("authorization_pending", d.poll(code))
		x.True(is.Approve(user))
		tick()
		x.Equal("issued", d.poll(code))
		tick()
		x.Equal("invalid_grant", d.poll(code))
	})
	t.Run("polled too soon is slow_down, and the interval grows by five", func(t *testing.T) {
		x := require.New(t)
		now = time.Now()
		code, _ := start()
		x.Equal("authorization_pending", d.poll(code))
		tick()
		x.Equal("authorization_pending", d.poll(code), "a second later is in time")
		x.Equal("slow_down", d.poll(code), "at once is not")
		now = now.Add(5 * time.Second)
		x.Equal("slow_down", d.poll(code), "five seconds is the old interval, and too soon now")
		now = now.Add(11 * time.Second)
		x.Equal("authorization_pending", d.poll(code))
	})
	t.Run("slow_down when told, however long the client waited", func(t *testing.T) {
		x := require.New(t)
		now = time.Now()
		code, _ := start()
		is.SlowDown(1)
		x.Equal("slow_down", d.poll(code))
		now = now.Add(time.Minute)
		x.Equal("authorization_pending", d.poll(code))
	})
	t.Run("approved by itself after so many polls", func(t *testing.T) {
		x := require.New(t)
		now = time.Now()
		is.ApproveAfter(2)
		defer is.ApproveAfter(0)
		code, _ := start()
		x.Equal("authorization_pending", d.poll(code))
		tick()
		x.Equal("issued", d.poll(code))
	})
	t.Run("approved by opening the address it was shown with", func(t *testing.T) {
		x := require.New(t)
		now = time.Now()
		status, v := d.begin(url.Values{"client_id": {terminal}, "scope": {"openid"}})
		x.Equal(http.StatusOK, status)
		res, err := http.Get(v["verification_uri_complete"].(string))
		x.NoError(err)
		res.Body.Close()
		x.Equal(http.StatusOK, res.StatusCode)
		x.Equal("issued", d.poll(v["device_code"].(string)))
	})
	t.Run("refused", func(t *testing.T) {
		x := require.New(t)
		now = time.Now()
		code, user := start()
		x.True(is.Refuse(user))
		x.Equal("access_denied", d.poll(code))
	})
	t.Run("expired", func(t *testing.T) {
		x := require.New(t)
		now = time.Now()
		code, _ := start()
		now = now.Add(11 * time.Minute)
		x.Equal("expired_token", d.poll(code))
	})
}

func TestRevocationEndsATokenAndSaysNothingOfOneItDoesNotKnow(t *testing.T) {
	x := require.New(t)
	is := issuer(t)
	cfg := pageConfig(provider(t, is))
	tok, err := signIn(t, cfg, "n")
	x.NoError(err)

	revoke := func(token string, basic bool) int {
		req, err := http.NewRequest(http.MethodPost, is.URL+"/revoke", strings.NewReader(url.Values{"token": {token}}.Encode()))
		x.NoError(err)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if basic {
			req.SetBasicAuth(page, url.QueryEscape(secret))
		}
		res, err := http.DefaultClient.Do(req)
		x.NoError(err)
		res.Body.Close()
		return res.StatusCode
	}

	x.Equal(http.StatusUnauthorized, revoke(tok.RefreshToken, false), "a confidential client authenticates")
	x.True(is.Live(tok.RefreshToken))
	x.Equal(http.StatusOK, revoke("not a token", true))
	x.Equal(http.StatusOK, revoke(tok.RefreshToken, true))
	x.False(is.Live(tok.RefreshToken))
	x.True(is.Revoked(tok.RefreshToken))
	x.Equal(http.StatusOK, revoke(tok.AccessToken, true))
	x.True(is.Revoked(tok.AccessToken))
	x.Len(is.Revocations(), 4)
}

func TestALogoutReturnsOnlyToARegisteredAddress(t *testing.T) {
	is := issuer(t)
	tok, err := signIn(t, pageConfig(provider(t, is)), "n")
	require.NoError(t, err)
	hint := idToken(t, tok)
	end := func(v url.Values) (*url.URL, int) { return visit(t, is.URL+"/end_session?"+v.Encode()) }

	t.Run("with the hint", func(t *testing.T) {
		back, status := end(url.Values{"id_token_hint": {hint}, "post_logout_redirect_uri": {signedIn}, "state": {"s"}})
		require.Equal(t, http.StatusSeeOther, status)
		require.Equal(t, "s", back.Query().Get("state"))
		require.Equal(t, signedIn, strings.TrimSuffix(back.String(), "?state=s"))
	})
	t.Run("to an address not registered", func(t *testing.T) {
		back, status := end(url.Values{"id_token_hint": {hint}, "post_logout_redirect_uri": {"https://elsewhere.test/"}})
		require.Nil(t, back)
		require.Equal(t, http.StatusBadRequest, status)
	})
	t.Run("with a hint it did not sign", func(t *testing.T) {
		_, status := end(url.Values{"id_token_hint": {hint + "x"}, "post_logout_redirect_uri": {signedIn}})
		require.Equal(t, http.StatusBadRequest, status)
	})
	t.Run("with nothing to say whose", func(t *testing.T) {
		back, status := end(url.Values{})
		require.Nil(t, back)
		require.Equal(t, http.StatusOK, status)
	})
	require.Len(t, is.Logouts(), 4)
}

// Each fault is something a relying party has to refuse, and each is caught
// by the check that exists for it -- which is what makes it a fault and not
// noise.
func TestEachFaultIsCaughtByItsCheck(t *testing.T) {
	is := issuer(t)
	p := provider(t, is)
	cfg := pageConfig(p)
	verify := func(raw string) (*oidc.IDToken, error) {
		return p.Verifier(&oidc.Config{ClientID: page}).Verify(t.Context(), raw)
	}
	with := func(t *testing.T, f oidctest.Fault) *oauth2.Token {
		is.Fault(f)
		t.Cleanup(is.Clear)
		tok, err := signIn(t, cfg, "the-nonce")
		require.NoError(t, err)
		return tok
	}

	t.Run("WrongNonce", func(t *testing.T) {
		id, err := verify(idToken(t, with(t, oidctest.WrongNonce)))
		require.NoError(t, err)
		require.NotEqual(t, "the-nonce", id.Nonce)
	})
	for name, f := range map[string]oidctest.Fault{
		"WrongAudience": oidctest.WrongAudience,
		"WrongIssuer":   oidctest.WrongIssuer,
		"Expired":       oidctest.Expired,
		"UnknownKey":    oidctest.UnknownKey,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := verify(idToken(t, with(t, f)))
			require.Error(t, err)
		})
	}
	t.Run("WrongParty", func(t *testing.T) {
		// The audience check passes -- the client is among them -- and only
		// `azp` says the token was issued to somebody else.
		id, err := verify(idToken(t, with(t, oidctest.WrongParty)))
		require.NoError(t, err)
		var c struct {
			Azp string `json:"azp"`
		}
		require.NoError(t, id.Claims(&c))
		require.NotEqual(t, page, c.Azp)
	})
	t.Run("SeveralAudiences", func(t *testing.T) {
		id, err := verify(idToken(t, with(t, oidctest.SeveralAudiences)))
		require.NoError(t, err)
		require.Len(t, id.Audience, 2)
		var c map[string]any
		require.NoError(t, id.Claims(&c))
		require.NotContains(t, c, "azp")
	})
	t.Run("WrongAccessHash", func(t *testing.T) {
		tok := with(t, oidctest.WrongAccessHash)
		id, err := verify(idToken(t, tok))
		require.NoError(t, err)
		require.Error(t, id.VerifyAccessToken(tok.AccessToken))
	})
	t.Run("IdTokenAsAccess", func(t *testing.T) {
		tok := with(t, oidctest.IdTokenAsAccess)
		require.Equal(t, idToken(t, tok), tok.AccessToken)
		_, err := accessHandler(t, is).Handle(bearer(tok.AccessToken))
		require.Error(t, err)
	})
	t.Run("NoIdToken", func(t *testing.T) {
		_, ok := with(t, oidctest.NoIdToken).Extra("id_token").(string)
		require.False(t, ok)
	})
	t.Run("Deny", func(t *testing.T) {
		is.Fault(oidctest.Deny)
		t.Cleanup(is.Clear)
		_, err := signIn(t, cfg, "n")
		require.EqualError(t, err, "access_denied")
	})
}

func TestARotatedKeyIsPublishedBesideTheOld(t *testing.T) {
	x := require.New(t)
	is := issuer(t)
	p := provider(t, is)
	cfg := pageConfig(p)
	v := p.Verifier(&oidc.Config{ClientID: page})

	before, err := signIn(t, cfg, "n")
	x.NoError(err)
	_, err = v.Verify(t.Context(), idToken(t, before))
	x.NoError(err)

	is.Rotate()
	after, err := signIn(t, cfg, "n")
	x.NoError(err)
	_, err = v.Verify(t.Context(), idToken(t, after))
	x.NoError(err, "a kid it has not seen is fetched")
	_, err = v.Verify(t.Context(), idToken(t, before))
	x.NoError(err, "and the old one is still published")

	// A relying party that comes later finds only the key that signs.
	is.Retire()
	_, err = provider(t, is).Verifier(&oidc.Config{ClientID: page}).Verify(t.Context(), idToken(t, before))
	x.Error(err, "until it is retired")
}

func TestOverTLSOnlyItsOwnClientTrustsIt(t *testing.T) {
	x := require.New(t)
	is := oidctest.NewTLS(t)
	x.True(strings.HasPrefix(is.URL, "https://"))

	_, err := oidc.NewProvider(t.Context(), is.URL)
	x.Error(err)
	_, err = oidc.NewProvider(oidc.ClientContext(t.Context(), is.HTTPClient()), is.URL)
	x.NoError(err)
}

func TestAnInterceptAnswersInstead(t *testing.T) {
	is := issuer(t)
	is.Intercept(func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/.well-known/openid-configuration" {
			return false
		}
		http.Error(w, "down", http.StatusServiceUnavailable)
		return true
	})
	_, err := oidc.NewProvider(t.Context(), is.URL)
	require.ErrorContains(t, err, "503")
	is.Intercept(nil)
	_, err = oidc.NewProvider(t.Context(), is.URL)
	require.NoError(t, err)
}

func TestPromptNoneIsRefusedWhileNobodyIsSignedIn(t *testing.T) {
	x := require.New(t)
	is := issuer(t)
	cfg := pageConfig(provider(t, is))
	none := oauth2.SetAuthURLParam("prompt", "none")

	_, err := signIn(t, cfg, "n", none)
	x.NoError(err, "somebody is, unless said otherwise")

	is.SignInAs("")
	_, err = signIn(t, cfg, "n", none)
	x.EqualError(err, "login_required")
	_, err = signIn(t, cfg, "n")
	x.NoError(err, "only prompt=none is refused")

	is.SignInAs("alice")
	_, err = signIn(t, cfg, "n", none)
	x.NoError(err)
}

func TestSignFillsNothingIn(t *testing.T) {
	x := require.New(t)
	is := issuer(t)
	x.JSONEq(`{"sub":"alice"}`, string(payload(t, is.Sign("at+jwt", map[string]any{"sub": "alice"}))))
	x.Panics(func() { is.Sign("JWT", map[string]any{"f": func() {}}) })

	// What it signs is the issuer's: an API takes one with the whole profile, and
	// refuses the same claims under another type or a key that is not published.
	h := accessHandler(t, is)
	now := time.Now()
	claims := map[string]any{
		"iss": is.URL, "sub": "alice", "aud": is.Resource, "client_id": page, "jti": "1",
		"iat": now.Unix(), "exp": now.Add(time.Minute).Unix(),
	}
	who, err := h.Handle(bearer(is.Sign("at+jwt", claims)))
	x.NoError(err)
	x.Equal("alice", who.Id)
	_, err = h.Handle(bearer(is.Sign("JWT", claims)))
	x.Error(err)
	is.Fault(oidctest.UnknownKey)
	_, err = h.Handle(bearer(is.Sign("at+jwt", claims)))
	x.Error(err)
}

func TestKeyFetchesAreCounted(t *testing.T) {
	x := require.New(t)
	is := issuer(t)
	h := accessHandler(t, is)
	x.Zero(is.KeyFetches(), "discovery is not one")

	tok, err := signIn(t, pageConfig(provider(t, is)), "n")
	x.NoError(err)
	for range 3 {
		_, err = h.Handle(bearer(tok.AccessToken))
		x.NoError(err)
	}
	x.Equal(1, is.KeyFetches(), "kept between calls")
}

func TestStartServesUntilItIsClosed(t *testing.T) {
	x := require.New(t)
	is, err := oidctest.Start("127.0.0.1:0")
	x.NoError(err)
	t.Cleanup(is.Close)
	is.Register(oidctest.Client{Id: page, Secret: secret, Redirects: []string{callback}})

	_, err = signIn(t, pageConfig(provider(t, is)), "n")
	x.NoError(err)

	_, err = oidctest.Start(strings.TrimPrefix(is.URL, "http://"))
	x.Error(err, "the address is taken")

	is.Close()
	_, err = oidc.NewProvider(t.Context(), is.URL)
	x.Error(err)
}

func TestStartRefusesAnAddressAnotherMachineCouldReach(t *testing.T) {
	for _, addr := range []string{":0", "0.0.0.0:0", "[::]:0", "192.0.2.1:0", "10.0.0.1:5556", "localhost:0", "example.test:0", "127.0.0.1.example.test:0"} {
		t.Run(addr, func(t *testing.T) {
			is, err := oidctest.Start(addr)
			require.ErrorContains(t, err, "not a loopback address")
			require.Nil(t, is)
		})
	}
	_, err := oidctest.Start("127.0.0.1")
	require.Error(t, err, "no port")
}
