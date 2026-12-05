package cmd_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/lesomnus/protobuf-patch/patchpb"
	"github.com/lesomnus/z"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/config/searchtest"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/resource"
	"github.com/lesomnus/payday/search"
	"github.com/lesomnus/payday/spin"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/cmd"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// The index kept from the queue (payday#379): what this app's own writes, by
// every path they take, leave in an engine once the loop has taken their
// lines -- pdtest's engine, named in configuration as a deployment names one.

// keptIndex builds the app as a deployment that names an engine, and runs
// the loop until the queue is empty, so a test starts from the seed indexed
// and nothing handed to the engine yet.
func keptIndex(t *testing.T) (*built, context.Context, *pdtest.SearchEngine) {
	t.Helper()
	e := pdtest.NewSearchEngine(t)
	b, ctx := buildFrom(t, cmd.Config{
		Db:     dbOf(t),
		Watch:  config.WatchConfig{Broker: config.BrokerMemory},
		Search: searchtest.Named(t, e),
	})
	require.NotNil(t, b.Index, "a deployment that names an engine keeps its index")
	require.Same(t, e, b.SearchEngine())
	drain(t, ctx, *b.Index)
	e.Reset()
	return b, ctx, e
}

// drain runs passes of `x` until no line is due on its queue's clock, and
// answers how many lines they took out.
func drain(t *testing.T, ctx context.Context, x search.Indexer) int {
	t.Helper()
	n := 0
	for {
		m, err := x.Pass(ctx)
		require.NoError(t, err)
		n += m
		now, err := x.Queue.Now(ctx)
		require.NoError(t, err)
		vs, err := x.Queue.Due(ctx, now, 1)
		require.NoError(t, err)
		if len(vs) == 0 {
			return n
		}
	}
}

// ahead is a queue read as it will be `by` from now: its clock, which is the
// database's, `by` ahead -- the loop as it is that much later, which is how a
// test is past a grace without waiting it. The loop's own clock is not what
// would do it: nothing the queue holds is on that.
type ahead struct {
	search.Queue
	by time.Duration
}

func (q ahead) Now(ctx context.Context) (time.Time, error) {
	now, err := q.Queue.Now(ctx)
	return now.Add(q.by), err
}

// pastGrace is `x` with its queue read past the grace a removal's line is put
// off by: what writes each removal once more and takes its line out, as the
// loop does a few minutes later.
func pastGrace(x search.Indexer) search.Indexer {
	x.Queue = ahead{x.Queue, search.DefaultIndexGrace}
	return x
}

// drained is `x` drained now and once more past the grace: the queue whole,
// each removal written twice.
func drained(t *testing.T, ctx context.Context, x search.Indexer) int {
	t.Helper()
	return drain(t, ctx, x) + drain(t, ctx, pastGrace(x))
}

func inQueue(t *testing.T, ctx context.Context, b *built) int {
	t.Helper()
	return b.Ent.SearchStale.Query().CountX(ctx)
}

// texts is what a document says, a line each.
func texts(d search.Doc) []string {
	out := []string{}
	for _, l := range d.Lines {
		out = append(out, l.Text)
	}
	return out
}

// TestIndexAWriteReachesTheEngineInOnePass: a committed write is a line, and
// one pass later its document, at the row's version, with the line taken out;
// a second pass does nothing.
func TestIndexAWriteReachesTheEngineInOnePass(t *testing.T) {
	x := require.New(t)
	b, ctx, e := keptIndex(t)

	v, err := b.Walled.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "arm-01", Keeper: "Ada",
	}.Build())
	x.NoError(err)
	id := idOf(t, v.GetId())
	x.Equal(1, inQueue(t, ctx, b))
	_, ok := e.Doc("robot", id)
	x.False(ok, "nothing before the pass")

	n, err := b.Index.Pass(ctx)
	x.NoError(err)
	x.Equal(1, n)
	d, ok := e.Doc("robot", id)
	x.True(ok)
	x.Equal([]string{"arm-01", "ada"}, texts(d), "the keeper, who is a person, is found by name")
	x.Equal(b.Tenant, d.Tenant)
	x.Equal(v.GetDateUpdated().AsTime(), d.Version, "the row's own version")
	x.Zero(inQueue(t, ctx, b))

	e.Reset()
	n, err = b.Index.Pass(ctx)
	x.NoError(err)
	x.Zero(n)
	x.Empty(e.Ops())
}

