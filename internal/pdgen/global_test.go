package pdgen_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/compiler/protogen"

	"github.com/lesomnus/payday/internal/pdgen"
)

// shared is an entity in no tenant, declared `global`, with `rpc` and beside it
// `svc`.
func shared(global, rpc, svc string) string {
	return `
message Shelf {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  string alias = 4;
  option (orm.message) = {rpc: {` + rpc + `}};
  option (payday.entity) = {domain: 8, erase: {hard: {}}, global: ` + global + `};
}
` + svc
}

// TestOnlyAGeneratedWriteOfAGlobalEntityIsClosed: what the gate refuses is
// what `orm` generated, by what the entity's `rpc` has. An RPC the app wrote is
// the app's to decide, though it be called what a write is.
func TestOnlyAGeneratedWriteOfAGlobalEntityIsClosed(t *testing.T) {
	svc := `
message Answer {}
service ShelfService {
  rpc Get(Answer) returns (Answer);
  rpc Erase(Answer) returns (Answer);
  rpc Patch(Answer) returns (Answer);
  rpc Audit(Answer) returns (Answer);
}
`
	gate := func(global string) string {
		s, p, err := readPlugin(t, map[string]string{"test/schema.proto": inPkg("fleet", ownAll(t)+shared(global, "add: {}, get: {}, erase: {}", svc))})
		require.NoError(t, err)
		g := p.NewGeneratedFile("gate.go", "example.com/app/server/pd")
		g.P("package pd")
		pdgen.EmitGate(g, s, pdgen.Paths{Ent: "example.com/app/internal/ent", Bare: "example.com/app/server/bare"}, protogen.GoImportPath("example.com/app"))
		body, err := g.Content()
		require.NoError(t, err)

		return string(body)
	}

	x := require.New(t)
	closed := gate("{}")
	x.Contains(closed, "gate.ErrGlobal(app.ShelfService_Erase_FullMethodName)")
	for _, m := range []string{"Get", "Patch", "Audit"} {
		x.NotContains(closed, "gate.ErrGlobal(app.ShelfService_"+m+"_FullMethodName)")
		x.Contains(closed, "gate.Direct(ctx, app.ShelfService_"+m+"_FullMethodName)")
	}
	x.NotContains(gate("{writes: {}}"), "gate.ErrGlobal(")
}

// TestWritesThatOpenNothingAreRefused: a declaration that does nothing is one
// somebody relies on.
func TestWritesThatOpenNothingAreRefused(t *testing.T) {
	x := require.New(t)

	_, err := readAs(t, "fleet", ownAll(t)+shared(`{writes: {}}, trail: {recorded: {}}`, "get: {}", ""))
	x.ErrorContains(err, "global: writes: opens")

	for _, rpc := range []string{"add: {}", "patch: {}", "apply: {}", "erase: {}"} {
		opts := shared("{writes: {}}", rpc, "")
		if rpc == "erase: {}" {
			// No server adds one, so the schema says how the trail hears of it.
			opts = shared(`{writes: {}}, trail: {recorded: {}}`, rpc, "")
		}
		_, err := readAs(t, "fleet", ownAll(t)+opts)
		x.NoError(err, rpc)
	}
}
