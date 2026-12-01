package cmd_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	v1 "github.com/authzed/authzed-go/proto/authzed/api/v1"
	"github.com/lesomnus/protobuf-patch/patch"
	"github.com/lesomnus/z"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/relation"
	"github.com/lesomnus/payday/relation/relationspicedb"
	"github.com/lesomnus/payday/resource"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/server/bare"
	"github.com/lesomnus/payday/internal/apptest/server/core"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// The SpiceDB adapter under this app's whole served stack, against a running
// SpiceDB (payday#342): a request over a connection, through authentication,
// the gate, the wall and the generated sink's decisions, to a Guard made by
// `pd.NewRelations` with this app's own `pd.RelationNames`, to the adapter,
// to the engine, and back. The adapter's own tests prove it against names and
// a Guard built by hand; what only this proves is that what this app
// generates and what the adapter asks meet in an engine.
//
// The engine is `spicedb serve-testing`, at the `host:port` PDTEST_SPICEDB
// names -- `scripts/with-spicedb.sh` starts one -- and every test skips
// without it, as the adapter's engine tests do. Each test presents a token
// of its own, and that server keeps a datastore for each token, so each
// writes its schema and its tuples into a SpiceDB nobody else sees. The
// tuples are written here, through the engine's client, as an app writes
// them: the adapter and payday write none.
//
// What is said of a refusal is the Guard's words, the only ones a caller can
// tell answers apart by. A refused read is [relation.IsUnread]; a refused
// write is spiceRefusedWrite, which the relations package keeps unexported.

// spiceRefusedWrite is what a write the relations refuse is answered with,
// `relation.refused`: the one PermissionDenied that is not [relation.IsUnread].
const spiceRefusedWrite = "relations: this caller may not make this write"

// spiceEntities are the entities the Guard decides here: a set and the rows
// in it, and a row that hangs from one of those -- everything the schema
// gives a robot's world. The tenant and the holder are not among them, so
// that authentication, which reads a holder, and the gate's read of a
// tenant are what they are with no engine at all.
var spiceEntities = []string{"app.Robot", "app.Cell", "app.Joint"}

// spiceBearer is the token a call presents, which is all serve-testing reads
// of one.
type spiceBearer string

func (b spiceBearer) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	return map[string]string{"authorization": "Bearer " + string(b)}, nil
}
func (spiceBearer) RequireTransportSecurity() bool { return false }

// spiceEngine is one test's SpiceDB, with a schema written. typeOf is what a
// default type is in that schema: itself, unless a test wrote it otherwise.
type spiceEngine struct {
	t      *testing.T
	conn   *grpc.ClientConn
	typeOf func(string) string
	v1.PermissionsServiceClient
}

func spiceDB(t *testing.T, sch string) *spiceEngine {
	t.Helper()
	addr := os.Getenv("PDTEST_SPICEDB")
	if addr == "" {
		t.Skip("no SpiceDB; PDTEST_SPICEDB=host:port of `spicedb serve-testing`, or ./scripts/with-spicedb.sh")
	}
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	conn, err := grpc.NewClient(addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithPerRPCCredentials(spiceBearer(t.Name()+"-"+hex.EncodeToString(b))),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err = v1.NewSchemaServiceClient(conn).WriteSchema(ctx, &v1.WriteSchemaRequest{Schema: sch})
	require.NoError(t, err)
	return &spiceEngine{t: t, conn: conn, typeOf: func(v string) string { return v }, PermissionsServiceClient: v1.NewPermissionsServiceClient(conn)}
}

// spiceTuple is `type:id#relation@type:id`, in the default types.
type spiceTuple struct {
	resource string
	id       pdid.Id
	relation string
	subject  string
	sid      pdid.Id
}

func (e *spiceEngine) update(op v1.RelationshipUpdate_Operation, ts ...spiceTuple) {
	e.t.Helper()
	u := []*v1.RelationshipUpdate{}
	for _, v := range ts {
		u = append(u, &v1.RelationshipUpdate{Operation: op, Relationship: &v1.Relationship{
			Resource: &v1.ObjectReference{ObjectType: e.typeOf(v.resource), ObjectId: v.id.String()},
			Relation: v.relation,
			Subject:  &v1.SubjectReference{Object: &v1.ObjectReference{ObjectType: e.typeOf(v.subject), ObjectId: v.sid.String()}},
		}})
	}
	_, err := e.WriteRelationships(context.Background(), &v1.WriteRelationshipsRequest{Updates: u})
	require.NoError(e.t, err)
}

func (e *spiceEngine) write(ts ...spiceTuple) { e.update(v1.RelationshipUpdate_OPERATION_TOUCH, ts...) }
func (e *spiceEngine) remove(ts ...spiceTuple) {
	e.update(v1.RelationshipUpdate_OPERATION_DELETE, ts...)
}

// spiceCounted is the adapter's client, counted: how many items each
// CheckBulkPermissions carried, and how many LookupResources were asked --
// the engine's round trips, which is what a claim about cost is about.
type spiceCounted struct {
	relationspicedb.Client
	mu      sync.Mutex
	checks  []int
	lookups int
}

func (c *spiceCounted) CheckBulkPermissions(ctx context.Context, in *v1.CheckBulkPermissionsRequest, opts ...grpc.CallOption) (*v1.CheckBulkPermissionsResponse, error) {
	c.mu.Lock()
	c.checks = append(c.checks, len(in.GetItems()))
	c.mu.Unlock()
	return c.Client.CheckBulkPermissions(ctx, in, opts...)
}

func (c *spiceCounted) LookupResources(ctx context.Context, in *v1.LookupResourcesRequest, opts ...grpc.CallOption) (grpc.ServerStreamingClient[v1.LookupResourcesResponse], error) {
	c.mu.Lock()
	c.lookups++
	c.mu.Unlock()
	return c.Client.LookupResources(ctx, in, opts...)
}

// take is what was asked since the last take, and forgets it.
func (c *spiceCounted) take() (checks []int, lookups int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	checks, lookups = c.checks, c.lookups
	c.checks, c.lookups = nil, 0
	return checks, lookups
}

// spiceRelations is how an app installs the adapter, the three lines the
// guide gives, and nothing else: whatever refuses to start here refuses to
// start an app.
func spiceRelations(c relationspicedb.Client, o relationspicedb.Options, ro relation.Options) (*relation.Guard, error) {
	adapter, err := relationspicedb.New(c, o)
	if err != nil {
		return nil, err
	}
	return pd.NewRelations(adapter, ro)
}

// spiceStack is the walled stack [cmd.Build] makes -- its recorders, its
// layers in its order -- with `g` installed on the walled sink. cmd.Build has
// no place for a Guard, and putting one there is not this change's; so it is
// stacked again here, all but the diagnostic interceptor `pd.InterceptBuild`
// carries, which decides nothing.
func spiceStack(t *testing.T, b *built, g *relation.Guard) app.Server {
	t.Helper()
	rec := bare.Recorders{
		pd.Recorder(b.Contents),
		pd.ResourceRecorder(b.Watch, false, nil, resource.RecorderOptions{}),
		pd.AccessRecorder(),
	}
	walled, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()), bare.WithRecorder(rec), bare.WithScope(pd.Wall()))
	require.NoError(t, err)
	stack, err := app.Build(walled.WithWatch(b.Watch).WithRelations(g),
		core.Build(b.Drv, b.Contents),
		pd.AuditBuild(),
		pd.SecretBuild(),
		pd.GateBuild())
	require.NoError(t, err)
	return stack
}