// TestIndexEveryWritePathEndsInTheRightDocument: Add, AddMany, Patch (a
// cleared keeper is no longer found by the old name), Apply, an RPC of the
// app's own, a soft Erase and a hard one, a write beneath the servers put on
// the trail with `pd.Record`, a row removed and `pd.RecordErased`; of an
// entity with no version, one in no tenant, the tenant itself, and one with
// no List. An erased row is in the index exactly when its Get answers it.
func TestIndexEveryWritePathEndsInTheRightDocument(t *testing.T) {
	x := require.New(t)
	b, ctx, e := keptIndex(t)
	as := b.as(ctx)
	tenant := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()
	pass := func() { t.Helper(); drain(t, ctx, *b.Index) }
	has := func(typ string, id pdid.Id) []string {
		t.Helper()
		d, ok := e.Doc(typ, id)
		if !ok {
			return nil
		}
		return texts(d)
	}
	srv, err := b.Resources(ctx, cmd0)
	x.NoError(err)
	found := func(q string) []string {
		t.Helper()
		res, err := srv.Search(as, searchFor(q))
		x.NoError(err)
		x.NotEmpty(e.TakeQueries(), "answered by the index, and not by the Lists")
		return foundNames(t, res)
	}

	r, err := b.Walled.Robot().Add(as, app.RobotAddRequest_builder{Tenant: tenant, Alias: "arm-01", Keeper: "Ada"}.Build())
	x.NoError(err)
	rid := idOf(t, r.GetId())
	many, err := b.Walled.Robot().AddMany(as, robots(b.Tenant, "arm-02", "arm-03"))
	x.NoError(err)
	pass()
	x.Equal([]string{"arm-01", "ada"}, has("robot", rid), "Add")
	for _, v := range many.GetItems() {
		x.NotNil(has("robot", idOf(t, v.GetId())), "AddMany")
	}
	x.Equal([]string{"arm-01"}, found("ada"))

	_, err = b.Walled.Robot().Patch(as, app.RobotPatchRequest_builder{
		Ref: app.RobotRef_builder{Id: r.GetId()}.Build(), Keeper: z.Ptr(""), DateUpdatedForce: new(true),
	}.Build())
	x.NoError(err)
	pass()
	x.Equal([]string{"arm-01"}, has("robot", rid), "Patch: the cleared keeper has no line")
	x.Empty(found("ada"), "and the old name finds it no more")

	_, err = b.Walled.Robot().Apply(as, app.RobotApplyRequest_builder{
		Ref: app.RobotRef_builder{Id: r.GetId()}.Build(),
		Patch: patchpb.Patch_builder{
			MessageType: proto.String("app.Robot"),
			Delta: patchpb.Delta_builder{Entries: []*patchpb.Entry{patchpb.Entry_builder{
				Targets: patchpb.Targets_builder{Selectors: []*patchpb.Selector{
					patchpb.Selector_builder{Key: patchpb.Key_builder{Field: patchpb.Field_builder{Name: proto.String("alias")}.Build()}.Build()}.Build(),
				}}.Build(),
				Assign: patchpb.Assign_builder{Value: patchpb.Value_builder{S: proto.String("arm-11")}.Build()}.Build(),
			}.Build()}}.Build(),
		}.Build(),
	}.Build())
	x.NoError(err)
	pass()
	x.Equal([]string{"arm-11"}, has("robot", rid), "Apply")

	cell, err := b.Ungated.Cell().Add(ctx, app.CellAddRequest_builder{Tenant: tenant, Alias: "floor-1"}.Build())
	x.NoError(err)
	before, _ := e.Doc("robot", rid)
	_, err = b.Walled.Robot().Move(as, app.RobotMoveRequest_builder{
		Ref: app.RobotRef_builder{Id: r.GetId()}.Build(), To: app.CellRef_builder{Id: cell.GetId()}.Build(),
	}.Build())
	x.NoError(err)
	pass()
	after, _ := e.Doc("robot", rid)
	x.True(after.Version.After(before.Version), "Move, an RPC of the app's own: a later version")

	// Beneath the servers, and put on the trail: the document follows.
	at := time.Now().UTC().Truncate(time.Microsecond)
	x.NoError(b.Ent.Robot.UpdateOneId(rid.Uuid()).SetAlias("arm-21").SetDateUpdated(at).Exec(ctx))
	_, err = pd.Record(as, b.Ent, b.Contents, "/test/Fix", []pdid.Id{rid})
	x.NoError(err)
	pass()
	x.Equal([]string{"arm-21"}, has("robot", rid), "pd.Record")

	// Erased softly: no Get answers it, and no document holds it.
	_, err = b.Walled.Robot().Erase(as, app.RobotRef_builder{Id: r.GetId()}.Build())
	x.NoError(err)
	pass()
	x.Nil(has("robot", rid), "a soft Erase")
	_, err = b.Ungated.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: r.GetId()}.Build()}.Build())
	x.Equal(codes.NotFound, status.Code(err), "as its Get answers")

	// Removed beneath the servers, and said so.
	gone := idOf(t, many.GetItems()[0].GetId())
	x.NoError(b.Ent.Robot.DeleteOneId(gone.Uuid()).Exec(ctx))
	_, err = pd.RecordErased(as, b.Ent, b.Contents, "/test/Forget", []pdid.Id{gone})
	x.NoError(err)
	pass()
	x.Nil(has("robot", gone), "pd.RecordErased")

	// Erased hard.
	rd, err := b.Walled.Reading().Add(as, reading(many.GetItems()[1].GetId(), 21))
	x.NoError(err)
	pass()
	x.NotNil(has("reading", idOf(t, rd.GetId())))
	_, err = b.Walled.Reading().Erase(as, app.ReadingRef_builder{Id: rd.GetId()}.Build())
	x.NoError(err)
	pass()
	x.Nil(has("reading", idOf(t, rd.GetId())), "a hard Erase")

	// No version, two steps from its tenant; in no tenant; the tenant; no List.
	j, err := b.Ungated.Joint().Add(ctx, app.JointAddRequest_builder{Robot: app.RobotRef_builder{Id: many.GetItems()[1].GetId()}.Build(), Alias: "elbow"}.Build())
	x.NoError(err)
	th, err := b.Ungated.Thing().Add(ctx, app.ThingAddRequest_builder{Alias: "bolt"}.Build())
	x.NoError(err)
	m, err := b.Walled.Machine().Add(as, app.MachineAddRequest_builder{Tenant: tenant, Alias: "press", Model: "PX-1"}.Build())
	x.NoError(err)
	_, err = b.Ungated.Tenant().Patch(ctx, app.TenantPatchRequest_builder{Ref: tenant, Name: z.Ptr("Acme Works"), DateUpdatedForce: new(true)}.Build())
	x.NoError(err)
	pass()
	jd, ok := e.Doc("joint", idOf(t, j.GetId()))
	x.True(ok)
	x.Equal(b.Tenant, jd.Tenant, "its robot's tenant")
	x.False(jd.Version.IsZero(), "versioned when it was read")
	td, ok := e.Doc("thing", idOf(t, th.GetId()))
	x.True(ok)
	x.Equal(pdid.Nil, td.Tenant)
	x.Contains(has("tenant", b.Tenant), "acme works")
	x.Contains(has("machine", idOf(t, m.GetId())), "px-1")

	_, err = b.Ungated.Joint().Erase(ctx, app.JointRef_builder{Id: j.GetId()}.Build())
	x.NoError(err)
	_, err = b.Ungated.Thing().Erase(ctx, app.ThingRef_builder{Id: th.GetId()}.Build())
	x.NoError(err)
	pass()
	x.Nil(has("joint", idOf(t, j.GetId())), "erased softly, with no version")
	x.Nil(has("thing", idOf(t, th.GetId())), "erased softly, in no tenant")
	x.NotZero(inQueue(t, ctx, b), "the removals' lines, put off for their grace")
	drain(t, ctx, pastGrace(*b.Index))
	x.Zero(inQueue(t, ctx, b))
}

