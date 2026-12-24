package cmd_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/gate"
	"github.com/lesomnus/payday/grpcx"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/internal/ent/robot"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
	"github.com/lesomnus/payday/pderr"
	"github.com/lesomnus/payday/pdtest"
)

// counting is a limiter that lets everything through and remembers what each
// call was charged.
type counting struct {
	mu    sync.Mutex
	costs []int
}

func (l *counting) Allow(_ context.Context, _ string, n int) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.costs = append(l.costs, n)
	return 0, true
}

func (l *counting) charged() []int {
	l.mu.Lock()
	defer l.mu.Unlock()

	return append([]int(nil), l.costs...)
}

func aliases(n int) []string {
	vs := make([]string, n)
	for i := range vs {
		vs[i] = fmt.Sprintf("arm-%02d", i)
	}
	return vs
}

// An AddMany of many rows is that many Adds' worth of work, sent as one call.
// Counted as one, it was that many calls' worth for the price of one. So a
// call costs what it asks for: the schema says which RPCs those are
// (`pd.Cost`), and the limit charges it.
func TestAnAddManyCostsItsItems(t *testing.T) {
	t.Run("as a call", func(t *testing.T) {
		x := require.New(t)
		b, ctx := build(t)

		l := &counting{}
		limit := grpcx.LimitUnary(l, gate.ByTenant(), pd.Cost)
		call := func(method string, req any) {
			t.Helper()
			_, err := limit(b.as(ctx), req, &grpc.UnaryServerInfo{FullMethod: method},
				func(context.Context, any) (any, error) { return nil, nil })
			x.NoError(err)
		}

		call(app.RobotService_AddMany_FullMethodName, robots(b.Tenant, aliases(5)...))
		call(app.RobotService_Add_FullMethodName, robots(b.Tenant, "arm").GetItems()[0])
		call(app.RobotService_AddMany_FullMethodName, app.RobotAddManyRequest_builder{}.Build())
		x.Equal([]int{5, 1, 1}, l.charged(), "an AddMany of nothing is still a call")
	})

	t.Run("and refused when it costs more than is ever let through at once", func(t *testing.T) {
		x := require.New(t)
		b, ctx := build(t)

		// Ten at once, and a call of twelve rows.
		limit := grpcx.LimitUnary(grpcx.NewLimiter(1, 10), gate.ByTenant(), pd.Cost)
		_, err := limit(b.as(ctx), robots(b.Tenant, aliases(12)...), &grpc.UnaryServerInfo{FullMethod: app.RobotService_AddMany_FullMethodName},
			func(ctx context.Context, req any) (any, error) {
				return b.Walled.Robot().AddMany(ctx, req.(*app.RobotAddManyRequest))
			})
		x.Equal(codes.InvalidArgument, status.Code(err))
		x.Equal(pderr.CallTooCostly, pderr.ReasonOf(err))
		x.Contains(status.Convert(err).Message(), "ask for less")
		x.Zero(b.Ent.Robot.Query().Where(robot.AliasHasPrefix("arm-")).CountX(ctx))
	})
}

// TestAStreamIsCountedWithTheCalls: `server.limit` is one budget for what a
// caller calls and the streams it opens. A stream is one of it as it opens,
// whatever it then carries, and past the limit it is refused as a call is.
func TestAStreamIsCountedWithTheCalls(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	// Four at once, and no more for as long as this runs.
	c := cmd0
	c.Server.Limit = config.LimitConfig{Rate: 0.0001, Burst: 4}
	g, err := b.Grpc(ctx, c, pdtest.Logging(t))
	x.NoError(err)
	conn := pdtest.Serve(t, g)
	unlimited := app.NewClient(b.dialed(t, ctx))
	ctx, stop := context.WithTimeout(b.travels(ctx), 30*time.Second)
	defer stop()

	refused := func(err error) {
		t.Helper()
		x.Equal(codes.ResourceExhausted, status.Code(err), "%v", err)
		x.Equal(pderr.RateLimited, pderr.ReasonOf(err))
		wait, ok := pderr.RetryAfter(err)
		x.True(ok, "with how long to wait")
		x.Positive(wait)
	}

	// One, and what it is sent costs nothing: three rows, written over a server
	// with no limit, are three messages on it.
	watch, err := opened(ctx, conn)
	x.NoError(err)
	for _, alias := range aliases(3) {
		_, err := unlimited.Robot().Add(ctx, app.RobotAddRequest_builder{
			Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
			Alias:  alias,
		}.Build())
		x.NoError(err)
		_, err = watch.Recv()
		x.NoError(err)
	}

	// Two and three, and a call is the fourth.
	for range 2 {
		_, err := opened(ctx, conn)
		x.NoError(err)
	}
	_, err = app.NewClient(conn).Tenant().Get(ctx, app.TenantGetByAlias("acme"))
	x.NoError(err)

	refused(refusedAtOpen(ctx, conn))
	_, err = app.NewClient(conn).Tenant().Get(ctx, app.TenantGetByAlias("acme"))
	refused(err)
}
