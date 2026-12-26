package pdgen_test

import (
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdgen"
	"github.com/lesomnus/payday/pdpb"
)

// TestEveryOwnTableIsSomebodys: a marker added to `payday.Own` is not
// generated from until `tableOf` says whose the rows of its table are.
func TestEveryOwnTableIsSomebodys(t *testing.T) {
	for n, name := range pdpb.Own_name {
		require.NotPanics(t, func() { require.NotZero(t, pdgen.TableOfOwn(pdpb.Own(n)), name) }, name)
	}
	require.Panics(t, func() { pdgen.TableOfOwn(pdpb.Own(9999)) })
}

// TestTablesComeBeforeWhatTheyReferTo: whatever the names say, and through a
// global entity; and two that refer to each other cost nobody else the order.
func TestTablesComeBeforeWhatTheyReferTo(t *testing.T) {
	x := require.New(t)

	const mine = `Tenant tenant = 2 [(orm.edge) = {immutable: true}];`
	s, p, err := readPlugin(t, map[string]string{"test/schema.proto": inPkg("test", tenant+
		entity("Plan", `domain: 20, global: {}`)+
		entity("Zone", `domain: 21`, mine, `Zone within = 8 [(orm.edge) = {nullable: true}];`, `Plan plan = 9 [(orm.edge) = {}];`)+
		entity("Arm", `domain: 22`, mine, `Zone zone = 8 [(orm.edge) = {}];`, `Base base = 9 [(orm.edge) = {nullable: true}];`)+
		entity("Base", `domain: 23`, mine, `Arm arm = 8 [(orm.edge) = {nullable: true}];`)+
		entity("Tool", `domain: 24, tenanted: {via: "arm.tenant"}`, `Arm arm = 8 [(orm.edge) = {immutable: true}];`))})
	x.NoError(err)

	g := p.NewGeneratedFile("pd.go", "example.com/app/server/pd")
	g.P("package pd")
	pdgen.EmitTables(g, s)
	b, err := g.Content()
	x.NoError(err)

	of, at := map[string]string{}, map[string]int{}
	for i, m := range regexp.MustCompile(`\{Name: "(\w+)", Domain: \w+Domain, Of: tables\.(\w+)\}`).FindAllStringSubmatch(string(b), -1) {
		of[m[1]], at[m[1]] = m[2], i
	}
	x.Equal(map[string]string{
		"tenant": "OfTenant", "plan": "Global", "zone": "OfTenant", "arm": "OfTenant", "base": "OfTenant", "tool": "OfTenant",
	}, of)

	for _, v := range [][2]string{
		{"tool", "arm"}, {"arm", "zone"}, {"zone", "plan"}, {"zone", "tenant"},
		// Of the two in the circle, both before what is outside it.
		{"base", "zone"}, {"base", "tenant"}, {"tool", "base"},
	} {
		x.Less(at[v[0]], at[v[1]], "%s refers to %s: %v", v[0], v[1], at)
	}
}
