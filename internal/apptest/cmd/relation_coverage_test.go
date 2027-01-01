package cmd_test

import (
	"context"
	"database/sql"
	"fmt"
	"testing"

	"github.com/lesomnus/z"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/relation"
	"github.com/lesomnus/payday/resource"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/server/bare"
	"github.com/lesomnus/payday/internal/apptest/server/core"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// TestNoGeneratedPathGetsRoundTheRelations: every RPC this app serves is
// either a generated operation of an entity the relations decide -- walked,
// and held to what it asks and what it answers through engines that refuse
// everything, allow everything, and allow reads and refuse writes -- or
// written below with why it is not. Nobody lists what is walked: an entity or
// an RPC added to the schema is walked, or this fails until it is excepted.
// Each entity this app has a fixture for is walked with a row too
// (rowOf); the log says which.
func TestNoGeneratedPathGetsRoundTheRelations(t *testing.T) {
	pdtest.Covered(t, pdtest.Coverage{
		Engine: pdtest.NewEngine(t).RefuseAll(),
		Serve:  servedWith,
		Except: unwalked,
	})
}

// fleetClosed is why no write of a Fleet is walked.
const fleetClosed = "the gate refuses it PermissionDenied to everybody: a Fleet is global and its writes are not open " +
	"(TestAGlobalEntitysWritesAreClosedUntilTheSchemaOpensThem)"

// unwalked is every RPC this app serves that the walk does not call, and why.
// It is the only place in the walk a name is written.
var unwalked = map[string]string{
	// Entities the relations do not decide: payday's recording entities, which
	// no pattern selects (`pd.NewRelations`), and notify's record. Their
	// generated operations only: anything else on these services needs a
	// line of its own.
	"app.AuditService":              "the trail: a recording entity, which no pattern selects",
	"app.AccessService":             "the access record: a recording entity, which no pattern selects",
	"app.EventService":              "the past's events: a recording entity, which no pattern selects",
	"app.FactService":               "the past's facts: a recording entity, which no pattern selects",
	"app.NotificationRecordService": "notify's record: not one of the entities a pattern may select, and its Sink answers no Get",

	// A generated operation of a decided entity that the gate refuses to
	// every caller, before the relations are asked.
	"/app.TenantService/Add":    "the gate refuses it Unimplemented to everybody: a tenant is put up by the deployment (TestTenantIsNotPutUpFromInsideOne)",
	"/app.FleetService/Add":     fleetClosed,
	"/app.FleetService/AddMany": fleetClosed,
	"/app.FleetService/Patch":   fleetClosed,
	"/app.FleetService/Apply":   fleetClosed,
	"/app.FleetService/Erase":   fleetClosed,

	// RPCs of this app's own (server/core). What they read and write is their
	// code's; these read through the next server's Get -- the walled sink's,
	// which asks the relations -- and Move writes through its Patch, which
	// TestAnRPCOfTheAppsWritesThroughWhatItAsks and
	// TestAnRPCOfTheAppsReadsAsTheGetItReadsThrough hold. Nothing here holds
	// the others.
	"/app.RobotService/Move":       "this app's own: reads the robot and the cell through the sink's Get and writes through its Patch",
	"/app.RobotService/Seal":       "this app's own: reads the robot named through the sink's Get",
	"/app.RobotService/Reading":    "this app's own: reads the robot named through the sink's Get",
	"/app.RobotService/Job":        "this app's own: reads each robot sent through the sink's Get",
	"/app.RobotService/Joint":      "this app's own: reads each robot sent through the sink's Get",
	"/app.RobotService/Survey":     "this app's own: reads the robot named through the sink's Get",
	"/app.RobotService/TokenScope": "this app's own: reads the robot named through the sink's Get",
	"/app.RobotService/Stamp":      "this app's own: reads no row",
	"/app.JobService/Apply":        "this app's own: reads the job named through the sink's Get",
	"/app.HolderService/Memberships": "this app's own (server/core/account.go): lists the calling account's holders and tenants through the sink's List " +
		"with no ref, which is an open List and asks the Lister as one (relationships.md, Selecting Holder or Tenant)",

	// payday's own services.
	"/payday.ResourceService/Watch": "the resource stream: asked through the projector the walled sink makes, held by TestEveryResourceKindIsAskedAbout",
	"/payday.ResourceService/Search": "reads every row it answers through the served stack's List or Get, which the walk reaches; that it asks " +
		"about a row of every type that declares a search, and shows none the relations refuse, on both paths, is " +
		"TestSearchAsksAboutEverySearchableType, and what an engine is told and what is read back, TestSearchHoldsALyingEngineToTheReadPath",
}

// TestEveryResourceKindIsAskedAbout: the resource stream reads through no Get
// of the sink's, so the walk of the RPCs cannot reach what it sends. Here,
// for every entity the relations decide, one image of a row of it -- its
// key and nothing else, built from the name table, with no row behind it --
// is handed to the projector the walled sink makes, as the stream hands it
// each image of each change: through an engine that allows everything it is
// sent, and asked about; through one that refuses everything it is not sent,
// and was asked. An entity with a Get whose image is not sent even when
// everything is allowed fails too, rather than be left out unseen.
//
// The sink has relations and no wall: an image of a row nobody wrote, with no
// tenant, is one the wall hides before anything is asked, and writing one of
// each kind first is the fixture per entity this is shaped to need none of.
// What the wall does on the stream is held by relation_resource_test.go.
func TestEveryResourceKindIsAskedAbout(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	project := func(e *pdtest.Engine) resource.Project {
		sink, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()))
		x.NoError(err)
		return sink.WithRelations(relations(t, e, relation.Options{Entities: []string{"*.*"}})).ResourceProjector(cmd0.Server.Guard(b.Policy))
	}
	allowing, refusing := pdtest.NewEngine(t), pdtest.NewEngine(t).RefuseAll()
	g := relations(t, allowing, relation.Options{Entities: []string{"*.*"}})
	shown, hidden := project(allowing), project(refusing)

	carried := 0
	for _, entity := range pd.RelationNames.Entities() {
		if !g.Decides(ctx, pdpb.ResourceService_Watch_FullMethodName, entity) {
			continue
		}
		t.Run(entity, func(t *testing.T) {
			x := require.New(t)
			mt, err := protoregistry.GlobalTypes.FindMessageByName(protoreflect.FullName(entity))
			x.NoError(err)
			d, ok := pdid.Lookup(entity)
			x.True(ok)
			key := pdid.New(d)
			image := madeUp(mt.New(), key)

			allowing.Reset()
			sent, err := shown(b.as(ctx), image.Interface())
			x.NoError(err)
			if sent == nil {
				svc, err := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(entity + "Service"))
				if err == nil {
					x.Nil(svc.(protoreflect.ServiceDescriptor).Methods().ByName("Get"), "an image of %s, which has a Get, is not sent even when everything is allowed: this proves nothing of it", entity)
				}
				return
			}
			carried++
			asked := allowing.Items(entity)
			x.Len(asked, 1, "an image sent was not asked about")
			x.Equal(relation.Read, asked[0].Action)
			x.Equal(engineType(t, entity), asked[0].Type)
			x.Equal(key, asked[0].Object, "an image is asked about by its own key")

			refusing.Reset()
			sent, err = hidden(b.as(ctx), image.Interface())
			x.NoError(err)
			x.Nil(sent, "an image of a row the engine refuses is sent")
			x.Len(refusing.Items(entity), 1, "the image was not asked about")
		})
	}
	x.NotZero(carried, "no image was sent, so this proved nothing")
}

