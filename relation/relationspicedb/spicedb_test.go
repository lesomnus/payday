package relationspicedb_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	v1 "github.com/authzed/authzed-go/proto/authzed/api/v1"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/relation"
	"github.com/lesomnus/payday/relation/relationspicedb"
	"github.com/stretchr/testify/require"
	spb "google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// options is the default names, whose table puts robots under cells and
// cells under tenants.
func options() relationspicedb.Options {
	return relationspicedb.Options{Names: names()}
}

func adapter(t *testing.T, c relationspicedb.Client, o relationspicedb.Options) *relationspicedb.Adapter {
	t.Helper()
	a, err := relationspicedb.New(c, o)
	require.NoError(t, err)
	return a
}

func person() *frame.Frame {
	return frame.New(pdid.New(holderDomain), pdid.New(tenantDomain), frame.Whole())
}

// sent is a request item as a line: `robot:<id>#read@holder:<id>`.
func sent(v *v1.CheckBulkPermissionsRequestItem) string {
	return fmt.Sprintf("%s:%s#%s@%s:%s", v.GetResource().GetObjectType(), v.GetResource().GetObjectId(), v.GetPermission(),
		v.GetSubject().GetObject().GetObjectType(), v.GetSubject().GetObject().GetObjectId())
}

func lines(in *v1.CheckBulkPermissionsRequest) []string {
	out := []string{}
	for _, v := range in.GetItems() {
		out = append(out, sent(v))
	}
	return out
}

func full(c *v1.Consistency) bool { return c.GetFullyConsistent() }

func TestEachItemBecomesTheCheckOfItsDefaultNamesInOneRequest(t *testing.T) {
	f := &fake{}
	a := adapter(t, f, options())
	p := person()
	robot, moved, cell, newCell := pdid.New(robotDomain), pdid.New(robotDomain), pdid.New(cellDomain), pdid.New(cellDomain)
	tenant := pdid.New(tenantDomain)

	allowed, err := a.Check(context.Background(), relation.Query{Frame: p, Items: []relation.Item{
		{Action: relation.Read, Entity: "app.Robot", Object: robot},
		{Action: relation.Patch, Entity: "app.Robot", Object: robot},
		{Action: relation.Erase, Entity: "app.Robot", Object: robot},
		{Action: relation.Add, Entity: "app.Robot", Object: pdid.None(robotDomain), Edges: []relation.Link{
			{Field: "tenant", Entity: "app.Tenant", Object: tenant},
			{Field: "cell", Entity: "app.Cell", Object: cell},
		}},
		{Action: relation.Patch, Entity: "app.Robot", Object: moved, Edges: []relation.Link{{Field: "cell", Entity: "app.Cell", Object: newCell}}},
		{Action: relation.Add, Entity: "app.Cell", Object: pdid.None(cellDomain), Edges: []relation.Link{{Field: "tenant", Entity: "app.Tenant", Object: tenant}}},
		// A robot in no cell, its set being optional: under its tenant.
		{Action: relation.Add, Entity: "app.Robot", Object: pdid.None(robotDomain), Edges: []relation.Link{{Field: "tenant", Entity: "app.Tenant", Object: tenant}}},
	}})
	require.NoError(t, err)
	require.Equal(t, []bool{false, false, false, false, false, false, false}, allowed)

	require.Len(t, f.checks, 1, "one request, however many items")
	h := "@holder:" + p.Actor.String()
	require.Equal(t, []string{
		"robot:" + robot.String() + "#read" + h,
		"robot:" + robot.String() + "#patch" + h,
		"robot:" + robot.String() + "#erase" + h,
		// An Add is asked of the parent, never of the row.
		"cell:" + cell.String() + "#add_robot" + h,
		// A move is the patch, and an Add's question of the new parent.
		"robot:" + moved.String() + "#patch" + h,
		"cell:" + newCell.String() + "#add_robot" + h,
		"tenant:" + tenant.String() + "#add_cell" + h,
		"tenant:" + tenant.String() + "#add_robot" + h,
	}, lines(f.checks[0]))
	require.True(t, full(f.checks[0].GetConsistency()))
}

func TestAnswersAreTheItemsInOrderAndAMoveNeedsBoth(t *testing.T) {
	robot, other, cell, newCell := pdid.New(robotDomain), pdid.New(robotDomain), pdid.New(cellDomain), pdid.New(cellDomain)
	yes := map[string]bool{
		"robot:" + robot.String() + "#read":    true,
		"robot:" + robot.String() + "#patch":   true,
		"robot:" + other.String() + "#patch":   true,
		"cell:" + cell.String() + "#add_robot": true,
	}
	f := &fake{check: func(_ context.Context, v *v1.CheckBulkPermissionsRequestItem) *v1.CheckBulkPermissionsPair {
		return answer(v, yes[v.GetResource().GetObjectType()+":"+v.GetResource().GetObjectId()+"#"+v.GetPermission()])
	}}
	a := adapter(t, f, options())
	allowed, err := a.Check(context.Background(), relation.Query{Frame: person(), Items: []relation.Item{
		{Action: relation.Read, Entity: "app.Robot", Object: other},
		{Action: relation.Read, Entity: "app.Robot", Object: robot},
		// Allowed to patch, and not to put it under newCell.
		{Action: relation.Patch, Entity: "app.Robot", Object: other, Edges: []relation.Link{{Field: "cell", Entity: "app.Cell", Object: newCell}}},
		{Action: relation.Patch, Entity: "app.Robot", Object: robot, Edges: []relation.Link{{Field: "cell", Entity: "app.Cell", Object: cell}}},
		{Action: relation.Patch, Entity: "app.Robot", Object: other},
		// Edges other than the parents are not asked about.
		{Action: relation.Patch, Entity: "app.Robot", Object: robot, Edges: []relation.Link{{Field: "thing", Entity: "shared.Thing", Object: pdid.New(40)}}},
	}})
	require.NoError(t, err)
	require.Equal(t, []bool{false, true, false, true, true, true}, allowed)
}

