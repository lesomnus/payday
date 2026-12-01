package pdgen_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdgen"
)

// shapes is an entity of each shape a row can hang from, for the name table
// and for what else asks which row holds an edge's key.
//
// Site.robot and Robot.site are one relation, a one-to-one: Robot.site is
// written `from` Site.robot, and so is the side that holds the key -- the
// side Robot declares its set on. Arm.site is the many-to-one beside it, an
// ordinary edge whose key its own row holds. `pd gen` cannot generate an app
// with a one-to-one today (see holdsKey), so these tests are the only place
// the shape is tried.
const shapes = `
message Site {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  Robot robot = 8 [(orm.edge) = {nullable: true}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 8, tenanted: {via: "tenant"}, erase: {hard: {}}};
}

message Robot {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  Site site = 3 [(orm.edge) = {from: {name: "robot", number: 8}, nullable: true}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 7, tenanted: {via: "tenant"}, erase: {hard: {}}};
}

message Arm {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  Site site = 3 [(orm.edge) = {}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 11, tenanted: {via: "tenant"}, erase: {hard: {}}};
}

message Part {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Robot robot = 2 [(orm.edge) = {immutable: true}];
  option (orm.message) = {rpc: {add: {}, get: {}}};
  option (payday.entity) = {domain: 9, tenanted: {via: "robot.tenant"}, erase: {hard: {}}};
}

message Fleet {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  option (orm.message) = {rpc: {add: {}, get: {}}};
  option (payday.entity) = {domain: 10, global: {}, erase: {hard: {}}};
}
`

// TestTheNameTableSaysWhatHoldsARowAndWhoCalls: each entity's Parents in
// `pd.RelationNames` are the edges to the rows it can hang from, nearest
// first -- the set at field 3 when it has one, optional or required, then the
// first edge on its way to its tenant, each once -- and none for the shapes
// with no such edge; and the holder, and only the holder, is a Subject.
//
// Its Edges are the edges whose key its row holds: of a one-to-one, the side
// written `from` the other, and not the other -- so a set declared on that
// side is a parent, and the other side names no parent of its own.
func TestTheNameTableSaysWhatHoldsARowAndWhoCalls(t *testing.T) {
	x := require.New(t)
	s, p, err := readPlugin(t, map[string]string{"test/schema.proto": inPkg("fleet", ownAll(t)+shapes)})
	x.NoError(err)
	g := p.NewGeneratedFile("pd.go", "example.com/app/server/pd")
	g.P("package pd")
	g.P()
	pdgen.EmitRelationNames(g, s, pdgen.Paths{Ent: "example.com/app/internal/ent", Bare: "example.com/app/server/bare"})
	b, err := g.Content()
	x.NoError(err)
	out := string(b)

	of := func(entity string) string {
		m := regexp.MustCompile(`(?s)Entity:\s+"` + regexp.QuoteMeta(entity) + `",.*?\n\t},`).FindString(out)
		x.NotEmpty(m, "%s is not in the name table", entity)
		return m
	}
	parents := func(entity string) []string {
		m := regexp.MustCompile(`(?s)Parents:\s+\[\]string\{(.*?)\}`).FindStringSubmatch(of(entity))
		if m == nil {
			return nil
		}
		out := []string{}
		for _, v := range regexp.MustCompile(`"([^"]+)"`).FindAllStringSubmatch(m[1], -1) {
			out = append(out, v[1])
		}
		return out
	}
	edges := func(entity string) []string {
		out := []string{}
		for _, v := range regexp.MustCompile(`\{Field: "([^"]+)", Entity: "[^"]+"\}`).FindAllStringSubmatch(of(entity), -1) {
			out = append(out, v[1])
		}
		return out
	}

	x.Equal([]string{"tenant", "site"}, edges("fleet.Robot"), "the side of a one-to-one written from the other holds its key")
	x.Equal([]string{"tenant"}, edges("fleet.Site"), "and the side it is written from does not")
	x.Equal([]string{"tenant", "site"}, edges("fleet.Arm"), "a many-to-one, held by the row that declares it")
	x.Equal([]string{"robot"}, edges("fleet.Part"))

	x.Equal([]string{"site", "tenant"}, parents("fleet.Robot"), "an optional set, on the side of a one-to-one that holds it, before the tenant a row without one hangs from")
	x.Equal([]string{"site", "tenant"}, parents("fleet.Arm"), "a required set of a many-to-one, the same")
	x.Equal([]string{"tenant"}, parents("fleet.Site"), "the tenant, with no set: the one-to-one's other side is not one")
	x.Equal([]string{"tenant"}, parents("fleet.Holder"))
	x.Equal([]string{"robot"}, parents("fleet.Part"), "the first edge on its way to a tenant two edges away")
	x.Nil(parents("fleet.Fleet"), "global")
	x.Nil(parents("fleet.Tenant"), "the tenant itself")
	x.Nil(parents("fleet.Audit"), "a tenant named by a column")

	for _, v := range []string{"Holder", "Robot", "Site", "Part", "Fleet", "Tenant", "Audit"} {
		x.Equal(v == "Holder", strings.Contains(of("fleet."+v), "Subject: true"), v)
	}
}

