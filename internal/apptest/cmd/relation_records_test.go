package cmd_test

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/lesomnus/protobuf-patch/patchpb"
	"github.com/lesomnus/protobuf-patch/patchproto"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/gate"
	"github.com/lesomnus/payday/past"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/rbac"
	"github.com/lesomnus/payday/relation"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// What a Guard does not hide (payday#353): the records about a row it hides.
// The trail, the past and the access record are read by RPCs of their own --
// `AuditService`, `EventService`, `FactService`, `AccessService` -- that the
// relations decide nothing of, so a caller of the tenant refused a robot
// still reads what was written to it. That is the documented limit, and this
// file holds it as it is, then the two things docs/guide/relationships.md
// says to do about it: the record reads restricted to a role, by the app's
// `gate.Policy`, and a resource's history answered by an RPC of the app's
// own that reads the resource through the sink first.
//
// The rejected answer was a relation check in the record reads themselves:
// a trail row is keyed by nothing an engine knows, it holds the write's
// patch and the row it left, and it is an auditor's record rather than the
// product's history, which is the past's to answer.

// recordReads are the RPCs that read what was recorded about rows: the
// trail, the past and the access record. A pattern per service rather than
// its Get and List, so a method the service gains later is restricted
// before anybody thinks of it -- the direction this has to fail in.
var recordReads = []string{
	"/app.AuditService/*",
	"/app.EventService/*",
	"/app.FactService/*",
	"/app.AccessService/*",
}

// auditing is the app's `gate.Policy` docs/guide/relationships.md shows: the
// record reads are a role's, which `rbac` answers -- a file, a store, or both
// -- and every other method is what it is with no policy at all.
//
// A policy is the one place that reaches payday's own services. Their
// `.proto` files are copied into the app by `pd gen`, so the app cannot
// annotate them, and a Guard does not select them; the gate's interceptor
// asks `May` of every RPC gRPC dispatches, by the name gRPC knows it by.
type auditing struct{ roles rbac.Source }

func (p auditing) May(ctx context.Context, c gate.Call) error {
	if !slices.ContainsFunc(recordReads, func(m string) bool { return frame.Covers(m, c.Action) }) {
		return nil
	}
	if c.Actor.IsZero() || c.Tenant.IsZero() {
		// A principal with no row is no name a binding can hold.
		return status.Errorf(codes.PermissionDenied, "%s: the records are an auditor's to read", c.Action)
	}

	// By identifier and not by alias: an alias can be renamed onto
	// somebody, and a binding would follow it.
	gs, err := p.roles.Grants(ctx, "@"+c.Tenant.String()+"/"+c.Actor.String())
	if err != nil {
		// Never read as no grants: that is a refusal nobody can tell from
		// a real one.
		return status.Error(codes.Unavailable, "roles are unavailable")
	}
	if !rbac.Allows(gs, c.Action) {
		return status.Errorf(codes.PermissionDenied, "%s: the records are an auditor's to read", c.Action)
	}
	return nil
}

// Where is the answer with no policy: the caller's own tenant. A policy
// answers both questions, and this one changes only the first.
func (auditing) Where(_ context.Context, c gate.Call) (frame.Tenants, error) {
	if c.Tenant.IsZero() {
		return frame.Only(), nil
	}
	return frame.Only(c.Tenant), nil
}

// robotHistory is an RPC of the app's own that answers a robot's history to
// whoever may read the robot, as docs/guide/relationships.md shows it. The
// Get is the relations' question: through the walled sink, it is decided
// before the row is looked for, and a refusal ends the call before the past
// is read at all. The past is then read for the robot the Get answered.
//
// Reading the robot is the whole of it. The past's reads are narrowed by the
// wall and by nothing else, so a handler that went straight to the past would
// answer the history of a robot its caller may not read.
func robotHistory(ctx context.Context, sink pd.Sink, s past.Store, ref *app.RobotRef) ([]past.Line, error) {
	v, err := sink.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: ref}.Build())
	if err != nil {
		// PermissionDenied, refused by the relations; NotFound, behind the
		// wall or never there.
		return nil, err
	}
	return past.Timeline(ctx, s, pdid.Id(v.GetId()), past.Known{})
}

// robotHistoryUnasked is the same RPC without the Get: what the pattern is for.
func robotHistoryUnasked(ctx context.Context, s past.Store, ref *app.RobotRef) ([]past.Line, error) {
	return past.Timeline(ctx, s, pdid.Id(ref.GetId()), past.Known{})
}