// A Patch that clears a parent -- takes a robot out of its cell -- is asked
// `clear_<field>` of the row itself, beside its `patch`, in the one request,
// and needs both; one that clears an edge that is no parent asks nothing
// more. Which edges are parents is the table's, or what Options.Parents
// says.
func TestAWriteThatClearsAParentIsAskedOfTheRow(t *testing.T) {
	robot := pdid.New(robotDomain)
	clears := func(fields ...string) relation.Item {
		return relation.Item{Action: relation.Patch, Entity: "app.Robot", Object: robot, Cleared: fields}
	}

	t.Run("the question", func(t *testing.T) {
		f := &fake{}
		p := person()
		_, err := adapter(t, f, options()).Check(context.Background(), relation.Query{Frame: p, Items: []relation.Item{clears("cell")}})
		require.NoError(t, err)
		h := "@holder:" + p.Actor.String()
		require.Equal(t, []string{
			"robot:" + robot.String() + "#patch" + h,
			"robot:" + robot.String() + "#clear_cell" + h,
		}, lines(f.checks[0]))
		require.True(t, full(f.checks[0].GetConsistency()))
	})

	t.Run("needs both", func(t *testing.T) {
		for _, tc := range []struct {
			perms []string
			want  bool
		}{
			{[]string{"robot#patch", "robot#clear_cell"}, true},
			{[]string{"robot#patch"}, false},
			{[]string{"robot#clear_cell"}, false},
			// Adding under the tenant is no say over leaving the cell.
			{[]string{"robot#patch", "tenant#add_robot", "cell#add_robot"}, false},
		} {
			allowed, err := adapter(t, grants(tc.perms...), options()).Check(context.Background(), relation.Query{Frame: person(), Items: []relation.Item{clears("cell")}})
			require.NoError(t, err)
			require.Equal(t, []bool{tc.want}, allowed, "%v", tc.perms)
		}
	})

	t.Run("an edge that is no parent asks nothing more", func(t *testing.T) {
		for _, tc := range []struct {
			what  string
			o     relationspicedb.Options
			item  relation.Item
			asked []string
		}{
			{"one the row does not hang from", options(), clears("thing"), []string{"patch"}},
			{"the cell, under Parents naming the tenant", relationspicedb.Options{Names: names(), Parents: map[string]string{"app.Robot": "tenant"}}, clears("cell"), []string{"patch"}},
			{"the tenant, under Parents naming it", relationspicedb.Options{Names: names(), Parents: map[string]string{"app.Robot": "tenant"}}, clears("cell", "tenant"), []string{"patch", "clear_tenant"}},
			{"the cell, under Parents naming none", relationspicedb.Options{Names: names(), Parents: map[string]string{"app.Robot": ""}}, clears("cell"), []string{"patch"}},
			{"two parents, in the order of the parents", options(), clears("tenant", "cell"), []string{"patch", "clear_cell", "clear_tenant"}},
			// An Add sets or does not set; what an item of one says it
			// clears is not asked about.
			{"an Add", options(), relation.Item{Action: relation.Add, Entity: "app.Robot", Object: pdid.None(robotDomain), Edges: []relation.Link{{Field: "tenant", Entity: "app.Tenant", Object: pdid.New(tenantDomain)}}, Cleared: []string{"cell"}}, []string{"add_robot"}},
			{"an Erase", options(), relation.Item{Action: relation.Erase, Entity: "app.Robot", Object: robot, Cleared: []string{"cell"}}, []string{"erase"}},
		} {
			t.Run(tc.what, func(t *testing.T) {
				f := &fake{}
				_, err := adapter(t, f, tc.o).Check(context.Background(), relation.Query{Frame: person(), Items: []relation.Item{tc.item}})
				require.NoError(t, err)
				got := []string{}
				for _, v := range f.checks[0].GetItems() {
					got = append(got, v.GetPermission())
				}
				require.Equal(t, tc.asked, got)
			})
		}
	})

	t.Run("beside a move of another parent, and a parent that names no row", func(t *testing.T) {
		f := grants("robot#patch", "robot#clear_cell", "tenant#add_robot")
		p := person()
		tenant := pdid.New(tenantDomain)
		allowed, err := adapter(t, f, options()).Check(context.Background(), relation.Query{Frame: p, Items: []relation.Item{
			{Action: relation.Patch, Entity: "app.Robot", Object: robot, Edges: []relation.Link{{Field: "tenant", Entity: "app.Tenant", Object: tenant}}, Cleared: []string{"cell"}},
			{Action: relation.Patch, Entity: "app.Robot", Object: robot, Edges: []relation.Link{{Field: "tenant", Entity: "app.Tenant", Object: pdid.None(tenantDomain)}}, Cleared: []string{"cell"}},
		}})
		require.NoError(t, err)
		require.Equal(t, []bool{true, false}, allowed)
		h := "@holder:" + p.Actor.String()
		require.Equal(t, []string{
			"robot:" + robot.String() + "#patch" + h,
			"tenant:" + tenant.String() + "#add_robot" + h,
			"robot:" + robot.String() + "#clear_cell" + h,
		}, lines(f.checks[0]), "a parent that names no row refuses the write without asking")
	})

	t.Run("of None, asked and answered no", func(t *testing.T) {
		f := grants("robot#patch", "robot#clear_cell")
		allowed, err := adapter(t, f, options()).Check(context.Background(), relation.Query{Frame: person(), Items: []relation.Item{
			{Action: relation.Patch, Entity: "app.Robot", Object: pdid.None(robotDomain), Cleared: []string{"cell"}},
		}})
		require.NoError(t, err)
		require.Equal(t, []bool{false}, allowed)
		require.Len(t, f.checks[0].GetItems(), 2)
	})

	t.Run("for both parties of a represented call", func(t *testing.T) {
		device, other := pdid.New(holderDomain), pdid.New(robotDomain)
		p := person()
		p.Caller = &frame.Principal{Actor: device, Tenant: p.Tenant}
		// The person may do all of it; the device may patch both robots and
		// take only `other` out of its cell.
		f := &fake{check: func(_ context.Context, v *v1.CheckBulkPermissionsRequestItem) *v1.CheckBulkPermissionsPair {
			subject := v.GetSubject().GetObject().GetObjectId()
			return answer(v, subject != device.String() || v.GetPermission() == "patch" || v.GetResource().GetObjectId() == other.String())
		}}
		allowed, err := adapter(t, f, options()).Check(context.Background(), relation.Query{Frame: p, Items: []relation.Item{
			clears("cell"),
			{Action: relation.Patch, Entity: "app.Robot", Object: other, Cleared: []string{"cell"}},
			{Action: relation.Patch, Entity: "app.Robot", Object: robot},
		}})
		require.NoError(t, err)
		require.Equal(t, []bool{false, true, true}, allowed)
		hp, hd := "@holder:"+p.Actor.String(), "@holder:"+device.String()
		require.Equal(t, []string{
			"robot:" + robot.String() + "#patch" + hp, "robot:" + robot.String() + "#patch" + hd,
			"robot:" + robot.String() + "#clear_cell" + hp, "robot:" + robot.String() + "#clear_cell" + hd,
			"robot:" + other.String() + "#patch" + hp, "robot:" + other.String() + "#patch" + hd,
			"robot:" + other.String() + "#clear_cell" + hp, "robot:" + other.String() + "#clear_cell" + hd,
			"robot:" + robot.String() + "#patch" + hp, "robot:" + robot.String() + "#patch" + hd,
		}, lines(f.checks[0]))
	})
}

