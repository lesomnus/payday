package auth_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/lesomnus/otx/log"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/auth/authsession"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pderr"
)

// TestACallerIsToldAChosenSentence drives everything that may fail while a
// caller is worked out -- a handler, a session store, a token store, a
// resolver, a presence -- with what stores, issuers and token libraries say of
// themselves, in every way an error may carry it. The caller is told one of the
// sentences below and nothing else, and the log is told the rest, once.
func TestACallerIsToldAChosenSentence(t *testing.T) {
	chosen := map[string]bool{
		"this credential is not good here":                                        true,
		"cannot say just now whether this credential is good; try again":          true,
		"could not say who is calling":                                            true,
		"no such token":                                                           true,
		"authsession: no such session":                                            true,
		`this is not a name; one is written "@tenant/alias", or as an identifier`: true,
		"an answer the app wrote":                                                 true,
		"cannot say who this certificate is for":                                  true,
	}

	const token = "s3cret-token"
	said := []string{
		`dial tcp 10.0.0.5:5432: password authentication failed for user "app" (postgres://app:hunter2@10.0.0.5/app)`,
		"oidc: token is expired (Token Expiry: 2026-12-22 03:04:05 +0000 UTC)",
		`oidc: expected audience "urn:example:jobs" got ["urn:example:billing"]`,
	}
	wraps := []struct {
		what string
		of   func(cause error) error
	}{
		{"bare", func(err error) error { return err }},
		{"unavailable", func(err error) error { return fmt.Errorf("%w: %w", auth.ErrUnavailable, err) }},
		{"unavailable the other way round", func(err error) error { return fmt.Errorf("%w: %w", err, auth.ErrUnavailable) }},
		{"an unknown token", func(err error) error { return fmt.Errorf("%w: %w", err, auth.ErrUnknownToken) }},
		{"no session", func(err error) error { return fmt.Errorf("%w: %w", err, authsession.ErrNoSession) }},
		{"an ambiguous certificate", func(err error) error { return fmt.Errorf("%w: %w", auth.ErrAmbiguous, err) }},
		{"a client that could not dial", func(err error) error { return status.Error(codes.Unavailable, err.Error()) }},
		{"a server that failed", func(err error) error { return fmt.Errorf("directory: %w", status.Error(codes.Internal, err.Error())) }},
		{"a server that says nothing", func(err error) error { return status.Error(codes.Unknown, err.Error()) }},
		{"a server without the method", func(err error) error { return status.Error(codes.Unimplemented, err.Error()) }},
		{"a status that is no error", func(err error) error { return ok{err} }},
		{"a status of the app's, wrapped", func(err error) error {
			return fmt.Errorf("%w: %w", err, status.Error(codes.PermissionDenied, "an answer the app wrote"))
		}},
	}
	fails := []struct {
		what string
		ctx  context.Context
		with func(err error) (auth.Handler, auth.Resolver)
	}{
		{"a handler", incoming(), func(err error) (auth.Handler, auth.Resolver) {
			return auth.HandlerFunc(func(context.Context) (auth.Identity, error) { return auth.Identity{}, err }), known()
		}},
		{"a session store", metadata.NewIncomingContext(context.Background(), metadata.Pairs("cookie", authsession.DefaultCookie+"=a-key")), func(err error) (auth.Handler, auth.Resolver) {
			return authsession.New(cutStore{err}).Handler(), known()
		}},
		{"a token store", incoming("Bearer " + token), func(err error) (auth.Handler, auth.Resolver) {
			return auth.Bearer(auth.TokenStoreFunc(func(context.Context, string) (auth.Identity, error) { return auth.Identity{}, err })), known()
		}},
		{"a resolver", incoming("Plain @acme/admin"), func(err error) (auth.Handler, auth.Resolver) {
			return auth.Plain(), auth.ResolverFunc(func(context.Context, auth.Identity) (*frame.Frame, error) { return nil, err })
		}},
		{"a presence", metadata.NewIncomingContext(context.Background(), metadata.Pairs(
			"authorization", "Plain @acme/admin", auth.PresenceHeader, "p", auth.SubjectHeader, erlichId.String(),
		)), func(err error) (auth.Handler, auth.Resolver) {
			return auth.Plain(), auth.Represent(known(), func(context.Context, auth.PresenceCall) (*frame.Frame, error) { return nil, err })
		}},
	}

	for _, f := range fails {
		for _, w := range wraps {
			t.Run(f.what+", "+w.what, func(t *testing.T) {
				for _, cause := range said {
					x := require.New(t)

					b := &bytes.Buffer{}
					ctx := log.Into(f.ctx, slog.New(slog.NewTextHandler(b, nil)))
					h, r := f.with(w.of(errors.New(cause)))

					served, err := serve(h, r, nil, ctx, getMethod)
					x.Error(err)
					x.Nil(served, "it was served")

					// The whole of the status, details included.
					s := status.Convert(err)
					x.True(chosen[s.Message()], "the caller was told %q", s.Message())
					for _, word := range []string{"10.0.0.5", "hunter2", "2026-12-22", "urn:example"} {
						x.NotContains(s.Proto().String(), word)
					}

					// And whoever runs this is told what happened, once.
					x.Equal(1, strings.Count(b.String(), "level="), b.String())
					u, _, _ := strings.Cut(cause, `"`)
					x.Contains(b.String(), u)
				}
			})
		}
	}

	t.Run("what a caller sent", func(t *testing.T) {
		x := require.New(t)
		_, err := serve(auth.Plain(), known(), nil, incoming("Plain @Acme Corporation"), getMethod)
		x.Equal(codes.Unauthenticated, status.Code(err))
		x.True(chosen[status.Convert(err).Message()], "%v", err)
	})

	// What a store says of a token may hold the token.
	t.Run("a token is not on the log", func(t *testing.T) {
		x := require.New(t)

		b := &bytes.Buffer{}
		ctx := log.Into(incoming("Bearer "+token), slog.New(slog.NewTextHandler(b, nil)))
		_, err := serve(auth.Bearer(auth.TokenStoreFunc(func(_ context.Context, v string) (auth.Identity, error) {
			return auth.Identity{}, fmt.Errorf("GET /tokens/%s: 500", v)
		})), known(), nil, ctx, getMethod)
		x.Equal(pderr.UnknownToken, pderr.ReasonOf(err))
		x.Contains(b.String(), "500")
		x.NotContains(b.String(), token)
	})

	// A refusal that kept nothing back is no line of its own: a browser with a
	// session that ended is refused on every call it makes.
	t.Run("nothing more to say is nothing on the log", func(t *testing.T) {
		x := require.New(t)

		b := &bytes.Buffer{}
		l := slog.New(slog.NewTextHandler(b, nil))
		_, err := serve(auth.Bearer(auth.NewMemTokenStore()), known(), nil, log.Into(incoming("Bearer nope"), l), getMethod)
		x.Equal(pderr.UnknownToken, pderr.ReasonOf(err))

		dead := metadata.NewIncomingContext(context.Background(), metadata.Pairs("cookie", authsession.DefaultCookie+"=dead"))
		_, err = serve(authsession.New(authsession.NewMemStore()).Handler(), known(), nil, log.Into(dead, l), getMethod)
		x.Equal(codes.Unauthenticated, status.Code(err))
		x.Empty(b.String())
	})

	// A public method is served, and what was wrong with the credential is on
	// the log all the same: nobody was told of it.
	t.Run("a public method", func(t *testing.T) {
		x := require.New(t)

		b := &bytes.Buffer{}
		h := auth.HandlerFunc(func(context.Context) (auth.Identity, error) { return auth.Identity{}, errors.New(said[1]) })
		_, err := auth.InterceptorUnary("app", h, known(), auth.PublicDefault)(
			log.Into(incoming(), slog.New(slog.NewTextHandler(b, nil))), nil,
			&grpc.UnaryServerInfo{FullMethod: "/grpc.health.v1.Health/Check"},
			func(context.Context, any) (any, error) { return nil, nil })
		x.NoError(err)
		x.Contains(b.String(), "Token Expiry")
	})
}

// ok is an error that answers a status saying nothing went wrong.
type ok struct{ error }

func (ok) GRPCStatus() *status.Status { return status.New(codes.OK, "") }
