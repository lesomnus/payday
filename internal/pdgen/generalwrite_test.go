package pdgen_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdgen"
)

// generalWrite is the function [pdgen.EmitGeneralWrite] writes for a schema.
func generalWrite(t *testing.T, entities string) string {
	t.Helper()
	x := require.New(t)

	s, p, err := readPlugin(t, map[string]string{"test/schema.proto": inPkg("fleet", ownAll(t)+entities)})
	x.NoError(err)

	g := p.NewGeneratedFile("pd.go", "example.com/app/server/pd")
	g.P("package pd")
	pdgen.EmitGeneralWrite(g, s, "example.com/app")
	b, err := g.Content()
	x.NoError(err)

	return string(b)
}

// TestTheGeneralWritesAreTheVerbsTheSchemaAsksFor: each entity's own verbs and
// no others, and an RPC an overlay gives an entity without the verb is the
// app's, whatever it is called.
func TestTheGeneralWritesAreTheVerbsTheSchemaAsksFor(t *testing.T) {
	x := require.New(t)

	out := generalWrite(t, tenantedRobot+patcher+applier+`
message Word {}
service PatcherService {
  rpc Apply(Word) returns (Word);
}
service ByHandService {
  rpc Patch(Word) returns (Word);
  rpc Apply(Word) returns (Word);
}
`)
	x.Contains(out, "app.PatcherService_Patch_FullMethodName")
	x.Contains(out, "app.ApplierService_Apply_FullMethodName")
	x.NotContains(out, "PatcherService_Apply")
	x.NotContains(out, "ApplierService_Patch")
	x.NotContains(out, "ByHandService")
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "_FullMethodName") {
			x.Regexp(`_(Patch|Apply)_FullMethodName[,:]$`, l)
		}
	}
}

// TestAnAppWithNoGeneralWriteHasTheFunction: its `serve.go` passes the function
// whatever the schema holds.
func TestAnAppWithNoGeneralWriteHasTheFunction(t *testing.T) {
	x := require.New(t)

	_, p, err := readPlugin(t, map[string]string{"test/schema.proto": inPkg("fleet", ownAll(t))})
	x.NoError(err)

	g := p.NewGeneratedFile("pd.go", "example.com/app/server/pd")
	g.P("package pd")
	pdgen.EmitGeneralWrite(g, &pdgen.Schema{}, "example.com/app")
	b, err := g.Content()
	x.NoError(err)
	x.Contains(string(b), "func GeneralWrite(method string) bool {\n\treturn false\n}")
}
