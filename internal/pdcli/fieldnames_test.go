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

// spoolOfKeywords is an entity of the test app whose fields and edges are
// named as Go names its own things -- keywords, what Go predeclares, and the
// locals and parameters of the code `pd gen` writes -- in every place a
// field's name reaches: a field, a unique field, a part of a unique and of a
// plain index, an edge, an edge in a unique index, and named in `list:`,
// `columns:` and an order. Cog is what its edges name, by a unique code, so a
// request may name one by it and a Guard resolves the name.
const spoolOfKeywords = `edition = "2023";

package app;

import "app/payday/tenant.proto";
import "google/protobuf/timestamp.proto";
import "orm.proto";
import "payday.proto";

option features.field_presence = IMPLICIT;
option go_package = "github.com/lesomnus/payday/internal/apptest";

message Cog {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string code = 16 [(orm.field) = {unique: true}];
  google.protobuf.Timestamp date_created = 15 [(orm.field) = {immutable: true, default: ""}];

  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 145, erase: {hard: {}}};
}

message Spool {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string type = 16;
  string range = 17;
  string x = 18;
  Cog default = 19 [(orm.edge) = {nullable: true}];
  string ctx = 20;
  string err = 21;
  string len = 22;
  string nil = 23 [(orm.field) = {unique: true}];
  Cog func = 24 [(orm.edge) = {nullable: true}];
  string iota = 25;
  string req = 26;
  string pd = 27;
  google.protobuf.Timestamp date_updated = 13 [(orm.field) = {version: {}}];
  google.protobuf.Timestamp date_erased = 14 [(orm.field) = {erased: {}}];
  google.protobuf.Timestamp date_created = 15 [(orm.field) = {immutable: true, default: ""}];

  option (orm.message) = {
    rpc: {add: {}, get: {}, patch: {}, erase: {}}
    indexes: [
      {name: "page", refs: [{name: "tenant", number: 2}, {name: "date_created", number: 15}, {name: "id", number: 1}]},
      {name: "reel", refs: [{name: "type", number: 16}, {name: "range", number: 17}, {name: "x", number: 18}, {name: "default", number: 19}], unique: true},
      {name: "heap", refs: [{name: "tenant", number: 2}, {name: "ctx", number: 20}, {name: "err", number: 21}, {name: "id", number: 1}]}
    ]
  };
  option (payday.entity) = {
    domain: 146
    list: {
      order: [{field: {name: "date_created"}}, {field: {name: "id"}}]
      orders: [{name: "ctx", order: [{field: {name: "ctx"}}, {field: {name: "err"}}, {field: {name: "id"}}]}]
      with: [{name: "tenant"}, {name: "default"}, {name: "func"}]
      by: [{name: "ref"}, {name: "tenant"}, {name: "type"}, {name: "len"}, {name: "iota"}, {name: "func"}, {name: "req"}]
      size: 50
      max: 100
    }
    watch: {}
    columns: [{field: "type"}, {field: "range"}, {field: "x"}, {field: "pd"}]
  };
}
`