// TestAMeterAsksSetOnlyOfAnEdgeItsRowHolds: `set:` of an edge is a predicate
// on the counted row's own key column, so it is said of the side of a
// one-to-one that holds the key, and refused of the other, whose column is on
// the rows it points at.
func TestAMeterAsksSetOnlyOfAnEdgeItsRowHolds(t *testing.T) {
	x := require.New(t)
	metering := func(meters string) string {
		return inPkg("fleet", "option (payday.app) = {meters: ["+meters+"]};\n"+ownAll(t)+shapes)
	}

	s, p, err := readPlugin(t, map[string]string{"test/schema.proto": metering(`
		{key: "acme.robots", unit: "{robot}", count: {of: "Robot", where: [{field: {name: "site", number: 3}, set: false}]}}`)})
	x.NoError(err, "the side that holds the key")
	g := p.NewGeneratedFile("meters.go", "example.com/app/server/pd")
	g.P("package pd")
	g.P()
	pdgen.EmitMeters(g, s, pdgen.Paths{Ent: "example.com/app/internal/ent", Bare: "example.com/app/server/bare"})
	b, err := g.Content()
	x.NoError(err)
	x.Contains(string(b), "entRobot.SiteIdIsNil()")

	_, err = readFiles(t, map[string]string{"test/schema.proto": metering(`
		{key: "acme.sites", unit: "{site}", count: {of: "Site", where: [{field: {name: "robot", number: 8}, set: true}]}}`)})
	x.ErrorContains(err, `where: "robot" is held by the rows it points at and not by this one`, "the side that does not")

	// Arm.site, the many-to-one, is not nullable, so `set:` of it is refused
	// all the same -- but for that, which is asked only of an edge its row
	// holds.
	_, err = readFiles(t, map[string]string{"test/schema.proto": metering(`
		{key: "acme.arms", unit: "{arm}", count: {of: "Arm", where: [{field: {name: "site", number: 3}, set: true}]}}`)})
	x.ErrorContains(err, `where: "site" is never null`, "a many-to-one, as before")
}

