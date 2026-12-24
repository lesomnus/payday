package pdgen_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/compiler/protogen"

	"github.com/lesomnus/payday/internal/pdgen"
)

const everyRpc = "add: {many: {}}, get: {}, patch: {}, apply: {}, erase: {}"

// TestOnlyWhatTheSchemaClosesIsRefused: the layer has a method for each verb
// named, an AddMany with the Add, and everything else of the service is what is
// beneath it.
func TestOnlyWhatTheSchemaClosesIsRefused(t *testing.T) {
	layer := func(opts string) string {
		s, p, err := readPlugin(t, map[string]string{"test/schema.proto": inPkg("fleet", ownAll(t)+shared(opts, everyRpc, `
message Answer {}
service ShelfService {
  rpc Add(Answer) returns (Answer);
  rpc AddMany(Answer) returns (Answer);
  rpc Get(Answer) returns (Answer);
  rpc Patch(Answer) returns (Answer);
  rpc Apply(Answer) returns (Answer);
  rpc Erase(Answer) returns (Answer);
  rpc Watch(Answer) returns (stream Answer);
}
`))})
		require.NoError(t, err)
		g := p.NewGeneratedFile("closed.go", "example.com/app/server/pd")
		g.P("package pd")
		pdgen.EmitClosed(g, s, protogen.GoImportPath("example.com/app"))
		body, err := g.Content()
		require.NoError(t, err)

		return string(body)
	}

	x := require.New(t)
	const refuses = "return nil, grpcx.ErrClosed(app.ShelfService_"

	got := layer(`{writes: {}}, closed: {add: {why: "a \"release\" makes one"}, erase: {}}`)
	x.Contains(got, refuses+`Add_FullMethodName, "a \"release\" makes one")`)
	x.Contains(got, refuses+`AddMany_FullMethodName, "a \"release\" makes one")`)
	x.Contains(got, refuses+"Erase_FullMethodName)")
	for _, m := range []string{"Get", "Patch", "Apply", "Watch"} {
		x.NotContains(got, m+"_FullMethodName")
	}

	got = layer("{}, closed: {patch: {}, apply: {}}")
	x.Contains(got, refuses+"Patch_FullMethodName)")
	x.Contains(got, refuses+"Apply_FullMethodName)")
	x.NotContains(got, "Add_FullMethodName")

	// And one that closes nothing has the layer all the same, for the line
	// that stacks it.
	got = layer("{}")
	x.Contains(got, "func ClosedBuild() app.Builder")
	x.NotContains(got, "ErrClosed")
}

// TestAClosedThatClosesNothingIsRefused: a declaration that does nothing is one
// somebody relies on.
func TestAClosedThatClosesNothingIsRefused(t *testing.T) {
	for _, c := range []struct{ closed, says string }{
		{"{}", "closed: names no verb"},
		{"{patch: {}}", "closed: patch: its `rpc` has no Patch"},
		{"{add: {}, apply: {}}", "closed: apply: its `rpc` has no Apply"},
	} {
		_, err := readAs(t, "fleet", ownAll(t)+shared("{}, closed: "+c.closed, "add: {}, erase: {}", ""))
		require.ErrorContains(t, err, c.says)
	}
}
