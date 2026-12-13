package pdgen_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/compiler/protogen"

	"github.com/lesomnus/payday/internal/pdgen"
)

// written is a schema of entities that are written and never added: a plate,
// behind the wall, whose robot moves and whose slug goes through its tenant;
// a tag whose tenant moves; a note with a Patch that moves nothing and names
// nothing; and a shelf, which is not behind the wall, whose robot moves. And
// a robot, added as any entity is.
const written = `
message Robot {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string alias = 4;
  option (orm.message) = {
    rpc: {add: {}, get: {}, patch: {}, apply: {}, erase: {}}
    indexes: [{name: "slug", refs: [{name: "alias", number: 4}, {name: "tenant", number: 2}], unique: true}]
  };
  option (payday.entity) = {domain: 7, erase: {hard: {}}};
}

message Plate {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string alias = 4;
  Robot robot = 8 [(orm.edge) = {nullable: true}];
  option (orm.message) = {
    rpc: {get: {}, patch: {}, apply: {}}
    indexes: [{name: "slug", refs: [{name: "alias", number: 4}, {name: "tenant", number: 2}], unique: true}]
  };
  option (payday.entity) = {domain: 9, erase: {hard: {}}};
}

message Tag {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {}];
  option (orm.message) = {rpc: {get: {}, patch: {}}};
  option (payday.entity) = {domain: 10, erase: {hard: {}}};
}

message Note {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string text = 8;
  option (orm.message) = {rpc: {get: {}, patch: {}, apply: {}}};
  option (payday.entity) = {domain: 11, erase: {hard: {}}};
}

message Shelf {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Robot robot = 8 [(orm.edge) = {nullable: true}];
  option (orm.message) = {rpc: {get: {}, patch: {}, apply: {}}};
  option (payday.entity) = {domain: 12, global: {}, erase: {hard: {}}};
}
`

// TestTheGateAsksAWriteOfEveryEntityThatHasIt: what the gate asks of a Patch
// and an Apply -- every edge it can move onto a row behind the wall, every
// row its own name goes through -- it asks of every entity that has the RPC,
// whether or not the entity has an Add. An entity with no Add has no `admit`
// and puts no rule of an Add on the server behind; one whose write moves
// nothing and names nothing has no type of the gate's at all.
func TestTheGateAsksAWriteOfEveryEntityThatHasIt(t *testing.T) {
	x := require.New(t)

	s, p, err := readPlugin(t, map[string]string{"test/schema.proto": inPkg("fleet", ownAll(t)+written)})
	x.NoError(err, "a schema of entities written and never added is accepted")

	g := p.NewGeneratedFile("pd.go", "example.com/app/server/pd")
	g.P("package pd")
	g.P()
	pdgen.EmitGate(g, s, pdgen.Paths{Ent: "example.com/app/internal/ent", Bare: "example.com/app/server/bare"}, protogen.GoImportPath("example.com/app"))
	b, err := g.Content()
	x.NoError(err)
	out := string(b)

	body := func(fn string) string {
		at := strings.Index(out, fn)
		x.GreaterOrEqual(at, 0, "no %s in what the gate wrote", fn)
		v := out[at:]
		if end := strings.Index(v[1:], "\nfunc "); end >= 0 {
			v = v[:end+1]
		}
		return v
	}
	reads := func(e string) string {
		return `seen.Visible(ctx, s.Gate.drv, "` + e + `", ref, func() error {`
	}

	x.Contains(out, "func (s gateRobot) admit(", "an Add is admitted as it was")

	for _, e := range []string{"Plate", "Tag", "Shelf"} {
		x.Contains(out, "type gate"+e+" struct {", e)
		x.Contains(out, "func (s Gate) "+e+"() app."+e+"ServiceServer {\n\treturn guarded"+e+"{gate"+e+"{s, s.Next()."+e+"()}}\n}", e)
		x.NotContains(out, "func (s gate"+e+") admit(", "%s has no Add", e)
		x.NotContains(out, "bare."+e+"WithAddRule(", "%s has no Add", e)
	}

	for _, verb := range []string{"Patch", "Apply"} {
		plate := body("func (s gate" + "Plate) " + verb + "(")
		x.Contains(plate, reads("Robot"), "%s of a plate: the robot it moves onto", verb)
		x.NotContains(plate, "s.Gate.through", "%s of a plate: the tenant its slug goes through is the server behind's to narrow", verb)

		shelf := body("func (s gate" + "Shelf) " + verb + "(")
		x.Contains(shelf, reads("Robot"), "%s of a shelf, which is not behind the wall, onto a robot, which is", verb)
	}

	tag := body("func (s gateTag) Patch(")
	x.Contains(tag, "if ref := req.GetTenant(); ref != nil {", "a tenant that moves is an edge that moves")
	x.Contains(tag, reads("Tenant"))
	x.NotContains(out, "func (s gateTag) Apply(", "a tag has no Apply")

	x.NotContains(out, "gateNote", "nothing to ask of a note's write, so nothing of the gate's around it")
}