// TestAFieldMayBeNamedAsGoNamesItsOwnThings: [spoolOfKeywords] generates,
// builds, vets, and is written, named, listed and read through the stack an
// app serves -- as it is and with a Guard installed, which resolves the names
// a request carries.
//
// `SpoolByReel` and `SpoolGetByReel` name their parameters after the parts of
// the index, a keyword with `_` after it: `type_`, `range_`, `default_`, and
// `x`, whose local gives way (protoc-gen-orm-go#12). Before, a keyword was not
// Go and the plugin failed (`unparsable Go source: … expected ')', found
// 'type'`), and a part named `x` met the function's own local. payday's own
// code writes a field into Go by its exported name, or by its number and name
// as data, so none of these met a name of payday's; a probe of every keyword,
// every function and constant Go predeclares and every name of the generated
// code's own found that so, in each of these places.
func TestAFieldMayBeNamedAsGoNamesItsOwnThings(t *testing.T) {
	x := require.New(t)

	l := genApp(t)
	x.NoError(os.WriteFile(filepath.Join(l.Root, "proto", "app", "spool.proto"), []byte(spoolOfKeywords), 0o644))
	x.NoError(pdcli.Gen{Layout: l}.Run(t.Context()))
	x.NoError(os.WriteFile(filepath.Join(l.Root, "cmd", "spool_test.go"), []byte(spoolOfKeywordsTest), 0o644))

	run := exec.CommandContext(t.Context(), "go", "test", "./cmd", "-run", "^TestASpoolOfKeywordsIsNamedByThem$", "-count=1", "-v")
	run.Dir = l.Root
	run.WaitDelay = 2 * time.Second
	out, err := run.CombinedOutput()
	x.NoError(err, "%s", out)
	x.Contains(string(out), "--- PASS: TestASpoolOfKeywordsIsNamedByThem", "%s", out)

	vet := exec.CommandContext(t.Context(), "go", "vet", ".", "./server/...", "./internal/ent/...")
	vet.Dir = l.Root
	out, err = vet.CombinedOutput()
	x.NoError(err, "%s", out)
}

// spoolOfKeywordsTest is the test app's own test of [spoolOfKeywords], in its
// `cmd` package.
const spoolOfKeywordsTest = `package cmd_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/relation"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/server/bare"
	"github.com/lesomnus/payday/internal/apptest/server/core"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

func TestASpoolOfKeywordsIsNamedByThem(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	ctx = b.as(ctx)
	tenant := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()
	cog := func(code string) *app.CogRef { return app.CogRef_builder{Code: new(code)}.Build() }

	for _, v := range []string{"a", "b"} {
		_, err := b.Walled.Cog().Add(ctx, app.CogAddRequest_builder{Tenant: tenant, Code: v}.Build())
		x.NoError(err)
	}

	// The two stacks: as it is, and with a Guard, which resolves a Cog named
	// by its code in an Add, a Get and a List's filter before the server
	// behind sees it.
	plain := b.Walled
	d := pdtest.NewEngine(t)
	sink, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()), bare.WithRecorder(pd.Recorder(b.Contents)), bare.WithScope(pd.Wall()))
	x.NoError(err)
	guarded, err := app.Build(sink.WithWatch(b.Watch).WithRelations(relations(t, d, relation.Options{Entities: []string{"app.Spool", "app.Cog"}})),
		core.Build(b.Drv, b.Contents), pd.AuditBuild(), pd.SecretBuild(), pd.GateBuild(pd.GateAssets(b.Assets)))
	x.NoError(err)

	for i, s := range []app.Server{plain, guarded} {
		n := []string{"plain", "guarded"}[i]
		one, err := s.Spool().Add(ctx, app.SpoolAddRequest_builder{
			Tenant: tenant, Type: "t-" + n, Range: "r", X: "x", Default: cog("a"), Func: cog("b"),
			Ctx: "c", Err: "e", Len: "l-" + n, Nil: "n-" + n, Iota: "i", Req: "q", Pd: "p",
		}.Build())
		x.NoError(err, n)
		x.Equal("t-"+n, one.GetType())

		// By the constructors whose parameters were renamed.
		got, err := s.Spool().Get(ctx, app.SpoolGetByReel("t-"+n, "r", "x", cog("a")))
		x.NoError(err, n)
		x.Equal(one.GetId(), got.GetId())
		got, err = s.Spool().Get(ctx, app.SpoolGetByNil("n-"+n))
		x.NoError(err, n)
		x.Equal(one.GetId(), got.GetId())

		res, err := s.Spool().List(ctx, app.SpoolListRequest_builder{
			Filters: []*app.SpoolFilter{app.SpoolFilter_builder{Len: new("l-" + n), Func: cog("b")}.Build()},
			Order:   app.SpoolListOrder_SPOOL_LIST_ORDER_CTX,
		}.Build())
		x.NoError(err, n)
		x.Len(res.GetItems(), 1, n)
		x.Equal(one.GetId(), res.GetItems()[0].GetId())
	}
	x.NotEmpty(d.Take(), "the Guard was asked nothing")
}
`
