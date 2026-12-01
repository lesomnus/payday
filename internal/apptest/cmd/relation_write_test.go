package cmd_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/lesomnus/z"
	"github.com/protobuf-orm/ent/dialect"
	"github.com/protobuf-orm/protoc-gen-orm-ent/runtime/enttx"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/lesomnus/payday/audit"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/relation"
	"github.com/lesomnus/protobuf-patch/patch"

	app "github.com/lesomnus/payday/internal/apptest"
	entrobot "github.com/lesomnus/payday/internal/apptest/internal/ent/robot"
	"github.com/lesomnus/payday/internal/apptest/server/bare"
	"github.com/lesomnus/payday/internal/apptest/server/core"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// The write half of asking a relationship engine (payday#340): the Check a
// Patch, an Apply or an Erase makes of the row it names, before any query,
// carries the write beside the read; an Add and an AddMany are asked with
// the edges the new rows are put under. What is under test is the rule the
// read half is held to, kept with the write in it -- a row the caller may not
// read is refused as a read, PermissionDenied before anything of it is
// looked for, in one answer and at one cost whether or not it is there --
// and that a write the engine refuses of a row the caller may read is
// PermissionDenied, in other words, before anything is written.

// refusedWrite is the words a refused write is answered with.
const refusedWrite = "relations: this caller may not make this write"

// judging is an engine that refuses the reads of `reads` and, of every other
// action, the objects in `writes` -- or every one, when `every` is set.
func judging(d *pdtest.Engine, reads, writes []pdid.Id, every bool) {
	r, w := map[pdid.Id]bool{}, map[pdid.Id]bool{}
	for _, v := range reads {
		r[v] = true
	}
	for _, v := range writes {
		w[v] = true
	}
	d.RefuseWith(func(_ relation.Query, v relation.Item) bool {
		if v.Action == relation.Read {
			return r[v.Object]
		}
		return every || w[v.Object]
	})
}

// tallying is a recorder that counts what it is told, and tells `next`: the
// trail and what a Watch is published, which is every write that recorded.
type tallying struct {
	n    *atomic.Int64
	next bare.Recorder
}

func (c tallying) Record(ctx context.Context, s bare.Server, ch bare.Change) error {
	c.n.Add(1)
	return c.next.Record(ctx, s, ch)
}

// recorded is the walled stack with `g` installed, and how many writes it
// recorded.
func recorded(t *testing.T, b *built, g *relation.Guard) (app.Server, *atomic.Int64) {
	t.Helper()
	n := &atomic.Int64{}
	return walledRecording(t, b, g, tallying{n, bare.Recorders{pd.Recorder(audit.Contents{}), pd.WatchRecorder(b.Watch)}}), n
}

// writes are the three writes of a row that exists, each writing `keeper`.
func writes(b *built, ctx context.Context) map[string]func(s app.Server, ref *app.RobotRef) (proto.Message, error) {
	return map[string]func(s app.Server, ref *app.RobotRef) (proto.Message, error){
		"Patch": func(s app.Server, ref *app.RobotRef) (proto.Message, error) {
			return s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: ref, DateUpdatedForce: new(true), Keeper: z.Ptr("written")}.Build())
		},
		"Apply": func(s app.Server, ref *app.RobotRef) (proto.Message, error) {
			return s.Robot().Apply(b.as(ctx), app.RobotApplyRequest_builder{Ref: ref, Patch: patch.MustNewUntyped(patch.Target(patch.Name("keeper")).Assign(patch.Str("written")))}.Build())
		},
		"Erase": func(s app.Server, ref *app.RobotRef) (proto.Message, error) {
			return s.Robot().Erase(b.as(ctx), ref)
		},
	}
}

// actionOf is the action each write is asked about as.
var actionOf = map[string]relation.Action{"Patch": relation.Patch, "Apply": relation.Patch, "Erase": relation.Erase}

// unwritten fails unless the row of `id` is as it was made: not written, not
// erased.
func (b *built) unwritten(t *testing.T, ctx context.Context, id []byte) {
	t.Helper()
	got := b.Ent.Robot.GetX(ctx, uuid.UUID(id))
	require.Empty(t, got.Keeper, "a write was made")
	require.Nil(t, got.DateErased, "an erase was made")
}

func slugIn(tenant []byte, alias string) *app.RobotRef {
	return app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: app.TenantRef_builder{Id: tenant}.Build(), Alias: z.Ptr(alias)}.Build()}.Build()
}