// TestAnRpcCalledWhatTheGatesTypeHoldsIsRefusedWithNoAdd: the gate's type
// around a service of an entity with a Patch and no Add holds the gate as a
// field, as it does around one with an Add, and an RPC of that name is
// refused for it.
func TestAnRpcCalledWhatTheGatesTypeHoldsIsRefusedWithNoAdd(t *testing.T) {
	svc := "\nmessage Word {}\nservice PlateService {\n  rpc Gate(Word) returns (Word);\n}\n"
	_, err := readFiles(t, map[string]string{"test/schema.proto": inPkg("fleet", ownAll(t)+written+svc)})
	require.Error(t, err)
	require.Contains(t, err.Error(), "PlateService/Gate is called what gatePlate holds as a field")
}

// added is a schema of entities not behind the wall that are added: a crate,
// global, whose robot is set at Add; a bin, global and with a stamp, the
// same; and a fleet, global, which a crate may name too.
const added = `
message Robot {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  option (orm.message) = {rpc: {add: {}, get: {}}};
  option (payday.entity) = {domain: 7, erase: {hard: {}}};
}

message Fleet {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  option (orm.message) = {rpc: {add: {}, get: {}}};
  option (payday.entity) = {domain: 8, global: {}, erase: {hard: {}}};
}

message Crate {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Robot robot = 8 [(orm.edge) = {nullable: true, immutable: true}];
  Fleet fleet = 9 [(orm.edge) = {nullable: true, immutable: true}];
  option (orm.message) = {rpc: {add: {many: {}}, get: {}}};
  option (payday.entity) = {domain: 9, global: {}, erase: {hard: {}}};
}

message Bin {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Robot robot = 8 [(orm.edge) = {nullable: true, immutable: true}];
  string mark = 10 [(orm.field) = {nullable: true}, (payday.field) = {stamped: true}];
  option (orm.message) = {rpc: {add: {many: {}}, get: {}}};
  option (payday.entity) = {domain: 10, global: {}, erase: {hard: {}}};
}
`

// TestAnAddOfAnEntityNotBehindTheWallReadsItsEdgesOntoRowsBehindIt: every
// edge an Add or an AddMany sets onto a row behind the wall is read through
// the wall, whatever entity holds the edge -- one not behind the wall, with a
// stamp or without, as well. An edge onto a global row is not read: there is
// nothing to see past.
func TestAnAddOfAnEntityNotBehindTheWallReadsItsEdgesOntoRowsBehindIt(t *testing.T) {
	x := require.New(t)

	s, p, err := readPlugin(t, map[string]string{"test/schema.proto": inPkg("fleet", ownAll(t)+added)})
	x.NoError(err)

	g := p.NewGeneratedFile("pd.go", "example.com/app/server/pd")
	g.P("package pd")
	g.P()
	pdgen.EmitGate(g, s, pdgen.Paths{Ent: "example.com/app/internal/ent", Bare: "example.com/app/server/bare"}, protogen.GoImportPath("example.com/app"))
	b, err := g.Content()
	x.NoError(err)
	out := string(b)

	for _, e := range []string{"Crate", "Bin"} {
		t.Run(e, func(t *testing.T) {
			x := require.New(t)
			at := strings.Index(out, "func (s gate"+e+") admit(")
			x.GreaterOrEqual(at, 0, "nothing admits an Add of a %s", e)
			admit := out[at:]
			if end := strings.Index(admit[1:], "\nfunc "); end >= 0 {
				admit = admit[:end+1]
			}
			x.Contains(admit, "if ref := req.GetRobot(); ref != nil {", "%s: the robot it is added onto", e)
			x.Contains(admit, `seen.Visible(ctx, s.Gate.drv, "Robot", ref, func() error {`, e)
			x.NotContains(admit, `"Fleet"`, "%s: a fleet is global, and nothing is behind it", e)
			x.Contains(out, "bare."+e+"WithAddRule(", "%s: the rule is the Add's and every item of an AddMany's", e)
		})
	}
}

