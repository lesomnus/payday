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

// gadget is an entity of the test app whose fields protoc-gen-go does not
// name the way a name is folded: `build`, whose builder field would be the
// builder's own `Build`, and `label` beside `get_label`, whose getter would
// be `label`'s. And a unique index over a string, a bool and an integer.
const gadget = `edition = "2023";

package app;

import "app/payday/tenant.proto";
import "google/protobuf/timestamp.proto";
import "orm.proto";
import "payday.proto";

option features.field_presence = IMPLICIT;
option go_package = "github.com/lesomnus/payday/internal/apptest";

message Gadget {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string alias = 4;
  string build = 16;
  string label = 17;
  string get_label = 18;
  string kind = 19;
  bool on = 20;
  int64 rank = 21;
  google.protobuf.Timestamp date_updated = 13 [(orm.field) = {version: {}}];
  google.protobuf.Timestamp date_erased = 14 [(orm.field) = {erased: {}}];
  google.protobuf.Timestamp date_created = 15 [(orm.field) = {immutable: true, default: ""}];

  option (orm.message) = {
    rpc: {add: {}, get: {}, patch: {}, apply: {}, erase: {}}
    indexes: [
      {name: "page", refs: [{name: "tenant", number: 2}, {name: "date_created", number: 15}, {name: "id", number: 1}]},
      {name: "spot", refs: [{name: "kind", number: 19}, {name: "on", number: 20}, {name: "rank", number: 21}], unique: true}
    ]
  };
  option (payday.entity) = {
    domain: 120
    list: {
      order: [{field: {name: "date_created"}}, {field: {name: "id"}}]
      by: [{name: "ref"}, {name: "tenant"}, {name: "build"}, {name: "get_label"}]
      size: 50
      max: 100
    }
    watch: {}
  };
}
`

// TestAFieldIsNamedWhatProtocGenGoNamedIt: an entity with the fields and the
// index of [gadget] generates, builds, and is written, read and listed through
// the stack an app serves -- the gate, the Sink, the trail -- with the bool of
// its unique index false and true.
//
// `build`'s accessor is `GetBuild_` and its builder field `Build_`, which a
// generator that folds the field's name into `GetBuild` and `Build` gets
// wrong. protoc-gen-orm-ent and protoc-gen-orm-go ask protogen for both now
// (protoc-gen-orm-ent#21), and so does payday's own generator, whose filter on
// `build` called `f.GetBuild()` ([pdgen.Accessors]). A unique index with a
// bool in it did not compile in protoc-gen-orm-go's query code.
func TestAFieldIsNamedWhatProtocGenGoNamedIt(t *testing.T) {
	x := require.New(t)

	l := genApp(t)
	x.NoError(os.WriteFile(filepath.Join(l.Root, "proto", "app", "gadget.proto"), []byte(gadget), 0o644))
	x.NoError(pdcli.Gen{Layout: l}.Run(t.Context()))
	x.NoError(os.WriteFile(filepath.Join(l.Root, "cmd", "gadget_test.go"), []byte(gadgetTest), 0o644))

	run := exec.CommandContext(t.Context(), "go", "test", "./cmd", "-run", "^TestAGadgetIsWrittenAndRead$", "-count=1", "-v")
	run.Dir = l.Root
	run.WaitDelay = 2 * time.Second
	out, err := run.CombinedOutput()
	x.NoError(err, "%s", out)
	x.Contains(string(out), "--- PASS: TestAGadgetIsWrittenAndRead", "%s", out)
}

// gadgetTest is the test app's own test of [gadget], in its `cmd` package,
// where the stack it serves is built.
const gadgetTest = `package cmd_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	app "github.com/lesomnus/payday/internal/apptest"
)

func TestAGadgetIsWrittenAndRead(t *testing.T) {
	b, ctx := build(t)
	ctx = b.as(ctx)
	tenant := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()

	for i, on := range []bool{false, true} {
		t.Run(fmt.Sprint(on), func(t *testing.T) {
			x := require.New(t)

			v, err := b.Walled.Gadget().Add(ctx, app.GadgetAddRequest_builder{
				Tenant: tenant, Alias: fmt.Sprintf("g-%d", i),
				Build_: "first", Label: "label", GetLabel: "get-label",
				Kind: "arm", On: on, Rank: 7,
			}.Build())
			x.NoError(err)
			x.Equal("first", v.GetBuild_())
			x.Equal("label", v.GetLabel())
			x.Equal("get-label", v.GetGetLabel())

			_, err = b.Walled.Gadget().Patch(ctx, app.GadgetPatchRequest_builder{
				Ref:    app.GadgetRef_builder{Id: v.GetId()}.Build(),
				Build_: new("second"), Label: new("label-2"), GetLabel: new("get-label-2"),
				DateUpdatedForce: new(true),
			}.Build())
			x.NoError(err)

			got, err := b.Walled.Gadget().Get(ctx, app.GadgetGetRequest_builder{
				Ref: app.GadgetRef_builder{Spot: app.GadgetRefBySpot_builder{
					Kind: new("arm"), On: new(on), Rank: new(int64(7)),
				}.Build()}.Build(),
			}.Build())
			x.NoError(err)
			x.Equal(v.GetId(), got.GetId(), "the lookup by the index found another row")
			x.Equal(on, got.GetOn())
			x.Equal("second", got.GetBuild_())
			x.Equal("label-2", got.GetLabel())
			x.Equal("get-label-2", got.GetGetLabel())

			// And by them, through the filter payday writes for a List.
			res, err := b.Walled.Gadget().List(ctx, app.GadgetListRequest_builder{
				Filters: []*app.GadgetFilter{app.GadgetFilter_builder{
					Build_: new("second"), GetLabel: new("get-label-2"),
				}.Build()},
			}.Build())
			x.NoError(err)
			x.Len(res.GetItems(), i+1, "a filter on build and get_label")
		})
	}
}
`
