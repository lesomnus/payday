package pdcli_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdcli"
)

// spindle is an entity of the test app with an enum declared inside its
// message, `Kind`, and one at the top of the file, `Grade`, each as a field
// and as a part of a plain index.
//
// Not as a unique field, nor as a part of a unique index, though the graph
// names either as protoc-gen-go does now and protoc-gen-orm-go writes
// `SpindleBySlot(v Spindle_Kind)`: protoc-gen-orm-ent's Pick hands ent's
// predicate the enum without making it the int32 ent's column is
// (`cannot use req.GetSlot() (value of int32 type apptest.Spindle_Kind) as
// int32 value in argument to entSpindle.SlotEQ`), for an enum at the top of a
// file as for one inside a message. That is the generator's to mend.
const spindle = `edition = "2023";

package app;

import "app/payday/tenant.proto";
import "google/protobuf/timestamp.proto";
import "orm.proto";
import "payday.proto";

option features.field_presence = IMPLICIT;
option go_package = "github.com/lesomnus/payday/internal/apptest";

enum Grade {
  GRADE_UNSPECIFIED = 0;
  GRADE_FINE = 1;
  GRADE_COARSE = 2;
}

message Spindle {
  enum Kind {
    KIND_UNSPECIFIED = 0;
    KIND_WARP = 1;
    KIND_WEFT = 2;
  }

  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  Kind kind = 16;
  Grade grade = 17;
  string label = 18;
  google.protobuf.Timestamp date_updated = 13 [(orm.field) = {version: {}}];
  google.protobuf.Timestamp date_erased = 14 [(orm.field) = {erased: {}}];
  google.protobuf.Timestamp date_created = 15 [(orm.field) = {immutable: true, default: ""}];

  option (orm.message) = {
    rpc: {add: {}, get: {}, patch: {}, erase: {}}
    indexes: [
      {name: "page", refs: [{name: "tenant", number: 2}, {name: "date_created", number: 15}, {name: "id", number: 1}]},
      {name: "sort", refs: [{name: "kind", number: 16}, {name: "grade", number: 17}, {name: "label", number: 18}]}
    ]
  };
  option (payday.entity) = {
    domain: 143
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
`

// TestAnEnumMayBeDeclaredInsideItsEntity: [spindle] generates, builds, vets,
// and a row of it holding each enum is written, read, changed and listed
// through the stack an app serves.
func TestAnEnumMayBeDeclaredInsideItsEntity(t *testing.T) {
	x := require.New(t)

	l := genApp(t)
	x.NoError(os.WriteFile(filepath.Join(l.Root, "proto", "app", "spindle.proto"), []byte(spindle), 0o644))
	x.NoError(pdcli.Gen{Layout: l}.Run(t.Context()))
	x.NoError(os.WriteFile(filepath.Join(l.Root, "cmd", "spindle_test.go"), []byte(spindleTest), 0o644))

	run := exec.CommandContext(t.Context(), "go", "test", "./cmd", "-run", "^TestASpindleHoldsItsEnums$", "-count=1", "-v")
	run.Dir = l.Root
	run.WaitDelay = 2 * time.Second
	out, err := run.CombinedOutput()
	x.NoError(err, "%s", out)
	x.Contains(string(out), "--- PASS: TestASpindleHoldsItsEnums", "%s", out)

	vet := exec.CommandContext(t.Context(), "go", "vet", ".", "./server/...", "./internal/ent/...")
	vet.Dir = l.Root
	out, err = vet.CombinedOutput()
	x.NoError(err, "%s", out)
}

// spindleTest is the test app's own test of [spindle], in its `cmd` package.
const spindleTest = `package cmd_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	app "github.com/lesomnus/payday/internal/apptest"
)

func TestASpindleHoldsItsEnums(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	ctx = b.as(ctx)
	tenant := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()

	one, err := b.Walled.Spindle().Add(ctx, app.SpindleAddRequest_builder{
		Tenant: tenant, Kind: app.Spindle_KIND_WARP, Grade: app.Grade_GRADE_FINE, Label: "a",
	}.Build())
	x.NoError(err)

	got, err := b.Walled.Spindle().Get(ctx, one.Pick())
	x.NoError(err)
	x.Equal(app.Spindle_KIND_WARP, got.GetKind())
	x.Equal(app.Grade_GRADE_FINE, got.GetGrade())

	patched, err := b.Walled.Spindle().Patch(ctx, app.SpindlePatchRequest_builder{
		Ref: one.Ref(), DateUpdated: got.GetDateUpdated(), Kind: app.Spindle_KIND_WEFT.Enum(), Grade: app.Grade_GRADE_COARSE.Enum(),
	}.Build())
	x.NoError(err)
	x.Equal(app.Spindle_KIND_WEFT, patched.GetKind())
	x.Equal(app.Grade_GRADE_COARSE, patched.GetGrade())

	res, err := b.Walled.Spindle().List(ctx, app.SpindleListRequest_builder{}.Build())
	x.NoError(err)
	x.Len(res.GetItems(), 1)
	x.Equal(app.Spindle_KIND_WEFT, res.GetItems()[0].GetKind())
	x.Equal(app.Grade_GRADE_COARSE, res.GetItems()[0].GetGrade())
}
`

// TestAnEntityIsNamedAsGoNamesItsMessage: every generator writes an entity
// into Go by its name, so an entity Go knows by another name is refused when
// the graph is parsed, by name (protobuf-orm#7), and `pd gen` says the
// graph's sentence once. Each generated before, and did not build -- or did
// not parse -- in files the app cannot edit.
func TestAnEntityIsNamedAsGoNamesItsMessage(t *testing.T) {
	for _, tc := range []struct {
		name string
		src  string
		want string
	}{
		{
			// protoc-gen-go names it Spool.
			name: "an entity in lower case",
			src:  strings.Replace(namedEntities(130, "Spool"), "message Spool {", "message spool {", 1),
			want: `app.spool: an entity is written into Go by its name, and protoc-gen-go names this message "Spool": name the entity so`,
		},
		{
			// A letter after a digit begins a word, to protoc-gen-go.
			name: "an entity with a letter after a digit",
			src:  namedEntities(130, "O2m"),
			want: `app.O2m: an entity is written into Go by its name, and protoc-gen-go names this message "O2M": name the entity so`,
		},
		{
			// An entity declared inside another message, which an edge
			// names: Go knows it as Shelf_Box.
			name: "an entity declared inside another message",
			src: strings.Replace(namedEntities(130, "Shelf"), "  string name = 5", `  message Box {
    bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
    Tenant tenant = 2 [(orm.edge) = {immutable: true}];

    option (orm.message) = {rpc: {add: {}, get: {}}};
    option (payday.entity) = {domain: 131};
  }

  Box box = 16 [(orm.edge) = {}];
  string name = 5`, 1),
			want: `app.Shelf.Box: an entity is written into Go by its name, and protoc-gen-go names this message "Shelf_Box", which a message declared inside another is never named: declare the entity at the top of its file`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)

			l := genApp(t)

			x.NoError(os.WriteFile(filepath.Join(l.Root, "proto", "app", "named.proto"), []byte(tc.src), 0o644))
			err := pdcli.Gen{Layout: l}.Run(t.Context())
			x.Error(err)
			x.ErrorContains(err, tc.want)
			x.Equal(1, strings.Count(err.Error(), tc.want), "said more than once:\n%s", err)
		})
	}
}
