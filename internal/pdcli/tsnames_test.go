package pdcli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdcli"
)

// spoke is an entity of the test app whose fields are named as a JavaScript
// object names its own properties: an identifier `constructor`, a secret
// `value_of` and an edge `to_string`. protobuf-es gives each a `$` after its
// name (`constructor$`), which is the name the page reads it by.
const spoke = `edition = "2023";

package app;

import "app/payday/tenant.proto";
import "google/protobuf/timestamp.proto";
import "orm.proto";
import "payday.proto";

option features.field_presence = IMPLICIT;
option go_package = "github.com/lesomnus/payday/internal/apptest";

message Spoke {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  bytes constructor = 16 [(orm.field) = {type: TYPE_UUID, default: ""}];
  string value_of = 17 [(orm.field) = {default: ""}, (payday.field) = {secret: true}];
  Tenant to_string = 18 [(orm.edge) = {nullable: true}];
  google.protobuf.Timestamp date_updated = 13 [(orm.field) = {version: {}}];
  google.protobuf.Timestamp date_created = 15 [(orm.field) = {immutable: true, default: ""}];

  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 144, erase: {hard: {}}};
}
`

// TestThePageNamesAFieldAsProtobufEsDoes: what `pd gen --ts` writes of an
// entity's fields by name -- the identifiers and the edges in
// `entities.g.ts`, the secrets in `entities.ts` -- is
// the name protobuf-es gives the property, `$` and all, for a field named as
// an object's own property.
//
// It wrote the field's name camel-cased, `constructor`, where the message has
// `constructor$`: the store took no edge named so apart from its row, the
// devtools read no identifier, and a request holding a secret named so was
// kept on disk in the clear, since `Queries.send` looked for the secret by a
// name the request does not have. Nothing failed to build: each is a string.
//
// The whole of it needs protoc-gen-es, which is installed only where
// `npm ci --prefix internal/apptest/ts` has run: it skips, saying so,
// anywhere else, as [checkHiddenIndexes]'s
// page half does.
func TestThePageNamesAFieldAsProtobufEsDoes(t *testing.T) {
	x := require.New(t)

	payday, err := filepath.Abs(filepath.Join("..", ".."))
	x.NoError(err)
	modules := filepath.Join(payday, "internal", "apptest", "ts", "node_modules")
	if _, err := os.Stat(filepath.Join(modules, ".bin", "protoc-gen-es")); err != nil {
		t.Skip("the test app's page has no protoc-gen-es installed, so its TypeScript is not generated here: npm ci --prefix internal/apptest/ts")
	}

	l := genApp(t)
	x.NoError(os.WriteFile(filepath.Join(l.Root, "proto", "app", "spoke.proto"), []byte(spoke), 0o644))
	x.NoError(pdcli.Gen{Layout: l}.Run(t.Context()))

	x.NoError(os.MkdirAll(filepath.Join(l.Root, "ts"), 0o755))
	x.NoError(os.Symlink(modules, filepath.Join(l.Root, "ts", "node_modules")))
	x.NoError(pdcli.Gen{Layout: l}.Ts(t.Context()))

	// protobuf-es's own names, which the page's declaration has to agree with.
	b, err := os.ReadFile(filepath.Join(l.Root, "ts", "gen", "app", "spoke_pb.ts"))
	x.NoError(err)
	for _, v := range []string{"constructor$: Uint8Array", "valueOf$: string", "toString$?: Tenant | undefined"} {
		x.Contains(string(b), v, "protobuf-es names the property otherwise than this test expects")
	}

	// The ORM's half of the declaration, and payday's on top of it.
	decl := func(name string) string {
		b, err := os.ReadFile(filepath.Join(l.Root, "ts", "gen", name))
		x.NoError(err)
		_, v, ok := strings.Cut(string(b), "export const Spoke = {")
		x.True(ok, "%s declares no Spoke", name)
		v, _, ok = strings.Cut(v, "} as const")
		x.True(ok)

		return v
	}

	orm := decl("entities.g.ts")
	x.Contains(orm, `{ field: 'toString$', to: 'app.Tenant' }`)
	x.Contains(orm, `ids: ['id', 'constructor$']`)
	x.Contains(orm, `version: 'dateUpdated'`)
	x.Contains(orm, `key: 'id'`)

	pd := decl("entities.ts")
	x.Contains(pd, `...orm.Spoke,`)
	x.Contains(pd, `domain: 144,`)
	x.Contains(pd, `secrets: ['valueOf$']`)
	x.NotContains(pd, "alias")

	// And what the ORM's half imports of the contract is the file as it is
	// named here, without the `.g`.
	b, err = os.ReadFile(filepath.Join(l.Root, "ts", "gen", "entities.g.ts"))
	x.NoError(err)
	x.Contains(string(b), `from './app/spoke_svc_pb.js'`)
	x.NotContains(string(b), "_svc.g_pb")
	_, err = os.Stat(filepath.Join(l.Root, "ts", "gen", "app", "spoke_svc_pb.ts"))
	x.NoError(err)
}
