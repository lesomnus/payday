package cmd_test

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/lesomnus/protobuf-patch/patch"
	"github.com/lesomnus/z"
	"github.com/protobuf-orm/ent/dialect"
	"github.com/protobuf-orm/protoc-gen-orm-ent/runtime/enttx"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/pdtest"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/internal/ent/robot"
	"github.com/lesomnus/payday/internal/apptest/server/bare"
	"github.com/lesomnus/payday/internal/apptest/server/core"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// A row's version never goes back: a write stamps the later of its clock and a
// microsecond past the version the row holds, read under the write's own lock
// (docs/guide/schema.md, at the version field). So a replica whose clock is
// behind, and a write that read its time before another that was executed
// first, leave a version later than the one before it.
//
// A clock handed in (`bare.WithClock`) makes a replica whose clock is behind
// without a race. The race itself -- a write held after it read its time while
// another of the row commits -- is the generator's to hold, and its own tests
// hold it on PostgreSQL. That two checked writes of one state are one applied
// and one refused is TestAPatchWhoseVersionMovedIsRefused.

// replica is the app's walled stack on `b`'s database as a second process
// serves it, whose clock answers `clock`: what a replica of the deployment
// with its clock behind writes through, the trail and the search queue
// recorded as `cmd.Build` records them.
func replica(t *testing.T, b *built, clock func() time.Time) app.Server {
	t.Helper()
	walled, err := pd.NewSink(b.Ent,
		bare.WithMinter(pd.Minter()),
		bare.WithRecorder(bare.Recorders{pd.Recorder(b.Contents), pd.SearchRecorder(b.Contents)}),
		bare.WithScope(pd.Wall()),
		bare.WithClock(clock),
	)
	require.NoError(t, err)
	s, err := app.Build(walled.WithWatch(b.Watch),
		core.Build(b.Drv, b.Contents),
		pd.AuditBuild(),
		pd.SecretBuild(),
		gateBuild())
	require.NoError(t, err)
	return s
}

func (b *built) armAt(t *testing.T, ctx context.Context, alias string) *app.Robot {
	t.Helper()
	v, err := b.Walled.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: alias,
	}.Build())
	require.NoError(t, err)
	return v
}

func (b *built) robotNow(t *testing.T, ctx context.Context, v *app.Robot) *app.Robot {
	t.Helper()
	got, err := b.Walled.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: v.Ref()}.Build())
	require.NoError(t, err)
	return got
}

func aliasTo(alias string) patch.Op {
	return patch.Target(patch.Name("alias")).Assign(patch.Str(alias))
}

// versionIs is a document's test that the row's version is `v`.
func versionIs(v *timestamppb.Timestamp) patch.Op {
	return patch.Target(patch.Name("date_updated")).Test(patch.Msg(
		patch.F(patch.Name("seconds"), patch.Int64(v.GetSeconds())),
		patch.F(patch.Name("nanos"), patch.Int32(v.GetNanos())),
	))
}

// TestAVersionNeverGoesBackByAWriteThatChecksNothing: a write that checks
// nothing of the version -- a Patch with `date_updated_force`, an Apply whose
// document tests nothing, a soft Erase -- from a replica whose clock is behind
// the row's version is applied, and stamps a microsecond past the version the
// row held.
func TestAVersionNeverGoesBackByAWriteThatChecksNothing(t *testing.T) {
	b, ctx := build(t)
	in := b.as(ctx)
	for _, tc := range []struct {
		name, short string
		write       func(s app.Server, v *app.Robot) error
		alias       string
	}{
		{"a Patch with date_updated_force", "forced", func(s app.Server, v *app.Robot) error {
			_, err := s.Robot().Patch(in, app.RobotPatchRequest_builder{Ref: v.Ref(), DateUpdatedForce: z.Ptr(true), Alias: z.Ptr("vb-forced")}.Build())
			return err
		}, "vb-forced"},
		{"an Apply that tests nothing", "applied", func(s app.Server, v *app.Robot) error {
			_, err := s.Robot().Apply(in, app.RobotApplyRequest_builder{Ref: v.Ref(), Patch: patch.MustNewUntyped(aliasTo("vb-applied"))}.Build())
			return err
		}, "vb-applied"},
		{"a soft Erase", "erased", func(s app.Server, v *app.Robot) error {
			_, err := s.Robot().Erase(in, v.Ref())
			return err
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)
			v := b.armAt(t, ctx, "vb-"+tc.short)
			was := v.GetDateUpdated().AsTime()
			behind := was.Add(-time.Second)

			x.NoError(tc.write(replica(t, b, func() time.Time { return behind }), v))

			row := b.Ent.Robot.GetX(ctx, idOf(t, v.GetId()).Uuid())
			if tc.alias != "" {
				x.Equal(tc.alias, row.Alias, "what the write wrote")
			} else {
				x.NotNil(row.DateErased, "erased")
			}
			x.True(row.DateUpdated.Equal(was.Add(time.Microsecond)), "stamped %s, and before it %s", row.DateUpdated, was)
		})
	}
}