// TestIndexAnOlderReadNeverReplacesANewerOne: driven by hand -- one loop reads
// a robot and is held before it writes; the robot is patched; a second loop
// over the same queue reads it and writes; the first then writes what it read
// -- and the engine holds what the second read. The same for a robot erased
// in between. And the same batch done twice, and two loops at once, leave the
// index one loop leaves.
func TestIndexAnOlderReadNeverReplacesANewerOne(t *testing.T) {
	for _, then := range []struct {
		what string
		do   func(b *built, ctx context.Context, ref *app.RobotRef) error
		want func(x *require.Assertions, d search.Doc, ok bool)
	}{
		{"patched", func(b *built, ctx context.Context, ref *app.RobotRef) error {
			_, err := b.Walled.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: ref, Keeper: z.Ptr("Grace"), DateUpdatedForce: new(true)}.Build())
			return err
		}, func(x *require.Assertions, d search.Doc, ok bool) {
			x.True(ok)
			x.Equal([]string{"arm-01", "grace"}, texts(d))
		}},
		{"erased", func(b *built, ctx context.Context, ref *app.RobotRef) error {
			_, err := b.Walled.Robot().Erase(b.as(ctx), ref)
			return err
		}, func(x *require.Assertions, _ search.Doc, ok bool) {
			x.False(ok, "a put read before the erase does not bring the row back")
		}},
	} {
		t.Run(then.what, func(t *testing.T) {
			x := require.New(t)
			b, ctx, e := keptIndex(t)
			v, err := b.Walled.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{
				Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "arm-01", Keeper: "Ada",
			}.Build())
			x.NoError(err)

			held, release := make(chan struct{}), make(chan struct{})
			first := *b.Index
			first.Engine = holdingEngine{Engine: e, held: held, release: release}
			done := make(chan error, 1)
			go func() {
				_, err := first.Pass(ctx)
				done <- err
			}()
			<-held

			x.NoError(then.do(b, ctx, app.RobotRef_builder{Id: v.GetId()}.Build()))
			second := search.Indexer{Queue: pd.SearchQueue(b.Ent), Rows: pd.SearchRows(b.Ent), Engine: e}
			_, err = second.Pass(ctx)
			x.NoError(err)

			close(release)
			x.NoError(<-done)
			d, ok := e.Doc("robot", idOf(t, v.GetId()))
			then.want(x, d, ok)
		})
	}

	t.Run("the same batch twice, and two loops at once", func(t *testing.T) {
		x := require.New(t)
		b, ctx, e := keptIndex(t)
		ids := []pdid.Id{}
		for i := range 30 {
			v, err := b.Walled.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{
				Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: fmt.Sprintf("arm-%02d", i),
			}.Build())
			x.NoError(err)
			ids = append(ids, idOf(t, v.GetId()))
			if i%3 == 0 {
				_, err = b.Walled.Robot().Erase(b.as(ctx), app.RobotRef_builder{Id: v.GetId()}.Build())
				x.NoError(err)
			}
		}

		other := *b.Index
		other.Batch = 7
		var wg sync.WaitGroup
		errs := make(chan error, 2)
		for _, l := range []search.Indexer{*b.Index, other} {
			wg.Go(func() {
				for {
					n, err := l.Pass(ctx)
					if err != nil {
						errs <- err
						return
					}
					if n == 0 {
						return
					}
				}
			})
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			x.NoError(err)
		}
		x.Equal(20, inQueue(t, ctx, b), "the ten erased robots' lines, an Add and an Erase each, within their grace")
		want := e.Docs()

		_, err := pd.Record(b.as(ctx), b.Ent, b.Contents, "/test/Again", ids)
		x.NoError(err)
		drain(t, ctx, *b.Index)
		x.Equal(want, e.Docs(), "the same rows again")
		x.Len(want, 20+1, "twenty robots and the tenant")
	})
}

