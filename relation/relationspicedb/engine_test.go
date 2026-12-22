package relationspicedb_test

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	v1 "github.com/authzed/authzed-go/proto/authzed/api/v1"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/relation"
	"github.com/lesomnus/payday/relation/relationspicedb"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

// The adapter against a real SpiceDB: `spicedb serve-testing`, at the
// `host:port` PDTEST_SPICEDB names (`scripts/with-spicedb.sh` starts one).
// Each test presents a token of its own, and the testing server keeps a
// datastore for each token, so each writes its schema and tuples into a
// SpiceDB nobody else sees. Writing them is the tests' alone: the adapter
// writes nothing.

// schema is the schema the guide gives, in the default names; a test holds
// the guide's copy to this one.
//
//go:embed testdata/schema.zed
var schema string

// engineNames is the guide's table and one entity the schema has no type for.
func engineNames() relation.Names {
	return relation.NewNames(append(guide(), relation.Name{Entity: "app.Fleet", Type: "fleet", Domain: 12})...)
}

func engineOptions() relationspicedb.Options {
	return relationspicedb.Options{Names: engineNames()}
}

// bearer is the token a call presents, which is all serve-testing reads of
// one.
type bearer string

func (b bearer) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	return map[string]string{"authorization": "Bearer " + string(b)}, nil
}
func (bearer) RequireTransportSecurity() bool { return false }

// engine is one test's SpiceDB: a connection under a token of its own, with
// `sch` written.
type engine struct {
	t    *testing.T
	conn *grpc.ClientConn
	v1.PermissionsServiceClient
}

func spicedb(t *testing.T, sch string, opts ...grpc.DialOption) *engine {
	t.Helper()
	addr := os.Getenv("PDTEST_SPICEDB")
	if addr == "" {
		t.Skip("no SpiceDB; PDTEST_SPICEDB=host:port of `spicedb serve-testing`, or ./scripts/with-spicedb.sh")
	}
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	conn, err := grpc.NewClient(addr, append([]grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithPerRPCCredentials(bearer(t.Name() + "-" + hex.EncodeToString(b))),
	}, opts...)...)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err = v1.NewSchemaServiceClient(conn).WriteSchema(ctx, &v1.WriteSchemaRequest{Schema: sch})
	require.NoError(t, err)
	return &engine{t: t, conn: conn, PermissionsServiceClient: v1.NewPermissionsServiceClient(conn)}
}

// tuple is `type:id#relation@type:id`.
func tuple(resource string, id pdid.Id, rel string, subject string, sid pdid.Id) *v1.Relationship {
	return &v1.Relationship{
		Resource: &v1.ObjectReference{ObjectType: resource, ObjectId: id.String()},
		Relation: rel,
		Subject:  &v1.SubjectReference{Object: &v1.ObjectReference{ObjectType: subject, ObjectId: sid.String()}},
	}
}

func (e *engine) update(op v1.RelationshipUpdate_Operation, rs ...*v1.Relationship) string {
	e.t.Helper()
	u := []*v1.RelationshipUpdate{}
	for _, r := range rs {
		u = append(u, &v1.RelationshipUpdate{Operation: op, Relationship: r})
	}
	res, err := e.WriteRelationships(context.Background(), &v1.WriteRelationshipsRequest{Updates: u})
	require.NoError(e.t, err)
	return res.GetWrittenAt().GetToken()
}

func (e *engine) write(rs ...*v1.Relationship) string {
	return e.update(v1.RelationshipUpdate_OPERATION_TOUCH, rs...)
}

func (e *engine) remove(rs ...*v1.Relationship) string {
	return e.update(v1.RelationshipUpdate_OPERATION_DELETE, rs...)
}

func as(actor pdid.Id) *frame.Frame { return frame.New(actor, pdid.New(tenantDomain), frame.Whole()) }

func read(id pdid.Id) relation.Item {
	return relation.Item{Action: relation.Read, Entity: "app.Robot", Object: id}
}

