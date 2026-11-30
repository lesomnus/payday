package cmd_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/lesomnus/z"
	"github.com/protobuf-orm/ent/dialect"
	"github.com/protobuf-orm/ent/dialect/sql/sqlpage"
	"github.com/protobuf-orm/protoc-gen-orm-ent/runtime/enttx"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/lesomnus/payday/audit"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/relation"
	"github.com/lesomnus/payday/resource"
	"github.com/lesomnus/protobuf-patch/patch"

	app "github.com/lesomnus/payday/internal/apptest"
	entcell "github.com/lesomnus/payday/internal/apptest/internal/ent/cell"
	"github.com/lesomnus/payday/internal/apptest/internal/ent/predicate"
	"github.com/lesomnus/payday/internal/apptest/server/bare"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// The read half of asking a relationship engine (payday#338): the walled
// sink decides, before any query a request shapes, which rows of an entity
// the relations let the call match, and the scope it meets the wall with
// makes that a predicate. What the engine is here is a map of refused
// objects; what is under test is that a refused row is a row behind the wall
// to every request -- the same answer, the same calls to the engine.

// denier is a Checker, and a Lister, that refuses the objects it was told
// to, and keeps every query and listing it was asked. `refuse`, when set,
// decides instead, for a test whose answer depends on which call is asking;
// `readable`, when set, is what it lists, and every object when it is not.
type denier struct {
	mu       sync.Mutex
	denied   map[pdid.Id]bool
	queries  []relation.Query
	listings []relation.Listing
	refuse   func(relation.Query, relation.Item) bool
	readable func(relation.Listing) ([]pdid.Id, bool)
	fail     func(context.Context) error
}

func newDenier() *denier { return &denier{denied: map[pdid.Id]bool{}} }

func (d *denier) deny(ids ...[]byte) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, v := range ids {
		d.denied[pdid.Id(v)] = true
	}
}

func (d *denier) Check(ctx context.Context, q relation.Query) ([]bool, error) {
	d.mu.Lock()
	d.queries = append(d.queries, q)
	fail := d.fail
	d.mu.Unlock()
	if fail != nil {
		if err := fail(ctx); err != nil {
			return nil, err
		}
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]bool, len(q.Items))
	for i, v := range q.Items {
		out[i] = !d.denied[v.Object]
		if d.refuse != nil {
			out[i] = !d.refuse(q, v)
		}
	}
	return out, nil
}

func (d *denier) Readable(ctx context.Context, q relation.Listing) ([]pdid.Id, bool, error) {
	d.mu.Lock()
	d.listings = append(d.listings, q)
	fail, readable := d.fail, d.readable
	d.mu.Unlock()
	if fail != nil {
		if err := fail(ctx); err != nil {
			return nil, false, err
		}
	}
	if readable == nil {
		return nil, true, nil
	}
	ids, all := readable(q)
	return ids, all, nil
}

// asked is every query so far, and forgets them.
func (d *denier) asked() []relation.Query {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := d.queries
	d.queries = nil
	return out
}

// listed is every listing so far, and forgets them.
func (d *denier) listed() []relation.Listing {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := d.listings
	d.listings = nil
	return out
}

// only is a `readable` that lists `ids` of every entity.
func only(ids ...[]byte) func(relation.Listing) ([]pdid.Id, bool) {
	return func(relation.Listing) ([]pdid.Id, bool) {
		out := []pdid.Id{}
		for _, v := range ids {
			out = append(out, pdid.Id(v))
		}
		return out, false
	}
}

// guarded is the walled stack of [built], with `d` asked about its reads
// through the generated constructor, and `scope` -- when one is given -- in
// place of the wall alone.
func guarded(t *testing.T, b *built, d relation.Checker, o relation.Options, scope ...bare.Scope) app.Server {
	t.Helper()
	if len(o.Entities) == 0 {
		o.Entities = []string{"app.Robot", "app.Cell"}
	}
	g, err := pd.NewRelations(d, o)
	require.NoError(t, err)
	return walledWith(t, b, g, scope...)
}

// walledWith is the walled stack, with `g` installed when it is not nil.
func walledWith(t *testing.T, b *built, g *relation.Guard, scope ...bare.Scope) app.Server {
	t.Helper()
	// The trail, and the recorder a Watch is told of a write by.
	return walledRecording(t, b, g, bare.Recorders{pd.Recorder(audit.Contents{}), pd.WatchRecorder(b.Watch)}, scope...)
}

// walledRecording is [walledWith] with the writes told to `rec`.
func walledRecording(t *testing.T, b *built, g *relation.Guard, rec bare.Recorder, scope ...bare.Scope) app.Server {
	t.Helper()
	s := bare.Scope(pd.Wall())
	if len(scope) > 0 {
		s = bare.Scopes(append([]bare.Scope{s}, scope...))
	}
	sink, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()), bare.WithRecorder(rec), bare.WithScope(s))
	require.NoError(t, err)
	sink = sink.WithWatch(b.Watch)
	if g != nil {
		sink = sink.WithRelations(g)
	}
	stack, err := app.Build(sink, pd.AuditBuild(), pd.SecretBuild(), pd.GateBuild())
	require.NoError(t, err)
	return stack
}

// hidingCell is a scope that keeps one cell from everybody: what the wall does
// to a row of another tenant, done to a row of the caller's own, so that a
// row the scope hides and a row the relations refuse can be the same row.
type hidingCell struct {
	bare.Unscoped
	id pdid.Id
}

func (h hidingCell) CellScope(context.Context) (predicate.Cell, error) {
	return entcell.IdNEQ(uuid.UUID(h.id)), nil
}

// cellIn is a cell of `tenant`, within `within` when that is not nil.
func (b *built) cellIn(t *testing.T, ctx context.Context, tenant pdid.Id, alias string, within []byte) *app.Cell {
	t.Helper()
	req := app.CellAddRequest_builder{Tenant: app.TenantRef_builder{Id: tenant.Bytes()}.Build(), Alias: alias}
	if within != nil {
		req.Within = app.CellRef_builder{Id: within}.Build()
	}
	v, err := b.Ungated.Cell().Add(ctx, req.Build())
	require.NoError(t, err)
	return v
}

// robotIn is a robot of `b`'s tenant in `cell`.
func (b *built) robotIn(t *testing.T, ctx context.Context, alias string, cell []byte) *app.Robot {
	t.Helper()
	v, err := b.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Cell:   app.CellRef_builder{Id: cell}.Build(),
		Alias:  alias,
		Secret: []byte("hunter2"),
	}.Build())
	require.NoError(t, err)
	return v
}

func bytesOf(t *testing.T, m proto.Message) []byte {
	t.Helper()
	v, err := proto.MarshalOptions{Deterministic: true}.Marshal(m)
	require.NoError(t, err)
	return v
}

// sameAnswer is whether every error is the first, code and message: what a
// caller can tell apart.
func sameAnswer(t *testing.T, errs ...error) {
	t.Helper()
	for i, err := range errs[1:] {
		require.True(t, proto.Equal(status.Convert(errs[0]).Proto(), status.Convert(err).Proto()), "%d: %v is not %v", i+1, err, errs[0])
	}
}

// absentRef is a reference by identifier to a robot that was never there.
func absentRef() *app.RobotRef {
	return app.RobotRef_builder{Id: pdid.New(pd.RobotDomain).Bytes()}.Build()
}

