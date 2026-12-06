package cmd_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/lesomnus/z"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/relation"
	"github.com/lesomnus/payday/resource"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/server/bare"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// The Go examples docs/guide/relationships.md gives, run: a set at field 3
// whose members an engine answers, a projector that asks the engine about
// each event a subscriber would be sent, and the adapter a relation.Guard asks
// about reads and writes. What is under test is where each
// answer lands and that it only narrows -- the engine itself is a map.

// engine is a relationship engine as far as these examples ask one: tuples
// `object#relation@subject` and the two questions every such engine answers --
// which objects of a kind a subject has a relation on (SpiceDB's
// LookupResources, OpenFGA's ListObjects), and whether it has one on this
// object (Check). Nothing in it follows one relation to another; that is the
// engine's own schema, and no part of what payday does with the answer.
type engine struct {
	mu     sync.Mutex
	tuples map[[3]string]bool
	asked  int
}

func newEngine() *engine { return &engine{tuples: map[[3]string]bool{}} }

func (e *engine) grant(object, relation, subject string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.tuples[[3]string{object, relation, subject}] = true
}

func (e *engine) Lookup(_ context.Context, kind, relation, subject string) ([]string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.asked++

	var ids []string
	for t := range e.tuples {
		k, id, _ := strings.Cut(t[0], ":")
		if k == kind && t[1] == relation && t[2] == subject {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func (e *engine) Check(_ context.Context, object, relation, subject string) (bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.asked++

	return e.tuples[[3]string{object, relation, subject}], nil
}

func (e *engine) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.asked
}

// named is how a row or a caller is written to the engine: the name the schema
// registered for its domain, and the identifier. Both come off the identifier
// itself, so nothing has to look the row up to say what it is.
func named(id pdid.Id) string { return id.Domain().String() + ":" + id.String() }

// remembered is where one call keeps what the engine said about its parties.
//
// A `bare.Scope` method is asked once per query, and one call is several
// queries: a Get that selects its cell asks for the Robot predicate and the
// Cell predicate, and `pd.Grouped` asks `of` for both. Without this, every one
// of them is a round trip to the engine. It is keyed by actor and not one
// answer for the call because `frame.NarrowSet` asks `of` once for the person
// and once for the device on a represented call, with the same context
// underneath -- one slot would answer the device with the person's cells.
type remembered struct {
	mu sync.Mutex
	by map[pdid.Id][]uuid.UUID
}

type rememberedKey struct{}

// remember is what an app's unary interceptor does to each call's context. A
// stream gets none: what it reads is read over its whole life, and an answer
// kept that long is a membership nobody can take away.
func remember(ctx context.Context) context.Context {
	return context.WithValue(ctx, rememberedKey{}, &remembered{by: map[pdid.Id][]uuid.UUID{}})
}

// cellsOf is the guide's `frame.Sets`: the Cells the actor may view, as the
// engine lists them.
func cellsOf(e *engine) pd.Sets {
	return func(ctx context.Context) ([]uuid.UUID, bool, error) {
		actor := frame.Must(ctx).Actor
		if actor.IsZero() {
			// A configured principal with no row has nothing the engine could
			// hold a tuple about; asking about the nil identifier would be
			// asking about a subject anybody without a row shares.
			return nil, false, nil
		}

		m, _ := ctx.Value(rememberedKey{}).(*remembered)
		if m != nil {
			// Held across the lookup, so a second query of the same call waits
			// for the first answer rather than asking again beside it.
			m.mu.Lock()
			defer m.mu.Unlock()
			if vs, ok := m.by[actor]; ok {
				return vs, false, nil
			}
		}

		ids, err := e.Lookup(ctx, "cell", "view", named(actor))
		if err != nil {
			// Never an empty list: that would be "no cells", which reads as
			// success. The call has to fail where the engine could not answer.
			return nil, false, status.Error(codes.Unavailable, "relationships are unavailable")
		}
		vs := make([]uuid.UUID, 0, len(ids))
		for _, s := range ids {
			id, err := pdid.Parse(s)
			if err != nil {
				return nil, false, status.Error(codes.Internal, "the engine named a cell that is not an identifier")
			}
			vs = append(vs, id.Uuid())
		}
		if m != nil {
			m.by[actor] = vs
		}
		return vs, false, nil
	}
}

// A Robot is read only in a Cell the engine says the caller may view, by Get
// and by List alike, and a tuple naming a Cell in another tenant opens nothing:
// the set goes beside the wall, and both are asked.
func TestRelationshipsGuideSetsHideARowOutsideTheEnginesCells(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	cell := func(tenant []byte, alias string) pdid.Id {
		v, err := b.Ungated.Cell().Add(ctx, app.CellAddRequest_builder{
			Tenant: app.TenantRef_builder{Id: tenant}.Build(),
			Alias:  alias,
		}.Build())
		x.NoError(err)
		return mustId(x, v.GetId())
	}
	robot := func(tenant []byte, in pdid.Id, alias string) *app.Robot {
		v, err := b.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{
			Tenant: app.TenantRef_builder{Id: tenant}.Build(),
			Cell:   app.CellRef_builder{Id: in.Bytes()}.Build(),
			Alias:  alias,
		}.Build())
		x.NoError(err)
		return v
	}

	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	x.NoError(err)

	north, south, far := cell(b.Tenant.Bytes(), "north"), cell(b.Tenant.Bytes(), "south"), cell(other.GetId(), "far")
	inNorth := robot(b.Tenant.Bytes(), north, "in-north")
	inSouth := robot(b.Tenant.Bytes(), south, "in-south")
	inFar := robot(other.GetId(), far, "in-far")

	e := newEngine()
	e.grant(named(north), "view", named(b.Holder))
	e.grant(named(far), "view", named(b.Holder))

	sink, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()), bare.WithScope(bare.Scopes{pd.Wall(), pd.Grouped(cellsOf(e))}))
	x.NoError(err)
	served, err := app.Build(sink, pd.GateBuild())
	x.NoError(err)

	as := b.as(remember(ctx))
	get := func(v *app.Robot) error {
		_, err := served.Robot().Get(as, app.RobotGetRequest_builder{Ref: v.Ref()}.Build())
		return err
	}
	x.NoError(get(inNorth))
	x.Equal(codes.NotFound, status.Code(get(inSouth)), "a cell the engine did not list")
	x.Equal(codes.NotFound, status.Code(get(inFar)), "a cell the engine listed, in a tenant the wall keeps out")

	vs, err := served.Robot().List(as, app.RobotListRequest_builder{}.Build())
	x.NoError(err)
	aliases := []string{}
	for _, v := range vs.GetItems() {
		aliases = append(aliases, v.GetAlias())
	}
	x.Equal([]string{"in-north"}, aliases)

	// One call, two predicates that ask `of`: the Robot's and the selected
	// Cell's. Remembered, the engine hears of it once; not, once per query.
	selected := app.RobotGetRequest_builder{Ref: inNorth.Ref(), Select: app.RobotSelect_builder{Cell: app.CellSelect_builder{Alias: z.Ptr(true)}.Build()}.Build()}.Build()

	before := e.count()
	v, err := served.Robot().Get(b.as(remember(ctx)), selected)
	x.NoError(err)
	x.Equal("north", v.GetCell().GetAlias())
	x.Equal(1, e.count()-before)

	before = e.count()
	_, err = served.Robot().Get(b.as(ctx), selected)
	x.NoError(err)
	x.Greater(e.count()-before, 1, "without the call's memory each query asks again, which is why it is there")
}

