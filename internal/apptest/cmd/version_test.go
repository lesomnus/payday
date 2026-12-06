package cmd_test

import (
	"context"
	"testing"
	"time"

	"github.com/lesomnus/protobuf-patch/patch"
	"github.com/lesomnus/z"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/lesomnus/payday/pdpb"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/server/bare"
	"github.com/lesomnus/payday/internal/apptest/server/core"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// A row's version is a time, stamped by the process that writes, and read
// before the statement is sent (payday#386). So it orders two states of a row
// only as well as the writes were checked and the writers' clocks agree; these
// are the documented limits, in docs/guide/schema.md at the version field.
//
// A clock handed in (`bare.WithClock`) makes each order of stamps that two
// processes, or two racing writes, can arrive at, without a race: a write
// stamped at `t1` whose UPDATE waits on a row lock while another, stamped at
// `t2` after it, commits first, is executed in the order a second process
// whose clock answers `t1` gives when it writes after the first. That two
// checked writes of one state are one applied and one refused is
// TestAPatchWhoseVersionMovedIsRefused.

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
		pd.GateBuild())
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

// TestAVersionGoesBackByAWriteThatChecksNothing: a write that checks nothing
// of the version -- a Patch with `date_updated_force`, an Apply whose document
// tests nothing, a soft Erase -- stamped by a clock behind the row's version
// is applied, and leaves the row with what it wrote and a version earlier
// than the one it held before. Two such writes racing arrive at the same
// statement order: each reads its stamp before its UPDATE, and the one
// stamped first can be executed last.
func TestAVersionGoesBackByAWriteThatChecksNothing(t *testing.T) {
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
			x.True(row.DateUpdated.Equal(behind), "stamped %s", row.DateUpdated)
			x.True(row.DateUpdated.Before(was), "the version went back: %s, and before it %s", row.DateUpdated, was)
		})
	}
}

// TestAVersionGoesBackByACheckedWriteFromAClockBehind: a check does not keep
// the version from going back when the writer's clock is behind -- a Patch
// naming the version the row holds, and an Apply whose document tests it, are
// applied and stamp an earlier time. What a check still holds is whether the
// row changed since it was read: the version the row held before is refused
// afterwards, and the earlier one it holds now is taken.
func TestAVersionGoesBackByACheckedWriteFromAClockBehind(t *testing.T) {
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
			x.True(got.GetDateUpdated().AsTime().Equal(behind))
			x.True(got.GetDateUpdated().AsTime().Before(was), "the version went back")

			_, err = b.Walled.Robot().Patch(in, app.RobotPatchRequest_builder{Ref: v.Ref(), DateUpdated: v.GetDateUpdated(), Alias: z.Ptr("vc-stale-" + tc.short)}.Build())
			x.Equal(codes.FailedPrecondition, status.Code(err), "the row changed since that version was read")
			_, err = b.Walled.Robot().Apply(in, app.RobotApplyRequest_builder{Ref: v.Ref(), Patch: patch.MustNewUntyped(versionIs(v.GetDateUpdated()), aliasTo("vc-stale-"+tc.short))}.Build())
			x.Equal(codes.FailedPrecondition, status.Code(err), "and so does a document that tests it")
			_, err = b.Walled.Robot().Patch(in, app.RobotPatchRequest_builder{Ref: v.Ref(), DateUpdated: got.GetDateUpdated(), Alias: z.Ptr("vc-fresh-" + tc.short)}.Build())
			x.NoError(err, "and the version it holds now, earlier, is the one a write names")
		})
	}
}

