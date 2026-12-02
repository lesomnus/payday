package pdcli_test

import (
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdcli"
)

// TestAnEntityMayBeNamedWhatTheGeneratedServerNamesItsOwn.
//
// ent puts an entity's predicates in a package named after it, folded down,
// and the generated server imports that package. Its name was the one name in
// `server/pd` an app chose, beside every name payday's generator writes there
// -- and an app named an entity `Image`, which is what `left` called the row a
// write handed over. `image.IdEQ` was then the parameter's, and the app did not
// compile, on a line it could not edit (hday.io/workday, 2026-10-25). Each
// name here met one of payday's in a different place:
//
//   - `Image`, a parameter of a function that names every kind's package;
//   - `Wall`, a type of the file's own, so the two meet at file scope;
//   - `Page`, a local of the switches over every kind -- a check of the rows,
//     the trail carried forward, the past's tenants;
//   - `Read`, a local of a function written for each kind, which meets the
//     package of only the kind it is written for.
//
// The import is named `ent` and the entity's own name now, which no ent
// package is and no name payday writes is; see [pdgen.Paths.EntPkg]. A
// generation is not enough to show it: the generated code was valid Go to every
// tool but the compiler, so this builds what it generates.
func TestAnEntityMayBeNamedWhatTheGeneratedServerNamesItsOwn(t *testing.T) {
	x := require.New(t)

	l := genApp(t)

	x.NoError(os.WriteFile(filepath.Join(l.Root, "proto", "app", "named.proto"), []byte(namedEntities(100, "Image", "Wall", "Page", "Read")), 0o644))
	x.NoError(pdcli.Gen{Layout: l}.Run(t.Context()))

	build := exec.Command("go", "build", "./...")
	build.Dir = l.Root
	out, err := build.CombinedOutput()
	x.NoError(err, "%s", out)
}

// TestAnEntityMayBeNamedWhatTheEntGeneratorNamesItsOwn.
//
// An entity named `Record`, `Scope`, `Previous`, `Pred` or `Doc` did not
// compile, in what protoc-gen-orm-ent writes into `server/bare` rather than in
// what payday does (payday#174): each met a name of the generator's own, a
// declaration of the file or a local, because the entity's ent package was
// imported under the entity's name folded down. The generator imports it as
// `ent<Entity>` now, as payday does (protoc-gen-orm-ent#17), so these build,
// through everything `pd gen` writes -- the bare servers, and payday's layers
// above them. `Request`, `Join`, `Req` and `Q` are more of the names the
// generator binds where a package of ent's is in scope. `Scope` is not here:
// it is a member of the generated Store, and refused (below).
func TestAnEntityMayBeNamedWhatTheEntGeneratorNamesItsOwn(t *testing.T) {
	x := require.New(t)

	l := genApp(t)

	x.NoError(os.WriteFile(filepath.Join(l.Root, "proto", "app", "named.proto"),
		[]byte(namedEntities(110, "Record", "Request", "Doc", "Join", "Previous", "Pred", "Req", "Q")), 0o644))
	x.NoError(pdcli.Gen{Layout: l}.Run(t.Context()))

	build := exec.Command("go", "build", "./...")
	build.Dir = l.Root
	out, err := build.CombinedOutput()
	x.NoError(err, "%s", out)
}

// TestAnEntityMayBeNamedWhatEntsOwnCodeNamesALocal.
//
// ent imports each schema's package by an alias now, `ent<pkg>`, always
// (protobuf-orm/ent#27), so a schema's package meets none of the locals and
// parameters ent's own code declares -- `ctx`, `err`, `ok`, `m`, `i`, `t`,
// `name` -- nor a package it imports, `context`. Each of these entities folds
// down to one of them; they build now, through everything `pd gen` writes.
func TestAnEntityMayBeNamedWhatEntsOwnCodeNamesALocal(t *testing.T) {
	x := require.New(t)

	l := genApp(t)

	x.NoError(os.WriteFile(filepath.Join(l.Root, "proto", "app", "named.proto"),
		[]byte(namedEntities(130, "Ctx", "Err", "Ok", "M", "I", "T", "Name", "Context")), 0o644))
	x.NoError(pdcli.Gen{Layout: l}.Run(t.Context()))

	build := exec.Command("go", "build", "./...")
	build.Dir = l.Root
	out, err := build.CombinedOutput()
	x.NoError(err, "%s", out)
}

