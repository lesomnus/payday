package cmd_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/auth/authsession"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/gate"
	"github.com/lesomnus/payday/grpcx"
	"github.com/lesomnus/payday/pdtest"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// TestAWatchEndsWithTheSessionItWasOpenedWith is `gate.Recheck` over the wire,
// on a generated Watch: one that is open goes on being served, and ends once
// its session is revoked. The interval is the one thing that is not what
// [cmd.Server.Grpc] gives it, which is a minute.
func TestAWatchEndsWithTheSessionItWasOpenedWith(t *testing.T) {
	x := require.New(t)
	b, in := build(t)
	robot, err := b.Ungated.Robot().Add(in, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant[:]}.Build(),
		Alias:  "arm-01",
	}.Build())
	x.NoError(err)

	sessions := authsession.New(authsession.NewMemStore())
	v, cookie, err := sessions.Mint(t.Context(), authsession.Session{Id: b.Holder.String(), Grant: frame.Whole()})
	x.NoError(err)

	const every = 20 * time.Millisecond
	chain := grpcx.Serving(t.Context()).
		WithStream(gate.Recheck(pd.App, every, sessions.Recheck(), b.resolver(), auth.PublicDefault, b.Policy)).
		WithStream(auth.InterceptorStream(pd.App, sessions.Handler(), b.resolver(), auth.PublicDefault)).
		With(gate.Interceptor(b.Policy)).
		With(b.Watch.Interceptor())
	g := grpc.NewServer(chain.ServerOptions()...)
	app.RegisterServer(g, b.Walled)

	ctx := metadata.AppendToOutgoingContext(t.Context(), "cookie", cookie.String())
	stream, err := app.NewRobotServiceClient(pdtest.Serve(t, g)).Watch(ctx, app.RobotWatchRequest_builder{
		Filters: []*app.RobotFilter{
			app.RobotFilter_builder{Ref: app.RobotRef_builder{Id: robot.GetId()}.Build()}.Build(),
		},
	}.Build())
	x.NoError(err)
	_, err = stream.Header()
	x.NoError(err)

	ended := make(chan error, 1)
	go func() {
		for {
			if _, err := stream.Recv(); err != nil {
				ended <- err
				return
			}
		}
	}()
	select {
	case err := <-ended:
		t.Fatalf("a stream whose session stands was ended: %v", err)
	case <-time.After(10 * every):
	}

	sessions.End(t.Context(), v.Key)
	select {
	case err := <-ended:
		x.Equal(codes.Unauthenticated, status.Code(err), "%v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the stream outlived its session")
	}
}
