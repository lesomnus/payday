package pdgen_test

import (
	"strings"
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

// TestTheGateReadsWhatAWritesNameGoesThrough: a Patch and an Apply read, before
// they go on, every row their own reference can be named through -- the
// robot's slug, its tenant; the bay's index, the robot it names, which is read
// by its own Get and so through whatever the robot is named by -- and a name
// that goes through nothing is not read. Each through `Gate.through<E>`, which
// is written once for every entity a name goes through, reads the row with the
// scope alone -- marked for the Sink, and remembered apart from an edge's
// read -- and sends a row the caller cannot see on as the identifier of no
// row. The Sink's Get of each such entity, and of no other, answers that read
// from the server behind.
func TestTheGateReadsWhatAWritesNameGoesThrough(t *testing.T) {
	x := require.New(t)

	s, p, err := readPlugin(t, map[string]string{"test/schema.proto": inPkg("fleet", ownAll(t)+namedThrough)})
	x.NoError(err)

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

	for _, verb := range []string{"Patch", "Apply"} {
		robot := body("func (s gateRobot) " + verb + "(")
		x.Contains(robot, "if n := req.GetRef().GetSlug(); n != nil {", verb)
		x.Contains(robot, "s.Gate.throughTenant(ctx, ref)", verb)
		x.Contains(robot, "req.GetRef().GetSlug().SetTenant(to)", verb)

		bay := body("func (s gateBay) " + verb + "(")
		x.Contains(bay, "if n := req.GetRef().GetSpot(); n != nil {", verb)
		x.Contains(bay, "s.Gate.throughRobot(ctx, ref)", verb)
		x.Contains(bay, "req.GetRef().GetSpot().SetRobot(to)", verb)
		x.NotContains(bay, "throughTenant", "%s: the robot's own name is read by the robot's Get", verb)

		x.NotContains(out, "func (s gateDock) "+verb+"(", "a name that goes through nothing is not read")
	}

	// Neither moves an edge, so the plan the document compiles to is asked
	// nothing: it is compiled for the refusal alone, and a name for it would
	// be a variable declared and not used, which does not build.
	for _, e := range []string{"Robot", "Bay"} {
		apply := body("func (s gate" + e + ") Apply(")
		x.Contains(apply, "_, err := ormpatch.Compile(gate"+e+"Entity, req.GetPatch())", e)
		x.NotContains(apply, "plan", e)
	}

	for _, e := range []string{"Tenant", "Robot"} {
		through := body("func (s Gate) through" + e + "(")
		x.Equal(1, strings.Count(out, "func (s Gate) through"+e+"("), e)
		x.Contains(through, `seen.Walled(ctx, s.drv, "`+e+`", ref,`, e)
		x.NotContains(through, "seen.Visible(", e)
		x.Contains(through, "req := app."+e+"GetRequest_builder{Ref: ref}.Build()", e)
		x.Contains(through, "s.Next()."+e+"().Get(pdStep(ctx, req), req)", e)
		x.Contains(through, "case codes.NotFound:", e)
		x.Contains(through, "pdid.None("+e+"Domain)", e)
	}
	x.NotContains(out, "func (s Gate) throughDock(", "nothing is named through a dock")
	x.NotContains(out, "func (s Gate) throughBay(", "nothing is named through a bay")
	x.Equal(1, strings.Count(out, "func pdStep("))
	x.Contains(body("func pdStepOf("), "return ok && (r.req == req || proto.Equal(r.req, req)) && r.done.CompareAndSwap(false, true)",
		"the gate's read of a step, or a copy of it, once")

	sink := p.NewGeneratedFile("sink.go", "example.com/app/server/pd")
	sink.P("package pd")
	sink.P()
	pdgen.EmitSink(sink, s, pdgen.Paths{Ent: "example.com/app/internal/ent", Bare: "example.com/app/server/bare"}, protogen.GoImportPath("example.com/app"))
	b, err = sink.Content()
	x.NoError(err)
	out = string(b)
	for e, step := range map[string]bool{"Tenant": true, "Robot": true, "Bay": false, "Dock": false} {
		get := body("func (s sink" + e + ") Get(")
		x.Equal(step, strings.Contains(get, "if pdStepOf(ctx, req) {\n\t\treturn s."+e+"ServiceServer.Get(ctx, req)\n\t}"), "%s:\n%s", e, get)
	}
}
