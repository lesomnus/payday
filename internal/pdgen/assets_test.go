package pdgen_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdgen"
)

// TestTheReadOfTheFilesIsEveryColumnThatIsAFile: what is read of the rows to
// know which files they refer to (payday#416) is every field that is a
// `payday.Asset` -- the one the gate claims and the stamped one an app's
// layer writes alike -- and a schema with none has the same functions over no
// column, so one wiring serves both.
func TestTheReadOfTheFilesIsEveryColumnThatIsAFile(t *testing.T) {
	const box = `
import "payday/asset.proto";
message Box {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  payday.Asset label = 8 [(orm.field) = {nullable: true}];
  payday.Asset seal = 9 [(orm.field) = {nullable: true}, (payday.field) = {stamped: true}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}}};
  option (payday.entity) = {domain: 13, erase: {hard: {}}};
}
`
	emit := func(t *testing.T, src string) (string, []string) {
		t.Helper()
		x := require.New(t)

		s, p, err := readPlugin(t, map[string]string{"test/schema.proto": inPkg("fleet", ownAll(t)+src)})
		x.NoError(err)

		g := p.NewGeneratedFile("pd.go", "example.com/app/server/pd")
		g.P("package pd")
		g.P()
		pdgen.EmitAssets(g, s, pdgen.Paths{Ent: "example.com/app/internal/ent", Bare: "example.com/app/server/bare"})
		b, err := g.Content()
		x.NoError(err)

		return string(b), s.AssetColumns()
	}

	t.Run("claimed and stamped", func(t *testing.T) {
		x := require.New(t)
		v, cols := emit(t, written+box)
		x.Equal([]string{"fleet.Box.label", "fleet.Box.seal"}, cols)
		x.Contains(v, "read: assetRefsBoxLabel}")
		x.Contains(v, "read: assetRefsBoxSeal}", "a stamped file is a file a row refers to")
		x.Regexp(`Select\(\w+\.FieldId, \w+\.FieldSeal\)`, v)
	})
	t.Run("inside a column", func(t *testing.T) {
		x := require.New(t)
		v, cols := emit(t, written+`
import "payday/asset.proto";
message Page {
  payday.Asset file = 1;
}
message Book {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  Page cover = 8 [(orm.field) = {nullable: true}];
  repeated Page pages = 9;
  map<string, payday.Asset> sheets = 10;
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}}};
  option (payday.entity) = {domain: 13, erase: {hard: {}}};
}
`)
		x.Equal([]string{"fleet.Book.cover", "fleet.Book.pages", "fleet.Book.sheets"}, cols)
		x.Contains(v, "if !assetRefsIn(v.Cover, yield) {", "a message's files are not walked")
		x.Contains(v, "for _, e := range v.Pages {", "a list's files are not walked")
		x.Contains(v, "for _, e := range v.Sheets {", "a map's files are not walked")
		x.Contains(v, "func assetRefsIn(")
	})
	t.Run("none", func(t *testing.T) {
		x := require.New(t)
		v, cols := emit(t, written)
		x.Empty(cols)
		x.Regexp(`var assetColumns = \[\]assetColumn\{\s*\}`, v)
		x.NotContains(v, "func assetRefsRobot")
		x.NotContains(v, "func assetRefsIn(", "a package of no file inside a column has the walk of one")
		for _, f := range []string{"func AssetRefs(", "func AssetErase("} {
			x.True(strings.Contains(v, f), "%s is not in a package of no files", f)
		}
		for _, f := range []string{"AssetSweeping", "AssetTidy", "AssetsReferredBy", "AssetOption"} {
			x.False(strings.Contains(v, f), "%s is written, and nothing runs a pass any more", f)
		}
	})
}
