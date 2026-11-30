package relationspicedb_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	v1 "github.com/authzed/authzed-go/proto/authzed/api/v1"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/relation"
	"github.com/lesomnus/payday/relation/relationspicedb"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// grants is an engine that says yes to exactly the permissions it is given,
// by `type#permission`, of any object.
func grants(perms ...string) *fake {
	yes := map[string]bool{}
	for _, v := range perms {
		yes[v] = true
	}
	return &fake{check: func(_ context.Context, v *v1.CheckBulkPermissionsRequestItem) *v1.CheckBulkPermissionsPair {
		return answer(v, yes[v.GetResource().GetObjectType()+"#"+v.GetPermission()])
	}}
}

func add(cell pdid.Id) relation.Item {
	return relation.Item{Action: relation.Add, Entity: "app.Robot", Object: pdid.None(robotDomain), Edges: []relation.Link{
		{Field: "tenant", Entity: "app.Tenant", Object: pdid.New(tenantDomain)},
		{Field: "cell", Entity: "app.Cell", Object: cell},
	}}
}

func move(robot, cell pdid.Id) relation.Item {
	return relation.Item{Action: relation.Patch, Entity: "app.Robot", Object: robot, Edges: []relation.Link{{Field: "cell", Entity: "app.Cell", Object: cell}}}
}

// An engine that lets the caller patch robots and add to no cell: with no
// Parents given -- the guide's first install -- a robot is neither added to
// a cell nor moved into one. The move was allowed on `patch` alone once.
func TestAMoveIsAnAddsQuestionOfTheParentByDefault(t *testing.T) {
	f := grants("robot#patch")
	a := adapter(t, f, relationspicedb.Options{Names: names()})
	cell := pdid.New(cellDomain)
	allowed, err := a.Check(context.Background(), relation.Query{Frame: person(), Items: []relation.Item{add(cell), move(pdid.New(robotDomain), cell)}})
	require.NoError(t, err)
	require.Equal(t, []bool{false, false}, allowed)
}

// For every shape an entity's parent comes in -- the table's, one the options
// name, one the options take away, none in the table -- and every answer the
// engine gives, an Add into a parent and a move into it are decided by the
// one rule: with a parent, a move is the row's patch and the Add's question;
// with none, an Add is refused and a move is the row's patch alone.
func TestAnAddAndAMoveAlwaysAgree(t *testing.T) {
	plain := relation.NewNames(
		relation.Name{Entity: "app.Cell", Type: "cell", Domain: cellDomain},
		relation.Name{Entity: "app.Holder", Type: "holder", Domain: holderDomain, Subject: true},
		relation.Name{Entity: "app.Robot", Type: "robot", Domain: robotDomain, Edges: []relation.Edge{{Field: "cell", Entity: "app.Cell"}}},
	)
	for _, shape := range []struct {
		what   string
		o      relationspicedb.Options
		parent bool
	}{
		{"the table's parent", relationspicedb.Options{Names: names()}, true},
		{"a parent the options name", relationspicedb.Options{Names: plain, Parents: map[string]string{"app.Robot": "cell"}}, true},
		{"a parent the options take away", relationspicedb.Options{Names: names(), Parents: map[string]string{"app.Robot": ""}}, false},
		{"no parent in the table", relationspicedb.Options{Names: plain}, false},
	} {
		for _, patch := range []bool{false, true} {
			for _, adds := range []bool{false, true} {
				perms := []string{}
				if patch {
					perms = append(perms, "robot#patch")
				}
				if adds {
					perms = append(perms, "cell#add_robot")
				}
				a := adapter(t, grants(perms...), shape.o)
				cell := pdid.New(cellDomain)
				got, err := a.Check(context.Background(), relation.Query{Frame: person(), Items: []relation.Item{add(cell), move(pdid.New(robotDomain), cell)}})
				require.NoError(t, err)
				if shape.parent {
					require.Equal(t, []bool{adds, patch && adds}, got, "%s, patch=%v add=%v", shape.what, patch, adds)
				} else {
					require.Equal(t, []bool{false, patch}, got, "%s, patch=%v add=%v", shape.what, patch, adds)
				}
			}
		}
	}

	// And a row that reaches its tenant through another row: a joint, whose
	// parent the table says is its robot.
	joints := relation.NewNames(append(guide(), relation.Name{
		Entity: "app.Joint", Type: "joint", Domain: 30,
		Edges: []relation.Edge{{Field: "robot", Entity: "app.Robot"}}, Parents: []string{"robot"},
	})...)
	for _, patch := range []bool{false, true} {
		for _, adds := range []bool{false, true} {
			perms := []string{}
			if patch {
				perms = append(perms, "joint#patch")
			}
			if adds {
				perms = append(perms, "robot#add_joint")
			}
			f := grants(perms...)
			robot := pdid.New(robotDomain)
			on := []relation.Link{{Field: "robot", Entity: "app.Robot", Object: robot}}
			got, err := adapter(t, f, relationspicedb.Options{Names: joints}).Check(context.Background(), relation.Query{Frame: person(), Items: []relation.Item{
				{Action: relation.Add, Entity: "app.Joint", Object: pdid.None(30), Edges: on},
				{Action: relation.Patch, Entity: "app.Joint", Object: pdid.New(30), Edges: on},
			}})
			require.NoError(t, err)
			require.Equal(t, []bool{adds, patch && adds}, got, "a joint, patch=%v add=%v", patch, adds)
			require.True(t, strings.HasPrefix(sent(f.checks[0].GetItems()[0]), "robot:"+robot.String()+"#add_joint@holder:"), "an Add of a joint is asked of its robot")
		}
	}
}