// holdingEngine is an engine whose first write waits until it is let go,
// having said it is waiting.
type holdingEngine struct {
	search.Engine
	held, release chan struct{}
}

func (h holdingEngine) Write(ctx context.Context, ops []search.Op) error {
	close(h.held)
	<-h.release
	return h.Engine.Write(ctx, ops)
}

// TestIndexWhileTheEngineIsDown: writes to the database succeed and their
// lines wait; a search is Unavailable; the loop goes on; and once the engine
// answers, the queue drains and a search finds what was written.
func TestIndexWhileTheEngineIsDown(t *testing.T) {
	x := require.New(t)
	b, ctx, e := keptIndex(t)
	srv, err := b.Resources(ctx, cmd0)
	x.NoError(err)
	e.Fail(errors.New("connection refused"))

	for _, alias := range []string{"arm-01", "arm-02"} {
		_, err := b.Walled.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{
			Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: alias,
		}.Build())
		x.NoError(err, "a write does not wait on the engine")
	}
	x.Equal(2, inQueue(t, ctx, b))

	loop := *b.Index
	loop.Every, loop.Retry = time.Millisecond, time.Millisecond
	ctx, cancel := context.WithCancel(ctx)
	ended := make(chan error, 1)
	go func() { ended <- spin.Run(ctx, slices.Values([]any{loop})) }()

	e.TakeQueries()
	_, err = srv.Search(b.as(ctx), searchFor("arm"))
	x.Equal(codes.Unavailable, status.Code(err), "a search the engine cannot answer")
	x.Len(e.TakeQueries(), 1, "asked once, and not again in rounds")
	time.Sleep(50 * time.Millisecond)
	x.Equal(2, inQueue(t, ctx, b), "the lines wait")
	select {
	case err := <-ended:
		t.Fatalf("the loop ended: %v", err)
	default:
	}

	e.Heal()
	x.Eventually(func() bool { return inQueue(t, ctx, b) == 0 }, 10*time.Second, time.Millisecond)
	e.TakeQueries()
	res, err := srv.Search(b.as(ctx), searchFor("arm"))
	x.NoError(err)
	x.Equal([]string{"arm-01", "arm-02"}, foundNames(t, res))
	x.NotEmpty(e.TakeQueries(), "found by the index")

	cancel()
	x.NoError(<-ended)
}

