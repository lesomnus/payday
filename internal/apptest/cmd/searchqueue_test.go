package cmd_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/lesomnus/z"
	"github.com/protobuf-orm/ent/dialect"
	"github.com/protobuf-orm/protoc-gen-orm-ent/runtime/enttx"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/admission"
	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/config/searchtest"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/search"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/cmd"
	"github.com/lesomnus/payday/internal/apptest/internal/ent"
	"github.com/lesomnus/payday/internal/apptest/internal/ent/robot"
	"github.com/lesomnus/payday/internal/apptest/server/bare"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// The search queue (payday#379): a line for each write of a row whose search
// document is stale, in that write's transaction, and only in a deployment
// with an engine to take it. What takes it, and what an engine is written,
// are not here yet; this is what writes it and what reads it back.

// indexed builds the app as a deployment with a search engine is built, and
// takes out the lines its seed wrote -- the tenant is searched -- so that
// each test reads only its own.
func indexed(t *testing.T) (*built, context.Context) {
	t.Helper()

	b, ctx := buildFrom(t, cmd.Config{
		Db:     dbOf(t),
		Watch:  config.WatchConfig{Broker: config.BrokerMemory},
		Search: searchtest.Named(t, pdtest.NewSearchEngine(t)),
	})
	require.True(t, b.Contents.Search, "a deployment with an engine says so on its content")
	took(t, ctx, b)

	return b, ctx
}

// took is every line of the queue, oldest first, taken out: due or not, as a
// day from now sees them.
func took(t *testing.T, ctx context.Context, b *built) []search.Stale {
	t.Helper()
	x := require.New(t)

	q := pd.SearchQueue(b.Ent)
	vs, err := q.Due(ctx, time.Now().Add(24*time.Hour), 10_000)
	x.NoError(err)
	ids := make([]pdid.Id, len(vs))
	for i, v := range vs {
		ids[i] = v.Id
	}
	n, err := q.Remove(ctx, ids)
	x.NoError(err)
	x.Equal(len(ids), n)

	return vs
}

// rows is what lines say, as `type id` for a row and `kind id` otherwise, in
// the order they were taken.
func rows(vs []search.Stale) []string {
	out := make([]string, len(vs))
	for i, v := range vs {
		if v.Kind == search.StaleRow {
			out[i] = v.Type + " " + v.Object.String()
		} else {
			out[i] = v.Kind.String() + " " + v.Object.String()
		}
	}
	return out
}

func line(typ string, id []byte) string {
	return typ + " " + must(pdid.From(id)).String()
}