// A Patch that names the parent it already has is asked of it as a move:
// nothing tells the adapter the row's previous parent.
func TestAPatchThatRestatesItsParentIsAskedOfIt(t *testing.T) {
	f := &fake{}
	cell := pdid.New(cellDomain)
	_, err := adapter(t, f, options()).Check(context.Background(), relation.Query{Frame: person(), Items: []relation.Item{move(pdid.New(robotDomain), cell)}})
	require.NoError(t, err)
	require.Len(t, f.checks[0].GetItems(), 2)
	require.Equal(t, "add_robot", f.checks[0].GetItems()[1].GetPermission())
}

func TestASubjectOverrideIsHeldToTheRulesBeforeAnythingIsSent(t *testing.T) {
	robot := pdid.New(robotDomain)
	for _, tc := range []struct {
		what    string
		typ, id string
	}{
		{"no type", "", "alice"},
		{"no id", "user", ""},
		{"a type with a hyphen", "Holder-Bad", "alice"},
		{"a type too short", "me", "alice"},
		{"an id with a space", "user", "alice smith"},
	} {
		t.Run(tc.what, func(t *testing.T) {
			f := grants("robot#read")
			o := options()
			o.Subject = func(*frame.Frame) (string, string, bool) { return tc.typ, tc.id, true }
			a := adapter(t, f, o)
			allowed, err := a.Check(context.Background(), relation.Query{Frame: person(), Items: []relation.Item{read(robot)}})
			require.Error(t, err)
			require.Nil(t, allowed)
			_, _, err = a.Readable(context.Background(), relation.Listing{Frame: person(), Entity: "app.Robot"})
			require.Error(t, err)
			require.Empty(t, f.checks)
			require.Empty(t, f.lookups)
		})
	}
}