// viewable is the guide's `resource.Project`: what the generated projector
// lets through, and then only a Robot every party of the subscriber may view.
//
// The generated projector goes first so that the wall and the scope answer
// before the engine is asked: a row they hide costs no round trip, and nothing
// the engine says can bring it back.
func viewable(e *engine, next resource.Project) resource.Project {
	return func(ctx context.Context, m proto.Message) (proto.Message, error) {
		v, err := next(ctx, m)
		if v == nil || err != nil {
			return v, err
		}
		r, ok := v.(*app.Robot)
		if !ok {
			return v, nil
		}
		id, err := pdid.From(r.GetId())
		if err != nil {
			return nil, err
		}

		// The parties the gate asks: the person, and the device or agent they
		// came through unless it acts by a delegation, which is the person's
		// authority alone (docs/guide/representing.md). The generated
		// projector already did this for the wall; this check is the app's,
		// so the app does it again.
		f := frame.Must(ctx)
		parties := []pdid.Id{f.Actor}
		if f.Caller != nil && !f.Delegated {
			parties = append(parties, f.Caller.Actor)
		}
		for _, p := range parties {
			ok, err := e.Check(ctx, named(id), "view", named(p))
			if err != nil {
				// Ends the subscription, Unavailable: subscribe again. Nil
				// here would be "may not view", and an engine that is down
				// would quietly empty every stream instead of ending them.
				return nil, status.Error(codes.Unavailable, "relationships are unavailable")
			}
			if !ok {
				return nil, nil
			}
		}
		return v, nil
	}
}

// subscribed is the stream of a ResourceService.Watch as the server is handed
// it once gRPC has dispatched it and authentication has run: the subscriber's
// frame is already on its context.
type subscribed struct {
	grpc.ServerStream
	ctx   context.Context
	ready chan struct{}
	sent  chan *pdpb.WatchEvent
}