// pastReads is a past that counts what it was asked to read: a Timeline is
// its Facts and its Events, and nothing else of the store reads a row of
// either. Counted at the store and not at the driver, so it is the same on
// every database and says what was asked, not how it was spelled.
type pastReads struct {
	past.Store
	n atomic.Int32
}

func (s *pastReads) Events(ctx context.Context, q past.Select) ([]past.EventRow, error) {
	s.n.Add(1)
	return s.Store.Events(ctx, q)
}

func (s *pastReads) Facts(ctx context.Context, q past.Select) ([]past.FactRow, error) {
	s.n.Add(1)
	return s.Store.Facts(ctx, q)
}

// recordsOf is an app whose trail keeps `value`, the most a deployment can
// ask it to keep, and a robot it holds a record of in each of the three
// stores: its Add on the trail -- with an address in `keeper`, which is
// personal, and a verifier in `secret` -- an operation of the past about it
// that wrote a fact of its alias, and a read of it the access record holds.
// Each was made by the tenant's first holder before any Guard was there.
type recordsOf struct {
	*built
	robot *app.Robot
	event pdid.Id
}

func records(t *testing.T) (*recordsOf, context.Context) {
	t.Helper()
	x := require.New(t)
	b, ctx := keeping(t, "value")
	as := b.as(ctx)

	v, err := b.Walled.Robot().Add(as, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Alias:  "arm-01",
		Keeper: keeperBefore,
		Secret: robotSecret,
	}.Build())
	x.NoError(err)

	a := pdid.Id(v.GetId())
	alias := v.ProtoReflect().Descriptor().Fields().ByName("alias")
	var ev pdid.Id
	x.NoError(b.operate(t, as, func(ctx context.Context, s past.Store) error {
		ctx, op, err := past.Begin(ctx, s, past.Event{Subject: a, Value: moved(v.GetId())})
		if err != nil {
			return err
		}
		ev = op.Id()
		return op.Set(ctx, past.Fact{Subject: a, Values: []past.Value{past.To(alias, protoreflect.ValueOfString("arm-02"))}})
	}))

	_, err = app.NewClient(pdtest.Serve(t, b.grpc(t))).Robot().Get(b.travels(ctx), app.RobotGetRequest_builder{Ref: v.Ref()}.Build())
	x.NoError(err)
	x.NoError(b.Access.Flush(ctx))

	return &recordsOf{built: b, robot: v, event: ev}, ctx
}

// refusing installs a Guard on the walled stack whose engine refuses the
// robot.
func (r *recordsOf) refusing(t *testing.T) {
	t.Helper()
	g, err := pd.NewRelations(pdtest.NewEngine(t).Refuse(pdid.Id(r.robot.GetId())), relation.Options{Entities: []string{"app.Robot"}})
	require.NoError(t, err)
	r.Walled = walledWith(t, r.built, g)
}

// recordsRead is what a caller reads of the robot's records through the eight
// RPCs, over the wire: each List narrowed to the robot where it can be, and
// a Get of each row the List answered. An error is the answer of the first
// call refused.
type recordsRead struct {
	trail  []*app.Audit
	events []*app.Event
	facts  []*app.Fact
	access []*app.Access
}