// TestIndexAWholeTenant: a tenant taken out is every document of it gone and
// another tenant's kept; with an engine that cannot do that, the line is taken
// out and the documents stay; a tenant put back is every row of it written
// again.
func TestIndexAWholeTenant(t *testing.T) {
	x := require.New(t)
	b, ctx, e := keptIndex(t)
	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	x.NoError(err)
	theirs := idOf(t, other.GetId())
	for i, tenant := range []pdid.Id{b.Tenant, theirs, b.Tenant, theirs} {
		b.robot(t, ctx, tenant, fmt.Sprintf("arm-%d", i))
	}
	drain(t, ctx, *b.Index)
	in := func(tenant pdid.Id) int {
		n := 0
		for _, d := range e.Docs() {
			if d.Tenant == tenant {
				n++
			}
		}
		return n
	}
	x.Equal(3, in(theirs), "the tenant and two robots")
	mine := in(b.Tenant)

	// Lines the app writes in the transactions that take a tenant out and
	// put it back; the rows are left where they are, which is what the loop
	// reads them back from.
	cannot := *b.Index
	cannot.Engine = struct{ search.Engine }{e}
	x.NoError(pd.SearchTenantErased(ctx, b.Ent, b.Contents, theirs))
	drain(t, ctx, cannot)
	x.Equal(3, in(theirs), "an engine that can neither remove a tenant nor reindex: its documents stay")
	x.Equal(1, inQueue(t, ctx, b), "and the line is put off in the queue")

	x.NoError(pd.SearchTenantErased(ctx, b.Ent, b.Contents, theirs))
	drain(t, ctx, *b.Index)
	x.Zero(in(theirs))
	x.Equal(mine, in(b.Tenant), "another tenant's are kept")

	x.NoError(pd.SearchTenantRestored(ctx, b.Ent, b.Contents, theirs))
	drain(t, ctx, *b.Index)
	x.Equal(3, in(theirs), "every row of it again")
}

