package cmd_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/config/searchtest"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/search"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/cmd"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// What an index kept from the queue holds through the sequences that used to
// leave it wrong for good (payday#379): a row put back while the loop read it
// erased, or under a loop whose clock runs ahead; a fill that read what was
// then erased; a put on its way across a reindex's Begin; and a deployment
// that ran with no engine for a while.

// readThen is rows that do something once, right after a read: what a
// write committing while the loop reads looks like from the loop.
type readThen struct {
	search.Rows
	allOf string
	once  sync.Once
	do    func(stampedBefore time.Time)
}

func (r *readThen) Read(ctx context.Context, typ string, ids []pdid.Id) ([]search.Row, error) {
	at := time.Now().UTC().Truncate(time.Microsecond)
	vs, err := r.Rows.Read(ctx, typ, ids)
	if r.allOf == "" {
		r.once.Do(func() { r.do(at) })
	}
	return vs, err
}

func (r *readThen) All(ctx context.Context, typ string, after pdid.Id, n int) ([]search.Row, error) {
	vs, err := r.Rows.All(ctx, typ, after, n)
	if r.allOf == typ {
		r.once.Do(func() { r.do(time.Time{}) })
	}
	return vs, err
}

// TestIndexARowPutBackWhileTheLoopReadsItErasedIsFound: the loop reads the row
// erased, the row is put back -- stamped before the loop's read ended -- and
// the loop writes its removal after; the put of the row put back is past the
// removal, which is versioned by the row alone, and the row is found.
func TestIndexARowPutBackWhileTheLoopReadsItErasedIsFound(t *testing.T) {
	x := require.New(t)
	b, ctx, e := keptIndex(t)
	v, err := b.Walled.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "zz-back",
	}.Build())
	x.NoError(err)
	id := idOf(t, v.GetId())
	drain(t, ctx, *b.Index)
	_, err = b.Walled.Robot().Erase(b.as(ctx), app.RobotRef_builder{Id: v.GetId()}.Build())
	x.NoError(err)

	loop := *b.Index
	loop.Rows = &readThen{Rows: b.Index.Rows, do: func(stamped time.Time) {
		x.NoError(b.Ent.Robot.UpdateOneId(id.Uuid()).ClearDateErased().SetDateUpdated(stamped).Exec(ctx))
		_, err := pd.Record(b.as(ctx), b.Ent, b.Contents, "/test/Restore", []pdid.Id{id})
		x.NoError(err)
	}}
	drain(t, ctx, loop)
	drain(t, ctx, *b.Index)
	x.Zero(inQueue(t, ctx, b))

	_, err = b.Walled.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: v.GetId()}.Build()}.Build())
	x.NoError(err, "the row is restored and readable")
	srv, err := b.Resources(ctx, cmd0)
	x.NoError(err)
	res, err := srv.Search(b.as(ctx), searchFor("zz-back"))
	x.NoError(err)
	x.Equal([]string{"zz-back"}, foundNames(t, res))
	_, ok := e.Doc("robot", id)
	x.True(ok, "a restored row is in the index after the queue is drained")
}

// TestIndexARowPutBackUnderALoopWhoseClockRunsAheadIsFound: the removal is not
// versioned by the loop's clock, so a row put back after it, stamped by its
// writer, is put past it.
func TestIndexARowPutBackUnderALoopWhoseClockRunsAheadIsFound(t *testing.T) {
	x := require.New(t)
	b, ctx, e := keptIndex(t)
	v, err := b.Walled.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "zz-back",
	}.Build())
	x.NoError(err)
	id := idOf(t, v.GetId())
	loop := *b.Index
	loop.Now = func() time.Time { return time.Now().Add(50 * time.Millisecond) }
	drain(t, ctx, loop)
	_, err = b.Walled.Robot().Erase(b.as(ctx), app.RobotRef_builder{Id: v.GetId()}.Build())
	x.NoError(err)
	drain(t, ctx, loop)

	x.NoError(b.Ent.Robot.UpdateOneId(id.Uuid()).ClearDateErased().SetDateUpdated(time.Now().UTC().Truncate(time.Microsecond)).Exec(ctx))
	_, err = pd.Record(b.as(ctx), b.Ent, b.Contents, "/test/Restore", []pdid.Id{id})
	x.NoError(err)
	drain(t, ctx, loop)
	_, ok := e.Doc("robot", id)
	x.True(ok, "restored after the removal was written, stamped anew")
}

