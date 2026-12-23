package pdcli

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
)

// authPkg is what reads a credential.
const authPkg = "github.com/lesomnus/payday/auth"

// doctorAuth says when the app serves as `auth.Plain` for want of anything else.
//
// Nothing fails when it does. An app that never named how it reads a credential,
// or that lost the line which did, serves, and believes whatever a caller writes
// about themselves. payday cannot refuse that where it runs: by the time the
// chain is built the app has put `Plain` there itself, and one that meant to is
// the same call.
//
// What is looked for is the fallback and not the name: an `if` that asks whether
// something is nil and, if so, makes that something `auth.Plain()`. An app that
// writes `s.Auth = auth.Plain()` has said what it is. A test does not count.
func doctorAuth(l Layout) []Finding {
	var at []string

	_ = filepath.WalkDir(l.Root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", "testdata", "vendor", ".git", "ent":
				return fs.SkipDir
			}

			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}

		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil
		}
		pkg := importedAs(f, authPkg)
		if pkg == "" {
			return nil
		}

		ast.Inspect(f, func(n ast.Node) bool {
			v, ok := n.(*ast.IfStmt)
			if !ok {
				return true
			}
			on := nilAsked(v.Cond)
			if on == "" {
				return true
			}
			for _, s := range v.Body.List {
				a, ok := s.(*ast.AssignStmt)
				if !ok || len(a.Lhs) != 1 || len(a.Rhs) != 1 || types.ExprString(a.Lhs[0]) != on {
					continue
				}
				c, ok := a.Rhs[0].(*ast.CallExpr)
				if ok && types.ExprString(c.Fun) == pkg+".Plain" {
					at = append(at, fmt.Sprintf("%s:%d", l.rel(p), fset.Position(a.Pos()).Line))
				}
			}

			return true
		})

		return nil
	})
	if len(at) == 0 {
		return nil
	}
	slices.Sort(at)

	return []Finding{{
		What: "this app falls back to `auth.Plain()` when nothing says how a credential is read, at " + strings.Join(at, ", ") +
			", so one that never set `Server.Auth`, or lost the line that did, serves and believes whatever a caller writes about themselves",
		Fix: `// in Server.Grpc
h := s.Auth
if h == nil {
	return nil, auth.ErrNoHandler
}

// and in cli/serve.go, after cmd.Build, what this app reads; for development alone,
s.Auth = auth.Plain()

docs/migrating.md, "An app that names no authenticator does not start", has the rest.`,
	}}
}

// nilAsked is what `e` asks to be nil, as it is written, or nothing when that is
// not what it asks.
func nilAsked(e ast.Expr) string {
	b, ok := e.(*ast.BinaryExpr)
	if !ok || b.Op != token.EQL {
		return ""
	}
	x, y := types.ExprString(b.X), types.ExprString(b.Y)
	switch {
	case y == "nil":
		return x
	case x == "nil":
		return y
	}

	return ""
}
