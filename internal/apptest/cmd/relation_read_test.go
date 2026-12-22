package cmd_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

	"github.com/lesomnus/payday/admission"
	"github.com/lesomnus/payday/audit"
	"github.com/lesomnus/payday/pderr"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/relation"
	"github.com/lesomnus/payday/resource"
	"github.com/lesomnus/protobuf-patch/patch"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/internal/ent"
	entcell "github.com/lesomnus/payday/internal/apptest/internal/ent/cell"
	"github.com/lesomnus/payday/internal/apptest/internal/ent/predicate"
	"github.com/lesomnus/payday/internal/apptest/server/bare"
	"github.com/lesomnus/payday/internal/apptest/server/core"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// The read half of asking a relationship engine (payday#338): the walled
// sink decides, before any query a request shapes, which rows of an entity
// the relations let the call match, and the scope it meets the wall with
// makes that a predicate. What the engine is here is a map of refused
// objects; what is under test is that a row the relations refuse is never
// matched -- a List does not show it, a filter cannot tell of it -- and that a
// call naming one row answers its refusal PermissionDenied, decided before the
// row is looked for: so by key it is one answer, at one cost, for a row
// present, behind the wall, erased or never made.

// only is what a Lister answers that lists `ids` of every entity, whatever
// the engine would check: a Lister that disagrees, which this file is about.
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
	stack, err := app.Build(sink, pd.AuditBuild(), pd.SecretBuild(), gateBuild())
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

	unused := pdtest.NewEngine(t)
	unused.Refuse(pdid.Id(robot.GetId()), pdid.Id(cell.GetId()))
	_, err = pd.NewRelations(unused, relation.Options{Entities: []string{"*.*"}})
	x.NoError(err)
	all := pdtest.NewEngine(t)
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
	x.NotEmpty(all.Take(), "the Guard was not asked, so this compared nothing")
	x.NotEmpty(all.TakeListings(), "the Lister was not asked, so this compared nothing")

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
	x.Empty(unused.Take())
	x.Empty(unused.TakeListings())
}

// refusedRead is the words a refused read is answered with: not the
// write's, and naming nothing of the row.
const refusedRead = "relations: this caller may not read this"

// unread fails unless `err` is the answer to a refused read, exactly: the
// code, the words, and nothing more in the status.
func unread(t *testing.T, err error) {
	t.Helper()
	require.True(t, proto.Equal(status.New(codes.PermissionDenied, refusedRead).Proto(), status.Convert(err).Proto()), "%v is not a refused read", err)
}

// TestARefusedGetIsPermissionDenied: a row the relations refuse is answered
// PermissionDenied, in the one message of a refused read -- in process and
// over the wire, which is where a caller tells answers apart -- while a row
// behind the wall the engine allows is still the wall's NotFound.
func TestARefusedGetIsPermissionDenied(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	refused := b.robotIn(t, ctx, "refused", cell.GetId())
	allowed := b.robotIn(t, ctx, "allowed", cell.GetId())
	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	x.NoError(err)
	walled := b.sow(ctx, x, pdid.Id(other.GetId()), 1, "theirs-")[0]

	d := pdtest.NewEngine(t)
	d.Refuse(pdid.Id(refused.GetId()))
	s := guarded(t, b, d, relation.Options{})

	_, wall := s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: walled.Ref()}.Build())
	x.Equal(codes.NotFound, status.Code(wall))
	_, err = s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: refused.Ref()}.Build())
	unread(t, err)

	got, err := s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: allowed.Ref()}.Build())
	x.NoError(err)
	x.Equal("allowed", got.GetAlias())

	// The same over the wire.
	b.Walled = s
	conn := pdtest.Serve(t, b.grpc(t, pdtest.Logging(t)))
	c := app.NewClient(conn)
	_, wall = c.Robot().Get(b.travels(ctx), app.RobotGetRequest_builder{Ref: walled.Ref()}.Build())
	x.Equal(codes.NotFound, status.Code(wall))
	_, err = c.Robot().Get(b.travels(ctx), app.RobotGetRequest_builder{Ref: refused.Ref()}.Build())
	unread(t, err)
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
			d := pdtest.NewEngine(t)
			d.Refuse(pdid.Id(tt.cell.GetId()))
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
	d := pdtest.NewEngine(t)
	d.Refuse(pdid.Id(vs[1].GetId()))
	g, err := pd.NewRelations(d, relation.Options{Entities: []string{"app.Robot"}})
	x.NoError(err)

	res := app.RobotListResponse_builder{Items: vs}.Build()
	x.NoError(g.Carried(b.as(ctx), app.RobotService_List_FullMethodName, res))
	x.Len(res.GetItems(), 2)
	x.Equal(vs[0].GetId(), res.GetItems()[0].GetId())
	x.Equal(vs[2].GetId(), res.GetItems()[1].GetId())
	x.Len(d.Take(), 1)

	// A child that is only its key is still a child, and asked about.
	many := app.RobotAddManyResponse_builder{Items: []*app.Robot{app.Robot_builder{Id: vs[1].GetId()}.Build()}}.Build()
	x.NoError(g.Carried(b.as(ctx), app.RobotService_List_FullMethodName, many))
	x.Empty(many.GetItems())
}

// lookingFor is a scope that counts the Robot queries a call makes: every one
// is narrowed, the sink's own lookups included.
type lookingFor struct {
	bare.Unscoped
	n *atomic.Int64
}

func (c lookingFor) RobotScope(context.Context) (predicate.Robot, error) {
	c.n.Add(1)
	return nil, nil
}

// TestARowNamedByKeyIsAskedAboutBeforeItIsRead: a row a request names by key
// is asked about before anything is read, whether or not it is there. So,
// refused, a row that is there, one behind the wall, one erased and one that
// never was answer alike for every request that names one -- PermissionDenied
// in the same bytes, on one Check -- and nothing of any of them is read or
// written: not by a Patch that changes nothing, an Apply that only tests, nor
// an Erase.
func TestARowNamedByKeyIsAskedAboutBeforeItIsRead(t *testing.T) {
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	refused := b.robotIn(t, ctx, "refused", cell.GetId())
	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	require.NoError(t, err)
	walled := b.sow(ctx, require.New(t), pdid.Id(other.GetId()), 1, "theirs-")[0]
	erased := b.robotIn(t, ctx, "erased", cell.GetId())
	_, err = b.Ungated.Robot().Erase(ctx, erased.Ref())
	require.NoError(t, err)
	absent := absentRef()
	d := pdtest.NewEngine(t)
	d.Refuse(pdid.Id(refused.GetId()), pdid.Id(walled.GetId()), pdid.Id(erased.GetId()), pdid.Id(absent.GetId()))
	reads, recorded := &atomic.Int64{}, &atomic.Int64{}
	s := walledRecording(t, b, relations(t, d, relation.Options{}),
		tallying{recorded, bare.Recorders{pd.Recorder(audit.Contents{}), pd.WatchRecorder(b.Watch)}},
		lookingFor{n: reads})

	// What the count below is worth: a Get of a row the engine allows reads it.
	allowed := b.robotIn(t, ctx, "allowed", cell.GetId())
	_, err = s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: allowed.Ref()}.Build())
	require.NoError(t, err)
	require.NotZero(t, reads.Load(), "the count counts nothing")
	d.Take()
	trail := b.Ent.Audit.Query().CountX(ctx)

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
			calls := []int{}
			for _, ref := range []*app.RobotRef{refused.Ref(), walled.Ref(), erased.Ref(), absent} {
				reads.Store(0)
				_, err := tt.call(ref)
				unread(t, err)
				x.Zero(reads.Load(), "a row refused by key was looked for")
				calls = append(calls, len(d.Take()))
			}
			x.Equal([]int{1, 1, 1, 1}, calls, "the engine was asked a different number of times")
		})
	}
	got, err := b.Ungated.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: refused.Ref()}.Build())
	require.NoError(t, err)
	require.Equal(t, "refused", got.GetAlias(), "a refused row was written")
	b.unwritten(t, ctx, refused.GetId())
	b.unwritten(t, ctx, walled.GetId())
	require.Empty(t, b.Ent.Robot.GetX(ctx, uuid.UUID(erased.GetId())).Keeper)
	require.Zero(t, recorded.Load(), "a refused write was recorded")
	require.Equal(t, trail, b.Ent.Audit.Query().CountX(ctx), "a refused write is on the trail")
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
	d := pdtest.NewEngine(t)
	moved := false
	d.RefuseWith(func(_ relation.Query, v relation.Item) bool {
		if v.Object == pdid.Id(asked.GetId()) && !moved {
			moved = true
			b.Ent.Robot.UpdateOneId(uuid.UUID(asked.GetId())).SetAlias("was-named").ExecX(ctx)
			b.Ent.Robot.UpdateOneId(uuid.UUID(other.GetId())).SetAlias("named").ExecX(ctx)
		}
		return false
	})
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

