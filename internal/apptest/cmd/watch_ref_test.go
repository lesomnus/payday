package cmd_test

import (
	"fmt"
	"testing"

	"github.com/lesomnus/z"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/relation"

	app "github.com/lesomnus/payday/internal/apptest"
)

// A watch takes a `ref` and nothing beside it (payday#494). The List reads
// every field a filter sets as one more condition, so a stream that went on
// the ref and dropped the rest would be the same filter meaning two things.
// Set is presence, not value: a bound of zero is a condition like any other,
// and a map is set when it holds something.

// TestAWatchTakesARefAndNothingBeside: each kind the test app's filters have
// -- an edge, an edge to another package, a time, a nullable time, an integer
// set to zero, a map -- refused beside a ref, by name, at the filter's index.
func TestAWatchTakesARefAndNothingBeside(t *testing.T) {
	b, ctx := build(t)
	vs := b.ranged(t, ctx, b.Tenant, "")
	in := b.as(ctx)
	ref := vs[0].Ref()
	other := app.RobotFilter_builder{Ref: vs[1].Ref()}.Build()

	for name, f := range map[string]app.RobotFilter_builder{
		"tenant":              {Ref: ref, Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()},
		"thing":               {Ref: ref, Thing: app.ThingRef_builder{Id: vs[5].GetId()}.Build()},
		"date_created_from":   {Ref: ref, DateCreatedFrom: hour(0)},
		"date_created_until":  {Ref: ref, DateCreatedUntil: hour(6)},
		"date_attested_from":  {Ref: ref, DateAttestedFrom: hour(0)},
		"date_attested_until": {Ref: ref, DateAttestedUntil: hour(6)},
		"runs_from":           {Ref: ref, RunsFrom: z.Ptr[int64](0)},
		"runs_until":          {Ref: ref, RunsUntil: z.Ptr[int64](0)},
	} {
		t.Run(name, func(t *testing.T) {
			err := b.Walled.Robot().Watch(app.RobotWatchRequest_builder{Filters: []*app.RobotFilter{other, filter(f)}}.Build(), newFakeStream(in))
			require.Equal(t, codes.InvalidArgument, status.Code(err), "%v", err)
			require.Contains(t, status.Convert(err).Message(), fmt.Sprintf("filters[1]: a watch takes a ref and nothing beside it, and this filter also sets %s,", name))
		})
	}

	t.Run("the lowest numbered of several is the one named", func(t *testing.T) {
		f := filter(app.RobotFilter_builder{Ref: ref, RunsUntil: z.Ptr[int64](0), Thing: app.ThingRef_builder{Id: vs[5].GetId()}.Build(), DateCreatedFrom: hour(0)})
		err := b.Walled.Robot().Watch(app.RobotWatchRequest_builder{Filters: []*app.RobotFilter{f}}.Build(), newFakeStream(in))
		require.Equal(t, codes.InvalidArgument, status.Code(err), "%v", err)
		require.Contains(t, status.Convert(err).Message(), "also sets thing,")
	})

	t.Run("without a ref it is the naming that is asked for", func(t *testing.T) {
		for _, f := range []app.RobotFilter_builder{
			{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()},
			{DateCreatedFrom: hour(0)},
			{},
		} {
			err := b.Walled.Robot().Watch(app.RobotWatchRequest_builder{Filters: []*app.RobotFilter{filter(f)}}.Build(), newFakeStream(in))
			require.Equal(t, codes.InvalidArgument, status.Code(err), "%v", err)
			require.Contains(t, status.Convert(err).Message(), "filters[0]: a watch says which rows it is about by naming them")
		}
	})
}

// TestAWatchOfARefAloneWatches: the ref on its own, as before.
func TestAWatchOfARefAloneWatches(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	vs := b.ranged(t, ctx, b.Tenant, "")

	_, c, stop := b.watching(t, app.RobotWatchRequest_builder{Filters: []*app.RobotFilter{
		filter(app.RobotFilter_builder{Ref: vs[0].Ref()}),
		filter(app.RobotFilter_builder{Ref: vs[2].Ref()}),
	}}.Build())
	defer stop()

	res := next(t, c)
	got := []string{}
	for _, v := range res.GetItems() {
		got = append(got, v.GetValue().GetAlias())
	}
	x.ElementsMatch([]string{"a", "c"}, got)
}

