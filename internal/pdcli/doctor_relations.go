package pdcli

import (
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
)

// doctorRelations says when the app builds a relation Guard and serves the
// resource stream through the projector that asks none (payday#341).
//
// The stream reads through no Get of the sink's, so what it sends is held to
// the relations only by the projector the walled sink makes,
// `Sink.ResourceProjector(guard)`. The function `pd.ResourceProjector(db,
// scope, guard)` is what an app's `serve.go` used before the method was there,
// and it was kept as it was so that upgrading breaks no app: it compiles, it
// serves, and it sends a subscriber every image the relations refuse a Get
// of. Nothing at startup can tell -- it is a projector like the other -- and
// the type system cannot either, so it is asked about here.
//
// Read off the syntax, as the other wiring checks are, and so held to what
// the syntax resolves without the types: the app's generated package, found
// by its import path under whatever name a file gives it -- a dot import
// included -- and in it the function `ResourceProjector`, called or not (a
// method value, an argument), and `NewRelations`, which is how a Guard is
// built. A name that resolves, within its file, to something declared there
// -- a local variable that shadows the import, a local called
// `ResourceProjector` beside a dot import -- is that, and not the package's;
// the sink's method is a selector on a value; and a `WithRelations` -- some
// other library has one too -- is not read at all. Every file some build of
// the app could include is read, whatever its build tags or its `_GOOS`
// suffix: a deployment built with `-tags prod` serves what this host's
// default build would leave out. Left out are tests, files no build can
// include (`//go:build ignore`), and the app's own generated directories, by
// their path. What it cannot see is anything only the types would show: a
// Guard built some other way than `NewRelations`, or the function reached
// through another package that re-exports or wraps it.
func doctorRelations(l Layout) []Finding {
	pd := l.Module + "/" + DirPd_
	var function []string
	guard := false

	_ = filepath.WalkDir(l.Work, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", "testdata", "vendor", ".git":
				return fs.SkipDir
			}
			for _, v := range []string{DirEnt, DirBare, DirPd_} {
				if p == l.Path(v) {
					return fs.SkipDir
				}
			}

			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		// Resolved within the file, so that a name declared in it is told
		// from the import it shadows.
		f, err := parser.ParseFile(fset, p, nil, parser.ParseComments)
		if err != nil || !buildable(f) {
			return nil
		}
		name := importedAs(f, pd)
		if name == "" || name == "_" {
			return nil
		}

		// The identifiers that are a selector's selected name or a
		// declaration's: with the package dot-imported, a bare
		// `ResourceProjector` is the package's only when it is neither.
		named := map[*ast.Ident]bool{}
		ast.Inspect(f, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.SelectorExpr:
				named[v.Sel] = true
			case *ast.FuncDecl:
				named[v.Name] = true
			case *ast.Field:
				for _, n := range v.Names {
					named[n] = true
				}
			case *ast.ValueSpec:
				for _, n := range v.Names {
					named[n] = true
				}
			case *ast.TypeSpec:
				named[v.Name] = true
			case *ast.KeyValueExpr:
				if k, ok := v.Key.(*ast.Ident); ok {
					named[k] = true
				}
			}
			return true
		})
		of := func(n ast.Node) (string, bool) {
			switch v := n.(type) {
			case *ast.SelectorExpr:
				if x, ok := v.X.(*ast.Ident); ok && name != "." && x.Name == name && x.Obj == nil {
					return v.Sel.Name, true
				}
			case *ast.Ident:
				if name == "." && !named[v] && v.Obj == nil {
					return v.Name, true
				}
			}
			return "", false
		}
		ast.Inspect(f, func(n ast.Node) bool {
			id, ok := of(n)
			if !ok {
				return true
			}
			switch id {
			case "NewRelations":
				guard = true
			case "ResourceProjector":
				at := fset.Position(n.Pos())
				if rel, err := filepath.Rel(l.Work, at.Filename); err == nil {
					at.Filename = rel
				}
				function = append(function, at.String())
			}

			return true
		})

		return nil
	})

	if !guard || len(function) == 0 {
		return nil
	}

	return []Finding{{
		What: "a relation Guard is built (NewRelations), and the resource stream is served through the function ResourceProjector, " +
			"which asks the relations nothing: a subscriber is sent every image they refuse a Get of (" + strings.Join(function, ", ") + "). " +
			"Read off the syntax: what only the types would show -- a Guard built otherwise, the function reached through another package that re-exports it -- is not seen",
		Fix: `walled, ok := app.Find[pd.Sink](stack) // the sink the served stack stands on, after WithRelations
resources, err := pd.Resources(w, walled.ResourceProjector(c.Server.Guard(policy)))

docs/guide/relationships.md, "The resource stream", says why it is the sink's.`,
	}}
}

// buildable is whether some build could include `f`: its `//go:build` line
// is satisfiable with `ignore` false and every other tag free. A `_GOOS`
// suffix is some GOOS's, and is buildable.
func buildable(f *ast.File) bool {
	for _, g := range f.Comments {
		if g.Pos() > f.Package {
			break
		}
		for _, c := range g.List {
			if !constraint.IsGoBuild(c.Text) {
				continue
			}
			x, err := constraint.Parse(c.Text)
			if err != nil {
				return true
			}
			tags := map[string]bool{}
			x.Eval(func(tag string) bool { tags[tag] = true; return false })
			delete(tags, "ignore")
			names := []string{}
			for k := range tags {
				names = append(names, k)
			}
			if len(names) > 16 {
				// More than can be tried one by one: say it can build.
				return true
			}
			for n := 0; n < 1<<len(names); n++ {
				on := map[string]bool{}
				for i, v := range names {
					on[v] = n&(1<<i) != 0
				}
				if x.Eval(func(tag string) bool { return on[tag] }) {
					return true
				}
			}
			return false
		}
	}
	return true
}