// TestAWriteNeedsARead: a Patch, an Apply and an Erase of a row the caller may
// not read is refused as a read, whatever the engine says of the write: a
// refused read wins, in the read's words and never the write's. By key -- a
// row that is there, one behind the wall, one erased and one never made, the
// engine saying the same of each -- that is one answer and one Check; by a
// name, a refused row's is refused, and a walled row's, no row's and that of
// a row with no identifier -- never put to the engine -- answer as a name
// nobody has does with no Guard, all four on one Check. With the engine failing or out of slots every one
// answers alike. Nothing is written.
func TestAWriteNeedsARead(t *testing.T) {
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	target := b.robotIn(t, ctx, "refused-row", cell.GetId())
	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	require.NoError(t, err)
	walled := b.sow(ctx, require.New(t), pdid.Id(other.GetId()), 1, "theirs-")[0]
	erased := b.robotIn(t, ctx, "erased-row", cell.GetId())
	_, err = b.Ungated.Robot().Erase(ctx, erased.Ref())
	require.NoError(t, err)
	plain, err := bare.NewServer(b.Ent)
	require.NoError(t, err)
	k := uuid.New()
	unnamed, err := plain.Robot().Add(ctx, app.RobotAddRequest_builder{Id: k[:], Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "unnamed-row"}.Build())
	require.NoError(t, err)

	absent := absentRef()
	keys := []*app.RobotRef{target.Ref(), walled.Ref(), erased.Ref(), absent}
	names := []*app.RobotRef{slugIn(b.Tenant.Bytes(), "refused-row"), slugIn(other.GetId(), walled.GetAlias()), slugIn(b.Tenant.Bytes(), "nobody"), slugIn(b.Tenant.Bytes(), "unnamed-row")}
	answer := func(v proto.Message, err error) []byte {
		if err != nil {
			return []byte(status.Convert(err).String())
		}
		return bytesOf(t, v)
	}
	none := walledWith(t, b, nil)
	refusal := status.New(codes.PermissionDenied, refusedRead).String()

	release := make(chan struct{})
	defer close(release)
	for _, engine := range []string{"answering", "failing", "out of slots"} {
		for _, writing := range []string{"every write refused", "every write allowed"} {
			d := pdtest.NewEngine(t)
			// The same answer of every key: what differs between them is only
			// whether a row has it, and where.
			judging(d, []pdid.Id{pdid.Id(target.GetId()), pdid.Id(walled.GetId()), pdid.Id(erased.GetId()), pdid.Id(absent.GetId())}, nil, writing == "every write refused")
			o := relation.Options{}
			s := guarded(t, b, d, o)
			switch engine {
			case "failing":
				d.Fail(errors.New("down"))
			case "out of slots":
				// One call holds the only slot, and every other is refused.
				o.Limit, o.Timeout = 1, time.Minute
				held := make(chan struct{})
				d.Before(func(context.Context) error { close(held); <-release; return nil })
				s = guarded(t, b, d, o)
				go func() { _, _ = s.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: target.Ref()}.Build()) }()
				<-held
				d.Take()
			}
			for verb, call := range writes(b, ctx) {
				for by, refs := range map[string][]*app.RobotRef{"by key": keys, "by name": names} {
					t.Run(engine+"/"+writing+"/"+verb+"/"+by, func(t *testing.T) {
						x := require.New(t)
						answers, checks := []string{}, []int{}
						for _, ref := range refs {
							answers = append(answers, string(answer(call(s, ref))))
							checks = append(checks, len(d.Take()))
						}
						// Out of slots the Checker is never called, so a count
						// there would compare nothing.
						if engine != "out of slots" {
							for i := range checks[1:] {
								x.Equal(checks[0], checks[i+1], "%d cost otherwise", i+1)
							}
						}
						x.NotContains(answers, status.New(codes.PermissionDenied, refusedWrite).String(), "a refused read was answered as a refused write")
						switch {
						case engine == "failing":
							x.Equal([]string{answers[0], answers[0], answers[0], answers[0]}, answers)
							x.Contains(answers[0], "Unavailable")
						case engine == "out of slots":
							x.Equal([]string{answers[0], answers[0], answers[0], answers[0]}, answers)
							x.Contains(answers[0], "ResourceExhausted")
						case by == "by key":
							x.Equal(1, checks[0], "a write is not one Check")
							x.Equal([]string{refusal, refusal, refusal, refusal}, answers)
						default:
							x.Equal(1, checks[0], "a write is not one Check")
							x.Equal(refusal, answers[0], "a refused row's name")
							x.Equal(answers[1], answers[2], "a walled row's name and a name nobody has")
							x.Equal(answers[3], answers[2], "a name of a row with no identifier and a name nobody has")
							// What a name nobody has answers with no Guard.
							x.Equal(string(answer(call(none, refs[2]))), answers[2])
						}
					})
				}
			}
		}
	}
	b.unwritten(t, ctx, target.GetId())
	b.unwritten(t, ctx, walled.GetId())
	b.unwritten(t, ctx, unnamed.GetId())
	require.Empty(t, b.Ent.Robot.GetX(ctx, uuid.UUID(erased.GetId())).Keeper)
}

// TestAWriteTheCallerMayReadAndNotMakeIsPermissionDenied: the read allowed
// and the write refused, in the one Check the call makes, is PermissionDenied
// in one fixed message, before anything is written: the row is as it was,
// the trail holds nothing of it and nothing is published. By key and by name.
// Both allowed, the write is made, on the same one Check.
func TestAWriteTheCallerMayReadAndNotMakeIsPermissionDenied(t *testing.T) {
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	target := b.robotIn(t, ctx, "target", cell.GetId())
	id := pdid.Id(target.GetId())

	for verb, call := range writes(b, ctx) {
		for by, ref := range map[string]*app.RobotRef{"by key": target.Ref(), "by name": slugIn(b.Tenant.Bytes(), "target")} {
			t.Run(verb+"/"+by, func(t *testing.T) {
				x := require.New(t)
				d := pdtest.NewEngine(t)
				judging(d, nil, []pdid.Id{id}, false)
				s, n := recorded(t, b, relations(t, d, relation.Options{}))
				trail := b.Ent.Audit.Query().CountX(ctx)

				_, err := call(s, ref)
				x.Equal(codes.PermissionDenied, status.Code(err), "%v", err)
				x.Equal(refusedWrite, status.Convert(err).Message())
				b.unwritten(t, ctx, target.GetId())
				x.Zero(n.Load(), "a refused write was recorded")
				x.Equal(trail, b.Ent.Audit.Query().CountX(ctx), "a refused write is on the trail")

				qs := d.Take()
				x.Len(qs, 1, "a write is one Check")
				x.Equal("/app.RobotService/"+verb, qs[0].By)
				x.Equal(qs[0].By, qs[0].Method, "called in process, the outer method is the operation")
				x.Len(qs[0].Items, 2)
				x.Equal(relation.Item{Action: relation.Read, Entity: "app.Robot", Type: "robot", Object: id}, qs[0].Items[0])
				x.Equal(relation.Item{Action: actionOf[verb], Entity: "app.Robot", Type: "robot", Object: id}, qs[0].Items[1])
			})
		}
	}

	// A name of no row the caller may read is sent on as pdid.None, and what
	// the engine says of None's write is not used: never PermissionDenied.
	t.Run("by a name of no row", func(t *testing.T) {
		for verb, call := range writes(b, ctx) {
			x := require.New(t)
			d := pdtest.NewEngine(t)
			judging(d, nil, nil, true)
			s := guarded(t, b, d, relation.Options{})
			_, err := call(s, slugIn(b.Tenant.Bytes(), "nobody"))
			x.NotEqual(codes.PermissionDenied, status.Code(err), "%s: %v", verb, err)
			qs := d.Take()
			x.Len(qs, 1)
			x.Equal(pdid.None(pd.RobotDomain), qs[0].Items[1].Object, "the write of None was not asked, so this proved nothing")
		}
	})

	// Allowed both: the write is made, on one Check of the same two items.
	for _, verb := range []string{"Patch", "Apply", "Erase"} {
		t.Run(verb+" allowed", func(t *testing.T) {
			x := require.New(t)
			d := pdtest.NewEngine(t)
			s, n := recorded(t, b, relations(t, d, relation.Options{}))
			v := b.robotIn(t, ctx, "allowed-"+strings.ToLower(verb), cell.GetId())
			_, err := writes(b, ctx)[verb](s, v.Ref())
			x.NoError(err)
			x.NotZero(n.Load())
			qs := d.Take()
			x.Len(qs, 1)
			x.Len(qs[0].Items, 2)
			got := b.Ent.Robot.GetX(ctx, uuid.UUID(v.GetId()))
			if verb == "Erase" {
				x.NotNil(got.DateErased)
			} else {
				x.Equal("written", got.Keeper)
			}
		})
	}
}

