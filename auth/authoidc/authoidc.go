// Package authoidc reads the token an external identity provider issued.
//
// It is [auth.Bearer]'s counterpart for a deployment whose credentials come
// from somewhere else -- Hydra, Entra, Keycloak, a customer's own IdP. Where
// `Bearer` takes an opaque string and asks a store what it stands for, this
// takes a signed JWT and finds out by reading it.
//
// # Why it is its own package
//
// Verifying a JWT means fetching a key set over HTTP and tracking its
// rotation, and that is a dependency an app authenticating by certificate has
// no reason to carry. `config/dbpgx` is here for the same reason: a thing you
// import when you have decided to use it.
//
// # Signing in through the issuer
//
// [Page] is the relying party for a browser: the round trip to the issuer and
// back, ending in an [authsession] session, and the sign-out that ends both.
// What the issuer asks of the person -- a password, a second factor, which
// connection -- is the issuer's and none of this package's; what is this
// package's is that the round trip is the browser's own and finished once,
// and that what comes back is checked the way OIDC Core asks a relying party
// to check it. [Terminal] is the same for a command line: a sign-in on
// loopback or by device code -- which one run may begin and a later one finish
// -- a login file, an access token renewed before it ends, and a sign-out that
// revokes. The commands over it are the app's or its identity store's to write,
// and `pdcmd.Login` puts its token on every other command's calls. [TerminalWay]
// is how a server tells a command line which issuer that is. `oidctest` is an
// issuer to try both against.
//
// # What it does not do
//
// It does not decide who the token names. It reads claims into an
// [auth.Identity], which is text, and an app's `Resolver` looks that up against
// its own rows. That is the same boundary every handler in `auth` sits on.
//
// # What it verifies
//
//	signature   against the issuer's JWKS, following rotation
//	iss         the issuer it was configured with
//	aud         this app, which is the check most often left out
//	exp / nbf   the window it is good for
//	alg         the issuer's advertised algorithms, never "none"
//
// The verification is [oidc.IDTokenVerifier]'s. Writing it here would be
// writing an alg-confusion bug.
package authoidc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"google.golang.org/grpc/metadata"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/frame"
)

// Method is what this handler calls itself in [auth.Identity.Method].
const Method = "oidc"

// Claims is how a token's claims become an identity.
//
// It exists because the names are the deployment's. `sub` is standardised and
// nothing else is: which claim holds the tenant, whether there is a site claim,
// what a role is called -- all of that is what somebody configured their IdP to
// put there, and a framework that picked names would be picking somebody's IdP.
//
// What it must fill is enough for a `Resolver` to find somebody: either
// [auth.Identity.Id], or [auth.Identity.Tenant] and [auth.Identity.Alias]
// together.
//
// Verifier fills Method and DateAuthenticated from the verified token; a Claims
// callback cannot replace auth_time with issuance or the current clock. The
// identity ends when the token does: DateExpired is the token's when the
// callback leaves it out or answers a later one, and an earlier one is kept.
//
// What it must not do is decide anything. A claim saying "admin" is a claim,
// and what an admin may do is `gate.Policy`'s to say against a row that was
// read. See [Subject] for the ordinary case.
type Claims func(ctx context.Context, t *oidc.IDToken) (auth.Identity, error)

// Subject is the [Claims] that reads `sub` as the actor's identifier, which is
// what an IdP holding the app's own user IDs looks like.
//
//	{"sub": "0199c3f4-2a10-8002-...", "exp": 1893456000}
//
// Nothing else is read. A tenant claim is deliberately not: the tenant a
// credential names is a claim to be disagreed with -- see
// [auth.Identity.TenantId] -- and the row the resolver reads is what actually
// says which tenant holds the actor. A deployment that wants the claim carried
// anyway, so that the interceptor can refuse a token that disagrees, writes its
// own [Claims] and fills `TenantId`.
func Subject(_ context.Context, t *oidc.IDToken) (auth.Identity, error) {
	if t.Subject == "" {
		return auth.Identity{}, fmt.Errorf("%s: the token names nobody", Method)
	}

	return auth.Identity{
		Id: t.Subject,

		// Whole, because a token that says nothing about being narrowed is not
		// narrowed. An attenuated one is a [Claims] that reads whatever claim
		// the issuer was told to put it in and answers a narrower grant --
		// which is the direction that is safe to get wrong, since a grant only
		// ever takes away.
		Grant:       frame.Whole(),
		DateExpired: t.Expiry,
	}, nil
}

