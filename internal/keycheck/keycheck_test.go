// Package keycheck_test holds payday to reading what its configuration takes.
//
// A key nobody declared is refused as the file is read, so a deployment learns
// of a misspelling. A key that is declared and that nothing reads is the same
// mistake with nobody to say it: the file loads, the server starts, and what
// was asked for is not there. Neither the compiler nor vet sees it, since a
// field of a struct is allowed to be unused.
package keycheck_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/tools/go/packages"

	"github.com/lesomnus/payday/internal/pdcli"
)

const configPath = "github.com/lesomnus/payday/config"

// TestEveryKeyIsRead: every field of a block of `config` that a file can write
// is read somewhere outside a test, by payday or by an app: `db.migrate` and
// `server.allow_reflection` are an app's to read.
//
// For an app there is the one payday is tried against, which is compiled, and
// what `pd new` writes, which is a template and is not. So a key that only the
// first reads has to be read by the second in the same expression, found by
// how it is written: `c.Server.AllowReflection`. One without the other is a key
// that works here and in no app anybody makes.
//
// A block's own `Validate`, and the `check` of a part of it, do not count. They
// look at a value to refuse it, and a key that is only ever refused is one
// nothing reads.
func TestEveryKeyIsRead(t *testing.T) {
	x := require.New(t)

	root, err := filepath.Abs(filepath.Join("..", ".."))
	x.NoError(err)

	pkgs := load(t, root, "./...")
	keys := keysOf(pkgs)
	x.Contains(keys, "ServerConfig.Addr", "read no block at all")

	payday, app := reads{}, reads{}
	payday.of(pkgs)
	app.of(load(t, filepath.Join(root, "internal", "apptest"), "./cmd/...", "./cli/..."))
	written := writtenByNew(t)

	for field, key := range keys {
		if len(payday[field]) > 0 {
			continue
		}
		if !assert.NotEmpty(t, app[field], "config.%s is written `%s:` and nothing reads it: read it, or take the key out", field, key) {
			continue
		}

		found := false
		for expr := range app[field] {
			found = found || written[expr]
		}
		assert.True(t, found, "config.%s, `%s:`, is read by internal/apptest alone, as %v, and not by what `pd new` writes", field, key, app[field])
	}
}

// writtenByNew is every field selected in the Go of the app `pd new` writes,
// as it is written.
func writtenByNew(t *testing.T) map[string]bool {
	t.Helper()
	x := require.New(t)

	dir := filepath.Join(t.TempDir(), "app")
	x.NoError((pdcli.New{Dir: dir, Module: "github.com/acme/thing"}).Write())

	out := map[string]bool{}
	x.NoError(filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		selected(f, func(v *ast.SelectorExpr) { out[types.ExprString(v)] = true })
		return nil
	}))

	return out
}

func load(t *testing.T, dir string, patterns ...string) []*packages.Package {
	t.Helper()

	pkgs, err := packages.Load(&packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo,
		Dir:  dir,
	}, patterns...)
	require.NoError(t, err)
	for _, p := range pkgs {
		for _, e := range p.Errors {
			t.Errorf("%s: %s", p.PkgPath, e)
		}
	}

	return pkgs
}

// keysOf is each field of a struct of `config` that has a key, as
// `Type.Field`, and the key. An inlined one has none: what it holds is
// somebody else's, `mkot`'s for `otel:`.
func keysOf(pkgs []*packages.Package) map[string]string {
	keys := map[string]string{}
	for _, p := range pkgs {
		if p.PkgPath != configPath {
			continue
		}
		scope := p.Types.Scope()
		for _, name := range scope.Names() {
			s, ok := scope.Lookup(name).Type().Underlying().(*types.Struct)
			if !ok {
				continue
			}
			for i := range s.NumFields() {
				key, _, _ := strings.Cut(reflect.StructTag(s.Tag(i)).Get("yaml"), ",")
				if key != "" && key != "-" {
					keys[name+"."+s.Field(i).Name()] = key
				}
			}
		}
	}

	return keys
}

// reads is each field of `config` that is read, as [keysOf] names it, and the
// expressions that read it.
type reads map[string]map[string]bool

func (r reads) of(pkgs []*packages.Package) {
	for _, p := range pkgs {
		for _, f := range p.Syntax {
			var skipped []ast.Node
			if p.PkgPath == configPath {
				for _, d := range f.Decls {
					if d, ok := d.(*ast.FuncDecl); ok && d.Recv != nil && (d.Name.Name == "Validate" || d.Name.Name == "check") {
						skipped = append(skipped, d)
					}
				}
			}
			selected(f, func(v *ast.SelectorExpr) {
				for _, d := range skipped {
					if d.Pos() <= v.Pos() && v.Pos() < d.End() {
						return
					}
				}
				if s := p.TypesInfo.Selections[v]; s != nil && s.Kind() == types.FieldVal {
					r.mark(s, types.ExprString(v))
				}
			})
		}
	}
}

// selected calls each for every selector in f but one that is assigned to,
// which is a write.
func selected(f *ast.File, each func(*ast.SelectorExpr)) {
	written := map[ast.Expr]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for _, v := range n.Lhs {
				written[v] = true
			}

		case *ast.SelectorExpr:
			if !written[n] {
				each(n)
			}
		}
		return true
	})
}

// mark marks the field s selects, by the struct that declares it: a field of
// an embedded block is selected through the one that embeds it.
func (r reads) mark(s *types.Selection, expr string) {
	at := s.Recv()
	for _, i := range s.Index() {
		if p, ok := at.Underlying().(*types.Pointer); ok {
			at = p.Elem()
		}
		st, ok := at.Underlying().(*types.Struct)
		if !ok {
			return
		}
		f := st.Field(i)
		if n, ok := types.Unalias(at).(*types.Named); ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == configPath {
			k := n.Obj().Name() + "." + f.Name()
			if r[k] == nil {
				r[k] = map[string]bool{}
			}
			r[k][expr] = true
		}
		at = f.Type()
	}
}