// TestANameTheGeneratedCodeTakesIsRefusedByPdGen: a name the generated code
// already has, an entity or a field cannot take, and the generator that
// writes the code refuses it by name from the first day -- not later, when a
// feature that would have met it is turned on. `pd gen` says the generator's
// sentence. ent's refusal comes after every plugin has run, from `ent
// generate` rather than from buf, and is said the same.
func TestANameTheGeneratedCodeTakesIsRefusedByPdGen(t *testing.T) {
	for _, tc := range []struct {
		name string
		src  string
		want string
	}{
		{
			// One of the seventeen names ent's own output takes, refused
			// whatever the features (protobuf-orm/ent#27).
			name: "an entity named Tx",
			src:  namedEntities(130, "Tx"),
			want: `entc/gen: create type Tx: schema lowercase name conflicts with the type Tx, and the method Tx of the generated Client, which the Client's field for the schema meets: "tx"`,
		},
		{
			// A member of what protoc-gen-orm-go writes beside the store
			// (protoc-gen-orm-go#11).
			name: "an entity named Next",
			src:  namedEntities(130, "Next"),
			want: "app.Next: the generated Overlay has a method named after each entity, and Next is already a method of the generated Overlay; name the entity otherwise",
		},
		{
			// A name the store declares in the app's package.
			name: "an entity named Client",
			src:  namedEntities(130, "Client"),
			want: "app.Client: the generated store declares Client in this package already; name the entity otherwise",
		},
		{
			// entql's Filter, on the query and the mutation, whether or not
			// the app turns entql on (protobuf-orm/ent#27).
			name: "a field named filter",
			src:  strings.Replace(namedEntities(130, "Spool"), "  string name = 5", "  string filter = 16;\n  string name = 5", 1),
			want: `entc/gen: check "Spool" method names: field "filter" of schema "Spool" conflicts with the method Filter that entql generates on the query and the mutation`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)

			l := genApp(t)

			x.NoError(os.WriteFile(filepath.Join(l.Root, "proto", "app", "named.proto"), []byte(tc.src), 0o644))
			err := pdcli.Gen{Layout: l}.Run(t.Context())
			x.Error(err)
			x.ErrorContains(err, tc.want)
		})
	}
}

// TestWhatTheEntGeneratorRefusesIsSaidByPdGen: what protoc-gen-orm-ent
// refuses, it refuses with a sentence that names the entity, the edge or the
// file and says why, and `pd gen` is where an app's author reads it -- not a
// stack, and not an exit status alone. Each was code that did not compile,
// or a file buf dropped without a word, before the generator refused it.
func TestWhatTheEntGeneratorRefusesIsSaidByPdGen(t *testing.T) {
	for _, tc := range []struct {
		name string
		file string
		src  string
		want string
	}{
		{
			name: "an entity named after a member of the generated Store",
			file: "named.proto",
			src:  namedEntities(110, "Scope"),
			want: "app.Scope: the generated Server has a method named after each entity, and Scope is already a field of the generated Store; name the entity otherwise",
		},
		{
			name: "a list edge",
			file: "named.proto",
			src: strings.Replace(
				strings.Replace(namedEntities(110, "Shelf"), `import "app/payday/tenant.proto";`, "import \"app/payday/tenant.proto\";\nimport \"app/robot.proto\";", 1),
				"  string name = 5", "  repeated Cell cells = 16 [(orm.edge) = {}];\n  string name = 5", 1),
			want: "app.Shelf.cells is a list edge, which protoc-gen-orm-ent does not write: declare the single side alone, and read the list by the other entity's List filtered by its edge",
		},
		{
			name: "a file whose server would be the store's",
			file: "store.proto",
			src:  namedEntities(110, "Crate"),
			want: "app/store.proto: its server would be written to",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)

			l := genApp(t)

			x.NoError(os.WriteFile(filepath.Join(l.Root, "proto", "app", tc.file), []byte(tc.src), 0o644))
			err := pdcli.Gen{Layout: l}.Run(t.Context())
			x.Error(err)
			x.ErrorContains(err, tc.want)
		})
	}
}