// world is a tenant with a cell and a robot in it, and holders in each role:
//
//	owner    owns the robot
//	viewer   views the cell, so reads the robot through it
//	operator operates the cell, so adds robots in it and patches them
//	stranger has nothing
type world struct {
	tenant, cell, other, robot        pdid.Id
	owner, viewer, operator, stranger pdid.Id
}

func populate(e *engine) world {
	w := world{
		tenant: pdid.New(tenantDomain), cell: pdid.New(cellDomain), other: pdid.New(cellDomain), robot: pdid.New(robotDomain),
		owner: pdid.New(holderDomain), viewer: pdid.New(holderDomain), operator: pdid.New(holderDomain), stranger: pdid.New(holderDomain),
	}
	e.write(
		tuple("cell", w.cell, "tenant", "tenant", w.tenant),
		tuple("cell", w.other, "tenant", "tenant", w.tenant),
		tuple("robot", w.robot, "cell", "cell", w.cell),
		tuple("robot", w.robot, "owner", "holder", w.owner),
		tuple("cell", w.cell, "viewer", "holder", w.viewer),
		tuple("cell", w.cell, "operator", "holder", w.operator),
	)
	return w
}

func check(t *testing.T, a relation.Checker, f *frame.Frame, items ...relation.Item) []bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	allowed, err := a.Check(ctx, relation.Query{Frame: f, Items: items})
	require.NoError(t, err)
	require.Len(t, allowed, len(items))
	return allowed
}

func TestEngineAllowsAndRefusesThroughTheSchema(t *testing.T) {
	e := spicedb(t, schema)
	w := populate(e)
	a := adapter(t, e, engineOptions())
	items := []relation.Item{
		read(w.robot),
		{Action: relation.Patch, Entity: "app.Robot", Object: w.robot},
		{Action: relation.Erase, Entity: "app.Robot", Object: w.robot},
	}

	require.Equal(t, []bool{true, true, true}, check(t, a, as(w.owner), items...), "the owner, by a tuple on the robot")
	require.Equal(t, []bool{true, false, false}, check(t, a, as(w.viewer), items...), "a viewer of its cell, through the cell")
	require.Equal(t, []bool{true, true, false}, check(t, a, as(w.operator), items...), "an operator of its cell")
	require.Equal(t, []bool{false, false, false}, check(t, a, as(w.stranger), items...))
	require.Equal(t, []bool{false}, check(t, a, as(w.owner), read(pdid.New(robotDomain))), "a robot the engine holds nothing about")
	require.Equal(t, []bool{false}, check(t, a, as(w.owner), read(pdid.None(robotDomain))), "None")

	t.Run("and an admin of the tenant, two hops up", func(t *testing.T) {
		admin := pdid.New(holderDomain)
		e.write(tuple("tenant", w.tenant, "admin", "holder", admin))
		require.Equal(t, []bool{true, true, true}, check(t, a, as(admin), items...))
	})
}