func (r *recordsOf) read(t *testing.T, c app.Client, as context.Context) (recordsRead, error) {
	t.Helper()
	a := r.robot.GetId()
	out := recordsRead{}

	trail, err := c.Audit().List(as, app.AuditListRequest_builder{Filters: []*app.AuditFilter{app.AuditFilter_builder{ObjectId: a}.Build()}}.Build())
	if err != nil {
		return out, err
	}
	for _, v := range trail.GetItems() {
		v, err := c.Audit().Get(as, app.AuditGetRequest_builder{Ref: app.AuditRef_builder{Id: v.GetId()}.Build()}.Build())
		if err != nil {
			return out, err
		}
		out.trail = append(out.trail, v)
	}

	events, err := c.Event().List(as, app.EventListRequest_builder{Filters: []*app.EventFilter{app.EventFilter_builder{SubjectId: a}.Build()}}.Build())
	if err != nil {
		return out, err
	}
	for _, v := range events.GetItems() {
		v, err := c.Event().Get(as, app.EventGetRequest_builder{Ref: app.EventRef_builder{Id: v.GetId()}.Build()}.Build())
		if err != nil {
			return out, err
		}
		out.events = append(out.events, v)
	}

	facts, err := c.Fact().List(as, app.FactListRequest_builder{Filters: []*app.FactFilter{app.FactFilter_builder{SubjectId: a}.Build()}}.Build())
	if err != nil {
		return out, err
	}
	for _, v := range facts.GetItems() {
		v, err := c.Fact().Get(as, app.FactGetRequest_builder{Ref: app.FactRef_builder{Id: v.GetId()}.Build()}.Build())
		if err != nil {
			return out, err
		}
		out.facts = append(out.facts, v)
	}

	// The access record is filtered by tenant, not by whose data a call
	// carried; the rows about the robot are the ones that name it.
	x := require.New(t)
	x.NoError(r.Access.Flush(as))
	access, err := c.Access().List(as, app.AccessListRequest_builder{Filters: []*app.AccessFilter{app.AccessFilter_builder{TenantId: r.Tenant.Bytes()}.Build()}}.Build())
	if err != nil {
		return out, err
	}
	for _, v := range access.GetItems() {
		if !slices.ContainsFunc(v.GetSubjects(), func(s []byte) bool { return pdid.Id(s) == pdid.Id(a) }) {
			continue
		}
		v, err := c.Access().Get(as, app.AccessGetRequest_builder{Ref: app.AccessRef_builder{Id: v.GetId()}.Build()}.Build())
		if err != nil {
			return out, err
		}
		out.access = append(out.access, v)
	}

	return out, nil
}

// patched is a trail row's patch applied to an empty robot: what the write
// said, as the row it would make of nothing.
func patched(t *testing.T, v *app.Audit) *app.Robot {
	t.Helper()
	var doc patchpb.Patch
	require.NoError(t, proto.Unmarshal(v.GetPatch(), &doc))
	out, err := patchproto.Apply(&app.Robot{}, &doc)
	require.NoError(t, err)
	return out
}

// TestARefusedRobotsRecordsAreNotHiddenByTheRelations is the documented
// limit, held as it is: a holder of the tenant with no role, whom the Guard
// refuses the robot, reads through the record RPCs what was written to it --
// what the trail kept of the write, the event about it and the fact of its
// alias, and who read it -- exactly as it reads them with no Guard. The wall
// still applies to every one of them; what is not applied is the relations.
//
// It is the default an app gets by saying nothing: with no `gate.Policy`, the
// gate asks no method question, so every holder of the tenant may call every
// RPC the app serves, payday's own included.
func TestARefusedRobotsRecordsAreNotHiddenByTheRelations(t *testing.T) {
	x := require.New(t)
	r, ctx := records(t)
	a := pdid.Id(r.robot.GetId())
	u := r.person(t, ctx, "u")
	as := auth.PlainProvider("@acme/u").Provide(ctx)

	before, err := r.read(t, app.NewClient(pdtest.Serve(t, r.grpc(t))), as)
	x.NoError(err, "with no Guard and no policy, a holder of the tenant reads the records")

	r.refusing(t)
	c := app.NewClient(pdtest.Serve(t, r.grpc(t)))
	_, err = c.Robot().Get(as, app.RobotGetRequest_builder{Ref: r.robot.Ref()}.Build())
	unread(t, err)

	got, err := r.read(t, c, as)
	x.NoError(err, "the record RPCs are not the relations' to refuse")

	// The trail, the past: the same bytes as with no Guard.
	for i, v := range [][2][]proto.Message{
		{protos(before.trail), protos(got.trail)},
		{protos(before.events), protos(got.events)},
		{protos(before.facts), protos(got.facts)},
	} {
		x.Len(v[1], len(v[0]), "store %d", i)
		for j := range v[0] {
			x.True(proto.Equal(v[0][j], v[1][j]), "store %d, row %d", i, j)
		}
	}

	// What the trail holds of the robot: its Add, the patch of every field
	// it set and, at `value`, the row as the write left it. Never the
	// personal address nor the verifier -- but `fields` says both were set.
	x.Len(got.trail, 1)
	add := got.trail[0]
	x.Equal(app.RobotService_Add_FullMethodName, add.GetAction())
	x.Equal(a.Bytes(), add.GetObjectId())
	x.Equal(r.Holder.Bytes(), add.GetActorId(), "and who wrote it")
	made := patched(t, add)
	x.Equal("arm-01", made.GetAlias())
	x.Equal(r.Tenant.Bytes(), made.GetTenant().GetId())
	x.Empty(made.GetKeeper())
	x.Empty(made.GetSecret())
	left := &app.Robot{}
	x.NoError(proto.Unmarshal(add.GetValue(), left))
	x.Equal(a.Bytes(), left.GetId())
	x.Equal("arm-01", left.GetAlias())
	x.Empty(left.GetKeeper())
	x.Empty(left.GetSecret())
	fields := func(names ...protoreflect.Name) []uint32 {
		out := []uint32{}
		for _, n := range names {
			out = append(out, uint32(left.ProtoReflect().Descriptor().Fields().ByName(n).Number()))
		}
		return out
	}
	x.Subset(add.GetFields(), fields("alias", "keeper", "secret"))

	// The past: the event about it, and the fact of its alias.
	x.Len(got.events, 1)
	ev := got.events[0]
	x.Equal(r.event.Bytes(), ev.GetId())
	x.Equal(a.Bytes(), ev.GetSubjectId())
	x.Equal(r.Holder.Bytes(), ev.GetActorId())
	said := &app.RobotMoved{}
	x.NoError(ev.GetValue().UnmarshalTo(said))
	x.Equal(a.Bytes(), said.GetRobot())
	x.Len(got.facts, 1)
	x.Equal(a.Bytes(), got.facts[0].GetSubjectId())
	x.EqualValues(fields("alias")[0], got.facts[0].GetFieldNumber())
	x.Equal(`"arm-02"`, got.facts[0].GetValue())
	x.Equal(r.event.Bytes(), got.facts[0].GetEventId())

	// The access record: who read the robot and how it ended, the refused
	// read just made among them.
	type row struct {
		actor  pdid.Id
		result string
	}
	rows := []row{}
	for _, v := range got.access {
		x.Equal(app.RobotService_Get_FullMethodName, v.GetAction())
		rows = append(rows, row{pdid.Id(v.GetActorId()), v.GetResult()})
	}
	x.Subset(rows, []row{{r.Holder, "ok"}, {u, "PermissionDenied"}})
}