// TestTheGateBuildsWithoutAStoreWhereThereIsNothingToClaim: a gate whose
// schema has files it claims refuses to build without a store, naming them,
// and one whose schema has none builds as it did -- an app with no file is
// not made to configure where files are kept.
func TestTheGateBuildsWithoutAStoreWhereThereIsNothingToClaim(t *testing.T) {
	const box = `
import "payday/asset.proto";
message Box {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  payday.Asset label = 8 [(orm.field) = {nullable: true}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}}};
  option (payday.entity) = {domain: 13, erase: {hard: {}}};
}
`
	build := func(t *testing.T, src string) string {
		t.Helper()
		x := require.New(t)

		s, p, err := readPlugin(t, map[string]string{"test/schema.proto": inPkg("fleet", ownAll(t)+src)})
		x.NoError(err)

		g := p.NewGeneratedFile("pd.go", "example.com/app/server/pd")
		g.P("package pd")
		g.P()
		pdgen.EmitGate(g, s, pdgen.Paths{Ent: "example.com/app/internal/ent", Bare: "example.com/app/server/bare"}, protogen.GoImportPath("example.com/app"))
		b, err := g.Content()
		x.NoError(err)

		at := strings.Index(string(b), "func (b gateBuilder) Build(")
		x.GreaterOrEqual(at, 0, "no Build in what the gate wrote")
		v := string(b)[at:]
		if end := strings.Index(v[1:], "\nfunc "); end >= 0 {
			v = v[:end+1]
		}
		return v
	}

	t.Run("none", func(t *testing.T) {
		x := require.New(t)
		v := build(t, written)
		x.NotContains(v, "given no store")
	})
	t.Run("one", func(t *testing.T) {
		x := require.New(t)
		v := build(t, written+box)
		x.Contains(v, "if b.assets == nil {")
		x.Contains(v, "fleet.Box.label is a file the gate claims")
	})
}

// TestTheGateStacksTheSecretLayerBeneathItself: where the schema declares a
// secret an answer can carry, the gate is made over the Secret layer, so a
// stack with a gate clears it with nothing in its list of layers to say so;
// and where it declares none there is no Secret layer, and the gate is made
// over what it is given.
func TestTheGateStacksTheSecretLayerBeneathItself(t *testing.T) {
	newGate := func(t *testing.T, src string) string {
		t.Helper()
		x := require.New(t)

		s, p, err := readPlugin(t, map[string]string{"test/schema.proto": inPkg("fleet", ownAll(t)+src)})
		x.NoError(err)

		g := p.NewGeneratedFile("pd.go", "example.com/app/server/pd")
		g.P("package pd")
		g.P()
		paths := pdgen.Paths{Ent: "example.com/app/internal/ent", Bare: "example.com/app/server/bare"}
		pdgen.EmitGate(g, s, paths, protogen.GoImportPath("example.com/app"))
		pdgen.EmitSecret(g, s, paths, protogen.GoImportPath("example.com/app"))
		b, err := g.Content()
		x.NoError(err)

		at := strings.Index(string(b), "func NewGate(")
		x.GreaterOrEqual(at, 0, "no NewGate in what the gate wrote")
		v := string(b)[at:]
		if end := strings.Index(v, "\n}\n"); end >= 0 {
			v = v[:end+3]
		}
		return v + map[bool]string{true: "\n// secret layer written", false: ""}[strings.Contains(string(b), "func NewSecret(")]
	}

	t.Run("a secret", func(t *testing.T) {
		x := require.New(t)
		v := newGate(t, tenantedRobot+patcher)
		x.Contains(v, "NewSecret(next)", "the gate is not made over the Secret layer")
		x.Contains(v, "secret layer written")
	})
	t.Run("none", func(t *testing.T) {
		x := require.New(t)
		v := newGate(t, tenantedRobot)
		x.NotContains(v, "NewSecret", "a schema with no secret has no layer to stack")
		x.NotContains(v, "secret layer written")
	})
}
