package pdgen_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdgen"
)

// TestTheNameTableSaysWhatHoldsARowAndWhoCalls: each entity's Parents in
// `pd.RelationNames` are the edges to the rows it can hang from, nearest
// first -- the set at field 3 when it has one, optional or required, then the
// first edge on its way to its tenant, each once -- and none for the shapes
// with no such edge; and the holder, and only the holder, is a Subject.
func TestTheNameTableSaysWhatHoldsARowAndWhoCalls(t *testing.T) {
	x := require.New(t)
	const shapes = `
message Site {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 8, tenanted: {via: "tenant"}, erase: {hard: {}}};
}

message Robot {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  Site site = 3 [(orm.edge) = {nullable: true}];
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

	x.Equal([]string{"site", "tenant"}, parents("fleet.Robot"), "an optional set, before the tenant a row without one hangs from")
	x.Equal([]string{"site", "tenant"}, parents("fleet.Arm"), "a required set, the same")
	x.Equal([]string{"tenant"}, parents("fleet.Site"), "the tenant, with no set")
	x.Equal([]string{"tenant"}, parents("fleet.Holder"))
	x.Equal([]string{"robot"}, parents("fleet.Part"), "the first edge on its way to a tenant two edges away")
	x.Nil(parents("fleet.Fleet"), "global")
	x.Nil(parents("fleet.Tenant"), "the tenant itself")
	x.Nil(parents("fleet.Audit"), "a tenant named by a column")

	for _, v := range []string{"Holder", "Robot", "Site", "Part", "Fleet", "Tenant", "Audit"} {
		x.Equal(v == "Holder", strings.Contains(of("fleet."+v), "Subject: true"), v)
	}
}