// TestAResourceImageIsMatchedByTheKeysItsRowHolds: a resource image is
// matched against its row by the row's own columns, and of an edge that is
// the key column the row holds -- the side of a one-to-one written from the
// other, and not the other, whose column is on the rows it points at.
func TestAResourceImageIsMatchedByTheKeysItsRowHolds(t *testing.T) {
	x := require.New(t)
	s, p, err := readPlugin(t, map[string]string{"test/schema.proto": inPkg("fleet", ownAll(t)+shapes)})
	x.NoError(err)

	g := p.NewGeneratedFile("pd.go", "example.com/app/server/pd")
	g.P("package pd")
	g.P()
	pdgen.EmitResources(g, s, pdgen.Paths{Ent: "example.com/app/internal/ent", Bare: "example.com/app/server/bare"}, "example.com/app")
	b, err := g.Content()
	x.NoError(err)
	out := strings.Join(strings.Fields(string(b)), " ")
	body := func(from string) string {
		at := strings.Index(out, from)
		x.GreaterOrEqual(at, 0, "%s is not written", from)
		v := out[at+len(from):]
		if end := strings.Index(v, " case *"); end >= 0 {
			v = v[:end]
		}
		return v
	}

	x.Contains(body("case *app.Robot:"), "{Number: 3, Name: entRobot.SiteColumn,", "the side of a one-to-one that holds the key")
	x.NotContains(body("case *app.Site:"), "Number: 8,", "the side that does not")
	x.Contains(body("case *app.Arm:"), "{Number: 3, Name: entArm.SiteColumn,", "a many-to-one, as before")
}

// TestTheSingleSideOfAManyToOneWrittenFromItsListHoldsTheKey: the rule is
// not only about a one-to-one. A many-to-one may be declared from its list --
// Arm.site written `from` Site.arms -- and its single side then has an
// Inverse, and still holds the key: an edge that is not a list does, unless
// it is the To side of a one-to-one, and Site.arms is a list. The test the
// three places used to ask, `Inverse() == nil`, took it for the side that
// does not.
func TestTheSingleSideOfAManyToOneWrittenFromItsListHoldsTheKey(t *testing.T) {
	x := require.New(t)
	fromList := func(t *testing.T, head string) string {
		src := strings.Replace(shapes, "  Robot robot = 8 [(orm.edge) = {nullable: true}];\n",
			"  Robot robot = 8 [(orm.edge) = {nullable: true}];\n  repeated Arm arms = 9 [(orm.edge) = {}];\n", 1)
		src = strings.Replace(src, `Site site = 3 [(orm.edge) = {}];`, `Site site = 3 [(orm.edge) = {from: {name: "arms", number: 9}}];`, 1)
		x.NotEqual(shapes, src)
		return inPkg("fleet", head+ownAll(t)+src)
	}
	paths := pdgen.Paths{Ent: "example.com/app/internal/ent", Bare: "example.com/app/server/bare"}

	s, p, err := readPlugin(t, map[string]string{"test/schema.proto": fromList(t, "")})
	x.NoError(err)
	g := p.NewGeneratedFile("pd.go", "example.com/app/server/pd")
	g.P("package pd")
	g.P()
	pdgen.EmitRelationNames(g, s, paths)
	pdgen.EmitResources(g, s, paths, "example.com/app")
	b, err := g.Content()
	x.NoError(err)
	out := strings.Join(strings.Fields(string(b)), " ")
	of := func(entity string) string {
		m := regexp.MustCompile(`(?s)Entity:\s+"` + regexp.QuoteMeta(entity) + `",.*?\n\t},`).FindString(string(b))
		x.NotEmpty(m, "%s is not in the name table", entity)
		return strings.Join(strings.Fields(m), " ")
	}

	x.Contains(of("fleet.Arm"), `{Field: "site", Entity: "fleet.Site"}`, "the name table")
	x.Contains(of("fleet.Arm"), `Parents: []string{ "site", "tenant", }`)
	x.NotContains(of("fleet.Site"), `Field: "arms"`, "the list side holds none")

	at := strings.Index(out, "case *app.Arm:")
	x.GreaterOrEqual(at, 0)
	x.Contains(out[at:], "{Number: 3, Name: entArm.SiteColumn,", "the resource image")

	_, err = readFiles(t, map[string]string{"test/schema.proto": fromList(t, `option (payday.app) = {meters: [
		{key: "acme.arms", unit: "{arm}", count: {of: "Arm", where: [{field: {name: "site", number: 3}, set: true}]}}]};
`)})
	x.ErrorContains(err, `where: "site" is never null`, "a meter: refused, but for being required, which is asked only of an edge its row holds")
}

