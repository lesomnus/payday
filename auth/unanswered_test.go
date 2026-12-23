package auth_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/auth/authsession"
	"github.com/lesomnus/payday/frame"
)

// cutStore is a session store whose connection went away under it, answering
// with whatever its driver says of that.
type cutStore struct{ err error }

func (s cutStore) Get(context.Context, string) (authsession.Session, error) {
	return authsession.Session{}, s.err
}
func (s cutStore) Put(context.Context, authsession.Session) error { return s.err }
func (s cutStore) Renew(context.Context, string, time.Time) error { return s.err }
func (s cutStore) Del(context.Context, string) error              { return s.err }

// TestAnAuthenticatorThatCouldNotAnswerIsNotNobodyAsking is the line between
// the two answers that are not refusals. A driver's words for a connection that
// went away are whatever they are -- [io.EOF] is the ordinary one -- and none of
// them may read as a request that carried nothing: the next handler would be
// asked, and a caller who presented a session would be served as whatever that
// one makes of them.
func TestAnAuthenticatorThatCouldNotAnswerIsNotNobodyAsking(t *testing.T) {
	health := "/grpc.health.v1.Health/Check"
	causes := map[string]error{
		"a connection that ended":           fmt.Errorf("read tcp: %w", io.EOF),
		"an error that says nobody as well": fmt.Errorf("replica: %w", auth.ErrNoCredential),
	}

	for what, cause := range causes {
		t.Run(what, func(t *testing.T) {
			sessions := authsession.New(cutStore{cause})
			tokens := auth.TokenStoreFunc(func(context.Context, string) (auth.Identity, error) {
				return auth.Identity{}, fmt.Errorf("%w: %w", auth.ErrUnavailable, cause)
			})

			with := func(kv ...string) context.Context {
				return metadata.NewIncomingContext(context.Background(), metadata.Pairs(kv...))
			}
			cookie := []string{"cookie", authsession.DefaultCookie + "=a-key"}
			name := []string{"authorization", "Plain @acme/admin"}

			for _, v := range []struct {
				what string
				h    auth.Handler
				ctx  context.Context
			}{
				{"sessions alone", sessions.Handler(), with(cookie...)},
				{"sessions before Plain", auth.Seq(sessions.Handler(), auth.Plain()), with(append(cookie, name...)...)},
				{"a token alone", auth.Bearer(tokens), with("authorization", "Bearer s3cret")},
				{"a token before Plain", auth.Seq(auth.Bearer(tokens), auth.Plain()), with(append([]string{"authorization", "Bearer s3cret"}, name...)...)},
			} {
				// A public method too: nobody would be an answer to a question
				// that could not be asked.
				for _, method := range []string{getMethod, health} {
					t.Run(v.what+" at "+method, func(t *testing.T) {
						x := require.New(t)

						ctx, err := serve(v.h, known(), auth.PublicDefault, v.ctx, method)
						x.Equal(codes.Unavailable, status.Code(err), "%v", err)
						x.Nil(ctx, "it was served")
					})
				}
			}

			t.Run("a resolver that could not answer", func(t *testing.T) {
				x := require.New(t)

				r := auth.ResolverFunc(func(context.Context, auth.Identity) (*frame.Frame, error) {
					return nil, fmt.Errorf("%w: %w", auth.ErrUnavailable, cause)
				})
				ctx, err := serve(auth.Plain(), r, auth.PublicDefault, incoming("Plain @acme/admin"), health)
				x.Equal(codes.Unavailable, status.Code(err), "%v", err)
				x.Nil(ctx)
			})
		})
	}

	// A resolver that does not know to say so is a query that went wrong, and
	// not a credential that names nobody.
	t.Run("a resolver whose query ended in EOF", func(t *testing.T) {
		x := require.New(t)

		r := auth.ResolverFunc(func(context.Context, auth.Identity) (*frame.Frame, error) { return nil, io.EOF })
		for _, method := range []string{getMethod, health} {
			ctx, err := serve(auth.Plain(), r, auth.PublicDefault, incoming("Plain @acme/admin"), method)
			x.Equal(codes.Internal, status.Code(err), "%v", err)
			x.Nil(ctx)
		}
	})

	t.Run("nothing else is ErrNoCredential", func(t *testing.T) {
		require.False(t, errors.Is(io.EOF, auth.ErrNoCredential))
	})
}