// edgeOf is the edge `field` of `v`, and false when it does not set one.
func edgeOf(v relation.Item, field string) (relation.Link, bool) {
	for _, l := range v.Edges {
		if l.Field == field {
			return l, true
		}
	}
	return relation.Link{}, false
}

// writesOf is every query `by` asked that asks about a write: not the
// reads of the names its request carries, nor the gate's of an edge's
// target, which are each a Check of their own.
func writesOf(qs []relation.Query, by string) []relation.Query {
	out := []relation.Query{}
	for _, q := range qs {
		if q.By != by {
			continue
		}
		for _, v := range q.Items {
			if v.Action != relation.Read {
				out = append(out, q)
				break
			}
		}
	}
	return out
}

// TestAnAddIsAskedWithTheEdgesItSets: an Add is one item, `{Add, entity,
// object}`, the object pdid.None when the server mints the key and the key
// when the caller supplies one, with every edge its request sets -- named by
// key, or by a name resolved to the key it named, and the zero identifier for
// a name of an entity the Guard does not ask about. Refused, it is
// PermissionDenied and no row is written; an AddMany is asked about every
// item in one Check and refused naming the first item refused, with nothing
// written.
func TestAnAddIsAskedWithTheEdgesItSets(t *testing.T) {
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	walledOff := b.cellIn(t, ctx, b.Tenant, "walled-off", nil)
	thing, err := b.Ungated.Thing().Add(ctx, app.ThingAddRequest_builder{Alias: "widget"}.Build())
	require.NoError(t, err)
	all := relation.Options{Entities: []string{"app.Robot", "app.Cell", "app.Tenant", "shared.Thing", "app.Reading"}}
	robot := func(alias string, cell *app.Cell, tenant *app.TenantRef) *app.RobotAddRequest {
		return app.RobotAddRequest_builder{
			Tenant: tenant,
			Cell:   app.CellRef_builder{Id: cell.GetId()}.Build(),
			Thing:  app.ThingRef_builder{Id: thing.GetId()}.Build(),
			Alias:  alias,
		}.Build()
	}
	byAlias := func() *app.TenantRef { return app.TenantRef_builder{Alias: z.Ptr("acme")}.Build() }
	byKey := func() *app.TenantRef { return app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build() }
	typed := func(entity string) string {
		v, ok := pd.RelationNames.Type(entity)
		require.True(t, ok)
		return v
	}

	t.Run("by name and by key", func(t *testing.T) {
		x := require.New(t)
		d := pdtest.NewEngine(t)
		s := guarded(t, b, d, all)
		_, err := s.Robot().Add(b.as(ctx), robot("made", cell, byAlias()))
		x.NoError(err)

		qs := writesOf(d.Take(), app.RobotService_Add_FullMethodName)
		x.Len(qs, 1, "an Add is one Check")
		x.Len(qs[0].Items, 1)
		v := qs[0].Items[0]
		x.Equal(relation.Add, v.Action)
		x.Equal("app.Robot", v.Entity)
		x.Equal(pdid.None(pd.RobotDomain), v.Object, "a row the server mints the key of is asked about as None")
		x.Nil(v.Cleared, "an Add clears nothing")
		for field, want := range map[string]relation.Link{
			"tenant": {Field: "tenant", Entity: "app.Tenant", Type: typed("app.Tenant"), Object: b.Tenant},
			"cell":   {Field: "cell", Entity: "app.Cell", Type: typed("app.Cell"), Object: pdid.Id(cell.GetId())},
			"thing":  {Field: "thing", Entity: "shared.Thing", Type: typed("shared.Thing"), Object: pdid.Id(thing.GetId())},
		} {
			got, ok := edgeOf(v, field)
			x.True(ok, "%s is not carried", field)
			x.Equal(want, got)
		}
	})

	t.Run("a key the caller supplies", func(t *testing.T) {
		x := require.New(t)
		d := pdtest.NewEngine(t)
		s := guarded(t, b, d, all)
		k := pdid.New(pd.RobotDomain)
		req := robot("supplied", cell, byKey())
		req.SetId(k.Bytes())
		got, err := s.Robot().Add(b.as(ctx), req)
		x.NoError(err)
		x.Equal(k.Bytes(), got.GetId())
		qs := writesOf(d.Take(), app.RobotService_Add_FullMethodName)
		x.Len(qs, 1)
		x.Equal(k, qs[0].Items[0].Object)
	})

	t.Run("a name of an entity not asked about is not resolved", func(t *testing.T) {
		x := require.New(t)
		d := pdtest.NewEngine(t)
		s := guarded(t, b, d, relation.Options{Entities: []string{"app.Robot", "app.Cell"}})
		_, err := s.Robot().Add(b.as(ctx), robot("unresolved", cell, byAlias()))
		x.NoError(err)
		qs := writesOf(d.Take(), app.RobotService_Add_FullMethodName)
		x.Len(qs, 1)
		got, ok := edgeOf(qs[0].Items[0], "tenant")
		x.True(ok)
		x.Equal(pdid.Nil, got.Object, "a name nothing resolved is carried as a key")
	})

	t.Run("a robot named by its slug", func(t *testing.T) {
		x := require.New(t)
		arm := b.robotIn(t, ctx, "arm", cell.GetId())
		d := pdtest.NewEngine(t)
		s := guarded(t, b, d, all)
		_, err := s.Reading().Add(b.as(ctx), app.ReadingAddRequest_builder{Robot: slugIn(b.Tenant.Bytes(), "arm"), Celsius: 21}.Build())
		x.NoError(err)
		qs := writesOf(d.Take(), app.ReadingService_Add_FullMethodName)
		x.Len(qs, 1)
		got, ok := edgeOf(qs[0].Items[0], "robot")
		x.True(ok)
		x.Equal(pdid.Id(arm.GetId()), got.Object)
	})

	// The adapter refuses an Add put in the walled-off cell.
	under := func(d *pdtest.Engine) {
		d.RefuseWith(func(_ relation.Query, v relation.Item) bool {
			l, ok := edgeOf(v, "cell")
			return v.Action == relation.Add && ok && l.Object == pdid.Id(walledOff.GetId())
		})
	}

	t.Run("refused", func(t *testing.T) {
		x := require.New(t)
		d := pdtest.NewEngine(t)
		under(d)
		s, n := recorded(t, b, relations(t, d, all))
		trail := b.Ent.Audit.Query().CountX(ctx)
		_, err := s.Robot().Add(b.as(ctx), robot("refused", walledOff, byKey()))
		x.Equal(codes.PermissionDenied, status.Code(err), "%v", err)
		x.Equal(refusedWrite, status.Convert(err).Message())
		x.Zero(b.Ent.Robot.Query().Where(entrobot.Alias("refused")).CountX(ctx), "a refused Add wrote its row")
		x.Zero(n.Load())
		x.Equal(trail, b.Ent.Audit.Query().CountX(ctx))
	})

	t.Run("an AddMany", func(t *testing.T) {
		x := require.New(t)
		d := pdtest.NewEngine(t)
		under(d)
		s, n := recorded(t, b, relations(t, d, all))
		_, err := s.Robot().AddMany(b.as(ctx), app.RobotAddManyRequest_builder{Items: []*app.RobotAddRequest{
			robot("many-a", cell, byKey()), robot("many-b", walledOff, byKey()), robot("many-c", cell, byKey()),
		}}.Build())
		x.Equal(codes.PermissionDenied, status.Code(err), "%v", err)
		x.Equal("items[1]: "+refusedWrite, status.Convert(err).Message())
		for _, alias := range []string{"many-a", "many-b", "many-c"} {
			x.Zero(b.Ent.Robot.Query().Where(entrobot.Alias(alias)).CountX(ctx), "%s was written", alias)
		}
		x.Zero(n.Load())

		qs := writesOf(d.Take(), app.RobotService_AddMany_FullMethodName)
		x.Len(qs, 1, "an AddMany is one Check")
		x.Len(qs[0].Items, 2, "two items under one parent are one question, and two parents two")

		// Allowed, it writes every row on one Check again.
		d.RefuseWith(nil)
		res, err := s.Robot().AddMany(b.as(ctx), app.RobotAddManyRequest_builder{Items: []*app.RobotAddRequest{
			robot("many-a", cell, byKey()), robot("many-b", walledOff, byKey()),
		}}.Build())
		x.NoError(err)
		x.Len(res.GetItems(), 2)
		x.Len(writesOf(d.Take(), app.RobotService_AddMany_FullMethodName), 1)
	})
}