// TestAGuardThatAllowsEverythingChangesNothing: the same requests against
// the walled stack with no Guard, and with one that allows every row and
// lists every row, answer the same bytes -- by key and by name, filters by
// key and by alias, pages and their `next`, selects, a Patch, an Apply, an
// Erase, a Patch naming an edge by a slug that names nothing, a Watch's
// snapshot -- and a Guard made and not installed is never called.
func TestAGuardThatAllowsEverythingChangesNothing(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	robot := b.robotIn(t, ctx, "arm", cell.GetId())
	more := b.sow(ctx, x, b.Tenant, 5, "arm-")
	holder, err := b.Ungated.Holder().Add(ctx, app.HolderAddRequest_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "probe"}.Build())
	x.NoError(err)

	unused := newDenier()
	unused.deny(robot.GetId(), cell.GetId())
	_, err = pd.NewRelations(unused, relation.Options{Entities: []string{"*.*"}})
	x.NoError(err)
	all := newDenier()
	none := walledWith(t, b, nil)
	asked := guarded(t, b, all, relation.Options{Entities: []string{"*.*"}})

	acme := func() *app.TenantRef { return app.TenantRef_builder{Alias: z.Ptr("acme")}.Build() }
	slug := func(alias string) *app.RobotRef {
		return app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: acme(), Alias: z.Ptr(alias)}.Build()}.Build()
	}
	sel := app.RobotSelect_builder{Alias: new(true), Cell: app.CellSelect_builder{Alias: new(true), Tenant: app.TenantSelect_builder{Alias: new(true)}.Build()}.Build()}.Build()
	answer := func(v proto.Message, err error) []byte {
		if err != nil {
			return []byte(status.Convert(err).String())
		}
		return bytesOf(t, v)
	}
	run := 0
	answers := func(s app.Server) [][]byte {
		out := [][]byte{}
		for _, ref := range []*app.RobotRef{robot.Ref(), slug("arm"), slug("nobody"), absentRef()} {
			out = append(out, answer(s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: ref, Select: sel}.Build())))
		}
		for _, fs := range [][]*app.RobotFilter{
			nil,
			{app.RobotFilter_builder{Tenant: acme()}.Build()},
			{app.RobotFilter_builder{Ref: robot.Ref()}.Build(), app.RobotFilter_builder{Ref: slug("arm-b")}.Build(), app.RobotFilter_builder{Ref: more[3].Ref()}.Build()},
		} {
			for _, order := range []app.RobotListOrder{app.RobotListOrder_ROBOT_LIST_ORDER_UNSPECIFIED, app.RobotListOrder_ROBOT_LIST_ORDER_ALIAS} {
				after := ""
				for {
					res, err := s.Robot().List(b.as(ctx), app.RobotListRequest_builder{Size: 2, After: after, Order: order, Select: sel, Filters: fs}.Build())
					out = append(out, answer(res, err))
					if after = res.GetNext(); after == "" {
						break
					}
				}
			}
		}
		patched, err := s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: robot.Ref(), DateUpdatedForce: new(true)}.Build())
		if err == nil {
			patched.ClearDateUpdated()
		}
		out = append(out, answer(patched, err))
		applied, err := s.Robot().Apply(b.as(ctx), app.RobotApplyRequest_builder{Ref: slug("arm"), Patch: patch.MustNewUntyped(patch.Target(patch.Name("alias")).Test(patch.Str("arm")))}.Build())
		if err == nil {
			applied.ClearDateUpdated()
		}
		out = append(out, answer(applied, err))
		out = append(out, answer(s.Robot().Erase(b.as(ctx), absentRef())))
		out = append(out, answer(s.Holder().Patch(b.as(ctx), app.HolderPatchRequest_builder{
			Ref: app.HolderRef_builder{Id: holder.GetId()}.Build(), DateUpdatedForce: z.Ptr(true), Robot: slug("nobody"),
		}.Build())))
		return out
	}
	// An Add and an AddMany, after every read above has been asked of both:
	// they leave rows the reads would find.
	adds := func(s app.Server) [][]byte {
		out := [][]byte{}
		// An Add and an AddMany, with their rows' own keys, stamps and the
		// names this run gave them taken out: what is left is what either
		// server made of the same request.
		made := func(v *app.Robot, err error) []byte {
			if err == nil {
				v = proto.CloneOf(v)
				v.SetId(nil)
				v.ClearDateCreated()
				v.ClearDateUpdated()
				v.SetAlias("")
			}
			return answer(v, err)
		}
		run++
		adding := func(alias string, tenant *app.TenantRef) *app.RobotAddRequest {
			return app.RobotAddRequest_builder{Tenant: tenant, Cell: app.CellRef_builder{Id: cell.GetId()}.Build(), Alias: alias}.Build()
		}
		out = append(out, made(s.Robot().Add(b.as(ctx), adding("made-"+string(rune('0'+run)), acme()))))
		out = append(out, made(s.Robot().Add(b.as(ctx), adding("arm", acme()))))
		out = append(out, made(s.Robot().Add(b.as(ctx), adding("nobody", app.TenantRef_builder{Alias: z.Ptr("nobody")}.Build()))))
		many, err := s.Robot().AddMany(b.as(ctx), app.RobotAddManyRequest_builder{Items: []*app.RobotAddRequest{
			adding("", acme()), adding("arm", acme()),
		}}.Build())
		out = append(out, answer(many, err))
		out = append(out, answer(s.Holder().Add(b.as(ctx), app.HolderAddRequest_builder{Tenant: acme(), Robot: slug("nobody")}.Build())))
		return out
	}
	want, got := answers(none), answers(asked)
	want, got = append(want, adds(none)...), append(got, adds(asked)...)
	x.Len(got, len(want))
	for i := range want {
		x.Equal(string(want[i]), string(got[i]), "answer %d", i)
	}
	x.NotEmpty(all.asked(), "the Guard was not asked, so this compared nothing")
	x.NotEmpty(all.listed(), "the Lister was not asked, so this compared nothing")

	// A Watch's snapshot, over the wire.
	snapshot := func(s app.Server) []byte {
		b.Walled = s
		_, c, stop := b.watching(t, app.RobotWatchRequest_builder{Filters: []*app.RobotFilter{
			app.RobotFilter_builder{Ref: robot.Ref()}.Build(), app.RobotFilter_builder{Ref: more[0].Ref()}.Build(),
		}}.Build())
		defer stop()
		return bytesOf(t, next(t, c))
	}
	x.Equal(snapshot(none), snapshot(asked))
	x.Empty(unused.asked())
	x.Empty(unused.listed())
}

// TestARefusedGetIsTheWallsNotFound: a row the relations refuse is answered
// in the code and the words of a row behind the wall, so a caller cannot tell
// which hid it.
func TestARefusedGetIsTheWallsNotFound(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	refused := b.robotIn(t, ctx, "refused", cell.GetId())
	allowed := b.robotIn(t, ctx, "allowed", cell.GetId())
	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	x.NoError(err)
	walled := b.sow(ctx, x, pdid.Id(other.GetId()), 1, "theirs-")[0]

	d := newDenier()
	d.deny(refused.GetId())
	s := guarded(t, b, d, relation.Options{})

	_, wall := s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: walled.Ref()}.Build())
	x.Equal(codes.NotFound, status.Code(wall))
	_, err = s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: refused.Ref()}.Build())
	x.Equal(codes.NotFound, status.Code(err))
	x.True(proto.Equal(status.Convert(wall).Proto(), status.Convert(err).Proto()), "%v is not %v", err, wall)

	got, err := s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: allowed.Ref()}.Build())
	x.NoError(err)
	x.Equal("allowed", got.GetAlias())

	// The same over the wire, which is where a caller tells answers apart.
	b.Walled = s
	conn := pdtest.Serve(t, b.grpc(t, pdtest.Logging(t)))
	c := app.NewClient(conn)
	_, wall = c.Robot().Get(b.travels(ctx), app.RobotGetRequest_builder{Ref: walled.Ref()}.Build())
	_, err = c.Robot().Get(b.travels(ctx), app.RobotGetRequest_builder{Ref: refused.Ref()}.Build())
	x.Equal(codes.NotFound, status.Code(err))
	x.True(proto.Equal(status.Convert(wall).Proto(), status.Convert(err).Proto()), "%v is not %v", err, wall)
}

