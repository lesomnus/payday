package cmd_test

import (
	"context"
	"testing"
	"time"

	"github.com/lesomnus/z"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/relation"

	app "github.com/lesomnus/payday/internal/apptest"
)

// A list bounded by the range of a field it declares (payday#491): Robot's
// `range: [date_created, date_attested, runs]`. Each runs on SQLite, and on
// PostgreSQL where PDTEST_POSTGRES names one.
//
// The rows are an hour apart. Precision is no contract -- a bound finer than
// what a column keeps is compared with what the database kept -- so no bound
// here is finer than a second.

// rangeBase is the hour the first ranged robot was made at.
var rangeBase = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// hour is `rangeBase` and `i` hours, as the filter carries it.
func hour(i int) *timestamppb.Timestamp {
	return timestamppb.New(rangeBase.Add(time.Duration(i) * time.Hour))
}

// ranged puts six robots in `tenant`, `prefix` and a..f: the i-th made at
// hour(i), with `runs` i-1 (so one is below zero and one is zero), attested at
// hour(i) when i is even and never when it is odd.
func (b *built) ranged(t *testing.T, ctx context.Context, tenant pdid.Id, prefix string) []*app.Robot {
	t.Helper()
	x := require.New(t)

	vs := make([]*app.Robot, 6)
	for i := range vs {
		v, err := b.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{
			Tenant:      app.TenantRef_builder{Id: tenant.Bytes()}.Build(),
			Alias:       prefix + string(rune('a'+i)),
			Runs:        int64(i - 1),
			DateCreated: hour(i),
		}.Build())
		x.NoError(err)
		if i%2 == 0 {
			v, err = b.Ungated.Robot().Patch(ctx, app.RobotPatchRequest_builder{Ref: v.Ref(), DateAttested: hour(i), DateUpdated: v.GetDateUpdated()}.Build())
			x.NoError(err)
		}
		vs[i] = v
	}

	return vs
}

// listed walks a List of `fs` to its end, `size` rows a page, and answers the
// aliases in the order they came.
func listed(t *testing.T, ctx context.Context, s app.Server, size int32, reverse bool, fs ...*app.RobotFilter) ([]string, error) {
	t.Helper()

	got := []string{}
	after := ""
	for pages := 0; ; pages++ {
		require.Less(t, pages, 20, "the cursor never ended")
		res, err := s.Robot().List(ctx, app.RobotListRequest_builder{Size: size, After: after, Reverse: reverse, Filters: fs}.Build())
		if err != nil {
			return got, err
		}
		for _, v := range res.GetItems() {
			got = append(got, v.GetAlias())
		}
		if after = res.GetNext(); after == "" {
			return got, nil
		}
	}
}

func filter(v app.RobotFilter_builder) *app.RobotFilter { return v.Build() }

// TestARangeHoldsItsFromAndNotItsUntil: `[from, until)`, either side alone,
// on a time and on an integer -- whose zero is a bound like any other.
func TestARangeHoldsItsFromAndNotItsUntil(t *testing.T) {
	b, ctx := build(t)
	b.ranged(t, ctx, b.Tenant, "")
	in := b.as(ctx)

	for name, c := range map[string]struct {
		f    app.RobotFilter_builder
		want []string
	}{
		"both":         {app.RobotFilter_builder{DateCreatedFrom: hour(2), DateCreatedUntil: hour(5)}, []string{"c", "d", "e"}},
		"from alone":   {app.RobotFilter_builder{DateCreatedFrom: hour(4)}, []string{"e", "f"}},
		"until alone":  {app.RobotFilter_builder{DateCreatedUntil: hour(2)}, []string{"a", "b"}},
		"a second in":  {app.RobotFilter_builder{DateCreatedFrom: timestamppb.New(hour(2).AsTime().Add(-time.Second)), DateCreatedUntil: timestamppb.New(hour(2).AsTime().Add(time.Second))}, []string{"c"}},
		"runs":         {app.RobotFilter_builder{RunsFrom: z.Ptr[int64](1), RunsUntil: z.Ptr[int64](3)}, []string{"c", "d"}},
		"runs from 0":  {app.RobotFilter_builder{RunsFrom: z.Ptr[int64](0)}, []string{"b", "c", "d", "e", "f"}},
		"runs until 0": {app.RobotFilter_builder{RunsUntil: z.Ptr[int64](0)}, []string{"a"}},
		"below zero":   {app.RobotFilter_builder{RunsFrom: z.Ptr[int64](-1), RunsUntil: z.Ptr[int64](0)}, []string{"a"}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := listed(t, in, b.Walled, 50, false, filter(c.f))
			require.NoError(t, err)
			require.Equal(t, c.want, got)
		})
	}
}