func TestEngineSeesARevocationOnTheVeryNextCall(t *testing.T) {
	e := spicedb(t, schema)
	w := populate(e)
	a := adapter(t, e, engineOptions())
	viewing := tuple("cell", w.cell, "viewer", "holder", w.viewer)

	// Many times, because a stale answer is a race and one try may miss it:
	// fully consistent, each revocation is seen by the call right after it,
	// and each grant too.
	for range 20 {
		require.Equal(t, []bool{true}, check(t, a, as(w.viewer), read(w.robot)))
		e.remove(viewing)
		require.Equal(t, []bool{false}, check(t, a, as(w.viewer), read(w.robot)), "revoked, and still allowed")
		ids, _, err := a.Readable(context.Background(), relation.Listing{Frame: as(w.viewer), Entity: "app.Robot"})
		require.NoError(t, err)
		require.Empty(t, ids)
		e.write(viewing)
	}

	t.Run("at least as fresh as the revocation's token", func(t *testing.T) {
		var token string
		o := engineOptions()
		o.Reads = relationspicedb.AtLeastAsFresh
		o.Token = func(context.Context) (string, bool) { return token, token != "" }
		a := adapter(t, e, o)
		for range 20 {
			token = e.write(viewing)
			require.Equal(t, []bool{true}, check(t, a, as(w.viewer), read(w.robot)))
			token = e.remove(viewing)
			require.Equal(t, []bool{false}, check(t, a, as(w.viewer), read(w.robot)))
		}
	})

	t.Run("minimizing latency", func(t *testing.T) {
		// What this mode may do is answer from before the revocation, for as
		// long as SpiceDB's caches and its revision quantization hold the old
		// one; whether it does on one try is the engine's timing. So the
		// stale yes is counted and said, not required -- and a write is never
		// asked this way.
		o := engineOptions()
		o.Reads = relationspicedb.MinimizeLatency
		a := adapter(t, e, o)
		e.write(viewing)
		check(t, a, as(w.viewer), read(w.robot))
		e.remove(viewing)
		stale := check(t, a, as(w.viewer), read(w.robot))[0]
		t.Logf("minimize_latency, right after the revocation: allowed=%v", stale)

		e.write(tuple("robot", w.robot, "owner", "holder", w.viewer))
		e.remove(tuple("robot", w.robot, "owner", "holder", w.viewer))
		require.Equal(t, []bool{false, false}, check(t, a, as(w.viewer), read(w.robot), relation.Item{Action: relation.Erase, Entity: "app.Robot", Object: w.robot}),
			"a request with a write in it is fully consistent whatever the reads are")
	})
}

func TestEngineDecidesAnAddByItsParent(t *testing.T) {
	e := spicedb(t, schema)
	w := populate(e)
	a := adapter(t, e, engineOptions())
	under := func(cell pdid.Id) relation.Item {
		return relation.Item{Action: relation.Add, Entity: "app.Robot", Object: pdid.None(robotDomain), Edges: []relation.Link{
			{Field: "tenant", Entity: "app.Tenant", Object: w.tenant},
			{Field: "cell", Entity: "app.Cell", Object: cell},
		}}
	}
	require.Equal(t, []bool{true, false, false, false}, check(t, a, as(w.operator),
		under(w.cell), under(w.other), under(pdid.None(cellDomain)), under(pdid.Nil)))
	require.Equal(t, []bool{false}, check(t, a, as(w.viewer), under(w.cell)), "a viewer adds nothing")
	require.Equal(t, []bool{false}, check(t, a, as(w.operator), relation.Item{Action: relation.Add, Entity: "app.Robot", Object: pdid.None(robotDomain)}),
		"no parent, no yes")

	t.Run("and a robot in no cell by its tenant", func(t *testing.T) {
		admin := pdid.New(holderDomain)
		e.write(tuple("tenant", w.tenant, "admin", "holder", admin))
		inTenant := relation.Item{Action: relation.Add, Entity: "app.Robot", Object: pdid.None(robotDomain), Edges: []relation.Link{
			{Field: "tenant", Entity: "app.Tenant", Object: w.tenant},
		}}
		require.Equal(t, []bool{true}, check(t, a, as(admin), inTenant), "the tenant's admin")
		require.Equal(t, []bool{false}, check(t, a, as(w.operator), inTenant), "an operator of a cell is no admin of the tenant")
		// A cell that names no row is the parent all the same: the admin who
		// may add under the tenant is not let through by it.
		require.Equal(t, []bool{false, false}, check(t, a, as(admin), under(pdid.None(cellDomain)), under(pdid.Nil)))
		require.Equal(t, []bool{true}, check(t, a, as(admin), under(w.other)), "and in a cell, the cell's rule: tenant->admin")
	})

	t.Run("and a move by where it goes", func(t *testing.T) {
		move := func(cell pdid.Id) relation.Item {
			return relation.Item{Action: relation.Patch, Entity: "app.Robot", Object: w.robot, Edges: []relation.Link{{Field: "cell", Entity: "app.Cell", Object: cell}}}
		}
		// The owner may patch the robot, and has no say over either cell.
		require.Equal(t, []bool{true, false}, check(t, a, as(w.owner), relation.Item{Action: relation.Patch, Entity: "app.Robot", Object: w.robot}, move(w.other)))
		e.write(tuple("cell", w.other, "operator", "holder", w.owner))
		require.Equal(t, []bool{true}, check(t, a, as(w.owner), move(w.other)))
	})
}