// spiceServed is the app served with the adapter installed: `stack` in
// process, `client` over a connection, and the engine's round trips counted.
type spiceServed struct {
	*built
	ctx     context.Context
	guard   *relation.Guard
	counted *spiceCounted
	stack   app.Server
	conn    *grpc.ClientConn
	client  app.Client
}

func spiceServe(t *testing.T, b *built, ctx context.Context, c relationspicedb.Client, o relationspicedb.Options, ro relation.Options) *spiceServed {
	t.Helper()
	if ro.Entities == nil {
		ro.Entities = spiceEntities
	}
	counted := &spiceCounted{Client: c}
	g, err := spiceRelations(counted, o, ro)
	require.NoError(t, err)
	s := &spiceServed{built: b, ctx: ctx, guard: g, counted: counted, stack: spiceStack(t, b, g)}
	b.Walled = s.stack
	s.conn = pdtest.Serve(t, b.grpc(t, pdtest.Logging(t)))
	s.client = app.NewClient(s.conn)
	return s
}

// as is a call from the holder of that alias in acme, over the connection:
// a credential, which authentication turns into a frame.
func (s *spiceServed) as(alias string) context.Context {
	return auth.PlainProvider("@acme/" + alias).Provide(s.ctx)
}

// spiceWorld is acme with a cell, a second cell and a robot in the first,
// and holders in each role the schema has:
//
//	owner     owns the robot
//	viewer    views the cell, so reads what is in it
//	operator  operates the cell: adds robots to it, patches them
//	stranger  has nothing
//	admin     the tenant's admin -- the holder `build` made
type spiceWorld struct {
	*spiceServed
	engine *spiceEngine

	cell, other, robot                       pdid.Id
	owner, viewer, operator, stranger, admin pdid.Id
}

// spiceWorldOf is a world in `e`, served with the adapter on `o`.
func spiceWorldOf(t *testing.T, e *spiceEngine, o relationspicedb.Options, ro relation.Options) *spiceWorld {
	t.Helper()
	b, ctx := build(t)
	w := &spiceWorld{engine: e, admin: b.Holder}
	w.cell = spiceCell(t, b, ctx, b.Tenant, "bay")
	w.other = spiceCell(t, b, ctx, b.Tenant, "hall")
	w.robot = spiceRobot(t, b, ctx, b.Tenant, w.cell, "arm")
	w.owner = spiceHolder(t, b, ctx, b.Tenant, "owner")
	w.viewer = spiceHolder(t, b, ctx, b.Tenant, "viewer")
	w.operator = spiceHolder(t, b, ctx, b.Tenant, "operator")
	w.stranger = spiceHolder(t, b, ctx, b.Tenant, "stranger")
	e.write(
		spiceTuple{"tenant", b.Tenant, "admin", "holder", w.admin},
		spiceTuple{"cell", w.cell, "tenant", "tenant", b.Tenant},
		spiceTuple{"cell", w.other, "tenant", "tenant", b.Tenant},
		spiceTuple{"robot", w.robot, "cell", "cell", w.cell},
		spiceTuple{"robot", w.robot, "owner", "holder", w.owner},
		spiceTuple{"cell", w.cell, "viewer", "holder", w.viewer},
		spiceTuple{"cell", w.cell, "operator", "holder", w.operator},
	)
	w.spiceServed = spiceServe(t, b, ctx, e, o, ro)
	return w
}

// spiceDefault is the adapter with nothing overridden: the names this app
// generated, as an app that says nothing has them.
func spiceDefault() relationspicedb.Options {
	return relationspicedb.Options{Names: pd.RelationNames}
}

func spiceId(t *testing.T, b []byte) pdid.Id {
	t.Helper()
	id, err := pdid.From(b)
	require.NoError(t, err)
	return id
}

// The rows are made through Ungated, as a deployment's own work is: the
// engine has not been told of them yet, and what is under test is what a
// caller is answered once it has.

func spiceCell(t *testing.T, b *built, ctx context.Context, tenant pdid.Id, alias string) pdid.Id {
	t.Helper()
	v, err := b.Ungated.Cell().Add(ctx, app.CellAddRequest_builder{Tenant: app.TenantRef_builder{Id: tenant.Bytes()}.Build(), Alias: alias}.Build())
	require.NoError(t, err)
	return spiceId(t, v.GetId())
}

// spiceRobot is a robot of `tenant`, in `cell` unless it is zero.
func spiceRobot(t *testing.T, b *built, ctx context.Context, tenant, cell pdid.Id, alias string) pdid.Id {
	t.Helper()
	req := app.RobotAddRequest_builder{Tenant: app.TenantRef_builder{Id: tenant.Bytes()}.Build(), Alias: alias}
	if !cell.IsZero() {
		req.Cell = app.CellRef_builder{Id: cell.Bytes()}.Build()
	}
	v, err := b.Ungated.Robot().Add(ctx, req.Build())
	require.NoError(t, err)
	return spiceId(t, v.GetId())
}

func spiceHolder(t *testing.T, b *built, ctx context.Context, tenant pdid.Id, alias string) pdid.Id {
	t.Helper()
	v, err := b.Ungated.Holder().Add(ctx, app.HolderAddRequest_builder{Tenant: app.TenantRef_builder{Id: tenant.Bytes()}.Build(), Alias: alias}.Build())
	require.NoError(t, err)
	return spiceId(t, v.GetId())
}