// namedEntities is a file of the test app with an entity of each name,
// numbered from `domain` on: behind the wall, listed and watched, erased
// softly, and with a name about a person, so that each is in every part of
// what `pd gen` writes for an entity like that -- the wall, the list, the
// trail's check of the rows and its seals, the past's names.
func namedEntities(domain int, names ...string) string {
	var b strings.Builder
	b.WriteString(`edition = "2023";

package app;

import "app/payday/tenant.proto";
import "google/protobuf/timestamp.proto";
import "orm.proto";
import "payday.proto";

option features.field_presence = IMPLICIT;
option go_package = "github.com/lesomnus/payday/internal/apptest";
`)
	for i, name := range names {
		fmt.Fprintf(&b, `
message %s {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string name = 5 [(payday.field) = {personal: true}];
  google.protobuf.Timestamp date_updated = 13 [(orm.field) = {version: {}}];
  google.protobuf.Timestamp date_erased = 14 [(orm.field) = {erased: {}}];
  google.protobuf.Timestamp date_created = 15 [(orm.field) = {immutable: true, default: ""}];

  option (orm.message) = {
    rpc: {add: {}, get: {}, patch: {}, erase: {}}
    indexes: [{name: "page", refs: [{name: "tenant", number: 2}, {name: "date_created", number: 15}, {name: "id", number: 1}]}]
  };
  option (payday.entity) = {
    domain: %d
    list: {
      order: [{field: {name: "date_created"}}, {field: {name: "id"}}]
      with: [{name: "tenant"}]
      by: [{name: "ref"}, {name: "tenant"}]
      size: 50
      max: 100
    }
    watch: {}
  };
}
`, name, domain+i)
	}

	return b.String()
}

// TestEveryEntPackageIsImportedUnderPaydaysName.
//
// What makes the test above hold for every name and not only its four: no
// package of an entity is imported under the name ent gave it. One path built
// by hand -- the outbox's drain and the walk of a `via` each built one -- is
// that name back, and an entity named like a local of the function it is in
// does not compile again. Read off the app's committed file, which every
// entity's package is in.
func TestEveryEntPackageIsImportedUnderPaydaysName(t *testing.T) {
	x := require.New(t)

	at := filepath.Join("..", "apptest", "server", "pd", "pd.g.go")
	f, err := parser.ParseFile(token.NewFileSet(), at, nil, parser.ImportsOnly)
	x.NoError(err)

	const ent = "github.com/lesomnus/payday/internal/apptest/internal/ent/"
	n := 0
	for _, v := range f.Imports {
		path, err := strconv.Unquote(v.Path.Value)
		x.NoError(err)

		pkg, ok := strings.CutPrefix(path, ent)
		if !ok || strings.Contains(pkg, "/") || pkg == "predicate" {
			continue
		}

		n++
		x.NotNil(v.Name, "%s is imported under the name ent gave it", path)
		x.True(strings.HasPrefix(v.Name.Name, "ent") && strings.ContainsFunc(v.Name.Name, unicode.IsUpper),
			"%s is imported as %s, a name an entity's package may have", path, v.Name.Name)
	}
	x.Positive(n, "no package of an entity: the test reads the wrong file")
}