// A robot taken out of its cell is asked of the robot, `clear_cell`, beside
// its `patch`: in the guide's schema an operator of the cell it is in and an
// admin of its tenant may, and its owner, who may patch it, may not. A
// schema with no `clear_cell` fails such a write closed, and leaves every
// other write as it was.
func TestEngineDecidesTakingARowOutOfItsParentByTheRow(t *testing.T) {
	e := spicedb(t, schema)
	w := populate(e)
	admin := pdid.New(holderDomain)
	e.write(
		tuple("robot", w.robot, "tenant", "tenant", w.tenant),
		tuple("tenant", w.tenant, "admin", "holder", admin),
	)
	a := adapter(t, e, engineOptions())
	patch := func(robot pdid.Id) relation.Item {
		return relation.Item{Action: relation.Patch, Entity: "app.Robot", Object: robot}
	}
	out := func(robot pdid.Id) relation.Item {
		return relation.Item{Action: relation.Patch, Entity: "app.Robot", Object: robot, Cleared: []string{"cell"}}
	}

	require.Equal(t, []bool{true, false}, check(t, a, as(w.owner), patch(w.robot), out(w.robot)), "the owner may patch it, and not take it out of its cell")
	require.Equal(t, []bool{true, true}, check(t, a, as(w.operator), patch(w.robot), out(w.robot)), "an operator of its cell")
	require.Equal(t, []bool{true, true}, check(t, a, as(admin), patch(w.robot), out(w.robot)), "an admin of its tenant")
	require.Equal(t, []bool{false, false}, check(t, a, as(w.viewer), patch(w.robot), out(w.robot)))
	require.Equal(t, []bool{false}, check(t, a, as(w.operator), out(pdid.None(robotDomain))), "None")

	t.Run("and with clear_cell held, patch is still needed", func(t *testing.T) {
		// Granted clear_cell through the cell, and nothing that patches.
		e := spicedb(t, strings.Replace(schema, "permission clear_cell = cell->operator + tenant->admin", "permission clear_cell = cell->operator + cell->viewer + tenant->admin", 1))
		w := populate(e)
		a := adapter(t, e, engineOptions())
		require.Equal(t, []bool{false}, check(t, a, as(w.viewer), out(w.robot)))
		// Not because the engine refuses the viewer clear_cell: it allows it.
		res, err := e.CheckPermission(context.Background(), &v1.CheckPermissionRequest{
			Consistency: &v1.Consistency{Requirement: &v1.Consistency_FullyConsistent{FullyConsistent: true}},
			Resource:    &v1.ObjectReference{ObjectType: "robot", ObjectId: w.robot.String()},
			Permission:  "clear_cell",
			Subject:     &v1.SubjectReference{Object: &v1.ObjectReference{ObjectType: "holder", ObjectId: w.viewer.String()}},
		})
		require.NoError(t, err)
		require.Equal(t, v1.CheckPermissionResponse_PERMISSIONSHIP_HAS_PERMISSION, res.GetPermissionship())
	})

	t.Run("and a schema without clear_cell fails it closed", func(t *testing.T) {
		lacking := strings.Replace(schema, "\tpermission clear_cell = cell->operator + tenant->admin\n", "", 1)
		require.NotEqual(t, schema, lacking)
		e := spicedb(t, lacking)
		w := populate(e)
		a := adapter(t, e, engineOptions())
		require.Equal(t, []bool{true}, check(t, a, as(w.owner), patch(w.robot)), "a write that clears nothing is as it was")
		allowed, err := a.Check(context.Background(), relation.Query{Frame: as(w.operator), Items: []relation.Item{patch(w.robot), out(w.robot)}})
		require.Error(t, err, "one item the engine cannot answer fails the call")
		require.Nil(t, allowed)
		t.Logf("the engine said: %v", err)

		g, err := relation.New(a, relation.Options{Entities: []string{"app.Robot"}}, engineNames(), engineNames().Entities(), nil)
		require.NoError(t, err)
		_, err = g.Check(frame.Into(context.Background(), as(w.operator)), "/app.RobotService/Patch", []relation.Item{read(w.robot), out(w.robot)})
		require.Equal(t, codes.Unavailable, status.Code(err))
	})
}

