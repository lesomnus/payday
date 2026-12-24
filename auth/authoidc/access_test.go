package authoidc_test

import (
	"context"
	"crypto"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-jose/go-jose/v4"
	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/auth/authoidc"
	"github.com/lesomnus/payday/frame"
	"github.com/stretchr/testify/require"
)

func (p *idp) access(t *testing.T, typ string, claims map[string]any) string {
	t.Helper()
	b, err := json.Marshal(claims)
	require.NoError(t, err)
	s, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: p.key}, (&jose.SignerOptions{}).WithType(jose.ContentType(typ)))
	require.NoError(t, err)
	o, err := s.Sign(b)
	require.NoError(t, err)
	raw, err := o.CompactSerialize()
	require.NoError(t, err)
	return raw
}

func accessGood() map[string]any {
	c := good()
	c["client_id"], c["jti"], c["scope"] = "approvals-ui", "token-1", "jobs.read jobs.approve"
	c["aud"] = []string{"another-resource", audience}
	c["auth_time"] = time.Now().Add(-time.Hour).Unix()
	return c
}

func (p *idp) accessVerifier(aud string, claims authoidc.Claims) auth.Handler {
	keys := &oidc.StaticKeySet{PublicKeys: []crypto.PublicKey{&p.key.PublicKey}}
	// Deliberately skip the library's audience check: AccessVerifier itself
	// must require this resource even for a caller-supplied verifier.
	v := oidc.NewVerifier(issuer, keys, &oidc.Config{SkipClientIDCheck: true})
	return authoidc.AccessVerifier(v, aud, claims)
}

func TestAccessClaimsAndExternalIdentity(t *testing.T) {
	x := require.New(t)
	p := newIdp(t)
	for _, typ := range []string{"at+jwt", "application/at+jwt"} {
		c := accessGood()
		var got authoidc.AccessClaims
		h := p.accessVerifier(audience, func(_ context.Context, token *oidc.IDToken) (auth.Identity, error) {
			var err error
			got, err = authoidc.ReadAccess(token, audience)
			if err != nil {
				return auth.Identity{}, err
			}
			return auth.Identity{Authority: "company-sso", Id: got.Subject, Grant: frame.Whole()}, nil
		})
		id, err := h.Handle(with("Bearer " + p.access(t, typ, c)))
		x.NoError(err)
		x.Equal("company-sso", id.Authority)
		x.Equal(c["sub"], id.Id)
		x.Equal(issuer, got.Issuer)
		x.Equal([]string{"another-resource", audience}, got.Audience)
		x.Equal("approvals-ui", got.ClientId)
		x.Equal("token-1", got.Id)
		x.Equal([]string{"jobs.read", "jobs.approve"}, got.Scope)
		x.Equal(time.Unix(c["auth_time"].(int64), 0).UTC(), got.DateAuthenticated)
		x.Equal(got.DateAuthenticated, id.DateAuthenticated)
		x.Equal(time.Unix(c["iat"].(int64), 0).UTC(), got.DateIssued)
		x.Equal(time.Unix(c["exp"].(int64), 0).UTC(), got.DateExpired)
		x.True(id.Grant.IsWhole(), "scope meanings belong to the app")
	}
	// Authentication evidence and scope may both be absent, and aud may be a
	// single string. A client-credentials subject need not be a payday ID.
	c := accessGood()
	c["sub"], c["aud"] = "robot:issuer-opaque-42", audience
	delete(c, "auth_time")
	delete(c, "scope")
	h := p.accessVerifier(audience, func(_ context.Context, token *oidc.IDToken) (auth.Identity, error) {
		got, err := authoidc.ReadAccess(token, audience)
		x.NoError(err)
		x.Empty(got.Scope)
		x.True(got.DateAuthenticated.IsZero())
		return auth.Identity{Authority: issuer, Id: got.Subject}, nil
	})
	id, err := h.Handle(with("Bearer " + p.access(t, "at+jwt", c)))
	x.NoError(err)
	x.Equal("robot:issuer-opaque-42", id.Id)
	x.True(id.DateAuthenticated.IsZero())
}