// TestARangeOfNothingIsRefused: a range whose from is not before its until
// holds no value, so the request can match no row -- refused, saying so,
// rather than answered with an empty page that reads as "there are none".
// And a filter that bounds nothing names nothing, which was refused already.
func TestARangeOfNothingIsRefused(t *testing.T) {
	b, ctx := build(t)
	b.ranged(t, ctx, b.Tenant, "")
	in := b.as(ctx)

	for name, c := range map[string]struct {
		f    app.RobotFilter_builder
		says string
	}{
		"equal":        {app.RobotFilter_builder{DateCreatedFrom: hour(2), DateCreatedUntil: hour(2)}, "the interval is [date_created_from, date_created_until)"},
		"after":        {app.RobotFilter_builder{DateCreatedFrom: hour(3), DateCreatedUntil: hour(2)}, "date_created_from is not before date_created_until"},
		"runs equal":   {app.RobotFilter_builder{RunsFrom: z.Ptr[int64](0), RunsUntil: z.Ptr[int64](0)}, "the interval is [runs_from, runs_until)"},
		"runs after":   {app.RobotFilter_builder{RunsFrom: z.Ptr[int64](2), RunsUntil: z.Ptr[int64](1)}, "runs_from is not before runs_until"},
		"no time":      {app.RobotFilter_builder{DateAttestedFrom: &timestamppb.Timestamp{Nanos: -1}}, "date_attested_from"},
		"says nothing": {app.RobotFilter_builder{}, "a filter that names nothing"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := b.Walled.Robot().List(in, app.RobotListRequest_builder{Filters: []*app.RobotFilter{filter(c.f)}}.Build())
			require.Equal(t, codes.InvalidArgument, status.Code(err), "%v", err)
			require.Contains(t, status.Convert(err).Message(), c.says)
		})
	}
}

// TestARangeIsAndedWithinAFilterAndOredBetween: within a filter every
// condition holds; between filters any one does.
func TestARangeIsAndedWithinAFilterAndOredBetween(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	vs := b.ranged(t, ctx, b.Tenant, "")
	in := b.as(ctx)

	// "c, made in this hour" and "c, made before it".
	got, err := listed(t, in, b.Walled, 50, false, filter(app.RobotFilter_builder{Ref: vs[2].Ref(), DateCreatedFrom: hour(2), DateCreatedUntil: hour(3)}))
	x.NoError(err)
	x.Equal([]string{"c"}, got)
	got, err = listed(t, in, b.Walled, 50, false, filter(app.RobotFilter_builder{Ref: vs[2].Ref(), DateCreatedUntil: hour(2)}))
	x.NoError(err)
	x.Empty(got)

	// Two ranges of one filter, of two fields.
	got, err = listed(t, in, b.Walled, 50, false, filter(app.RobotFilter_builder{DateCreatedFrom: hour(1), RunsUntil: z.Ptr[int64](2)}))
	x.NoError(err)
	x.Equal([]string{"b", "c"}, got)

	// The two ends, by two filters.
	got, err = listed(t, in, b.Walled, 50, false,
		filter(app.RobotFilter_builder{DateCreatedUntil: hour(1)}),
		filter(app.RobotFilter_builder{DateCreatedFrom: hour(5)}))
	x.NoError(err)
	x.Equal([]string{"a", "f"}, got)

	// A filter that bounds nothing beside one that names the tenant is that
	// tenant's every row: a range not said constrains nothing.
	got, err = listed(t, in, b.Walled, 50, false, filter(app.RobotFilter_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()}))
	x.NoError(err)
	x.Len(got, 6)
}