// TestEveryWriteOfASearchedRowIsALine: each write path a row of a searched
// entity changes by -- Add, each row of an AddMany, Patch, Apply, an erase
// soft and hard, an RPC of the app's own that writes through the sink -- is a
// line naming the row by its document's type, written in its transaction;
// and a write of an entity that declares no search is none.
func TestEveryWriteOfASearchedRowIsALine(t *testing.T) {
	x := require.New(t)
	b, ctx := indexed(t)
	walled := b.Walled
	as := b.as(ctx)
	tenant := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()

	v, err := walled.Robot().Add(as, app.RobotAddRequest_builder{Tenant: tenant, Alias: "arm-01"}.Build())
	x.NoError(err)
	vs := took(t, ctx, b)
	x.Equal([]string{line("robot", v.GetId())}, rows(vs), "Add")
	x.Equal(search.StaleRow, vs[0].Kind)
	x.False(vs[0].At.IsZero())

	many, err := walled.Robot().AddMany(as, robots(b.Tenant, "arm-02", "arm-03", "arm-04"))
	x.NoError(err)
	want := []string{}
	for _, v := range many.GetItems() {
		want = append(want, line("robot", v.GetId()))
	}
	x.Equal(want, rows(took(t, ctx, b)), "AddMany, a line a row, in the order of its rows")

	_, err = walled.Robot().Patch(as, app.RobotPatchRequest_builder{
		Ref: app.RobotRef_builder{Id: v.GetId()}.Build(), Keeper: z.Ptr("Ada"), DateUpdatedForce: new(true),
	}.Build())
	x.NoError(err)
	x.Equal([]string{line("robot", v.GetId())}, rows(took(t, ctx, b)), "Patch")

	cell, err := b.Ungated.Cell().Add(ctx, app.CellAddRequest_builder{Tenant: tenant, Alias: "floor-1"}.Build())
	x.NoError(err)
	x.Empty(took(t, ctx, b), "a Cell declares no search")

	_, err = walled.Robot().Move(as, app.RobotMoveRequest_builder{
		Ref: app.RobotRef_builder{Id: v.GetId()}.Build(),
		To:  app.CellRef_builder{Id: cell.GetId()}.Build(),
	}.Build())
	x.NoError(err)
	x.Equal([]string{line("robot", v.GetId())}, rows(took(t, ctx, b)), "Move, an RPC of the app's own, writes through the sink")

	r, err := walled.Reading().Add(as, reading(v.GetId(), 21))
	x.NoError(err)
	x.Equal([]string{line("reading", r.GetId())}, rows(took(t, ctx, b)), "a Reading's Add")

	rs, err := walled.Reading().AddMany(as, app.ReadingAddManyRequest_builder{Items: []*app.ReadingAddRequest{reading(v.GetId(), 22), reading(v.GetId(), 23)}}.Build())
	x.NoError(err)
	x.Equal([]string{line("reading", rs.GetItems()[0].GetId()), line("reading", rs.GetItems()[1].GetId())}, rows(took(t, ctx, b)))

	_, err = walled.Reading().Erase(as, app.ReadingRef_builder{Id: r.GetId()}.Build())
	x.NoError(err)
	x.Equal([]string{line("reading", r.GetId())}, rows(took(t, ctx, b)), "an erase that takes the row is a line; what takes it finds the row gone")

	_, err = b.Ungated.Tenant().Patch(ctx, app.TenantPatchRequest_builder{
		Ref: tenant, Name: z.Ptr("Acme"), DateUpdatedForce: new(true),
	}.Build())
	x.NoError(err)
	x.Equal([]string{"tenant " + b.Tenant.String()}, rows(took(t, ctx, b)), "the tenant, searched by an overlay")

	_, err = walled.Robot().Erase(as, app.RobotRef_builder{Id: v.GetId()}.Build())
	x.NoError(err)
	x.Equal([]string{line("robot", v.GetId())}, rows(took(t, ctx, b)), "an erase that stamps the row is a line")

	_, err = b.Ungated.Holder().Add(ctx, app.HolderAddRequest_builder{Tenant: tenant, Alias: "ops"}.Build())
	x.NoError(err)
	x.Empty(took(t, ctx, b), "a Holder declares no search here")

	// And the queue's own lines are written beneath the servers, so nothing
	// records them: no line of a line, and nothing on the trail about one.
	trail, err := b.Ent.Audit.Query().All(ctx)
	x.NoError(err)
	x.NotEmpty(trail)
	for _, v := range trail {
		x.NotEqual(pd.SearchStaleDomain, pdid.Id(v.ObjectId).Domain(), "a line on the trail")
	}
}