// TestIndexACallerCannotChooseAVersion: a Patch that hands a `date_updated` of
// its own does not make the row's document older than what the index holds.
func TestIndexACallerCannotChooseAVersion(t *testing.T) {
	x := require.New(t)
	b, ctx, e := keptIndex(t)
	m, err := b.Walled.Machine().Add(b.as(ctx), app.MachineAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "m-old",
	}.Build())
	x.NoError(err)
	drain(t, ctx, *b.Index)
	old := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	p, err := b.Walled.Machine().Patch(b.as(ctx), app.MachinePatchRequest_builder{
		Ref: app.MachineRef_builder{Id: m.GetId()}.Build(), Alias: new("m-new"), DateUpdated: timestamppb.New(old),
	}.Build())
	if err != nil {
		// Refused: a caller chooses no version.
		return
	}
	x.True(p.GetDateUpdated().AsTime().After(m.GetDateUpdated().AsTime()), "stamped anew, and not as asked")
	drain(t, ctx, *b.Index)
	d, ok := e.Doc("machine", idOf(t, m.GetId()))
	x.True(ok)
	x.Contains(texts(d), "m-new", "the document is of the row as it is")
}

// TestReindexAFillDoesNotOutliveATenantErasedWhole: a fill reads a page of a
// tenant's rows, the tenant is taken out whole and its line done -- while the
// fill runs, so it is kept -- and the fill writes the page; after the swap the
// loop does the line again, against the new index, which takes the tenant's
// documents out; and the line goes once past its grace.
func TestReindexAFillDoesNotOutliveATenantErasedWhole(t *testing.T) {
	x := require.New(t)
	b, ctx, e := keptIndex(t)
	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	x.NoError(err)
	theirs := idOf(t, other.GetId())
	ids := []pdid.Id{}
	for _, alias := range []string{"zz-a", "zz-b"} {
		v, err := b.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{
			Tenant: app.TenantRef_builder{Id: theirs.Bytes()}.Build(), Alias: alias, Keeper: "Ada Lovelace",
		}.Build())
		x.NoError(err)
		ids = append(ids, idOf(t, v.GetId()))
	}
	drain(t, ctx, *b.Index)

	re := *b.Index
	re.Rows = &readThen{Rows: b.Index.Rows, allOf: "robot", do: func(time.Time) {
		for _, id := range ids {
			x.NoError(b.Ent.Robot.DeleteOneId(id.Uuid()).Exec(ctx))
		}
		x.NoError(pd.SearchTenantErased(ctx, b.Ent, b.Contents, theirs))
		drain(t, ctx, *b.Index)
	}}
	_, err = re.Reindex(ctx)
	x.NoError(err)
	_, ok := e.Doc("robot", ids[0])
	x.True(ok, "swapped in with the page the fill read before the tenant went")
	drain(t, ctx, *b.Index)
	x.Equal(1, inQueue(t, ctx, b), "the tenant's line, within its grace")
	later := *b.Index
	later.Now = func() time.Time { return time.Now().Add(search.DefaultIndexGrace) }
	drain(t, ctx, later)
	x.Zero(inQueue(t, ctx, b), "and taken out past it")
	for _, id := range ids {
		d, ok := e.Doc("robot", id)
		x.False(ok, "a robot of a tenant erased whole has no document: %v", texts(d))
	}
}

// TestReindexAPutOnItsWayAcrossBeginIsRemoved: a pass reads a row and is held
// before it writes; the row is erased hard and its removal written to the one
// index there is; a reindex begins, and the held put -- beginning after it --
// reaches the new index, which never saw the removal. The removal's line,
// within its grace, is done again after the swap, and the row has no document.
func TestReindexAPutOnItsWayAcrossBeginIsRemoved(t *testing.T) {
	x := require.New(t)
	b, ctx, e := keptIndex(t)
	v, err := b.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "zz-gone", Keeper: "Ada Lovelace",
	}.Build())
	x.NoError(err)
	id := idOf(t, v.GetId())
	drain(t, ctx, *b.Index)
	_, err = pd.Record(b.as(ctx), b.Ent, b.Contents, "/test/Touch", []pdid.Id{id})
	x.NoError(err)

	held, release := make(chan struct{}), make(chan struct{})
	slow := *b.Index
	slow.Engine = holdingEngine{Engine: e, held: held, release: release}
	done := make(chan error, 1)
	go func() { _, err := slow.Pass(ctx); done <- err }()
	<-held

	x.NoError(b.Ent.Robot.DeleteOneId(id.Uuid()).Exec(ctx))
	_, err = pd.RecordErased(b.as(ctx), b.Ent, b.Contents, "/test/Forget", []pdid.Id{id})
	x.NoError(err)
	drain(t, ctx, *b.Index)

	in, fill := holdFill(e)
	re := make(chan error, 1)
	go func() { _, err := b.Index.Reindex(ctx); re <- err }()
	<-in
	close(release)
	x.NoError(<-done)
	close(fill)
	x.NoError(<-re)
	_, ok := e.Doc("robot", id)
	x.True(ok, "swapped in with the late put")
	drain(t, ctx, *b.Index)
	d, ok := e.Doc("robot", id)
	x.False(ok, "a row erased hard has no document: %v", texts(d))
}

