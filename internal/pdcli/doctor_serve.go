package pdcli

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
)

// servePkg is what serves an app's listeners and stops them.
const servePkg = "github.com/lesomnus/payday/serve"

// doctorServe says when the app stops its servers itself.
//
// Nothing fails when it does, until it is told to stop: with a `GracefulStop`
// alone one open `Watch` holds the process until it is killed, with a `Stop`
// alone every call being answered is cut, and either way what was read last may
// be on no access record. What the guide promises of a stop is `payday/serve`'s,
// and true of an app that stops through it.
//
// Read a package at a time and off the syntax. A `GracefulStop()` is gRPC's
// whatever it is called on. A `Stop()`, a `Shutdown(ctx)` and a `Close()` are
// anybody's, so they count only on a name the same file gives a `*grpc.Server`
// or an `*http.Server`; and an HTTP server's only in a package that has a gRPC
// server as well, since one that has none -- a command that waits for a
// browser to come back from a login -- is not what serves the app. A package
// that uses `payday/serve` is not asked: what else it stops is its own to know.
// A test does not count.
//
// Under the app and not the whole workspace, which may have another program
// beside it: this asks what the app does, and not whether somebody somewhere
// does it.
func doctorServe(l Layout) []Finding {
	type pkg struct {
		serves bool // it imports payday/serve
		grpc   bool // it has a gRPC server
		of     []string
		http   []string
	}
	pkgs := map[string]*pkg{}
	var dirs []string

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

		dir := filepath.Dir(p)
		v := pkgs[dir]
		if v == nil {
			v = &pkg{}
			pkgs[dir] = v
			dirs = append(dirs, dir)
		}
		v.serves = v.serves || importedAs(f, servePkg) != ""

		g := serversIn(f, importedAs(f, "google.golang.org/grpc"), "NewServer")
		h := serversIn(f, importedAs(f, "net/http"), "")
		v.grpc = v.grpc || g.any
		ast.Inspect(f, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			s, ok := c.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}

			at := fmt.Sprintf("%s:%d (`%s`)", l.rel(p), fset.Position(c.Pos()).Line, s.Sel.Name)
			on := nameOf(s.X)
			switch {
			case s.Sel.Name == "GracefulStop" && len(c.Args) == 0,
				s.Sel.Name == "Stop" && len(c.Args) == 0 && g.names[on]:
				v.of = append(v.of, at)
			case s.Sel.Name == "Shutdown" && len(c.Args) == 1 && h.names[on],
				s.Sel.Name == "Close" && len(c.Args) == 0 && h.names[on]:
				v.http = append(v.http, at)
			}

			return true
		})

		return nil
	})

	var at []string
	for _, dir := range dirs {
		v := pkgs[dir]
		if v.serves {
			continue
		}
		at = append(at, v.of...)
		if v.grpc {
			at = append(at, v.http...)
		}
	}
	if len(at) == 0 {
		return nil
	}
	slices.Sort(at)

	return []Finding{{
		What: "this app stops its servers itself, at " + strings.Join(slices.Compact(at), ", ") +
			", so nothing holds its stop to what payday promises of one: that it ends with a stream open, and that what is being answered is answered and recorded first",
		Fix: `var Stop serve.Stop // github.com/lesomnus/payday/serve

g := Stop.NewServer(os...) // where it says grpc.NewServer(os...)

// and in place of g.Serve(l) and of what stops it
return Stop.Serve(ctx, serve.Plane{
	Grpc:   g,
	On:     []net.Listener{l},
	Http:   []serve.Http{{Server: srv, On: []net.Listener{hl}}},
	Access: s.Access,
})

docs/migrating.md, "An app stops when it is told to, and the stop ends", has the rest.`,
	}}
}

// serverNames are what a file calls its servers.
type serverNames struct {
	names map[string]bool

	// any is whether it has one, whatever it is called: a function that
	// answers with one, say.
	any bool
}

// serversIn is what `f` calls a `Server` of the package it imports as `pkg`: a
// parameter, a field or a variable of that type, one it is a literal of, or one
// that `pkg`'s `make` answers with.
func serversIn(f *ast.File, pkg string, make string) serverNames {
	v := serverNames{names: map[string]bool{}}
	if pkg == "" {
		return v
	}

	is := func(e ast.Expr, name string) bool {
		s, ok := e.(*ast.SelectorExpr)
		if !ok || s.Sel.Name != name {
			return false
		}
		x, ok := s.X.(*ast.Ident)

		return ok && x.Name == pkg
	}
	typed := func(e ast.Expr) bool {
		if p, ok := e.(*ast.StarExpr); ok {
			e = p.X
		}

		return is(e, "Server")
	}
	made := func(e ast.Expr) bool {
		if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
			e = u.X
		}
		switch e := e.(type) {
		case *ast.CompositeLit:
			return is(e.Type, "Server")
		case *ast.CallExpr:
			return make != "" && is(e.Fun, make)
		}

		return false
	}
	name := func(n string) {
		v.any = true
		if n != "" && n != "_" {
			v.names[n] = true
		}
	}

	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Field:
			if typed(n.Type) {
				name("")
				for _, id := range n.Names {
					name(id.Name)
				}
			}

		case *ast.ValueSpec:
			for i, id := range n.Names {
				if n.Type != nil && typed(n.Type) || i < len(n.Values) && made(n.Values[i]) {
					name(id.Name)
				}
			}

		case *ast.AssignStmt:
			for i, lhs := range n.Lhs {
				if i < len(n.Rhs) && made(n.Rhs[i]) {
					name(nameOf(lhs))
				}
			}

		case *ast.CallExpr:
			if made(n) {
				name("")
			}
		}

		return true
	})

	return v
}
