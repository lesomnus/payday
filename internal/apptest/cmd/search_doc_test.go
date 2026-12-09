package cmd_test

import (
	"testing"
	"time"

	"github.com/lesomnus/flob"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/lesomnus/payday/config"
	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/cli"
	"github.com/lesomnus/payday/internal/apptest/cmd"
	"github.com/lesomnus/payday/internal/apptest/server/bare"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/search"
)

// TestTheDocumentOfEachSearchedRow: the document `pd.SearchDoc` makes of a row
// of each entity this app declares `search` on, read back as a Get answers it.
//
// Each is a shape: the tenant, found by its header's strings and its labels,
// in itself; a robot, by its alias and its keeper, a person; a machine, by its
// identifier, a string of the app's own and a map that is not `labels`; a
// joint, whose tenant is two steps away and read through its robot, and one
// that names no robot and so is in no tenant; a reading, whose tenant is its
// stamp; a thing, global, in none. A line is the field's number, a map's key
// as written, and the text folded, an empty value making none, a map's entries
// in the order of their keys. The version is `date_updated` where the entity
// has one, and the zero time where it has none.
//
// Every document is written to pdtest's engine, which fails the test on one
// that breaks the contract.
func TestTheDocumentOfEachSearchedRow(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()

	s, err := cmd.Build(ctx, cmd.Config{
		Db:    dbOf(t),
		Watch: config.WatchConfig{Broker: config.BrokerMemory},

		AssetStores: flob.NewMemStores(),
	})
	x.NoError(err)
	t.Cleanup(func() { s.Close() })
	x.NoError(cli.Migrate(ctx, s))
	b, err := bare.NewServer(s.Ent)
	x.NoError(err)
	u := s.Ungated

	tenant, err := u.Tenant().Add(ctx, app.TenantAddRequest_builder{
		Alias:  "acme",
		Name:   "Ａｃｍｅ Corp",
		Labels: map[string]string{"region": "Seoul", "cad/File": "Cover.STEP", "empty": ""},
	}.Build())
	x.NoError(err)
	acme := idOf(t, tenant.GetId())

	robot, err := u.Robot().Add(ctx, app.RobotAddRequest_builder{
		Tenant: tenant.Ref(), Alias: "arm-01", Keeper: "Kim MINSU",
	}.Build())
	x.NoError(err)
	joint, err := u.Joint().Add(ctx, app.JointAddRequest_builder{Robot: robot.Ref(), Alias: "Elbow"}.Build())
	x.NoError(err)
	orphan, err := u.Joint().Add(ctx, app.JointAddRequest_builder{Alias: "orphan"}.Build())
	x.NoError(err)
	machine, err := u.Machine().Add(ctx, app.MachineAddRequest_builder{
		Tenant: tenant.Ref(), Alias: "press-1", Model: "ＨＰ-200",
		Settings: map[string]string{"speed": "Fast", "mode": ""},
	}.Build())
	x.NoError(err)
	reading, err := u.Reading().Add(ctx, app.ReadingAddRequest_builder{Robot: robot.Ref(), Celsius: 21.5}.Build())
	x.NoError(err)
	thing, err := u.Thing().Add(ctx, app.ThingAddRequest_builder{Alias: "Bolt"}.Build())
	x.NoError(err)

	// Each as a Get answers it, which is a row as a reader holds it.
	tenant, err = u.Tenant().Get(ctx, app.TenantGetRequest_builder{Ref: tenant.Ref()}.Build())
	x.NoError(err)
	robot, err = u.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: robot.Ref()}.Build())
	x.NoError(err)
	joint, err = u.Joint().Get(ctx, app.JointGetRequest_builder{Ref: joint.Ref()}.Build())
	x.NoError(err)
	orphan, err = u.Joint().Get(ctx, app.JointGetRequest_builder{Ref: orphan.Ref()}.Build())
	x.NoError(err)
	machine, err = u.Machine().Get(ctx, app.MachineGetRequest_builder{Ref: machine.Ref()}.Build())
	x.NoError(err)
	reading, err = u.Reading().Get(ctx, app.ReadingGetRequest_builder{Ref: reading.Ref()}.Build())
	x.NoError(err)
	thing, err = u.Thing().Get(ctx, app.ThingGetRequest_builder{Ref: thing.Ref()}.Build())
	x.NoError(err)

	updated := func(t interface{ AsTime() time.Time }) time.Time { return t.AsTime() }
	for _, tt := range []struct {
		what string
		row  proto.Message
		want search.Doc
	}{{
		what: "the tenant",
		row:  tenant,
		want: search.Doc{Type: "tenant", ID: acme, Tenant: acme, Version: updated(tenant.GetDateUpdated()), Lines: []search.Line{
			{Field: 4, Text: "acme"},
			{Field: 5, Text: "acme corp"},
			{Field: 7, Key: "cad/File", Text: "cover.step"},
			{Field: 7, Key: "region", Text: "seoul"},
		}},
	}, {
		what: "a robot",
		row:  robot,
		want: search.Doc{Type: "robot", ID: idOf(t, robot.GetId()), Tenant: acme, Version: updated(robot.GetDateUpdated()), Lines: []search.Line{
			{Field: 4, Text: "arm-01"},
			{Field: 32, Text: "kim minsu"},
		}},
	}, {
		what: "a machine",
		row:  machine,
		want: search.Doc{Type: "machine", ID: idOf(t, machine.GetId()), Tenant: acme, Version: updated(machine.GetDateUpdated()), Lines: []search.Line{
			{Field: 1, Text: search.ID(idOf(t, machine.GetId()))},
			{Field: 4, Text: "press-1"},
			{Field: 8, Text: "hp-200"},
			{Field: 23, Key: "speed", Text: "fast"},
		}},
	}, {
		what: "a joint, two steps from its tenant",
		row:  joint,
		want: search.Doc{Type: "joint", ID: idOf(t, joint.GetId()), Tenant: acme, Lines: []search.Line{
			{Field: 4, Text: "elbow"},
		}},
	}, {
		what: "a joint that names no robot, in no tenant",
		row:  orphan,
		want: search.Doc{Type: "joint", ID: idOf(t, orphan.GetId()), Tenant: pdid.Nil, Lines: []search.Line{
			{Field: 4, Text: "orphan"},
		}},
	}, {
		what: "a reading, in the tenant its stamp says",
		row:  reading,
		want: search.Doc{Type: "reading", ID: idOf(t, reading.GetId()), Tenant: acme, Lines: []search.Line{
			{Field: 1, Text: search.ID(idOf(t, reading.GetId()))},
		}},
	}, {
		what: "a thing, global and so in no tenant, its description empty, its identifier declared last",
		row:  thing,
		want: search.Doc{Type: "thing", ID: idOf(t, thing.GetId()), Tenant: pdid.Nil, Lines: []search.Line{
			{Field: 4, Text: "bolt"},
			{Field: 1, Text: search.ID(idOf(t, thing.GetId()))},
		}},
	}} {
		t.Run(tt.what, func(t *testing.T) {
			x := require.New(t)
			d, err := pd.SearchDoc(ctx, b, tt.row)
			x.NoError(err)
			x.Equal(tt.want, d)
			if tt.want.Version.IsZero() {
				x.True(d.Version.IsZero())
			} else {
				x.False(d.Version.IsZero(), "a version field stamped on every write")
			}

			e := pdtest.NewSearchEngine(t)
			x.NoError(e.Write(ctx, []search.Op{search.Put(d)}))
		})
	}

	// The typed function is the same document.
	d, err := pd.SearchJointDoc(ctx, b, joint)
	x.NoError(err)
	again, err := pd.SearchDoc(ctx, b, joint)
	x.NoError(err)
	x.Equal(d, again)

	// A row of an entity that declares no search has no document.
	cell, err := u.Cell().Add(ctx, app.CellAddRequest_builder{Tenant: tenant.Ref(), Alias: "c1"}.Build())
	x.NoError(err)
	_, err = pd.SearchDoc(ctx, b, cell)
	x.ErrorContains(err, "search: app.Cell declares no search, and has no document")
	_, err = pd.SearchDoc(ctx, b, nil)
	x.ErrorContains(err, "no message")
}