// madeUp is `m`, an image of a row nobody wrote, with the key `key` and
// every other key it holds -- each edge's, each bytes column -- one nobody
// made either: what the projector reads a row's columns from, filled from the
// descriptor alone, so that no column it must have is empty.
func madeUp(m protoreflect.Message, key pdid.Id) protoreflect.Message {
	fs := m.Descriptor().Fields()
	for i := range fs.Len() {
		fd := fs.Get(i)
		switch {
		case fd.IsList() || fd.IsMap() || m.Has(fd):
		case fd.Name() == "id" && fd.Kind() == protoreflect.BytesKind:
			m.Set(fd, protoreflect.ValueOfBytes(key.Bytes()))
		case fd.Kind() == protoreflect.BytesKind:
			m.Set(fd, protoreflect.ValueOfBytes(pdid.New(pdid.Unknown).Bytes()))
		case fd.Kind() == protoreflect.MessageKind && fd.Message().Fields().ByName("id") != nil:
			d, _ := pdid.Lookup(string(fd.Message().FullName()))
			ref := m.NewField(fd).Message()
			ref.Set(ref.Descriptor().Fields().ByName("id"), protoreflect.ValueOfBytes(pdid.New(d).Bytes()))
			m.Set(fd, protoreflect.ValueOfMessage(ref))
		}
	}
	return m
}