// TestARefusedCarriedRowIsTheWallsReference pins first what the scope makes
// of an edge whose target it hides -- the reference, the identifier alone --
// and then holds the relations to it: the same row, hidden one way and then
// the other, is the same bytes. At the first edge and at the second.
//
// apptest has no edge that is a list, so the list case is not here: what
// handles it is the same walk, over each element.
func TestARefusedCarriedRowIsTheWallsReference(t *testing.T) {
	b, ctx := build(t)
	outer := b.cellIn(t, ctx, b.Tenant, "hall", nil)
	inner := b.cellIn(t, ctx, b.Tenant, "bay", outer.GetId())
	robot := b.robotIn(t, ctx, "arm", inner.GetId())

	sel := app.RobotSelect_builder{
		Alias: new(true),
		Cell: app.CellSelect_builder{
			Alias:  new(true),
			Tenant: app.TenantSelect_builder{Alias: new(true)}.Build(),
			Within: app.CellSelect_builder{Alias: new(true)}.Build(),
		}.Build(),
	}.Build()

	for _, tt := range []struct {
		name string
		cell *app.Cell
		want func(x *require.Assertions, v *app.Robot)
	}{
		{"the edge's target", inner, func(x *require.Assertions, v *app.Robot) {
			x.True(proto.Equal(app.Cell_builder{Id: inner.GetId()}.Build(), v.GetCell()), "%v", v.GetCell())
		}},
		{"its target's target", outer, func(x *require.Assertions, v *app.Robot) {
			x.Equal("bay", v.GetCell().GetAlias())
			x.Equal("acme", v.GetCell().GetTenant().GetAlias())
			x.True(proto.Equal(app.Cell_builder{Id: outer.GetId()}.Build(), v.GetCell().GetWithin()), "%v", v.GetCell().GetWithin())
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			x := require.New(t)
			hidden := walledWith(t, b, nil, hidingCell{id: pdid.Id(tt.cell.GetId())})
			d := newDenier()
			d.deny(tt.cell.GetId())
			refused := guarded(t, b, d, relation.Options{})

			// The wall's answer, pinned.
			byScope, err := hidden.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: robot.Ref(), Select: sel}.Build())
			x.NoError(err)
			x.Equal("arm", byScope.GetAlias())
			tt.want(x, byScope)

			// And the relations', the same.
			byRelation, err := refused.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: robot.Ref(), Select: sel}.Build())
			x.NoError(err)
			x.Equal(bytesOf(t, byScope), bytesOf(t, byRelation))

			// A List carries it as a Get does.
			listed, err := hidden.Robot().List(b.as(ctx), app.RobotListRequest_builder{Select: sel}.Build())
			x.NoError(err)
			x.Len(listed.GetItems(), 1)
			tt.want(x, listed.GetItems()[0])
			listedByRelation, err := refused.Robot().List(b.as(ctx), app.RobotListRequest_builder{Select: sel}.Build())
			x.NoError(err)
			x.Equal(bytesOf(t, listed), bytesOf(t, listedByRelation))
		})
	}
}

// TestARefusedChildOfAListEdgeIsLeftOut: a list edge's children are a query
// of their own, which the server behind narrows -- the wall leaves a hidden
// child out, where it leaves a single edge's target as its reference. So the
// relations do: a refused row a list carries is dropped. apptest has no list
// edge; a response's repeated entity field is the same shape to the walk.
func TestARefusedChildOfAListEdgeIsLeftOut(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	vs := b.sow(ctx, x, b.Tenant, 3, "arm-")
	d := newDenier()
	d.deny(vs[1].GetId())
	g, err := pd.NewRelations(d, relation.Options{Entities: []string{"app.Robot"}})
	x.NoError(err)

	res := app.RobotListResponse_builder{Items: vs}.Build()
	x.NoError(g.Carried(b.as(ctx), app.RobotService_List_FullMethodName, res))
	x.Len(res.GetItems(), 2)
	x.Equal(vs[0].GetId(), res.GetItems()[0].GetId())
	x.Equal(vs[2].GetId(), res.GetItems()[1].GetId())
	x.Len(d.asked(), 1)

	// A child that is only its key is still a child, and asked about.
	many := app.RobotAddManyResponse_builder{Items: []*app.Robot{app.Robot_builder{Id: vs[1].GetId()}.Build()}}.Build()
	x.NoError(g.Carried(b.as(ctx), app.RobotService_List_FullMethodName, many))
	x.Empty(many.GetItems())
}

// TestARowNamedByKeyIsAskedAboutBeforeItIsRead: a row a request names by key
// is asked about before anything is read, whether or not it is there. So a
// refused row, a row behind the wall and a row that never was answer alike
// for every request that names one -- what they answer, and how many times
// the engine was asked to answer it.
func TestARowNamedByKeyIsAskedAboutBeforeItIsRead(t *testing.T) {
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	refused := b.robotIn(t, ctx, "refused", cell.GetId())
	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	require.NoError(t, err)
	walled := b.sow(ctx, require.New(t), pdid.Id(other.GetId()), 1, "theirs-")[0]
	d := newDenier()
	d.deny(refused.GetId())
	s := guarded(t, b, d, relation.Options{})

	for _, tt := range []struct {
		name string
		call func(ref *app.RobotRef) (proto.Message, error)
	}{
		{"a Get", func(ref *app.RobotRef) (proto.Message, error) {
			return s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: ref}.Build())
		}},
		{"a Patch", func(ref *app.RobotRef) (proto.Message, error) {
			return s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: ref, DateUpdatedForce: new(true), Alias: z.Ptr("renamed")}.Build())
		}},
		{"a Patch that changes nothing", func(ref *app.RobotRef) (proto.Message, error) {
			return s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: ref, DateUpdatedForce: new(true)}.Build())
		}},
		{"a Patch with an alias that is not one", func(ref *app.RobotRef) (proto.Message, error) {
			return s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: ref, DateUpdatedForce: new(true), Alias: z.Ptr("  !! not an alias !!  ")}.Build())
		}},
		{"a Patch with a version that is not the row's", func(ref *app.RobotRef) (proto.Message, error) {
			return s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: ref, DateUpdated: timestamppb.New(time.Unix(1, 0)), Alias: z.Ptr("x")}.Build())
		}},
		{"an Apply whose test fails", func(ref *app.RobotRef) (proto.Message, error) {
			return s.Robot().Apply(b.as(ctx), app.RobotApplyRequest_builder{Ref: ref, Patch: patch.MustNewUntyped(patch.Target(patch.Name("alias")).Test(patch.Str("wrong")))}.Build())
		}},
		{"an Erase", func(ref *app.RobotRef) (proto.Message, error) {
			return s.Robot().Erase(b.as(ctx), ref)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			x := require.New(t)
			answers, calls := [][]byte{}, []int{}
			for _, ref := range []*app.RobotRef{refused.Ref(), walled.Ref(), absentRef()} {
				v, err := tt.call(ref)
				if err != nil {
					answers = append(answers, []byte(status.Convert(err).String()))
				} else {
					answers = append(answers, bytesOf(t, v))
				}
				calls = append(calls, len(d.asked()))
			}
			x.Equal(answers[0], answers[1], "refused and walled")
			x.Equal(answers[0], answers[2], "refused and absent")
			x.Equal([]int{1, 1, 1}, calls, "the engine was asked a different number of times")
		})
	}
	got, err := b.Ungated.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: refused.Ref()}.Build())
	require.NoError(t, err)
	require.Equal(t, "refused", got.GetAlias(), "a refused row was written")
}

// TestARowNamedByNameIsWrittenByItsKey: a name is resolved once, through the
// wall and the call's decision, and the request reaches the server behind by
// the key it resolved to. Resolved twice -- `bare` resolves a slug again on
// its way to a write -- a name moved to another row in between was a write
// to a row nobody asked about and nobody asked the engine about.
func TestARowNamedByNameIsWrittenByItsKey(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	asked := b.robotIn(t, ctx, "named", cell.GetId())
	other := b.robotIn(t, ctx, "other", cell.GetId())

	// Between the resolve and the write -- while the engine is asked about
	// the key the name resolved to -- the name moves to the other row.
	d := newDenier()
	moved := false
	d.refuse = func(_ relation.Query, v relation.Item) bool {
		if v.Object == pdid.Id(asked.GetId()) && !moved {
			moved = true
			b.Ent.Robot.UpdateOneId(uuid.UUID(asked.GetId())).SetAlias("was-named").ExecX(ctx)
			b.Ent.Robot.UpdateOneId(uuid.UUID(other.GetId())).SetAlias("named").ExecX(ctx)
		}
		return false
	}
	s := guarded(t, b, d, relation.Options{})
	got, err := s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{
		Ref:              app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: z.Ptr("named")}.Build()}.Build(),
		DateUpdatedForce: new(true),
		Keeper:           z.Ptr("patched"),
	}.Build())
	x.NoError(err)
	x.True(moved)
	x.Equal(asked.GetId(), got.GetId(), "the write went to the row the name was moved to")
	x.Equal("patched", b.Ent.Robot.GetX(ctx, uuid.UUID(asked.GetId())).Keeper)
	x.Empty(b.Ent.Robot.GetX(ctx, uuid.UUID(other.GetId())).Keeper)
}