// TestACheckedWriteFromAClockBehindStepsPastTheVersion: a Patch naming the
// version the row holds, and an Apply whose document tests it, from a replica
// whose clock is behind, are applied and stamp a later version. The version
// they named is refused afterwards, and the one the row holds now is taken.
func TestACheckedWriteFromAClockBehindStepsPastTheVersion(t *testing.T) {
	b, ctx := build(t)
	in := b.as(ctx)
	for _, tc := range []struct {
		name, short string
		write       func(s app.Server, v *app.Robot) (*app.Robot, error)
	}{
		{"a Patch naming date_updated", "patched", func(s app.Server, v *app.Robot) (*app.Robot, error) {
			return s.Robot().Patch(in, app.RobotPatchRequest_builder{Ref: v.Ref(), DateUpdated: v.GetDateUpdated(), Alias: z.Ptr("vc-checked")}.Build())
		}},
		{"an Apply testing date_updated", "applied", func(s app.Server, v *app.Robot) (*app.Robot, error) {
			return s.Robot().Apply(in, app.RobotApplyRequest_builder{Ref: v.Ref(), Patch: patch.MustNewUntyped(versionIs(v.GetDateUpdated()), aliasTo("vc-checked"))}.Build())
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)
			v := b.armAt(t, ctx, "vc-"+tc.short)
			was := v.GetDateUpdated().AsTime()
			behind := was.Add(-time.Second)

			got, err := tc.write(replica(t, b, func() time.Time { return behind }), v)
			x.NoError(err, "the check held: the row is in the state the write named")
			x.Equal("vc-checked", got.GetAlias())
			x.True(got.GetDateUpdated().AsTime().After(was), "the version is %s, and before it %s", got.GetDateUpdated().AsTime(), was)

			_, err = b.Walled.Robot().Patch(in, app.RobotPatchRequest_builder{Ref: v.Ref(), DateUpdated: v.GetDateUpdated(), Alias: z.Ptr("vc-stale-" + tc.short)}.Build())
			x.Equal(codes.FailedPrecondition, status.Code(err), "the row changed since that version was read")
			_, err = b.Walled.Robot().Apply(in, app.RobotApplyRequest_builder{Ref: v.Ref(), Patch: patch.MustNewUntyped(versionIs(v.GetDateUpdated()), aliasTo("vc-stale-"+tc.short))}.Build())
			x.Equal(codes.FailedPrecondition, status.Code(err), "and so does a document that tests it")
			_, err = b.Walled.Robot().Patch(in, app.RobotPatchRequest_builder{Ref: v.Ref(), DateUpdated: got.GetDateUpdated(), Alias: z.Ptr("vc-fresh-" + tc.short)}.Build())
			x.NoError(err, "and the version it holds now is the one a write names")
		})
	}
}

// TestAVersionNeverComesBackToOneAReaderHolds: a writer whose clock is behind
// by exactly the time between two writes stamps past the version the row
// holds, not the one it held before; so a reader still holding that one --
// read two states ago -- is refused.
func TestAVersionNeverComesBackToOneAReaderHolds(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	in := b.as(ctx)
	v := b.armAt(t, ctx, "vd-read")
	read := v.GetDateUpdated()

	later, err := b.Walled.Robot().Patch(in, app.RobotPatchRequest_builder{Ref: v.Ref(), DateUpdated: read, Alias: z.Ptr("vd-second")}.Build())
	x.NoError(err)
	x.True(later.GetDateUpdated().AsTime().After(read.AsTime()))
	third, err := replica(t, b, func() time.Time { return read.AsTime() }).Robot().Patch(in, app.RobotPatchRequest_builder{
		Ref: v.Ref(), DateUpdated: later.GetDateUpdated(), Alias: z.Ptr("vd-third"),
	}.Build())
	x.NoError(err)
	x.True(third.GetDateUpdated().AsTime().After(later.GetDateUpdated().AsTime()), "the version is %s, and before it %s",
		third.GetDateUpdated().AsTime(), later.GetDateUpdated().AsTime())

	_, err = b.Walled.Robot().Patch(in, app.RobotPatchRequest_builder{Ref: v.Ref(), DateUpdated: read, Alias: z.Ptr("vd-stale")}.Build())
	x.Equal(codes.FailedPrecondition, status.Code(err), "a version read two states ago is refused")
}