func TestAnAddWithNoParentToAskIsRefusedWithoutAsking(t *testing.T) {
	everything := func(_ context.Context, v *v1.CheckBulkPermissionsRequestItem) *v1.CheckBulkPermissionsPair {
		return answer(v, true)
	}
	for _, tc := range []struct {
		what  string
		o     relationspicedb.Options
		edges []relation.Link
	}{{
		"a parent overridden to none", relationspicedb.Options{Names: names(), Parents: map[string]string{"app.Robot": ""}},
		[]relation.Link{{Field: "cell", Entity: "app.Cell", Object: pdid.New(cellDomain)}},
	}, {
		"no parent edge in the request", options(),
		[]relation.Link{{Field: "thing", Entity: "shared.Thing", Object: pdid.New(40)}},
	}, {
		// The nearest parent it sets names no row: it does not fall
		// through to the tenant it also sets.
		"a cell that names no row, beside a tenant", options(),
		[]relation.Link{{Field: "tenant", Entity: "app.Tenant", Object: pdid.New(tenantDomain)}, {Field: "cell", Entity: "app.Cell", Object: pdid.None(cellDomain)}},
	}, {
		"a cell nothing resolved, beside a tenant", options(),
		[]relation.Link{{Field: "cell", Entity: "app.Cell", Object: pdid.Nil}, {Field: "tenant", Entity: "app.Tenant", Object: pdid.New(tenantDomain)}},
	}, {
		"no edges at all", options(), nil,
	}, {
		"a parent nothing resolved", options(),
		[]relation.Link{{Field: "cell", Entity: "app.Cell", Object: pdid.Nil}},
	}, {
		"a parent named by a name of no row the caller can see", options(),
		[]relation.Link{{Field: "cell", Entity: "app.Cell", Object: pdid.None(cellDomain)}},
	}} {
		t.Run(tc.what, func(t *testing.T) {
			f := &fake{check: everything}
			a := adapter(t, f, tc.o)
			allowed, err := a.Check(context.Background(), relation.Query{Frame: person(), Items: []relation.Item{
				{Action: relation.Add, Entity: "app.Robot", Object: pdid.None(robotDomain), Edges: tc.edges},
			}})
			require.NoError(t, err)
			require.Equal(t, []bool{false}, allowed)
			require.Empty(t, f.checks, "nothing to ask, so nothing asked")
		})
	}

	t.Run("and a move to such a parent", func(t *testing.T) {
		f := &fake{check: everything}
		a := adapter(t, f, options())
		allowed, err := a.Check(context.Background(), relation.Query{Frame: person(), Items: []relation.Item{
			{Action: relation.Patch, Entity: "app.Robot", Object: pdid.New(robotDomain), Edges: []relation.Link{{Field: "cell", Entity: "app.Cell", Object: pdid.None(cellDomain)}}},
			{Action: relation.Read, Entity: "app.Robot", Object: pdid.New(robotDomain)},
		}})
		require.NoError(t, err)
		require.Equal(t, []bool{false, true}, allowed)
		require.Len(t, f.checks[0].GetItems(), 1, "the refused move is not asked about")
	})
}