// TestARefusedRowANamedWriteMeetsIsTheWalls: a Patch, an Apply and an Erase
// put the row they name behind the wall when the relations hide it, and run
// as they always do -- so what they answer before they reach the row, and what
// they answer when they do, is what a row behind the wall or a row never there
// gets. By identifier and by slug.
func TestARefusedRowANamedWriteMeetsIsTheWalls(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	refused := b.robotIn(t, ctx, "refused", cell.GetId())
	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	x.NoError(err)
	walled := b.sow(ctx, x, pdid.Id(other.GetId()), 1, "theirs-")[0]
	d := newDenier()
	d.deny(refused.GetId())
	s := guarded(t, b, d, relation.Options{})
	refs := []*app.RobotRef{refused.Ref(), walled.Ref(), absentRef()}
	bySlug := func(alias string) *app.RobotRef {
		return app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: z.Ptr(alias)}.Build()}.Build()
	}

	each := func(name string, call func(ref *app.RobotRef) error) {
		t.Run(name, func(t *testing.T) {
			errs := []error{}
			for _, ref := range refs {
				errs = append(errs, call(ref))
			}
			require.Error(t, errs[0])
			sameAnswer(t, errs...)
			// By slug: the refused row's alias answers what an alias nobody
			// has does.
			sameAnswer(t, call(bySlug("nobody")), call(bySlug("refused")))
		})
	}
	each("a Patch with an alias that is not one", func(ref *app.RobotRef) error {
		_, err := s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: ref, DateUpdatedForce: new(true), Alias: z.Ptr("  !! not an alias !!  ")}.Build())
		return err
	})
	each("a Patch with a version that is not the row's", func(ref *app.RobotRef) error {
		_, err := s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: ref, DateUpdated: timestamppb.New(time.Unix(1, 0)), Alias: z.Ptr("x")}.Build())
		return err
	})
	each("an Apply whose document does not compile", func(ref *app.RobotRef) error {
		_, err := s.Robot().Apply(b.as(ctx), app.RobotApplyRequest_builder{Ref: ref, Patch: patch.MustNewUntyped(patch.Target(patch.Name("nope")).Assign(patch.Str("x")))}.Build())
		return err
	})
	each("an Apply whose test fails", func(ref *app.RobotRef) error {
		_, err := s.Robot().Apply(b.as(ctx), app.RobotApplyRequest_builder{Ref: ref, Patch: patch.MustNewUntyped(patch.Target(patch.Name("alias")).Test(patch.Str("wrong")))}.Build())
		return err
	})

	t.Run("an Erase", func(t *testing.T) {
		x := require.New(t)
		answers := [][]byte{}
		for _, ref := range append(refs, bySlug("refused"), bySlug("nobody")) {
			v, err := s.Robot().Erase(b.as(ctx), ref)
			x.NoError(err)
			answers = append(answers, bytesOf(t, v))
		}
		for _, v := range answers[1:] {
			x.Equal(answers[0], v)
		}
		_, err := b.Ungated.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: refused.Ref()}.Build())
		x.NoError(err, "a row hidden was erased")
	})
}

// TestANameIsReadAsTheCallerWould: a filter, and a slug, name a row by its
// alias, and the name was matched in SQL against a row the relations hide: a
// List of a row the caller may see answered whether the hidden tenant it is
// in was called what the filter said. Resolved first, as the caller would
// read it, a hidden target is a reference to no row -- what a name nobody has
// is -- and an allowed one still filters.
func TestANameIsReadAsTheCallerWould(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	robot := b.robotIn(t, ctx, "arm", cell.GetId())
	tenant := func(alias string) *app.TenantRef { return app.TenantRef_builder{Alias: z.Ptr(alias)}.Build() }

	listed := func(s app.Server, alias string) []byte {
		res, err := s.Robot().List(b.as(ctx), app.RobotListRequest_builder{Filters: []*app.RobotFilter{
			app.RobotFilter_builder{Ref: robot.Ref(), Tenant: tenant(alias)}.Build(),
		}}.Build())
		x.NoError(err)
		return bytesOf(t, res)
	}
	got := func(s app.Server, alias string) error {
		_, err := s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: tenant(alias), Alias: z.Ptr("arm")}.Build()}.Build()}.Build())
		return err
	}

	d := newDenier()
	d.deny(b.Tenant.Bytes())
	hidden := guarded(t, b, d, relation.Options{Entities: []string{"app.Robot", "app.Tenant"}})
	x.Equal(listed(hidden, "nope"), listed(hidden, "acme"), "the hidden tenant's alias is readable through a filter")
	x.Equal(codes.NotFound, status.Code(got(hidden, "acme")))
	sameAnswer(t, got(hidden, "nope"), got(hidden, "acme"))

	allowed := guarded(t, b, newDenier(), relation.Options{Entities: []string{"app.Robot", "app.Tenant"}})
	x.NotEqual(listed(allowed, "nope"), listed(allowed, "acme"), "an allowed target no longer filters")
	x.NoError(got(allowed, "acme"))
}

// TestAFilterSaysNothingOfARefusedRow: a List decides the rows it may match
// before its query, so a filter is evaluated only among rows the relations
// allow, as among rows the wall allows. A refused robot's thing, and whether
// a name is a refused robot's, change neither the answer nor how many times
// the engine is asked -- with padding filters or without: a name costs one
// Check whether or not it names a row.
func TestAFilterSaysNothingOfARefusedRow(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	one, err := b.Ungated.Thing().Add(ctx, app.ThingAddRequest_builder{Alias: "one"}.Build())
	x.NoError(err)
	two, err := b.Ungated.Thing().Add(ctx, app.ThingAddRequest_builder{Alias: "two"}.Build())
	x.NoError(err)
	hidden, err := b.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Thing:  app.ThingRef_builder{Id: one.GetId()}.Build(),
		Alias:  "zz-hidden",
	}.Build())
	x.NoError(err)
	pads := b.sow(ctx, x, b.Tenant, 9, "pad-")
	d := newDenier()
	d.deny(hidden.GetId())
	for _, v := range pads {
		d.deny(v.GetId())
	}
	s := guarded(t, b, d, relation.Options{})
	slug := func(alias string) *app.RobotRef {
		return app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: z.Ptr(alias)}.Build()}.Build()
	}

	type seen struct {
		answer        string
		checks, lists int
	}
	ask := func(padded bool, f *app.RobotFilter) seen {
		fs := []*app.RobotFilter{}
		if padded {
			for _, v := range pads {
				fs = append(fs, app.RobotFilter_builder{Ref: v.Ref()}.Build())
			}
		}
		fs = append(fs, f)
		res, err := s.Robot().List(b.as(ctx), app.RobotListRequest_builder{Size: 1, Filters: fs}.Build())
		out := seen{status.Convert(err).String(), len(d.asked()), len(d.listed())}
		if err == nil {
			out.answer = string(bytesOf(t, res))
		}
		return out
	}
	for _, padded := range []bool{false, true} {
		x.Equal(
			ask(padded, app.RobotFilter_builder{Ref: hidden.Ref(), Thing: app.ThingRef_builder{Id: two.GetId()}.Build()}.Build()),
			ask(padded, app.RobotFilter_builder{Ref: hidden.Ref(), Thing: app.ThingRef_builder{Id: one.GetId()}.Build()}.Build()),
			"padded: %v", padded)

		taken, free := ask(padded, app.RobotFilter_builder{Ref: slug("zz-hidden")}.Build()), ask(padded, app.RobotFilter_builder{Ref: slug("zz-nobody")}.Build())
		x.Equal(free.answer, taken.answer, "padded: %v", padded)
		x.Equal(free.lists, taken.lists, "padded: %v", padded)
		x.Equal(free.checks, taken.checks, "padded: %v", padded)
	}
}