// An actor whose identifier is of an entity a caller is not said to be --
// an account's, in a domain of the app's -- is typed as that entity, held
// to the rules as it is asked.
func TestAnActorOfAnotherEntityIsHeldToTheRulesTooWhenAsked(t *testing.T) {
	n := relation.NewNames(append(guide(), relation.Name{Entity: "app.Ox", Type: "ox", Domain: 20})...)
	f := grants("robot#read")
	a := adapter(t, f, relationspicedb.Options{Names: n, Entities: []string{"app.Robot", "app.Cell"}})
	_, err := a.Check(context.Background(), relation.Query{Frame: frame.New(pdid.New(20), pdid.New(tenantDomain), frame.Whole()), Items: []relation.Item{read(pdid.New(robotDomain))}})
	require.ErrorContains(t, err, "app.Ox")
	require.Empty(t, f.checks)
}

func TestAnAnswerThatDoesNotSayWhatItAnswersFails(t *testing.T) {
	f := &fake{check: func(_ context.Context, v *v1.CheckBulkPermissionsRequestItem) *v1.CheckBulkPermissionsPair {
		p := answer(v, true)
		p.Request = nil
		return p
	}}
	allowed, err := adapter(t, f, options()).Check(context.Background(), relation.Query{Frame: person(), Items: []relation.Item{read(pdid.New(robotDomain))}})
	require.Error(t, err)
	require.Nil(t, allowed)
}

func TestAMisconfigurationIsReportedBeforeNobodyIsRefused(t *testing.T) {
	o := options()
	o.Entities = []string{"app.Robot"}
	_, err := adapter(t, &fake{}, o).Check(context.Background(), relation.Query{Frame: nil, Items: []relation.Item{
		{Action: relation.Read, Entity: "app.Cell", Object: pdid.New(cellDomain)},
	}})
	require.ErrorContains(t, err, "app.Cell")
}

// The memo is held around its map, not the engine: two lookups of one call
// for two subjects are under way at once, and one subject asked twice at
// once is one lookup.
func TestSetsDoNotQueueOneCallsQueriesBehindOneRoundTrip(t *testing.T) {
	cell := pdid.New(cellDomain)
	var arrived sync.WaitGroup
	arrived.Add(2)
	both := make(chan struct{})
	go func() { arrived.Wait(); close(both) }()
	f := &fake{lookup: func(*v1.LookupResourcesRequest) []*v1.LookupResourcesResponse {
		arrived.Done()
		select {
		case <-both:
		case <-time.After(5 * time.Second):
		}
		return found(cell.String())
	}}
	of, err := adapter(t, f, options()).Sets("app.Cell", relationspicedb.SetsOptions{})
	require.NoError(t, err)

	ctx := relationspicedb.Remember(frame.Into(context.Background(), person()))
	other := frame.Into(ctx, frame.New(pdid.New(holderDomain), pdid.New(tenantDomain), frame.Whole()))
	began := time.Now()
	var wg sync.WaitGroup
	for _, c := range []context.Context{ctx, other, ctx, ctx} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			vs, _, err := of(c)
			require.NoError(t, err)
			require.Len(t, vs, 1)
		}()
	}
	wg.Wait()
	require.Less(t, time.Since(began), 4*time.Second, "the second lookup waited for the first")
	require.Len(t, f.lookups, 2, "one subject asked at once is asked once")
}