// TestAVersionThatComesBackToOneAReaderHoldsIsNoChange: the check is that the
// row holds the version the write names, and nothing more. A writer whose
// clock is behind by exactly the time between two writes stamps a version the
// row held before, and a reader still holding that one -- read two states
// ago -- has its write applied over both changes, refused by nothing.
func TestAVersionThatComesBackToOneAReaderHoldsIsNoChange(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	in := b.as(ctx)
	v := b.armAt(t, ctx, "vd-read")
	read := v.GetDateUpdated()

	later, err := b.Walled.Robot().Patch(in, app.RobotPatchRequest_builder{Ref: v.Ref(), DateUpdated: read, Alias: z.Ptr("vd-second")}.Build())
	x.NoError(err)
	x.True(later.GetDateUpdated().AsTime().After(read.AsTime()))
	_, err = replica(t, b, func() time.Time { return read.AsTime() }).Robot().Patch(in, app.RobotPatchRequest_builder{
		Ref: v.Ref(), DateUpdated: later.GetDateUpdated(), Alias: z.Ptr("vd-third"),
	}.Build())
	x.NoError(err)

	got, err := b.Walled.Robot().Patch(in, app.RobotPatchRequest_builder{Ref: v.Ref(), DateUpdated: read, Alias: z.Ptr("vd-stale")}.Build())
	x.NoError(err, "a version read two states ago is taken")
	x.Equal("vd-stale", got.GetAlias())
}

// TestIndexKeepsTheEarlierDocumentWhenAVersionGoesBack: a row written twice,
// the second write stamped earlier than the first, leaves the engine holding
// the first write's document -- the second's put is older and dropped. A
// search in a literal mode does not show the stale text as a match: the
// candidate it makes is read back as the row is and matched again, and
// dropped. In the unspecified mode the engine's word stands, and the row is
// found by what it used to say and shown as it is. The row's next write, or
// the index made again, puts it right.
func TestIndexKeepsTheEarlierDocumentWhenAVersionGoesBack(t *testing.T) {
	x := require.New(t)
	b, ctx, e := keptIndex(t)
	in := b.as(ctx)
	srv, err := b.Resources(ctx, cmd0)
	x.NoError(err)
	contains := matching(pdpb.SearchMatch_SEARCH_MATCH_CONTAINS)
	found := func(q string, f ...func(*pdpb.SearchRequest_builder)) []string {
		t.Helper()
		res, err := srv.Search(in, searchFor(q, append(f, ofTypes("app.Robot"))...))
		x.NoError(err)
		return foundNames(t, res)
	}
	indexed := func(id []byte) []string {
		t.Helper()
		d, ok := e.Doc("robot", idOf(t, id))
		x.True(ok)
		return texts(d)
	}
	back := func(v *app.Robot, alias string) {
		t.Helper()
		behind := b.robotNow(t, ctx, v).GetDateUpdated().AsTime().Add(-time.Second)
		_, err := replica(t, b, func() time.Time { return behind }).Robot().Patch(in, app.RobotPatchRequest_builder{
			Ref: v.Ref(), DateUpdatedForce: z.Ptr(true), Alias: z.Ptr(alias),
		}.Build())
		x.NoError(err)
		drain(t, ctx, *b.Index)
	}

	v := b.armAt(t, ctx, "ve-first")
	drain(t, ctx, *b.Index)
	x.Equal([]string{"ve-first"}, indexed(v.GetId()))

	back(v, "ve-second")
	x.Equal([]string{"ve-first"}, indexed(v.GetId()), "the put of the second write is older, and dropped")
	x.Empty(found("ve-second", contains), "the engine holds nothing of the second write")
	x.Empty(found("ve-first", contains), "read back as it is, the row does not match again")
	x.Equal([]string{"ve-second"}, found("ve-first"), "the engine's word stands, and the row is shown as it is")

	// The row's next write, on a clock that agrees with the first's.
	_, err = b.Walled.Robot().Patch(in, app.RobotPatchRequest_builder{Ref: v.Ref(), DateUpdatedForce: z.Ptr(true), Alias: z.Ptr("ve-third")}.Build())
	x.NoError(err)
	drain(t, ctx, *b.Index)
	x.Equal([]string{"ve-third"}, indexed(v.GetId()))
	x.Equal([]string{"ve-third"}, found("ve-third", contains))

	// Behind again, and the index made again from the rows.
	back(v, "ve-fourth")
	x.Equal([]string{"ve-third"}, indexed(v.GetId()))
	_, err = b.Index.Reindex(ctx)
	x.NoError(err)
	x.Equal([]string{"ve-fourth"}, indexed(v.GetId()))
	x.Equal([]string{"ve-fourth"}, found("ve-fourth", contains))
}
