package pdcli_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdcli"
)

// grade is a file of the test app that declares an enum and no entity.
const grade = `edition = "2023";

package app;

option go_package = "github.com/lesomnus/payday/internal/apptest";

enum Grade {
  GRADE_UNSPECIFIED = 0;
  GRADE_FINE = 1;
  GRADE_COARSE = 2;
}
`

// sieve is a file of the test app whose entity names a row by [grade]'s enum,
// declared in that other file: a unique field, `mesh`, and a part of a unique
// index, `bin` of `grade` and `label`.
const sieve = `edition = "2023";

package app;

import "app/grade.proto";
import "app/payday/tenant.proto";
import "google/protobuf/timestamp.proto";
import "orm.proto";
import "payday.proto";

option features.field_presence = IMPLICIT;
option go_package = "github.com/lesomnus/payday/internal/apptest";

message Sieve {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  Grade mesh = 16 [(orm.field) = {unique: true}];
  Grade grade = 17;
  string label = 18;
  google.protobuf.Timestamp date_updated = 13 [(orm.field) = {version: {}}];
  google.protobuf.Timestamp date_erased = 14 [(orm.field) = {erased: {}}];
  google.protobuf.Timestamp date_created = 15 [(orm.field) = {immutable: true, default: ""}];

  option (orm.message) = {
    rpc: {add: {}, get: {}, patch: {}, erase: {}}
    indexes: [
      {name: "page", refs: [{name: "tenant", number: 2}, {name: "date_created", number: 15}, {name: "id", number: 1}]},
      {name: "bin", refs: [{name: "grade", number: 17}, {name: "label", number: 18}], unique: true}
    ]
  };
  option (payday.entity) = {
    domain: 170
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

// TestAnEnumOfAnotherFileNamesARow: [sieve] names its rows by an enum
// [grade] declares, and generates, builds and vets, and its rows are named by
// it through the stack an app serves: added, refused a second of a name, read
// and changed by that name, and listed.
//
// On the earlier protoc-gen-orm-service the contract did not compile: it
// named `Grade` in the reference, the Add and the Patch, and did not import
// the file that declares it (protoc-gen-orm-service#14).
func TestAnEnumOfAnotherFileNamesARow(t *testing.T) {
	x := require.New(t)

	l := genApp(t)
	x.NoError(os.WriteFile(filepath.Join(l.Root, "proto", "app", "grade.proto"), []byte(grade), 0o644))
	x.NoError(os.WriteFile(filepath.Join(l.Root, "proto", "app", "sieve.proto"), []byte(sieve), 0o644))
	x.NoError(pdcli.Gen{Layout: l}.Run(t.Context()))
	x.NoError(os.WriteFile(filepath.Join(l.Root, "cmd", "sieve_test.go"), []byte(sieveTest), 0o644))

	run := exec.CommandContext(t.Context(), "go", "test", "./cmd", "-run", "^TestAnEnumOfAnotherFileNamesASieve$", "-count=1", "-v")
	run.Dir = l.Root
	run.WaitDelay = 2 * time.Second
	out, err := run.CombinedOutput()
	x.NoError(err, "%s", out)
	x.Contains(string(out), "--- PASS: TestAnEnumOfAnotherFileNamesASieve", "%s", out)

	vet := exec.CommandContext(t.Context(), "go", "vet", ".", "./server/...", "./internal/ent/...")
	vet.Dir = l.Root
	out, err = vet.CombinedOutput()
	x.NoError(err, "%s", out)
}

// sieveTest is the test app's own test of [sieve], in its `cmd` package.
const sieveTest = `package cmd_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	app "github.com/lesomnus/payday/internal/apptest"
)

func TestAnEnumOfAnotherFileNamesASieve(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	ctx = b.as(ctx)
	tenant := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()

	one, err := b.Walled.Sieve().Add(ctx, app.SieveAddRequest_builder{
		Tenant: tenant, Mesh: app.Grade_GRADE_FINE, Grade: app.Grade_GRADE_FINE, Label: "a",
	}.Build())
	x.NoError(err)
	two, err := b.Walled.Sieve().Add(ctx, app.SieveAddRequest_builder{
		Tenant: tenant, Mesh: app.Grade_GRADE_COARSE, Grade: app.Grade_GRADE_FINE, Label: "b",
	}.Build())
	x.NoError(err)

	// The unique field and the unique index are unique in the database.
	_, err = b.Walled.Sieve().Add(ctx, app.SieveAddRequest_builder{
		Tenant: tenant, Mesh: app.Grade_GRADE_FINE, Grade: app.Grade_GRADE_COARSE, Label: "c",
	}.Build())
	x.Equal(codes.AlreadyExists, status.Code(err), "%v", err)
	_, err = b.Walled.Sieve().Add(ctx, app.SieveAddRequest_builder{
		Tenant: tenant, Mesh: app.Grade_GRADE_UNSPECIFIED, Grade: app.Grade_GRADE_FINE, Label: "b",
	}.Build())
	x.Equal(codes.AlreadyExists, status.Code(err), "%v", err)

	// A row is named by each.
	byMesh, err := b.Walled.Sieve().Get(ctx, app.SieveGetRequest_builder{
		Ref: app.SieveRef_builder{Mesh: app.Grade_GRADE_COARSE.Enum()}.Build(),
	}.Build())
	x.NoError(err)
	x.Equal(two.GetId(), byMesh.GetId())
	byBin, err := b.Walled.Sieve().Get(ctx, app.SieveGetRequest_builder{
		Ref: app.SieveRef_builder{Bin: app.SieveRefByBin_builder{
			Grade: app.Grade_GRADE_FINE.Enum(), Label: new("a"),
		}.Build()}.Build(),
	}.Build())
	x.NoError(err)
	x.Equal(one.GetId(), byBin.GetId())

	// Changed by one, to another of the enum, and listed.
	patched, err := b.Walled.Sieve().Patch(ctx, app.SievePatchRequest_builder{
		Ref: app.SieveRef_builder{Mesh: app.Grade_GRADE_FINE.Enum()}.Build(), DateUpdated: byBin.GetDateUpdated(), Grade: app.Grade_GRADE_COARSE.Enum(),
	}.Build())
	x.NoError(err)
	x.Equal(one.GetId(), patched.GetId())
	x.Equal(app.Grade_GRADE_COARSE, patched.GetGrade())
	res, err := b.Walled.Sieve().List(ctx, app.SieveListRequest_builder{}.Build())
	x.NoError(err)
	x.Len(res.GetItems(), 2)
}
`
