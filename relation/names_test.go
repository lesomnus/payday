package relation_test

import (
	"context"
	"testing"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/relation"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// TestTheTableSaysWhatHoldsARowAndWhoCalls: Parents and Subject are read
// back as they were given, Parents in order and as a copy, and an entity not
// in the table has neither.
func TestTheTableSaysWhatHoldsARowAndWhoCalls(t *testing.T) {
	x := require.New(t)
	n := relation.NewNames(
		relation.Name{Entity: "app.Robot", Type: "robot", Domain: robotDomain, Edges: []relation.Edge{{Field: "cell", Entity: "app.Cell"}, {Field: "tenant", Entity: "app.Tenant"}}, Parents: []string{"cell", "tenant"}},
		relation.Name{Entity: "app.Holder", Type: "holder", Domain: 3, Parents: []string{"tenant"}, Subject: true},
		relation.Name{Entity: "app.Cell", Type: "cell", Domain: cellDomain},
		relation.Name{Entity: "app.Account", Type: "account", Domain: 4, Subject: true},
	)
	x.Equal([]string{"cell", "tenant"}, n.Parents("app.Robot"), "nearest first")
	x.Equal([]string{"tenant"}, n.Parents("app.Holder"))
	x.Empty(n.Parents("app.Cell"))
	x.Empty(n.Parents("app.Droid"))
	ps := n.Parents("app.Robot")
	ps[0] = "droid"
	x.Equal([]string{"cell", "tenant"}, n.Parents("app.Robot"), "a copy")
	x.Equal([]string{"app.Account", "app.Holder"}, n.Subjects(), "in order")
	x.Empty(names().Subjects())
}

// TestAListerIsToldItsBound: the Listing a Guard hands a Lister carries the
// Most it will be held to, defaulted when the options set none.
func TestAListerIsToldItsBound(t *testing.T) {
	for _, tt := range []struct {
		most, want int
	}{{0, relation.DefaultMost}, {7, 7}} {
		var got relation.Listing
		l := lister{Func: allow, readable: func(_ context.Context, q relation.Listing) ([]pdid.Id, bool, error) {
			got = q
			return nil, false, nil
		}}
		g, err := relation.New(l, relation.Options{Entities: []string{"app.Robot"}, Most: tt.most, Log: quiet()}, names(), eligible(), nil)
		require.NoError(t, err)
		_, _, err = g.Readable(identity(), "/app.RobotService/List", "app.Robot")
		require.NoError(t, err)
		require.Equal(t, tt.want, got.Most)
		require.Equal(t, "app.Robot", got.Entity)
	}
}

// TestTheGuardCountsWhatTheListerAnswered: a Lister that read Most+1 and
// stopped, as Listing.Most lets it, with one the Guard leaves out among
// them, is refused -- not read as Most and whole.
func TestTheGuardCountsWhatTheListerAnswered(t *testing.T) {
	x := require.New(t)
	foreign := pdid.New(cellDomain)
	readable := []pdid.Id{pdid.New(robotDomain), pdid.New(robotDomain), pdid.New(robotDomain), pdid.New(robotDomain)}
	l := lister{Func: allow, readable: func(_ context.Context, q relation.Listing) ([]pdid.Id, bool, error) {
		// The engine holds the foreign one first and four readable rows; it
		// reads Most+1 and stops.
		return append([]pdid.Id{foreign}, readable...)[:q.Most+1], false, nil
	}}
	g, err := relation.New(l, relation.Options{Entities: []string{"app.Robot"}, Most: 3, Log: quiet()}, names(), eligible(), nil)
	x.NoError(err)
	ids, all, err := g.Readable(identity(), "/app.RobotService/List", "app.Robot")
	x.Equal(codes.FailedPrecondition, status.Code(err), "answered %v, all=%v", ids, all)

	// At the bound, what it leaves out is left out.
	l.readable = func(context.Context, relation.Listing) ([]pdid.Id, bool, error) {
		return []pdid.Id{foreign, readable[0], readable[1]}, false, nil
	}
	g, err = relation.New(l, relation.Options{Entities: []string{"app.Robot"}, Most: 3, Log: quiet()}, names(), eligible(), nil)
	x.NoError(err)
	ids, _, err = g.Readable(identity(), "/app.RobotService/List", "app.Robot")
	x.NoError(err)
	x.Equal(readable[:2], ids)
}