func TestEngineAsksBothPartiesOfARepresentedCall(t *testing.T) {
	e := spicedb(t, schema)
	w := populate(e)
	a := adapter(t, e, engineOptions())
	station := func(person, device pdid.Id, delegated bool) *frame.Frame {
		f := as(person)
		f.Caller = &frame.Principal{Actor: device, Tenant: f.Tenant}
		f.Delegated = delegated
		return f
	}
	device := pdid.New(holderDomain)
	require.Equal(t, []bool{false}, check(t, a, station(w.owner, device, false), read(w.robot)), "the device may not")
	require.Equal(t, []bool{true}, check(t, a, station(w.owner, device, true), read(w.robot)), "delegated, the person alone")
	require.Equal(t, []bool{false}, check(t, a, station(device, w.owner, true), read(w.robot)))
	e.write(tuple("cell", w.cell, "viewer", "holder", device))
	require.Equal(t, []bool{true}, check(t, a, station(w.owner, device, false), read(w.robot)))
	require.Equal(t, []bool{false}, check(t, a, station(w.stranger, device, false), read(w.robot)), "the person may not")

	ids, _, err := a.Readable(context.Background(), relation.Listing{Frame: station(w.owner, device, false), Entity: "app.Robot"})
	require.NoError(t, err)
	require.Equal(t, []pdid.Id{w.robot}, ids)
	ids, _, err = a.Readable(context.Background(), relation.Listing{Frame: station(w.stranger, device, false), Entity: "app.Robot"})
	require.NoError(t, err)
	require.Empty(t, ids)
}

func TestEngineListsExactlyWhatItAllows(t *testing.T) {
	e := spicedb(t, schema)
	w := populate(e)
	more := []pdid.Id{w.robot}
	for range 4 {
		r := pdid.New(robotDomain)
		e.write(tuple("robot", r, "cell", "cell", w.cell))
		more = append(more, r)
	}
	elsewhere := pdid.New(robotDomain)
	e.write(tuple("robot", elsewhere, "cell", "cell", w.other))
	// What the engine holds that is no robot of this app's names no row.
	e.write(
		&v1.Relationship{Resource: &v1.ObjectReference{ObjectType: "robot", ObjectId: "not-an-id"}, Relation: "owner", Subject: &v1.SubjectReference{Object: &v1.ObjectReference{ObjectType: "holder", ObjectId: w.viewer.String()}}},
		tuple("robot", pdid.New(cellDomain), "owner", "holder", w.viewer),
		tuple("robot", pdid.None(robotDomain), "owner", "holder", w.viewer),
	)

	a := adapter(t, e, engineOptions())
	ids, all, err := a.Readable(context.Background(), relation.Listing{Frame: as(w.viewer), Entity: "app.Robot"})
	require.NoError(t, err)
	require.False(t, all)
	require.ElementsMatch(t, more, ids)

	// And every one of them is what a check allows, and the one left out is
	// what it refuses.
	items := []relation.Item{read(elsewhere)}
	for _, v := range ids {
		items = append(items, read(v))
	}
	allowed := check(t, a, as(w.viewer), items...)
	require.False(t, allowed[0])
	for _, v := range allowed[1:] {
		require.True(t, v)
	}

	t.Run("and one more than its bound trips the Guard's", func(t *testing.T) {
		g, err := relation.New(adapter(t, e, engineOptions()), relation.Options{Entities: []string{"app.Robot"}, Most: 4}, engineNames(), engineNames().Entities(), nil)
		require.NoError(t, err)
		_, _, err = g.Readable(frame.Into(context.Background(), as(w.viewer)), "/app.RobotService/List", "app.Robot")
		require.Equal(t, codes.FailedPrecondition, status.Code(err))

		g, err = relation.New(adapter(t, e, engineOptions()), relation.Options{Entities: []string{"app.Robot"}, Most: 5}, engineNames(), engineNames().Entities(), nil)
		require.NoError(t, err)
		ids, all, err := g.Readable(frame.Into(context.Background(), as(w.viewer)), "/app.RobotService/List", "app.Robot")
		require.NoError(t, err)
		require.False(t, all)
		require.ElementsMatch(t, more, ids)
	})

	t.Run("and the sets", func(t *testing.T) {
		of, err := a.Sets("app.Cell", relationspicedb.SetsOptions{})
		require.NoError(t, err)
		vs, all, err := of(frame.Into(context.Background(), as(w.viewer)))
		require.NoError(t, err)
		require.False(t, all)
		require.Len(t, vs, 1)
		require.Equal(t, w.cell.Uuid(), vs[0])
	})
}