func spiceJoint(t *testing.T, b *built, ctx context.Context, robot pdid.Id, alias string) pdid.Id {
	t.Helper()
	v, err := b.Ungated.Joint().Add(ctx, app.JointAddRequest_builder{Robot: app.RobotRef_builder{Id: robot.Bytes()}.Build(), Alias: alias}.Build())
	require.NoError(t, err)
	return spiceId(t, v.GetId())
}

func spiceRef(id pdid.Id) *app.RobotRef { return app.RobotRef_builder{Id: id.Bytes()}.Build() }

func (s *spiceServed) get(ctx context.Context, id pdid.Id) (*app.Robot, error) {
	return s.client.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: spiceRef(id)}.Build())
}

// patch writes `keeper` into the robot, which nothing else here writes, so
// [spiceServed.keeper] says whether it was written.
func (s *spiceServed) patch(ctx context.Context, id pdid.Id, keeper string) error {
	_, err := s.client.Robot().Patch(ctx, app.RobotPatchRequest_builder{Ref: spiceRef(id), Keeper: z.Ptr(keeper), DateUpdatedForce: z.Ptr(true)}.Build())
	return err
}

func (s *spiceServed) keeper(t *testing.T, id pdid.Id) string {
	t.Helper()
	return s.Ent.Robot.GetX(s.ctx, uuid.UUID(id)).Keeper
}

// listed is every robot a List answers the caller, page by page at `size`,
// and how many pages that took.
func (s *spiceServed) listed(t *testing.T, ctx context.Context, size int32) (ids []pdid.Id, pages int) {
	t.Helper()
	after := ""
	for {
		res, err := s.client.Robot().List(ctx, app.RobotListRequest_builder{Size: size, After: after}.Build())
		require.NoError(t, err)
		pages++
		for _, v := range res.GetItems() {
			ids = append(ids, spiceId(t, v.GetId()))
		}
		if after = res.GetNext(); after == "" {
			return ids, pages
		}
		require.Less(t, pages, 100, "a List that never ends")
	}
}

func spiceUnread(t *testing.T, err error, msgAndArgs ...any) {
	t.Helper()
	require.True(t, relation.IsUnread(err), append([]any{"%v is not a refused read: ", err}, msgAndArgs...)...)
}

func spiceUnwritten(t *testing.T, err error, msgAndArgs ...any) {
	t.Helper()
	require.True(t, spiceExactly(status.New(codes.PermissionDenied, spiceRefusedWrite), err), append([]any{"%v is not a refused write: ", err}, msgAndArgs...)...)
}

// spiceExactly is whether `err` is `want` exactly: the code, the words, and
// nothing more in the status.
func spiceExactly(want *status.Status, err error) bool {
	got := status.Convert(err)
	return got.Code() == want.Code() && got.Message() == want.Message() && len(got.Details()) == 0
}

// TestSpiceDBAllowsAndRefusesThroughTheServedStack: a holder the engine has a
// tuple for reads and writes the row; one it has none for is refused the read
// by key, in the read's words, and is not shown it in a List; one that may
// read and not write is refused the write in the write's words, and nothing is
// written. Each call is one CheckBulkPermissions, however many questions it
// carries.
func TestSpiceDBAllowsAndRefusesThroughTheServedStack(t *testing.T) {
	x := require.New(t)
	w := spiceWorldOf(t, spiceDB(t, spiceSchema), spiceDefault(), relation.Options{})
	w.counted.take()

	got, err := w.get(w.as("owner"), w.robot)
	x.NoError(err)
	x.Equal("arm", got.GetAlias())
	checks, _ := w.counted.take()
	x.Equal([]int{1}, checks, "a Get is one request of one question")

	x.NoError(w.patch(w.as("owner"), w.robot, "the owner"))
	x.Equal("the owner", w.keeper(t, w.robot))
	checks, _ = w.counted.take()
	x.Len(checks, 1, "a Patch is one request, its read and its write in it")

	_, err = w.get(w.as("stranger"), w.robot)
	spiceUnread(t, err)
	_, err = w.get(w.as("stranger"), pdid.New(pd.RobotDomain))
	spiceUnread(t, err, "a key of no row is answered as a refused one")
	err = w.patch(w.as("stranger"), w.robot, "the stranger")
	spiceUnread(t, err, "a write of a row the caller may not read is refused as the read")
	x.Equal("the owner", w.keeper(t, w.robot))

	ids, _ := w.listed(t, w.as("stranger"), 10)
	x.Empty(ids)
	ids, _ = w.listed(t, w.as("owner"), 10)
	x.Equal([]pdid.Id{w.robot}, ids)

	// The viewer reads through the cell, and may not write.
	_, err = w.get(w.as("viewer"), w.robot)
	x.NoError(err)
	err = w.patch(w.as("viewer"), w.robot, "the viewer")
	spiceUnwritten(t, err)
	x.Equal("the owner", w.keeper(t, w.robot))
	_, err = w.client.Robot().Erase(w.as("viewer"), spiceRef(w.robot))
	spiceUnwritten(t, err)
	x.Nil(w.Ent.Robot.GetX(w.ctx, uuid.UUID(w.robot)).DateErased)
}

// TestSpiceDBInheritsThroughParents: what a holder may do to a cell it may do
// to the robots in it, and what it may do to a robot, to the joints hanging
// from it -- the schema's arrows, followed by the engine and asked of by the
// rows' own types.
func TestSpiceDBInheritsThroughParents(t *testing.T) {
	x := require.New(t)
	w := spiceWorldOf(t, spiceDB(t, spiceSchema), spiceDefault(), relation.Options{})
	more := spiceRobot(t, w.built, w.ctx, w.Tenant, w.cell, "leg")
	elsewhere := spiceRobot(t, w.built, w.ctx, w.Tenant, w.other, "wheel")
	w.engine.write(
		spiceTuple{"robot", more, "cell", "cell", w.cell},
		spiceTuple{"robot", elsewhere, "cell", "cell", w.other},
	)

	for _, id := range []pdid.Id{w.robot, more} {
		_, err := w.get(w.as("operator"), id)
		x.NoError(err, "an operator of its cell")
		x.NoError(w.patch(w.as("operator"), id, "the operator"))
	}
	_, err := w.get(w.as("operator"), elsewhere)
	spiceUnread(t, err, "a robot in a cell the operator has nothing to do with")
	_, err = w.get(w.as("owner"), more)
	spiceUnread(t, err, "owning one robot in a cell is nothing to another")

	// The admin of the tenant, two hops up: tenant -> cell -> robot.
	_, err = w.get(w.as("admin"), elsewhere)
	x.NoError(err)

	joint := spiceJoint(t, w.built, w.ctx, w.robot, "elbow")
	w.engine.write(spiceTuple{"joint", joint, "robot", "robot", w.robot})
	getJoint := func(ctx context.Context) error {
		_, err := w.client.Joint().Get(ctx, app.JointGetRequest_builder{Ref: app.JointRef_builder{Id: joint.Bytes()}.Build()}.Build())
		return err
	}
	patchJoint := func(ctx context.Context, alias string) error {
		_, err := w.client.Joint().Patch(ctx, app.JointPatchRequest_builder{Ref: app.JointRef_builder{Id: joint.Bytes()}.Build(), Alias: z.Ptr(alias)}.Build())
		return err
	}
	x.NoError(getJoint(w.as("owner")), "the robot's owner")
	x.NoError(getJoint(w.as("viewer")), "the viewer of the robot's cell, two hops up")
	spiceUnread(t, getJoint(w.as("stranger")))
	x.NoError(patchJoint(w.as("owner"), "wrist"))
	spiceUnwritten(t, patchJoint(w.as("viewer"), "knee"))
	x.Equal("wrist", w.Ent.Joint.GetX(w.ctx, uuid.UUID(joint)).Alias)
}

