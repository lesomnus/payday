package pdcli_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdcli"
)

// cog is a file of the test app with an enum at its top, `Tier`, and one
// declared inside its entity, `Cog.Kind`, each a name for a row: a unique
// field, `slot` and `rung`, and both the parts of a unique index, `spot`.
const cog = `edition = "2023";

package app;

import "app/payday/tenant.proto";
import "google/protobuf/timestamp.proto";
import "orm.proto";
import "payday.proto";

option features.field_presence = IMPLICIT;
option go_package = "github.com/lesomnus/payday/internal/apptest";

enum Tier {
  TIER_UNSPECIFIED = 0;
  TIER_LOW = 1;
  TIER_HIGH = 2;
}

message Cog {
  enum Kind {
    KIND_UNSPECIFIED = 0;
    KIND_WARP = 1;
    KIND_WEFT = 2;
  }

  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  Kind slot = 16 [(orm.field) = {unique: true}];
  Tier rung = 17 [(orm.field) = {unique: true}];
  Kind kind = 18;
  Tier tier = 19;
  string label = 20;
  google.protobuf.Timestamp date_updated = 13 [(orm.field) = {version: {}}];
  google.protobuf.Timestamp date_erased = 14 [(orm.field) = {erased: {}}];
  google.protobuf.Timestamp date_created = 15 [(orm.field) = {immutable: true, default: ""}];

  option (orm.message) = {
    rpc: {add: {}, get: {}, patch: {}, erase: {}}
    indexes: [
      {name: "page", refs: [{name: "tenant", number: 2}, {name: "date_created", number: 15}, {name: "id", number: 1}]},
      {name: "spot", refs: [{name: "kind", number: 18}, {name: "tier", number: 19}], unique: true}
    ]
  };
  option (payday.entity) = {
    domain: 150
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

// TestAnEnumNamesARow: [cog] generates, builds and vets, and its rows are
// named by each enum -- a unique field, a unique index -- through the stack an
// app serves: added, refused a second of a name, read and changed by that
// name, and listed.
//
// On the earlier protoc-gen-orm-ent it did not build: its Pick handed ent's
// predicate the enum without the int32 cast ent's column takes, in
// `server/bare` (protoc-gen-orm-ent#37).
//
// The page's half needs protoc-gen-es, installed only where
// `npm ci --prefix internal/apptest/ts` has run: it skips, saying so, anywhere
// else, as [TestAHiddenAndADisabledIndexAreNoMemberOfTheReference]'s does.
func TestAnEnumNamesARow(t *testing.T) {
	x := require.New(t)

	l := genApp(t)
	x.NoError(os.WriteFile(filepath.Join(l.Root, "proto", "app", "cog.proto"), []byte(cog), 0o644))
	x.NoError(pdcli.Gen{Layout: l}.Run(t.Context()))
	x.NoError(os.WriteFile(filepath.Join(l.Root, "cmd", "cog_test.go"), []byte(cogTest), 0o644))

	run := exec.CommandContext(t.Context(), "go", "test", "./cmd", "-run", "^TestAnEnumNamesACog$", "-count=1", "-v")
	run.Dir = l.Root
	run.WaitDelay = 2 * time.Second
	out, err := run.CombinedOutput()
	x.NoError(err, "%s", out)
	x.Contains(string(out), "--- PASS: TestAnEnumNamesACog", "%s", out)

	vet := exec.CommandContext(t.Context(), "go", "vet", ".", "./server/...", "./internal/ent/...")
	vet.Dir = l.Root
	out, err = vet.CombinedOutput()
	x.NoError(err, "%s", out)

	t.Run("the page's TypeScript", func(t *testing.T) {
		pageBuilds(t, l, []string{"cog_pb.ts", "cog_svc_pb.ts"}, "export const Cog = {")
	})
}

// cogTest is the test app's own test of [cog], in its `cmd` package.
const cogTest = `package cmd_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	app "github.com/lesomnus/payday/internal/apptest"
)