// TestAWriteThatIsNotCommittedLeavesNoLine: a write rolled back in the
// transaction of the caller that began it, an AddMany that fails partway in
// one, a write a recorder after the queue's refuses, one admission refuses,
// one the gate refuses and one the database does -- each leaves the queue as
// it was, since the line is in the write's own transaction.
func TestAWriteThatIsNotCommittedLeavesNoLine(t *testing.T) {
	b, ctx := indexed(t)
	tenant := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()

	t.Run("rolled back by its caller", func(t *testing.T) {
		x := require.New(t)

		drv, tx, err := dialect.BeginTx(ctx, b.Drv)
		x.NoError(err)
		s, err := enttx.Rebind(b.Walled, drv)
		x.NoError(err)
		_, err = s.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{Tenant: tenant, Alias: "rolled"}.Build())
		x.NoError(err)
		x.Equal(1, ent.NewClient(ent.Driver(drv)).SearchStale.Query().CountX(ctx), "written, in the caller's transaction")
		x.NoError(tx.Rollback())

		x.Empty(took(t, ctx, b))
	})

	t.Run("an AddMany that fails partway", func(t *testing.T) {
		x := require.New(t)

		b.robot(t, ctx, b.Tenant, "arm-500")
		took(t, ctx, b)
		aliases := make([]string, 501)
		for i := range aliases {
			aliases[i] = fmt.Sprintf("arm-%03d", i)
		}

		drv, tx, err := dialect.BeginTx(ctx, b.Drv)
		x.NoError(err)
		defer tx.Rollback()
		s, err := enttx.Rebind(b.Walled, drv)
		x.NoError(err)
		_, err = s.Robot().AddMany(b.as(ctx), robots(b.Tenant, aliases...))
		x.Equal(codes.AlreadyExists, status.Code(err))
		x.Error(tx.Commit())

		x.Empty(took(t, ctx, b), "the lines of the five hundred rows the first statement wrote")
	})

	t.Run("refused by a recorder after it", func(t *testing.T) {
		x := require.New(t)

		refused := errors.New("refused")
		seen := 0
		sink, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()), bare.WithRecorder(bare.Recorders{
			pd.Recorder(b.Contents),
			pd.SearchRecorder(b.Contents),
			recorderFunc(func(ctx context.Context, s bare.Server, _ bare.Change) error {
				seen = s.Db.SearchStale.Query().CountX(ctx)
				return refused
			}),
		}))
		x.NoError(err)
		_, err = sink.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{Tenant: tenant, Alias: "refused"}.Build())
		x.ErrorIs(err, refused)
		x.Equal(1, seen, "written, in the write's transaction")

		x.Empty(took(t, ctx, b))
		x.False(b.Ent.Robot.Query().Where(robot.Alias("refused")).ExistX(ctx))
	})

	t.Run("refused by admission", func(t *testing.T) {
		x := require.New(t)

		// On an app of its own: admission is installed on the ent client, and
		// would hold every write of the tests after this one to its policy.
		b, ctx := indexed(t)
		sink, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()),
			bare.WithRecorder(bare.Recorders{pd.Recorder(b.Contents), pd.SearchRecorder(b.Contents)}),
			bare.WithScope(pd.Wall()),
			pd.Admission(admission.Func(func(context.Context, admission.Call) error {
				return status.Error(codes.PermissionDenied, "not today")
			}), admission.Options{Entities: []string{"app.Robot"}}))
		x.NoError(err)
		_, err = sink.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{
			Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "unadmitted",
		}.Build())
		x.Equal(codes.PermissionDenied, status.Code(err))

		x.Empty(took(t, ctx, b))
	})

	t.Run("refused by the gate", func(t *testing.T) {
		x := require.New(t)

		_, err := b.Walled.Tenant().Add(b.as(ctx), app.TenantAddRequest_builder{Alias: "inside"}.Build())
		x.Error(err)

		x.Empty(took(t, ctx, b))
	})

	t.Run("refused by the database", func(t *testing.T) {
		x := require.New(t)

		b.robot(t, ctx, b.Tenant, "taken")
		took(t, ctx, b)
		_, err := b.Walled.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{Tenant: tenant, Alias: "taken"}.Build())
		x.Equal(codes.AlreadyExists, status.Code(err))

		x.Empty(took(t, ctx, b))
	})
}

type recorderFunc func(ctx context.Context, s bare.Server, c bare.Change) error

func (f recorderFunc) Record(ctx context.Context, s bare.Server, c bare.Change) error {
	return f(ctx, s, c)
}

// TestRecordAndRecordErasedAreLinesToo: rows written or removed beneath the
// servers and put on the trail after are queued in the same transaction, the
// searched ones and no other; and with the transaction rolled back, none is.
func TestRecordAndRecordErasedAreLinesToo(t *testing.T) {
	x := require.New(t)
	b, ctx := indexed(t)
	as := b.as(ctx)

	k := b.robot(t, ctx, b.Tenant, "restored")
	cell, err := b.Ungated.Cell().Add(ctx, app.CellAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "floor-1",
	}.Build())
	x.NoError(err)
	took(t, ctx, b)

	n, err := pd.Record(as, b.Ent, b.Contents, "/test/Restore", []pdid.Id{idOf(t, k), idOf(t, cell.GetId())})
	x.NoError(err)
	x.Equal(2, n, "both on the trail")
	x.Equal([]string{line("robot", k)}, rows(took(t, ctx, b)), "the robot alone is searched")

	tx, err := b.Ent.Tx(ctx)
	x.NoError(err)
	_, err = pd.Record(as, tx.Client(), b.Contents, "/test/Restore", []pdid.Id{idOf(t, k)})
	x.NoError(err)
	x.NoError(tx.Rollback())
	x.Empty(took(t, ctx, b), "rolled back with the transaction it was written in")

	x.NoError(b.Ent.Robot.DeleteOneId(idOf(t, k).Uuid()).Exec(ctx))
	n, err = pd.RecordErased(as, b.Ent, b.Contents, "/test/Forget", []pdid.Id{idOf(t, k)})
	x.NoError(err)
	x.Equal(1, n)
	x.Equal([]string{line("robot", k)}, rows(took(t, ctx, b)), "a row gone is a line, and what takes it finds it gone")
}