func TestAnActionItDoesNotKnowIsNo(t *testing.T) {
	f := &fake{check: func(_ context.Context, v *v1.CheckBulkPermissionsRequestItem) *v1.CheckBulkPermissionsPair {
		return answer(v, true)
	}}
	a := adapter(t, f, options())
	robot := pdid.New(robotDomain)
	allowed, err := a.Check(context.Background(), relation.Query{Frame: person(), Items: []relation.Item{
		{Action: "approve", Entity: "app.Robot", Object: robot},
		{Action: relation.Read, Entity: "app.Robot", Object: robot},
	}})
	require.NoError(t, err)
	require.Equal(t, []bool{false, true}, allowed)
	require.Len(t, f.checks[0].GetItems(), 1)

	t.Run("until it is given a permission", func(t *testing.T) {
		o := options()
		o.Permissions = map[relation.Action]string{"approve": "approve"}
		f := &fake{check: f.check}
		a := adapter(t, f, o)
		allowed, err := a.Check(context.Background(), relation.Query{Frame: person(), Items: []relation.Item{{Action: "approve", Entity: "app.Robot", Object: robot}}})
		require.NoError(t, err)
		require.Equal(t, []bool{true}, allowed)
		require.Equal(t, "approve", f.checks[0].GetItems()[0].GetPermission())
		require.True(t, full(f.checks[0].GetConsistency()), "an action of the app's own is no read")
	})
}

func TestNoneIsAskedAndAnsweredNo(t *testing.T) {
	f := &fake{check: func(_ context.Context, v *v1.CheckBulkPermissionsRequestItem) *v1.CheckBulkPermissionsPair {
		return answer(v, true)
	}}
	a := adapter(t, f, options())
	allowed, err := a.Check(context.Background(), relation.Query{Frame: person(), Items: []relation.Item{
		{Action: relation.Read, Entity: "app.Robot", Object: pdid.None(robotDomain)},
	}})
	require.NoError(t, err)
	require.Equal(t, []bool{false}, allowed, "an engine that holds a tuple about None does not make it a row")
	require.Len(t, f.checks, 1, "asked, so a name of no row costs what a name of a refused row does")
}

func TestNobodyIsRefusedWithoutAsking(t *testing.T) {
	stranger := relation.NewNames(relation.Name{Entity: "app.Robot", Type: "robot", Domain: robotDomain})
	for _, tc := range []struct {
		what  string
		names relation.Names
		f     *frame.Frame
	}{
		{"no frame", names(), nil},
		{"no persistent actor", names(), &frame.Frame{Name: "ops", Tenant: pdid.New(tenantDomain)}},
		{"an actor of no entity in the table", stranger, person()},
		{"a represented call whose device is nobody", names(), func() *frame.Frame {
			f := person()
			f.Caller = &frame.Principal{Name: "kiosk"}
			return f
		}()},
	} {
		t.Run(tc.what, func(t *testing.T) {
			f := &fake{check: func(_ context.Context, v *v1.CheckBulkPermissionsRequestItem) *v1.CheckBulkPermissionsPair {
				return answer(v, true)
			}}
			a := adapter(t, f, relationspicedb.Options{Names: tc.names, Entities: []string{"app.Robot"}})
			robot := pdid.New(robotDomain)
			allowed, err := a.Check(context.Background(), relation.Query{Frame: tc.f, Items: []relation.Item{
				{Action: relation.Read, Entity: "app.Robot", Object: robot},
				{Action: relation.Erase, Entity: "app.Robot", Object: robot},
			}})
			require.NoError(t, err)
			require.Equal(t, []bool{false, false}, allowed)
			ids, all, err := a.Readable(context.Background(), relation.Listing{Frame: tc.f, Entity: "app.Robot", Type: "robot"})
			require.NoError(t, err)
			require.False(t, all)
			require.Empty(t, ids)
			require.Empty(t, f.checks)
			require.Empty(t, f.lookups)
		})
	}
}

func TestARepresentedCallIsAskedForBothPartiesInOneRequest(t *testing.T) {
	device := pdid.New(holderDomain)
	represented := func(delegated bool) *frame.Frame {
		f := person()
		f.Caller = &frame.Principal{Actor: device, Tenant: f.Tenant}
		f.Delegated = delegated
		return f
	}
	robot, shared := pdid.New(robotDomain), pdid.New(robotDomain)
	f := &fake{check: func(_ context.Context, v *v1.CheckBulkPermissionsRequestItem) *v1.CheckBulkPermissionsPair {
		// The person may read both robots; the device only `shared`.
		subject := v.GetSubject().GetObject().GetObjectId()
		return answer(v, subject != device.String() || v.GetResource().GetObjectId() == shared.String())
	}}
	a := adapter(t, f, options())
	items := []relation.Item{
		{Action: relation.Read, Entity: "app.Robot", Object: robot},
		{Action: relation.Read, Entity: "app.Robot", Object: shared},
	}

	fr := represented(false)
	allowed, err := a.Check(context.Background(), relation.Query{Frame: fr, Items: items})
	require.NoError(t, err)
	require.Equal(t, []bool{false, true}, allowed)
	require.Len(t, f.checks, 1)
	h, d := "@holder:"+fr.Actor.String(), "@holder:"+device.String()
	require.Equal(t, []string{
		"robot:" + robot.String() + "#read" + h, "robot:" + robot.String() + "#read" + d,
		"robot:" + shared.String() + "#read" + h, "robot:" + shared.String() + "#read" + d,
	}, lines(f.checks[0]))

	allowed, err = a.Check(context.Background(), relation.Query{Frame: represented(true), Items: items})
	require.NoError(t, err)
	require.Equal(t, []bool{true, true}, allowed, "delegated: the person alone")
	require.Len(t, f.checks[1].GetItems(), 2)

	t.Run("and a list is what both may read", func(t *testing.T) {
		f := &fake{lookup: func(in *v1.LookupResourcesRequest) []*v1.LookupResourcesResponse {
			if in.GetSubject().GetObject().GetObjectId() == device.String() {
				return found(shared.String())
			}
			return found(robot.String(), shared.String())
		}}
		a := adapter(t, f, options())
		ids, all, err := a.Readable(context.Background(), relation.Listing{Frame: represented(false), Entity: "app.Robot", Type: "robot"})
		require.NoError(t, err)
		require.False(t, all)
		require.Equal(t, []pdid.Id{shared}, ids)

		ids, _, err = a.Readable(context.Background(), relation.Listing{Frame: represented(true), Entity: "app.Robot", Type: "robot"})
		require.NoError(t, err)
		require.ElementsMatch(t, []pdid.Id{robot, shared}, ids)
	})
}