// The parent of a write is the nearest of its entity's parents that its item
// sets: a robot with a cell under the cell, one with none -- its set being
// optional -- under its tenant; and a cell that names no row refuses the
// write, rather than fall through to the tenant beside it.
func TestTheParentIsTheNearestTheItemSets(t *testing.T) {
	tenant, cell := pdid.New(tenantDomain), pdid.New(cellDomain)
	inTenant := []relation.Link{{Field: "tenant", Entity: "app.Tenant", Object: tenant}}
	inCell := append(slices.Clone(inTenant), relation.Link{Field: "cell", Entity: "app.Cell", Object: cell})
	inNoCell := append(slices.Clone(inTenant), relation.Link{Field: "cell", Entity: "app.Cell", Object: pdid.None(cellDomain)})
	robot := pdid.New(robotDomain)
	items := []relation.Item{
		{Action: relation.Add, Entity: "app.Robot", Object: pdid.None(robotDomain), Edges: inCell},
		{Action: relation.Add, Entity: "app.Robot", Object: pdid.None(robotDomain), Edges: inTenant},
		{Action: relation.Add, Entity: "app.Robot", Object: pdid.None(robotDomain), Edges: inNoCell},
		{Action: relation.Patch, Entity: "app.Robot", Object: robot, Edges: inCell},
		{Action: relation.Patch, Entity: "app.Robot", Object: robot, Edges: inTenant},
		{Action: relation.Patch, Entity: "app.Robot", Object: robot, Edges: inNoCell},
	}
	for _, tc := range []struct {
		perms []string
		want  []bool
	}{
		{[]string{"robot#patch", "cell#add_robot"}, []bool{true, false, false, true, false, false}},
		{[]string{"robot#patch", "tenant#add_robot"}, []bool{false, true, false, false, true, false}},
		{[]string{"cell#add_robot", "tenant#add_robot"}, []bool{true, true, false, false, false, false}},
	} {
		f := grants(tc.perms...)
		got, err := adapter(t, f, options()).Check(context.Background(), relation.Query{Frame: person(), Items: items})
		require.NoError(t, err)
		require.Equal(t, tc.want, got, tc.perms)
		ls := lines(f.checks[0])
		require.Len(t, ls, 6, "the refused ones are not asked: %v", ls)
		require.True(t, strings.HasPrefix(ls[0], "cell:"+cell.String()+"#add_robot"))
		require.True(t, strings.HasPrefix(ls[1], "tenant:"+tenant.String()+"#add_robot"))
		require.True(t, strings.HasPrefix(ls[3], "cell:"+cell.String()+"#add_robot"))
		require.True(t, strings.HasPrefix(ls[5], "tenant:"+tenant.String()+"#add_robot"))
	}
}

func TestNewRefusesTwoEntitiesOfOneType(t *testing.T) {
	_, err := relationspicedb.New(&fake{}, relationspicedb.Options{Names: names(), Types: map[string]string{"app.Robot": "cell"}})
	require.ErrorContains(t, err, `"cell"`)
}

// A set narrows the writes of the sink it is on as well as its reads, so it
// is fully consistent whatever the adapter's reads are, unless relaxed by an
// option of its own.
func TestSetsAreFullyConsistentUnlessTheirOwnOptionSaysOtherwise(t *testing.T) {
	ctx := frame.Into(context.Background(), person())
	o := options()
	o.Reads = relationspicedb.MinimizeLatency
	f := &fake{}
	a := adapter(t, f, o)
	of, err := a.Sets("app.Cell", relationspicedb.SetsOptions{})
	require.NoError(t, err)
	_, _, err = of(ctx)
	require.NoError(t, err)
	require.True(t, f.lookups[0].GetConsistency().GetFullyConsistent(), "the adapter's relaxed reads are not the set's")

	of, err = a.Sets("app.Cell", relationspicedb.SetsOptions{Reads: relationspicedb.MinimizeLatency})
	require.NoError(t, err)
	_, _, err = of(ctx)
	require.NoError(t, err)
	require.True(t, f.lookups[1].GetConsistency().GetMinimizeLatency())

	type key struct{}
	of, err = a.Sets("app.Cell", relationspicedb.SetsOptions{Reads: relationspicedb.AtLeastAsFresh, Token: func(ctx context.Context) (string, bool) {
		v, ok := ctx.Value(key{}).(string)
		return v, ok
	}})
	require.NoError(t, err)
	_, _, err = of(context.WithValue(ctx, key{}, "GhUKEzE2"))
	require.NoError(t, err)
	require.Equal(t, "GhUKEzE2", f.lookups[2].GetConsistency().GetAtLeastAsFresh().GetToken(), "the request's own context")

	_, err = a.Sets("app.Cell", relationspicedb.SetsOptions{Reads: relationspicedb.AtLeastAsFresh})
	require.ErrorContains(t, err, "Token")
}

