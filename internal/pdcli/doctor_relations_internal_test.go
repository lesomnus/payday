package pdcli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// related is what the doctor says of an app of `files`, Go written into its
// module, about its relations and its resource stream.
func related(t *testing.T, files map[string]string) string {
	t.Helper()
	x := require.New(t)

	root := t.TempDir()
	for name, src := range files {
		p := filepath.Join(root, name)
		x.NoError(os.MkdirAll(filepath.Dir(p), 0o755))
		x.NoError(os.WriteFile(p, []byte(src), 0o644))
	}

	said := []string{}
	for _, v := range doctorRelations(Layout{Root: root, Work: root, Module: "github.com/acme/thing"}) {
		said = append(said, v.String())
	}
	return strings.Join(said, "\n")
}

// projected serves the stream through the function.
const projected = `package cmd

import "github.com/acme/thing/server/pd"

func serve(db, scope, guard any) any { return pd.ResourceProjector(db, scope, guard) }
`

// guarded is an app's wiring that builds a Guard, in a file of its own.
const guarded = `package cmd

import "github.com/acme/thing/server/pd"

func guard() (any, error) { return pd.NewRelations(nil, nil) }
`

// TestAStreamServedPastTheRelationsIsSaid: a Guard built, and the resource
// stream served through the function ResourceProjector -- which compiles,
// serves, and asks the relations nothing -- is said, naming where, however
// the generated package is imported and whether the function is called or
// handed on. The sink's method is not said, nor the function where no Guard
// is built, nor a WithRelations of some other library, nor what a test or a
// file the build leaves out holds.
func TestAStreamServedPastTheRelationsIsSaid(t *testing.T) {
	const said = "the resource stream is served through the function ResourceProjector"
	for _, tt := range []struct {
		name  string
		files map[string]string
		said  bool
	}{
		{"called", map[string]string{"cmd/g.go": guarded, "cmd/serve.go": `package cmd

import "github.com/acme/thing/server/pd"

func serve(db, scope, guard any) any { return pd.ResourceProjector(db, scope, guard) }
`}, true},
		{"under a name of the app's", map[string]string{"cmd/g.go": guarded, "cmd/serve.go": `package cmd

import gen "github.com/acme/thing/server/pd"

func serve(db, scope, guard any) any { return gen.ResourceProjector(db, scope, guard) }
`}, true},
		{"dot-imported", map[string]string{"cmd/g.go": guarded, "cmd/serve.go": `package cmd

import . "github.com/acme/thing/server/pd"

func serve(db, scope, guard any) any { return ResourceProjector(db, scope, guard) }
`}, true},
		{"a method value", map[string]string{"cmd/g.go": guarded, "cmd/serve.go": `package cmd

import "github.com/acme/thing/server/pd"

func serve(db, scope, guard any) any { f := pd.ResourceProjector; return f(db, scope, guard) }
`}, true},
		{"handed on", map[string]string{"cmd/g.go": guarded, "cmd/serve.go": `package cmd

import "github.com/acme/thing/server/pd"

func serve(use func(any) any) any { return use(pd.ResourceProjector) }
`}, true},
		{"the sink's method", map[string]string{"cmd/g.go": guarded, "cmd/serve.go": `package cmd

func serve(walled interface{ ResourceProjector(any) any }, guard any) any { return walled.ResourceProjector(guard) }
`}, false},
		{"the sink's method, the package dot-imported", map[string]string{"cmd/g.go": guarded, "cmd/serve.go": `package cmd

import . "github.com/acme/thing/server/pd"

var _ = NewRelations

func serve(walled interface{ ResourceProjector(any) any }, guard any) any { return walled.ResourceProjector(guard) }
`}, false},
		{"no Guard built", map[string]string{"cmd/serve.go": `package cmd

import "github.com/acme/thing/server/pd"

func serve(db, scope, guard any) any { return pd.ResourceProjector(db, scope, guard) }
`}, false},
		{"another library's WithRelations", map[string]string{"cmd/orm.go": `package cmd

func posts(q interface{ WithRelations(string) any }) any { return q.WithRelations("Posts") }
`, "cmd/serve.go": `package cmd

import "github.com/acme/thing/server/pd"

func serve(db, scope, guard any) any { return pd.ResourceProjector(db, scope, guard) }
`}, false},
		{"a ResourceProjector of another package", map[string]string{"cmd/g.go": guarded, "cmd/serve.go": `package cmd

import "github.com/acme/other/server/pd"

func serve(db, scope, guard any) any { return pd.ResourceProjector(db, scope, guard) }
`}, false},
		{"a Guard in a file the build leaves out", map[string]string{"cmd/g.go": "//go:build ignore\n\n" + guarded, "cmd/serve.go": `package cmd

import "github.com/acme/thing/server/pd"

func serve(db, scope, guard any) any { return pd.ResourceProjector(db, scope, guard) }
`}, false},
		{"a local of that name beside a dot import", map[string]string{"cmd/g.go": guarded, "cmd/serve.go": `package cmd

import . "github.com/acme/thing/server/pd"

var _ = NewRelations

func serve(walled interface{ ResourceProjector(any) any }, guard any) any {
	ResourceProjector := walled.ResourceProjector
	return ResourceProjector(guard)
}
`}, false},
		{"a local shadowing the import", map[string]string{"cmd/g.go": guarded, "cmd/serve.go": `package cmd

import "github.com/acme/thing/server/pd"

var _ = pd.NewRelations

func serve(walled interface{ ResourceProjector(any) any }, guard any) any {
	pd := walled
	return pd.ResourceProjector(guard)
}
`}, false},
		{"behind a build tag of the app's", map[string]string{"cmd/g.go": guarded, "cmd/serve.go": "//go:build prod\n\n" + projected}, true},
		{"in a file of another GOOS", map[string]string{"cmd/g.go": guarded, "cmd/serve_windows.go": projected}, true},
		{"in a directory of the app's named ent", map[string]string{"cmd/g.go": guarded, "domain/ent/serve.go": projected}, true},
		{"in the app's generated ent", map[string]string{"cmd/g.go": guarded, "internal/ent/serve.go": projected}, false},
		{"in a test", map[string]string{"cmd/g.go": guarded, "cmd/serve_test.go": `package cmd

import "github.com/acme/thing/server/pd"

func serve(db, scope, guard any) any { return pd.ResourceProjector(db, scope, guard) }
`}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := related(t, tt.files)
			if !tt.said {
				require.Empty(t, got)
				return
			}
			require.Contains(t, got, said)
			require.Regexp(t, `serve[_a-z]*\.go:[0-9]+:`, got, "it says where")
			require.Contains(t, got, "walled.ResourceProjector(c.Server.Guard(policy))", "the fix is what to type")
		})
	}
}

// TestTheReferenceAppServesTheStreamThroughItsSink: the app payday is tried
// against is not told.
func TestTheReferenceAppServesTheStreamThroughItsSink(t *testing.T) {
	x := require.New(t)
	dir, err := filepath.Abs(filepath.Join("..", "apptest"))
	x.NoError(err)
	l, err := Discover(dir)
	x.NoError(err)
	x.Empty(doctorRelations(l))
}