// Config is what a deployment has to say to read its provider's tokens.
type Config struct {
	// Issuer is the provider, as the `iss` claim spells it. Its metadata is
	// fetched from `<Issuer>/.well-known/openid-configuration`.
	Issuer string

	// Audience is what this app is called to the provider, and a token that
	// does not name it is refused.
	//
	// It is required, and that is the point. A verifier that skips the
	// audience accepts a token minted for **any** relying party of the same
	// issuer, which is a token somebody else's app can be talked into handing
	// over. It is the check most often left out and the one worth being unable
	// to leave out.
	Audience string

	// AcceptIdToken takes an OIDC ID token for a credential, and without it a
	// token is held to the RFC 9068 access-token profile: a protected at+jwt
	// type, client_id, jti and this resource's audience among the rest.
	//
	// An ID token says to the client a person signed in to that they did. It
	// was not issued to call an API with, and whoever holds one -- a page, a
	// log it was written to -- can call this one as the person. So set it only
	// for an endpoint that is meant to be called that way. It drops every
	// check of the profile rather than turning them around: whatever the
	// issuer signed for Audience is taken, an access token too.
	//
	// It is not the setting for an issuer whose access tokens are refused
	// because they are typed `JWT`, which is UntypedAccessToken.
	AcceptIdToken bool

	// UntypedAccessToken says the issuer does not type its access tokens as
	// RFC 9068 §4 asks: their protected `typ` is `JWT`, as on its ID tokens,
	// rather than at+jwt. Ory Hydra is one; its type is a constant no setting
	// changes. It changes nothing for a token typed at+jwt, and is refused
	// beside AcceptIdToken, which asks for no type at all.
	//
	// A token typed `JWT` is held to the rest of the profile, and is refused
	// besides when its `aud` holds its own `client_id`, or it carries `nonce` or
	// `at_hash`. What tells it from an ID token is then the audience alone, which
	// RFC 8725 §3.12 allows in place of the type: an ID token is for a client, an
	// access token for this API. So this is safe only where Audience is the id of
	// no client at the issuer -- an identifier such as `urn:example:widget:api`,
	// never the client id the app's page or terminal signs in as -- and where
	// whatever writes claims into the issuer's ID tokens, Hydra's consent app, is
	// trusted not to write a misleading one there, such as an `aud` or a
	// `client_id`.
	UntypedAccessToken bool

	// Lazy defers discovery as well as key fetching until a Bearer credential
	// arrives. Public calls and other authentication methods need no issuer.
	Lazy bool

	// RefreshInterval bounds remote discovery/JWKS requests, including failed
	// fetches and unknown-key misses. Zero means one minute; negative is invalid.
	// Concurrent misses share one request. Key rotation may wait this long.
	RefreshInterval time.Duration

	// Claims turns a verified token into an identity, and nil is [Subject].
	Claims Claims
}

// ErrNoAudience is a configuration with no audience in it.
var ErrNoAudience = errors.New("authoidc: no audience; a token for any relying party would be accepted")

// New reads the provider's metadata and answers a handler for its access
// tokens. An ID token is refused unless Config.AcceptIdToken says otherwise.
//
// By default discovery happens here, so an unavailable issuer can fail startup.
// Config.Lazy defers it until the first Bearer credential; JWKS fetching is lazy
// in either mode. An issuer whose discovery or whose keys could not be fetched
// when a token needs them is [auth.ErrUnavailable], and not a bad token. Remote misses are coalesced and rate limited per handler.
// Reuse the handler for the life of the server to retain its cache and limit.
//
//	h, err := authoidc.New(ctx, authoidc.Config{
//		Issuer:   "https://auth.example.com",
//		Audience: "urn:example:widget:api",
//	})
//	...
//	chain.WithUnary(auth.InterceptorUnary(pd.App, auth.Seq(h, auth.MTls()), Resolver(s.Ungated), auth.PublicDefault))
func New(ctx context.Context, c Config) (auth.Handler, error) {
	if c.Audience == "" {
		return nil, ErrNoAudience
	}

	if c.UntypedAccessToken && c.AcceptIdToken {
		return nil, fmt.Errorf("authoidc: AcceptIdToken asks for no type of token, and UntypedAccessToken is about one; set one of them")
	}

	if c.RefreshInterval < 0 {
		return nil, fmt.Errorf("authoidc: negative refresh interval")
	}
	if c.RefreshInterval == 0 {
		c.RefreshInterval = time.Minute
	}
	ctx = limitedClient(ctx, c.RefreshInterval)
	if c.Lazy {
		return &lazyHandler{config: c, context: context.WithoutCancel(ctx)}, nil
	}
	return discover(ctx, c)
}