func TestEngineUnderAPrefixAndOverrides(t *testing.T) {
	// The guide's schema, under `myapp/`, with `view` for read and robots
	// renamed `droid`.
	sch := strings.NewReplacer(
		"definition holder", "definition myapp/holder",
		"definition tenant", "definition myapp/tenant",
		"definition cell", "definition myapp/cell",
		"definition robot", "definition myapp/droid",
		": holder", ": myapp/holder",
		": tenant", ": myapp/tenant",
		": cell", ": myapp/cell",
		"permission read", "permission view",
		"cell->read", "cell->view",
		"add_robot", "add_droid",
	).Replace(schema)
	e := spicedb(t, sch)
	robot, cell, holder := pdid.New(robotDomain), pdid.New(cellDomain), pdid.New(holderDomain)
	e.write(
		tuple("myapp/droid", robot, "cell", "myapp/cell", cell),
		tuple("myapp/cell", cell, "operator", "myapp/holder", holder),
	)
	o := engineOptions()
	o.Prefix = "myapp"
	o.Types = map[string]string{"app.Robot": "droid"}
	o.Permissions = map[relation.Action]string{relation.Read: "view"}
	a := adapter(t, e, o)
	require.Equal(t, []bool{true, true, true}, check(t, a, as(holder),
		read(robot),
		relation.Item{Action: relation.Patch, Entity: "app.Robot", Object: robot},
		relation.Item{Action: relation.Add, Entity: "app.Robot", Object: pdid.None(robotDomain), Edges: []relation.Link{{Field: "cell", Entity: "app.Cell", Object: cell}}},
	))
	ids, _, err := a.Readable(context.Background(), relation.Listing{Frame: as(holder), Entity: "app.Robot"})
	require.NoError(t, err)
	require.Equal(t, []pdid.Id{robot}, ids)

	t.Run("and the default names, which this schema has not, fail", func(t *testing.T) {
		_, err := adapter(t, e, engineOptions()).Check(context.Background(), relation.Query{Frame: as(holder), Items: []relation.Item{read(robot)}})
		require.Error(t, err)
	})
}