// TestSpiceDBListsExactlyWhatGetAllows: an open List is the set the engine
// says the caller may read and nothing else, paged to its end over more rows
// than a page, one LookupResources a page; every row it lists a Get allows,
// and every row a Get allows it lists. A caller who may read more than the
// Guard's bound is refused the List rather than shown part of it.
func TestSpiceDBListsExactlyWhatGetAllows(t *testing.T) {
	x := require.New(t)
	e := spiceDB(t, spiceSchema)
	w := spiceWorldOf(t, e, spiceDefault(), relation.Options{})

	readable := []pdid.Id{w.robot}
	all := []pdid.Id{w.robot}
	for i := range 8 {
		id := spiceRobot(t, w.built, w.ctx, w.Tenant, w.cell, "in-"+string(rune('a'+i)))
		e.write(spiceTuple{"robot", id, "cell", "cell", w.cell})
		readable = append(readable, id)
		all = append(all, id)
	}
	for i := range 3 {
		id := spiceRobot(t, w.built, w.ctx, w.Tenant, w.other, "out-"+string(rune('a'+i)))
		e.write(spiceTuple{"robot", id, "cell", "cell", w.other})
		all = append(all, id)
	}
	for i := range 2 {
		all = append(all, spiceRobot(t, w.built, w.ctx, w.Tenant, pdid.Nil, "loose-"+string(rune('a'+i))))
	}
	// Owned outright and in the other cell: listed by the one tuple.
	owned := all[len(all)-3]
	e.write(spiceTuple{"robot", owned, "owner", "holder", w.viewer})
	readable = append(readable, owned)

	w.counted.take()
	ids, pages := w.listed(t, w.as("viewer"), 4)
	x.ElementsMatch(readable, ids)
	x.Len(ids, len(readable), "a row listed twice")
	x.Greater(pages, 2, "more rows than a page, so more than one page")
	checks, lookups := w.counted.take()
	x.Equal(pages, lookups, "one lookup a page")
	x.Empty(checks, "an open List asks no Check")

	for _, id := range all {
		_, err := w.get(w.as("viewer"), id)
		if slices.Contains(readable, id) {
			x.NoError(err, "listed, and its Get refused")
		} else {
			spiceUnread(t, err, "not listed, and its Get allowed")
		}
	}

	t.Run("and more than the bound is refused, not cut short", func(t *testing.T) {
		s := spiceServe(t, w.built, w.ctx, e, spiceDefault(), relation.Options{Most: len(readable) - 1})
		_, err := s.client.Robot().List(s.as("viewer"), app.RobotListRequest_builder{Size: 4}.Build())
		require.Equal(t, codes.ResourceExhausted, status.Code(err), "%v", err)
		ids, _ := s.listed(t, s.as("owner"), 4)
		require.Equal(t, []pdid.Id{w.robot}, ids, "a caller under the bound is listed as before")
	})
}