func discover(ctx context.Context, c Config) (auth.Handler, error) {
	p, err := oidc.NewProvider(ctx, c.Issuer)
	if err != nil {
		return nil, fmt.Errorf("authoidc: %s: %w", c.Issuer, err)
	}
	v, err := keyedVerifier(ctx, p, c)
	if err != nil {
		return nil, fmt.Errorf("authoidc: %s: %w", c.Issuer, err)
	}
	if c.AcceptIdToken {
		return Verifier(v, c.Claims), nil
	}
	if c.UntypedAccessToken {
		return UntypedAccessVerifier(v, c.Audience, c.Claims), nil
	}
	return AccessVerifier(v, c.Audience, c.Claims), nil
}

// Verifier is [New] with [Config.AcceptIdToken], for a verifier that was made
// some other way: it takes whatever `v` verifies, an ID token among it. For an
// API, [AccessVerifier] is the one that takes access tokens alone.
//
// It is here for the deployment that cannot do discovery -- an air-gapped one
// whose key set is a file, a test that mints its own tokens -- and for nothing
// else. Everything after the verifying is the same. What is not is a key set
// that fetches: this cannot tell its failure from a signature that is wrong,
// and [New] can, because the key set is its own.
func Verifier(v *oidc.IDTokenVerifier, claims Claims) auth.Handler {
	return verifier(v, claims, "", false)
}

// untyped is [Config.UntypedAccessToken], and means nothing without
// accessAudience.
func verifier(v *oidc.IDTokenVerifier, claims Claims, accessAudience string, untyped bool) auth.Handler {
	if claims == nil {
		claims = Subject
	}

	return auth.HandlerFunc(func(ctx context.Context) (auth.Identity, error) {
		md, ok := metadata.FromIncomingContext(ctx)
		if !ok {
			return auth.Identity{}, auth.ErrNoCredential
		}

		for _, s := range md.Get(auth.Header) {
			raw, ok := strings.CutPrefix(s, auth.BearerScheme+" ")
			if !ok {
				continue
			}

			asked, unfetched := watchKeys(ctx)
			t, err := v.Verify(asked, strings.TrimSpace(raw))
			if err != nil {
				// No key to check it with is not a token that is no good. A
				// token under a key this has never seen, or whose signature
				// fails under the ones it has, is one the issuer may have
				// rotated to, so while the keys cannot be fetched nobody can
				// say of either.
				if *unfetched != nil {
					return auth.Identity{}, fmt.Errorf("%w: %s: the issuer's signing keys: %s", auth.ErrUnavailable, Method, *unfetched)
				}

				// A token that is present and does not verify stops the
				// search. Falling through would serve the caller as whatever
				// the next handler makes of them, which is a question nobody
				// asked -- see [auth.Seq].
				//
				// What it says is not passed on: the interceptor answers with
				// one sentence for every token that is no good, and logs this
				// ([auth.Refusal]). Whether the signature was wrong, the
				// audience was somebody else's or it expired an hour ago is
				// for whoever reads the log, and a caller who is told which
				// one learns something about a token they do not hold.
				return auth.Identity{}, fmt.Errorf("%s: %w", Method, err)
			}

			// A presented token with no subject is malformed, even when a custom
			// mapper could invent an identity. It must not fall through to [auth.MTls].
			if t.Subject == "" {
				return auth.Identity{}, fmt.Errorf("%s: the token names nobody", Method)
			}
			if accessAudience != "" {
				typed, err := accessType(strings.TrimSpace(raw), untyped)
				if err != nil {
					return auth.Identity{}, err
				}
				if _, err := ReadAccess(t, accessAudience); err != nil {
					return auth.Identity{}, err
				}
				if !typed {
					if err := untypedAccess(t); err != nil {
						return auth.Identity{}, err
					}
				}
			}

			date, err := authenticatedDate(t)
			if err != nil {
				return auth.Identity{}, err
			}
			id, err := claims(ctx, t)
			if err != nil {
				return auth.Identity{}, err
			}

			// Written here rather than trusted to the claims function, for the
			// reason [auth.TokenStore] gives: how somebody authenticated is not
			// the answer's to give.
			id.Method = Method
			id.DateAuthenticated = date

			// And an identity is good for no longer than its token: a hook
			// may answer an earlier end, and a later one is the token's.
			if !t.Expiry.IsZero() && (id.DateExpired.IsZero() || id.DateExpired.After(t.Expiry)) {
				id.DateExpired = t.Expiry
			}

			return id, nil
		}

		return auth.Identity{}, auth.ErrNoCredential
	})
}