func TestAccessTokenProfileRefusesSubstitutes(t *testing.T) {
	p := newIdp(t)
	for _, tc := range []struct {
		name string
		typ  string
		edit func(map[string]any)
	}{
		{"ID token even with client_id", "JWT", nil},
		{"missing type", "", nil},
		{"wrong resource", "at+jwt", func(c map[string]any) { c["aud"] = "elsewhere" }},
		{"missing subject", "at+jwt", func(c map[string]any) { delete(c, "sub") }},
		{"empty subject", "at+jwt", func(c map[string]any) { c["sub"] = "" }},
		{"missing client", "at+jwt", func(c map[string]any) { delete(c, "client_id") }},
		{"empty client", "at+jwt", func(c map[string]any) { c["client_id"] = "" }},
		{"numeric client", "at+jwt", func(c map[string]any) { c["client_id"] = 42 }},
		{"missing token id", "at+jwt", func(c map[string]any) { delete(c, "jti") }},
		{"missing issued", "at+jwt", func(c map[string]any) { delete(c, "iat") }},
		{"null issued", "at+jwt", func(c map[string]any) { c["iat"] = nil }},
		{"string issued", "at+jwt", func(c map[string]any) { c["iat"] = "1234" }},
		{"missing expires", "at+jwt", func(c map[string]any) { delete(c, "exp") }},
		{"expired", "at+jwt", func(c map[string]any) { c["exp"] = time.Now().Add(-time.Minute).Unix() }},
		{"array scope", "at+jwt", func(c map[string]any) { c["scope"] = []string{"read"} }},
		{"null scope", "at+jwt", func(c map[string]any) { c["scope"] = nil }},
		{"tab scope", "at+jwt", func(c map[string]any) { c["scope"] = "read\twrite" }},
		{"empty scope", "at+jwt", func(c map[string]any) { c["scope"] = "read  write" }},
		{"invalid auth time", "at+jwt", func(c map[string]any) { c["auth_time"] = "now" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)
			c := accessGood()
			if tc.edit != nil {
				tc.edit(c)
			}
			called := false
			h := p.accessVerifier(audience, func(context.Context, *oidc.IDToken) (auth.Identity, error) {
				called = true
				return auth.Identity{Id: "invented"}, nil
			})
			_, err := h.Handle(with("Bearer " + p.access(t, tc.typ, c)))
			x.Error(err)
			x.NotErrorIs(err, auth.ErrNoCredential)
			x.False(called, "invalid tokens must not reach the mapper")
		})
	}
	_, err := p.accessVerifier("", nil).Handle(with("Bearer " + p.access(t, "at+jwt", accessGood())))
	require.ErrorIs(t, err, authoidc.ErrNoAudience)
	_, err = authoidc.ReadAccess(nil, audience)
	require.Error(t, err)
	_, err = authoidc.ReadAccess(nil, "")
	require.ErrorIs(t, err, authoidc.ErrNoAudience)
}

func TestEmptySubjectNeverFallsThrough(t *testing.T) {
	p := newIdp(t)
	c := good()
	c["sub"] = ""
	for _, mapper := range []authoidc.Claims{nil, func(context.Context, *oidc.IDToken) (auth.Identity, error) {
		t.Fatal("empty subject reached the mapper")
		return auth.Identity{}, nil
	}} {
		fallback := false
		h := auth.Seq(p.handler(mapper), auth.HandlerFunc(func(context.Context) (auth.Identity, error) {
			fallback = true
			return auth.Identity{Id: "somebody-else"}, nil
		}))
		_, err := h.Handle(with("Bearer " + p.mint(t, c)))
		require.Error(t, err)
		require.NotErrorIs(t, err, auth.ErrNoCredential)
		require.False(t, fallback)
	}
	_, err := authoidc.Subject(t.Context(), &oidc.IDToken{})
	require.Error(t, err)
	require.NotErrorIs(t, err, auth.ErrNoCredential)
}

// TestAConfigThatSaysNothingTakesAccessTokensAlone: an ID token is a credential
// only to a deployment that wrote that it is.
func TestAConfigThatSaysNothingTakesAccessTokensAlone(t *testing.T) {
	x := require.New(t)
	p := newIdp(t)
	var url string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			json.NewEncoder(w).Encode(map[string]any{"issuer": url, "jwks_uri": url + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
		case "/keys":
			json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &p.key.PublicKey, Use: "sig", Algorithm: "RS256"}}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	url = srv.URL
	h, err := authoidc.New(t.Context(), authoidc.Config{Issuer: url, Audience: audience})
	x.NoError(err)
	accepts, err := authoidc.New(t.Context(), authoidc.Config{Issuer: url, Audience: audience, AcceptIdToken: true})
	x.NoError(err)

	c := accessGood()
	c["iss"] = url
	access := with("Bearer " + p.access(t, "at+jwt", c))
	_, err = h.Handle(access)
	x.NoError(err)
	_, err = h.Handle(with("Bearer " + p.access(t, "JWT", c)))
	x.ErrorContains(err, "typ")
	c["aud"] = "elsewhere"
	_, err = h.Handle(with("Bearer " + p.access(t, "at+jwt", c)))
	x.ErrorContains(err, "audience")

	// An ID token, as an issuer types one and as one that says no type.
	id := good()
	id["iss"], id["nonce"] = url, "the-nonce"
	for _, typ := range []string{"JWT", ""} {
		raw := with("Bearer " + p.access(t, typ, id))
		_, err = h.Handle(raw)
		x.ErrorContains(err, "typ")
		x.NotErrorIs(err, auth.ErrNoCredential)
		who, err := accepts.Handle(raw)
		x.NoError(err)
		x.Equal(id["sub"], who.Id)
	}

	// Accepting one asks for no type, and still for the audience.
	_, err = accepts.Handle(access)
	x.NoError(err)
	id["aud"] = "elsewhere"
	_, err = accepts.Handle(with("Bearer " + p.access(t, "JWT", id)))
	x.ErrorContains(err, "audience")
}

