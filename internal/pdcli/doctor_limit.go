package pdcli

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
)

// grpcxPkg is what an app's chain is made of.
const grpcxPkg = "github.com/lesomnus/payday/grpcx"

// doctorLimit says when the app limits its calls and not its streams.
//
// The key is payday's, `server.limit`, and says how often one caller may call,
// a stream among them; what reads it is the app's own `Server.Grpc`. With the
// unary half alone a deployment that sets it has a caller who opens as many
// streams as it likes, and nothing says so.
//
// Read off the wiring and not off a configuration file, unlike
// [doctorReflection]: a rate is a deployment's to choose, and is as often in an
// environment this does not see. `grpcx.Limit` is both halves. A test does not
// count.
func doctorLimit(l Layout) []Finding {
	var at []string
	stream := false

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

		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil
		}
		pkg := importedAs(f, grpcxPkg)
		if pkg == "" {
			return nil
		}
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if x, ok := sel.X.(*ast.Ident); !ok || x.Name != pkg {
				return true
			}
			switch sel.Sel.Name {
			case "LimitUnary":
				at = append(at, l.rel(p))
			case "LimitStream", "Limit":
				stream = true
			}

			return true
		})

		return nil
	})
	if stream || len(at) == 0 {
		return nil
	}
	slices.Sort(at)

	return []Finding{{
		What: "`grpcx.LimitUnary` is in " + strings.Join(slices.Compact(at), ", ") +
			" and `grpcx.LimitStream` nowhere, so `server.limit` does not count the streams a caller opens",
		Fix: `// one limiter for both, before the chain
limiter := c.Server.Limiter()

// and in the chain, in place of the LimitUnary there is
	WithUnary(grpcx.LimitUnary(limiter, gate.ByTenant(), pd.Cost)).
	WithStream(grpcx.LimitStream(limiter, gate.ByTenant())).`,
	}}
}