// TestARefusedRowIsRefusedBeforeTheRequestIsValidated: a Patch, an Apply and
// an Erase decide the row they name before anything else, so a request that is
// wrong in another way -- an alias that is not one, a version that is not the
// row's, a document that does not compile, a test that fails -- naming a key
// the engine refuses is PermissionDenied, the same for a row present, walled
// and never made, where naming a row it allows it is the request's own
// mistake. That tells the engine's verdict of the key, and nothing of the row.
// By a name: the refused row's is PermissionDenied, and one nobody has answers
// what it does with no Guard. What a layer above the sink refuses before the
// sink is reached -- a document the gate cannot compile -- is refused there,
// the same of every row.
func TestARefusedRowIsRefusedBeforeTheRequestIsValidated(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	refused := b.robotIn(t, ctx, "refused", cell.GetId())
	allowed := b.robotIn(t, ctx, "allowed", cell.GetId())
	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	x.NoError(err)
	walled := b.sow(ctx, x, pdid.Id(other.GetId()), 1, "theirs-")[0]
	absent := absentRef()
	d := pdtest.NewEngine(t)
	d.Refuse(pdid.Id(refused.GetId()), pdid.Id(walled.GetId()), pdid.Id(absent.GetId()))
	s, none := guarded(t, b, d, relation.Options{}), walledWith(t, b, nil)
	bySlug := func(alias string) *app.RobotRef {
		return app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: z.Ptr(alias)}.Build()}.Build()
	}

	each := func(name string, call func(s app.Server, ref *app.RobotRef) error) {
		t.Run(name, func(t *testing.T) {
			for _, ref := range []*app.RobotRef{refused.Ref(), walled.Ref(), absent, bySlug("refused")} {
				unread(t, call(s, ref))
			}
			// Of a row the engine allows, the request's own mistake.
			err := call(s, allowed.Ref())
			require.Error(t, err)
			require.NotEqual(t, codes.PermissionDenied, status.Code(err), "%v", err)
			sameAnswer(t, call(none, allowed.Ref()), err)
			// A name nobody has, as with no Guard.
			sameAnswer(t, call(none, bySlug("nobody")), call(s, bySlug("nobody")))
		})
	}
	// above is a request a layer above the sink refuses before the sink is
	// reached -- the gate compiles a document to read the edges it moves --
	// and so refuses alike of every row, refused or not: what it says depends
	// on the request alone.
	above := func(name string, call func(s app.Server, ref *app.RobotRef) error) {
		t.Run(name, func(t *testing.T) {
			want := call(none, allowed.Ref())
			require.Equal(t, codes.InvalidArgument, status.Code(want), "%v", want)
			for _, ref := range []*app.RobotRef{refused.Ref(), walled.Ref(), absent, bySlug("refused"), allowed.Ref()} {
				sameAnswer(t, want, call(s, ref))
			}
		})
	}
	each("a Patch with an alias that is not one", func(s app.Server, ref *app.RobotRef) error {
		_, err := s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: ref, DateUpdatedForce: new(true), Alias: z.Ptr("  !! not an alias !!  ")}.Build())
		return err
	})
	each("a Patch with a version that is not the row's", func(s app.Server, ref *app.RobotRef) error {
		_, err := s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: ref, DateUpdated: timestamppb.New(time.Unix(1, 0)), Alias: z.Ptr("x")}.Build())
		return err
	})
	above("an Apply whose document does not compile", func(s app.Server, ref *app.RobotRef) error {
		_, err := s.Robot().Apply(b.as(ctx), app.RobotApplyRequest_builder{Ref: ref, Patch: patch.MustNewUntyped(patch.Target(patch.Name("nope")).Assign(patch.Str("x")))}.Build())
		return err
	})
	each("an Apply whose test fails", func(s app.Server, ref *app.RobotRef) error {
		_, err := s.Robot().Apply(b.as(ctx), app.RobotApplyRequest_builder{Ref: ref, Patch: patch.MustNewUntyped(patch.Target(patch.Name("alias")).Test(patch.Str("wrong")))}.Build())
		return err
	})

	t.Run("an Erase", func(t *testing.T) {
		x := require.New(t)
		for _, ref := range []*app.RobotRef{refused.Ref(), walled.Ref(), absent, bySlug("refused")} {
			_, err := s.Robot().Erase(b.as(ctx), ref)
			unread(t, err)
		}
		v, err := s.Robot().Erase(b.as(ctx), bySlug("nobody"))
		x.NoError(err)
		x.False(v.GetErased())
		_, err = b.Ungated.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: refused.Ref()}.Build())
		x.NoError(err, "a row refused was erased")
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

	d := pdtest.NewEngine(t)
	d.Refuse(b.Tenant)
	hidden := guarded(t, b, d, relation.Options{Entities: []string{"app.Robot", "app.Tenant"}})
	x.Equal(listed(hidden, "nope"), listed(hidden, "acme"), "the hidden tenant's alias is readable through a filter")
	x.Equal(codes.NotFound, status.Code(got(hidden, "acme")))
	sameAnswer(t, got(hidden, "nope"), got(hidden, "acme"))

	allowed := guarded(t, b, pdtest.NewEngine(t), relation.Options{Entities: []string{"app.Robot", "app.Tenant"}})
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
	d := pdtest.NewEngine(t)
	d.Refuse(pdid.Id(hidden.GetId()))
	for _, v := range pads {
		d.Refuse(pdid.Id(v.GetId()))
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
		out := seen{status.Convert(err).String(), len(d.Take()), len(d.TakeListings())}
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
	d := pdtest.NewEngine(t)
	d.Refuse(pdid.Id(vs[1].GetId()))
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
		qs := d.Take()
		x.Len(qs, 1, "one Check a List")
		x.Len(qs[0].Items, 4)
		x.Empty(d.TakeListings())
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
	for _, q := range d.Take() {
		if q.By == app.RobotService_List_FullMethodName {
			listing++
		}
	}
	x.Equal(1, listing, "the snapshot was not one Check")
	x.Empty(d.TakeListings())
}

// TestAnOpenListIsNarrowedByWhatTheListerSays: a List that names none of
// its rows is narrowed by the rows the adapter's Lister says the caller may
// read, before its query: pages and cursors are ordinary among them, and a
// cursor a caller wrote places the walk among those rows alone. Every row,
// when it says all; more than Most is FailedPrecondition; with no Lister it is
// Unimplemented, before anything is read; a List Skip says yes to is not
// narrowed.
func TestAnOpenListIsNarrowedByWhatTheListerSays(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	vs := b.sow(ctx, x, b.Tenant, 6, "arm-") // arm-a .. arm-f
	d := pdtest.NewEngine(t)
	d.ListWith(only(vs[0].GetId(), vs[2].GetId(), vs[4].GetId()))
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
	ls := d.TakeListings()
	x.Len(ls, 2, "once a page")
	x.Equal(relation.Listing{Frame: ls[0].Frame, Method: app.RobotService_List_FullMethodName, By: app.RobotService_List_FullMethodName, Entity: "app.Robot", Type: "robot", Most: relation.DefaultMost}, ls[0])
	x.Empty(d.Take())

	// A cursor written at a row the caller may not read.
	forged, err := sqlpage.Encode("alias", vs[1].GetAlias(), uuid.UUID(vs[1].GetId()))
	x.NoError(err)
	got, err = walk(s, forged)
	x.NoError(err)
	x.Equal([]string{"arm-c", "arm-e"}, got)

	d.ListWith(nil)
	got, err = walk(s, "")
	x.NoError(err)
	x.Len(got, 6)

	d.ListWith(only(vs[0].GetId(), vs[1].GetId(), vs[2].GetId()))
	_, err = walk(guarded(t, b, d, relation.Options{Most: 2}), "")
	x.Equal(codes.FailedPrecondition, status.Code(err), "%v", err)
	x.Equal(pderr.TooManyReadable, pderr.ReasonOf(err))

	plain := pdtest.NewEngine(t)
	_, err = walk(guarded(t, b, plain.Checker(), relation.Options{}), "")
	x.Equal(codes.Unimplemented, status.Code(err), "%v", err)
	x.Empty(plain.Take())

	d.TakeListings()
	got, err = walk(guarded(t, b, d, relation.Options{Skip: func(m string) bool { return m == app.RobotService_List_FullMethodName }}), "")
	x.NoError(err)
	x.Len(got, 6)
	x.Empty(d.TakeListings())
}

// TestAWatchIsAskedThroughItsGetAndItsList: an entity Watch reads through
// the sink's Get and List, so what they refuse it does not send. Opened on a
// refused row -- by key or by name -- it is refused PermissionDenied, as the
// Get is; the snapshot leaves a refused row out, as the List does; and a row
// refused after it was sent is said as one gone, and the stream goes on.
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

	t.Run("opened on a refused row, it is PermissionDenied", func(t *testing.T) {
		x := require.New(t)
		d := pdtest.NewEngine(t)
		d.Refuse(pdid.Id(two.GetId()))
		b.Walled = guarded(t, b, d, relation.Options{})
		conn := pdtest.Serve(t, b.grpc(t, pdtest.Logging(t)))
		bySlug := app.RobotWatchRequest_builder{Filters: []*app.RobotFilter{
			app.RobotFilter_builder{Ref: one.Ref()}.Build(),
			app.RobotFilter_builder{Ref: app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: z.Ptr("two")}.Build()}.Build()}.Build(),
		}}.Build()
		for _, req := range []*app.RobotWatchRequest{byRef(one, two), bySlug} {
			out, err := app.NewClient(conn).Robot().Watch(b.travels(ctx), req)
			x.NoError(err)
			_, err = out.Recv()
			unread(t, err)
		}
	})

	t.Run("the snapshot holds only what is allowed", func(t *testing.T) {
		x := require.New(t)
		d := pdtest.NewEngine(t)
		// Refused by the time the snapshot is read, after the stream opened
		// on it: what a List under a Watch is asked about.
		d.RefuseWith(func(q relation.Query, v relation.Item) bool {
			return q.By == app.RobotService_List_FullMethodName && v.Object == pdid.Id(two.GetId())
		})
		b.Walled = guarded(t, b, d, relation.Options{})
		_, c, stop := b.watching(t, byRef(one, two))
		defer stop()

		res := next(t, c)
		x.Len(res.GetItems(), 1)
		x.Equal(one.GetId(), res.GetItems()[0].GetId())

		listed := slices.DeleteFunc(d.Take(), func(q relation.Query) bool { return q.By != app.RobotService_List_FullMethodName })
		x.Len(listed, 1)
		x.Equal(app.RobotService_Watch_FullMethodName, listed[0].Method, "the outer method is the Watch")
	})

	t.Run("a row refused after it was sent is gone when it is next written", func(t *testing.T) {
		x := require.New(t)
		d := pdtest.NewEngine(t)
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
		d.RefuseWith(func(q relation.Query, v relation.Item) bool {
			return q.By == app.RobotService_Get_FullMethodName && v.Object == pdid.Id(one.GetId())
		})
		_, err := c0.Robot().Patch(b.travels(ctx), app.RobotPatchRequest_builder{Ref: one.Ref(), DateUpdated: res.GetItems()[0].GetValue().GetDateUpdated(), Alias: z.Ptr("renamed")}.Build())
		x.NoError(err)

		res = next(t, c)
		x.Len(res.GetItems(), 1)
		x.Equal(one.GetId(), res.GetItems()[0].GetId())
		x.Nil(res.GetItems()[0].GetValue(), "a row refused is said as one gone")

		// And the stream did not end on it: allowed again and written, the
		// row is sent as it is.
		d.RefuseWith(nil)
		v, err := b.Ungated.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: one.Ref()}.Build())
		x.NoError(err)
		_, err = c0.Robot().Patch(b.travels(ctx), app.RobotPatchRequest_builder{Ref: one.Ref(), DateUpdated: v.GetDateUpdated(), Alias: z.Ptr("back")}.Build())
		x.NoError(err)
		res = next(t, c)
		x.Len(res.GetItems(), 1)
		x.Equal("back", res.GetItems()[0].GetValue().GetAlias())
	})
}

// TestAWriteNamingARefusedRowIsPermissionDenied: the gate reads an edge's
// target behind the wall through the sink's Get before an Add, a Patch or an
// Apply points at it -- an edge is a read -- so a row refused is one a write
// cannot name by an edge the gate reads, and the gate's answer is the Get's:
// PermissionDenied, by key and by a name of a row in the caller's tenant; a
// name nobody has is still the gate's NotFound. An edge to a global entity it
// does not read; see the relation package comment.
func TestAWriteNamingARefusedRowIsPermissionDenied(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	refused := b.cellIn(t, ctx, b.Tenant, "refused", nil)
	allowed := b.cellIn(t, ctx, b.Tenant, "allowed", nil)
	hidden := b.robotIn(t, ctx, "hidden", allowed.GetId())
	d := pdtest.NewEngine(t)
	d.Refuse(pdid.Id(refused.GetId()), pdid.Id(hidden.GetId()))
	s := guarded(t, b, d, relation.Options{})

	add := func(cell *app.Cell) (*app.Robot, error) {
		return s.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{
			Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
			Cell:   app.CellRef_builder{Id: cell.GetId()}.Build(),
			Alias:  "arm-" + cell.GetAlias(),
		}.Build())
	}
	_, err := add(refused)
	unread(t, err)
	robot, err := add(allowed)
	x.NoError(err)

	_, err = s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{
		Ref:         robot.Ref(),
		DateUpdated: robot.GetDateUpdated(),
		Cell:        app.CellRef_builder{Id: refused.GetId()}.Build(),
	}.Build())
	unread(t, err)
	_, err = s.Robot().Apply(b.as(ctx), app.RobotApplyRequest_builder{
		Ref:   robot.Ref(),
		Patch: patch.MustNewUntyped(patch.Target(patch.Name("id")).In(patch.Name("cell")).Assign(patch.Bytes(refused.GetId()))),
	}.Build())
	unread(t, err)
	x.Equal(2, b.Ent.Robot.Query().CountX(ctx))
	x.Equal(allowed.GetId(), b.Ent.Robot.GetX(ctx, uuid.UUID(robot.GetId())).CellId[:])

	// By a name: a holder's robot, by slug.
	slug := func(alias string) *app.RobotRef {
		return app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: z.Ptr(alias)}.Build()}.Build()
	}
	link := func(ref *app.RobotRef) error {
		_, err := s.Holder().Patch(b.as(ctx), app.HolderPatchRequest_builder{Ref: app.HolderRef_builder{Id: b.Holder.Bytes()}.Build(), DateUpdatedForce: z.Ptr(true), Robot: ref}.Build())
		return err
	}
	unread(t, link(slug("hidden")))
	unread(t, link(hidden.Ref()))
	err = link(slug("nobody"))
	x.Equal(codes.NotFound, status.Code(err), "%v", err)
	x.Equal("Robot not found", status.Convert(err).Message())
	x.Zero(b.Ent.Holder.GetX(ctx, uuid.UUID(b.Holder)).RobotId, "a holder was pointed at a robot it may not read")
}