func TestOverridesAndThePrefixRenameWhatIsAsked(t *testing.T) {
	f := &fake{}
	o := options()
	o.Prefix = "myapp"
	o.Types = map[string]string{"app.Robot": "droid"}
	o.Permissions = map[relation.Action]string{relation.Read: "view", relation.Add: "create"}
	a := adapter(t, f, o)
	p := person()
	robot, cell := pdid.New(robotDomain), pdid.New(cellDomain)
	_, err := a.Check(context.Background(), relation.Query{Frame: p, Items: []relation.Item{
		{Action: relation.Read, Entity: "app.Robot", Object: robot},
		{Action: relation.Add, Entity: "app.Robot", Object: pdid.None(robotDomain), Edges: []relation.Link{{Field: "cell", Entity: "app.Cell", Object: cell}}},
	}})
	require.NoError(t, err)
	h := "@myapp/holder:" + p.Actor.String()
	require.Equal(t, []string{
		"myapp/droid:" + robot.String() + "#view" + h,
		// The stem overridden, and the child's type as overridden, without
		// the prefix a permission cannot hold.
		"myapp/cell:" + cell.String() + "#create_droid" + h,
	}, lines(f.checks[0]))

	_, _, err = a.Readable(context.Background(), relation.Listing{Frame: p, Entity: "app.Robot", Type: "robot"})
	require.NoError(t, err)
	require.Equal(t, "myapp/droid", f.lookups[0].GetResourceObjectType())
	require.Equal(t, "view", f.lookups[0].GetPermission())

	t.Run("and the subject", func(t *testing.T) {
		f := &fake{}
		o := options()
		o.Subject = func(f *frame.Frame) (string, string, bool) {
			if f.Name == "" {
				return "", "", false
			}
			return "user", f.Name, true
		}
		a := adapter(t, f, o)
		allowed, err := a.Check(context.Background(), relation.Query{Frame: &frame.Frame{}, Items: []relation.Item{{Action: relation.Read, Entity: "app.Robot", Object: robot}}})
		require.NoError(t, err)
		require.Equal(t, []bool{false}, allowed)
		require.Empty(t, f.checks, "nobody, as the override says")

		_, err = a.Check(context.Background(), relation.Query{Frame: &frame.Frame{Name: "alice"}, Items: []relation.Item{{Action: relation.Read, Entity: "app.Robot", Object: robot}}})
		require.NoError(t, err)
		require.Equal(t, []string{"robot:" + robot.String() + "#read@user:alice"}, lines(f.checks[0]))
	})
}

func TestReadsAreAsConsistentAsTheOptionsSayAndWritesAlwaysFully(t *testing.T) {
	robot := pdid.New(robotDomain)
	read := []relation.Item{{Action: relation.Read, Entity: "app.Robot", Object: robot}}
	write := []relation.Item{{Action: relation.Read, Entity: "app.Robot", Object: robot}, {Action: relation.Erase, Entity: "app.Robot", Object: robot}}

	for _, tc := range []struct {
		what  string
		reads relationspicedb.Consistency
		token func(context.Context) (string, bool)
		want  func(*testing.T, *v1.Consistency)
	}{
		{"by default", relationspicedb.FullyConsistent, nil, func(t *testing.T, c *v1.Consistency) { require.True(t, c.GetFullyConsistent()) }},
		{"minimizing latency", relationspicedb.MinimizeLatency, nil, func(t *testing.T, c *v1.Consistency) { require.True(t, c.GetMinimizeLatency()) }},
		{"at least as fresh as a token", relationspicedb.AtLeastAsFresh, func(context.Context) (string, bool) { return "GhUKEzE2", true },
			func(t *testing.T, c *v1.Consistency) { require.Equal(t, "GhUKEzE2", c.GetAtLeastAsFresh().GetToken()) }},
		{"at least as fresh as no token", relationspicedb.AtLeastAsFresh, func(context.Context) (string, bool) { return "", false },
			func(t *testing.T, c *v1.Consistency) { require.True(t, c.GetFullyConsistent()) }},
	} {
		t.Run(tc.what, func(t *testing.T) {
			f := &fake{}
			o := options()
			o.Reads, o.Token = tc.reads, tc.token
			a := adapter(t, f, o)
			_, err := a.Check(context.Background(), relation.Query{Frame: person(), Items: read})
			require.NoError(t, err)
			tc.want(t, f.checks[0].GetConsistency())
			_, _, err = a.Readable(context.Background(), relation.Listing{Frame: person(), Entity: "app.Robot"})
			require.NoError(t, err)
			tc.want(t, f.lookups[0].GetConsistency())

			_, err = a.Check(context.Background(), relation.Query{Frame: person(), Items: write})
			require.NoError(t, err)
			require.True(t, f.checks[1].GetConsistency().GetFullyConsistent(), "a request with a write in it")
		})
	}
}