// TestSpiceDBDecidesAddsAndMovesByTheParent, through the generated RPCs: a
// robot added in a cell is `add_robot` on the cell, and in no cell on the
// tenant; one added in a cell that does not exist, or in another tenant's
// cell, is refused and nothing is written; a Patch moving one is `add_robot`
// on the cell it moves to; and a joint added to a robot is `add_joint` on the
// robot.
func TestSpiceDBDecidesAddsAndMovesByTheParent(t *testing.T) {
	x := require.New(t)
	e := spiceDB(t, spiceSchema)
	w := spiceWorldOf(t, e, spiceDefault(), relation.Options{})
	robots := func() int { return w.Ent.Robot.Query().CountX(w.ctx) }
	acme := app.TenantRef_builder{Id: w.Tenant.Bytes()}.Build()
	add := func(ctx context.Context, alias string, cell pdid.Id) (pdid.Id, error) {
		req := app.RobotAddRequest_builder{Tenant: acme, Alias: alias}
		if !cell.IsZero() {
			req.Cell = app.CellRef_builder{Id: cell.Bytes()}.Build()
		}
		v, err := w.client.Robot().Add(ctx, req.Build())
		if err != nil {
			return pdid.Nil, err
		}
		return spiceId(t, v.GetId()), nil
	}

	w.counted.take()
	id, err := add(w.as("operator"), "added", w.cell)
	x.NoError(err, "an operator of the cell")
	x.Equal(w.cell, pdid.Id(w.Ent.Robot.GetX(w.ctx, uuid.UUID(id)).QueryCell().OnlyIdX(w.ctx)), "in the cell it named")
	// Two Guard calls, each one request: the gate reads the cell the Add
	// names through the sink's Get, and then the sink asks the Add.
	checks, _ := w.counted.take()
	x.Equal([]int{1, 1}, checks)

	n := robots()
	_, err = add(w.as("viewer"), "viewed", w.cell)
	spiceUnwritten(t, err, "a viewer adds nothing")
	_, err = add(w.as("operator"), "loose", pdid.Nil)
	spiceUnwritten(t, err, "an operator of a cell is no admin of the tenant")
	x.Equal(n, robots())

	_, err = add(w.as("admin"), "loose", pdid.Nil)
	x.NoError(err, "in no cell, the tenant's admin")
	n = robots()

	t.Run("in a cell there is not", func(t *testing.T) {
		// The engine is told of it, so that what refuses it is not the
		// engine: the wall finds no cell, and does not fall through to the
		// tenant the admin may add under.
		absent := pdid.New(pd.CellDomain)
		e.write(spiceTuple{"cell", absent, "tenant", "tenant", w.Tenant}, spiceTuple{"cell", absent, "operator", "holder", w.admin})
		_, err := add(w.as("admin"), "nowhere", absent)
		require.Equal(t, codes.NotFound, status.Code(err), "%v", err)

		// And untold, the engine refuses its read first.
		_, err = add(w.as("admin"), "nowhere", pdid.New(pd.CellDomain))
		spiceUnread(t, err)
		require.Equal(t, n, robots())
	})

	t.Run("in another tenant's cell", func(t *testing.T) {
		other, err := w.Ungated.Tenant().Add(w.ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
		require.NoError(t, err)
		theirs := spiceCell(t, w.built, w.ctx, spiceId(t, other.GetId()), "theirs")
		e.write(spiceTuple{"cell", theirs, "operator", "holder", w.operator})
		_, err = add(w.as("operator"), "trespass", theirs)
		require.Equal(t, codes.NotFound, status.Code(err), "the wall's answer, though the engine would allow it: %v", err)
		require.Equal(t, n, robots())
	})

	t.Run("and a move by where it goes", func(t *testing.T) {
		move := func(ctx context.Context, cell pdid.Id) error {
			_, err := w.client.Robot().Patch(ctx, app.RobotPatchRequest_builder{Ref: spiceRef(w.robot), Cell: app.CellRef_builder{Id: cell.Bytes()}.Build(), DateUpdatedForce: z.Ptr(true)}.Build())
			return err
		}
		cellOf := func() pdid.Id {
			return pdid.Id(w.Ent.Robot.GetX(w.ctx, uuid.UUID(w.robot)).QueryCell().OnlyIdX(w.ctx))
		}
		// The owner may patch the robot, and has no say over the other cell.
		e.write(spiceTuple{"cell", w.other, "viewer", "holder", w.owner})
		spiceUnwritten(t, move(w.as("owner"), w.other))
		require.Equal(t, w.cell, cellOf())
		e.write(spiceTuple{"cell", w.other, "operator", "holder", w.owner})
		require.NoError(t, move(w.as("owner"), w.other))
		require.Equal(t, w.other, cellOf())
	})

	t.Run("and a joint by its robot", func(t *testing.T) {
		joints := func() int { return w.Ent.Joint.Query().CountX(w.ctx) }
		jointOn := func(ctx context.Context, alias string) error {
			_, err := w.client.Joint().Add(ctx, app.JointAddRequest_builder{Robot: spiceRef(w.robot), Alias: alias}.Build())
			return err
		}
		j := joints()
		spiceUnwritten(t, jointOn(w.as("viewer"), "viewed"), "reading a robot is not adding to it")
		require.Equal(t, j, joints())
		require.NoError(t, jointOn(w.as("owner"), "elbow"))
		require.Equal(t, j+1, joints())
	})
}

// TestSpiceDBDecidesTakingARobotOutOfItsCellByTheRobot, through the generated
// RPCs: a Patch that clears the robot's cell, and an Apply whose document
// removes it, are `clear_cell` on the robot beside its `patch`. Its owner, who
// may patch it, may not take it out, and nothing is written; an operator of
// its cell may. A schema without `clear_cell` closes such a write
// Unavailable, and leaves a Patch that clears nothing as it was.
func TestSpiceDBDecidesTakingARobotOutOfItsCellByTheRobot(t *testing.T) {
	e := spiceDB(t, spiceSchema)
	w := spiceWorldOf(t, e, spiceDefault(), relation.Options{})
	e.write(spiceTuple{"robot", w.robot, "tenant", "tenant", w.Tenant})
	cellOf := func() pdid.Id {
		return pdid.Id(w.Ent.Robot.GetX(w.ctx, uuid.UUID(w.robot)).CellId)
	}
	back := func(t *testing.T) {
		_, err := w.Ungated.Robot().Patch(w.ctx, app.RobotPatchRequest_builder{Ref: spiceRef(w.robot), Cell: app.CellRef_builder{Id: w.cell.Bytes()}.Build(), DateUpdatedForce: z.Ptr(true)}.Build())
		require.NoError(t, err)
	}
	takes := map[string]func(ctx context.Context) error{
		"Patch": func(ctx context.Context) error {
			_, err := w.client.Robot().Patch(ctx, app.RobotPatchRequest_builder{Ref: spiceRef(w.robot), CellNull: z.Ptr(true), DateUpdatedForce: z.Ptr(true)}.Build())
			return err
		},
		"Apply": func(ctx context.Context) error {
			_, err := w.client.Robot().Apply(ctx, app.RobotApplyRequest_builder{Ref: spiceRef(w.robot), Patch: patch.MustNewUntyped(patch.Target(patch.Name("cell")).Remove())}.Build())
			return err
		},
	}
	for verb, take := range takes {
		t.Run(verb, func(t *testing.T) {
			x := require.New(t)
			x.NoError(w.patch(w.as("owner"), w.robot, "the owner"), "the owner may patch it")
			spiceUnwritten(t, take(w.as("owner")), "and not take it out of its cell")
			x.Equal(w.cell, cellOf())

			w.counted.take()
			x.NoError(take(w.as("operator")), "an operator of its cell")
			x.True(cellOf().IsZero(), "taken out of its cell")
			checks, _ := w.counted.take()
			x.Contains(checks, 3, "the read, the patch and the clear, in one request: %v", checks)
			back(t)

			x.NoError(take(w.as("admin")), "an admin of its tenant")
			x.True(cellOf().IsZero())
			back(t)
		})
	}

	t.Run("and a schema without clear_cell", func(t *testing.T) {
		lacking := strings.Replace(spiceSchema, "\tpermission clear_cell = cell->operator + tenant->admin\n", "", 1)
		require.NotEqual(t, spiceSchema, lacking)
		w := spiceWorldOf(t, spiceDB(t, lacking), spiceDefault(), relation.Options{})
		for verb, take := range map[string]func(ctx context.Context) error{
			"Patch": func(ctx context.Context) error {
				_, err := w.client.Robot().Patch(ctx, app.RobotPatchRequest_builder{Ref: spiceRef(w.robot), CellNull: z.Ptr(true), DateUpdatedForce: z.Ptr(true)}.Build())
				return err
			},
			"Apply": func(ctx context.Context) error {
				_, err := w.client.Robot().Apply(ctx, app.RobotApplyRequest_builder{Ref: spiceRef(w.robot), Patch: patch.MustNewUntyped(patch.Target(patch.Name("cell")).Remove())}.Build())
				return err
			},
		} {
			err := take(w.as("operator"))
			require.Equal(t, codes.Unavailable, status.Code(err), "%s: %v", verb, err)
			require.Equal(t, w.cell, pdid.Id(w.Ent.Robot.GetX(w.ctx, uuid.UUID(w.robot)).CellId))
		}
		require.NoError(t, w.patch(w.as("operator"), w.robot, "the operator"), "a Patch that clears nothing")
	})
}

// TestSpiceDBSeesARevocationOnTheNextRequest: under the default consistency a
// tuple deleted is seen by the very next request, a read's and a write's,
// many times over -- a stale answer is a race, and one try may miss it. Read
// at MinimizeLatency, what the next read says is the engine's timing, and is
// said rather than asserted; a write is never asked that way.
func TestSpiceDBSeesARevocationOnTheNextRequest(t *testing.T) {
	x := require.New(t)
	e := spiceDB(t, spiceSchema)
	w := spiceWorldOf(t, e, spiceDefault(), relation.Options{})
	viewing := spiceTuple{"cell", w.cell, "viewer", "holder", w.stranger}
	operating := spiceTuple{"cell", w.cell, "operator", "holder", w.stranger}

	for i := range 10 {
		e.write(viewing, operating)
		_, err := w.get(w.as("stranger"), w.robot)
		x.NoError(err)
		x.NoError(w.patch(w.as("stranger"), w.robot, "kept"))

		e.remove(operating)
		x.NoError(w.patch(w.as("owner"), w.robot, "the owner"))
		spiceUnwritten(t, w.patch(w.as("stranger"), w.robot, "revoked"), "round %d: a revoked write", i)
		x.Equal("the owner", w.keeper(t, w.robot))

		e.remove(viewing)
		_, err = w.get(w.as("stranger"), w.robot)
		spiceUnread(t, err, "round %d: a revoked read", i)
		ids, _ := w.listed(t, w.as("stranger"), 10)
		x.Empty(ids, "round %d: a revoked List", i)
	}

	t.Run("minimizing latency", func(t *testing.T) {
		o := spiceDefault()
		o.Reads = relationspicedb.MinimizeLatency
		s := spiceServe(t, w.built, w.ctx, e, o, relation.Options{})

		// A read may be answered from before the grant as well as from
		// before the revocation -- the first version of this required the
		// grant seen, and failed two runs in eight -- so both are counted.
		// A Patch is one request with its read in it, and a request with a
		// write in it is fully consistent: it sees each change at once,
		// either way.
		staleYes, staleNo := 0, 0
		for i := range 10 {
			e.write(viewing, operating)
			if _, err := s.get(s.as("stranger"), w.robot); err != nil {
				staleNo++
			}
			require.NoError(t, s.patch(s.as("stranger"), w.robot, "granted"), "round %d: a write right after the grant", i)

			e.remove(viewing, operating)
			if _, err := s.get(s.as("stranger"), w.robot); err == nil {
				staleYes++
			}
			require.NoError(t, s.patch(s.as("owner"), w.robot, "the owner"))
			spiceUnread(t, s.patch(s.as("stranger"), w.robot, "stale"), "round %d: a write right after the revocation", i)
			require.Equal(t, "the owner", s.keeper(t, w.robot))
		}
		t.Logf("minimize_latency, in 10 rounds: a Get right after the grant refused %d times, one right after the revocation allowed %d times", staleNo, staleYes)
	})
}

// TestSpiceDBComesAfterTheWall: a tuple that grants a holder of acme a robot
// of another tenant shows it nothing. The engine allows the read, so a Get
// by key is the wall's NotFound, a write the same and unwritten; and no List
// shows it, though the engine lists it.
func TestSpiceDBComesAfterTheWall(t *testing.T) {
	x := require.New(t)
	e := spiceDB(t, spiceSchema)
	w := spiceWorldOf(t, e, spiceDefault(), relation.Options{})
	other, err := w.Ungated.Tenant().Add(w.ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	x.NoError(err)
	tenant := spiceId(t, other.GetId())
	cell := spiceCell(t, w.built, w.ctx, tenant, "theirs")
	theirs := spiceRobot(t, w.built, w.ctx, tenant, cell, "theirs")
	e.write(
		spiceTuple{"cell", cell, "tenant", "tenant", tenant},
		spiceTuple{"robot", theirs, "cell", "cell", cell},
		spiceTuple{"robot", theirs, "owner", "holder", w.owner},
		spiceTuple{"cell", cell, "viewer", "holder", w.owner},
	)

	// The engine does allow it, which is what makes the rest mean anything.
	allowed, err := w.guard.Check(frame.Into(w.ctx, frame.New(w.owner, w.Tenant, frame.Whole())), app.RobotService_Get_FullMethodName,
		[]relation.Item{{Action: relation.Read, Entity: "app.Robot", Object: theirs}})
	x.NoError(err)
	x.Equal([]bool{true}, allowed)

	_, err = w.get(w.as("owner"), theirs)
	x.Equal(codes.NotFound, status.Code(err), "%v", err)
	x.Equal(codes.NotFound, status.Code(w.patch(w.as("owner"), theirs, "trespass")))
	x.Empty(w.Ent.Robot.GetX(w.ctx, uuid.UUID(theirs)).Keeper)
	_, err = w.client.Cell().Get(w.as("owner"), app.CellGetRequest_builder{Ref: app.CellRef_builder{Id: cell.Bytes()}.Build()}.Build())
	x.Equal(codes.NotFound, status.Code(err), "%v", err)

	ids, _ := w.listed(t, w.as("owner"), 10)
	x.Equal([]pdid.Id{w.robot}, ids)
}

// TestSpiceDBDownClosesOnlyWhatItDecides: with the engine not answering --
// never there, or its connection closed under a running app -- every read and
// write of an entity the Guard decides is Unavailable and nothing is written,
// while authentication, and the entities it does not decide, answer as they
// do with no engine at all.
func TestSpiceDBDownClosesOnlyWhatItDecides(t *testing.T) {
	try := func(t *testing.T, s *spiceServed, robot pdid.Id) {
		x := require.New(t)
		robots := s.Ent.Robot.Query().CountX(s.ctx)
		unavailable := func(err error, what string) {
			t.Helper()
			x.Equal(codes.Unavailable, status.Code(err), "%s: %v", what, err)
		}
		_, err := s.get(s.as("owner"), robot)
		unavailable(err, "Get")
		_, err = s.client.Robot().List(s.as("owner"), app.RobotListRequest_builder{}.Build())
		unavailable(err, "List")
		unavailable(s.patch(s.as("owner"), robot, "down"), "Patch")
		_, err = s.client.Robot().Erase(s.as("owner"), spiceRef(robot))
		unavailable(err, "Erase")
		_, err = s.client.Robot().Add(s.as("admin"), app.RobotAddRequest_builder{Tenant: app.TenantRef_builder{Id: s.Tenant.Bytes()}.Build(), Alias: "down"}.Build())
		unavailable(err, "Add")
		x.Equal(robots, s.Ent.Robot.Query().CountX(s.ctx), "a robot was added")
		v := s.Ent.Robot.GetX(s.ctx, uuid.UUID(robot))
		x.Empty(v.Keeper, "a robot was written")
		x.Nil(v.DateErased, "a robot was erased")

		// Authenticated -- the credential read, its holder resolved -- and
		// answered, by entities the engine is not asked about.
		me, err := s.client.Holder().Get(s.as("owner"), app.HolderGetRequest_builder{Ref: app.HolderRef_builder{Slug: app.HolderRefBySlug_builder{
			Tenant: app.TenantRef_builder{Id: s.Tenant.Bytes()}.Build(), Alias: z.Ptr("owner"),
		}.Build()}.Build()}.Build())
		x.NoError(err)
		_, err = s.client.Holder().Patch(s.as("owner"), app.HolderPatchRequest_builder{Ref: app.HolderRef_builder{Id: me.GetId()}.Build(), Name: z.Ptr("still here"), DateUpdatedForce: z.Ptr(true)}.Build())
		x.NoError(err)
		_, err = s.client.Tenant().Get(s.as("owner"), app.TenantGetRequest_builder{Ref: app.TenantRef_builder{Id: s.Tenant.Bytes()}.Build()}.Build())
		x.NoError(err)
	}

	t.Run("never there", func(t *testing.T) {
		// Skipped as the rest are: the stack is tried against an engine, and
		// a run with none says nothing of one.
		spiceDB(t, spiceSchema)
		l, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		dead := l.Addr().String()
		require.NoError(t, l.Close())
		conn, err := grpc.NewClient(dead, grpc.WithTransportCredentials(insecure.NewCredentials()))
		require.NoError(t, err)
		t.Cleanup(func() { _ = conn.Close() })

		b, ctx := build(t)
		spiceHolder(t, b, ctx, b.Tenant, "owner")
		robot := spiceRobot(t, b, ctx, b.Tenant, pdid.Nil, "arm")
		try(t, spiceServe(t, b, ctx, v1.NewPermissionsServiceClient(conn), spiceDefault(), relation.Options{}), robot)
	})

	t.Run("gone away", func(t *testing.T) {
		e := spiceDB(t, spiceSchema)
		w := spiceWorldOf(t, e, spiceDefault(), relation.Options{})
		_, err := w.get(w.as("owner"), w.robot)
		require.NoError(t, err, "answering before")
		require.NoError(t, e.conn.Close())
		try(t, w.spiceServed, w.robot)
	})
}

// TestSpiceDBAsksBothPartiesOfARepresentedCall: a device calling for a person
// is allowed what both may do, asked in one request; delegated, what the
// person may.
//
// This app has nothing that makes such a call over a connection: its
// resolver is `cmd.Resolver`, with no `auth.Represent` verifier in front of
// it, so no credential can name a person it represents. So the call is made
// in process, into the same served stack -- the gate, the wall, the sink, the
// Guard, the adapter, the engine -- with the frame such a verifier answers:
// the person the actor, the device its Caller, and Delegated when the
// verifier holds a delegation.
func TestSpiceDBAsksBothPartiesOfARepresentedCall(t *testing.T) {
	x := require.New(t)
	e := spiceDB(t, spiceSchema)
	w := spiceWorldOf(t, e, spiceDefault(), relation.Options{})
	device := spiceHolder(t, w.built, w.ctx, w.Tenant, "device")
	represented := func(person pdid.Id, delegated bool) context.Context {
		f := frame.New(person, w.Tenant, frame.Whole()).WithScope(frame.Only(w.Tenant))
		f.Caller = &frame.Principal{Actor: device, Tenant: w.Tenant}
		f.Delegated = delegated
		return frame.Into(w.ctx, f)
	}
	get := func(ctx context.Context) error {
		_, err := w.stack.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: spiceRef(w.robot)}.Build())
		return err
	}

	w.counted.take()
	spiceUnread(t, get(represented(w.owner, false)), "the device may not")
	checks, _ := w.counted.take()
	x.Equal([]int{2}, checks, "one request, the person's question and the device's")

	x.NoError(get(represented(w.owner, true)), "delegated, the person alone")
	checks, _ = w.counted.take()
	x.Equal([]int{1}, checks)
	spiceUnread(t, get(represented(w.stranger, true)), "delegated by a person who may not")

	e.write(spiceTuple{"cell", w.cell, "viewer", "holder", device})
	x.NoError(get(represented(w.owner, false)))
	spiceUnread(t, get(represented(w.stranger, false)), "the person may not")

	// And a write, by the same rule: the viewer device may read and not patch.
	patch := func(ctx context.Context) error {
		_, err := w.stack.Robot().Patch(ctx, app.RobotPatchRequest_builder{Ref: spiceRef(w.robot), Keeper: z.Ptr("represented"), DateUpdatedForce: z.Ptr(true)}.Build())
		return err
	}
	spiceUnwritten(t, patch(represented(w.owner, false)))
	x.Empty(w.keeper(t, w.robot))
	x.NoError(patch(represented(w.owner, true)))
	x.Equal("represented", w.keeper(t, w.robot))
}