// TestARowWithNoValueIsInNoRange: a NULL is in no interval, of either side
// or both, however wide.
func TestARowWithNoValueIsInNoRange(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	b.ranged(t, ctx, b.Tenant, "")
	in := b.as(ctx)

	for _, f := range []app.RobotFilter_builder{
		{DateAttestedFrom: timestamppb.New(time.Unix(0, 0))},
		{DateAttestedUntil: hour(10000)},
		{DateAttestedFrom: timestamppb.New(time.Unix(0, 0)), DateAttestedUntil: hour(10000)},
	} {
		got, err := listed(t, in, b.Walled, 50, false, filter(f))
		x.NoError(err)
		x.Equal([]string{"a", "c", "e"}, got, "b, d and f were never attested")
	}
}

// TestAPageOfARangeStaysInIt: walked a row at a time, forwards and
// backwards, by the cursor of each page, no row outside the interval is ever
// answered and none inside it is missed.
func TestAPageOfARangeStaysInIt(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	b.ranged(t, ctx, b.Tenant, "")
	in := b.as(ctx)

	f := filter(app.RobotFilter_builder{DateCreatedFrom: hour(1), DateCreatedUntil: hour(5)})
	got, err := listed(t, in, b.Walled, 1, false, f)
	x.NoError(err)
	x.Equal([]string{"b", "c", "d", "e"}, got)

	got, err = listed(t, in, b.Walled, 1, true, f)
	x.NoError(err)
	x.Equal([]string{"e", "d", "c", "b"}, got)

	got, err = listed(t, in, b.Walled, 2, true, filter(app.RobotFilter_builder{RunsFrom: z.Ptr[int64](0), RunsUntil: z.Ptr[int64](3)}))
	x.NoError(err)
	x.Equal([]string{"d", "c", "b"}, got)
}

// TestARangeIsBehindTheWall: rows of another tenant in the same interval are
// not answered.
func TestARangeIsBehindTheWall(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	x.NoError(err)
	theirs, err := pdid.From(other.GetId())
	x.NoError(err)
	b.ranged(t, ctx, theirs, "theirs-")
	b.ranged(t, ctx, b.Tenant, "")

	got, err := listed(t, b.as(ctx), b.Walled, 2, false, filter(app.RobotFilter_builder{DateCreatedFrom: hour(0), DateCreatedUntil: hour(6)}))
	x.NoError(err)
	x.Equal([]string{"a", "b", "c", "d", "e", "f"}, got)
}

// TestARangeNotDeclaredIsNotAsked: `date_updated` is no range of Robot's,
// so its filter has no field for it -- and one sent on the wire anyway, at
// the number its `_from` would have had, is a field the server does not know:
// a filter of nothing else names nothing, and is refused rather than read as
// every row.
func TestARangeNotDeclaredIsNotAsked(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	b.ranged(t, ctx, b.Tenant, "")

	x.Nil((&app.RobotFilter{}).ProtoReflect().Descriptor().Fields().ByName("date_updated_from"))

	f := &app.RobotFilter{}
	ts, err := proto.Marshal(hour(0))
	x.NoError(err)
	f.ProtoReflect().SetUnknown(protowire.AppendBytes(protowire.AppendTag(nil, 1000+2*13, protowire.BytesType), ts))

	_, err = b.Walled.Robot().List(b.as(ctx), app.RobotListRequest_builder{Filters: []*app.RobotFilter{f}}.Build())
	x.Equal(codes.InvalidArgument, status.Code(err), "%v", err)
	x.Contains(status.Convert(err).Message(), "a filter that names nothing")
}