// TestABoundedListIsOneCheck: a List whose every filter names its row by
// key is asked about those keys at once, and answers the allowed ones, by
// its ordinary cursor. A Watch's snapshot is such a List.
func TestABoundedListIsOneCheck(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	vs := b.sow(ctx, x, b.Tenant, 4, "arm-")
	d := newDenier()
	d.deny(vs[1].GetId())
	s := guarded(t, b, d, relation.Options{})
	fs := []*app.RobotFilter{}
	for _, v := range vs {
		fs = append(fs, app.RobotFilter_builder{Ref: v.Ref()}.Build())
	}

	got := []string{}
	after := ""
	for {
		res, err := s.Robot().List(b.as(ctx), app.RobotListRequest_builder{Size: 1, After: after, Order: app.RobotListOrder_ROBOT_LIST_ORDER_ALIAS, Filters: fs}.Build())
		x.NoError(err)
		for _, v := range res.GetItems() {
			got = append(got, v.GetAlias())
		}
		qs := d.asked()
		x.Len(qs, 1, "one Check a List")
		x.Len(qs[0].Items, 4)
		x.Empty(d.listed())
		if after = res.GetNext(); after == "" {
			break
		}
	}
	x.Equal([]string{"arm-a", "arm-c", "arm-d"}, got)

	b.Walled = s
	_, c, stop := b.watching(t, app.RobotWatchRequest_builder{Filters: fs[2:]}.Build())
	defer stop()
	res := next(t, c)
	x.Len(res.GetItems(), 2)
	listing := 0
	for _, q := range d.asked() {
		if q.By == app.RobotService_List_FullMethodName {
			listing++
		}
	}
	x.Equal(1, listing, "the snapshot was not one Check")
	x.Empty(d.listed())
}

// TestAnOpenListIsNarrowedByWhatTheListerSays: a List that names none of
// its rows is narrowed by the rows the adapter's Lister says the caller may
// read, before its query: pages and cursors are ordinary among them, and a
// cursor a caller wrote places the walk among those rows alone. Every row,
// when it says all; more than Most is ResourceExhausted; with no Lister it is
// Unimplemented, before anything is read; a List Skip says yes to is not
// narrowed.
func TestAnOpenListIsNarrowedByWhatTheListerSays(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	vs := b.sow(ctx, x, b.Tenant, 6, "arm-") // arm-a .. arm-f
	d := newDenier()
	d.readable = only(vs[0].GetId(), vs[2].GetId(), vs[4].GetId())
	s := guarded(t, b, d, relation.Options{})
	walk := func(s app.Server, after string) ([]string, error) {
		got := []string{}
		for {
			res, err := s.Robot().List(b.as(ctx), app.RobotListRequest_builder{Size: 2, After: after, Order: app.RobotListOrder_ROBOT_LIST_ORDER_ALIAS}.Build())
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

	got, err := walk(s, "")
	x.NoError(err)
	x.Equal([]string{"arm-a", "arm-c", "arm-e"}, got)
	ls := d.listed()
	x.Len(ls, 2, "once a page")
	x.Equal(relation.Listing{Frame: ls[0].Frame, Method: app.RobotService_List_FullMethodName, By: app.RobotService_List_FullMethodName, Entity: "app.Robot", Type: "robot"}, ls[0])
	x.Empty(d.asked())

	// A cursor written at a row the caller may not read.
	forged, err := sqlpage.Encode("alias", vs[1].GetAlias(), uuid.UUID(vs[1].GetId()))
	x.NoError(err)
	got, err = walk(s, forged)
	x.NoError(err)
	x.Equal([]string{"arm-c", "arm-e"}, got)

	d.readable = nil
	got, err = walk(s, "")
	x.NoError(err)
	x.Len(got, 6)

	d.readable = only(vs[0].GetId(), vs[1].GetId(), vs[2].GetId())
	_, err = walk(guarded(t, b, d, relation.Options{Most: 2}), "")
	x.Equal(codes.ResourceExhausted, status.Code(err), "%v", err)

	plain := newDenier()
	_, err = walk(guarded(t, b, relation.Func(plain.Check), relation.Options{}), "")
	x.Equal(codes.Unimplemented, status.Code(err), "%v", err)
	x.Empty(plain.asked())

	d.listed()
	got, err = walk(guarded(t, b, d, relation.Options{Skip: func(m string) bool { return m == app.RobotService_List_FullMethodName }}), "")
	x.NoError(err)
	x.Len(got, 6)
	x.Empty(d.listed())
}

// TestAWatchIsAskedThroughItsGetAndItsList: an entity Watch reads through
// the sink's Get and List, so what they refuse it does not send -- opening on
// a refused row, the snapshot, and a row refused after it was sent.
func TestAWatchIsAskedThroughItsGetAndItsList(t *testing.T) {
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	one := b.robotIn(t, ctx, "one", cell.GetId())
	two := b.robotIn(t, ctx, "two", cell.GetId())
	byRef := func(vs ...*app.Robot) *app.RobotWatchRequest {
		fs := []*app.RobotFilter{}
		for _, v := range vs {
			fs = append(fs, app.RobotFilter_builder{Ref: app.RobotRef_builder{Id: v.GetId()}.Build()}.Build())
		}
		return app.RobotWatchRequest_builder{Filters: fs}.Build()
	}

	t.Run("opened on a refused row, it is NotFound", func(t *testing.T) {
		x := require.New(t)
		d := newDenier()
		d.deny(two.GetId())
		b.Walled = guarded(t, b, d, relation.Options{})
		conn := pdtest.Serve(t, b.grpc(t, pdtest.Logging(t)))
		out, err := app.NewClient(conn).Robot().Watch(b.travels(ctx), byRef(one, two))
		x.NoError(err)
		_, err = out.Recv()
		x.Equal(codes.NotFound, status.Code(err))
	})

	t.Run("the snapshot holds only what is allowed", func(t *testing.T) {
		x := require.New(t)
		d := newDenier()
		// Refused by the time the snapshot is read, after the stream opened
		// on it: what a List under a Watch is asked about.
		d.refuse = func(q relation.Query, v relation.Item) bool {
			return q.By == app.RobotService_List_FullMethodName && v.Object == pdid.Id(two.GetId())
		}
		b.Walled = guarded(t, b, d, relation.Options{})
		_, c, stop := b.watching(t, byRef(one, two))
		defer stop()

		res := next(t, c)
		x.Len(res.GetItems(), 1)
		x.Equal(one.GetId(), res.GetItems()[0].GetId())

		listed := slices.DeleteFunc(d.asked(), func(q relation.Query) bool { return q.By != app.RobotService_List_FullMethodName })
		x.Len(listed, 1)
		x.Equal(app.RobotService_Watch_FullMethodName, listed[0].Method, "the outer method is the Watch")
	})

	t.Run("a row refused after it was sent is gone when it is next written", func(t *testing.T) {
		x := require.New(t)
		d := newDenier()
		b.Walled = guarded(t, b, d, relation.Options{})
		c0, c, stop := b.watching(t, byRef(one))
		defer stop()

		res := next(t, c)
		x.Len(res.GetItems(), 1)
		x.Equal("one", res.GetItems()[0].GetValue().GetAlias())

		// Refused, and then written: a write is what a stream is told of,
		// and the read back of it is refused. The write goes through the
		// stack the stream is on, which is what tells the stream, and asks
		// about the row it names -- so the engine here refuses the read back
		// alone, which is what a grant taken away between the two would do.
		d.refuse = func(q relation.Query, v relation.Item) bool {
			return q.By == app.RobotService_Get_FullMethodName && v.Object == pdid.Id(one.GetId())
		}
		_, err := c0.Robot().Patch(b.travels(ctx), app.RobotPatchRequest_builder{Ref: one.Ref(), DateUpdated: res.GetItems()[0].GetValue().GetDateUpdated(), Alias: z.Ptr("renamed")}.Build())
		x.NoError(err)

		res = next(t, c)
		x.Len(res.GetItems(), 1)
		x.Equal(one.GetId(), res.GetItems()[0].GetId())
		x.Nil(res.GetItems()[0].GetValue(), "a row refused is said as one gone")
	})
}

// TestAWriteNamingARefusedRowIsNotFound: the gate reads an edge's target
// behind the wall through the sink's Get before an Add or a Patch points at
// it -- an edge is a read -- so a row refused is one a write cannot name by
// an edge the gate reads. An edge to a global entity it does not read; see
// the relation package comment.
func TestAWriteNamingARefusedRowIsNotFound(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	refused := b.cellIn(t, ctx, b.Tenant, "refused", nil)
	allowed := b.cellIn(t, ctx, b.Tenant, "allowed", nil)
	d := newDenier()
	d.deny(refused.GetId())
	s := guarded(t, b, d, relation.Options{})

	add := func(cell *app.Cell) (*app.Robot, error) {
		return s.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{
			Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
			Cell:   app.CellRef_builder{Id: cell.GetId()}.Build(),
			Alias:  "arm-" + cell.GetAlias(),
		}.Build())
	}
	_, err := add(refused)
	x.Equal(codes.NotFound, status.Code(err))
	robot, err := add(allowed)
	x.NoError(err)

	_, err = s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{
		Ref:         robot.Ref(),
		DateUpdated: robot.GetDateUpdated(),
		Cell:        app.CellRef_builder{Id: refused.GetId()}.Build(),
	}.Build())
	x.Equal(codes.NotFound, status.Code(err))
	x.Equal(1, b.Ent.Robot.Query().CountX(ctx))
}