// TestAnAddIsNotAskedAboutTheRowItMade: the row an Add answers with did not
// exist a moment ago; an engine has no tuples about it, and asking about a
// read of it would refuse every creation. The Add itself is asked -- whether
// it may be made (relation_write_test.go) -- and nothing more.
func TestAnAddIsNotAskedAboutTheRowItMade(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	e := pdtest.NewEngine(t)
	e.RefuseWith(func(_ relation.Query, v relation.Item) bool { return v.Action == relation.Read })
	s := guarded(t, b, e, relation.Options{Entities: []string{"app.Robot"}})
	got, err := s.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "made"}.Build())
	x.NoError(err)
	x.Equal("made", got.GetAlias())
	res, err := s.Robot().AddMany(b.as(ctx), app.RobotAddManyRequest_builder{Items: []*app.RobotAddRequest{
		app.RobotAddRequest_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "made-too"}.Build(),
	}}.Build())
	x.NoError(err)
	x.Len(res.GetItems(), 1)
	qs := e.Take()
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
			d := pdtest.NewEngine(t)
			d.Before(tt.fail)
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
	d := pdtest.NewEngine(t)
	s := guarded(t, b, d, relation.Options{Entities: []string{"*.*"}})
	acme := func() *app.TenantRef { return app.TenantRef_builder{Alias: z.Ptr("acme")}.Build() }
	slug := app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: acme(), Alias: z.Ptr("arm")}.Build()}.Build()
	cost := func(what string, checks, lists int, call func() error) {
		x.NoError(call(), what)
		x.Len(d.Take(), checks, what)
		x.Len(d.TakeListings(), lists, what)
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

	// A reference that names nothing is asked nothing, wherever it is in the
	// request (payday#356): a slug whose tenant names nothing, and the slug
	// itself, cost no Check; a Patch whose edge names nothing costs the Check
	// of its own row on the sink alone, and none through the gate, whose Get
	// of the edge refuses it first.
	refused := func(what string, checks int, err error) {
		x.Equal(codes.InvalidArgument, status.Code(err), "%s: %v", what, err)
		x.Len(d.Take(), checks, what)
		x.Empty(d.TakeListings(), what)
	}
	nothing := app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: &app.TenantRef{}, Alias: z.Ptr("arm")}.Build()}.Build()
	_, err := s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: nothing}.Build())
	refused("a Get by a slug whose tenant names nothing", 0, err)
	_, err = s.Holder().Patch(b.as(ctx), app.HolderPatchRequest_builder{Ref: app.HolderRef_builder{Id: b.Holder.Bytes()}.Build(), DateUpdatedForce: new(true), Robot: nothing}.Build())
	refused("a Patch by key whose edge names nothing, through the gate", 0, err)
	sink, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()), bare.WithScope(pd.Wall()))
	x.NoError(err)
	alone := sink.WithRelations(relations(t, d, relation.Options{Entities: []string{"*.*"}}))
	_, err = alone.Holder().Patch(b.as(ctx), app.HolderPatchRequest_builder{Ref: app.HolderRef_builder{Id: b.Holder.Bytes()}.Build(), DateUpdatedForce: new(true), Robot: nothing}.Build())
	refused("a Patch by key whose edge names nothing, on the sink alone", 1, err)
	_, err = alone.Robot().List(b.as(ctx), app.RobotListRequest_builder{Filters: []*app.RobotFilter{app.RobotFilter_builder{Tenant: &app.TenantRef{}}.Build()}}.Build())
	x.Equal(codes.InvalidArgument, status.Code(err), "%v", err)
	x.Empty(d.Take(), "a List whose filter names nothing")
	x.Len(d.TakeListings(), 1, "an open List, before it is validated")

	only := pdtest.NewEngine(t)
	s = guarded(t, b, only, relation.Options{Entities: []string{"app.Robot"}})
	_, err = s.Cell().Get(b.as(ctx), app.CellGetRequest_builder{Ref: app.CellRef_builder{Id: cell.GetId()}.Build()}.Build())
	x.NoError(err)
	_, err = s.Holder().List(b.as(ctx), app.HolderListRequest_builder{}.Build())
	x.NoError(err)
	x.Empty(only.Take(), "an entity nobody selected was asked about")
	x.Empty(only.TakeListings())
}

// TestASkipIsByTheOuterMethod: skipping a List skips that RPC, called in
// process or over the wire, and not the List a Watch reads its snapshot
// through.
func TestASkipIsByTheOuterMethod(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	vs := b.sow(ctx, x, b.Tenant, 1, "arm-")
	d := pdtest.NewEngine(t)
	s := guarded(t, b, d, relation.Options{Skip: func(m string) bool { return m == app.RobotService_List_FullMethodName }})

	_, err := s.Robot().List(b.as(ctx), app.RobotListRequest_builder{}.Build())
	x.NoError(err)
	x.Empty(d.Take())
	x.Empty(d.TakeListings(), "a skipped List was narrowed")

	b.Walled = s
	_, c, stop := b.watching(t, app.RobotWatchRequest_builder{Filters: []*app.RobotFilter{
		app.RobotFilter_builder{Ref: app.RobotRef_builder{Id: vs[0].GetId()}.Build()}.Build(),
	}}.Build())
	defer stop()
	next(t, c)
	byOp := map[string]string{}
	for _, q := range d.Take() {
		byOp[q.By] = q.Method
	}
	x.Equal(map[string]string{
		app.RobotService_Get_FullMethodName:  app.RobotService_Watch_FullMethodName,
		app.RobotService_List_FullMethodName: app.RobotService_Watch_FullMethodName,
	}, byOp, "the snapshot's List was skipped with the List RPC")

	conn := pdtest.Serve(t, b.grpc(t, pdtest.Logging(t)))
	_, err = app.NewClient(conn).Robot().List(b.travels(ctx), app.RobotListRequest_builder{}.Build())
	x.NoError(err)
	x.Empty(d.Take(), "the List RPC was asked about")
	x.Empty(d.TakeListings(), "the List RPC was narrowed")
}

// TestRelationsAreAskedInsideATransaction: [pd.Sink.WithDriver] carries the
// Guard over, so a read on a shared transaction is asked as one outside it --
// and a refused read leaves the transaction as a NotFound did: nothing begun,
// so the reads and the writes after it go on and commit.
func TestRelationsAreAskedInsideATransaction(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	vs := b.sow(ctx, x, b.Tenant, 2, "arm-")
	d := pdtest.NewEngine(t)
	d.Refuse(pdid.Id(vs[0].GetId()))
	s := guarded(t, b, d, relation.Options{})

	drv, tx, err := dialect.BeginTx(ctx, b.Drv)
	x.NoError(err)
	defer tx.Rollback()
	in, err := enttx.Rebind(s, drv)
	x.NoError(err)

	_, err = in.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: vs[0].Ref()}.Build())
	unread(t, err)
	res, err := in.Robot().List(b.as(ctx), app.RobotListRequest_builder{Filters: []*app.RobotFilter{
		app.RobotFilter_builder{Ref: vs[0].Ref()}.Build(),
		app.RobotFilter_builder{Ref: vs[1].Ref()}.Build(),
	}}.Build())
	x.NoError(err)
	x.Len(res.GetItems(), 1)
	x.Equal(vs[1].GetId(), res.GetItems()[0].GetId())
	x.Len(d.Take(), 2)

	_, err = in.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: vs[1].Ref(), DateUpdatedForce: new(true), Keeper: z.Ptr("after")}.Build())
	x.NoError(err)
	x.NoError(tx.Commit())
	x.Equal("after", b.Ent.Robot.GetX(ctx, uuid.UUID(vs[1].GetId())).Keeper)
}

