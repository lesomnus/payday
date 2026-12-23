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
	"go/types"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/tools/go/packages"
)

const configPath = "github.com/lesomnus/payday/config"

// TestEveryKeyIsRead: every field of a block of `config` that a file can write
// is read somewhere outside a test, by payday or by the app it is tried
// against, which stands for the ones `pd new` writes: `db.migrate` is an app's
// to read and `server.http.addr` is where one listens.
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

	read := map[string]bool{}
	readsOf(pkgs, read)
	readsOf(load(t, filepath.Join(root, "internal", "apptest"), "./cmd/...", "./cli/..."), read)

	for field, key := range keys {
		x.True(read[field], "config.%s is written `%s:` and nothing reads it: read it, or take the key out", field, key)
	}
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

// readsOf marks each field of `config` that pkgs read, as [keysOf] names it.
func readsOf(pkgs []*packages.Package, read map[string]bool) {
	for _, p := range pkgs {
		for _, f := range p.Syntax {
			written := map[ast.Expr]bool{}
			ast.Inspect(f, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.FuncDecl:
					if p.PkgPath == configPath && n.Recv != nil && (n.Name.Name == "Validate" || n.Name.Name == "check") {
						return false
					}

				case *ast.AssignStmt:
					for _, v := range n.Lhs {
						written[v] = true
					}

				case *ast.SelectorExpr:
					if s := p.TypesInfo.Selections[n]; s != nil && s.Kind() == types.FieldVal && !written[n] {
						mark(s, read)
					}
				}
				return true
			})
		}
	}
}

// mark marks the field s selects, by the struct that declares it: a field of
// an embedded block is selected through the one that embeds it.
func mark(s *types.Selection, read map[string]bool) {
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
			read[n.Obj().Name()+"."+f.Name()] = true
		}
		at = f.Type()
	}
}
