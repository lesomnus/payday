package pdcli_test

// tag is a file of the test app whose entity is named through a row behind the
// wall and moves no edge: a slug through its tenant, an `Apply`, and nothing
// else that points anywhere. Its write is in the gate for its name alone.
const tag = `edition = "2023";

package app;

import "app/payday/tenant.proto";
import "google/protobuf/timestamp.proto";
import "orm.proto";
import "payday.proto";

option features.field_presence = IMPLICIT;
option go_package = "github.com/lesomnus/payday/internal/apptest";

message Tag {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string alias = 4;
  string label = 16;
  google.protobuf.Timestamp date_updated = 13 [(orm.field) = {version: {}}];
  google.protobuf.Timestamp date_created = 15 [(orm.field) = {immutable: true, default: ""}];

  option (orm.message) = {
    rpc: {add: {}, get: {}, patch: {}, apply: {}, erase: {}}
    indexes: [{name: "slug", refs: [{name: "alias", number: 4}, {name: "tenant", number: 2}], unique: true}]
  };
  option (payday.entity) = {domain: 171, erase: {hard: {}}};
}
`

// tagTest applies a [tag] by its slug and checks the row it names.
//
// The gate's Apply for such an entity compiled its document into a plan that
// nothing asked, and the generated package did not build (`declared and not
// used: plan`). The test app has no entity of the shape, and the generator's
// own test of it reads the text it writes, which compiles nothing.
const tagTest = `package cmd_test

import (
	"testing"

	"github.com/lesomnus/protobuf-patch/patch"
	"github.com/lesomnus/z"
	"github.com/stretchr/testify/require"

	app "github.com/lesomnus/payday/internal/apptest"
)

func TestATagIsAppliedByItsSlug(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	ctx = b.as(ctx)
	tenant := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()

	one, err := b.Walled.Tag().Add(ctx, app.TagAddRequest_builder{Tenant: tenant, Alias: "front", Label: "a"}.Build())
	x.NoError(err)

	slug := app.TagRef_builder{Slug: app.TagRefBySlug_builder{Tenant: tenant, Alias: z.Ptr("front")}.Build()}.Build()
	applied, err := b.Walled.Tag().Apply(ctx, app.TagApplyRequest_builder{
		Ref: slug, Patch: patch.MustNewUntyped(patch.Target(patch.Name("label")).Assign(patch.Str("b"))),
	}.Build())
	x.NoError(err)
	x.Equal(one.GetId(), applied.GetId())
	x.Equal("b", applied.GetLabel())
}
`
