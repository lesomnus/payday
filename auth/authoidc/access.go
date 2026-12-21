package authoidc

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/lesomnus/payday/auth"
)

// AccessClaims is the common part of an RFC 9068 access token. Scope is the
// issuer's vocabulary, not a payday grant: the app decides which operations
// those words permit. ClientId names the OAuth client, not necessarily a person.
type AccessClaims struct {
	Issuer            string
	Subject           string
	Audience          []string
	ClientId          string
	Scope             []string
	Id                string // jti, the token identifier, not the subject
	DateIssued        time.Time
	DateExpired       time.Time
	DateAuthenticated time.Time
}

// AccessVerifier is Verifier for an API accepting RFC 9068 access tokens.
// It verifies the signature first, then checks the protected type and required
// claims before calling the app's mapper. Audience is required even if the
// supplied verifier was configured to skip that check. Nil claims is Subject.
// The supplied verifier must still verify the issuer, signature and expiry.
func AccessVerifier(v *oidc.IDTokenVerifier, audience string, claims Claims) auth.Handler {
	if audience == "" {
		return auth.HandlerFunc(func(context.Context) (auth.Identity, error) {
			return auth.Identity{}, ErrNoAudience
		})
	}
	return verifier(v, claims, audience, false)
}

// UntypedAccessVerifier is [AccessVerifier] for an issuer that does not type
// its access tokens as RFC 9068 asks, which is what [Config.UntypedAccessToken]
// says to [New]. Read that field's comment before using it: what it checks in
// place of the protected type, and the deployment it is safe for.
func UntypedAccessVerifier(v *oidc.IDTokenVerifier, audience string, claims Claims) auth.Handler {
	if audience == "" {
		return auth.HandlerFunc(func(context.Context) (auth.Identity, error) {
			return auth.Identity{}, ErrNoAudience
		})
	}
	return verifier(v, claims, audience, true)
}

// ReadAccess reads claims from a token already verified by AccessVerifier or
// New with Config.AccessToken. It checks the audience and required claims, but
// does not verify a signature or the protected header: an IDToken alone does
// not retain that header. It must never replace the handler's verification.
// Missing auth_time remains zero; iat is not evidence of a fresh sign-in.
//
// Scope is read from `scope`, a space-separated string, and when there is no
// `scope` from `scp`, an array of strings, which is what Hydra writes by
// default. Each word is held to the same rule either way, and
// any other form of either claim is refused rather than read as no scope.
func ReadAccess(t *oidc.IDToken, audience string) (AccessClaims, error) {
	if audience == "" {
		return AccessClaims{}, ErrNoAudience
	}
	if t == nil || t.Issuer == "" || t.Subject == "" || !slices.Contains(t.Audience, audience) {
		return AccessClaims{}, fmt.Errorf("%s: invalid access-token issuer, subject or audience", Method)
	}
	var c struct {
		ClientId string          `json:"client_id"`
		Id       string          `json:"jti"`
		Scope    json.RawMessage `json:"scope"`
		Scp      json.RawMessage `json:"scp"`
		Issued   json.RawMessage `json:"iat"`
		Expires  json.RawMessage `json:"exp"`
	}
	if err := t.Claims(&c); err != nil {
		return AccessClaims{}, fmt.Errorf("%s: invalid access-token claims: %w", Method, err)
	}
	if strings.TrimSpace(c.ClientId) == "" || strings.TrimSpace(c.Id) == "" {
		return AccessClaims{}, fmt.Errorf("%s: access token requires client_id and jti", Method)
	}
	issued, err := numericDate(c.Issued, "iat")
	if err != nil {
		return AccessClaims{}, err
	}
	expires, err := numericDate(c.Expires, "exp")
	if err != nil {
		return AccessClaims{}, err
	}
	date, err := authenticatedDate(t)
	if err != nil {
		return AccessClaims{}, err
	}
	var scopes []string
	switch {
	case len(c.Scope) > 0:
		var scope string
		if string(c.Scope) == "null" || json.Unmarshal(c.Scope, &scope) != nil {
			return AccessClaims{}, fmt.Errorf("%s: scope must be a space-separated string", Method)
		}
		scopes = strings.Split(scope, " ")
	case len(c.Scp) > 0:
		// Only when there is no `scope`: an issuer writing both (Hydra's
		// `scope_claim: both`) writes the same words twice, and `scope` is the
		// one RFC 9068 names. `scp` is not read beside it, so a disagreement
		// cannot widen what `scope` says.
		//
		// A string is refused rather than split: Entra writes `scp` as one,
		// and a claim whose form differs by issuer is read in the one form
		// this was written against, not guessed at.
		if string(c.Scp) == "null" || json.Unmarshal(c.Scp, &scopes) != nil {
			return AccessClaims{}, fmt.Errorf("%s: scp must be an array of strings", Method)
		}
	}
	for _, scope := range scopes {
		if scope == "" {
			return AccessClaims{}, fmt.Errorf("%s: empty scope", Method)
		}
		// OAuth scope-token is printable ASCII except quote and backslash.
		for _, ch := range scope {
			if ch < 0x21 || ch > 0x7e || ch == '"' || ch == '\\' {
				return AccessClaims{}, fmt.Errorf("%s: invalid scope", Method)
			}
		}
	}
	if len(scopes) == 0 {
		scopes = nil
	}
	return AccessClaims{
		Issuer: t.Issuer, Subject: t.Subject, Audience: slices.Clone(t.Audience),
		ClientId: c.ClientId, Id: c.Id, Scope: scopes,
		DateIssued: issued, DateExpired: expires, DateAuthenticated: date,
	}, nil
}