// TestAWholeTenantIsOneLine: what an app that erases or restores a tenant
// whole writes, one line each, read back with its kind; and a key of
// anything but a tenant is refused.
func TestAWholeTenantIsOneLine(t *testing.T) {
	x := require.New(t)
	b, ctx := indexed(t)

	x.NoError(pd.SearchTenantErased(ctx, b.Ent, b.Contents, b.Tenant))
	x.NoError(pd.SearchTenantRestored(ctx, b.Ent, b.Contents, b.Tenant))
	vs := took(t, ctx, b)
	x.Len(vs, 2)
	for i, kind := range []search.StaleKind{search.StaleTenantErased, search.StaleTenantRestored} {
		x.Equal(kind, vs[i].Kind)
		x.Equal(b.Tenant, vs[i].Object)
		x.Empty(vs[i].Type)
	}

	x.ErrorContains(pd.SearchTenantErased(ctx, b.Ent, b.Contents, b.Holder), "is no tenant")
	x.Empty(took(t, ctx, b))
}

// TestNoEngineNoLine: a deployment with no engine writes no line by any path,
// so a queue nothing drains does not grow.
func TestNoEngineNoLine(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	x.False(b.Contents.Search)
	as := b.as(ctx)
	tenant := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()

	v, err := b.Walled.Robot().Add(as, app.RobotAddRequest_builder{Tenant: tenant, Alias: "arm-01"}.Build())
	x.NoError(err)
	_, err = b.Walled.Robot().AddMany(as, robots(b.Tenant, "arm-02", "arm-03"))
	x.NoError(err)
	_, err = b.Walled.Robot().Patch(as, app.RobotPatchRequest_builder{
		Ref: app.RobotRef_builder{Id: v.GetId()}.Build(), Keeper: z.Ptr("Ada"), DateUpdatedForce: new(true),
	}.Build())
	x.NoError(err)
	r, err := b.Walled.Reading().Add(as, reading(v.GetId(), 21))
	x.NoError(err)
	_, err = b.Walled.Reading().Erase(as, app.ReadingRef_builder{Id: r.GetId()}.Build())
	x.NoError(err)
	_, err = pd.Record(as, b.Ent, b.Contents, "/test/Restore", []pdid.Id{idOf(t, v.GetId())})
	x.NoError(err)
	x.NoError(pd.SearchTenantErased(ctx, b.Ent, b.Contents, b.Tenant))
	x.NoError(pd.SearchTenantRestored(ctx, b.Ent, b.Contents, b.Tenant))
	_, err = b.Walled.Robot().Erase(as, app.RobotRef_builder{Id: v.GetId()}.Build())
	x.NoError(err)

	x.Zero(b.Ent.SearchStale.Query().CountX(ctx))
}