func TestWhatTheEngineCouldNotSayIsAnError(t *testing.T) {
	robot := pdid.New(robotDomain)
	items := []relation.Item{{Action: relation.Read, Entity: "app.Robot", Object: robot}, {Action: relation.Read, Entity: "app.Robot", Object: pdid.New(robotDomain)}}
	yes := func(_ context.Context, v *v1.CheckBulkPermissionsRequestItem) *v1.CheckBulkPermissionsPair {
		return answer(v, true)
	}
	for _, tc := range []struct {
		what string
		f    *fake
	}{
		{"the transport", &fake{err: status.Error(codes.Unavailable, "connection refused")}},
		// An engine's NotFound is not a hidden row.
		{"a status of the engine's", &fake{err: status.Error(codes.NotFound, "no such thing")}},
		{"one item of the bulk", &fake{check: func(ctx context.Context, v *v1.CheckBulkPermissionsRequestItem) *v1.CheckBulkPermissionsPair {
			if v.GetResource().GetObjectId() != robot.String() {
				return answer(v, true)
			}
			return &v1.CheckBulkPermissionsPair{Request: v, Response: &v1.CheckBulkPermissionsPair_Error{Error: &spb.Status{Code: int32(codes.FailedPrecondition), Message: "object definition `robot` not found"}}}
		}}},
		{"an answer of no permissionship", &fake{check: func(ctx context.Context, v *v1.CheckBulkPermissionsRequestItem) *v1.CheckBulkPermissionsPair {
			return &v1.CheckBulkPermissionsPair{Request: v, Response: &v1.CheckBulkPermissionsPair_Item{Item: &v1.CheckBulkPermissionsResponseItem{}}}
		}}},
		{"a pair with no answer", &fake{check: func(ctx context.Context, v *v1.CheckBulkPermissionsRequestItem) *v1.CheckBulkPermissionsPair {
			return &v1.CheckBulkPermissionsPair{Request: v}
		}}},
		{"too few answers", &fake{respond: func(_ context.Context, in *v1.CheckBulkPermissionsRequest) (*v1.CheckBulkPermissionsResponse, error) {
			return &v1.CheckBulkPermissionsResponse{Pairs: []*v1.CheckBulkPermissionsPair{answer(in.GetItems()[0], true)}}, nil
		}}},
		{"too many answers", &fake{respond: func(_ context.Context, in *v1.CheckBulkPermissionsRequest) (*v1.CheckBulkPermissionsResponse, error) {
			out := &v1.CheckBulkPermissionsResponse{}
			for _, v := range append(in.GetItems(), in.GetItems()...) {
				out.Pairs = append(out.Pairs, answer(v, true))
			}
			return out, nil
		}}},
		{"answers out of order", &fake{respond: func(_ context.Context, in *v1.CheckBulkPermissionsRequest) (*v1.CheckBulkPermissionsResponse, error) {
			vs := in.GetItems()
			return &v1.CheckBulkPermissionsResponse{Pairs: []*v1.CheckBulkPermissionsPair{answer(vs[1], true), answer(vs[0], true)}}, nil
		}}},
	} {
		t.Run(tc.what, func(t *testing.T) {
			a := adapter(t, tc.f, options())
			allowed, err := a.Check(context.Background(), relation.Query{Frame: person(), Items: items})
			require.Error(t, err)
			require.Nil(t, allowed)
		})
	}

	t.Run("and a caveat nobody gave context for is no", func(t *testing.T) {
		f := &fake{check: func(_ context.Context, v *v1.CheckBulkPermissionsRequestItem) *v1.CheckBulkPermissionsPair {
			return &v1.CheckBulkPermissionsPair{Request: v, Response: &v1.CheckBulkPermissionsPair_Item{Item: &v1.CheckBulkPermissionsResponseItem{
				Permissionship: v1.CheckPermissionResponse_PERMISSIONSHIP_CONDITIONAL_PERMISSION,
			}}}
		}}
		allowed, err := adapter(t, f, options()).Check(context.Background(), relation.Query{Frame: person(), Items: items})
		require.NoError(t, err)
		require.Equal(t, []bool{false, false}, allowed)
	})

	t.Run("and an entity the adapter was not made for", func(t *testing.T) {
		f := &fake{check: yes}
		o := options()
		o.Entities = []string{"app.Robot", "app.Cell"}
		a := adapter(t, f, o)
		_, err := a.Check(context.Background(), relation.Query{Frame: person(), Items: []relation.Item{{Action: relation.Read, Entity: "app.Holder", Object: pdid.New(holderDomain)}}})
		require.ErrorContains(t, err, "app.Holder")
		_, _, err = a.Readable(context.Background(), relation.Listing{Frame: person(), Entity: "app.Holder"})
		require.ErrorContains(t, err, "app.Holder")
		require.Empty(t, f.checks)
	})

	t.Run("and a lookup", func(t *testing.T) {
		a := adapter(t, &fake{err: errors.New("connection refused")}, options())
		ids, all, err := a.Readable(context.Background(), relation.Listing{Frame: person(), Entity: "app.Robot"})
		require.Error(t, err)
		require.False(t, all)
		require.Nil(t, ids)
	})
}