// TestAnAddIsNotAskedAboutTheRowItMade: the row an Add answers with did not
// exist a moment ago; an engine has no tuples about it, and asking about a
// read of it would refuse every creation. The Add itself is asked -- whether
// it may be made (relation_write_test.go) -- and nothing more.
func TestAnAddIsNotAskedAboutTheRowItMade(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	e := newDenier()
	e.refuse = func(_ relation.Query, v relation.Item) bool { return v.Action == relation.Read }
	s := guarded(t, b, e, relation.Options{Entities: []string{"app.Robot"}})
	got, err := s.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "made"}.Build())
	x.NoError(err)
	x.Equal("made", got.GetAlias())
	res, err := s.Robot().AddMany(b.as(ctx), app.RobotAddManyRequest_builder{Items: []*app.RobotAddRequest{
		app.RobotAddRequest_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "made-too"}.Build(),
	}}.Build())
	x.NoError(err)
	x.Len(res.GetItems(), 1)
	qs := e.asked()
	x.Len(qs, 2, "an Add and an AddMany, one Check each")
	for _, q := range qs {
		for _, v := range q.Items {
			x.Equal(relation.Add, v.Action, "%s asked about a read", q.By)
		}
	}
}

// TestACheckerThatCannotAnswerFailsTheRead: an error, a panic or an answer
// that never comes fails the call, and no row is answered -- not fewer rows.
func TestACheckerThatCannotAnswerFailsTheRead(t *testing.T) {
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	robot := b.robotIn(t, ctx, "arm", cell.GetId())

	for _, tt := range []struct {
		name string
		fail func(context.Context) error
		want codes.Code
	}{
		{"an error", func(context.Context) error { return errors.New("engine down") }, codes.Unavailable},
		{"a panic", func(context.Context) error { panic("engine down") }, codes.Unavailable},
		{"no answer", func(ctx context.Context) error { <-ctx.Done(); return nil }, codes.DeadlineExceeded},
	} {
		t.Run(tt.name, func(t *testing.T) {
			x := require.New(t)
			d := newDenier()
			d.fail = tt.fail
			s := guarded(t, b, d, relation.Options{Timeout: 20 * time.Millisecond})

			got, err := s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: robot.Ref()}.Build())
			x.Equal(tt.want, status.Code(err), "%v", err)
			x.Nil(got)
			res, err := s.Robot().List(b.as(ctx), app.RobotListRequest_builder{}.Build())
			x.Equal(tt.want, status.Code(err), "%v", err)
			x.Nil(res)
		})
	}
}

// TestARelationCostsWhatItSays: the calls each request makes of the engine.
// A key, one Check, and one more for the rows a select carried; a name, one
// read and one Check; an open List, one listing; each other row named by
// name, one read and one Check, once however often it is named; an entity
// nobody selected, nothing.
func TestARelationCostsWhatItSays(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	robot := b.robotIn(t, ctx, "arm", cell.GetId())
	d := newDenier()
	s := guarded(t, b, d, relation.Options{Entities: []string{"*.*"}})
	acme := func() *app.TenantRef { return app.TenantRef_builder{Alias: z.Ptr("acme")}.Build() }
	slug := app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: acme(), Alias: z.Ptr("arm")}.Build()}.Build()
	cost := func(what string, checks, lists int, call func() error) {
		x.NoError(call(), what)
		x.Len(d.asked(), checks, what)
		x.Len(d.listed(), lists, what)
	}

	cost("a Get by key", 1, 0, func() error {
		_, err := s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: robot.Ref()}.Build())
		return err
	})
	cost("a Get by key that carries a cell", 2, 0, func() error {
		_, err := s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: robot.Ref(), Select: app.RobotSelect_builder{Cell: app.CellSelect_builder{Alias: new(true)}.Build()}.Build()}.Build())
		return err
	})
	cost("a Get by slug, its tenant by alias", 2, 0, func() error {
		_, err := s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: slug}.Build())
		return err
	})
	// Robot's List carries its tenant (`with`), which is one Check more.
	cost("a List with one tenant alias three times", 2, 1, func() error {
		_, err := s.Robot().List(b.as(ctx), app.RobotListRequest_builder{Filters: []*app.RobotFilter{
			app.RobotFilter_builder{Tenant: acme()}.Build(),
			app.RobotFilter_builder{Tenant: acme()}.Build(),
			app.RobotFilter_builder{Tenant: acme()}.Build(),
		}}.Build())
		return err
	})
	cost("an open List", 1, 1, func() error {
		_, err := s.Robot().List(b.as(ctx), app.RobotListRequest_builder{}.Build())
		return err
	})
	cost("a Patch by key", 1, 0, func() error {
		_, err := s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: robot.Ref(), DateUpdatedForce: new(true)}.Build())
		return err
	})
	cost("a Patch by slug, its tenant by alias", 2, 0, func() error {
		_, err := s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: slug, DateUpdatedForce: new(true)}.Build())
		return err
	})
	cost("an Erase by key", 1, 0, func() error {
		_, err := s.Robot().Erase(b.as(ctx), absentRef())
		return err
	})

	only := newDenier()
	s = guarded(t, b, only, relation.Options{Entities: []string{"app.Robot"}})
	_, err := s.Cell().Get(b.as(ctx), app.CellGetRequest_builder{Ref: app.CellRef_builder{Id: cell.GetId()}.Build()}.Build())
	x.NoError(err)
	_, err = s.Holder().List(b.as(ctx), app.HolderListRequest_builder{}.Build())
	x.NoError(err)
	x.Empty(only.asked(), "an entity nobody selected was asked about")
	x.Empty(only.listed())
}