// TestIndexMadeAgainFromTheRowsAnswersAsBefore: an index cleared, and every
// searched row queued again by hand, answers every search as it did.
func TestIndexMadeAgainFromTheRowsAnswersAsBefore(t *testing.T) {
	x := require.New(t)
	b, ctx, e := keptIndex(t)
	for _, alias := range []string{"arm-01", "arm-02", "lift-01"} {
		b.robot(t, ctx, b.Tenant, alias)
	}
	_, err := b.Ungated.Thing().Add(ctx, app.ThingAddRequest_builder{Alias: "armature"}.Build())
	x.NoError(err)
	drain(t, ctx, *b.Index)

	srv, err := b.Resources(ctx, cmd0)
	x.NoError(err)
	ask := func() [][]string {
		out := [][]string{}
		for _, q := range []string{"arm", "lift", "acme", "a"} {
			res, err := srv.Search(b.as(ctx), searchFor(q))
			x.NoError(err)
			x.NotEmpty(e.TakeQueries(), "answered by the index, and not by the Lists")
			out = append(out, foundNames(t, res))
		}
		return out
	}
	before := ask()
	x.NotEmpty(before[0])

	e.Clear()
	x.Empty(ask()[0], "cleared")

	ids := []pdid.Id{}
	for _, typ := range pd.SearchNames.Types() {
		rows, err := pd.SearchRows(b.Ent).Tenant(ctx, typ, b.Tenant, pdid.Nil, 1000)
		x.NoError(err)
		for _, r := range rows {
			ids = append(ids, r.Doc.ID)
		}
	}
	things, err := b.Ent.Thing.Query().Ids(ctx)
	x.NoError(err)
	for _, v := range things {
		ids = append(ids, pdid.Id(v))
	}
	_, err = pd.Record(b.as(ctx), b.Ent, b.Contents, "/test/Reindex", ids)
	x.NoError(err)
	drain(t, ctx, *b.Index)
	x.Equal(before, ask())
}

// TestIndexNoEngineNoLoop: a deployment that names no engine keeps no index:
// no loop among what it spins, no engine to search, and a search that reads
// each type's List.
func TestIndexNoEngineNoLoop(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	x.Nil(b.Index)
	x.Nil(b.SearchEngine())
	for _, v := range b.Spin {
		_, ok := v.(*search.Indexer)
		x.False(ok, "an index loop with no engine")
	}

	b.robot(t, ctx, b.Tenant, "arm-01")
	x.Zero(inQueue(t, ctx, b))
	srv, err := b.Resources(ctx, cmd0)
	x.NoError(err)
	res, err := srv.Search(b.as(ctx), searchFor("arm"))
	x.NoError(err)
	x.Equal([]string{"arm-01"}, foundNames(t, res))

	k, _, _ := keptIndex(t)
	x.True(slices.ContainsFunc(k.Spin, func(v any) bool { return v == any(k.Index) }), "with one, the loop is spun")
}