// TestNoPatternSelectsARecordingEntity: `*.*` asks about the app's entities,
// its tenant and its holder, and none of payday's recording entities -- whose
// rows are in the name table all the same.
func TestNoPatternSelectsARecordingEntity(t *testing.T) {
	x := require.New(t)
	none := pdtest.NewEngine(t).RefuseAll()
	g, err := pd.NewRelations(none, relation.Options{Entities: []string{"*.*"}})
	x.NoError(err)
	for _, v := range []string{"app.Robot", "app.Cell", "app.Tenant", "app.Holder", "shared.Thing"} {
		x.True(g.Decides(context.Background(), app.RobotService_Get_FullMethodName, v), v)
	}
	for _, v := range []string{"app.Audit", "app.Outbox", "app.Event", "app.Fact", "app.Access", "app.Archived", "app.RowSeal", "app.Owed", "app.StoreMark", "app.NotificationRecord", "app.Entitlement"} {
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

// TestANameCostsTheSameWhetherOrNotItNamesARow: a name is resolved once,
// through the wall, and asked about in one Check whether or not it named a
// row -- a name nobody has as the entity's pdid.None. So a name of a refused
// row, of a walled row, of no row and of a row with no identifier cost alike,
// with the engine answering, failing and out of slots, and answer alike while
// it fails. Answering, a name of a row in the caller's tenant the engine
// refuses is PermissionDenied; a name of a walled row, of none and of a row
// with no identifier -- which the engine was never asked about, and which is
// not shown -- answer alike, and as a name nobody has does with no Guard.
func TestANameCostsTheSameWhetherOrNotItNamesARow(t *testing.T) {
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
		d := pdtest.NewEngine(t)
		d.Refuse(pdid.Id(refused.GetId()))
		o := relation.Options{}
		switch engine {
		case "failing":
			d.Fail(errors.New("down"))
		case "out of slots":
			// One call holds the only slot, and every other is refused.
			o.Limit = 1
			o.Timeout = time.Minute
			held := make(chan struct{})
			d.Before(func(context.Context) error { close(held); <-release; return nil })
			s := guarded(t, b, d, o)
			go func() { _, _ = s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: refused.Ref()}.Build()) }()
			<-held
			d.Take()
			for verb, call := range calls {
				t.Run(engine+"/"+verb, func(t *testing.T) {
					c := cells{}
					for _, ref := range names {
						c.answers = append(c.answers, answer(call(s, ref)))
						c.checks = append(c.checks, len(d.Take()))
					}
					require.Equal(t, c.answers[0], c.answers[1], "refused and walled")
					require.Equal(t, c.answers[0], c.answers[2], "refused and none")
					require.Equal(t, c.answers[0], c.answers[3], "refused and no identifier")
					require.Contains(t, string(c.answers[0]), "Unavailable")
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
					c.checks = append(c.checks, len(d.Take()))
				}
				require.Equal(t, []int{1, 1, 1, 1}, c.checks, "a name cost a different number of Checks")
				if engine == "failing" {
					require.Equal(t, c.answers[0], c.answers[1], "refused and walled")
					require.Equal(t, c.answers[0], c.answers[2], "refused and none")
					require.Equal(t, c.answers[0], c.answers[3], "refused and no identifier")
					require.Contains(t, string(c.answers[0]), "Unavailable")
					return
				}
				require.Equal(t, string(c.answers[0]), status.New(codes.PermissionDenied, refusedRead).String(), "refused")
				require.Equal(t, c.answers[1], c.answers[2], "walled and none")
				require.Equal(t, c.answers[3], c.answers[2], "no identifier and none")
				// A name of no row answers what it does with no Guard.
				require.Equal(t, answer(call(walledWith(t, b, nil), names[2])), c.answers[2])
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
		d := pdtest.NewEngine(t)
		d.Refuse(pdid.Id(refused.GetId()))
		g, err := pd.NewRelations(d, relation.Options{Entities: []string{"app.Robot", "app.Cell"}})
		require.NoError(t, err)
		s, none := walledRecording(t, b, g, rec()), walledRecording(t, b, nil, rec())
		patch := calls["Patch"]
		want := answer(patch(none, names[2]))
		for _, ref := range names[1:] {
			require.Equal(t, want, answer(patch(s, ref)))
		}
		_, err = patch(s, names[0])
		unread(t, err)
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
	d := pdtest.NewEngine(t)
	d.Refuse(pdid.Id(refused.GetId()))
	n := 0
	s := guarded(t, b, d, relation.Options{}, renaming{n: &n, on: func() {
		b.Ent.Robot.UpdateOneId(uuid.UUID(refused.GetId())).SetAlias("x").ExecX(ctx)
	}})
	n = 0
	got, err := s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: z.Ptr("x")}.Build()}.Build()}.Build())
	x.Equal(codes.NotFound, status.Code(err), "%v", err)
	x.Nil(got)
	x.GreaterOrEqual(n, 2, "the row was not renamed between the reads")
	qs := d.Take()
	x.Len(qs, 1)
	x.Equal(pdid.None(pd.RobotDomain), qs[0].Items[0].Object, "a name of no row was not asked about as pdid.None")
}

// TestAKeyThatIsNoIdentifierIsNotShown: a row whose key no Minter made
// cannot be named to the engine, and what cannot be asked about is not shown
// -- left out by key without asking, as a key nobody has, with the engine
// answering or not; left out of a filter; reduced when carried. An open List shows it only where the Lister said
// every row: a list of ids is held to the ones that could have been asked
// about.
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
	d := pdtest.NewEngine(t)
	s := guarded(t, b, d, relation.Options{})
	byKey := app.RobotRef_builder{Id: v.GetId()}.Build()

	_, want := walledWith(t, b, nil).Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: absentRef()}.Build())
	x.Equal(codes.NotFound, status.Code(want), "%v", want)
	_, err = s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: byKey}.Build())
	sameAnswer(t, want, err)
	// Without asking, so the same while the engine cannot answer: the engine
	// said nothing, and nothing is told of the row.
	d.Fail(errors.New("down"))
	_, err = s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: byKey}.Build())
	sameAnswer(t, want, err)
	d.Heal()
	res, err := s.Robot().List(b.as(ctx), app.RobotListRequest_builder{Filters: []*app.RobotFilter{app.RobotFilter_builder{Ref: byKey}.Build()}}.Build())
	x.NoError(err)
	x.Empty(res.GetItems())
	x.Empty(d.Take(), "a key that is no identifier was asked about")

	// Carried: a cell with no identifier is its reference.
	got, err := s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: carrier.Ref(), Select: app.RobotSelect_builder{Cell: app.CellSelect_builder{Alias: new(true)}.Build()}.Build()}.Build())
	x.NoError(err)
	x.True(proto.Equal(app.Cell_builder{Id: unnamedCell.GetId()}.Build(), got.GetCell()), "%v", got.GetCell())

	// An open List: a list of ids holds only what could have been asked about.
	d.ListWith(only(v.GetId(), carrier.GetId()))
	res, err = s.Robot().List(b.as(ctx), app.RobotListRequest_builder{}.Build())
	x.NoError(err)
	x.Len(res.GetItems(), 1)
	x.Equal(carrier.GetId(), res.GetItems()[0].GetId())
	// And every row, when the Lister says every row: the adapter's word.
	d.ListWith(nil)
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
// relations are installed: a name of no row is still NotFound and an Erase by
// it erases nothing, a name of a refused row is PermissionDenied, and None
// named by key is answered as any key nobody has: NotFound when the engine
// allows it, PermissionDenied when it refuses it.
func TestNoRowHoldsTheIdentifierOfNoRow(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	refused := b.robotIn(t, ctx, "refused", cell.GetId())
	d := pdtest.NewEngine(t)
	d.Refuse(pdid.Id(refused.GetId()))
	s := guarded(t, b, d, relation.Options{})
	none := pdid.None(pd.RobotDomain)

	_, err := s.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{
		Id:     none.Bytes(),
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Alias:  "planted",
	}.Build())
	x.Equal(codes.InvalidArgument, status.Code(err), "%v", err)

	// Planted around the servers.
	b.Ent.Robot.Create().SetId(none.Uuid()).SetTenantId(b.Tenant.Uuid()).SetAlias("planted").SetSecret([]byte{}).SetKeeper("").SetRuns(0).SetDateUpdated(time.Now()).SetDateCreated(time.Now()).SaveX(ctx)
	slug := func(alias string) *app.RobotRef {
		return app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: z.Ptr(alias)}.Build()}.Build()
	}
	_, err = s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: slug("nobody")}.Build())
	x.Equal(codes.NotFound, status.Code(err), "%v", err)
	_, err = s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: slug("nobody"), DateUpdatedForce: new(true), Keeper: z.Ptr("written")}.Build())
	x.Equal(codes.NotFound, status.Code(err), "%v", err)
	res, err := s.Robot().Erase(b.as(ctx), slug("nobody"))
	x.NoError(err)
	x.False(res.GetErased())

	_, err = s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: slug("refused")}.Build())
	unread(t, err)
	_, err = s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: slug("refused"), DateUpdatedForce: new(true), Keeper: z.Ptr("written")}.Build())
	unread(t, err)
	_, err = s.Robot().Erase(b.as(ctx), slug("refused"))
	unread(t, err)

	// None by key: the engine's verdict of it, as of any key; never the row.
	byKey := app.RobotRef_builder{Id: none.Bytes()}.Build()
	_, err = s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: byKey}.Build())
	x.Equal(codes.NotFound, status.Code(err), "%v", err)
	res, err = s.Robot().Erase(b.as(ctx), byKey)
	x.NoError(err)
	x.False(res.GetErased())
	d.Refuse(none)
	_, err = s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: byKey}.Build())
	unread(t, err)
	_, err = s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: byKey, DateUpdatedForce: new(true), Keeper: z.Ptr("written")}.Build())
	unread(t, err)
	// And a name of no row is not refused for it: its None is not used.
	_, err = s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: slug("nobody")}.Build())
	x.Equal(codes.NotFound, status.Code(err), "%v", err)
	planted := b.Ent.Robot.GetX(ctx, none.Uuid())
	x.Empty(planted.Keeper, "a name of no row was written into the planted row")
	x.Nil(planted.DateErased, "a name of no row erased the planted row")
}

// byRow are the four calls that name one row of their own, each of which
// answers a refused read of it PermissionDenied: an Erase's answer, when it
// erased nothing, is NotFound's.
func byRow(b *built, ctx context.Context, s app.Server) map[string]func(ref *app.RobotRef) error {
	return map[string]func(ref *app.RobotRef) error{
		"Get": func(ref *app.RobotRef) error {
			_, err := s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: ref}.Build())
			return err
		},
		"Patch": func(ref *app.RobotRef) error {
			_, err := s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: ref, DateUpdatedForce: new(true)}.Build())
			return err
		},
		"Apply": func(ref *app.RobotRef) error {
			_, err := s.Robot().Apply(b.as(ctx), app.RobotApplyRequest_builder{Ref: ref, Patch: patch.MustNewUntyped(patch.Target(patch.Name("keeper")).Test(patch.Str("")))}.Build())
			return err
		},
		"Erase": func(ref *app.RobotRef) error {
			v, err := s.Robot().Erase(b.as(ctx), ref)
			if err == nil && !v.GetErased() {
				return status.Error(codes.NotFound, "erased nothing")
			}
			return err
		},
	}
}

// TestNotFoundByKeyNeverTellsOfARowTheCallerMayNotRead: by key, NotFound
// -- an Erase that erased nothing -- is answered only of a key the engine was
// asked about in that call and let the caller read, or of a key that is no
// identifier, which names no row a Guard ever shows; and PermissionDenied is
// answered only of a key the engine refused. A key that is no identifier is
// never put to the engine, and answers exactly what it does with no Guard
// when it names no row there either. Over a row that is there, one behind the
// wall, one erased, one never made, the identifier of no row, another
// entity's identifier, a random key and one that is no key at all.
func TestNotFoundByKeyNeverTellsOfARowTheCallerMayNotRead(t *testing.T) {
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	require.NoError(t, err)
	walled := b.sow(ctx, require.New(t), pdid.Id(other.GetId()), 1, "theirs-")[0]
	erased := b.robotIn(t, ctx, "erased", cell.GetId())
	_, err = b.Ungated.Robot().Erase(ctx, erased.Ref())
	require.NoError(t, err)
	k := uuid.New()

	refuse := false
	d := pdtest.NewEngine(t)
	d.RefuseWith(func(_ relation.Query, v relation.Item) bool { return refuse })
	s := guarded(t, b, d, relation.Options{})
	none := walledWith(t, b, nil)
	for _, refusing := range []bool{false, true} {
		for verb, call := range byRow(b, ctx, s) {
			keys := map[string][]byte{
				"present":          b.robotIn(t, ctx, fmt.Sprintf("present-%s-%v", strings.ToLower(verb), refusing), cell.GetId()).GetId(),
				"behind the wall":  walled.GetId(),
				"erased":           erased.GetId(),
				"never made":       pdid.New(pd.RobotDomain).Bytes(),
				"of no row":        pdid.None(pd.RobotDomain).Bytes(),
				"another entity's": cell.GetId(),
				"a random key":     k[:],
				"no key":           []byte("abc"),
			}
			for what, key := range keys {
				t.Run(fmt.Sprintf("%s/%s/refusing=%v", verb, what, refusing), func(t *testing.T) {
					x := require.New(t)
					refuse = refusing
					err := call(app.RobotRef_builder{Id: key}.Build())
					asked := map[pdid.Id]bool{}
					for _, q := range d.Take() {
						for _, v := range q.Items {
							if v.Action == relation.Read {
								asked[v.Object] = true
							}
						}
					}
					if what == "another entity's" || what == "a random key" || what == "no key" {
						x.False(len(key) == 16 && asked[pdid.Id(key)], "a key that is no identifier was asked about")
						sameAnswer(t, byRow(b, ctx, none)[verb](app.RobotRef_builder{Id: key}.Build()), err)
						return
					}
					x.True(asked[pdid.Id(key)], "an identifier was not asked about")
					if status.Code(err) == codes.NotFound {
						x.False(refusing, "NotFound of a key the engine refused: %v", err)
					}
					if status.Code(err) == codes.PermissionDenied {
						x.True(refusing, "PermissionDenied of a key the engine allowed: %v", err)
					}
					if refusing {
						unread(t, err)
					}
				})
			}
		}
	}
}