// A lookup that panics wakes whoever waits on it -- told Unavailable, as
// the engine's failing would have told it -- and the next query of the call
// asks again rather than wait out its deadline on an entry still in flight.
func TestSetsAfterALookupPanicked(t *testing.T) {
	cell := pdid.New(cellDomain)
	in := make(chan struct{}, 1)
	release := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	f := &fake{lookup: func(*v1.LookupResourcesRequest) []*v1.LookupResourcesResponse {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			in <- struct{}{}
			<-release
			panic("boom")
		}
		return found(cell.String())
	}}
	of, err := adapter(t, f, options()).Sets("app.Cell", relationspicedb.SetsOptions{})
	require.NoError(t, err)
	ctx := relationspicedb.Remember(frame.Into(context.Background(), person()))

	panicked := make(chan any, 1)
	go func() {
		defer func() { panicked <- recover() }()
		_, _, _ = of(ctx)
	}()
	<-in
	waiter := make(chan error, 1)
	go func() {
		bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		_, _, err := of(bounded)
		waiter <- err
	}()
	// Let the waiter find the lookup under way.
	time.Sleep(100 * time.Millisecond)
	close(release)

	require.Equal(t, "boom", <-panicked, "the panic is the caller's that made it")
	require.Equal(t, codes.Unavailable, status.Code(<-waiter), "woken, not left to its deadline")

	bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	vs, _, err := of(bounded)
	require.NoError(t, err)
	require.Equal(t, []uuid.UUID{cell.Uuid()}, vs)
	require.Equal(t, 2, calls, "asked again")
}

// A query that waited on another caller's lookup, which was cancelled, asks
// again with its own context rather than answer that caller's Canceled.
func TestSetsDoNotHandOneCallersCancellationToAnother(t *testing.T) {
	cell := pdid.New(cellDomain)
	in := make(chan struct{}, 2)
	release := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	f := &fake{lookup: func(*v1.LookupResourcesRequest) []*v1.LookupResourcesResponse {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			in <- struct{}{}
			<-release
		}
		return found(cell.String())
	}}
	of, err := adapter(t, f, options()).Sets("app.Cell", relationspicedb.SetsOptions{})
	require.NoError(t, err)
	call := relationspicedb.Remember(frame.Into(context.Background(), person()))

	first, cancel := context.WithCancel(call)
	firstErr := make(chan error, 1)
	go func() { _, _, err := of(first); firstErr <- err }()
	<-in

	second := make(chan error, 1)
	var got []uuid.UUID
	go func() {
		vs, _, err := of(call)
		got = vs
		second <- err
	}()
	// Let the second find the first's lookup under way and wait on it.
	time.Sleep(100 * time.Millisecond)
	cancel()
	close(release)

	require.Equal(t, codes.Canceled, status.Code(<-firstErr))
	select {
	case err := <-second:
		require.NoError(t, err, "another caller's cancellation")
		require.Equal(t, []uuid.UUID{cell.Uuid()}, got)
	case <-time.After(5 * time.Second):
		t.Fatal("the second query did not return")
	}
	require.Equal(t, 2, calls, "it asked again")
}

