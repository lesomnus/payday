package authoidc_test

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-jose/go-jose/v4"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/auth/authoidc"
)

// TestKeysThatCannotBeFetchedAreNotABadToken: a token is good or it is not, and
// an issuer whose keys cannot be fetched leaves nobody able to say. Told that
// its token is bad, a caller goes for another from the issuer that is down.
func TestKeysThatCannotBeFetchedAreNotABadToken(t *testing.T) {
	one, two := newIdp(t), newIdp(t)

	answer := func(code int, body string) func(*http.Request) (*http.Response, error) {
		return func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: code, Status: fmt.Sprint(code), Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
		}
	}
	outages := map[string]func(*http.Request) (*http.Response, error){
		"not reached": func(*http.Request) (*http.Response, error) {
			return nil, errors.New("dial tcp 10.0.0.5:443: connect: connection refused")
		},
		"a connection cut":    func(*http.Request) (*http.Response, error) { return nil, io.EOF },
		"a status":            answer(http.StatusServiceUnavailable, "down"),
		"a page and no keys":  answer(http.StatusOK, "<html>maintenance</html>"),
		"a key that is wrong": answer(http.StatusOK, `{"keys":[{"kty":"RSA","kid":"one","n":"","e":""}]}`),
		"more than is read":   answer(http.StatusOK, strings.Repeat(" ", (4<<20)+1)),
	}

	for what, down := range outages {
		t.Run(what, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				x := require.New(t)

				remote := &remoteIssuer{keys: []jose.JSONWebKey{one.jwk("one")}}
				out := true
				client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
					if out && r.URL.Path == "/keys" {
						return down(r)
					}
					return remote.roundTrip(r)
				})}
				h, err := authoidc.New(oidc.ClientContext(t.Context(), client), authoidc.Config{Issuer: issuer, Audience: audience})
				x.NoError(err)

				refused := func(raw string, unavailable bool) {
					_, err := h.Handle(with("Bearer " + raw))
					x.Error(err)
					x.Equal(unavailable, errors.Is(err, auth.ErrUnavailable), "%v", err)
					x.NotErrorIs(err, auth.ErrNoCredential)
				}

				// No key yet, and one asked for inside the interval, which is
				// told what the first was.
				valid := one.keyed(t, "one")
				refused(valid, true)
				refused(valid, true)

				// The issuer is back, and a token no key of it verifies is a
				// bad one again, under a known kid and under an unknown one.
				out = false
				time.Sleep(time.Minute)
				_, err = h.Handle(with("Bearer " + valid))
				x.NoError(err)
				refused(two.keyed(t, "one"), false)
				refused(two.keyed(t, "two"), false)

				// Down again with a key in hand: what that key verifies is
				// served, what it does not may be a key this has not seen, and
				// what no key is needed for is refused as it is.
				out = true
				time.Sleep(time.Minute)
				_, err = h.Handle(with("Bearer " + valid))
				x.NoError(err)
				refused(two.keyed(t, "two"), true)
				refused("not-a-token", false)
			})
		})
	}
}

// TestDiscoveredAlgorithmsAreTheOnesTaken: an issuer that advertises what no
// verifier should take is not taken at its word.
func TestDiscoveredAlgorithmsAreTheOnesTaken(t *testing.T) {
	p := newIdp(t)
	for algs, served := range map[string]bool{
		`["RS256"]`:         true,
		`["ES256","RS256"]`: true,
		`["ES256"]`:         false,
		`["none","HS256"]`:  true, // none that is known, so go-oidc's default
		`[]`:                true,
	} {
		t.Run(algs, func(t *testing.T) {
			x := require.New(t)

			remote := &remoteIssuer{keys: []jose.JSONWebKey{p.jwk("one")}}
			client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path != "/.well-known/openid-configuration" {
					return remote.roundTrip(r)
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Request: r, Body: io.NopCloser(strings.NewReader(
					`{"issuer":"` + issuer + `","jwks_uri":"` + issuer + `/keys","id_token_signing_alg_values_supported":` + algs + `}`))}, nil
			})}
			h, err := authoidc.New(oidc.ClientContext(t.Context(), client), authoidc.Config{Issuer: issuer, Audience: audience})
			x.NoError(err)

			_, err = h.Handle(with("Bearer " + p.keyed(t, "one")))
			x.Equal(served, err == nil, "%v", err)

			// Unsigned is refused by every one of them.
			_, err = h.Handle(with("Bearer eyJhbGciOiJub25lIn0." + strings.Split(p.keyed(t, "one"), ".")[1] + "."))
			x.Error(err)
		})
	}
}

// TestAnIssuerTheContextNamesIsStillTheOneExpected: an issuer reached at one
// address and named by another is go-oidc's to read out of the context.
func TestAnIssuerTheContextNamesIsStillTheOneExpected(t *testing.T) {
	x := require.New(t)

	p := newIdp(t)
	remote := &remoteIssuer{keys: []jose.JSONWebKey{p.jwk("one")}}
	client := &http.Client{Transport: roundTrip(remote.roundTrip)}
	ctx := oidc.InsecureIssuerURLContext(oidc.ClientContext(t.Context(), client), issuer)
	h, err := authoidc.New(ctx, authoidc.Config{Issuer: "http://issuer.internal", Audience: audience})
	x.NoError(err)
	_, err = h.Handle(with("Bearer " + p.keyed(t, "one")))
	x.NoError(err)
}