// TestAMovedEdgeIsAskedWithItsNewTarget: a Patch that moves an edge, and an
// Apply whose document does, carry the row the edge is moved to -- so an
// adapter can refuse a move under a parent the caller may not put things
// under, and the row stays where it was. A Patch that clears the edge sets
// none, and carries it as cleared (TestAClearedEdgeIsCarriedAsCleared).
func TestAMovedEdgeIsAskedWithItsNewTarget(t *testing.T) {
	b, ctx := build(t)
	from := b.cellIn(t, ctx, b.Tenant, "from", nil)
	to := b.cellIn(t, ctx, b.Tenant, "to", nil)
	closed := b.cellIn(t, ctx, b.Tenant, "closed", nil)
	robot := b.robotIn(t, ctx, "arm", from.GetId())
	d := pdtest.NewEngine(t)
	d.RefuseWith(func(_ relation.Query, v relation.Item) bool {
		l, ok := edgeOf(v, "cell")
		return v.Action == relation.Patch && ok && l.Object == pdid.Id(closed.GetId())
	})
	s := guarded(t, b, d, relation.Options{})
	moves := map[string]func(cell []byte) error{
		"Patch": func(cell []byte) error {
			_, err := s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: robot.Ref(), DateUpdatedForce: new(true), Cell: app.CellRef_builder{Id: cell}.Build()}.Build())
			return err
		},
		"Apply": func(cell []byte) error {
			_, err := s.Robot().Apply(b.as(ctx), app.RobotApplyRequest_builder{Ref: robot.Ref(), Patch: patch.MustNewUntyped(
				patch.Target(patch.Name("id")).In(patch.Name("cell")).Assign(patch.Bytes(cell)),
			)}.Build())
			return err
		},
	}
	for verb, move := range moves {
		t.Run(verb, func(t *testing.T) {
			x := require.New(t)
			d.Take()
			x.Equal(codes.PermissionDenied, status.Code(move(closed.GetId())))
			x.Equal(from.GetId(), b.Ent.Robot.GetX(ctx, uuid.UUID(robot.GetId())).CellId[:], "a refused move moved the row")
			d.Take()

			x.NoError(move(to.GetId()))
			x.Equal(to.GetId(), b.Ent.Robot.GetX(ctx, uuid.UUID(robot.GetId())).CellId[:])
			qs := writesOf(d.Take(), "/app.RobotService/"+verb)
			x.Len(qs, 1)
			x.Equal(relation.Patch, qs[0].Items[1].Action)
			got, ok := edgeOf(qs[0].Items[1], "cell")
			x.True(ok, "the edge moved is not carried")
			x.Equal(pdid.Id(to.GetId()), got.Object)
			x.Nil(qs[0].Items[0].Edges, "the read carries edges")

			// Back where it was, for the next.
			_, err := b.Ungated.Robot().Patch(ctx, app.RobotPatchRequest_builder{Ref: robot.Ref(), DateUpdatedForce: new(true), Cell: app.CellRef_builder{Id: from.GetId()}.Build()}.Build())
			x.NoError(err)
		})
	}

	t.Run("a Patch that clears it", func(t *testing.T) {
		x := require.New(t)
		_, err := s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: robot.Ref(), DateUpdatedForce: new(true), Cell: app.CellRef_builder{Id: closed.GetId()}.Build(), CellNull: new(true)}.Build())
		x.NoError(err)
		qs := writesOf(d.Take(), app.RobotService_Patch_FullMethodName)
		x.Len(qs, 1)
		x.Nil(qs[0].Items[1].Edges)
		x.Equal([]string{"cell"}, qs[0].Items[1].Cleared)
	})
}

