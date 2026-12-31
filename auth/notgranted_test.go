package auth_test

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/gate"
	"github.com/lesomnus/payday/pderr"
)

// declines is an app that will not have this person: by its policy, where it is
// one, and by its handler otherwise.
type declines struct {
	grpc_health_v1.UnimplementedHealthServer
}

var errDeclined = status.Error(codes.PermissionDenied, "you are not one of us")

func (declines) Check(context.Context, *grpc_health_v1.HealthCheckRequest) (*grpc_health_v1.HealthCheckResponse, error) {
	return nil, errDeclined
}

func (declines) Watch(*grpc_health_v1.HealthCheckRequest, grpc.ServerStreamingServer[grpc_health_v1.HealthCheckResponse]) error {
	return errDeclined
}

func (declines) May(context.Context, gate.Call) error { return errDeclined }

func (declines) Where(context.Context, gate.Call) (frame.Tenants, error) {
	return frame.Tenants{}, nil
}

// TestOnlyANarrowCredentialIsRefusedAsOne: a client with a key made for some
// methods has to tell "this key is not for that", which says the key was taken,
// from the app declining the person, which says the opposite. The code of the
// two is one, so the reason is all that tells them apart: over the wire, and on
// a call as on a stream.
func TestOnlyANarrowCredentialIsRefusedAsOne(t *testing.T) {
	const (
		check = "/grpc.health.v1.Health/Check"
		watch = "/grpc.health.v1.Health/Watch"
		other = "/app.RobotService/Get"
	)
	for _, tc := range []struct {
		name   string
		grant  frame.Grant
		policy gate.Policy
		reason pderr.Reason
	}{
		{"a credential made for another method", frame.Whole().To(other), nil, pderr.MethodNotGranted},
		{"one the policy would refuse too", frame.Whole().To(other), declines{}, pderr.MethodNotGranted},
		{"a policy that says no", frame.Whole().To(check, watch), declines{}, ""},
		{"a handler that says no", frame.Whole().To(check, watch), nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)

			v := admin()
			v.Grant = tc.grant
			keys := auth.NewMemTokenStore()
			keys.Add("key", v, time.Time{})

			h := auth.Bearer(keys)
			s := grpc.NewServer(
				grpc.ChainUnaryInterceptor(auth.InterceptorUnary("app", h, known(), nil), gate.Unary(tc.policy)),
				grpc.ChainStreamInterceptor(auth.InterceptorStream("app", h, known(), nil), gate.Stream(tc.policy)),
			)
			grpc_health_v1.RegisterHealthServer(s, declines{})
			l := bufconn.Listen(1 << 16)
			go func() { _ = s.Serve(l) }()
			t.Cleanup(s.Stop)
			conn, err := grpc.NewClient("passthrough://bufconn",
				grpc.WithTransportCredentials(insecure.NewCredentials()),
				grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return l.DialContext(ctx) }))
			x.NoError(err)
			t.Cleanup(func() { _ = conn.Close() })
			c := grpc_health_v1.NewHealthClient(conn)

			ctx := metadata.AppendToOutgoingContext(t.Context(), auth.Header, "Bearer key")
			_, unary := c.Check(ctx, &grpc_health_v1.HealthCheckRequest{})
			ss, err := c.Watch(ctx, &grpc_health_v1.HealthCheckRequest{})
			x.NoError(err)
			_, streamed := ss.Recv()
			for _, err := range []error{unary, streamed} {
				x.Equal(codes.PermissionDenied, status.Code(err), "%v", err)
				x.Equal(tc.reason, pderr.ReasonOf(err), "%v", err)
			}
		})
	}
}