// TestAWriteCarriesWhatItClearsOfTheEdgesItsRowHolds: whether a Patch and an
// Apply carry the edges they clear is asked by the rule the name table is
// written by (holdsKey), so the two cannot disagree. An optional set declared
// `from` its list -- Arm.site from Site.arms -- is in the table, is a parent,
// and its writes carry `cleared`; so is the side of a one-to-one written from
// the other, Robot.site. The side that holds no key, Site.robot, is in
// neither: a Site's writes carry nothing of it. Asked as `!IsList() &&
// Inverse() == nil`, it was the other way round on all three, and a
// `cell_null` of a set declared from its list detached the row with nothing
// said.
func TestAWriteCarriesWhatItClearsOfTheEdgesItsRowHolds(t *testing.T) {
	x := require.New(t)
	src := strings.Replace(shapes, "  Robot robot = 8 [(orm.edge) = {nullable: true}];\n",
		"  Robot robot = 8 [(orm.edge) = {nullable: true}];\n  repeated Arm arms = 9 [(orm.edge) = {}];\n", 1)
	src = strings.Replace(src, `Site site = 3 [(orm.edge) = {}];`, `Site site = 3 [(orm.edge) = {nullable: true, from: {name: "arms", number: 9}}];`, 1)
	src = strings.ReplaceAll(src, `rpc: {add: {}, get: {}, patch: {}, erase: {}}`, `rpc: {add: {}, get: {}, patch: {}, apply: {}, erase: {}}`)
	x.Equal(3, strings.Count(src, "apply: {}"))

	s, p, err := readPlugin(t, map[string]string{"test/schema.proto": inPkg("fleet", ownAll(t)+src)})
	x.NoError(err)
	paths := pdgen.Paths{Ent: "example.com/app/internal/ent", Bare: "example.com/app/server/bare"}
	g := p.NewGeneratedFile("pd.go", "example.com/app/server/pd")
	g.P("package pd")
	g.P()
	pdgen.EmitRelationNames(g, s, paths)
	pdgen.EmitSink(g, s, paths, "example.com/app")
	b, err := g.Content()
	x.NoError(err)
	out := strings.Join(strings.Fields(string(b)), " ")
	of := func(entity string) string {
		m := regexp.MustCompile(`(?s)Entity:\s+"` + regexp.QuoteMeta(entity) + `",.*?\n\t},`).FindString(string(b))
		x.NotEmpty(m, "%s is not in the name table", entity)
		return strings.Join(strings.Fields(m), " ")
	}
	method := func(name string) string {
		at := strings.Index(out, "func (s sink"+name+"(")
		x.GreaterOrEqual(at, 0, "%s is not written", name)
		v := out[at:]
		return v[:strings.Index(v[1:], "func ")+1]
	}

	x.Contains(of("fleet.Arm"), `{Field: "site", Entity: "fleet.Site"}`)
	x.Contains(of("fleet.Arm"), `Parents: []string{ "site", "tenant", }`)
	x.NotContains(of("fleet.Site"), `Field: "robot"`)

	for _, e := range []string{"Arm", "Robot"} {
		x.Contains(method(e+") Patch"), `edges, cleared, err := pdEdges(s.relations, "fleet.`+e+`", named)`, "the %s's Patch", e)
		x.Contains(method(e+") Patch"), "pdWrite{action: relation.Patch, edges: edges, cleared: cleared}", "the %s's Patch", e)
		x.Contains(method(e+") Apply"), `edges, cleared = pdApplied(s.relations, "fleet.`+e+`", plan)`, "the %s's Apply", e)
		x.Contains(method(e+") Apply"), "pdWrite{action: relation.Patch, edges: edges, cleared: cleared}", "the %s's Apply", e)
	}
	for _, verb := range []string{"Patch", "Apply"} {
		x.NotContains(method("Site) "+verb), "cleared", "the Site's %s, whose row holds no key of the one-to-one", verb)
	}
}