func TestACancelledCallIsAnErrorAndLeavesNothingRunning(t *testing.T) {
	asked := make(chan struct{})
	f := &fake{respond: func(ctx context.Context, _ *v1.CheckBulkPermissionsRequest) (*v1.CheckBulkPermissionsResponse, error) {
		close(asked)
		<-ctx.Done()
		return nil, status.FromContextError(ctx.Err()).Err()
	}}
	a := adapter(t, f, options())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := a.Check(ctx, relation.Query{Frame: person(), Items: []relation.Item{{Action: relation.Read, Entity: "app.Robot", Object: pdid.New(robotDomain)}}})
		done <- err
	}()
	<-asked
	cancel()
	select {
	case err := <-done:
		require.Equal(t, codes.Canceled, status.Code(err))
	case <-time.After(5 * time.Second):
		t.Fatal("the cancelled check did not return")
	}

	t.Run("and a lookup", func(t *testing.T) {
		f := &fake{lookup: func(*v1.LookupResourcesRequest) []*v1.LookupResourcesResponse {
			return found(pdid.New(robotDomain).String())
		}}
		a := adapter(t, f, options())
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, _, err := a.Readable(ctx, relation.Listing{Frame: person(), Entity: "app.Robot"})
		require.ErrorIs(t, err, context.Canceled)
	})
}

func TestReadableAsksOneMoreThanItsBoundAndReturnsWhatCame(t *testing.T) {
	ids := []string{}
	for range 10 {
		ids = append(ids, pdid.New(robotDomain).String())
	}
	f := &fake{lookup: func(*v1.LookupResourcesRequest) []*v1.LookupResourcesResponse { return found(ids...) }}
	a := adapter(t, f, options())
	got, all, err := a.Readable(context.Background(), relation.Listing{Frame: person(), Entity: "app.Robot", Type: "robot", Most: 3})
	require.NoError(t, err)
	require.False(t, all, "never all on its own")
	require.Len(t, got, 4, "one more than the bound, for the Guard to refuse")
	require.Equal(t, 4, f.streams[0].recv, "and read no further")
	require.Zero(t, f.lookups[0].GetOptionalLimit(), "a limit may count one resource twice")
	require.Error(t, f.streams[0].ctx.Err(), "the stream it stopped reading is cancelled")

	t.Run("under the bound, all of it", func(t *testing.T) {
		f := &fake{lookup: func(*v1.LookupResourcesRequest) []*v1.LookupResourcesResponse { return found(ids[:3]...) }}
		got, _, err := adapter(t, f, options()).Readable(context.Background(), relation.Listing{Frame: person(), Entity: "app.Robot", Most: 3})
		require.NoError(t, err)
		require.Len(t, got, 3)
		require.Error(t, f.streams[0].ctx.Err())
	})

	t.Run("told no bound, the Guard's default", func(t *testing.T) {
		many := []string{}
		for range relation.DefaultMost + 5 {
			many = append(many, pdid.New(robotDomain).String())
		}
		f := &fake{lookup: func(*v1.LookupResourcesRequest) []*v1.LookupResourcesResponse { return found(many...) }}
		got, _, err := adapter(t, f, options()).Readable(context.Background(), relation.Listing{Frame: person(), Entity: "app.Robot"})
		require.NoError(t, err)
		require.Len(t, got, relation.DefaultMost+1)
	})
}

func TestReadableLeavesOutWhatNamesNoRow(t *testing.T) {
	robot, again := pdid.New(robotDomain), pdid.New(robotDomain)
	conditional := &v1.LookupResourcesResponse{ResourceObjectId: pdid.New(robotDomain).String(), Permissionship: v1.LookupPermissionship_LOOKUP_PERMISSIONSHIP_CONDITIONAL_PERMISSION}
	f := &fake{lookup: func(*v1.LookupResourcesRequest) []*v1.LookupResourcesResponse {
		return append(found(
			"not-an-id",
			"0199c3f4-2a10-4abc-8a07-9f2e1c4d5b6a", // a v4 uuid: no payday identifier
			pdid.New(cellDomain).String(),          // another entity's
			pdid.None(robotDomain).String(),        // the identifier of no row
			robot.String(),
			robot.String(), // SpiceDB may answer one twice
			again.String(),
		), conditional)
	}}
	got, _, err := adapter(t, f, options()).Readable(context.Background(), relation.Listing{Frame: person(), Entity: "app.Robot", Most: 2})
	require.NoError(t, err)
	require.Equal(t, []pdid.Id{robot, again}, got, "what is left out does not count towards the bound")
}

