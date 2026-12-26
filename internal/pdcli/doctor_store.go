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
//
// `valid.Ready` is the check of the store and every other, so an app that
// calls it is asked nothing more. One that calls them by hand is told of
// `valid.Columns` where no code of its own calls it, `Migrate` counted: which
// function asks is not read. One that asks for neither is told once, since one
// call answers both.
//
// Nor is it read whether anything serves without migrating, which is what both
// are about: whether `serve` migrates is a branch, or a configuration. So what
// to write says which app has nothing to write.
func doctorStore(l Layout, s *pdgen.Schema) []Finding {
	if !s.Has(pdpb.Own_OWN_STORE_MARK) {
		return nil
	}

	brings, migrates, asks, ready, checks, columns := false, false, false, false, false, false
	eachOwnFile(l, func(p string, f *ast.File) bool {
		if onlyForAPage(p, f) {
			return true
		}

		brings = brings || importedAs(f, entschemaPkg) != "" || importsMigrate(f)
		migrates = migrates || calls(f, validPkg, "Migrate")
		asks = asks || calls(f, validPkg, "Store")
		ready = ready || calls(f, validPkg, "Ready")
		checks = checks || calls(f, entschemaPkg, "Check")
		columns = columns || calls(f, validPkg, "Columns")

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
	switch {
	case ready:
	case !asks:
		vs = append(vs, Finding{
			What: "nothing asks valid.Ready or valid.Store before serving, so a server that does not migrate starts on a store a newer payday " +
				"wrote, on one this payday has not migrated, and on another app's",
			Fix: readyFix,
		})
	case checks && !columns:
		vs = append(vs, Finding{
			What: "the database is checked with entschema.Check and nothing asks valid.Columns, so a server starts on a table " +
				"with a column an earlier build declared that takes no row without a value, and every write to it fails",
			Fix: readyFix,
		})
	}

	return vs
}

// readyFix is what an app writes in place of the checks it makes by hand.
const readyFix = `// not for an app whose every server runs valid.Migrate before it serves: that one asks valid.Columns
// and valid.Indexes inside the migration, as docs/migrating.md shows, and nothing more here

// in the app's serve, where db.migrate is off, in place of valid.Store, entschema.Check, valid.Columns and valid.Indexes
warnings, err := valid.Ready(ctx, s.Db, s.Dialect, pd.App, entmigrate.Tables)
if err != nil {
	return err
}
for _, v := range warnings {
	log.From(ctx).WarnContext(ctx, "db: serving over what a migration would refuse", slog.Any("err", v))
}

docs/guide/server.md has the rest.`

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