// TestAClearedEdgeIsCarriedAsCleared: a Patch that clears an edge by its
// `<edge>_null`, and an Apply whose document removes it, carry the edge's
// field in what they clear and no Link for it -- in the order of the entity's
// edges, a parent and an edge that is none alike -- so an adapter can tell a
// row taken out of its cell from one not moved. One that sets the edge carries
// the Link and clears nothing. A Patch that sets an edge and clears it in one
// request is the clear, as the server behind writes it, and so is a document
// that sets and then removes it; one that removes and then sets is the set.
// The read beside the write, and an Add, clear nothing.
func TestAClearedEdgeIsCarriedAsCleared(t *testing.T) {
	b, ctx := build(t)
	from := b.cellIn(t, ctx, b.Tenant, "from", nil)
	to := b.cellIn(t, ctx, b.Tenant, "to", nil)
	robot := b.robotIn(t, ctx, "arm", from.GetId())
	thing, err := b.Ungated.Thing().Add(ctx, app.ThingAddRequest_builder{Alias: "widget"}.Build())
	require.NoError(t, err)
	d := pdtest.NewEngine(t)
	s := guarded(t, b, d, relation.Options{})
	cellOf := func() []byte {
		v := b.Ent.Robot.GetX(ctx, uuid.UUID(robot.GetId())).CellId
		if v == (uuid.UUID{}) {
			return nil
		}
		return v[:]
	}
	back := func(t *testing.T) {
		_, err := b.Ungated.Robot().Patch(ctx, app.RobotPatchRequest_builder{Ref: robot.Ref(), DateUpdatedForce: new(true), Cell: app.CellRef_builder{Id: from.GetId()}.Build(), Thing: app.ThingRef_builder{Id: thing.GetId()}.Build()}.Build())
		require.NoError(t, err)
	}
	patched := func(t *testing.T, req *app.RobotPatchRequest) relation.Item {
		t.Helper()
		d.Take()
		_, err := s.Robot().Patch(b.as(ctx), req)
		require.NoError(t, err)
		qs := writesOf(d.Take(), app.RobotService_Patch_FullMethodName)
		require.Len(t, qs, 1)
		require.Nil(t, qs[0].Items[0].Cleared, "the read clears something")
		return qs[0].Items[1]
	}
	applied := func(t *testing.T, first patch.Op, rest ...patch.Op) relation.Item {
		t.Helper()
		d.Take()
		_, err := s.Robot().Apply(b.as(ctx), app.RobotApplyRequest_builder{Ref: robot.Ref(), Patch: patch.MustNewUntyped(first, rest...)}.Build())
		require.NoError(t, err)
		qs := writesOf(d.Take(), app.RobotService_Apply_FullMethodName)
		require.Len(t, qs, 1)
		require.Nil(t, qs[0].Items[0].Cleared, "the read clears something")
		return qs[0].Items[1]
	}
	setCell := func(cell []byte) patch.Op {
		return patch.Target(patch.Name("id")).In(patch.Name("cell")).Assign(patch.Bytes(cell))
	}
	removeCell := patch.Target(patch.Name("cell")).Remove()

	t.Run("a Patch by its _null", func(t *testing.T) {
		x := require.New(t)
		back(t)
		v := patched(t, app.RobotPatchRequest_builder{Ref: robot.Ref(), DateUpdatedForce: new(true), CellNull: new(true)}.Build())
		x.Equal(relation.Patch, v.Action)
		x.Equal([]string{"cell"}, v.Cleared)
		x.Nil(v.Edges)
		x.Nil(cellOf(), "the cell was not cleared")
	})

	t.Run("a Patch that clears two, in the order of the edges", func(t *testing.T) {
		x := require.New(t)
		back(t)
		v := patched(t, app.RobotPatchRequest_builder{Ref: robot.Ref(), DateUpdatedForce: new(true), CellNull: new(true), ThingNull: new(true)}.Build())
		x.Equal([]string{"thing", "cell"}, v.Cleared)
	})

	t.Run("a Patch that sets it", func(t *testing.T) {
		x := require.New(t)
		back(t)
		v := patched(t, app.RobotPatchRequest_builder{Ref: robot.Ref(), DateUpdatedForce: new(true), Cell: app.CellRef_builder{Id: to.GetId()}.Build()}.Build())
		x.Nil(v.Cleared)
		got, ok := edgeOf(v, "cell")
		x.True(ok)
		x.Equal(pdid.Id(to.GetId()), got.Object)
	})

	t.Run("a Patch that sets it and clears it", func(t *testing.T) {
		x := require.New(t)
		back(t)
		v := patched(t, app.RobotPatchRequest_builder{Ref: robot.Ref(), DateUpdatedForce: new(true), Cell: app.CellRef_builder{Id: to.GetId()}.Build(), CellNull: new(true)}.Build())
		x.Equal([]string{"cell"}, v.Cleared)
		_, ok := edgeOf(v, "cell")
		x.False(ok, "a cleared edge is carried as set")
		x.Nil(cellOf(), "the server behind wrote what was not asked about")
	})

	t.Run("an Apply that removes it", func(t *testing.T) {
		x := require.New(t)
		back(t)
		v := applied(t, removeCell)
		x.Equal([]string{"cell"}, v.Cleared)
		x.Nil(v.Edges)
		x.Nil(cellOf())
	})

	t.Run("an Apply that sets it", func(t *testing.T) {
		x := require.New(t)
		back(t)
		v := applied(t, setCell(to.GetId()))
		x.Nil(v.Cleared)
		got, ok := edgeOf(v, "cell")
		x.True(ok)
		x.Equal(pdid.Id(to.GetId()), got.Object)
	})

	t.Run("an Apply that sets it and then removes it", func(t *testing.T) {
		x := require.New(t)
		back(t)
		v := applied(t, setCell(to.GetId()), removeCell)
		x.Equal([]string{"cell"}, v.Cleared)
		_, ok := edgeOf(v, "cell")
		x.False(ok)
		x.Nil(cellOf())
	})

	t.Run("an Apply that removes it and then sets it", func(t *testing.T) {
		x := require.New(t)
		back(t)
		v := applied(t, removeCell, setCell(to.GetId()))
		x.Nil(v.Cleared)
		got, ok := edgeOf(v, "cell")
		x.True(ok)
		x.Equal(pdid.Id(to.GetId()), got.Object)
		x.Equal(to.GetId(), cellOf())
	})

	t.Run("an Add, which clears nothing", func(t *testing.T) {
		x := require.New(t)
		d.Take()
		_, err := s.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "loose"}.Build())
		x.NoError(err)
		qs := writesOf(d.Take(), app.RobotService_Add_FullMethodName)
		x.Len(qs, 1)
		x.Nil(qs[0].Items[0].Cleared)
	})
}