func protos[T proto.Message](vs []T) []proto.Message {
	out := make([]proto.Message, len(vs))
	for i, v := range vs {
		out[i] = v
	}
	return out
}

// TestTheRecordReadsAreAnAuditorsRole: the same app with the record RPCs
// restricted to a role by its `gate.Policy`, the way
// docs/guide/relationships.md says. A holder without the role is refused each
// of them PermissionDenied, in the policy's words, before anything is read;
// one bound to it reads the robot's records though the relations refuse it
// the robot, since the trail is an auditor's; and the robot itself is still
// the relations' to refuse, to both.
func TestTheRecordReadsAreAnAuditorsRole(t *testing.T) {
	x := require.New(t)
	r, ctx := records(t)
	r.person(t, ctx, "u")
	auditor := r.person(t, ctx, "auditor")

	roles, err := rbac.New(rbac.Rules{
		Roles: map[string]rbac.Role{"@" + r.Tenant.String() + "/auditor": {Methods: recordReads}},
		Bindings: []rbac.Binding{{
			Role:   "@" + r.Tenant.String() + "/auditor",
			Holder: "@" + r.Tenant.String() + "/" + auditor.String(),
		}},
	})
	x.NoError(err)
	r.Policy = auditing{roles: roles}
	r.refusing(t)
	c := app.NewClient(pdtest.Serve(t, r.grpc(t)))

	as := auth.PlainProvider("@acme/auditor").Provide(ctx)
	got, err := r.read(t, c, as)
	x.NoError(err)
	x.Len(got.trail, 1)
	x.Len(got.events, 1)
	x.Len(got.facts, 1)
	x.NotEmpty(got.access)
	_, err = c.Robot().Get(as, app.RobotGetRequest_builder{Ref: r.robot.Ref()}.Build())
	unread(t, err)

	// Each of the eight, by a holder without the role: the rows named are the
	// ones the auditor was just answered, so a refusal is the method's.
	as = auth.PlainProvider("@acme/u").Provide(ctx)
	refused := func(method string, err error) {
		t.Helper()
		x.True(proto.Equal(status.New(codes.PermissionDenied, method+": the records are an auditor's to read").Proto(), status.Convert(err).Proto()), "%s: %v", method, err)
	}
	_, err = c.Audit().List(as, app.AuditListRequest_builder{Filters: []*app.AuditFilter{app.AuditFilter_builder{ObjectId: r.robot.GetId()}.Build()}}.Build())
	refused(app.AuditService_List_FullMethodName, err)
	_, err = c.Audit().Get(as, app.AuditGetRequest_builder{Ref: app.AuditRef_builder{Id: got.trail[0].GetId()}.Build()}.Build())
	refused(app.AuditService_Get_FullMethodName, err)
	_, err = c.Event().List(as, app.EventListRequest_builder{Filters: []*app.EventFilter{app.EventFilter_builder{SubjectId: r.robot.GetId()}.Build()}}.Build())
	refused(app.EventService_List_FullMethodName, err)
	_, err = c.Event().Get(as, app.EventGetRequest_builder{Ref: app.EventRef_builder{Id: got.events[0].GetId()}.Build()}.Build())
	refused(app.EventService_Get_FullMethodName, err)
	_, err = c.Fact().List(as, app.FactListRequest_builder{Filters: []*app.FactFilter{app.FactFilter_builder{SubjectId: r.robot.GetId()}.Build()}}.Build())
	refused(app.FactService_List_FullMethodName, err)
	_, err = c.Fact().Get(as, app.FactGetRequest_builder{Ref: app.FactRef_builder{Id: got.facts[0].GetId()}.Build()}.Build())
	refused(app.FactService_Get_FullMethodName, err)
	_, err = c.Access().List(as, app.AccessListRequest_builder{Filters: []*app.AccessFilter{app.AccessFilter_builder{TenantId: r.Tenant.Bytes()}.Build()}}.Build())
	refused(app.AccessService_List_FullMethodName, err)
	_, err = c.Access().Get(as, app.AccessGetRequest_builder{Ref: app.AccessRef_builder{Id: got.access[0].GetId()}.Build()}.Build())
	refused(app.AccessService_Get_FullMethodName, err)

	// And the rest of the app is as it was: the robot is the relations'
	// refusal, not the policy's.
	_, err = c.Robot().Get(as, app.RobotGetRequest_builder{Ref: r.robot.Ref()}.Build())
	unread(t, err)
}