func TestEngineFailsClosed(t *testing.T) {
	e := spicedb(t, schema)
	w := populate(e)
	a := adapter(t, e, engineOptions())

	t.Run("on a type the schema lacks", func(t *testing.T) {
		allowed, err := a.Check(context.Background(), relation.Query{Frame: as(w.owner), Items: []relation.Item{
			read(w.robot),
			{Action: relation.Read, Entity: "app.Fleet", Object: pdid.New(12)},
		}})
		require.Error(t, err, "one item the engine cannot answer fails the call")
		require.Nil(t, allowed)
		t.Logf("the engine said: %v", err)

		_, _, err = a.Readable(context.Background(), relation.Listing{Frame: as(w.owner), Entity: "app.Fleet"})
		require.Error(t, err)
	})

	t.Run("on a permission the schema lacks", func(t *testing.T) {
		o := engineOptions()
		o.Permissions = map[relation.Action]string{relation.Erase: "destroy"}
		_, err := adapter(t, e, o).Check(context.Background(), relation.Query{Frame: as(w.owner), Items: []relation.Item{
			read(w.robot), {Action: relation.Erase, Entity: "app.Robot", Object: w.robot},
		}})
		require.Error(t, err)
	})

	t.Run("on a subject type the schema lacks", func(t *testing.T) {
		o := engineOptions()
		o.Subject = func(f *frame.Frame) (string, string, bool) { return "user", f.Actor.String(), true }
		_, err := adapter(t, e, o).Check(context.Background(), relation.Query{Frame: as(w.owner), Items: []relation.Item{read(w.robot)}})
		require.Error(t, err)
	})

	t.Run("on an engine that is not there", func(t *testing.T) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		dead := l.Addr().String()
		require.NoError(t, l.Close())
		conn, err := grpc.NewClient(dead, grpc.WithTransportCredentials(insecure.NewCredentials()))
		require.NoError(t, err)
		defer conn.Close()
		a := adapter(t, v1.NewPermissionsServiceClient(conn), engineOptions())
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		allowed, err := a.Check(ctx, relation.Query{Frame: as(w.owner), Items: []relation.Item{read(w.robot)}})
		require.Error(t, err)
		require.Nil(t, allowed)
		_, _, err = a.Readable(ctx, relation.Listing{Frame: as(w.owner), Entity: "app.Robot"})
		require.Error(t, err)
	})

	t.Run("on a connection closed under it", func(t *testing.T) {
		e := spicedb(t, schema)
		w := populate(e)
		a := adapter(t, e, engineOptions())
		require.Equal(t, []bool{true}, check(t, a, as(w.owner), read(w.robot)))
		require.NoError(t, e.conn.Close())
		_, err := a.Check(context.Background(), relation.Query{Frame: as(w.owner), Items: []relation.Item{read(w.robot)}})
		require.Error(t, err)
	})
}

// The whole path, from a Guard's Check to the engine and back, as generated
// code asks it: the Guard's selection, its bound, and its answers.
func TestEngineThroughAGuard(t *testing.T) {
	e := spicedb(t, schema)
	w := populate(e)
	g, err := relation.New(adapter(t, e, engineOptions()), relation.Options{Entities: []string{"app.Robot", "app.Fleet"}}, engineNames(), engineNames().Entities(), nil)
	require.NoError(t, err)

	ctx := frame.Into(context.Background(), as(w.viewer))
	allowed, err := g.Check(ctx, "/app.RobotService/Get", []relation.Item{read(w.robot), read(pdid.New(robotDomain)), {Action: relation.Read, Entity: "app.Cell", Object: w.cell}})
	require.NoError(t, err)
	require.Equal(t, []bool{true, false, true}, allowed, "a cell is not selected, and not asked about")

	_, err = g.Check(ctx, "/app.FleetService/Get", []relation.Item{{Action: relation.Read, Entity: "app.Fleet", Object: pdid.New(12)}})
	require.Equal(t, codes.Unavailable, status.Code(err), "a type the schema lacks closes the call")

	t.Run("and its timeout", func(t *testing.T) {
		// An engine slower than the Guard allows: every call waits before it
		// is sent.
		slow := spicedb(t, schema, grpc.WithUnaryInterceptor(func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
			select {
			case <-time.After(2 * time.Second):
			case <-ctx.Done():
				return ctx.Err()
			}
			return invoker(ctx, method, req, reply, cc, opts...)
		}))
		w := populate(slow)
		g, err := relation.New(adapter(t, slow, engineOptions()), relation.Options{Entities: []string{"app.Robot"}, Timeout: 100 * time.Millisecond}, engineNames(), engineNames().Entities(), nil)
		require.NoError(t, err)
		began := time.Now()
		_, err = g.Check(frame.Into(context.Background(), as(w.owner)), "/app.RobotService/Get", []relation.Item{read(w.robot)})
		require.Equal(t, codes.DeadlineExceeded, status.Code(err))
		require.Less(t, time.Since(began), time.Second)
	})

	t.Run("and an engine that went away", func(t *testing.T) {
		require.NoError(t, e.conn.Close())
		_, err := g.Check(ctx, "/app.RobotService/Get", []relation.Item{read(w.robot)})
		require.Equal(t, codes.Unavailable, status.Code(err))
		_, _, err = g.Readable(ctx, "/app.RobotService/List", "app.Robot")
		require.Equal(t, codes.Unavailable, status.Code(err))
	})
}