// TestARefusalByNameIsOnlyInTheCallersTenant: with the engine refusing every
// read, a name is PermissionDenied only when it resolves, through the wall, to
// a row -- of the caller's own tenant. A name of a row in another tenant, of a
// row erased and a name nobody has are NotFound, as with no Guard: the wall,
// and what a read answers with, are met first.
func TestARefusalByNameIsOnlyInTheCallersTenant(t *testing.T) {
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	b.robotIn(t, ctx, "mine", cell.GetId())
	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	require.NoError(t, err)
	theirs := b.sow(ctx, require.New(t), pdid.Id(other.GetId()), 1, "theirs-")[0]
	gone := b.robotIn(t, ctx, "gone", cell.GetId())
	_, err = b.Ungated.Robot().Erase(ctx, gone.Ref())
	require.NoError(t, err)
	d := pdtest.NewEngine(t)
	d.RefuseWith(func(_ relation.Query, v relation.Item) bool { return v.Action == relation.Read })
	s, none := guarded(t, b, d, relation.Options{}), walledWith(t, b, nil)

	for verb, call := range byRow(b, ctx, s) {
		t.Run(verb, func(t *testing.T) {
			x := require.New(t)
			unread(t, call(slugIn(b.Tenant.Bytes(), "mine")))
			for _, ref := range []*app.RobotRef{slugIn(other.GetId(), theirs.GetAlias()), slugIn(b.Tenant.Bytes(), "gone"), slugIn(b.Tenant.Bytes(), "nobody")} {
				err := call(ref)
				x.Equal(codes.NotFound, status.Code(err), "%v", err)
				sameAnswer(t, byRow(b, ctx, none)[verb](ref), err)
			}
		})
	}
}

// TestARefusalCarriesNothingOfTheRow: every refused read is the same status,
// whichever row, by key or by name, whatever the call: no key a name resolved
// to, no detail, nothing of which check failed beyond that it was a read --
// in process and over the wire. And it is not logged.
func TestARefusalCarriesNothingOfTheRow(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	one := b.robotIn(t, ctx, "one", cell.GetId())
	two := b.robotIn(t, ctx, "two", cell.GetId())
	d := pdtest.NewEngine(t)
	d.Refuse(pdid.Id(one.GetId()), pdid.Id(two.GetId()))
	var logs bytes.Buffer
	g := relations(t, d, relation.Options{Log: slog.New(slog.NewJSONHandler(&logs, nil))})
	s := walledWith(t, b, g)

	want := status.New(codes.PermissionDenied, refusedRead).Proto()
	x.Empty(want.GetDetails())
	for verb, call := range byRow(b, ctx, s) {
		for _, ref := range []*app.RobotRef{one.Ref(), two.Ref(), slugIn(b.Tenant.Bytes(), "one"), slugIn(b.Tenant.Bytes(), "two")} {
			got := status.Convert(call(ref)).Proto()
			x.True(proto.Equal(want, got), "%s: %v", verb, got)
		}
	}
	x.Empty(logs.String(), "a refused read was logged")

	b.Walled = s
	c := app.NewClient(pdtest.Serve(t, b.grpc(t, pdtest.Logging(t))))
	for _, ref := range []*app.RobotRef{one.Ref(), slugIn(b.Tenant.Bytes(), "two")} {
		_, err := c.Robot().Get(b.travels(ctx), app.RobotGetRequest_builder{Ref: ref}.Build())
		unread(t, err)
		_, err = c.Robot().Patch(b.travels(ctx), app.RobotPatchRequest_builder{Ref: ref, DateUpdatedForce: new(true)}.Build())
		unread(t, err)
	}
	x.NotContains(logs.String(), "relation refused")
}

// TestAnRPCOfTheAppsReadsAsTheGetItReadsThrough: the app's own RPCs read the
// row they name through the sink's Get, and pass on what it answers. A Move of
// a robot the caller may not read, or into a cell it may not read, is refused
// PermissionDenied -- the Get's answer, not the NotFound it turns a missing
// cell into -- with nothing moved and no event kept; a cell nobody has is
// still "Cell not found". The namesake that only reads answers the Get's.
func TestAnRPCOfTheAppsReadsAsTheGetItReadsThrough(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	from := b.cellIn(t, ctx, b.Tenant, "from", nil)
	shut := b.cellIn(t, ctx, b.Tenant, "shut", nil)
	open := b.cellIn(t, ctx, b.Tenant, "open", nil)
	robot := b.robotIn(t, ctx, "arm", from.GetId())
	hidden := b.robotIn(t, ctx, "hidden", from.GetId())
	d := pdtest.NewEngine(t)
	d.Refuse(pdid.Id(shut.GetId()), pdid.Id(hidden.GetId()))
	sink, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()), bare.WithRecorder(pd.Recorder(b.Contents)), bare.WithScope(pd.Wall()))
	x.NoError(err)
	b.Walled, err = app.Build(sink.WithWatch(b.Watch).WithRelations(relations(t, d, relation.Options{})),
		core.Build(b.Drv, b.Contents), pd.AuditBuild(), pd.SecretBuild(), gateBuild())
	x.NoError(err)
	c := app.NewClient(pdtest.Serve(t, b.grpc(t, pdtest.Logging(t))))
	events := b.Ent.Event.Query().CountX(ctx)
	move := func(ref *app.RobotRef, to []byte) error {
		_, err := c.Robot().Move(b.travels(ctx), app.RobotMoveRequest_builder{Ref: ref, To: app.CellRef_builder{Id: to}.Build()}.Build())
		return err
	}

	unread(t, move(hidden.Ref(), open.GetId()))
	unread(t, move(robot.Ref(), shut.GetId()))
	err = move(robot.Ref(), pdid.New(pd.CellDomain).Bytes())
	x.Equal(codes.NotFound, status.Code(err), "%v", err)
	x.Equal("Cell not found", status.Convert(err).Message())
	for _, v := range []*app.Robot{robot, hidden} {
		x.Equal(from.GetId(), b.Ent.Robot.GetX(ctx, uuid.UUID(v.GetId())).CellId[:])
	}
	x.Equal(events, b.Ent.Event.Query().CountX(ctx), "the event of a refused move was kept")
	x.NoError(move(robot.Ref(), open.GetId()), "an allowed move is refused, so this proved nothing")

	_, err = c.Robot().Seal(b.travels(ctx), hidden.Ref())
	unread(t, err)
}

// TestAGuardThatAllowsEverythingAnswersAsNoGuard: a Guard that allows every
// read and write answers every Get, Patch, Apply and Erase, by key and by
// name, exactly as no Guard does -- over the unusual: another entity's
// identifier, a random key, a key of the wrong length, the identifier of no
// row, a row behind the wall, an erased one, and references that name
// nothing -- with the tenant decided by the Guard and without. The one
// difference is inherent and pinned as such: a row whose key no Minter made
// cannot be named to the engine and is not shown, by key or by its name, where
// no Guard shows it. Edges are [TestAnEdgeThatNamesNothingIsRefusedAsWithNoGuard]'s.
func TestAGuardThatAllowsEverythingAnswersAsNoGuard(t *testing.T) {
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	seen := b.robotIn(t, ctx, "seen", cell.GetId())
	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	require.NoError(t, err)
	walled := b.sow(ctx, require.New(t), pdid.Id(other.GetId()), 1, "theirs-")[0]
	erased := b.robotIn(t, ctx, "erased", cell.GetId())
	_, err = b.Ungated.Robot().Erase(ctx, erased.Ref())
	require.NoError(t, err)
	plain, err := bare.NewServer(b.Ent)
	require.NoError(t, err)
	k := uuid.New()
	v4, err := plain.Robot().Add(ctx, app.RobotAddRequest_builder{Id: k[:], Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "v4"}.Build())
	require.NoError(t, err)
	random := uuid.New()

	byKey := func(k []byte) *app.RobotRef { return app.RobotRef_builder{Id: k}.Build() }
	refs := []struct {
		what string
		ref  *app.RobotRef
	}{
		{"key: a visible row", seen.Ref()},
		{"key: another entity's identifier", byKey(cell.GetId())},
		{"key: a random key", byKey(random[:])},
		{"key: three bytes", byKey([]byte("abc"))},
		{"key: the identifier of no row", byKey(pdid.None(pd.RobotDomain).Bytes())},
		{"key: never made", absentRef()},
		{"key: behind the wall", walled.Ref()},
		{"key: erased", erased.Ref()},
		{"name: a visible row", slugIn(b.Tenant.Bytes(), "seen")},
		{"name: nobody's", slugIn(b.Tenant.Bytes(), "nobody")},
		{"name: another tenant's", slugIn(other.GetId(), walled.GetAlias())},
		{"name: an erased row's", slugIn(b.Tenant.Bytes(), "erased")},
		{"nothing: nil", nil},
		{"nothing: an empty reference", &app.RobotRef{}},
		{"nothing: an empty slug", app.RobotRef_builder{Slug: &app.RobotRefBySlug{}}.Build()},
		{"nothing: a slug with no tenant", app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Alias: z.Ptr("seen")}.Build()}.Build()},
		{"nothing: a slug with an empty tenant", app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: &app.TenantRef{}, Alias: z.Ptr("seen")}.Build()}.Build()},
	}
	inherent := []struct {
		what string
		ref  *app.RobotRef
	}{
		{"key: a visible row no Minter made", byKey(v4.GetId())},
		{"name: a visible row no Minter made", slugIn(b.Tenant.Bytes(), "v4")},
	}
	answer := func(v proto.Message, err error) string {
		if err != nil {
			return status.Convert(err).String()
		}
		return string(bytesOf(t, v))
	}
	calls := map[string]func(s app.Server, ref *app.RobotRef) string{
		"Get": func(s app.Server, ref *app.RobotRef) string {
			return answer(s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: ref}.Build()))
		},
		// No version: refused by validation, so a visible row is not written.
		"Patch": func(s app.Server, ref *app.RobotRef) string {
			return answer(s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: ref, Keeper: z.Ptr("k")}.Build()))
		},
		// A test that holds: nothing written, the row answered.
		"Apply": func(s app.Server, ref *app.RobotRef) string {
			return answer(s.Robot().Apply(b.as(ctx), app.RobotApplyRequest_builder{Ref: ref, Patch: patch.MustNewUntyped(patch.Target(patch.Name("keeper")).Test(patch.Str("")))}.Build()))
		},
		"Erase": func(s app.Server, ref *app.RobotRef) string {
			return answer(s.Robot().Erase(b.as(ctx), ref))
		},
	}
	short := func(v string) string {
		if strings.HasPrefix(v, "rpc error: ") {
			return strings.TrimPrefix(v, "rpc error: ")
		}
		return "ok"
	}
	// With the tenant decided too, a slug's tenant is a reference to a row
	// the Guard decides: one that names nothing is sent on as it is, as the
	// slug's own is (payday#356).
	for _, decided := range [][]string{{"app.Robot", "app.Cell"}, {"app.Robot", "app.Cell", "app.Tenant"}} {
		s, none := guarded(t, b, pdtest.NewEngine(t), relation.Options{Entities: decided}), walledWith(t, b, nil)
		tenants := fmt.Sprintf("tenants decided=%v", len(decided) == 3)
		for _, verb := range []string{"Get", "Patch", "Apply", "Erase"} {
			call := calls[verb]
			for _, tt := range refs {
				t.Run(tenants+"/"+verb+"/"+tt.what, func(t *testing.T) {
					if verb == "Erase" && (tt.what == "key: a visible row" || tt.what == "name: a visible row") {
						// Erasing it is a write; each server erases a row of its own.
						g, n := b.robotIn(t, ctx, fmt.Sprint("erase-g-", len(decided)), cell.GetId()), b.robotIn(t, ctx, fmt.Sprint("erase-n-", len(decided)), cell.GetId())
						got, want := call(s, g.Ref()), call(none, n.Ref())
						require.Equal(t, want, got)
						t.Logf("table: %s | %s | %s | %s | %s", tenants, verb, tt.what, short(want), short(got))
						return
					}
					got := call(s, tt.ref)
					want := call(none, tt.ref)
					require.Equal(t, want, got)
					t.Logf("table: %s | %s | %s | %s | %s", tenants, verb, tt.what, short(want), short(got))
				})
			}
			for _, tt := range inherent {
				t.Run(tenants+"/"+verb+"/"+tt.what, func(t *testing.T) {
					// The Guard first: the server with none erases the row.
					got := call(s, tt.ref)
					want := call(none, tt.ref)
					switch verb {
					case "Erase":
						require.Equal(t, answer(app.RobotEraseResponse_builder{}.Build(), nil), got, "erased a row the Guard cannot show")
					case "Patch":
						// Refused for the version it did not give before the row
						// matters, with a Guard or without.
						require.Equal(t, want, got)
					default:
						require.Contains(t, got, "NotFound", "a row the Guard cannot show was shown")
					}
					t.Logf("table: %s | %s | %s | %s | %s", tenants, verb, tt.what, short(want), short(got))
				})
			}
		}
	}
}