// TestIndexVersions: a put is at the row's version; a row with none is at
// when it was read; a removal is past the row's last version; and a row put
// back beneath the servers at the version it was removed at stays removed,
// where one stamped with a new version comes back.
func TestIndexVersions(t *testing.T) {
	x := require.New(t)
	b, ctx, e := keptIndex(t)
	clock := t0
	loop := *b.Index
	loop.Now = func() time.Time { return clock }

	v, err := b.Walled.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "arm-01",
	}.Build())
	x.NoError(err)
	id := idOf(t, v.GetId())
	j, err := b.Ungated.Joint().Add(ctx, app.JointAddRequest_builder{Robot: app.RobotRef_builder{Id: v.GetId()}.Build(), Alias: "elbow"}.Build())
	x.NoError(err)
	drain(t, ctx, loop)
	d, _ := e.Doc("robot", id)
	x.Equal(v.GetDateUpdated().AsTime(), d.Version)
	jd, _ := e.Doc("joint", idOf(t, j.GetId()))
	x.Equal(clock, jd.Version, "no version: when it was read")

	_, err = b.Walled.Robot().Erase(b.as(ctx), app.RobotRef_builder{Id: v.GetId()}.Build())
	x.NoError(err)
	erased := b.Ent.Robot.GetX(ctx, id.Uuid())
	e.Reset()
	drain(t, ctx, loop)
	ops := e.Ops()
	x.Len(ops, 1)
	x.True(ops[0].Remove)
	x.True(ops[0].Doc.Version.After(erased.DateUpdated), "past the row's last version")
	x.True(ops[0].Doc.Version.After(*erased.DateErased))

	// Put back beneath the servers as it was before the erase: the engine
	// remembers the removal, which is later, and keeps it.
	x.NoError(b.Ent.Robot.UpdateOneId(id.Uuid()).ClearDateErased().SetDateUpdated(v.GetDateUpdated().AsTime()).Exec(ctx))
	_, err = pd.Record(b.as(ctx), b.Ent, b.Contents, "/test/Restore", []pdid.Id{id})
	x.NoError(err)
	drain(t, ctx, loop)
	_, ok := e.Doc("robot", id)
	x.False(ok, "put back at an older version than its removal")

	// Stamped anew, as a write is: back.
	x.NoError(b.Ent.Robot.UpdateOneId(id.Uuid()).SetDateUpdated(ops[0].Doc.Version.Add(time.Second)).Exec(ctx))
	_, err = pd.Record(b.as(ctx), b.Ent, b.Contents, "/test/Restore", []pdid.Id{id})
	x.NoError(err)
	drain(t, ctx, loop)
	_, ok = e.Doc("robot", id)
	x.True(ok, "put back with a version past its removal")
}

var t0 = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

// TestIndexFilledByTheLoopShowsNothingUnreadable: stage 3's rule -- whatever
// the engine answers, only rows the caller's own reads answer leave -- with
// the index filled by the loop from this app's writes rather than by hand:
// another tenant's row, a row the relations refuse, an erased row; with the
// engine honest, and lying about tenants and readable rows.
func TestIndexFilledByTheLoopShowsNothingUnreadable(t *testing.T) {
	b, ctx, e := keptIndex(t)
	w := newSearchedOn(t, b, ctx)
	w.guarded(t)
	w.robot(t, w.Tenant, "zk-mine", "")
	w.robot(t, w.other, "zk-theirs", "")
	refused := w.robot(t, w.Tenant, "zk-refused", "")
	w.rels.Refuse(refused)
	w.thing(t, "zk-thing")
	erased := w.thing(t, "zk-erased")
	drain(t, ctx, *b.Index)
	_, err := w.Ungated.Thing().Erase(w.ctx, app.ThingRef_builder{Id: erased.Bytes()}.Build())
	require.NoError(t, err)

	for _, lie := range []struct {
		what string
		tell func(*pdtest.SearchEngine)
	}{
		{"honest", func(*pdtest.SearchEngine) {}},
		{"every tenant", func(e *pdtest.SearchEngine) { e.IgnoreTenants() }},
		{"every row", func(e *pdtest.SearchEngine) { e.IgnoreReadable().IgnoreTenants() }},
	} {
		t.Run(lie.what, func(t *testing.T) {
			x := require.New(t)
			e.Honest()
			lie.tell(e)
			e.TakeQueries()
			res, err := w.server(t, w.stack, e, nil, resource.SearchLimits{}).Search(w.as(w.ctx), searchFor("zk"))
			x.NoError(err)
			x.ElementsMatch([]string{"zk-mine", "zk-thing"}, foundNames(t, res))
			x.NotEmpty(e.TakeQueries(), "answered by the index, and not by the Lists")
		})
	}

	t.Run("the erased row's document is gone once its line is taken", func(t *testing.T) {
		x := require.New(t)
		e.Honest()
		_, ok := e.Doc("thing", erased)
		x.True(ok, "still there, its line not taken yet")
		drain(t, ctx, *b.Index)
		_, ok = e.Doc("thing", erased)
		x.False(ok)
	})
}