// TestIndexAnEngineNamedAgainMakesWhatItMissed: a deployment that names an
// engine, then none for a while -- in which a person is forgotten and a row
// written, and no line is -- and then the engine again: the one line a server
// with no engine leaves says the index missed writes, and the loop makes the
// index again before anything else.
func TestIndexAnEngineNamedAgainMakesWhatItMissed(t *testing.T) {
	x := require.New(t)
	e := pdtest.NewSearchEngine(t)
	db := dbOf(t)
	named := searchtest.Named(t, e)
	mem := config.WatchConfig{Broker: config.BrokerMemory}
	on, ctx := buildFrom(t, cmd.Config{Db: db, Watch: mem, Search: named})
	_, err := on.Index.Reindex(ctx)
	x.NoError(err)
	v, err := on.Walled.Robot().Add(on.as(ctx), app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: on.Tenant.Bytes()}.Build(), Alias: "zz-forgotten", Keeper: "Ada Lovelace",
	}.Build())
	x.NoError(err)
	gone := idOf(t, v.GetId())
	drain(t, ctx, *on.Index)
	begun := e.Begun()

	off, _ := buildFrom(t, cmd.Config{Db: db, Watch: mem})
	x.Nil(off.Index)
	// What `serve` does as it starts, once the schema is there.
	x.NoError(pd.SearchUnkept(ctx, off.Ent, off.Contents))
	x.NoError(off.Ent.Robot.DeleteOneId(gone.Uuid()).Exec(ctx))
	_, err = pd.RecordErased(off.as(ctx), off.Ent, off.Contents, "/test/Forget", []pdid.Id{gone})
	x.NoError(err)
	_, err = off.Walled.Robot().Add(off.as(ctx), app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: off.Tenant.Bytes()}.Build(), Alias: "zz-new",
	}.Build())
	x.NoError(err)
	x.Equal(1, inQueue(t, ctx, off), "the one line saying the index missed writes, and none for them")

	again, _ := buildFrom(t, cmd.Config{Db: db, Watch: mem, Search: named})
	stop := spinIndex(t, ctx, again)
	time.Sleep(300 * time.Millisecond)
	stop()

	srv, err := again.Resources(ctx, cmd0)
	x.NoError(err)
	res, err := srv.Search(again.as(ctx), searchFor("zz-new"))
	x.NoError(err)
	d, kept := e.Doc("robot", gone)
	x.Greater(e.Begun(), begun, "made again")
	x.Zero(inQueue(t, ctx, again), "and the line taken out")
	x.False(kept, "a person forgotten while no engine was named is not in the index: %v", texts(d))
	x.Equal([]string{"zz-new"}, foundNames(t, res), "a row written while no engine was named is found")
}

// TestIndexOneLineSaysTheEngineMissedWrites: a deployment that never names an
// engine holds one line saying so however often its servers start, and however
// many start at once -- the database keeps it to one row, at one key -- and one
// that names an engine writes none.
func TestIndexOneLineSaysTheEngineMissedWrites(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	x.False(b.Contents.Search)

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { x.NoError(pd.SearchUnkept(ctx, b.Ent, b.Contents)) })
	}
	wg.Wait()
	x.NoError(pd.SearchUnkept(ctx, b.Ent, b.Contents))
	vs, err := pd.SearchQueue(b.Ent).Oldest(ctx, pdid.Nil, 10)
	x.NoError(err)
	x.Len(vs, 1)
	x.Equal(search.StaleEverything, vs[0].Kind)
	x.Equal(pdid.None(pd.SearchStaleDomain), vs[0].Id, "at the least key, which comes before every line")

	on, onCtx, _ := keptIndex(t)
	x.NoError(pd.SearchUnkept(onCtx, on.Ent, on.Contents))
	x.Zero(inQueue(t, onCtx, on))
}