// engineType is what the engine is told `entity` is.
func engineType(t *testing.T, entity string) string {
	t.Helper()
	v, ok := pd.RelationNames.Type(entity)
	require.True(t, ok)
	return v
}

// servedWith is this app served as `cmd` stacks it, with a Guard made from
// `engine` for every entity it may select installed on the walled sink.
func servedWith(t *testing.T, engine relation.Checker) pdtest.Served {
	t.Helper()
	x := require.New(t)
	b, _ := build(t)

	g, err := pd.NewRelations(engine, relation.Options{Entities: []string{"*.*"}})
	x.NoError(err)
	rec := bare.Recorders{pd.Recorder(b.Contents), pd.ResourceRecorder(b.Watch, false, nil, resource.RecorderOptions{}), pd.AccessRecorder()}
	sink, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()), bare.WithRecorder(rec), bare.WithScope(pd.Wall()))
	x.NoError(err)
	b.Walled, err = app.Build(sink.WithRelations(g).WithWatch(b.Watch),
		core.Build(b.Drv, b.Contents), pd.AuditBuild(), pd.SecretBuild(), gateBuild())
	x.NoError(err)

	return pdtest.Served{
		Server: b.grpc(t, pdtest.Logging(t)),
		Guard:  g,
		Caller: b.travels,
		Tenant: b.Tenant,
		Rows:   func(ctx context.Context) (int, error) { return rowsIn(ctx, b.Db, b.Dialect) },
		Row:    func(ctx context.Context, entity string) (pdtest.Row, bool, error) { return b.rowOf(ctx, entity) },
	}
}