// TestSpiceDBUnderAPrefixAndAType: the same app, with every type under a
// prefix and the robot's renamed, against a schema written in those names --
// and the adapter in the default names against that schema answers nothing,
// Unavailable, rather than no.
func TestSpiceDBUnderAPrefixAndAType(t *testing.T) {
	x := require.New(t)
	sch := strings.NewReplacer(
		"definition robot", "definition apptest/bot",
		": robot", ": apptest/bot",
		"add_robot", "add_bot",
		"definition ", "definition apptest/",
		": ", ": apptest/",
	).Replace(spiceSchema)
	e := spiceDB(t, sch)
	e.typeOf = func(v string) string {
		if v == "robot" {
			v = "bot"
		}
		return "apptest/" + v
	}
	o := spiceDefault()
	o.Prefix = "apptest"
	o.Types = map[string]string{"app.Robot": "bot"}
	w := spiceWorldOf(t, e, o, relation.Options{})

	_, err := w.get(w.as("owner"), w.robot)
	x.NoError(err)
	_, err = w.get(w.as("stranger"), w.robot)
	spiceUnread(t, err)
	ids, _ := w.listed(t, w.as("viewer"), 10)
	x.Equal([]pdid.Id{w.robot}, ids)
	_, err = w.client.Robot().Add(w.as("operator"), app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: w.Tenant.Bytes()}.Build(), Cell: app.CellRef_builder{Id: w.cell.Bytes()}.Build(), Alias: "added",
	}.Build())
	x.NoError(err, "apptest/cell#add_bot")
	_, err = w.client.Joint().Add(w.as("owner"), app.JointAddRequest_builder{Robot: spiceRef(w.robot), Alias: "elbow"}.Build())
	x.NoError(err, "apptest/bot#add_joint")

	s := spiceServe(t, w.built, w.ctx, e, spiceDefault(), relation.Options{})
	_, err = s.get(s.as("owner"), w.robot)
	x.Equal(codes.Unavailable, status.Code(err), "%v", err)
}

