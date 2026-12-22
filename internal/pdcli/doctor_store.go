package pdcli

import (
	"go/ast"
	"go/build/constraint"
	"path/filepath"
	"strings"

	"github.com/lesomnus/payday/internal/pdgen"
	"github.com/lesomnus/payday/pdpb"
)

const (
	// validPkg refuses a store that is not this build's.
	validPkg = "github.com/lesomnus/payday/valid"

	// entschemaPkg migrates a store and checks its shape.
	entschemaPkg = "github.com/protobuf-orm/ent/dialect/sql/schema"
)

// An app that migrates its store and does not say on it which payday did, or
// that serves one without asking.
//
// Both are in the app's own `cli`, which `pd new` wrote once: an app made
// before the calls were there has neither, and nothing else reports it. The
// app migrates and serves as before, and the store says nothing -- so a build
// of an older payday serves over what a newer one changed, another app's
// database is found out by a table that is missing, and a later payday has no
// format to move the store from.
//
// Asked of an app whose Go brings a store up: one that uses its generated
// `internal/ent/migrate`, or ent's migration package, outside a test and
// outside what is built for a page alone. A page's store does not outlive the
// build that made it and nothing asks it, so what the sandbox's `main` calls
// neither asks for these nor counts as them. Read off the app's own Go, as the
// renames' steps are.
func doctorStore(l Layout, s *pdgen.Schema) []Finding {
	if !s.Has(pdpb.Own_OWN_STORE_MARK) {
		return nil
	}

	brings, migrates, asks := false, false, false
	eachOwnFile(l, func(p string, f *ast.File) bool {
		if onlyForAPage(p, f) {
			return true
		}

		brings = brings || importedAs(f, entschemaPkg) != "" || importsMigrate(f)
		migrates = migrates || calls(f, validPkg, "Migrate")
		asks = asks || calls(f, validPkg, "Store")

		return true
	})
	if !brings {
		return nil
	}

	vs := []Finding{}
	if !migrates {
		vs = append(vs, Finding{
			What: "nothing runs the migration inside valid.Migrate, so the store is not marked with the payday that migrated it: " +
				"a server that asks refuses it, an older build is not refused once a newer payday has changed what is stored, " +
				"and a later payday has nothing to say what it upgrades from",
			Fix: `// in the app's cli: rename its Migrate to migrate, and put this in its place
func Migrate(ctx context.Context, s *cmd.Server) error {
	return valid.Migrate(ctx, s.Db, s.Dialect, pd.App, func(ctx context.Context) error { return migrate(ctx, s) })
}

docs/migrating.md has the rest.`,
		})
	}
	if !asks {
		vs = append(vs, Finding{
			What: "nothing asks valid.Store before serving, so a server that does not migrate starts on a store a newer payday " +
				"wrote, on one this payday has not migrated, and on another app's",
			Fix: `// in the app's serve, where db.migrate is off, before entschema.Check
if err := valid.Store(ctx, s.Db, s.Dialect, pd.App); err != nil {
	return err
}

docs/migrating.md has the rest.`,
		})
	}

	return vs
}

// importsMigrate says `f` imports an app's generated `internal/ent/migrate`.
func importsMigrate(f *ast.File) bool {
	for _, v := range f.Imports {
		if strings.HasSuffix(strings.Trim(v.Path.Value, "\"`"), "/internal/ent/migrate") {
			return true
		}
	}

	return false
}

// onlyForAPage says the file at `p` is built for a page and for no process:
// its name or its build constraint asks for `js` or `wasm`.
func onlyForAPage(p string, f *ast.File) bool {
	name := strings.TrimSuffix(filepath.Base(p), ".go")
	if strings.HasSuffix(name, "_js") || strings.HasSuffix(name, "_wasm") {
		return true
	}

	for _, g := range f.Comments {
		if g.Pos() > f.Package {
			break
		}
		for _, c := range g.List {
			if !constraint.IsGoBuild(c.Text) {
				continue
			}
			x, err := constraint.Parse(c.Text)
			if err == nil && !x.Eval(func(tag string) bool { return tag != "js" && tag != "wasm" }) {
				return x.Eval(func(string) bool { return true })
			}
		}
	}

	return false
}