// Read only after the exact compact token has passed Verify. This is a check
// on signed metadata, not a second JWT signature implementation.
//
// It answers whether the token was typed at+jwt. With untyped it also takes
// `JWT`, which Hydra writes on its access and ID tokens alike, and answers
// false for it, so that the caller holds the token to what tells an access
// token from an ID token without the type. `JWT` is taken as Hydra spells it
// and in no other case: RFC 7515 §4.1.9 recommends the upper case, at+jwt is
// compared exactly too, and the option exists for issuers that write that
// constant, not for every spelling of "a JWT". No type at all is refused in
// either mode: an issuer that writes none is not the one this was asked for.
func accessType(raw string, untyped bool) (bool, error) {
	first, _, ok := strings.Cut(raw, ".")
	var header struct {
		Type string `json:"typ"`
	}
	b, err := base64.RawURLEncoding.DecodeString(first)
	if !ok || err != nil || json.Unmarshal(b, &header) != nil {
		return false, fmt.Errorf("%s: access token requires protected typ at+jwt", Method)
	}
	switch {
	case header.Type == "at+jwt" || header.Type == "application/at+jwt":
		return true, nil
	case untyped && header.Type == "JWT":
		return false, nil
	case untyped:
		return false, fmt.Errorf("%s: access token requires protected typ at+jwt or JWT", Method)
	}
	return false, fmt.Errorf("%s: access token requires protected typ at+jwt", Method)
}

// untypedAccess refuses an untyped token that reads as an ID token, which the
// protected type would otherwise have refused. Only after ReadAccess has
// accepted it, so `client_id` is there and `aud` names this resource.
//
// What tells them apart is the audience (RFC 8725 §3.12): an ID token is for
// the client that asked for it, so its `aud` is that client's id, and an
// access token is for the API. A token whose `aud` holds its own `client_id`
// is a client's, however else it is shaped. That holds only while no client
// of the issuer is called what the API is, which is the deployment's to keep
// (see [Config.UntypedAccessToken]); this is that condition checked on each
// token, for an ID token that also carries a `client_id`.
//
// `nonce` and `at_hash` belong to ID tokens alone and are refused besides,
// though not every ID token has them. `azp` is not looked at: Hydra writes it
// on neither kind, and other issuers write it on access tokens too, so it
// would refuse an access token or tell nothing.
func untypedAccess(t *oidc.IDToken) error {
	var c struct {
		ClientId string          `json:"client_id"`
		Nonce    json.RawMessage `json:"nonce"`
		Hash     json.RawMessage `json:"at_hash"`
	}
	if err := t.Claims(&c); err != nil {
		return fmt.Errorf("%s: invalid access-token claims: %w", Method, err)
	}
	if slices.Contains(t.Audience, c.ClientId) {
		return fmt.Errorf("%s: untyped access token names its own client as audience, as an ID token does", Method)
	}
	if len(c.Nonce) > 0 || len(c.Hash) > 0 {
		return fmt.Errorf("%s: untyped access token carries nonce or at_hash, as an ID token does", Method)
	}
	return nil
}
