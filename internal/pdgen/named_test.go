package pdgen_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/compiler/protogen"

	"github.com/lesomnus/payday/internal/pdgen"
)

// namedThrough is a schema of rows named through other rows: a robot by a slug
// through its tenant; a bay, which reaches its tenant through its robot, by an
// index over that robot -- a name through a name -- and a dock by an alias
// unique over the whole table, which goes through nothing. The test app has
// the first and not the second, so this is where a name through a parent is
// tried.
const namedThrough = `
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

message Bay {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Robot robot = 2 [(orm.edge) = {immutable: true}];
  string alias = 4;
  option (orm.message) = {
    rpc: {add: {}, get: {}, patch: {}, apply: {}, erase: {}}
    indexes: [{name: "spot", refs: [{name: "robot", number: 2}, {name: "alias", number: 4}], unique: true}]
  };
  option (payday.entity) = {domain: 9, tenanted: {via: "robot.tenant"}, erase: {hard: {}}};
}

message Dock {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string alias = 4 [(orm.field) = {unique: true}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, apply: {}, erase: {}}};
  option (payday.entity) = {domain: 10, erase: {hard: {}}};
}
`

// TestTheGateReadsNothingAWritesNameGoesThrough: a name is resolved within the
// scope by the server behind (`<E>PickWithin`), every row it goes through
// narrowed as the row is, so the gate has nothing to read for it. A Patch and
// an Apply of an entity whose only question would have been its name -- none
// of these moves an edge -- are not overridden, whatever they are named
// through, and the Sink's Get of an entity a name goes through is the Get of
// any other.
func TestTheGateReadsNothingAWritesNameGoesThrough(t *testing.T) {
	x := require.New(t)

	s, p, err := readPlugin(t, map[string]string{"test/schema.proto": inPkg("fleet", ownAll(t)+namedThrough)})
	x.NoError(err)

	paths := pdgen.Paths{Ent: "example.com/app/internal/ent", Bare: "example.com/app/server/bare"}
	g := p.NewGeneratedFile("pd.go", "example.com/app/server/pd")
	g.P("package pd")
	g.P()
	pdgen.EmitGate(g, s, paths, protogen.GoImportPath("example.com/app"))
	b, err := g.Content()
	x.NoError(err)
	out := string(b)

	for _, e := range []string{"Robot", "Bay", "Dock"} {
		for _, verb := range []string{"Patch", "Apply"} {
			x.NotContains(out, "func (s gate"+e+") "+verb+"(", "%s of %s: nothing to ask of it", verb, e)
		}
	}
	x.NotContains(out, "func (s Gate) through")
	x.NotContains(out, "pdStep")
	x.NotContains(out, "seen.Walled(")

	sink := p.NewGeneratedFile("sink.go", "example.com/app/server/pd")
	sink.P("package pd")
	sink.P()
	pdgen.EmitSink(sink, s, paths, protogen.GoImportPath("example.com/app"))
	b, err = sink.Content()
	x.NoError(err)
	x.NotContains(string(b), "pdStep")
}