// TestAListTakesWhatAWatchRefuses: the same filters, to the List, are both
// conditions -- the row named and the condition beside it -- which is the
// meaning the watch would have dropped.
func TestAListTakesWhatAWatchRefuses(t *testing.T) {
	b, ctx := build(t)
	vs := b.ranged(t, ctx, b.Tenant, "")
	in := b.as(ctx)

	// b has runs 0 and was made at hour(1).
	for name, c := range map[string]struct {
		f    app.RobotFilter_builder
		want []string
	}{
		"a bound it meets":    {app.RobotFilter_builder{Ref: vs[1].Ref(), RunsFrom: z.Ptr[int64](0)}, []string{"b"}},
		"a bound it misses":   {app.RobotFilter_builder{Ref: vs[1].Ref(), RunsFrom: z.Ptr[int64](1)}, []string{}},
		"a time it meets":     {app.RobotFilter_builder{Ref: vs[1].Ref(), DateCreatedUntil: hour(2)}, []string{"b"}},
		"a time it misses":    {app.RobotFilter_builder{Ref: vs[1].Ref(), DateCreatedUntil: hour(1)}, []string{}},
		"the tenant it is in": {app.RobotFilter_builder{Ref: vs[1].Ref(), Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()}, []string{"b"}},
		"a thing it has not":  {app.RobotFilter_builder{Ref: vs[1].Ref(), Thing: app.ThingRef_builder{Id: vs[5].GetId()}.Build()}, []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := listed(t, in, b.Walled, 10, false, filter(c.f))
			require.NoError(t, err)
			require.Equal(t, c.want, got)
		})
	}
}

// TestAGuardedWatchTakesARefAndNothingBeside: with a Guard installed the rule
// is the same, and it is said before the relations are asked anything --
// the refusal is the filter's, not the caller's.
func TestAGuardedWatchTakesARefAndNothingBeside(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	vs := b.ranged(t, ctx, b.Tenant, "")
	in := b.as(ctx)

	d := pdtest.NewEngine(t)
	s := guarded(t, b, d, relation.Options{})

	err := s.Robot().Watch(app.RobotWatchRequest_builder{Filters: []*app.RobotFilter{
		filter(app.RobotFilter_builder{Ref: vs[0].Ref(), Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()}),
	}}.Build(), newFakeStream(in))
	x.Equal(codes.InvalidArgument, status.Code(err), "%v", err)
	x.Contains(status.Convert(err).Message(), "also sets tenant,")
	x.Empty(d.Take(), "no Check for a filter refused")

	err = s.Robot().Watch(app.RobotWatchRequest_builder{Filters: []*app.RobotFilter{
		filter(app.RobotFilter_builder{Ref: vs[0].Ref(), RunsUntil: z.Ptr[int64](0)}),
	}}.Build(), newFakeStream(in))
	x.Equal(codes.InvalidArgument, status.Code(err), "%v", err)
	x.Contains(status.Convert(err).Message(), "also sets runs_until,")
	x.Empty(d.Take(), "no Check for a filter refused")

	// And the ref alone is watched through the Guard, which checks it.
	b.Walled = s
	_, c, stop := b.watching(t, app.RobotWatchRequest_builder{Filters: []*app.RobotFilter{filter(app.RobotFilter_builder{Ref: vs[0].Ref()})}}.Build())
	defer stop()
	res := next(t, c)
	x.Len(res.GetItems(), 1)
	x.NotEmpty(d.Take(), "the ref was checked")
}

// TestAHolderWatchTakesARefAndNothingBeside: payday's own entity, whose
// filter has a map. A map is set when it holds something: labels beside a ref
// are refused, and an empty map is no condition at all.
func TestAHolderWatchTakesARefAndNothingBeside(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	bob, err := b.Ungated.Holder().Add(ctx, app.HolderAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Alias:  "bob",
	}.Build())
	x.NoError(err)
	ref := app.HolderRef_builder{Id: bob.GetId()}.Build()

	conn := pdtest.Serve(t, b.grpc(t, pdtest.Logging(t)))
	wctx := b.travels(t.Context())
	c := app.NewClient(conn).Holder()

	for name, f := range map[string]*app.HolderFilter{
		"labels": app.HolderFilter_builder{Ref: ref, Labels: map[string]string{"team": ""}}.Build(),
		"tenant": app.HolderFilter_builder{Ref: ref, Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()}.Build(),
	} {
		t.Run(name, func(t *testing.T) {
			out, err := c.Watch(wctx, app.HolderWatchRequest_builder{Filters: []*app.HolderFilter{f}}.Build())
			require.NoError(t, err)
			_, err = out.Recv()
			require.Equal(t, codes.InvalidArgument, status.Code(err), "%v", err)
			require.Contains(t, status.Convert(err).Message(), "also sets "+name+",")
		})
	}

	t.Run("an empty map", func(t *testing.T) {
		out, err := c.Watch(wctx, app.HolderWatchRequest_builder{Filters: []*app.HolderFilter{
			app.HolderFilter_builder{Ref: ref, Labels: map[string]string{}}.Build(),
		}}.Build())
		require.NoError(t, err)
		res, err := out.Recv()
		require.NoError(t, err)
		require.Len(t, res.GetItems(), 1)
		require.Equal(t, "bob", res.GetItems()[0].GetValue().GetAlias())
	})
}