// spiceNever is a client nothing asks: an app that refuses to start has
// sent nothing.
type spiceNever struct{ relationspicedb.Client }

// TestSpiceDBRefusesToStartOnANameItCannotTake: a name SpiceDB would refuse,
// of an entity the relations decide, stops the app as it wires the adapter --
// `relationspicedb.New` and then `pd.NewRelations` -- rather than fail its
// first request. Of an entity they do not decide, it is held to the rules
// only when the adapter is told every entity is.
func TestSpiceDBRefusesToStartOnANameItCannotTake(t *testing.T) {
	for _, tt := range []struct {
		name string
		o    func(*relationspicedb.Options)
	}{
		{"a type", func(o *relationspicedb.Options) { o.Types = map[string]string{"app.Robot": "R2-D2"} }},
		{"a type too short", func(o *relationspicedb.Options) { o.Types = map[string]string{"app.Joint": "j"} }},
		{"a prefix", func(o *relationspicedb.Options) { o.Prefix = "My App" }},
		{"a permission", func(o *relationspicedb.Options) {
			o.Permissions = map[relation.Action]string{relation.Read: "Read!"}
		}},
		{"an add", func(o *relationspicedb.Options) { o.Permissions = map[relation.Action]string{relation.Add: "add-"} }},
		{"an entity not decided, when every one is held to the rules", func(o *relationspicedb.Options) {
			o.Types = map[string]string{"app.Fleet": "xy"}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			o := spiceDefault()
			tt.o(&o)
			g, err := spiceRelations(spiceNever{}, o, relation.Options{Entities: spiceEntities})
			require.Error(t, err)
			require.Nil(t, g)
			t.Logf("%v", err)
		})
	}

	t.Run("and the defaults, and a name only an entity not decided has", func(t *testing.T) {
		_, err := spiceRelations(spiceNever{}, spiceDefault(), relation.Options{Entities: spiceEntities})
		require.NoError(t, err, "every name this app generated is one SpiceDB takes")
		o := spiceDefault()
		o.Entities = spiceEntities
		o.Types = map[string]string{"app.Fleet": "xy"}
		_, err = spiceRelations(spiceNever{}, o, relation.Options{Entities: spiceEntities})
		require.NoError(t, err)
	})
}

