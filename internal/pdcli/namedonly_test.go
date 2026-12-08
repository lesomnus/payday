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

// TestAWriteNamedOnlyThroughARowBuilds: [tag] generates, builds and vets, and
// an Apply by its slug writes the row it names, through the stack an app
// serves.
//
// The gate's Apply for such an entity compiled its document into a plan that
// nothing asked, and the generated package did not build (`declared and not
// used: plan`). The test app has no entity of the shape, and the generator's
// own test of it reads the text it writes, which compiles nothing.
func TestAWriteNamedOnlyThroughARowBuilds(t *testing.T) {
	x := require.New(t)

	l := genApp(t)
	x.NoError(os.WriteFile(filepath.Join(l.Root, "proto", "app", "tag.proto"), []byte(tag), 0o644))
	x.NoError(pdcli.Gen{Layout: l}.Run(t.Context()))
	x.NoError(os.WriteFile(filepath.Join(l.Root, "cmd", "tag_test.go"), []byte(tagTest), 0o644))

	vet := exec.CommandContext(t.Context(), "go", "vet", ".", "./server/...", "./internal/ent/...")
	vet.Dir = l.Root
	out, err := vet.CombinedOutput()
	x.NoError(err, "%s", out)

	run := exec.CommandContext(t.Context(), "go", "test", "./cmd", "-run", "^TestATagIsAppliedByItsSlug$", "-count=1", "-v")
	run.Dir = l.Root
	run.WaitDelay = 2 * time.Second
	out, err = run.CombinedOutput()
	x.NoError(err, "%s", out)
	x.Contains(string(out), "--- PASS: TestATagIsAppliedByItsSlug", "%s", out)
}

// tagTest is the test app's own test of [tag], in its `cmd` package.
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