// rowOf is a row of `entity` the walk's caller can see, made with this app's
// own fixtures through the server with no wall -- and, where the entity can be
// named, a reference naming it. Each edge one can hold to a row of another
// entity is set, so that a select carries it.
func (b *built) rowOf(ctx context.Context, entity string) (pdtest.Row, bool, error) {
	tenant := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()
	key := func(id []byte, name proto.Message, err error) (pdtest.Row, bool, error) {
		if err != nil {
			return pdtest.Row{}, false, fmt.Errorf("%s: %w", entity, err)
		}
		k, err := pdid.From(id)
		return pdtest.Row{Key: k, Name: name}, err == nil, err
	}
	robot := func(alias string) (*app.Robot, error) {
		cell, err := b.Ungated.Cell().Add(ctx, app.CellAddRequest_builder{Tenant: tenant, Alias: "cell-of-" + alias}.Build())
		if err != nil {
			return nil, err
		}
		return b.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{Tenant: tenant, Cell: cell.Ref(), Alias: alias}.Build())
	}
	switch entity {
	case "app.Tenant":
		return key(b.Tenant.Bytes(), app.TenantRef_builder{Alias: z.Ptr("acme")}.Build(), nil)
	case "app.Holder":
		v, err := b.Ungated.Holder().Add(ctx, app.HolderAddRequest_builder{Tenant: tenant, Alias: "walked"}.Build())
		return key(v.GetId(), app.HolderRef_builder{Slug: app.HolderRefBySlug_builder{Tenant: tenant, Alias: z.Ptr("walked")}.Build()}.Build(), err)
	case "app.Cell":
		v, err := b.Ungated.Cell().Add(ctx, app.CellAddRequest_builder{Tenant: tenant, Alias: "walked"}.Build())
		return key(v.GetId(), nil, err)
	case "app.Robot":
		v, err := robot("walked")
		return key(v.GetId(), slugIn(b.Tenant.Bytes(), "walked"), err)
	case "shared.Thing":
		v, err := b.Ungated.Thing().Add(ctx, app.ThingAddRequest_builder{Alias: "walked"}.Build())
		return key(v.GetId(), nil, err)
	case "app.Fleet":
		v, err := b.Ungated.Fleet().Add(ctx, app.FleetAddRequest_builder{Alias: "walked"}.Build())
		return key(v.GetId(), app.FleetRef_builder{Alias: z.Ptr("walked")}.Build(), err)
	case "app.Joint":
		r, err := robot("of-joint")
		if err != nil {
			return key(nil, nil, err)
		}
		v, err := b.Ungated.Joint().Add(ctx, app.JointAddRequest_builder{Robot: r.Ref(), Alias: "walked"}.Build())
		return key(v.GetId(), nil, err)
	case "app.Pairing":
		lead, err := robot("lead")
		if err != nil {
			return key(nil, nil, err)
		}
		follow, err := robot("follow")
		if err != nil {
			return key(nil, nil, err)
		}
		v, err := b.Ungated.Pairing().Add(ctx, app.PairingAddRequest_builder{Lead: lead.Ref(), Follow: follow.Ref()}.Build())
		return key(v.GetId(), nil, err)
	case "app.Reading":
		r, err := robot("of-reading")
		if err != nil {
			return key(nil, nil, err)
		}
		v, err := b.Ungated.Reading().Add(ctx, app.ReadingAddRequest_builder{Robot: r.Ref(), Celsius: 21}.Build())
		return key(v.GetId(), nil, err)
	case "app.Seal":
		v, err := b.Ungated.Seal().Add(ctx, app.SealAddRequest_builder{Alias: "walked", Secret: []byte("the verifier")}.Build())
		return key(v.GetId(), nil, err)
	case "app.Machine":
		v, err := b.Ungated.Machine().Add(ctx, app.MachineAddRequest_builder{Tenant: tenant, Alias: "walked", Model: "m"}.Build())
		return key(v.GetId(), nil, err)
	case "app.Job":
		r, err := robot("of-job")
		if err != nil {
			return key(nil, nil, err)
		}
		v, err := b.Ungated.Job().Add(ctx, app.JobAddRequest_builder{Tenant: tenant, RobotId: r.GetId(), IssuerId: b.Holder.Bytes()}.Build())
		return key(v.GetId(), nil, err)
	case "app.Stint":
		// Its row is written with the past event it records (event_id),
		// which only the past's writer makes: no fixture here.
		return pdtest.Row{}, false, nil
	}
	return pdtest.Row{}, false, nil
}

// rowsIn is how many rows every table of `db` holds.
func rowsIn(ctx context.Context, db *sql.DB, dialect string) (int, error) {
	q := `SELECT name FROM sqlite_master WHERE type = 'table'`
	if dialect != config.DialectSQLite {
		q = `SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema() AND table_type = 'BASE TABLE'`
	}
	rs, err := db.QueryContext(ctx, q)
	if err != nil {
		return 0, err
	}
	tables := []string{}
	for rs.Next() {
		var v string
		if err := rs.Scan(&v); err != nil {
			rs.Close()
			return 0, err
		}
		tables = append(tables, v)
	}
	rs.Close()
	if err := rs.Err(); err != nil {
		return 0, err
	}

	n := 0
	for _, v := range tables {
		var c int
		if err := db.QueryRowContext(ctx, fmt.Sprintf(`SELECT count(*) FROM %q`, v)).Scan(&c); err != nil {
			return 0, err
		}
		n += c
	}
	return n, nil
}