// TestASkipIsByTheOuterMethod: skipping a List skips that RPC, called in
// process or over the wire, and not the List a Watch reads its snapshot
// through.
func TestASkipIsByTheOuterMethod(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	vs := b.sow(ctx, x, b.Tenant, 1, "arm-")
	d := newDenier()
	s := guarded(t, b, d, relation.Options{Skip: func(m string) bool { return m == app.RobotService_List_FullMethodName }})

	_, err := s.Robot().List(b.as(ctx), app.RobotListRequest_builder{}.Build())
	x.NoError(err)
	x.Empty(d.asked())
	x.Empty(d.listed(), "a skipped List was narrowed")

	b.Walled = s
	_, c, stop := b.watching(t, app.RobotWatchRequest_builder{Filters: []*app.RobotFilter{
		app.RobotFilter_builder{Ref: app.RobotRef_builder{Id: vs[0].GetId()}.Build()}.Build(),
	}}.Build())
	defer stop()
	next(t, c)
	byOp := map[string]string{}
	for _, q := range d.asked() {
		byOp[q.By] = q.Method
	}
	x.Equal(map[string]string{
		app.RobotService_Get_FullMethodName:  app.RobotService_Watch_FullMethodName,
		app.RobotService_List_FullMethodName: app.RobotService_Watch_FullMethodName,
	}, byOp, "the snapshot's List was skipped with the List RPC")

	conn := pdtest.Serve(t, b.grpc(t, pdtest.Logging(t)))
	_, err = app.NewClient(conn).Robot().List(b.travels(ctx), app.RobotListRequest_builder{}.Build())
	x.NoError(err)
	x.Empty(d.asked(), "the List RPC was asked about")
	x.Empty(d.listed(), "the List RPC was narrowed")
}

// TestRelationsAreAskedInsideATransaction: [pd.Sink.WithDriver] carries the
// Guard over, so a read on a shared transaction is asked as one outside it.
func TestRelationsAreAskedInsideATransaction(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	vs := b.sow(ctx, x, b.Tenant, 2, "arm-")
	d := newDenier()
	d.deny(vs[0].GetId())
	s := guarded(t, b, d, relation.Options{})

	drv, tx, err := dialect.BeginTx(ctx, b.Drv)
	x.NoError(err)
	defer tx.Rollback()
	in, err := enttx.Rebind(s, drv)
	x.NoError(err)

	_, err = in.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: vs[0].Ref()}.Build())
	x.Equal(codes.NotFound, status.Code(err))
	res, err := in.Robot().List(b.as(ctx), app.RobotListRequest_builder{Filters: []*app.RobotFilter{
		app.RobotFilter_builder{Ref: vs[0].Ref()}.Build(),
		app.RobotFilter_builder{Ref: vs[1].Ref()}.Build(),
	}}.Build())
	x.NoError(err)
	x.Len(res.GetItems(), 1)
	x.Equal(vs[1].GetId(), res.GetItems()[0].GetId())
	x.Len(d.asked(), 2)
}

// TestNoPatternSelectsARecordingEntity: `*.*` asks about the app's entities,
// its tenant and its holder, and none of payday's recording entities -- whose
// rows are in the name table all the same.
func TestNoPatternSelectsARecordingEntity(t *testing.T) {
	x := require.New(t)
	none := relation.Func(func(_ context.Context, q relation.Query) ([]bool, error) { return make([]bool, len(q.Items)), nil })
	g, err := pd.NewRelations(none, relation.Options{Entities: []string{"*.*"}})
	x.NoError(err)
	for _, v := range []string{"app.Robot", "app.Cell", "app.Tenant", "app.Holder", "shared.Thing"} {
		x.True(g.Decides(context.Background(), app.RobotService_Get_FullMethodName, v), v)
	}
	for _, v := range []string{"app.Audit", "app.Outbox", "app.Event", "app.Fact", "app.Access", "app.Archived", "app.RowSeal", "app.Owed", "app.NotificationRecord", "app.Entitlement"} {
		x.False(g.Decides(context.Background(), app.RobotService_Get_FullMethodName, v), v)
		_, ok := pd.RelationNames.Type(v)
		x.True(ok, "%s is not in the name table", v)

		_, err := pd.NewRelations(none, relation.Options{Entities: []string{v}})
		x.Error(err, v)
	}
}

// cells is what a request answers for a refused row, a walled row and a name
// nobody has, each by name, and how many times the engine was asked.
type cells struct {
	answers [][]byte
	checks  []int
}

// TestANameCostsAndAnswersTheSameWhetherOrNotItNamesARow: a name is resolved
// once, through the wall, and asked about in one Check whether or not it
// named a row -- a name nobody has as the entity's pdid.None -- and reaches
// the server behind as a key. So a name of a refused row, of a walled row and
// of no row answer alike and cost alike, with the engine answering, failing,
// and out of slots; and a name of no row answers what it does with no Guard.
func TestANameCostsAndAnswersTheSameWhetherOrNotItNamesARow(t *testing.T) {
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	b.robotIn(t, ctx, "refused", cell.GetId())
	refused := b.robotIn(t, ctx, "refused-row", cell.GetId())
	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	require.NoError(t, err)
	walled := b.sow(ctx, require.New(t), pdid.Id(other.GetId()), 1, "theirs-")[0]
	slug := func(tenant []byte, alias string) *app.RobotRef {
		return app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: app.TenantRef_builder{Id: tenant}.Build(), Alias: z.Ptr(alias)}.Build()}.Build()
	}
	// And a row whose key no Minter made, which cannot be named to the
	// engine: its name is a name of no row it can answer for.
	plain, err := bare.NewServer(b.Ent)
	require.NoError(t, err)
	k := uuid.New()
	_, err = plain.Robot().Add(ctx, app.RobotAddRequest_builder{Id: k[:], Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "unnamed-row"}.Build())
	require.NoError(t, err)
	names := []*app.RobotRef{slug(b.Tenant.Bytes(), "refused-row"), slug(other.GetId(), walled.GetAlias()), slug(b.Tenant.Bytes(), "nobody"), slug(b.Tenant.Bytes(), "unnamed-row")}

	calls := map[string]func(s app.Server, ref *app.RobotRef) (proto.Message, error){
		"Get": func(s app.Server, ref *app.RobotRef) (proto.Message, error) {
			return s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: ref}.Build())
		},
		"Patch": func(s app.Server, ref *app.RobotRef) (proto.Message, error) {
			return s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: ref, DateUpdatedForce: new(true), Keeper: z.Ptr("k")}.Build())
		},
		"Erase": func(s app.Server, ref *app.RobotRef) (proto.Message, error) {
			return s.Robot().Erase(b.as(ctx), ref)
		},
	}
	answer := func(v proto.Message, err error) []byte {
		if err != nil {
			return []byte(status.Convert(err).String())
		}
		return bytesOf(t, v)
	}

	release := make(chan struct{})
	defer close(release)
	for _, engine := range []string{"answering", "failing", "out of slots"} {
		d := newDenier()
		d.deny(refused.GetId())
		o := relation.Options{}
		switch engine {
		case "failing":
			d.fail = func(context.Context) error { return errors.New("down") }
		case "out of slots":
			// One call holds the only slot, and every other is refused.
			o.Limit = 1
			o.Timeout = time.Minute
			held := make(chan struct{})
			d.fail = func(context.Context) error { close(held); <-release; return nil }
			s := guarded(t, b, d, o)
			go func() { _, _ = s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: refused.Ref()}.Build()) }()
			<-held
			d.asked()
			for verb, call := range calls {
				t.Run(engine+"/"+verb, func(t *testing.T) {
					c := cells{}
					for _, ref := range names {
						c.answers = append(c.answers, answer(call(s, ref)))
						c.checks = append(c.checks, len(d.asked()))
					}
					require.Equal(t, c.answers[0], c.answers[1], "refused and walled")
					require.Equal(t, c.answers[0], c.answers[2], "refused and none")
					require.Equal(t, c.answers[0], c.answers[3], "refused and no identifier")
					require.Contains(t, string(c.answers[0]), "ResourceExhausted")
					require.Equal(t, c.checks[0], c.checks[1])
					require.Equal(t, c.checks[0], c.checks[2])
					require.Equal(t, c.checks[0], c.checks[3])
				})
			}
			continue
		}
		s := guarded(t, b, d, o)
		for verb, call := range calls {
			t.Run(engine+"/"+verb, func(t *testing.T) {
				c := cells{}
				for _, ref := range names {
					c.answers = append(c.answers, answer(call(s, ref)))
					c.checks = append(c.checks, len(d.asked()))
				}
				require.Equal(t, c.answers[0], c.answers[1], "refused and walled")
				require.Equal(t, c.answers[0], c.answers[2], "refused and none")
				require.Equal(t, c.answers[0], c.answers[3], "refused and no identifier")
				require.Equal(t, []int{1, 1, 1, 1}, c.checks, "a name cost a different number of Checks")
				if engine == "answering" {
					// A name of no row answers what it does with no Guard.
					require.Equal(t, answer(call(walledWith(t, b, nil), names[2])), c.answers[2])
				}
			})
		}
	}
	// A write whose recorder takes the row as it was finds a key it was given
	// missing at another point, in other words, than a name it was given: a
	// name sent on as a key is still answered in a name's words.
	t.Run("a Patch a recorder takes the row before", func(t *testing.T) {
		rec := func() bare.Recorder {
			return bare.Recorders{pd.Recorder(audit.Contents{}), pd.ResourceRecorder(b.Watch, false, nil, resource.RecorderOptions{Previous: true})}
		}
		d := newDenier()
		d.deny(refused.GetId())
		g, err := pd.NewRelations(d, relation.Options{Entities: []string{"app.Robot", "app.Cell"}})
		require.NoError(t, err)
		s, none := walledRecording(t, b, g, rec()), walledRecording(t, b, nil, rec())
		patch := calls["Patch"]
		want := answer(patch(none, names[2]))
		for _, ref := range names {
			require.Equal(t, want, answer(patch(s, ref)))
		}
		// And by key, as it was.
		require.Contains(t, string(answer(patch(none, absentRef()))), "NotFound")
	})

	got, err := b.Ungated.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: refused.Ref()}.Build())
	require.NoError(t, err)
	require.Empty(t, got.GetKeeper(), "a refused row was written")
}