func TestAnEnumNamesACog(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	ctx = b.as(ctx)
	tenant := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()

	one, err := b.Walled.Cog().Add(ctx, app.CogAddRequest_builder{
		Tenant: tenant, Slot: app.Cog_KIND_WARP, Rung: app.Tier_TIER_LOW, Kind: app.Cog_KIND_WARP, Tier: app.Tier_TIER_HIGH, Label: "a",
	}.Build())
	x.NoError(err)
	two, err := b.Walled.Cog().Add(ctx, app.CogAddRequest_builder{
		Tenant: tenant, Slot: app.Cog_KIND_WEFT, Rung: app.Tier_TIER_HIGH, Kind: app.Cog_KIND_WARP, Tier: app.Tier_TIER_LOW, Label: "b",
	}.Build())
	x.NoError(err)

	// Each unique enum is unique in the database.
	_, err = b.Walled.Cog().Add(ctx, app.CogAddRequest_builder{
		Tenant: tenant, Slot: app.Cog_KIND_WARP, Rung: app.Tier_TIER_UNSPECIFIED, Kind: app.Cog_KIND_WEFT, Tier: app.Tier_TIER_LOW, Label: "c",
	}.Build())
	x.Equal(codes.AlreadyExists, status.Code(err), "%v", err)
	_, err = b.Walled.Cog().Add(ctx, app.CogAddRequest_builder{
		Tenant: tenant, Slot: app.Cog_KIND_UNSPECIFIED, Rung: app.Tier_TIER_LOW, Kind: app.Cog_KIND_WEFT, Tier: app.Tier_TIER_LOW, Label: "c",
	}.Build())
	x.Equal(codes.AlreadyExists, status.Code(err), "%v", err)
	_, err = b.Walled.Cog().Add(ctx, app.CogAddRequest_builder{
		Tenant: tenant, Slot: app.Cog_KIND_UNSPECIFIED, Rung: app.Tier_TIER_UNSPECIFIED, Kind: app.Cog_KIND_WARP, Tier: app.Tier_TIER_LOW, Label: "c",
	}.Build())
	x.Equal(codes.AlreadyExists, status.Code(err), "%v", err)

	// A row is named by each.
	bySlot, err := b.Walled.Cog().Get(ctx, app.CogGetRequest_builder{
		Ref: app.CogRef_builder{Slot: app.Cog_KIND_WEFT.Enum()}.Build(),
	}.Build())
	x.NoError(err)
	x.Equal(two.GetId(), bySlot.GetId())
	byRung, err := b.Walled.Cog().Get(ctx, app.CogGetRequest_builder{
		Ref: app.CogRef_builder{Rung: app.Tier_TIER_LOW.Enum()}.Build(),
	}.Build())
	x.NoError(err)
	x.Equal(one.GetId(), byRung.GetId())
	bySpot, err := b.Walled.Cog().Get(ctx, app.CogGetRequest_builder{
		Ref: app.CogRef_builder{Spot: app.CogRefBySpot_builder{
			Kind: app.Cog_KIND_WARP.Enum(), Tier: app.Tier_TIER_LOW.Enum(),
		}.Build()}.Build(),
	}.Build())
	x.NoError(err)
	x.Equal(two.GetId(), bySpot.GetId())

	// Changed by one, and listed.
	patched, err := b.Walled.Cog().Patch(ctx, app.CogPatchRequest_builder{
		Ref: app.CogRef_builder{Rung: app.Tier_TIER_LOW.Enum()}.Build(), DateUpdated: byRung.GetDateUpdated(), Slot: app.Cog_KIND_UNSPECIFIED.Enum(),
	}.Build())
	x.NoError(err)
	x.Equal(one.GetId(), patched.GetId())
	x.Equal(app.Cog_KIND_UNSPECIFIED, patched.GetSlot())
	res, err := b.Walled.Cog().List(ctx, app.CogListRequest_builder{}.Build())
	x.NoError(err)
	x.Len(res.GetItems(), 2)
}
`

// pageBuilds generates the page's TypeScript of the app at `l`, holds that
// entities.ts declares each of `decls`, and type-checks what protobuf-es wrote
// of each of `files` under gen/app, with the test app's page's own compiler
// and settings. It skips, saying so, where the test app's page has no
// protoc-gen-es installed.
//
// Not the whole of gen/: entities.ts and the rest of what payday writes import
// payday's own package, which is built nowhere the Go tests run (CI's `go`
// job installs it and does not build it); what they say of an entity is
// strings, held here by what they hold.
func pageBuilds(t *testing.T, l pdcli.Layout, files []string, decls ...string) {
	t.Helper()
	x := require.New(t)

	payday, err := filepath.Abs(filepath.Join("..", ".."))
	x.NoError(err)
	page := filepath.Join(payday, "internal", "apptest", "ts")
	modules := filepath.Join(page, "node_modules")
	if _, err := os.Stat(filepath.Join(modules, ".bin", "protoc-gen-es")); err != nil {
		t.Skip("the test app's page has no protoc-gen-es installed, so its TypeScript is not generated here: npm ci --prefix internal/apptest/ts")
	}

	x.NoError(os.MkdirAll(filepath.Join(l.Root, "ts"), 0o755))
	x.NoError(os.Symlink(modules, filepath.Join(l.Root, "ts", "node_modules")))
	x.NoError(pdcli.Gen{Layout: l}.Ts(t.Context()))

	b, err := os.ReadFile(filepath.Join(l.Root, "ts", "gen", "entities.ts"))
	x.NoError(err)
	for _, v := range decls {
		x.Contains(string(b), v)
	}

	// Against the page's own settings, and as the module the page is.
	include := make([]string, len(files))
	for i, v := range files {
		_, err := os.Stat(filepath.Join(l.Root, "ts", "gen", "app", v))
		x.NoError(err, "protobuf-es wrote no %s", v)
		include[i] = strconv.Quote("gen/app/" + v)
	}
	x.NoError(os.WriteFile(filepath.Join(l.Root, "ts", "package.json"), []byte(`{"type": "module"}`+"\n"), 0o644))
	x.NoError(os.WriteFile(filepath.Join(l.Root, "ts", "tsconfig.json"), []byte(`{
  "extends": `+strconv.Quote(filepath.Join(page, "tsconfig.json"))+`,
  "compilerOptions": {"noEmit": true},
  "include": [`+strings.Join(include, ", ")+`]
}
`), 0o644))
	tsc := exec.CommandContext(t.Context(), filepath.Join(modules, ".bin", "tsc"), "-p", "tsconfig.json")
	tsc.Dir = filepath.Join(l.Root, "ts")
	out, err := tsc.CombinedOutput()
	x.NoError(err, "%s", strings.TrimSpace(string(out)))
}