// TestAnEdgeThatNamesNothingIsRefusedAsWithNoGuard: an edge in a request
// body whose reference names nothing -- an empty one, an empty key, an empty
// slug, a slug with no tenant, or with an empty or a malformed tenant -- is
// sent on as it is, as the call's own reference is, and the server behind
// refuses it as it does with no Guard: in the same words, with the same
// statements run, in the same order, and without the engine being asked
// about it. It was pinned as a known difference until payday#356: pdNamers
// sent it on as the target's pdid.None, asking the engine about None, and a
// sink with no gate in front answered NotFound ("Holder: referenced entity not
// found", or "Robot not found" from an Add); through the gate, a slug with an
// empty tenant, where the Guard decides tenants, answered the gate's NotFound.
//
// Every request a reference can be put in by pdNamers is one of: an edge an
// Add or an AddMany sets, read by the server behind through the target's
// GetKey; one a Patch moves, read through GetKey before the Patch begins its
// transaction; one a List filter names, read by the target's Pick into a
// predicate; and a slug's tenant, read by the slug's Pick. Each of those
// refuses whatever Pick refuses before it runs a statement for it, so sending
// it on can never make the server behind resolve a name. The stacks: the sink
// alone, and the walled stack with the trail, with a recorder that takes the
// row as it was, and with an admission policy -- the two that make the
// server behind read rows earlier.
func TestAnEdgeThatNamesNothingIsRefusedAsWithNoGuard(t *testing.T) {
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	robot := b.robotIn(t, ctx, "arm", cell.GetId())
	drv, n := queries(b.Drv)
	slug := func(tenant *app.TenantRef, alias *string) *app.RobotRef {
		return app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: tenant, Alias: alias}.Build()}.Build()
	}
	robots := []struct {
		what string
		ref  func() *app.RobotRef
	}{
		{"an empty reference", func() *app.RobotRef { return &app.RobotRef{} }},
		{"an empty key", func() *app.RobotRef { return app.RobotRef_builder{Id: []byte{}}.Build() }},
		{"an empty slug", func() *app.RobotRef { return slug(nil, nil) }},
		{"a slug with no tenant", func() *app.RobotRef { return slug(nil, z.Ptr("x")) }},
		{"a slug with an empty tenant", func() *app.RobotRef { return slug(&app.TenantRef{}, z.Ptr("x")) }},
		{"a slug with a malformed tenant", func() *app.RobotRef { return slug(app.TenantRef_builder{Id: []byte("abc")}.Build(), z.Ptr("x")) }},
	}
	cells := []struct {
		what string
		ref  func() *app.CellRef
	}{
		{"an empty reference", func() *app.CellRef { return &app.CellRef{} }},
		{"an empty key", func() *app.CellRef { return app.CellRef_builder{Id: []byte{}}.Build() }},
	}
	tenants := []struct {
		what string
		ref  func() *app.TenantRef
	}{
		{"an empty reference", func() *app.TenantRef { return &app.TenantRef{} }},
		{"an empty key", func() *app.TenantRef { return app.TenantRef_builder{Id: []byte{}}.Build() }},
	}
	tenant := func() *app.TenantRef { return app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build() }
	robotAdd := func(cell *app.CellRef, alias string) *app.RobotAddRequest {
		return app.RobotAddRequest_builder{Tenant: tenant(), Cell: cell, Alias: alias}.Build()
	}

	// Each call, its shape, and the entity whose reference names nothing.
	type call struct {
		what   string
		target string
		domain pdid.Domain
		do     func(s app.Server) error
	}
	calls := []call{}
	for _, tt := range robots {
		calls = append(calls,
			call{"Holder.Patch robot/" + tt.what, "app.Robot", pd.RobotDomain, func(s app.Server) error {
				_, err := s.Holder().Patch(b.as(ctx), app.HolderPatchRequest_builder{Ref: app.HolderRef_builder{Id: b.Holder.Bytes()}.Build(), DateUpdatedForce: z.Ptr(true), Robot: tt.ref()}.Build())
				return err
			}},
			call{"Holder.Add robot/" + tt.what, "app.Robot", pd.RobotDomain, func(s app.Server) error {
				_, err := s.Holder().Add(b.as(ctx), app.HolderAddRequest_builder{Tenant: tenant(), Robot: tt.ref()}.Build())
				return err
			}},
		)
	}
	for _, tt := range cells {
		calls = append(calls,
			call{"Robot.Patch cell/" + tt.what, "app.Cell", pd.CellDomain, func(s app.Server) error {
				_, err := s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: robot.Ref(), DateUpdatedForce: z.Ptr(true), Cell: tt.ref()}.Build())
				return err
			}},
			call{"Robot.Add cell/" + tt.what, "app.Cell", pd.CellDomain, func(s app.Server) error {
				_, err := s.Robot().Add(b.as(ctx), robotAdd(tt.ref(), "added"))
				return err
			}},
			// The first item is whole, so the second is refused by its index.
			call{"Robot.AddMany cell/" + tt.what, "app.Cell", pd.CellDomain, func(s app.Server) error {
				_, err := s.Robot().AddMany(b.as(ctx), app.RobotAddManyRequest_builder{Items: []*app.RobotAddRequest{
					robotAdd(app.CellRef_builder{Id: cell.GetId()}.Build(), "many-0"),
					robotAdd(tt.ref(), "many-1"),
				}}.Build())
				return err
			}},
		)
	}
	for _, tt := range tenants {
		calls = append(calls,
			call{"Robot.Add tenant/" + tt.what, "app.Tenant", pd.TenantDomain, func(s app.Server) error {
				_, err := s.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{Tenant: tt.ref(), Alias: "added"}.Build())
				return err
			}},
			call{"Robot.List tenant/" + tt.what, "app.Tenant", pd.TenantDomain, func(s app.Server) error {
				_, err := s.Robot().List(b.as(ctx), app.RobotListRequest_builder{Filters: []*app.RobotFilter{app.RobotFilter_builder{Tenant: tt.ref()}.Build()}}.Build())
				return err
			}},
			call{"Holder.List tenant/" + tt.what, "app.Tenant", pd.TenantDomain, func(s app.Server) error {
				_, err := s.Holder().List(b.as(ctx), app.HolderListRequest_builder{Filters: []*app.HolderFilter{app.HolderFilter_builder{Tenant: tt.ref()}.Build()}}.Build())
				return err
			}},
		)
	}

	before := b.Ent.Robot.Query().CountX(ctx)
	for _, decided := range [][]string{{"app.Robot", "app.Cell"}, {"app.Robot", "app.Cell", "app.Tenant"}} {
		for stack, made := range namesNothingStacks(t, b, drv) {
			d := pdtest.NewEngine(t)
			s, none := made(relations(t, d, relation.Options{Entities: decided})), made(nil)
			for _, c := range calls {
				t.Run(fmt.Sprintf("tenants decided=%v/%s/%s", len(decided) == 3, stack, c.what), func(t *testing.T) {
					x := require.New(t)
					n.reset()
					want := c.do(none)
					unguarded := n.reset()
					d.Take()
					got := c.do(s)
					guarded, asked := n.reset(), d.Take()
					t.Logf("%s: %v; statements: no Guard %q, Guard %q", c.what, got, unguarded, guarded)

					x.Equal(codes.InvalidArgument, status.Code(want), "no Guard: %v", want)
					sameAnswer(t, want, got)
					// The same statements, on the same tables, with the same
					// arguments, in the same order. Through the gate they are the
					// reads of the other rows the request names by key, before
					// the edge -- each through the sink's Get, which with a Guard
					// carries the relations scope's `id <> None` as every read
					// does; on the sink alone, no query at all -- an AddMany's
					// transaction begun and rolled back.
					x.Equal(statementShapes(unguarded), statementShapes(guarded), "a Guard that allows everything ran other statements")
					if strings.HasPrefix(stack, "ungated") {
						x.Equal(sameStatements(unguarded), sameStatements(guarded))
						for _, v := range guarded {
							x.True(strings.HasPrefix(v, "driver.Tx(") && strings.HasSuffix(v, "): started") ||
								strings.HasPrefix(v, "Tx(") && strings.HasSuffix(v, "): rollbacked"),
								"an edge that names nothing ran %q", v)
						}
					}
					none := pdid.None(c.domain)
					for _, q := range asked {
						for _, v := range q.Items {
							x.False(v.Entity == c.target && v.Object == none, "asked about %s's None: %+v", c.target, v)
							for _, l := range v.Edges {
								// The edge that names nothing is to the zero
								// identifier; the AddMany's first item's is to its cell.
								x.False(l.Object == none, "an edge was handed to the engine as %s's None: %+v", c.target, l)
								if l.Entity == c.target {
									x.True(l.Object.IsZero() || l.Object == pdid.Id(cell.GetId()), "%+v", l)
								}
							}
						}
					}
				})
			}
		}
	}
	// The one read a Guard adds before such an edge is refused: the call's own
	// row named by a name, which the sink reads -- through the wall, by the
	// slug -- to decide it, before the server behind is called. With no Guard
	// the server behind refuses the edge first and reads nothing.
	t.Run("the own row by a name", func(t *testing.T) {
		x := require.New(t)
		d := pdtest.NewEngine(t)
		made := namesNothingStacks(t, b, drv)["ungated"]
		s, none := made(relations(t, d, relation.Options{Entities: []string{"app.Robot", "app.Cell"}})), made(nil)
		patch := func(s app.Server) error {
			_, err := s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: slugIn(b.Tenant.Bytes(), "arm"), DateUpdatedForce: z.Ptr(true), Cell: &app.CellRef{}}.Build())
			return err
		}
		n.reset()
		want := patch(none)
		unguarded := n.reset()
		d.Take()
		got := patch(s)
		guarded, asked := n.reset(), d.Take()
		sameAnswer(t, want, got)
		x.Equal(codes.InvalidArgument, status.Code(got), "%v", got)
		x.Empty(unguarded)
		x.Len(guarded, 1, "%q", guarded)
		x.True(strings.HasPrefix(statementShapes(guarded)[0], "SELECT robot [arm "), "%q", guarded)
		x.Len(asked, 1, "the own row, and nothing of the edge")
	})

	require.Equal(t, before, b.Ent.Robot.Query().CountX(ctx), "a robot was added")
	require.Zero(t, b.Ent.Holder.GetX(ctx, uuid.UUID(b.Holder)).RobotId, "a holder was pointed at a robot")
	require.Equal(t, cell.GetId(), b.Ent.Robot.GetX(ctx, uuid.UUID(robot.GetId())).CellId[:], "a robot was moved")
}