// TestAnRPCOfTheAppsWritesThroughWhatItAsks: `Move` writes through the
// generated Patch below it, so it is asked as a Patch is -- by the Patch,
// under the RPC dispatched -- and refused, nothing it began is kept: not the
// move, and not the event it recorded first.
func TestAnRPCOfTheAppsWritesThroughWhatItAsks(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	from := b.cellIn(t, ctx, b.Tenant, "from", nil)
	to := b.cellIn(t, ctx, b.Tenant, "to", nil)
	robot := b.robotIn(t, ctx, "arm", from.GetId())
	d := pdtest.NewEngine(t)
	judging(d, nil, []pdid.Id{pdid.Id(robot.GetId())}, false)
	// As `cmd` stacks it: the app's layer innermost, writing to the sink.
	sink, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()), bare.WithRecorder(pd.Recorder(b.Contents)), bare.WithScope(pd.Wall()))
	x.NoError(err)
	b.Walled, err = app.Build(sink.WithWatch(b.Watch).WithRelations(relations(t, d, relation.Options{})),
		core.Build(b.Drv, b.Contents), pd.AuditBuild(), pd.SecretBuild(), pd.GateBuild())
	x.NoError(err)
	c := app.NewClient(pdtest.Serve(t, b.grpc(t, pdtest.Logging(t))))
	events := b.Ent.Event.Query().CountX(ctx)

	_, err = c.Robot().Move(b.travels(ctx), app.RobotMoveRequest_builder{Ref: robot.Ref(), To: app.CellRef_builder{Id: to.GetId()}.Build()}.Build())
	x.Equal(codes.PermissionDenied, status.Code(err), "%v", err)
	x.Equal(from.GetId(), b.Ent.Robot.GetX(ctx, uuid.UUID(robot.GetId())).CellId[:])
	x.Equal(events, b.Ent.Event.Query().CountX(ctx), "the event of a refused move was kept")

	qs := writesOf(d.Take(), app.RobotService_Patch_FullMethodName)
	x.Len(qs, 1)
	x.Equal(app.RobotService_Move_FullMethodName, qs[0].Method)
	got, ok := edgeOf(qs[0].Items[1], "cell")
	x.True(ok)
	x.Equal(pdid.Id(to.GetId()), got.Object)
}

// TestACheckerThatCannotAnswerFailsTheWrite: an error, a panic or an answer
// that never comes fails a write -- each kind -- and nothing is written.
func TestACheckerThatCannotAnswerFailsTheWrite(t *testing.T) {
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
			s, n := recorded(t, b, relations(t, d, relation.Options{Timeout: 20 * time.Millisecond}))
			for verb, call := range writes(b, ctx) {
				_, err := call(s, robot.Ref())
				x.Equal(tt.want, status.Code(err), "%s: %v", verb, err)
			}
			_, err := s.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "failed"}.Build())
			x.Equal(tt.want, status.Code(err), "Add: %v", err)
			_, err = s.Robot().AddMany(b.as(ctx), app.RobotAddManyRequest_builder{Items: []*app.RobotAddRequest{
				app.RobotAddRequest_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "failed"}.Build(),
			}}.Build())
			x.Equal(tt.want, status.Code(err), "AddMany: %v", err)
			x.False(strings.HasPrefix(status.Convert(err).Message(), "items["), "a failure is no item's")

			b.unwritten(t, ctx, robot.GetId())
			x.Zero(b.Ent.Robot.Query().Where(entrobot.Alias("failed")).CountX(ctx))
			x.Zero(n.Load())
		})
	}
}