// TestAHistoryIsAnsweredToWhoeverMayReadItsSubject: the handler
// docs/guide/relationships.md shows, called for a holder the engine lets read
// the robot and for one it refuses. The first is answered the robot's
// history; the second the relations' refusal, and nothing of the past was
// read for it. The same handler without the Get answers the second the whole
// history, which is what the Get is there for.
func TestAHistoryIsAnsweredToWhoeverMayReadItsSubject(t *testing.T) {
	x := require.New(t)
	r, ctx := records(t)
	a := pdid.Id(r.robot.GetId())
	u := r.person(t, ctx, "u")

	e := pdtest.NewEngine(t).RefuseWith(func(q relation.Query, v relation.Item) bool {
		return q.Frame.Actor == u && v.Object == a
	})
	g, err := pd.NewRelations(e, relation.Options{Entities: []string{"app.Robot"}})
	x.NoError(err)
	r.Walled = walledWith(t, r.built, g)
	sink, ok := app.Find[pd.Sink](r.Walled)
	x.True(ok)
	s := &pastReads{Store: r.pastOf(t, r.Drv)}

	lines, err := robotHistory(r.as(ctx), sink, s, r.robot.Ref())
	x.NoError(err)
	x.Positive(s.n.Load())
	x.Len(lines, 2, "the event about it, and the fact of its alias")
	answered := lines

	s.n.Store(0)
	refused := frame.Into(ctx, frame.New(u, r.Tenant, frame.Whole()).WithScope(frame.Only(r.Tenant)))
	_, err = robotHistory(refused, sink, s, r.robot.Ref())
	unread(t, err)
	x.Zero(s.n.Load(), "the past was read for a caller refused the robot")

	lines, err = robotHistoryUnasked(refused, s, r.robot.Ref())
	x.NoError(err)
	x.Positive(s.n.Load())
	x.Len(lines, len(answered), "a history that does not read its subject first answers it to whoever asks")
	for i := range lines {
		x.Equal(answered[i].At, lines[i].At)
	}
}
