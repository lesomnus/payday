package pdcli

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/goccy/go-yaml"
)

// reflectionPkg is gRPC's reflection service.
const reflectionPkg = "google.golang.org/grpc/reflection"

// doctorReflection says when a configuration file of the app turns
// `server.allow_reflection` on and nothing in the app registers the service.
//
// The key is payday's and what reads it is the app's own `Server.Grpc`, so an
// app made before `pd new` wrote the line loads the key, and serves nothing by
// it, and says nothing. Only a file that turns it on is told: an app that does
// not is missing nothing. What a deployment keeps elsewhere, or says in the
// environment, is not seen here.
//
// Any call of the package counts, and with no condition on it too: an app that
// always serves reflection does what the file asks. A test does not count.
func doctorReflection(l Layout) []Finding {
	var on []string
	registered := false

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

		switch ext := filepath.Ext(p); {
		case ext == ".yaml" || ext == ".yml":
			if reflects(p) {
				on = append(on, l.rel(p))
			}

		case ext == ".go" && !strings.HasSuffix(p, "_test.go"):
			registered = registered || registersReflection(p)
		}

		return nil
	})
	if registered || len(on) == 0 {
		return nil
	}
	slices.Sort(on)

	return []Finding{{
		What: "`server.allow_reflection` is on in " + strings.Join(on, ", ") +
			" and nothing in this app registers the reflection service, so the key does nothing",
		Fix: `// at the end of Server.Grpc, with "google.golang.org/grpc/reflection" imported
if c.Server.AllowReflection {
	reflection.Register(g)
}

It shows the schema to anybody who can reach a listener, with no credential; take the key out if that is not meant.`,
	}}
}

// reflects is whether the file at p turns `server.allow_reflection` on. One
// that is no configuration, or is not read, does not.
func reflects(p string) bool {
	b, err := os.ReadFile(p)
	if err != nil || !bytes.Contains(b, []byte("allow_reflection")) {
		return false
	}

	var c struct {
		Server struct {
			AllowReflection bool `yaml:"allow_reflection"`
		} `yaml:"server"`
	}

	return yaml.Unmarshal(b, &c) == nil && c.Server.AllowReflection
}

// registersReflection is whether the Go file at p calls gRPC's reflection
// package.
func registersReflection(p string) bool {
	f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.SkipObjectResolution)
	if err != nil {
		return false
	}
	pkg := importedAs(f, reflectionPkg)
	if pkg == "" {
		return false
	}

	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			if sel, ok := c.Fun.(*ast.SelectorExpr); ok {
				if x, ok := sel.X.(*ast.Ident); ok && x.Name == pkg {
					found = true
				}
			}
		}

		return !found
	})

	return found
}