// OnlyJwt passes a bearer that is not three dot-separated parts on as no
// credential, so that the handler after it in [auth.Seq] can read it. One that
// is, and is bad, is still refused here and by nobody else.
//
// It is for a server that takes an issuer's access tokens beside opaque keys
// of its own, which arrive under the same scheme:
//
//	auth.Seq(authoidc.OnlyJwt(h), auth.Bearer(keys))
//
// Put a handler that reads a bearer after it. An opaque token passed on to one
// that does not is a token nobody refused: before [auth.MTls] alone, whoever
// presents it is served as their certificate.
//
// The shape is all it looks at, so an issuer whose access tokens are opaque is
// not served by this: they are passed on as the app's own keys are. And an
// app's key never has exactly two dots in it, or it is read here as a JWT and
// refused.
func OnlyJwt(h auth.Handler) auth.Handler {
	return auth.HandlerFunc(func(ctx context.Context) (auth.Identity, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		for _, s := range md.Get(auth.Header) {
			raw, ok := strings.CutPrefix(s, auth.BearerScheme+" ")
			if !ok {
				continue
			}
			if strings.Count(raw, ".") != 2 {
				return auth.Identity{}, auth.ErrNoCredential
			}

			// The first bearer alone, which is the one [New]'s handler and
			// [auth.Bearer] read.
			break
		}

		return h.Handle(ctx)
	})
}

// Blocked wraps a handler so that a credential a deployment has taken away is
// refused before it is served.
//
// A signed token is good until it expires, which is what makes it cheap and
// what makes revoking one hard. The usual answers are short lifetimes and a
// list of what has been withdrawn; this is where the second one goes.
//
//	h = authoidc.Blocked(h, func(ctx context.Context, id auth.Identity) (bool, error) {
//		return revoked.Has(ctx, id.Id)
//	})
//
// `is` is asked on every call, so it must be a **local** answer -- a cached
// copy the provider pushes to, a table this deployment already reads. Asking
// the provider itself on every request is the anti-pattern this is meant to
// avoid: it undoes what a signed token is for and makes the provider a single
// point of failure for every call.
//
// An `is` that cannot answer should say so rather than guess. The error is
// passed on, and [auth.ErrUnavailable] is how it asks the caller to come back
// instead of telling them their credential is bad.
func Blocked(h auth.Handler, is func(ctx context.Context, id auth.Identity) (bool, error)) auth.Handler {
	return auth.HandlerFunc(func(ctx context.Context) (auth.Identity, error) {
		id, err := h.Handle(ctx)
		if err != nil {
			return auth.Identity{}, err
		}

		blocked, err := is(ctx, id)
		if err != nil {
			return auth.Identity{}, err
		}
		if blocked {
			return auth.Identity{}, fmt.Errorf("%s: withdrawn", Method)
		}

		return id, nil
	})
}

// auth_time describes the original authentication, including in a refreshed
// token. iat describes issuance and cannot substitute for missing evidence.
// Only inspect these claims after the library has verified the token.
func authenticatedDate(token *oidc.IDToken) (time.Time, error) {
	var claims struct {
		Date json.RawMessage `json:"auth_time"`
	}
	if err := token.Claims(&claims); err != nil {
		return time.Time{}, fmt.Errorf("%s: invalid authentication claims", Method)
	}
	if len(claims.Date) == 0 {
		return time.Time{}, nil
	}
	return numericDate(claims.Date, "auth_time")
}

func numericDate(raw json.RawMessage, name string) (time.Time, error) {
	var seconds float64
	if len(raw) == 0 || string(raw) == "null" || json.Unmarshal(raw, &seconds) != nil || math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < -62135596800 || seconds >= 253402300800 {
		return time.Time{}, fmt.Errorf("%s: invalid %s", Method, name)
	}
	whole := math.Floor(seconds)
	return time.Unix(int64(whole), int64((seconds-whole)*1e9)).UTC(), nil
}