func (s *subscribed) Context() context.Context      { return s.ctx }
func (s *subscribed) SendHeader(metadata.MD) error  { close(s.ready); return nil }
func (s *subscribed) Send(v *pdpb.WatchEvent) error { s.sent <- v; return nil }

// The event of a Robot the engine says the subscriber may not view is not
// sent; the one of a Robot it may is. Represented, both parties are asked
// unless the caller is delegated.
func TestRelationshipsGuideProjectorHidesAnEventTheEngineDenies(t *testing.T) {
	for _, tc := range []struct {
		name string
		// whether the person came through the station, and by a delegation
		represented, delegated bool
		// who may view which Robot, by alias: "holder" and "station"
		grants map[string][]string
	}{
		{
			name:   "direct",
			grants: map[string][]string{"shown": {"holder"}},
		},
		{
			// The person may view both; the station only one. The other is
			// hidden for the station's sake.
			name:        "represented",
			represented: true,
			grants:      map[string][]string{"shown": {"holder", "station"}, "hidden": {"holder"}},
		},
		{
			// The station may view nothing, and is not asked.
			name:        "delegated",
			represented: true,
			delegated:   true,
			grants:      map[string][]string{"shown": {"holder"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)
			b, ctx := build(t)

			v, err := b.Ungated.Holder().Add(ctx, app.HolderAddRequest_builder{
				Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
				Alias:  "station",
			}.Build())
			x.NoError(err)
			station := mustId(x, v.GetId())

			// Written before anybody subscribes, so neither Add is an event
			// the stream could be sent.
			robots := map[string]*app.Robot{}
			for _, alias := range []string{"hidden", "shown"} {
				r, err := b.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{
					Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
					Alias:  alias,
				}.Build())
				x.NoError(err)
				robots[alias] = r
			}

			e := newEngine()
			subjects := map[string]pdid.Id{"holder": b.Holder, "station": station}
			for alias, who := range tc.grants {
				for _, w := range who {
					e.grant(named(mustId(x, robots[alias].GetId())), "view", named(subjects[w]))
				}
			}

			walled, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()), bare.WithScope(pd.Wall()))
			x.NoError(err)
			project := viewable(e, walled.ResourceProjector(cmd0.Server.Guard(b.Policy)))
			resources, err := pd.Resources(b.Watch, project)
			x.NoError(err)

			f := frame.New(b.Holder, b.Tenant, frame.Whole()).WithScope(frame.Only(b.Tenant))
			if tc.represented {
				f.Caller, f.Delegated = &frame.Principal{Actor: station, Tenant: b.Tenant}, tc.delegated
			}
			if tc.delegated {
				// What the verifier says the delegation covers: a Robot's
				// row is a read of its Get (docs/guide/representing.md).
				f.Covers = func(m string) bool { return m == app.RobotService_Get_FullMethodName }
			}
			sctx, cancel := context.WithCancel(frame.Into(ctx, f))
			defer cancel()
			s := &subscribed{ctx: sctx, ready: make(chan struct{}), sent: make(chan *pdpb.WatchEvent, 16)}
			done := make(chan error, 1)
			go func() { done <- resources.Watch(pdpb.WatchRequest_builder{}.Build(), s) }()
			select {
			case <-s.ready:
			case err := <-done:
				t.Fatalf("watch ended before it was subscribed: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("watch was not subscribed")
			}

			// The hidden one first: had it been sent, it would be the first
			// Robot the stream says anything about.
			for _, alias := range []string{"hidden", "shown"} {
				r := robots[alias]
				x.NoError(b.Watch.Transaction(ctx, "/guide/Rename", func(ctx context.Context) error {
					_, err := b.Ungated.Robot().Patch(ctx, app.RobotPatchRequest_builder{
						Ref:         r.Ref(),
						Alias:       z.Ptr(alias + "-renamed"),
						DateUpdated: r.GetDateUpdated(),
					}.Build())
					return err
				}))
			}

			for {
				select {
				case event := <-s.sent:
					got := &app.Robot{}
					if !event.HasValue() || event.GetValue().UnmarshalTo(got) != nil {
						continue
					}
					x.Equal("shown-renamed", got.GetAlias())
					return
				case err := <-done:
					t.Fatalf("watch ended: %v", err)
				case <-time.After(5 * time.Second):
					t.Fatal("the event the engine allows was not sent")
				}
			}
		})
	}
}

// adapter is the guide's adapter: each item a call asks, put to the engine
// for every party of the call -- a read as `view`, a Patch or an Erase as
// `edit` and the parents a move puts the row under, an Add as its parents
// alone, since there is nothing yet to hold a tuple about it.
type adapter struct{ e *engine }