// A tuple under another spelling of a row's id -- upper case, no dashes --
// is another object to SpiceDB, which keeps ids as the strings it was given.
// Check asks `id.String()` and refuses it; a list that showed it would show
// a row its Get hides.
func TestEngineListsNoSpellingCheckDoesNotAsk(t *testing.T) {
	e := spicedb(t, schema)
	w := populate(e)
	hidden := pdid.New(robotDomain)
	for _, form := range []string{strings.ToUpper(hidden.String()), strings.ReplaceAll(hidden.String(), "-", "")} {
		e.write(&v1.Relationship{Resource: &v1.ObjectReference{ObjectType: "robot", ObjectId: form}, Relation: "owner",
			Subject: &v1.SubjectReference{Object: &v1.ObjectReference{ObjectType: "holder", ObjectId: w.stranger.String()}}})
	}
	a := adapter(t, e, engineOptions())
	g, err := relation.New(a, relation.Options{Entities: []string{"app.Robot"}}, engineNames(), engineNames().Entities(), nil)
	require.NoError(t, err)
	ctx := frame.Into(context.Background(), as(w.stranger))
	ids, all, err := g.Readable(ctx, "/app.RobotService/List", "app.Robot")
	require.NoError(t, err)
	allowed, err := g.Check(ctx, "/app.RobotService/Get", []relation.Item{read(hidden)})
	require.NoError(t, err)
	t.Logf("Guard.Readable=%v all=%v; Guard.Check(read %s)=%v", ids, all, hidden, allowed)
	require.Empty(t, ids, "listed a row Check refuses")
}

// Whatever Readable lists, Check allows a read of: for every holder of the
// guide's world, every id listed is checked, through a Guard. Held without
// knowing how the two might disagree.
func TestEngineWhateverReadableListsCheckAllows(t *testing.T) {
	e := spicedb(t, schema)
	w := populate(e)
	admin := pdid.New(holderDomain)
	e.write(tuple("tenant", w.tenant, "admin", "holder", admin))
	for range 3 {
		r := pdid.New(robotDomain)
		e.write(tuple("robot", r, "cell", "cell", w.other))
	}
	g, err := relation.New(adapter(t, e, engineOptions()), relation.Options{Entities: []string{"app.Robot", "app.Cell"}}, engineNames(), engineNames().Entities(), nil)
	require.NoError(t, err)
	listed := 0
	for _, h := range []pdid.Id{w.owner, w.viewer, w.operator, w.stranger, admin} {
		ctx := frame.Into(context.Background(), as(h))
		for _, entity := range []string{"app.Robot", "app.Cell"} {
			ids, all, err := g.Readable(ctx, "/List", entity)
			require.NoError(t, err)
			require.False(t, all)
			if len(ids) == 0 {
				continue
			}
			items := make([]relation.Item, len(ids))
			for i, v := range ids {
				items[i] = relation.Item{Action: relation.Read, Entity: entity, Object: v}
			}
			allowed, err := g.Check(ctx, "/Get", items)
			require.NoError(t, err)
			for i, v := range allowed {
				require.True(t, v, "%s lists %s %s, which Check refuses", h, entity, ids[i])
			}
			listed += len(ids)
		}
	}
	require.Greater(t, listed, 5, "a test of nothing listed holds nothing")
}