// TestTheQueueIsTakenOldestFirst: the lines due, in the order they were
// written, the batch it is asked for and no more, the same order each time --
// the lines one Record writes share their moment, and are in the order of
// their keys; a line put off is not due until then, and due again among the
// rest by key, its failures counted; counted by what the loop does with them;
// and what is taken out is exactly what Remove is handed.
func TestTheQueueIsTakenOldestFirst(t *testing.T) {
	x := require.New(t)
	b, ctx := indexed(t)
	q := pd.SearchQueue(b.Ent)

	aliases := make([]string, 12)
	for i := range aliases {
		aliases[i] = fmt.Sprintf("arm-%02d", i)
	}
	many, err := b.Ungated.Robot().AddMany(ctx, robots(b.Tenant, aliases...))
	x.NoError(err)
	took(t, ctx, b)

	ids := []pdid.Id{}
	for _, v := range many.GetItems() {
		ids = append(ids, idOf(t, v.GetId()))
	}
	slices.SortFunc(ids, func(a, b pdid.Id) int { return a.Uuid().Compare(b.Uuid()) })

	// Eleven lines of one moment, and one after them.
	_, err = pd.Record(b.as(ctx), b.Ent, b.Contents, "/test/Restore", ids[:11])
	x.NoError(err)
	_, err = b.Ungated.Robot().Patch(ctx, app.RobotPatchRequest_builder{
		Ref: app.RobotRef_builder{Id: ids[11].Bytes()}.Build(), Keeper: z.Ptr("Ada"), DateUpdatedForce: new(true),
	}.Build())
	x.NoError(err)
	written := []string{}
	for _, v := range ids {
		written = append(written, "robot "+v.String())
	}

	now := time.Now()
	all, err := q.Due(ctx, now, 100)
	x.NoError(err)
	x.Equal(written, rows(all))
	x.True(all[0].At.Equal(all[10].At), "one Record is one moment")
	x.True(slices.IsSortedFunc(all, func(a, b search.Stale) int { return a.Id.Uuid().Compare(b.Id.Uuid()) }))
	for _, v := range all {
		x.Zero(v.Due, "due as it is written")
		x.Zero(v.Failed)
	}

	batch, err := q.Due(ctx, now, 5)
	x.NoError(err)
	x.Equal(all[:5], batch, "the oldest five")
	again, err := q.Due(ctx, now, 5)
	x.NoError(err)
	x.Equal(batch, again, "and the same five, asked again")

	none, err := q.Due(ctx, now, 0)
	x.NoError(err)
	x.Empty(none)

	// Put off: not due until then, and due again then in the order of the
	// keys among the rest; counted once for each time it failed, and set
	// back to none when put off for a second write.
	later := now.Add(time.Minute).UTC().Truncate(time.Microsecond)
	x.NoError(q.PutOff(ctx, []pdid.Id{all[2].Id, all[3].Id}, later, search.PutOffFailed))
	x.NoError(q.PutOff(ctx, []pdid.Id{all[3].Id}, later, search.PutOffFailed))
	x.NoError(q.PutOff(ctx, []pdid.Id{all[4].Id}, later, search.PutOffSecond))
	due, err := q.Due(ctx, now, 100)
	x.NoError(err)
	x.Equal(slices.Concat(all[:2], all[5:]), due)
	due, err = q.Due(ctx, later, 3)
	x.NoError(err)
	x.Equal(rows(all[:3]), rows(due), "due again, among the rest by key")
	x.Equal(1, due[2].Failed)
	x.True(due[2].Due.Equal(later))

	counts, err := q.Count(ctx, now)
	x.NoError(err)
	x.Equal(9, counts.Due)
	x.Equal(all[0].Id, counts.Oldest.Id)
	x.Equal(2, counts.PutOff)
	x.Equal(all[2].Id, counts.PutOffOldest.Id)
	x.Equal(2, counts.PutOffMost)
	x.Equal(1, counts.Waiting, "put off with no failure: a second write")
	x.True(counts.Unkept.IsZero())
	x.NoError(q.PutOff(ctx, []pdid.Id{all[3].Id}, later, search.PutOffSecond))
	counts, err = q.Count(ctx, now)
	x.NoError(err)
	x.Equal(1, counts.PutOffMost, "set back to none")
	x.Equal(2, counts.Waiting)

	// Waiting for a fill: counted below none, and apart; failing after it,
	// counted from none.
	x.NoError(q.PutOff(ctx, []pdid.Id{all[4].Id}, later, search.PutOffFill))
	x.NoError(q.PutOff(ctx, []pdid.Id{all[4].Id}, later, search.PutOffFill))
	counts, err = q.Count(ctx, now)
	x.NoError(err)
	x.Equal(1, counts.Waiting)
	x.Equal(1, counts.WaitingOnFill)
	due, err = q.Due(ctx, later, 100)
	x.NoError(err)
	x.Equal(-2, due[slices.IndexFunc(due, func(v search.Stale) bool { return v.Id == all[4].Id })].Failed)
	x.NoError(q.PutOff(ctx, []pdid.Id{all[4].Id}, later, search.PutOffHeld))
	due, err = q.Due(ctx, later, 100)
	x.NoError(err)
	x.Equal(-2, due[slices.IndexFunc(due, func(v search.Stale) bool { return v.Id == all[4].Id })].Failed, "held: left as it is")
	x.NoError(q.PutOff(ctx, []pdid.Id{all[4].Id}, later, search.PutOffFailed))
	counts, err = q.Count(ctx, now)
	x.NoError(err)
	x.Equal(2, counts.PutOff, "the line before it, and it")
	x.Equal(1, counts.PutOffMost, "counted from none")
	x.Zero(counts.WaitingOnFill)
	x.NoError(q.PutOff(ctx, []pdid.Id{all[4].Id}, later, search.PutOffSecond))

	n, err := q.Remove(ctx, []pdid.Id{all[1].Id, all[3].Id, all[7].Id})
	x.NoError(err)
	x.Equal(3, n)
	left, err := q.Due(ctx, later, 100)
	x.NoError(err)
	x.Equal(rows(slices.Concat(all[:1], all[2:3], all[4:7], all[8:])), rows(left))

	n, err = q.Remove(ctx, []pdid.Id{all[1].Id, all[0].Id})
	x.NoError(err)
	x.Equal(1, n, "a line already taken out is not an error")
}