// namesNothingStacks is each configuration a request that names nothing is
// tried on: the sink with no gate in front, and the walled stack -- each with
// no recorder or the trail and the Watch's, with a recorder that takes the
// row as it was, and with an admission policy that admits everything. Each is built
// over a client of its own on `drv`, with the Guard it is handed installed
// when that is not nil: an admission policy is installed on the client.
func namesNothingStacks(t *testing.T, b *built, drv dialect.Driver) map[string]func(*relation.Guard) app.Server {
	t.Helper()
	sink := func(g *relation.Guard, opts ...bare.Option) pd.Sink {
		db := ent.NewClient(ent.Driver(drv))
		s, err := pd.NewSink(db, append([]bare.Option{bare.WithMinter(pd.Minter()), bare.WithScope(pd.Wall())}, opts...)...)
		require.NoError(t, err)
		if g != nil {
			s = s.WithRelations(g)
		}
		return s
	}
	gated := func(g *relation.Guard, opts ...bare.Option) app.Server {
		stack, err := app.Build(sink(g, opts...).WithWatch(b.Watch), pd.AuditBuild(), pd.SecretBuild(), gateBuild())
		require.NoError(t, err)
		return stack
	}
	trail := func() bare.Recorder {
		return bare.Recorders{pd.Recorder(audit.Contents{}), pd.WatchRecorder(b.Watch)}
	}
	previous := func() bare.Option {
		return bare.WithRecorder(bare.Recorders{pd.Recorder(audit.Contents{}), pd.ResourceRecorder(b.Watch, false, nil, resource.RecorderOptions{Previous: true})})
	}
	admitted := func() bare.Option {
		admit := admission.Func(func(context.Context, admission.Call) error { return nil })
		return pd.Admission(admit, admission.Options{Entities: []string{"app.Robot", "app.Holder"}})
	}
	return map[string]func(*relation.Guard) app.Server{
		"ungated": func(g *relation.Guard) app.Server { return sink(g) },
		// The gate refuses an edge it reads before the server behind sees
		// it; these are the server behind meeting it with each installed.
		"ungated, previous images": func(g *relation.Guard) app.Server { return sink(g, previous()) },
		"ungated, admission": func(g *relation.Guard) app.Server {
			return sink(g, bare.WithRecorder(trail()), admitted())
		},
		"gated":                  func(g *relation.Guard) app.Server { return gated(g, bare.WithRecorder(trail())) },
		"gated, previous images": func(g *relation.Guard) app.Server { return gated(g, previous()) },
		"gated, admission": func(g *relation.Guard) app.Server {
			return gated(g, bare.WithRecorder(trail()), admitted())
		},
	}
}

// sameStatements is what a driver of [queries] ran, with the name of each
// transaction left out: a transaction's identifier is new every time.
func sameStatements(vs []string) []string {
	out := make([]string, len(vs))
	for i, v := range vs {
		out[i] = txName.ReplaceAllString(v, "Tx")
	}
	return out
}

var txName = regexp.MustCompile(`Tx\([^)]*\)`)

// statementShapes is what a driver of [queries] ran, each statement as what
// it is, the table it is on and its arguments -- without the identifier of
// no row of any entity, which the relations scope adds to every read of an
// entity a Guard may decide (`id <> None`), and without the name of a
// transaction. Read so that it is the same on every dialect: a table is
// quoted in backticks on SQLite and in double quotes on PostgreSQL, the
// placeholders are `?` on one and `$N` on the other, and the scope's
// predicate is put in parentheses with the wall's -- so the text of the
// conditions is set aside, and the arguments, in order, stand for them.
func statementShapes(vs []string) []string {
	out := make([]string, len(vs))
	for i, v := range sameStatements(vs) {
		op, table, args := statementOp.FindStringSubmatch(v), statementTable.FindStringSubmatch(v), statementArgs.FindStringSubmatch(v)
		if op == nil || table == nil || args == nil {
			out[i] = v
			continue
		}
		kept := []string{}
		for _, a := range strings.Fields(args[1]) {
			if !noRow.MatchString(a) {
				kept = append(kept, a)
			}
		}
		out[i] = fmt.Sprintf("%s %s %v", op[1], table[1], kept)
	}
	return out
}

var (
	statementOp    = regexp.MustCompile(`query=(\w+)`)
	statementTable = regexp.MustCompile("(?:FROM|INTO|UPDATE) [`\"]([^`\"]+)[`\"]")
	statementArgs  = regexp.MustCompile(`args=\[(.*)\]$`)
	noRow          = regexp.MustCompile(`^00000000-0000-8000-80[0-9a-f]{2}-000000000000$`)
)

// statements is what a driver of [queries] ran: each statement, and each
// transaction begun or ended, in the words the driver logs them in.
type statements struct {
	mu sync.Mutex
	vs []string
}

func (s *statements) reset() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.vs
	s.vs = nil
	return out
}

// queries is a driver over `drv` that keeps what is run through it.
func queries(drv dialect.Driver) (dialect.Driver, *statements) {
	n := &statements{}
	return dialect.DebugWithContext(drv, func(_ context.Context, vs ...any) {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.vs = append(n.vs, fmt.Sprint(vs...))
	}), n
}

// TestAReferenceThatNamesNothingIsRefusedAsWithNoGuard: a reference with no
// key and no whole name -- nil, empty, a slug with nothing in it, with no
// tenant, with an empty tenant or a tenant whose key is malformed, an empty
// key -- is sent on as it is, and the server behind refuses it by validation
// as it does with no Guard: in the same words, with the same statements run
// -- none but a transaction begun and rolled back -- and without asking the
// engine. Where it was sent on as the identifier of no row, a Get of it was
// NotFound and an Erase of it erased nothing and succeeded. A slug whose
// tenant names nothing, with the tenant itself decided by the Guard, was so
// until payday#356: the tenant, a reference to another row, was resolved to
// the identifier of no row, and the slug was then a name nobody has, looked
// up once. The tenant is now sent on as it is too, and the slug's Pick
// refuses it. On the sink alone and on each walled stack of
// [namesNothingStacks].
func TestAReferenceThatNamesNothingIsRefusedAsWithNoGuard(t *testing.T) {
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	b.robotIn(t, ctx, "seen", cell.GetId())
	drv, n := queries(b.Drv)
	shapes := []struct {
		what string
		ref  *app.RobotRef
	}{
		{"nil", nil},
		{"empty", &app.RobotRef{}},
		{"an empty key", app.RobotRef_builder{Id: []byte{}}.Build()},
		{"an empty slug", app.RobotRef_builder{Slug: &app.RobotRefBySlug{}}.Build()},
		{"a slug with no tenant", app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Alias: z.Ptr("seen")}.Build()}.Build()},
		{"a slug with an empty tenant", app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: &app.TenantRef{}, Alias: z.Ptr("seen")}.Build()}.Build()},
		{"a slug whose tenant's key is malformed", app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: app.TenantRef_builder{Id: []byte("abc")}.Build(), Alias: z.Ptr("seen")}.Build()}.Build()},
	}
	calls := map[string]func(s app.Server, ref *app.RobotRef) error{
		"Get": func(s app.Server, ref *app.RobotRef) error {
			_, err := s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: ref}.Build())
			return err
		},
		"Patch": func(s app.Server, ref *app.RobotRef) error {
			_, err := s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: ref, DateUpdatedForce: new(true), Keeper: z.Ptr("k")}.Build())
			return err
		},
		"Apply": func(s app.Server, ref *app.RobotRef) error {
			_, err := s.Robot().Apply(b.as(ctx), app.RobotApplyRequest_builder{Ref: ref, Patch: patch.MustNewUntyped(patch.Target(patch.Name("keeper")).Assign(patch.Str("k")))}.Build())
			return err
		},
		"Erase": func(s app.Server, ref *app.RobotRef) error {
			v, err := s.Robot().Erase(b.as(ctx), ref)
			if err == nil {
				return status.Errorf(codes.OK, "erased=%v", v.GetErased())
			}
			return err
		},
		"List": func(s app.Server, ref *app.RobotRef) error {
			_, err := s.Robot().List(b.as(ctx), app.RobotListRequest_builder{Filters: []*app.RobotFilter{app.RobotFilter_builder{Ref: ref}.Build()}}.Build())
			return err
		},
	}
	for _, entities := range [][]string{{"app.Robot", "app.Cell"}, {"app.Robot", "app.Cell", "app.Tenant"}} {
		for stack, made := range namesNothingStacks(t, b, drv) {
			d := pdtest.NewEngine(t)
			s, none := made(relations(t, d, relation.Options{Entities: entities})), made(nil)
			for verb, call := range calls {
				for _, tt := range shapes {
					t.Run(fmt.Sprintf("tenants decided=%v/%s/%s/%s", len(entities) == 3, stack, verb, tt.what), func(t *testing.T) {
						x := require.New(t)
						n.reset()
						want := call(none, tt.ref)
						unguarded := n.reset()
						d.Take()
						got := call(s, tt.ref)
						statements, checks := n.reset(), len(d.Take())
						t.Logf("statements: no Guard %q, Guard %q", unguarded, statements)
						x.Equal(codes.InvalidArgument, status.Code(want), "%v", want)
						sameAnswer(t, want, got)
						// A Patch and an Apply begin their transaction before they
						// read the reference, and roll it back when it names nothing
						// -- with a Guard and without. Nothing else: no query, no name
						// read.
						x.Equal(sameStatements(unguarded), sameStatements(statements))
						for _, v := range statements {
							x.True(strings.HasPrefix(v, "driver.Tx(") && strings.HasSuffix(v, "): started") ||
								strings.HasPrefix(v, "Tx(") && strings.HasSuffix(v, "): rollbacked"),
								"a reference that names nothing ran %q", v)
						}
						x.Zero(checks, "a reference that names nothing was asked about")
					})
				}
			}
		}
	}
}