// TestWritesAreAskedInsideATransaction: [pd.Sink.WithDriver] carries the
// Guard over, so a write on a shared transaction is asked as one outside it.
func TestWritesAreAskedInsideATransaction(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	robot := b.robotIn(t, ctx, "arm", cell.GetId())
	d := pdtest.NewEngine(t)
	judging(d, nil, []pdid.Id{pdid.Id(robot.GetId()), pdid.None(pd.RobotDomain)}, false)
	s := guarded(t, b, d, relation.Options{})

	drv, tx, err := dialect.BeginTx(ctx, b.Drv)
	x.NoError(err)
	defer tx.Rollback()
	in, err := enttx.Rebind(s, drv)
	x.NoError(err)

	_, err = in.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: robot.Ref(), DateUpdatedForce: new(true), Keeper: z.Ptr("written")}.Build())
	x.Equal(codes.PermissionDenied, status.Code(err), "%v", err)
	_, err = in.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "inside"}.Build())
	x.Equal(codes.PermissionDenied, status.Code(err), "%v", err)
	x.Len(writesOf(d.Take(), app.RobotService_Patch_FullMethodName), 1)
	x.NoError(tx.Commit())
	b.unwritten(t, ctx, robot.GetId())
	x.Zero(b.Ent.Robot.Query().Where(entrobot.Alias("inside")).CountX(ctx))
}

// TestAWriteNotAskedAboutIsNotAsked: a write whose method Skip says yes to,
// and a write of an entity the Guard does not select, are made however the
// engine would have answered. What decides that is the Guard's own Check,
// which allows such items without asking; the generated code's part is only
// that it reaches the server behind afterwards. A regression that stopped the
// generated code from calling Decides first would not show here: the items
// would reach the Guard and be allowed there all the same.
func TestAWriteNotAskedAboutIsNotAsked(t *testing.T) {
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	robot := b.robotIn(t, ctx, "arm", cell.GetId())
	for name, o := range map[string]relation.Options{
		"skipped":      {Skip: func(m string) bool { return strings.HasPrefix(m, "/app.RobotService/") }},
		"not selected": {Entities: []string{"app.Cell"}},
	} {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)
			d := pdtest.NewEngine(t)
			d.RefuseWith(func(relation.Query, relation.Item) bool { return true })
			s := guarded(t, b, d, o)
			_, err := s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: robot.Ref(), DateUpdatedForce: new(true), Alias: z.Ptr("arm")}.Build())
			x.NoError(err)
			_, err = s.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "made-" + strings.ReplaceAll(name, " ", "-")}.Build())
			x.NoError(err)
			for _, q := range d.Take() {
				for _, v := range q.Items {
					x.NotEqual("app.Robot", v.Entity, "%s was asked about", q.By)
				}
			}
		})
	}
}

// TestTheHolderAndTheTenantAreAskedAsAnyEntity: payday's own Holder and
// Tenant, with Sinks of their own add and name logic, are asked about their
// writes when selected, as the app's entities are.
func TestTheHolderAndTheTenantAreAskedAsAnyEntity(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	d := pdtest.NewEngine(t)
	judging(d, nil, []pdid.Id{b.Holder, b.Tenant, pdid.None(pd.HolderDomain)}, false)
	s := guarded(t, b, d, relation.Options{Entities: []string{"app.Holder", "app.Tenant"}})

	_, err := s.Holder().Patch(b.as(ctx), app.HolderPatchRequest_builder{Ref: app.HolderRef_builder{Id: b.Holder.Bytes()}.Build(), DateUpdatedForce: new(true), Name: z.Ptr("renamed")}.Build())
	x.Equal(codes.PermissionDenied, status.Code(err), "%v", err)
	_, err = s.Holder().Add(b.as(ctx), app.HolderAddRequest_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "another"}.Build())
	x.Equal(codes.PermissionDenied, status.Code(err), "%v", err)
	qs := writesOf(d.Take(), app.HolderService_Add_FullMethodName)
	x.Len(qs, 1)
	got, ok := edgeOf(qs[0].Items[0], "tenant")
	x.True(ok)
	x.Equal(b.Tenant, got.Object)

	_, err = s.Tenant().Patch(b.as(ctx), app.TenantPatchRequest_builder{Ref: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), DateUpdatedForce: new(true), Name: z.Ptr("renamed")}.Build())
	x.Equal(codes.PermissionDenied, status.Code(err), "%v", err)
}

// TestAnAddNamingARowItMayNotReadIsANameNobodyHas: the names an Add carries
// of rows the relations decide are resolved before it is asked, and the row
// goes on by those keys; one that names a row the caller may not read, or
// none, is answered as a name nobody has is with no Guard -- in the server
// behind's words, at the item it was in. The gate reads an edge's target
// first where there is one, so this is the sink with none in front.
func TestAnAddNamingARowItMayNotReadIsANameNobodyHas(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	sink := func(g *relation.Guard) app.Server {
		s, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()), bare.WithScope(pd.Wall()))
		x.NoError(err)
		if g == nil {
			return s
		}
		return s.WithRelations(g)
	}
	d := pdtest.NewEngine(t)
	d.Refuse(b.Tenant)
	s, none := sink(relations(t, d, relation.Options{Entities: []string{"app.Robot", "app.Tenant"}})), sink(nil)
	in := func(alias string) *app.RobotAddRequest {
		return app.RobotAddRequest_builder{Tenant: app.TenantRef_builder{Alias: z.Ptr(alias)}.Build(), Alias: "arm"}.Build()
	}

	_, want := none.Robot().Add(b.as(ctx), in("nobody"))
	x.Equal(codes.NotFound, status.Code(want), "%v", want)
	for _, alias := range []string{"nobody", "acme"} {
		_, err := s.Robot().Add(b.as(ctx), in(alias))
		sameAnswer(t, want, err)
	}
	_, want = none.Robot().AddMany(b.as(ctx), app.RobotAddManyRequest_builder{Items: []*app.RobotAddRequest{in("nobody")}}.Build())
	x.Equal(codes.NotFound, status.Code(want), "%v", want)
	x.True(strings.HasPrefix(status.Convert(want).Message(), "items[0]: "), "%v", want)
	for _, alias := range []string{"nobody", "acme"} {
		_, err := s.Robot().AddMany(b.as(ctx), app.RobotAddManyRequest_builder{Items: []*app.RobotAddRequest{in(alias)}}.Build())
		sameAnswer(t, want, err)
	}
	x.Zero(b.Ent.Robot.Query().Where(entrobot.Alias("arm")).CountX(ctx))
}