// TestSpiceDBWatchSendsOnlyWhatTheCallerMayRead: the resource stream, served,
// sends the image of a row the engine lets its subscriber read and not one
// it does not -- each image asked of the engine as a read of its row.
func TestSpiceDBWatchSendsOnlyWhatTheCallerMayRead(t *testing.T) {
	x := require.New(t)
	e := spiceDB(t, spiceSchema)
	w := spiceWorldOf(t, e, spiceDefault(), relation.Options{})

	ctx, cancel := context.WithTimeout(w.as("owner"), 30*time.Second)
	defer cancel()
	stream, err := pdpb.NewResourceServiceClient(w.conn).Watch(ctx, pdpb.WatchRequest_builder{}.Build())
	x.NoError(err)
	_, err = stream.Header()
	x.NoError(err)

	// Identifiers chosen before the rows are made, so the engine is told of
	// each row before its image is sent.
	hidden, shown, later, last := pdid.New(pd.RobotDomain), pdid.New(pd.RobotDomain), pdid.New(pd.RobotDomain), pdid.New(pd.RobotDomain)
	e.write(
		spiceTuple{"robot", shown, "owner", "holder", w.owner},
		spiceTuple{"robot", hidden, "owner", "holder", w.stranger},
		spiceTuple{"robot", later, "owner", "holder", w.stranger},
		spiceTuple{"robot", last, "cell", "cell", w.cell},
	)
	e.write(spiceTuple{"cell", w.cell, "viewer", "holder", w.owner})
	added := func(id pdid.Id, alias string) {
		x.NoError(w.Watch.Transaction(w.ctx, "/test/Add", func(ctx context.Context) error {
			_, err := w.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{Id: id.Bytes(), Tenant: app.TenantRef_builder{Id: w.Tenant.Bytes()}.Build(), Alias: alias}.Build())
			return err
		}))
	}
	received := func() pdid.Id {
		v, err := stream.Recv()
		x.NoError(err)
		r := &app.Robot{}
		x.NoError(v.GetValue().UnmarshalTo(r))
		return spiceId(t, r.GetId())
	}

	// The refused first each time: had it been sent, it would be what the
	// stream says next.
	added(hidden, "hidden")
	added(shown, "shown")
	x.Equal(shown, received())
	w.counted.take()
	added(later, "later")
	x.NoError(w.Watch.Transaction(w.ctx, "/test/Add", func(ctx context.Context) error {
		_, err := w.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{Id: last.Bytes(), Tenant: app.TenantRef_builder{Id: w.Tenant.Bytes()}.Build(), Cell: app.CellRef_builder{Id: w.cell.Bytes()}.Build(), Alias: "last"}.Build())
		return err
	}))
	x.Equal(last, received(), "readable through its cell")
	checks, _ := w.counted.take()
	x.Equal([]int{1, 1}, checks, "one request an image, the one not sent and the one sent")
}