// TestTheQueuesClockIsTheDatabases: what the queue's times are on -- when a
// line is due, what it is put off until, the line a server with no engine
// keeps -- is the database's clock, read as an integer every dialect answers
// the same way: in UTC, to the microsecond at the finest, moving, and here,
// where the database runs on this machine or in a container on it, within
// moments of this process's clock. A line put off until a time is due at that
// time and not a microsecond before, as the database stores and compares it;
// and the line a server with no engine writes holds the database's now.
func TestTheQueuesClockIsTheDatabases(t *testing.T) {
	x := require.New(t)
	b, ctx := indexed(t)
	q := pd.SearchQueue(b.Ent)

	before := time.Now()
	now, err := q.Now(ctx)
	x.NoError(err)
	after := time.Now()
	x.Equal(time.UTC, now.Location())
	x.Equal(now, now.Truncate(time.Microsecond))
	x.WithinRange(now, before.Add(-5*time.Second), after.Add(5*time.Second))
	time.Sleep(20 * time.Millisecond)
	then, err := q.Now(ctx)
	x.NoError(err)
	x.True(then.After(now), "it moves: %s, then %s", now, then)

	_, err = b.Ungated.Robot().AddMany(ctx, robots(b.Tenant, "arm-01"))
	x.NoError(err)
	lines, err := q.Due(ctx, then.Add(time.Second), 10)
	x.NoError(err)
	x.Len(lines, 1)
	until := then.Add(time.Minute)
	x.NoError(q.PutOff(ctx, []pdid.Id{lines[0].Id}, until, search.PutOffSecond))
	due, err := q.Due(ctx, until.Add(-time.Microsecond), 10)
	x.NoError(err)
	x.Empty(due, "not a microsecond before")
	due, err = q.Due(ctx, until, 10)
	x.NoError(err)
	x.Len(due, 1, "and at it")
	x.True(due[0].Due.Equal(until), "held as it was written: %s", due[0].Due)

	x.NoError(q.Mark(ctx))
	last, err := q.Now(ctx)
	x.NoError(err)
	at, ok, err := q.Marked(ctx)
	x.NoError(err)
	x.True(ok)
	x.False(at.Before(then) || at.After(last), "the mark is the database's now: %s, between %s and %s", at, then, last)
}

// TestTheQueueGivesHalfABatchToEach: with more lines put off and due again
// than a batch, and more never looked at, a read of four is two of each --
// the least keys of those never looked at, and the earliest due of the rest
// -- by key; and with too few of one, the other takes what it leaves.
func TestTheQueueGivesHalfABatchToEach(t *testing.T) {
	x := require.New(t)
	b, ctx := indexed(t)
	q := pd.SearchQueue(b.Ent)

	aliases := make([]string, 10)
	for i := range aliases {
		aliases[i] = fmt.Sprintf("arm-%02d", i)
	}
	_, err := b.Ungated.Robot().AddMany(ctx, robots(b.Tenant, aliases...))
	x.NoError(err)
	now, err := q.Now(ctx)
	x.NoError(err)
	all, err := q.Due(ctx, now, 100)
	x.NoError(err)
	x.Len(all, 10)

	// The first six put off -- their keys the least -- the later of them due
	// first.
	for i, v := range all[:6] {
		x.NoError(q.PutOff(ctx, []pdid.Id{v.Id}, now.Add(time.Duration(6-i)*time.Second), search.PutOffSecond))
	}
	later := now.Add(time.Minute)
	four, err := q.Due(ctx, later, 4)
	x.NoError(err)
	x.Equal(rows([]search.Stale{all[4], all[5], all[6], all[7]}), rows(four), "two due again, earliest first, and two never looked at")

	x.NoError(q.PutOff(ctx, []pdid.Id{all[6].Id, all[7].Id, all[8].Id}, later, search.PutOffSecond))
	four, err = q.Due(ctx, later, 4)
	x.NoError(err)
	x.Equal(rows([]search.Stale{all[3], all[4], all[5], all[9]}), rows(four), "one never looked at, and three due again")
}
