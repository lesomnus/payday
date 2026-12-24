package grpcx_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/grpcx"
)

func TestAPipeIsAConnectionToAServerInThisProcess(t *testing.T) {
	x := require.New(t)

	believes := auth.PlainInProcess()
	var id auth.Identity
	g := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		v, err := believes.Handle(ctx)
		if err != nil {
			return nil, err
		}
		id = v

		return next(ctx, req)
	}))
	healthpb.RegisterHealthServer(g, health.NewServer())

	conn, done, err := grpcx.Pipe(g, auth.Inject(auth.PlainProvider("@acme/admin"))...)
	x.NoError(err)
	c := healthpb.NewHealthClient(conn)

	v, err := c.Check(t.Context(), &healthpb.HealthCheckRequest{})
	x.NoError(err)
	x.Equal(healthpb.HealthCheckResponse_SERVING, v.GetStatus())
	x.Equal("acme", id.Tenant)
	x.Equal("admin", id.Alias)

	// A status is one, having been through the codec.
	_, err = c.Check(t.Context(), &healthpb.HealthCheckRequest{Service: "nothing"})
	x.Equal(codes.NotFound, status.Code(err))

	x.NoError(done())
	_, err = c.Check(t.Context(), &healthpb.HealthCheckRequest{})
	x.Error(err)
}

// TestAPipeIsClosedOnceItsHandlersReturned, so that what they use may be closed
// after it.
func TestAPipeIsClosedOnceItsHandlersReturned(t *testing.T) {
	x := require.New(t)

	in, returned := make(chan struct{}), false
	g := grpc.NewServer(grpc.UnknownServiceHandler(func(_ any, s grpc.ServerStream) error {
		close(in)
		<-s.Context().Done()
		returned = true

		return s.Context().Err()
	}), grpc.WaitForHandlers(true))

	conn, done, err := grpcx.Pipe(g)
	x.NoError(err)
	_, err = conn.NewStream(t.Context(), &grpc.StreamDesc{ServerStreams: true}, "/app.ThingService/Watch")
	x.NoError(err)
	<-in

	x.NoError(done())
	x.True(returned)
}

// TestAPipeThatIsNotMadeServesNothing: what it could not connect to is left as
// it was handed over.
func TestAPipeThatIsNotMadeServesNothing(t *testing.T) {
	_, _, err := grpcx.Pipe(grpc.NewServer(), grpc.WithDefaultServiceConfig("not json"))
	require.Error(t, err)
}