func TestNewRefusesNamesTheEngineCannotTake(t *testing.T) {
	short := relation.NewNames(append(entries(), relation.Name{Entity: "app.Ox", Type: "ox", Domain: 20})...)
	me := relation.NewNames(append(entries(), relation.Name{Entity: "app.Holder", Type: "me", Domain: holderDomain, Subject: true})...)
	orphan := relation.NewNames(relation.Name{Entity: "app.Robot", Type: "robot", Domain: robotDomain, Parents: []string{"cell"}})
	long := relation.NewNames(append(entries(), relation.Name{Entity: "app.Long", Type: strings.Repeat("l", 61), Domain: 21, Edges: []relation.Edge{{Field: "cell", Entity: "app.Cell"}}})...)
	// Parents whose `add_<type>` the engine takes and whose `clear_<field>`
	// it does not: a field of 59 letters is 65 with the stem, one more than a
	// permission holds, and a capital is no permission's.
	deep := relation.NewNames(append(entries(), relation.Name{Entity: "app.Deep", Type: "deep", Domain: 22, Edges: []relation.Edge{{Field: strings.Repeat("c", 59), Entity: "app.Cell"}}, Parents: []string{strings.Repeat("c", 59)}})...)
	capital := relation.NewNames(append(entries(), relation.Name{Entity: "app.Upper", Type: "upper", Domain: 23, Edges: []relation.Edge{{Field: "Cell", Entity: "app.Cell"}}, Parents: []string{"Cell"}})...)
	unparented := relation.NewNames(append(entries(), relation.Name{Entity: "app.Upper", Type: "upper", Domain: 23, Edges: []relation.Edge{{Field: "Cell", Entity: "app.Cell"}}})...)
	for _, tc := range []struct {
		what string
		o    relationspicedb.Options
		says string
	}{
		{"no names", relationspicedb.Options{}, "no names"},
		{"a type too short", relationspicedb.Options{Names: short}, "app.Ox"},
		{"a prefix with a capital", relationspicedb.Options{Names: names(), Prefix: "MyApp"}, "type of"},
		{"a prefix too short", relationspicedb.Options{Names: names(), Prefix: "a"}, "type of"},
		{"a type overridden with a hyphen", relationspicedb.Options{Names: names(), Types: map[string]string{"app.Robot": "ro-bot"}}, "app.Robot"},
		{"a type for an entity not in the table", relationspicedb.Options{Names: names(), Types: map[string]string{"app.Droid": "droid"}}, "app.Droid"},
		{"a permission with a capital", relationspicedb.Options{Names: names(), Permissions: map[relation.Action]string{relation.Read: "Read"}}, "read"},
		{"an empty permission", relationspicedb.Options{Names: names(), Permissions: map[relation.Action]string{relation.Read: ""}}, "read"},
		{"an add_<type> too long", relationspicedb.Options{Names: long, Parents: map[string]string{"app.Long": "cell"}}, "app.Long"},
		{"a parent that is no edge", relationspicedb.Options{Names: names(), Parents: map[string]string{"app.Robot": "owner"}}, "owner"},
		{"a parent of an entity not selected", relationspicedb.Options{Names: names(), Entities: []string{"app.Cell"}, Parents: map[string]string{"app.Robot": "cell"}}, "app.Robot"},
		{"a parent whose type cannot be taken", relationspicedb.Options{Names: names(), Entities: []string{"app.Robot"}, Types: map[string]string{"app.Cell": "C"}, Parents: map[string]string{"app.Robot": "cell"}}, "app.Cell"},
		{"a pattern that matches nothing", relationspicedb.Options{Names: names(), Entities: []string{"app.Droid"}}, "app.Droid"},
		{"no patterns", relationspicedb.Options{Names: names(), Entities: []string{}}, "empty"},
		{"a token read with no token", relationspicedb.Options{Names: names(), Reads: relationspicedb.AtLeastAsFresh}, "Token"},
		{"a consistency there is none of", relationspicedb.Options{Names: names(), Reads: 7}, "consistency"},
		{"a type a caller can be that the engine cannot take, even undecided", relationspicedb.Options{Names: me, Entities: []string{"app.Robot"}}, "app.Holder"},
		{"the same under a prefix it cannot take", relationspicedb.Options{Names: names(), Entities: []string{"app.Robot"}, Types: map[string]string{"app.Holder": "Holder-Bad"}}, "app.Holder"},
		{"a default parent with no such edge", relationspicedb.Options{Names: orphan}, "app.Robot"},
		{"a clear_<field> too long", relationspicedb.Options{Names: deep}, strings.Repeat("c", 59)},
		{"a clear_<field> with a capital", relationspicedb.Options{Names: capital}, "Cell"},
		{"the same, of a parent the options name", relationspicedb.Options{Names: unparented, Parents: map[string]string{"app.Upper": "Cell"}}, "Cell"},
	} {
		t.Run(tc.what, func(t *testing.T) {
			_, err := relationspicedb.New(&fake{}, tc.o)
			require.ErrorContains(t, err, tc.says)
		})
	}

	_, err := relationspicedb.New(nil, options())
	require.ErrorContains(t, err, "client")

	t.Run("and not of an entity it was not made for", func(t *testing.T) {
		_, err := relationspicedb.New(&fake{}, relationspicedb.Options{Names: short, Entities: []string{"app.Robot", "app.Cell"}, Parents: map[string]string{"app.Robot": "cell"}})
		require.NoError(t, err)
		_, err = relationspicedb.New(&fake{}, relationspicedb.Options{Names: names(), Entities: []string{"app.*"}, Prefix: "myapp/"})
		require.NoError(t, err)
	})
}

func entries() []relation.Name {
	return []relation.Name{
		{Entity: "app.Tenant", Type: "tenant", Domain: tenantDomain},
		{Entity: "app.Cell", Type: "cell", Domain: cellDomain},
		{Entity: "app.Robot", Type: "robot", Domain: robotDomain, Edges: []relation.Edge{{Field: "cell", Entity: "app.Cell"}}},
	}
}

// Every identifier payday makes is an object id SpiceDB takes: the request
// carries `Id.String()` and nothing else.
func TestEveryIdentifierIsAnObjectId(t *testing.T) {
	ids := []pdid.Id{pdid.Nil}
	for d := range 256 {
		ids = append(ids, pdid.None(pdid.Domain(d)))
		for range 64 {
			ids = append(ids, pdid.New(pdid.Domain(d)))
		}
	}
	var hi pdid.Id
	for i := range hi {
		hi[i] = 0xff
	}
	ids = append(ids, hi)
	for _, v := range ids {
		require.NoError(t, (&v1.ObjectReference{ObjectType: "robot", ObjectId: v.String()}).Validate(), v.String())
	}
}
