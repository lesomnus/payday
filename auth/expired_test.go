package auth_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pderr"
)

// TestAnExpiredIdentityIsRefused is for a store that answers a row with its
// expiry and does not look at it.
func TestAnExpiredIdentityIsRefused(t *testing.T) {
	health := "/grpc.health.v1.Health/Check"
	until := func(at time.Time) auth.Handler {
		return auth.HandlerFunc(func(context.Context) (auth.Identity, error) {
			v := admin()
			v.Grant = frame.Whole()
			v.DateExpired = at
			return v, nil
		})
	}
	past, future := until(time.Now().Add(-time.Second)), until(time.Now().Add(time.Hour))

	t.Run("on a call", func(t *testing.T) {
		x := require.New(t)

		ctx, err := serve(past, known(), nil, incoming(), getMethod)
		x.Equal(codes.Unauthenticated, status.Code(err))
		x.Equal("this credential has expired", status.Convert(err).Message())
		x.Nil(ctx)

		_, err = serve(future, known(), nil, incoming(), getMethod)
		x.NoError(err)
		_, err = serve(until(time.Time{}), known(), nil, incoming(), getMethod)
		x.NoError(err, "no expiry is one that does not come")
	})

	t.Run("on a stream, before its handler runs", func(t *testing.T) {
		x := require.New(t)

		err := auth.InterceptorStream("app", past, known(), nil)(nil, fakeStream{ctx: incoming()},
			&grpc.StreamServerInfo{FullMethod: getMethod},
			func(any, grpc.ServerStream) error { x.Fail("it ran"); return nil })
		x.Equal(pderr.CredentialExpired, pderr.ReasonOf(err))
	})

	// As any credential that is no good is there.
	t.Run("and is nobody on a public method", func(t *testing.T) {
		x := require.New(t)

		ctx, err := serve(past, known(), auth.PublicDefault, incoming(), health)
		x.NoError(err)
		_, ok := frame.From(ctx)
		x.False(ok)
	})
}