// TestSearchNamesListsTheEntitiesThatDeclareASearch: the table is exactly the
// entities this app declares `search` on, each by the type RelationNames gives
// it, its domain, the fields it declared as the message has them -- by number,
// with the name the schema gives it -- and the methods a row of it is read
// back by: a List that names rows by `ref` where it has one, its Get where it
// has one.
func TestSearchNamesListsTheEntitiesThatDeclareASearch(t *testing.T) {
	x := require.New(t)
	n := pd.SearchNames

	x.Equal([]string{"joint", "machine", "reading", "robot", "tenant", "thing"}, n.Types())

	type methods struct {
		list    string
		byRef   bool
		filters int
		get     string
	}
	for entity, want := range map[string]methods{
		"app.Joint":    {get: app.JointService_Get_FullMethodName},
		"app.Machine":  {get: app.MachineService_Get_FullMethodName},
		"app.Reading":  {get: app.ReadingService_Get_FullMethodName},
		"app.Robot":    {list: app.RobotService_List_FullMethodName, byRef: true, filters: pd.RobotFilterLimit, get: app.RobotService_Get_FullMethodName},
		"app.Tenant":   {list: app.TenantService_List_FullMethodName, byRef: true, filters: pd.TenantFilterLimit, get: app.TenantService_Get_FullMethodName},
		"shared.Thing": {list: app.ThingService_List_FullMethodName, byRef: true, filters: pd.ThingFilterLimit, get: app.ThingService_Get_FullMethodName},
	} {
		v, ok := n.Entity(entity)
		x.True(ok, entity)
		typ, _ := pd.RelationNames.Type(entity)
		x.Equal(typ, v.Type, entity)
		x.Equal(pd.Domains[entity], v.Domain, entity)
		x.Equal(want, methods{v.List, v.ListByRef, v.ListFilters, v.Get}, entity)

		m, err := protoregistry.GlobalTypes.FindMessageByName(protoreflect.FullName(entity))
		x.NoError(err)
		for _, f := range v.Fields {
			fd := m.Descriptor().Fields().ByNumber(protoreflect.FieldNumber(f.Number))
			x.NotNil(fd, "%s: %d", entity, f.Number)
			x.Equal(string(fd.Name()), f.Name, entity)
			x.Equal(fd.IsMap(), f.Map, "%s.%s", entity, f.Name)
			x.Equal(f.Number == search.IDField, f.ID, "%s.%s", entity, f.Name)
		}
	}

	// And one field it is found by is about a person, which is the shape
	// `pd gen` warns of: Robot's keeper.
	robot, _ := n.Entity("app.Robot")
	personal := []string{}
	for _, f := range robot.Fields {
		fd := (&app.Robot{}).ProtoReflect().Descriptor().Fields().ByNumber(protoreflect.FieldNumber(f.Number))
		if o, _ := proto.GetExtension(fd.Options(), pdpb.E_Field).(*pdpb.Field); o.GetPersonal() {
			personal = append(personal, f.Name)
		}
	}
	x.Equal([]string{"keeper"}, personal)
}