// renaming is a scope that runs `on` the second time a Robot read is
// narrowed: between a name's resolve and the server behind's read.
type renaming struct {
	bare.Unscoped
	n  *int
	on func()
}

func (h renaming) RobotScope(context.Context) (predicate.Robot, error) {
	*h.n++
	if *h.n == 2 && h.on != nil {
		h.on()
	}
	return nil, nil
}

// TestANameIsResolvedOnce: a name that named no row is not passed on to be
// resolved again, so a refused row given that name between the two reads is
// not answered.
func TestANameIsResolvedOnce(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	refused := b.robotIn(t, ctx, "refused", cell.GetId())
	d := newDenier()
	d.deny(refused.GetId())
	n := 0
	s := guarded(t, b, d, relation.Options{}, renaming{n: &n, on: func() {
		b.Ent.Robot.UpdateOneId(uuid.UUID(refused.GetId())).SetAlias("x").ExecX(ctx)
	}})
	n = 0
	got, err := s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: z.Ptr("x")}.Build()}.Build()}.Build())
	x.Equal(codes.NotFound, status.Code(err), "%v", err)
	x.Nil(got)
	x.GreaterOrEqual(n, 2, "the row was not renamed between the reads")
	qs := d.asked()
	x.Len(qs, 1)
	x.Equal(pdid.None(pd.RobotDomain), qs[0].Items[0].Object, "a name of no row was not asked about as pdid.None")
}

// TestAKeyThatIsNoIdentifierIsNotShown: a row whose key no Minter made
// cannot be named to the engine, and what cannot be asked about is not shown
// -- by key, through a filter, or carried. An open List shows it only where
// the Lister said every row: a list of ids is held to the ones that could
// have been asked about.
func TestAKeyThatIsNoIdentifierIsNotShown(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	plain, err := bare.NewServer(b.Ent)
	x.NoError(err)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	ck := uuid.New()
	unnamedCell, err := plain.Cell().Add(ctx, app.CellAddRequest_builder{Id: ck[:], Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "v4-cell"}.Build())
	x.NoError(err)
	k := uuid.New()
	v, err := plain.Robot().Add(ctx, app.RobotAddRequest_builder{Id: k[:], Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Cell: app.CellRef_builder{Id: cell.GetId()}.Build(), Alias: "v4"}.Build())
	x.NoError(err)
	carrier := b.robotIn(t, ctx, "carrier", unnamedCell.GetId())
	d := newDenier()
	s := guarded(t, b, d, relation.Options{})
	byKey := app.RobotRef_builder{Id: v.GetId()}.Build()

	_, err = s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: byKey}.Build())
	x.Equal(codes.NotFound, status.Code(err), "%v", err)
	res, err := s.Robot().List(b.as(ctx), app.RobotListRequest_builder{Filters: []*app.RobotFilter{app.RobotFilter_builder{Ref: byKey}.Build()}}.Build())
	x.NoError(err)
	x.Empty(res.GetItems())
	x.Empty(d.asked(), "a key that is no identifier was asked about")

	// Carried: a cell with no identifier is its reference.
	got, err := s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: carrier.Ref(), Select: app.RobotSelect_builder{Cell: app.CellSelect_builder{Alias: new(true)}.Build()}.Build()}.Build())
	x.NoError(err)
	x.True(proto.Equal(app.Cell_builder{Id: unnamedCell.GetId()}.Build(), got.GetCell()), "%v", got.GetCell())

	// An open List: a list of ids holds only what could have been asked about.
	d.readable = only(v.GetId(), carrier.GetId())
	res, err = s.Robot().List(b.as(ctx), app.RobotListRequest_builder{}.Build())
	x.NoError(err)
	x.Len(res.GetItems(), 1)
	x.Equal(carrier.GetId(), res.GetItems()[0].GetId())
	// And every row, when the Lister says every row: the adapter's word.
	d.readable = nil
	res, err = s.Robot().List(b.as(ctx), app.RobotListRequest_builder{}.Build())
	x.NoError(err)
	ids := []string{}
	for _, u := range res.GetItems() {
		ids = append(ids, string(u.GetId()))
	}
	x.Contains(ids, string(v.GetId()))

	// With no Guard it is there, so it is the relations that hid it.
	_, err = walledWith(t, b, nil).Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: byKey}.Build())
	x.NoError(err)
}

// TestNoRowHoldsTheIdentifierOfNoRow: a name of no row is sent on as its
// entity's pdid.None, so no caller may make a row under it -- and a row that
// holds it anyway, written around the servers, is never matched where the
// relations are installed: a name of no row, and of a refused row, are still
// NotFound, and an Erase by either erases nothing.
func TestNoRowHoldsTheIdentifierOfNoRow(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	refused := b.robotIn(t, ctx, "refused", cell.GetId())
	d := newDenier()
	d.deny(refused.GetId())
	s := guarded(t, b, d, relation.Options{})
	none := pdid.None(pd.RobotDomain)

	_, err := s.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{
		Id:     none.Bytes(),
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Alias:  "planted",
	}.Build())
	x.Equal(codes.InvalidArgument, status.Code(err), "%v", err)

	// Planted around the servers.
	b.Ent.Robot.Create().SetId(none.Uuid()).SetTenantId(b.Tenant.Uuid()).SetAlias("planted").SetSecret([]byte{}).SetKeeper("").SetDateUpdated(time.Now()).SetDateCreated(time.Now()).SaveX(ctx)
	slug := func(alias string) *app.RobotRef {
		return app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: z.Ptr(alias)}.Build()}.Build()
	}
	for _, name := range []string{"nobody", "refused"} {
		_, err := s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: slug(name)}.Build())
		x.Equal(codes.NotFound, status.Code(err), "%s: %v", name, err)
		_, err = s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: slug(name), DateUpdatedForce: new(true), Keeper: z.Ptr("written")}.Build())
		x.Equal(codes.NotFound, status.Code(err), "%s: %v", name, err)
		res, err := s.Robot().Erase(b.as(ctx), slug(name))
		x.NoError(err)
		x.False(res.GetErased(), name)
	}
	planted := b.Ent.Robot.GetX(ctx, none.Uuid())
	x.Empty(planted.Keeper, "a name of no row was written into the planted row")
	x.Nil(planted.DateErased, "a name of no row erased the planted row")
}