// hydraClient is the client a Hydra-shaped token was issued to, and the
// audience of its ID tokens.
const hydraClient = "demo"

// hydraAccess is an access token as Ory Hydra v26 signs one with
// `strategies.access_token: jwt`, claim for claim: typed `JWT` (see
// [idp.access]), scopes in `scp`, no `scope` and no `auth_time`.
func hydraAccess() map[string]any {
	now := time.Now()
	return map[string]any{
		"aud": []string{audience}, "client_id": hydraClient,
		"exp": now.Add(time.Hour).Unix(), "ext": map[string]any{}, "iat": now.Unix(),
		"iss": issuer, "jti": "2a97c08d-access", "nbf": now.Unix(),
		"scp": []string{"openid", "offline", "jobs.read"}, "sub": "01a276da-subject",
	}
}

// hydraId is the ID token Hydra signs beside it.
func hydraId() map[string]any {
	now := time.Now()
	return map[string]any{
		"aud": []string{hydraClient}, "at_hash": "dGhlLWhhc2g", "auth_time": now.Add(-time.Minute).Unix(),
		"exp": now.Add(time.Hour).Unix(), "iat": now.Unix(), "iss": issuer, "jti": "5c1e-id",
		"nonce": "the-nonce", "rat": now.Add(-time.Minute).Unix(), "sid": "a-session", "sub": "01a276da-subject",
	}
}

func (p *idp) untypedVerifier(aud string, claims authoidc.Claims) auth.Handler {
	keys := &oidc.StaticKeySet{PublicKeys: []crypto.PublicKey{&p.key.PublicKey}}
	// As accessVerifier: the audience is the wrapper's to require.
	v := oidc.NewVerifier(issuer, keys, &oidc.Config{SkipClientIDCheck: true})
	return authoidc.UntypedAccessVerifier(v, aud, claims)
}

func TestAnUntypedAccessTokenIsReadWhenTheIssuerSaysSo(t *testing.T) {
	x := require.New(t)
	p := newIdp(t)
	var got authoidc.AccessClaims
	h := p.untypedVerifier(audience, func(_ context.Context, token *oidc.IDToken) (auth.Identity, error) {
		var err error
		got, err = authoidc.ReadAccess(token, audience)
		if err != nil {
			return auth.Identity{}, err
		}
		return auth.Identity{Authority: "roster", Id: got.Subject, Grant: frame.Whole()}, nil
	})
	id, err := h.Handle(with("Bearer " + p.access(t, "JWT", hydraAccess())))
	x.NoError(err)
	x.Equal("01a276da-subject", id.Id)
	x.Equal(hydraClient, got.ClientId)
	x.Equal([]string{"openid", "offline", "jobs.read"}, got.Scope)
	x.True(got.DateAuthenticated.IsZero(), "Hydra writes auth_time in ID tokens only")
	x.True(id.DateAuthenticated.IsZero())

	// The default refuses the same token, by its type.
	_, err = p.accessVerifier(audience, nil).Handle(with("Bearer " + p.access(t, "JWT", hydraAccess())))
	x.ErrorContains(err, "typ at+jwt")

	// A token typed at+jwt is held to what it is held to without the option,
	// and nothing more: its `aud` may name its client too.
	for _, typ := range []string{"at+jwt", "application/at+jwt"} {
		c := accessGood()
		c["aud"] = []string{audience, c["client_id"].(string)}
		c["nonce"] = "not an ID token's here"
		_, err := p.untypedVerifier(audience, nil).Handle(with("Bearer " + p.access(t, typ, c)))
		x.NoError(err, typ)
		_, err = p.accessVerifier(audience, nil).Handle(with("Bearer " + p.access(t, typ, c)))
		x.NoError(err, typ)
	}
}