func (r adapter) Check(ctx context.Context, q relation.Query) ([]bool, error) {
	parties := []pdid.Id{q.Frame.Actor}
	if q.Frame.Caller != nil && !q.Frame.Delegated {
		parties = append(parties, q.Frame.Caller.Actor)
	}
	out := make([]bool, len(q.Items))
	for i, v := range q.Items {
		out[i] = true
		for _, p := range parties {
			if p.IsZero() {
				// No row, so nothing the engine could hold a tuple about.
				out[i] = false
				break
			}
			ok, err := r.allows(ctx, v, named(p))
			if err != nil {
				// Any error is "could not say": the Guard fails the call.
				return nil, err
			}
			out[i] = out[i] && ok
		}
	}
	return out, nil
}

// parents is which edge of a row is the parent it is put under, and the
// relation on that parent that lets a subject put one there.
var parents = map[string]string{"cell": "add_robot"}

func (r adapter) allows(ctx context.Context, v relation.Item, subject string) (bool, error) {
	switch v.Action {
	case relation.Read:
		return r.e.Check(ctx, named(v.Object), "view", subject)
	case relation.Patch, relation.Erase:
		if ok, err := r.e.Check(ctx, named(v.Object), "edit", subject); !ok || err != nil {
			return false, err
		}
		return r.under(ctx, v, subject, false)
	case relation.Add:
		return r.under(ctx, v, subject, true)
	}
	// An action this adapter does not know: never yes.
	return false, nil
}

func (r adapter) under(ctx context.Context, v relation.Item, subject string, required bool) (bool, error) {
	put := false
	for _, l := range v.Edges {
		rel, ok := parents[l.Field]
		if !ok {
			continue
		}
		if l.Object == pdid.Nil || l.Object == pdid.None(l.Object.Domain()) {
			// Named by something nothing resolved, or by a name of no row
			// the caller can see: not a parent it may put anything under.
			return false, nil
		}
		if ok, err := r.e.Check(ctx, named(l.Object), rel, subject); !ok || err != nil {
			return false, err
		}
		put = true
	}
	// A row added under no parent is a case this adapter decides: here, no.
	// `cell` is optional, and falling through to yes would let anybody add
	// one.
	return put || !required, nil
}

// TestRelationshipsGuideAdapterDecidesWritesByTheirParents: the guide's
// adapter, installed with pd.NewRelations on the walled sink. A row the
// caller may view and not edit is PermissionDenied to a Patch, as a write; one
// it may not view is PermissionDenied to it as a read, whatever the engine
// says of edit; an Add is decided by the cell it is put in, and refused under
// none.
func TestRelationshipsGuideAdapterDecidesWritesByTheirParents(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	open := b.cellIn(t, ctx, b.Tenant, "open", nil)
	shut := b.cellIn(t, ctx, b.Tenant, "shut", nil)
	seen := b.robotIn(t, ctx, "seen", open.GetId())
	unseen := b.robotIn(t, ctx, "unseen", open.GetId())
	e := newEngine()
	me := named(b.Holder)
	e.grant(named(pdid.Id(seen.GetId())), "view", me)
	e.grant(named(pdid.Id(unseen.GetId())), "edit", me)
	e.grant(named(pdid.Id(open.GetId())), "add_robot", me)
	s := guarded(t, b, adapter{e}, relation.Options{Entities: []string{"app.Robot"}})
	patch := func(v *app.Robot) error {
		_, err := s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: v.Ref(), DateUpdatedForce: z.Ptr(true), Keeper: z.Ptr("k")}.Build())
		return err
	}
	add := func(cell *app.Cell) error {
		req := app.RobotAddRequest_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()}.Build()
		if cell != nil {
			req.SetCell(app.CellRef_builder{Id: cell.GetId()}.Build())
		}
		_, err := s.Robot().Add(b.as(ctx), req)
		return err
	}

	x.Equal(codes.PermissionDenied, status.Code(patch(seen)))
	x.Equal("relations: this caller may not make this write", status.Convert(patch(seen)).Message())
	x.Equal(codes.PermissionDenied, status.Code(patch(unseen)), "a write needs a read")
	x.Equal("relations: this caller may not read this", status.Convert(patch(unseen)).Message(), "a write needs a read")
	e.grant(named(pdid.Id(seen.GetId())), "edit", me)
	x.NoError(patch(seen))

	x.NoError(add(open))
	x.Equal(codes.PermissionDenied, status.Code(add(shut)))
	x.Equal(codes.PermissionDenied, status.Code(add(nil)), "an Add under no parent")
}