// TestAWatchRefusesARange: a watch is about the rows it names, so a filter
// that bounds a range is refused -- alone, where it names nothing, and beside
// a name, where the stream would otherwise have watched the name and dropped
// the bound. The second is the rule of watch_ref_test.go: a ref and nothing
// beside it.
func TestAWatchRefusesARange(t *testing.T) {
	b, ctx := build(t)
	vs := b.ranged(t, ctx, b.Tenant, "")
	in := b.as(ctx)

	for name, c := range map[string]struct {
		f    app.RobotFilter_builder
		want string
	}{
		"alone":        {app.RobotFilter_builder{DateCreatedFrom: hour(0)}, "a watch says which rows it is about by naming them"},
		"beside a ref": {app.RobotFilter_builder{Ref: vs[0].Ref(), DateCreatedUntil: hour(6)}, "this filter also sets date_created_until,"},
		"an integer":   {app.RobotFilter_builder{Ref: vs[0].Ref(), RunsFrom: z.Ptr[int64](0)}, "this filter also sets runs_from,"},
		"attested":     {app.RobotFilter_builder{Ref: vs[0].Ref(), DateAttestedFrom: hour(0)}, "this filter also sets date_attested_from,"},
	} {
		t.Run(name, func(t *testing.T) {
			err := b.Walled.Robot().Watch(app.RobotWatchRequest_builder{Filters: []*app.RobotFilter{filter(c.f)}}.Build(), newFakeStream(in))
			require.Equal(t, codes.InvalidArgument, status.Code(err), "%v", err)
			require.Contains(t, status.Convert(err).Message(), c.want)
		})
	}
}

// TestARangeIsANarrowingTheRelationsDoNotWiden: with a Guard installed, a
// List whose filters bound a range and name no row is open, and is narrowed
// by what the Lister says -- the range among those rows, never beside them;
// one that names its row beside a range is that row's one Check, and a row
// refused is left out whatever the range holds.
func TestARangeIsANarrowingTheRelationsDoNotWiden(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	vs := b.ranged(t, ctx, b.Tenant, "")
	in := b.as(ctx)

	d := pdtest.NewEngine(t)
	d.ListWith(only(vs[0].GetId(), vs[2].GetId(), vs[4].GetId()))
	s := guarded(t, b, d, relation.Options{})

	got, err := listed(t, in, s, 1, false, filter(app.RobotFilter_builder{DateCreatedFrom: hour(0), DateCreatedUntil: hour(6)}))
	x.NoError(err)
	x.Equal([]string{"a", "c", "e"}, got, "the Lister's rows, all of them in the interval")
	x.NotEmpty(d.TakeListings())
	x.Empty(d.Take())

	got, err = listed(t, in, s, 50, false, filter(app.RobotFilter_builder{DateCreatedFrom: hour(1), DateCreatedUntil: hour(4)}))
	x.NoError(err)
	x.Equal([]string{"c"}, got, "the interval among the Lister's rows")

	d.TakeListings()
	d.Take()
	d.Refuse(pdid.Id(vs[1].GetId()))
	got, err = listed(t, in, s, 50, false,
		filter(app.RobotFilter_builder{Ref: vs[1].Ref(), DateCreatedFrom: hour(0)}),
		filter(app.RobotFilter_builder{Ref: vs[3].Ref(), DateCreatedFrom: hour(0)}))
	x.NoError(err)
	x.Equal([]string{"d"}, got)
	x.Empty(d.TakeListings(), "every filter named its row, so nothing was listed")
	qs := d.Take()
	x.Len(qs, 1, "one Check a List")
	x.Len(qs[0].Items, 2)
}
