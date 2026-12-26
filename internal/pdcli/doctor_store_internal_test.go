package pdcli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdgen"
	"github.com/lesomnus/payday/pdpb"
)

// marked is what the doctor says of how an app of `files` brings its store up.
func marked(t *testing.T, files map[string]string) string {
	t.Helper()
	x := require.New(t)

	root := t.TempDir()
	for name, src := range files {
		p := filepath.Join(root, name)
		x.NoError(os.MkdirAll(filepath.Dir(p), 0o755))
		x.NoError(os.WriteFile(p, []byte(src), 0o644))
	}

	s := &pdgen.Schema{Entities: []*pdgen.Entity{{Own: pdpb.Own_OWN_STORE_MARK}}}
	said := []string{}
	for _, v := range doctorStore(Layout{Root: root, Work: root, Module: "github.com/acme/thing"}, s) {
		said = append(said, v.String())
	}

	return strings.Join(said, "\n")
}

// bringing is a file of package `pkg` that migrates a store and checks one,
// with `migrate` and `check` as the calls it makes around that.
func bringing(head string, migrate string, check string) string {
	return head + `

import (
	"context"

	entschema "github.com/protobuf-orm/ent/dialect/sql/schema"

	"github.com/lesomnus/payday/valid"

	"github.com/acme/thing/cmd"
	entmigrate "github.com/acme/thing/internal/ent/migrate"
	"github.com/acme/thing/server/pd"
)

func Migrate(ctx context.Context, s *cmd.Server) error {
	` + migrate + `
	return entmigrate.NewSchema(s.Drv).Create(ctx)
}

func check(ctx context.Context, s *cmd.Server) error {
	` + check + `
	return entschema.Check(ctx, s.Db, s.Dialect, entmigrate.Tables)
}
`
}

const (
	callsMigrate = `return valid.Migrate(ctx, s.Db, s.Dialect, pd.App, nil)`
	callsStore   = `return valid.Store(ctx, s.Db, s.Dialect, pd.App)`
	callsColumns = `return valid.Columns(ctx, s.Db, s.Dialect, entmigrate.Tables)`
	callsReady   = `return valid.Ready(ctx, s.Db, s.Dialect, pd.App, entmigrate.Tables)`
)

// TestAStoreThatIsNotMarkedOrAskedIsSaid: an app made before `valid.Migrate`
// and `valid.Store` were in what `pd new` writes has neither, and is told of
// each with the lines to add; one that has both is told nothing.
func TestAStoreThatIsNotMarkedOrAskedIsSaid(t *testing.T) {
	x := require.New(t)

	x.Empty(marked(t, map[string]string{"cli/cli.go": bringing("package cli", callsMigrate, callsStore+"\n"+callsColumns)}))
	x.Empty(marked(t, map[string]string{"cli/cli.go": bringing("package cli", callsMigrate, callsReady)}))

	v := marked(t, map[string]string{"cli/cli.go": bringing("package cli", "", callsStore)})
	x.Contains(v, "nothing runs the migration inside valid.Migrate")
	x.Contains(v, "return valid.Migrate(ctx, s.Db, s.Dialect, pd.App, ")
	x.NotContains(v, "nothing asks valid.Ready or valid.Store")

	v = marked(t, map[string]string{"cli/cli.go": bringing("package cli", callsMigrate, "")})
	x.Contains(v, "nothing asks valid.Ready or valid.Store before serving")
	x.NotContains(v, "nothing runs the migration")

	// Said once, though it asks nothing of the columns either: one call is the
	// answer to both. And it says which app it is not for, since whether every
	// server migrates before it serves is not read.
	x.Equal(1, strings.Count(v, "valid.Ready(ctx, s.Db, s.Dialect, pd.App, entmigrate.Tables)"))
	x.NotContains(v, "nothing asks valid.Columns")
	x.Contains(v, "not for an app whose every server runs valid.Migrate before it serves")

	// One that asks by hand and leaves out the columns is told of them.
	v = marked(t, map[string]string{"cli/cli.go": bringing("package cli", callsMigrate, callsStore)})
	x.Contains(v, "nothing asks valid.Columns")
	x.Contains(v, "valid.Ready(ctx, s.Db, s.Dialect, pd.App, entmigrate.Tables)")
	x.NotContains(v, "nothing asks valid.Ready or valid.Store")

	// A test's calls are not what the app does, nor are a page's, which its
	// `main` alone makes.
	page := bringing("//go:build js && wasm\n\npackage main", callsMigrate, callsStore)
	v = marked(t, map[string]string{
		"cli/cli.go":      bringing("package cli", "", ""),
		"cli/cli_test.go": bringing("package cli", callsMigrate, callsStore),
		"wasm/main.go":    page,
	})
	x.Contains(v, "nothing runs the migration")
	x.Contains(v, "nothing asks valid.Ready or valid.Store")

	// And an app whose Go brings no store up is asked nothing, a page aside.
	x.Empty(marked(t, map[string]string{"cli/cli.go": "package cli\n", "wasm/main.go": bringing("//go:build js && wasm\n\npackage main", "", "")}))
}
