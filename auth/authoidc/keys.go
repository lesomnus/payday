package authoidc

import (
	"context"
	"errors"

	"github.com/coreos/go-oidc/v3/oidc"
)

// signingAlgs are the algorithms go-oidc verifies, and the ones a verifier made
// from its provider is held to among those discovery advertised. "none" and
// HMAC are not here, whatever an issuer advertises.
var signingAlgs = map[string]bool{
	oidc.RS256: true, oidc.RS384: true, oidc.RS512: true,
	oidc.ES256: true, oidc.ES384: true, oidc.ES512: true,
	oidc.PS256: true, oidc.PS384: true, oidc.PS512: true,
	oidc.EdDSA: true,
}

// keyedVerifier is the provider's own verifier, over a key set that says when
// it could not fetch its keys.
//
// [oidc.IDTokenVerifier] writes the key set's error into a sentence of its own,
// so by the time Verify answers, an issuer that is down and a signature that is
// wrong are both text. The key set is where they are still two things, and a
// provider takes no key set from outside, which is why the verifier is made
// here out of what discovery found.
func keyedVerifier(ctx context.Context, p *oidc.Provider, c Config) (*oidc.IDTokenVerifier, error) {
	return verifierFor(ctx, p, c.Issuer, oidc.Config{ClientID: c.Audience})
}

// The API checks its audience. A terminal checks the ID token's client and
// uses its own clock. Both keep the provider's signing algorithms and keys.
func verifierFor(ctx context.Context, p *oidc.Provider, issuer string, c oidc.Config) (*oidc.IDTokenVerifier, error) {
	var doc struct {
		Issuer string   `json:"issuer"`
		Jwks   string   `json:"jwks_uri"`
		Algs   []string `json:"id_token_signing_alg_values_supported"`
	}
	if err := p.Claims(&doc); err != nil {
		return nil, err
	}

	// Discovery that names another issuer than was asked is refused before
	// this, unless the context says which to expect
	// ([oidc.InsecureIssuerURLContext]) -- and only go-oidc can read what it
	// says. So the verifier is go-oidc's there, and does not tell a key it
	// could not fetch from one that does not fit.
	if doc.Issuer != issuer {
		return p.VerifierContext(ctx, &c), nil
	}

	// None that is known is left to go-oidc, whose default is RS256.
	for _, v := range doc.Algs {
		if signingAlgs[v] {
			c.SupportedSigningAlgs = append(c.SupportedSigningAlgs, v)
		}
	}

	return oidc.NewVerifier(issuer, keySet{oidc.NewRemoteKeySet(ctx, doc.Jwks)}, &c), nil
}

// keySet is a remote key set that records a fetch that failed where
// [watchKeys] asked for it.
type keySet struct{ *oidc.RemoteKeySet }

func (s keySet) VerifySignature(ctx context.Context, jwt string) ([]byte, error) {
	b, err := s.RemoteKeySet.VerifySignature(ctx, jwt)
	if err == nil {
		return b, nil
	}

	// A signature no key verifies is an error of the key set's own, with
	// nothing beneath it. One with something beneath it is the fetch that
	// failed, however it did: an issuer not reached, a status, a document that
	// is not a key set. That is the error's shape and not its sentence, and
	// TestKeysThatCannotBeFetchedAreNotABadToken holds go-oidc to it from both
	// sides.
	if at, ok := ctx.Value(keysKey{}).(*error); ok && errors.Unwrap(err) != nil {
		*at = err
	}

	return nil, err
}

type keysKey struct{}

// watchKeys is a context to verify a token with, and where the failure to fetch
// a key for it is put. One a call, so that a caller is told of the fetch that
// was made or waited for on its account.
func watchKeys(ctx context.Context) (context.Context, *error) {
	at := new(error)

	return context.WithValue(ctx, keysKey{}, at), at
}