func TestAnUntypedAccessTokenRefusesAnIdToken(t *testing.T) {
	for _, tc := range []struct {
		name   string
		typ    string
		claims func() map[string]any
		why    string
	}{
		{"Hydra's ID token", "JWT", hydraId, "audience"},
		{"Hydra's ID token with client_id", "JWT", func() map[string]any {
			c := hydraId()
			c["client_id"] = hydraClient
			return c
		}, "audience"},
		// The one the audience rule is for: a client called what the API is,
		// and a consent app that wrote a client_id into its ID token. Nothing
		// else about it tells it from an access token.
		{"ID token of a client called as the API", "JWT", func() map[string]any {
			c := hydraId()
			c["aud"], c["client_id"] = []string{audience}, audience
			delete(c, "nonce")
			delete(c, "at_hash")
			return c
		}, "names its own client as audience"},
		{"nonce", "JWT", func() map[string]any {
			c := hydraAccess()
			c["nonce"] = "the-nonce"
			return c
		}, "nonce or at_hash"},
		{"at_hash", "JWT", func() map[string]any {
			c := hydraAccess()
			c["at_hash"] = "dGhlLWhhc2g"
			return c
		}, "nonce or at_hash"},
		{"null nonce", "JWT", func() map[string]any {
			c := hydraAccess()
			c["nonce"] = nil
			return c
		}, "nonce or at_hash"},
		{"missing type", "", hydraAccess, "typ at+jwt or JWT"},
		{"lower-case type", "jwt", hydraAccess, "typ at+jwt or JWT"},
		{"media type", "application/jwt", hydraAccess, "typ at+jwt or JWT"},
		{"logout token", "logout+jwt", hydraAccess, "typ at+jwt or JWT"},
		{"DPoP proof", "dpop+jwt", hydraAccess, "typ at+jwt or JWT"},
		{"empty audience", "JWT", func() map[string]any {
			c := hydraAccess()
			c["aud"] = []string{}
			return c
		}, "audience"},
		{"wrong resource", "JWT", func() map[string]any {
			c := hydraAccess()
			c["aud"] = []string{"urn:elsewhere:api"}
			return c
		}, "audience"},
		{"missing client", "JWT", func() map[string]any {
			c := hydraAccess()
			delete(c, "client_id")
			return c
		}, "client_id and jti"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)
			p := newIdp(t)
			called := false
			h := p.untypedVerifier(audience, func(context.Context, *oidc.IDToken) (auth.Identity, error) {
				called = true
				return auth.Identity{Id: "invented"}, nil
			})
			_, err := h.Handle(with("Bearer " + p.access(t, tc.typ, tc.claims())))
			x.ErrorContains(err, tc.why)
			x.NotErrorIs(err, auth.ErrNoCredential)
			x.False(called, "invalid tokens must not reach the mapper")
		})
	}
	_, err := newIdp(t).untypedVerifier("", nil).Handle(with("Bearer x"))
	require.ErrorIs(t, err, authoidc.ErrNoAudience)
}

func TestAnUntypedAccessTokenIsAnAccessToken(t *testing.T) {
	_, err := authoidc.New(t.Context(), authoidc.Config{Issuer: issuer, Audience: audience, AcceptIdToken: true, UntypedAccessToken: true, Lazy: true})
	require.ErrorContains(t, err, "set one of them")
	_, err = authoidc.New(t.Context(), authoidc.Config{Issuer: issuer, Audience: audience, UntypedAccessToken: true, Lazy: true})
	require.NoError(t, err)
}