// hidden is a Guard over `d` whose log is `logs`.
func hidden(t *testing.T, d relation.Checker, logs *bytes.Buffer) *relation.Guard {
	return relations(t, d, relation.Options{Log: slog.New(slog.NewJSONHandler(logs, nil))})
}

// TestPermissionDeniedIsOnlyForARowTheCallerCanSee: an engine that says
// read-yes, write-no of a key is answered PermissionDenied only for a row the
// caller's Get would answer. Of a key the wall hides, of a row erased and of
// a key nobody has -- by key, and by a name of a walled row -- the same
// verdicts are answered exactly as with no Guard, in code, message and
// bytes, on one Check, with nothing written and no refusal logged: an engine
// says read-yes of an object it holds tuples about, and what a Get never says
// of a hidden key a write must not say either.
func TestPermissionDeniedIsOnlyForARowTheCallerCanSee(t *testing.T) {
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	seen := b.robotIn(t, ctx, "seen", cell.GetId())
	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	require.NoError(t, err)
	walled := b.sow(ctx, require.New(t), pdid.Id(other.GetId()), 1, "theirs-")[0]
	erased := b.robotIn(t, ctx, "erased", cell.GetId())
	_, err = b.Ungated.Robot().Erase(ctx, erased.Ref())
	require.NoError(t, err)
	absent := absentRef()
	answer := func(v proto.Message, err error) string {
		if err != nil {
			return status.Convert(err).String()
		}
		return string(bytesOf(t, v))
	}
	none := walledWith(t, b, nil)

	for verb, call := range writes(b, ctx) {
		t.Run(verb, func(t *testing.T) {
			x := require.New(t)
			var logs bytes.Buffer
			d := pdtest.NewEngine(t)
			judging(d, nil, nil, true)
			s := walledWith(t, b, hidden(t, d, &logs))
			for what, ref := range map[string]*app.RobotRef{
				"a key behind the wall":  walled.Ref(),
				"an erased row":          erased.Ref(),
				"a key nobody has":       absent,
				"a name of a walled row": slugIn(other.GetId(), walled.GetAlias()),
			} {
				got := answer(call(s, ref))
				x.Equal(answer(call(none, ref)), got, what)
				x.NotContains(got, "PermissionDenied", what)
				x.Len(d.Take(), 1, what)
			}
			x.Empty(logs.String(), "a write was logged refused where a row was hidden")

			_, err := call(s, seen.Ref())
			x.Equal(codes.PermissionDenied, status.Code(err), "%v", err)
			x.Len(d.Take(), 1)
			x.Contains(logs.String(), "relation refused")
		})
	}
	b.unwritten(t, ctx, seen.GetId())
	b.unwritten(t, ctx, walled.GetId())
	require.Equal(t, "", b.Ent.Robot.GetX(ctx, uuid.UUID(erased.GetId())).Keeper)
}

// TestAnAddOfAnEntityNotAskedAboutResolvesItsNames: the names an Add of an
// entity the Guard does not select carries of rows it does are resolved as a
// Patch's are, and sent on as keys, so the server behind does not resolve
// them again with no regard for what the relations hide. A Reading put on a
// robot the caller may not read, named by slug, is answered as one put on a
// robot nobody has is with no Guard, and not written. The sink with no gate in front: the
// gate reads the robot first where there is one.
func TestAnAddOfAnEntityNotAskedAboutResolvesItsNames(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	refused := b.sow(ctx, x, b.Tenant, 1, "refused-")[0]
	d := pdtest.NewEngine(t)
	d.Refuse(pdid.Id(refused.GetId()))
	sink, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()), bare.WithScope(pd.Wall()))
	x.NoError(err)
	s := sink.WithRelations(relations(t, d, relation.Options{Entities: []string{"app.Robot"}}))
	add := func(alias string) error {
		_, err := s.Reading().Add(b.as(ctx), app.ReadingAddRequest_builder{Robot: slugIn(b.Tenant.Bytes(), alias), Celsius: 21}.Build())
		return err
	}
	_, want := sink.Reading().Add(b.as(ctx), app.ReadingAddRequest_builder{Robot: slugIn(b.Tenant.Bytes(), "nobody"), Celsius: 21}.Build())
	x.Error(want)
	sameAnswer(t, want, add("refused-a"))
	sameAnswer(t, want, add("nobody"))
	x.Zero(b.Ent.Reading.Query().CountX(ctx), "a Reading was put on a robot the caller may not read")
	for _, q := range d.Take() {
		for _, v := range q.Items {
			x.Equal(relation.Read, v.Action, "the Add of an entity not selected was asked about")
		}
	}
}

// TestEveryEdgeARequestSetsIsOneTheItemCanCarry: what a write's item carries
// is read off the request by each edge's field name, and a reference the
// request sets in a field that is none of the edges fails the call rather
// than be left off the item. Held here over every Add and Patch request of
// the app: each reference to a row of the name table is an edge of that
// name, so none of them fails.
func TestEveryEdgeARequestSetsIsOneTheItemCanCarry(t *testing.T) {
	x := require.New(t)
	for _, entity := range pd.RelationNames.Entities() {
		edges := map[string]string{}
		for _, e := range pd.RelationNames.Edges(entity) {
			edges[e.Field] = e.Entity
		}
		for _, verb := range []string{"AddRequest", "PatchRequest"} {
			d, err := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(entity + verb))
			if err != nil {
				continue
			}
			fs := d.(protoreflect.MessageDescriptor).Fields()
			for i := range fs.Len() {
				fd := fs.Get(i)
				if fd.Name() == "ref" || fd.Kind() != protoreflect.MessageKind || fd.IsList() || fd.IsMap() {
					continue
				}
				target := strings.TrimSuffix(string(fd.Message().FullName()), "Ref")
				if _, ok := pd.RelationNames.Type(target); !ok || target == string(fd.Message().FullName()) {
					continue
				}
				x.Equal(target, edges[string(fd.Name())], "%s%s.%s", entity, verb, fd.Name())
			}
		}
	}
}