// An id the engine answers in another spelling than `id.String()` -- upper
// case, no dashes, both of which pdid.Parse reads -- is another object to
// SpiceDB, one Check never asks about, and is not listed.
func TestReadableListsOnlyTheSpellingCheckAsks(t *testing.T) {
	robot, upper, bare := pdid.New(robotDomain), pdid.New(robotDomain), pdid.New(robotDomain)
	f := &fake{lookup: func(*v1.LookupResourcesRequest) []*v1.LookupResourcesResponse {
		return found(robot.String(), strings.ToUpper(upper.String()), strings.ReplaceAll(bare.String(), "-", ""))
	}}
	a := adapter(t, f, options())
	ids, _, err := a.Readable(context.Background(), relation.Listing{Frame: person(), Entity: "app.Robot", Most: 10})
	require.NoError(t, err)
	require.Equal(t, []pdid.Id{robot}, ids)

	f = &fake{lookup: func(*v1.LookupResourcesRequest) []*v1.LookupResourcesResponse {
		cell := pdid.New(cellDomain)
		return found(strings.ToUpper(cell.String()), strings.ReplaceAll(cell.String(), "-", ""))
	}}
	of, err := adapter(t, f, options()).Sets("app.Cell", relationspicedb.SetsOptions{})
	require.NoError(t, err)
	vs, _, err := of(frame.Into(context.Background(), person()))
	require.NoError(t, err)
	require.Empty(t, vs, "and neither does Sets")
}

// Each Sets is its own in a call's memo: one relaxed and one fully
// consistent, or the same of two adapters, are two lookups.
func TestSetsAreRememberedByWhichSetsAsked(t *testing.T) {
	f := &fake{}
	a := adapter(t, f, options())
	relaxed, err := a.Sets("app.Cell", relationspicedb.SetsOptions{Reads: relationspicedb.MinimizeLatency})
	require.NoError(t, err)
	strict, err := a.Sets("app.Cell", relationspicedb.SetsOptions{})
	require.NoError(t, err)
	ctx := relationspicedb.Remember(frame.Into(context.Background(), person()))
	for _, of := range []frame.Sets{relaxed, strict, relaxed, strict} {
		_, _, err := of(ctx)
		require.NoError(t, err)
	}
	require.Len(t, f.lookups, 2)
	require.True(t, f.lookups[1].GetConsistency().GetFullyConsistent(), "the strict one asked for itself")

	g := &fake{}
	o := options()
	o.Prefix = "other"
	other, err := adapter(t, g, o).Sets("app.Cell", relationspicedb.SetsOptions{})
	require.NoError(t, err)
	_, _, err = other(ctx)
	require.NoError(t, err)
	require.Len(t, g.lookups, 1, "another adapter's engine is asked, not this one's answer kept")
}

func TestASubjectOverrideIsNeverTheWildcard(t *testing.T) {
	f := grants("robot#read")
	o := options()
	o.Subject = func(*frame.Frame) (string, string, bool) { return "holder", "*", true }
	a := adapter(t, f, o)
	_, err := a.Check(context.Background(), relation.Query{Frame: person(), Items: []relation.Item{read(pdid.New(robotDomain))}})
	require.ErrorContains(t, err, "wildcard")
	_, _, err = a.Readable(context.Background(), relation.Listing{Frame: person(), Entity: "app.Robot"})
	require.ErrorContains(t, err, "wildcard")
	require.Empty(t, f.checks)
	require.Empty(t, f.lookups)
}

// No two entities share an engine type among any this can name: the ones it
// decides, their parents, and the callers.
func TestNewRefusesTwoEntitiesOfOneTypeAnywhere(t *testing.T) {
	for _, tc := range []struct {
		what string
		o    relationspicedb.Options
	}{
		{"a parent and a decided one", relationspicedb.Options{Names: names(), Entities: []string{"app.Robot", "app.Holder"}, Types: map[string]string{"app.Holder": "cell"}}},
		{"a subject and a decided one", relationspicedb.Options{Names: names(), Entities: []string{"app.Robot"}, Types: map[string]string{"app.Holder": "robot"}}},
		{"a subject and a parent", relationspicedb.Options{Names: names(), Entities: []string{"app.Robot"}, Types: map[string]string{"app.Holder": "tenant"}}},
	} {
		t.Run(tc.what, func(t *testing.T) {
			_, err := relationspicedb.New(&fake{}, tc.o)
			require.ErrorContains(t, err, "are both")
		})
	}
}