func TestScopeIsReadFromScpWhenThereIsNoScope(t *testing.T) {
	p := newIdp(t)
	read := func(t *testing.T, edit func(map[string]any)) (authoidc.AccessClaims, error) {
		c := accessGood()
		delete(c, "scope")
		edit(c)
		var got authoidc.AccessClaims
		var rerr error
		h := p.accessVerifier(audience, func(_ context.Context, token *oidc.IDToken) (auth.Identity, error) {
			got, rerr = authoidc.ReadAccess(token, audience)
			return auth.Identity{Id: "x"}, nil
		})
		_, err := h.Handle(with("Bearer " + p.access(t, "at+jwt", c)))
		if err != nil {
			return got, err
		}
		return got, rerr
	}
	t.Run("an array", func(t *testing.T) {
		got, err := read(t, func(c map[string]any) { c["scp"] = []string{"jobs.read", "jobs.approve"} })
		require.NoError(t, err)
		require.Equal(t, []string{"jobs.read", "jobs.approve"}, got.Scope)
	})
	t.Run("an empty array", func(t *testing.T) {
		got, err := read(t, func(c map[string]any) { c["scp"] = []string{} })
		require.NoError(t, err)
		require.Empty(t, got.Scope)
	})
	t.Run("scope wins", func(t *testing.T) {
		got, err := read(t, func(c map[string]any) {
			c["scope"], c["scp"] = "jobs.read", []string{"jobs.read", "jobs.approve"}
		})
		require.NoError(t, err)
		require.Equal(t, []string{"jobs.read"}, got.Scope)
	})
	t.Run("scope wins over a malformed scp", func(t *testing.T) {
		got, err := read(t, func(c map[string]any) { c["scope"], c["scp"] = "jobs.read", 42 })
		require.NoError(t, err)
		require.Equal(t, []string{"jobs.read"}, got.Scope)
	})
	for name, scp := range map[string]any{
		"string":          "jobs.read jobs.approve",
		"number":          42,
		"null":            nil,
		"object":          map[string]any{"jobs.read": true},
		"number element":  []any{"jobs.read", 42},
		"null element":    []any{"jobs.read", nil},
		"empty element":   []string{"jobs.read", ""},
		"space element":   []string{"jobs.read jobs.approve"},
		"invalid element": []string{"jobs\\read"},
		"nested array":    []any{[]string{"jobs.read"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := read(t, func(c map[string]any) { c["scp"] = scp })
			require.Error(t, err)
			require.NotErrorIs(t, err, auth.ErrNoCredential)
		})
	}
}

func TestOnlyJwtLeavesAnOpaqueBearerToTheHandlerAfterIt(t *testing.T) {
	p := newIdp(t)
	store := auth.NewMemTokenStore()
	store.Add("opaque-key", auth.Identity{Id: "robot", Grant: frame.Whole()}, time.Time{})
	store.Add("one.dot", auth.Identity{Id: "dotted", Grant: frame.Whole()}, time.Time{})

	// The handler after it knows every one of the JWTs below, and is not to be
	// asked about any.
	asked := []string{}
	after := auth.Bearer(auth.TokenStoreFunc(func(ctx context.Context, token string) (auth.Identity, error) {
		asked = append(asked, token)
		return store.Lookup(ctx, token)
	}))
	h := auth.Seq(authoidc.OnlyJwt(p.accessVerifier(audience, nil)), after)

	good := p.access(t, "at+jwt", accessGood())
	expired := accessGood()
	expired["exp"] = time.Now().Add(-time.Minute).Unix()
	for _, v := range []string{p.access(t, "at+jwt", expired), p.access(t, "JWT", accessGood()), good + "x", "a.b.c", ".."} {
		store.Add(v, auth.Identity{Id: "somebody", Grant: frame.Whole()}, time.Time{})
	}

	t.Run("a good JWT is read here", func(t *testing.T) {
		id, err := h.Handle(with("Bearer " + good))
		require.NoError(t, err)
		require.Equal(t, authoidc.Method, id.Method)
	})
	for _, tc := range []struct{ token, id string }{{"opaque-key", "robot"}, {"one.dot", "dotted"}} {
		t.Run(tc.token+" is read by the next", func(t *testing.T) {
			id, err := h.Handle(with("Bearer " + tc.token))
			require.NoError(t, err)
			require.Equal(t, tc.id, id.Id)
			require.Equal(t, auth.MethodBearer, id.Method)
		})
	}
	for _, v := range []string{"unknown", "", "a.b.c.d.e"} {
		t.Run("opaque and bad is the next one's to refuse: "+v, func(t *testing.T) {
			_, err := h.Handle(with("Bearer " + v))
			require.Error(t, err)
			require.NotErrorIs(t, err, auth.ErrNoCredential)
		})
	}

	asked = asked[:0]
	for name, v := range map[string]string{
		"expired":          p.access(t, "at+jwt", expired),
		"an ID token":      p.access(t, "JWT", accessGood()),
		"a bad signature":  good + "x",
		"three parts":      "a.b.c",
		"three empty ones": "..",
	} {
		t.Run("a bad JWT stops the search: "+name, func(t *testing.T) {
			_, err := h.Handle(with("Bearer " + v))
			require.Error(t, err)
			require.NotErrorIs(t, err, auth.ErrNoCredential)
			require.Empty(t, asked)
		})
	}

	t.Run("nothing said is nothing said", func(t *testing.T) {
		for _, ctx := range []context.Context{context.Background(), with("Basic a.b.c")} {
			_, err := authoidc.OnlyJwt(p.accessVerifier(audience, nil)).Handle(ctx)
			require.ErrorIs(t, err, auth.ErrNoCredential)
		}
	})
}