// TestAReferenceThatNamesNothingLeavesATransactionUsable: inside a caller's
// transaction, a request refused for a reference that names nothing -- an
// edge's, a filter's, or the slug's tenant of the call's own row -- runs
// nothing in it, and the transaction goes on and commits, with a Guard as
// with none, on the sink alone and through the gate.
func TestAReferenceThatNamesNothingLeavesATransactionUsable(t *testing.T) {
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	robot := b.robotIn(t, ctx, "arm", cell.GetId())
	empty := func() *app.RobotRef {
		return app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: &app.TenantRef{}, Alias: z.Ptr("arm")}.Build()}.Build()
	}
	refused := map[string]func(s app.Server) error{
		"Holder.Patch robot": func(s app.Server) error {
			_, err := s.Holder().Patch(b.as(ctx), app.HolderPatchRequest_builder{Ref: app.HolderRef_builder{Id: b.Holder.Bytes()}.Build(), DateUpdatedForce: z.Ptr(true), Robot: empty()}.Build())
			return err
		},
		"Holder.Add robot": func(s app.Server) error {
			_, err := s.Holder().Add(b.as(ctx), app.HolderAddRequest_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Robot: empty()}.Build())
			return err
		},
		"Robot.Patch cell": func(s app.Server) error {
			_, err := s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: robot.Ref(), DateUpdatedForce: z.Ptr(true), Cell: &app.CellRef{}}.Build())
			return err
		},
		"Robot.AddMany cell": func(s app.Server) error {
			_, err := s.Robot().AddMany(b.as(ctx), app.RobotAddManyRequest_builder{Items: []*app.RobotAddRequest{
				app.RobotAddRequest_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Cell: &app.CellRef{}, Alias: "many"}.Build(),
			}}.Build())
			return err
		},
		"Robot.List tenant": func(s app.Server) error {
			_, err := s.Robot().List(b.as(ctx), app.RobotListRequest_builder{Filters: []*app.RobotFilter{app.RobotFilter_builder{Tenant: &app.TenantRef{}}.Build()}}.Build())
			return err
		},
		"Robot.Get": func(s app.Server) error {
			_, err := s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: empty()}.Build())
			return err
		},
		"Robot.Patch": func(s app.Server) error {
			_, err := s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: empty(), DateUpdatedForce: z.Ptr(true)}.Build())
			return err
		},
		"Robot.Apply": func(s app.Server) error {
			_, err := s.Robot().Apply(b.as(ctx), app.RobotApplyRequest_builder{Ref: empty(), Patch: patch.MustNewUntyped(patch.Target(patch.Name("keeper")).Assign(patch.Str("k")))}.Build())
			return err
		},
		"Robot.Erase": func(s app.Server) error {
			_, err := s.Robot().Erase(b.as(ctx), empty())
			return err
		},
	}
	stacks := map[string]func(*relation.Guard) app.Server{
		"gated": func(g *relation.Guard) app.Server { return walledWith(t, b, g) },
		"ungated": func(g *relation.Guard) app.Server {
			s, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()), bare.WithScope(pd.Wall()))
			require.NoError(t, err)
			if g == nil {
				return s
			}
			return s.WithRelations(g)
		},
	}
	for stack, made := range stacks {
		for _, guard := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/guard=%v", stack, guard), func(t *testing.T) {
				x := require.New(t)
				var g *relation.Guard
				if guard {
					g = relations(t, pdtest.NewEngine(t), relation.Options{Entities: []string{"app.Robot", "app.Cell", "app.Tenant"}})
				}
				drv, tx, err := dialect.BeginTx(ctx, b.Drv)
				x.NoError(err)
				defer tx.Rollback()
				in, err := enttx.Rebind(made(g), drv)
				x.NoError(err)

				answers := map[string]error{}
				for what, call := range refused {
					answers[what] = call(in)
				}
				// The transaction first, then the answers: on PostgreSQL a
				// statement that failed inside it -- a write refused by a
				// foreign key, as one sent on as None was -- aborts it, and
				// this is where that shows.
				keeper := fmt.Sprintf("%s-%v", stack, guard)
				_, err = in.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: robot.Ref(), DateUpdatedForce: z.Ptr(true), Keeper: z.Ptr(keeper)}.Build())
				x.NoError(err, "the transaction is not usable after the refusals")
				x.NoError(tx.Commit())
				x.Equal(keeper, b.Ent.Robot.GetX(ctx, uuid.UUID(robot.GetId())).Keeper)
				for what, err := range answers {
					x.Equal(codes.InvalidArgument, status.Code(err), "%s: %v", what, err)
				}
			})
		}
	}
}

// TestAWriteWhoseEdgeNamesNothingIsStillAskedOfTheEngine: an edge that names
// nothing is not resolved and not asked about as a row to read, but a write
// that sets it is still asked of the engine, in its own Check, with the edge
// as a Link to the zero identifier (see relation.Link). An adapter that
// decides the write by that edge -- the SpiceDB one refuses a parent it
// cannot name, zero or None -- refuses it before the server behind validates
// the request: on a sink with no gate in front an Add and a Patch are
// PermissionDenied in the write's words where no Guard answers
// InvalidArgument. Through the gate its read of the edge answers first,
// InvalidArgument, as with no Guard. Neither tells anything of any row.
func TestAWriteWhoseEdgeNamesNothingIsStillAskedOfTheEngine(t *testing.T) {
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	robot := b.robotIn(t, ctx, "arm", cell.GetId())
	// Refuses a write whose parent link names no row, as the SpiceDB adapter
	// does, and allows everything else.
	parentless := func() *pdtest.Engine {
		return pdtest.NewEngine(t).RefuseWith(func(_ relation.Query, v relation.Item) bool {
			for _, l := range v.Edges {
				if l.Object.IsZero() || l.Object == pdid.None(l.Object.Domain()) {
					return true
				}
			}
			return false
		})
	}
	calls := map[string]func(s app.Server) error{
		"Add": func(s app.Server) error {
			_, err := s.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Cell: &app.CellRef{}, Alias: "added"}.Build())
			return err
		},
		"Patch": func(s app.Server) error {
			_, err := s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: robot.Ref(), DateUpdatedForce: z.Ptr(true), Cell: &app.CellRef{}}.Build())
			return err
		},
	}
	ungated := func(g *relation.Guard) app.Server {
		s, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()), bare.WithScope(pd.Wall()))
		require.NoError(t, err)
		if g == nil {
			return s
		}
		return s.WithRelations(g)
	}
	for verb, call := range calls {
		t.Run(verb, func(t *testing.T) {
			x := require.New(t)
			want := call(ungated(nil))
			x.Equal(codes.InvalidArgument, status.Code(want), "%v", want)
			sameAnswer(t, want, call(walledWith(t, b, nil)))

			d := parentless()
			got := call(ungated(relations(t, d, relation.Options{})))
			x.Equal(codes.PermissionDenied, status.Code(got), "%v", got)
			x.False(relation.IsUnread(got), "refused as a read: %v", got)
			x.Len(d.Take(), 1, "the write's own Check, and nothing of the edge")

			d = parentless()
			sameAnswer(t, want, call(walledWith(t, b, relations(t, d, relation.Options{}))))
		})
	}
	x := require.New(t)
	x.Equal(cell.GetId(), b.Ent.Robot.GetX(ctx, uuid.UUID(robot.GetId())).CellId[:], "a robot was moved")
	x.Equal(1, b.Ent.Robot.Query().CountX(ctx), "a robot was added")
}

// TestARequestWithTwoFaultsMayBeAnsweredForTheOther: an Add that names its
// tenant by a name nobody has and also sets an edge that names nothing is
// answered, with no Guard, for the name: the server behind resolves it first,
// "Tenant not found". With a Guard deciding Tenant, even one that allows
// everything, the name is resolved in the sink and sent on as the tenant's
// pdid.None key, which the server behind takes without a lookup, so on a sink
// with no gate in front the edge is refused first, InvalidArgument. It is
// the caveat of which of two mistakes an Add is answered for; a name of a
// hidden row answers the same, so it tells nothing. Through the gate, whose
// read of the tenant answers first, both are the gate's NotFound.
func TestARequestWithTwoFaultsMayBeAnsweredForTheOther(t *testing.T) {
	b, ctx := build(t)
	add := func(s app.Server) error {
		_, err := s.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{Tenant: app.TenantRef_builder{Alias: z.Ptr("nobody-has-this")}.Build(), Cell: &app.CellRef{}, Alias: "added"}.Build())
		return err
	}
	ungated := func(g *relation.Guard) app.Server {
		s, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()), bare.WithScope(pd.Wall()))
		require.NoError(t, err)
		if g == nil {
			return s
		}
		return s.WithRelations(g)
	}
	everything := func() *relation.Guard {
		return relations(t, pdtest.NewEngine(t), relation.Options{Entities: []string{"app.Robot", "app.Cell", "app.Tenant"}})
	}

	t.Run("ungated", func(t *testing.T) {
		sameAnswer(t, status.Error(codes.NotFound, "Tenant not found"), add(ungated(nil)))
		sameAnswer(t, status.Error(codes.InvalidArgument, "key not set: Cell"), add(ungated(everything())))
	})
	t.Run("gated", func(t *testing.T) {
		want := add(walledWith(t, b, nil))
		require.Equal(t, codes.NotFound, status.Code(want), "%v", want)
		sameAnswer(t, want, add(walledWith(t, b, everything())))
	})
}

// TestARefusedItemOfAnAddManyIsNamedByItsIndex: the gate reads an edge's
// target through the sink's Get for every item of an AddMany, and an item
// whose target the caller may not read is refused as that Get refuses it --
// PermissionDenied, in the read's words -- named by its index as the add rule
// names an item it refuses. The prefix is the caller's own item, and the
// words after it are the fixed ones; relation.IsUnread, which matches the
// fixed answer exactly, does not match it.
func TestARefusedItemOfAnAddManyIsNamedByItsIndex(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	open := b.cellIn(t, ctx, b.Tenant, "open", nil)
	shut := b.cellIn(t, ctx, b.Tenant, "shut", nil)
	d := pdtest.NewEngine(t)
	d.Refuse(pdid.Id(shut.GetId()))
	s := guarded(t, b, d, relation.Options{})
	item := func(cell *app.Cell, alias string) *app.RobotAddRequest {
		return app.RobotAddRequest_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Cell: app.CellRef_builder{Id: cell.GetId()}.Build(), Alias: alias}.Build()
	}
	_, err := s.Robot().AddMany(b.as(ctx), app.RobotAddManyRequest_builder{Items: []*app.RobotAddRequest{item(open, "a"), item(shut, "b")}}.Build())
	x.Equal(codes.PermissionDenied, status.Code(err), "%v", err)
	x.Equal("items[1]: "+refusedRead, status.Convert(err).Message())
	x.False(relation.IsUnread(err))
	x.Zero(b.Ent.Robot.Query().CountX(ctx), "an item of a refused AddMany was written")
}
