package relationspicedb_test

import (
	"context"
	"errors"
	"testing"
	"uuid"

	v1 "github.com/authzed/authzed-go/proto/authzed/api/v1"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pderr"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/relation"
	"github.com/lesomnus/payday/relation/relationspicedb"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestSetsAreTheEnginesLookupKeptForTheCall(t *testing.T) {
	cell, other := pdid.New(cellDomain), pdid.New(cellDomain)
	device := pdid.New(holderDomain)
	f := &fake{lookup: func(in *v1.LookupResourcesRequest) []*v1.LookupResourcesResponse {
		if in.GetSubject().GetObject().GetObjectId() == device.String() {
			return found(other.String())
		}
		return found(cell.String(), "not-an-id")
	}}
	a := adapter(t, f, options())
	of, err := a.Sets("app.Cell", relationspicedb.SetsOptions{})
	require.NoError(t, err)

	p := person()
	ctx := relationspicedb.Remember(frame.Into(context.Background(), p))
	for range 3 {
		vs, all, err := of(ctx)
		require.NoError(t, err)
		require.False(t, all)
		require.Equal(t, []uuid.UUID{cell.Uuid()}, vs)
	}
	require.Len(t, f.lookups, 1, "once for the call")
	require.Equal(t, "cell", f.lookups[0].GetResourceObjectType())
	require.Equal(t, "read", f.lookups[0].GetPermission())
	require.Equal(t, p.Actor.String(), f.lookups[0].GetSubject().GetObject().GetObjectId())

	// The device, under the same context, as frame.NarrowSet asks it: its
	// own answer, not the person's kept one.
	vs, _, err := of(frame.Into(ctx, frame.New(device, p.Tenant, frame.Whole())))
	require.NoError(t, err)
	require.Equal(t, []uuid.UUID{other.Uuid()}, vs)
	require.Len(t, f.lookups, 2)

	t.Run("and through NarrowSet, both parties met", func(t *testing.T) {
		r := person()
		r.Caller = &frame.Principal{Actor: device, Tenant: r.Tenant}
		vs, all, err := frame.NarrowSet(relationspicedb.Remember(frame.Into(context.Background(), r)), of)
		require.NoError(t, err)
		require.False(t, all)
		require.Empty(t, vs, "the person may see one cell and the device another")
	})

	t.Run("and asked again with nowhere to keep it", func(t *testing.T) {
		before := len(f.lookups)
		ctx := frame.Into(context.Background(), p)
		_, _, err := of(ctx)
		require.NoError(t, err)
		_, _, err = of(ctx)
		require.NoError(t, err)
		require.Len(t, f.lookups, before+2)
	})

	t.Run("and the interceptor gives each call its own", func(t *testing.T) {
		before := len(f.lookups)
		for range 2 {
			_, err := relationspicedb.Remembered(frame.Into(context.Background(), p), nil, &grpc.UnaryServerInfo{}, func(ctx context.Context, _ any) (any, error) {
				_, _, err := of(ctx)
				require.NoError(t, err)
				_, _, err = of(ctx)
				return nil, err
			})
			require.NoError(t, err)
		}
		require.Len(t, f.lookups, before+2)
	})
}

func TestSetsAnswerAStatus(t *testing.T) {
	p := frame.Into(context.Background(), person())

	t.Run("nobody is no set", func(t *testing.T) {
		f := &fake{}
		of, err := adapter(t, f, options()).Sets("app.Cell", relationspicedb.SetsOptions{})
		require.NoError(t, err)
		vs, all, err := of(frame.Into(context.Background(), &frame.Frame{Name: "ops"}))
		require.NoError(t, err)
		require.False(t, all)
		require.Empty(t, vs)
		require.Empty(t, f.lookups)

		_, _, err = of(context.Background())
		require.Equal(t, codes.Unauthenticated, status.Code(err))
	})

	t.Run("an engine that failed is Unavailable", func(t *testing.T) {
		// A NotFound of the engine's passed on would be a call's answer.
		of, err := adapter(t, &fake{err: status.Error(codes.NotFound, "x")}, options()).Sets("app.Cell", relationspicedb.SetsOptions{})
		require.NoError(t, err)
		_, _, err = of(p)
		require.Equal(t, codes.Unavailable, status.Code(err))

		of, err = adapter(t, &fake{err: errors.New("refused")}, options()).Sets("app.Cell", relationspicedb.SetsOptions{})
		require.NoError(t, err)
		_, _, err = of(p)
		require.Equal(t, codes.Unavailable, status.Code(err))
	})

	t.Run("a call cancelled is Canceled", func(t *testing.T) {
		f := &fake{lookup: func(*v1.LookupResourcesRequest) []*v1.LookupResourcesResponse {
			return found(pdid.New(cellDomain).String())
		}}
		of, err := adapter(t, f, options()).Sets("app.Cell", relationspicedb.SetsOptions{})
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(p)
		cancel()
		_, _, err = of(ctx)
		require.Equal(t, codes.Canceled, status.Code(err))
	})

	t.Run("more than the bound is FailedPrecondition", func(t *testing.T) {
		many := []string{}
		for range relation.DefaultMost + 1 {
			many = append(many, pdid.New(cellDomain).String())
		}
		f := &fake{lookup: func(*v1.LookupResourcesRequest) []*v1.LookupResourcesResponse { return found(many...) }}
		of, err := adapter(t, f, options()).Sets("app.Cell", relationspicedb.SetsOptions{})
		require.NoError(t, err)
		_, _, err = of(p)
		require.Equal(t, codes.FailedPrecondition, status.Code(err))
		require.Equal(t, pderr.TooManyReadable, pderr.ReasonOf(err))
	})

	t.Run("of an entity it was not made for", func(t *testing.T) {
		o := options()
		o.Entities = []string{"app.Robot", "app.Cell"}
		_, err := adapter(t, &fake{}, o).Sets("app.Holder", relationspicedb.SetsOptions{})
		require.ErrorContains(t, err, "app.Holder")
	})
}

// The Guard is what calls an adapter, and it hands over the frame and none of
// the request's context values: what Options.Token can find is the frame.
func TestThroughAGuard(t *testing.T) {
	robot := pdid.New(robotDomain)
	type key struct{}
	seen := []any{}
	f := &fake{check: func(ctx context.Context, v *v1.CheckBulkPermissionsRequestItem) *v1.CheckBulkPermissionsPair {
		return answer(v, v.GetResource().GetObjectId() == robot.String())
	}}
	o := options()
	o.Reads = relationspicedb.AtLeastAsFresh
	o.Token = func(ctx context.Context) (string, bool) {
		fr, _ := frame.From(ctx)
		seen = append(seen, ctx.Value(key{}), fr != nil)
		return "", false
	}
	a := adapter(t, f, o)
	g, err := relation.New(a, relation.Options{Entities: []string{"app.Robot"}}, names(), names().Entities(), nil)
	require.NoError(t, err)

	ctx := context.WithValue(frame.Into(context.Background(), person()), key{}, "token")
	allowed, err := g.Check(ctx, "/app.RobotService/Get", []relation.Item{
		{Action: relation.Read, Entity: "app.Robot", Object: robot},
		{Action: relation.Read, Entity: "app.Robot", Object: pdid.New(robotDomain)},
		{Action: relation.Read, Entity: "app.Cell", Object: pdid.New(cellDomain)},
	})
	require.NoError(t, err)
	require.Equal(t, []bool{true, false, true}, allowed, "a cell is not asked about")
	require.Len(t, f.checks, 1)
	require.Equal(t, []any{nil, true}, seen, "the request's values are withheld; the frame is not")

	t.Run("and the Guard's bound is the adapter's, whatever it is", func(t *testing.T) {
		// Above the default and below it: the adapter reads one more than the
		// bound it is told, so the Guard refuses rather than read a cut list
		// as whole -- the hole a bound of the adapter's own left open.
		for _, most := range []int{2, relation.DefaultMost + 10} {
			many := []string{}
			for range most + 5 {
				many = append(many, pdid.New(robotDomain).String())
			}
			f := &fake{lookup: func(*v1.LookupResourcesRequest) []*v1.LookupResourcesResponse { return found(many...) }}
			g, err := relation.New(adapter(t, f, options()), relation.Options{Entities: []string{"app.Robot"}, Most: most}, names(), names().Entities(), nil)
			require.NoError(t, err)
			_, _, err = g.Readable(frame.Into(context.Background(), person()), "/app.RobotService/List", "app.Robot")
			require.Equal(t, codes.FailedPrecondition, status.Code(err), most)
			require.Equal(t, most+1, f.streams[0].recv, "read one more than the bound, and no further")

			f = &fake{lookup: func(*v1.LookupResourcesRequest) []*v1.LookupResourcesResponse { return found(many[:most]...) }}
			g, err = relation.New(adapter(t, f, options()), relation.Options{Entities: []string{"app.Robot"}, Most: most}, names(), names().Entities(), nil)
			require.NoError(t, err)
			ids, _, err := g.Readable(frame.Into(context.Background(), person()), "/app.RobotService/List", "app.Robot")
			require.NoError(t, err)
			require.Len(t, ids, most)
		}
	})
}