// TestIndexFollowsAWriteFromAClockBehind: a row written from a replica whose
// clock is behind the one that stamped it is put at a later version, so the
// engine takes the new document and a search finds the row by what it says
// now. That an engine drops an older put is the engine's contract
// (pdtest.TestASearchEngineKeepsTheNewestWrite); a version that never goes
// back is what keeps a write from being one.
func TestIndexFollowsAWriteFromAClockBehind(t *testing.T) {
	x := require.New(t)
	b, ctx, e := keptIndex(t)
	in := b.as(ctx)
	srv, err := b.Resources(ctx, cmd0)
	x.NoError(err)
	contains := matching(pdpb.SearchMatch_SEARCH_MATCH_CONTAINS)
	found := func(q string) []string {
		t.Helper()
		res, err := srv.Search(in, searchFor(q, contains, ofTypes("app.Robot")))
		x.NoError(err)
		return foundNames(t, res)
	}

	v := b.armAt(t, ctx, "ve-first")
	drain(t, ctx, *b.Index)

	behind := b.robotNow(t, ctx, v).GetDateUpdated().AsTime().Add(-time.Second)
	_, err = replica(t, b, func() time.Time { return behind }).Robot().Patch(in, app.RobotPatchRequest_builder{
		Ref: v.Ref(), DateUpdatedForce: z.Ptr(true), Alias: z.Ptr("ve-second"),
	}.Build())
	x.NoError(err)
	drain(t, ctx, *b.Index)

	d, ok := e.Doc("robot", idOf(t, v.GetId()))
	x.True(ok)
	x.Equal([]string{"ve-second"}, texts(d), "the put of the second write is the newer")
	x.Equal([]string{"ve-second"}, found("ve-second"))
	x.Empty(found("ve-first"))
}

// TestTwoTransactionsAddingToATenantBothWriteIt: two operations of the domain
// each add a row of a tenant and then write the tenant, in one transaction
// each, at once. Both commit, one after the other.
//
// Each holds `FOR KEY SHARE` on the tenant from the row it added until it
// ends -- PostgreSQL takes it for the row's foreign key -- and the version a
// write reads first is read under `FOR NO KEY UPDATE`, the lock the write's
// UPDATE takes anyway, which that does not conflict with. Read `FOR UPDATE`,
// each waited for the other's row and PostgreSQL broke the pair with
// `deadlock detected` (40P01) every time. The write is of `name`, which no
// foreign key can name; a write of a column under a unique index that is not
// partial, such as `alias`, is given `FOR UPDATE` by PostgreSQL for the UPDATE
// itself, and two of those are PostgreSQL's own deadlock, read or no read.
//
// PostgreSQL's: SQLite writes one transaction at a time.
func TestTwoTransactionsAddingToATenantBothWriteIt(t *testing.T) {
	if os.Getenv(pdtest.Postgres) == "" {
		t.Skipf("%s is not set; SQLite writes one transaction at a time, so nothing waits on a row there", pdtest.Postgres)
	}

	x := require.New(t)
	b, ctx := build(t)
	tenant := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()

	var both sync.WaitGroup
	both.Add(2)
	add := func(alias string) error {
		return b.inTx(ctx, func(ctx context.Context, drv dialect.Driver) error {
			s, err := enttx.Rebind(b.Ungated, drv)
			if err != nil {
				return err
			}
			if _, err := s.Robot().Add(ctx, app.RobotAddRequest_builder{Tenant: tenant, Alias: alias}.Build()); err != nil {
				return err
			}

			// Both refer to the tenant before either writes it.
			both.Done()
			both.Wait()

			_, err = s.Tenant().Patch(ctx, app.TenantPatchRequest_builder{
				Ref: tenant, Name: z.Ptr("named by " + alias), DateUpdatedForce: z.Ptr(true),
			}.Build())
			return err
		})
	}

	errs := make(chan error, 2)
	go func() { errs <- add("first") }()
	go func() { errs <- add("second") }()
	for range 2 {
		select {
		case err := <-errs:
			x.NoError(err)
		case <-time.After(30 * time.Second):
			x.FailNow("a transaction never ended")
		}
	}

	n, err := b.Ent.Robot.Query().Where(robot.TenantId(b.Tenant.Uuid())).Count(ctx)
	x.NoError(err)
	x.Equal(2, n, "both transactions committed")
}
