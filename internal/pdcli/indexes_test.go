package pdcli_test

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdcli"
)

// indexed is a file of the test app with one entity, `name`, at `domain`, as
// [namedEntities] writes it, with `fields` declared after its tenant and
// `indexes` before its own "page" index.
func indexed(name string, domain int, fields string, indexes string) string {
	src := namedEntities(domain, name)
	src = strings.Replace(src, "  string name = 5", fields+"  string name = 5", 1)
	src = strings.Replace(src, `indexes: [{name: "page"`, "indexes: [\n      "+indexes+`{name: "page"`, 1)
	return src
}

// TestWhatTheGeneratorsRefuseOfAnIndexIsSaidByPdGen: what a reference cannot
// hold, the graph and the service generator refuse by name, from the first
// day, and `pd gen` is where an app's author reads it. Each was, before them,
// a contract that did not compile, or a reference with a member that named no
// row of what it said.
func TestWhatTheGeneratorsRefuseOfAnIndexIsSaidByPdGen(t *testing.T) {
	for _, tc := range []struct {
		name string
		src  string
		want string
	}{
		{
			// Each unique index's member in the reference takes the number of
			// its first field, so two that begin alike are two members of one
			// number (protobuf-orm#6).
			name: "two unique indexes that begin with the same field",
			src: indexed("Spool", 130, "  string kind = 16;\n  int64 rank = 17;\n  bool on = 18;\n",
				`{name: "spot", refs: [{name: "kind", number: 16}, {name: "rank", number: 17}], unique: true},
      {name: "lit", refs: [{name: "kind", number: 16}, {name: "on", number: 18}], unique: true},
      `),
			want: `app.Spool: the reference would have 2 members of number 16, index "spot" and index "lit": put another field first in one of the indexes, or say its number`,
		},
		{
			// The reference's oneof is `key`, and a member of that name would
			// meet it (protoc-gen-orm-service#10).
			name: "an index named key",
			src: indexed("Spool", 130, "  string kind = 16;\n  int64 rank = 17;\n",
				`{name: "key", refs: [{name: "kind", number: 16}, {name: "rank", number: 17}], unique: true},
      `),
			want: `app.Spool: index "key" is named as the oneof of SpoolRef already is: name the index otherwise`,
		},
		{
			// A unique index is a member of the reference, named after the
			// index (protobuf-orm#6).
			name: "a unique index with no name",
			src: indexed("Spool", 130, "  string kind = 16;\n  int64 rank = 17;\n",
				`{refs: [{name: "kind", number: 16}, {name: "rank", number: 17}], unique: true},
      `),
			want: `app.Spool.{indexes}[0()]: a unique index is a member of the reference, which is named after the index: name it, or hide it`,
		},
		{
			// No generator writes a unique edge as a way to name a row
			// (protoc-gen-orm-service#10).
			name: "a unique edge",
			src: strings.Replace(indexed("Spool", 130, "  Cell cell = 16 [(orm.edge) = {unique: true}];\n", ""),
				`import "app/payday/tenant.proto";`, "import \"app/payday/tenant.proto\";\nimport \"app/robot.proto\";", 1),
			want: `app.Spool.cell: the edge is unique, and this generator does not write an edge as a way to name a row in SpoolRef`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)

			l := genApp(t)

			x.NoError(os.WriteFile(filepath.Join(l.Root, "proto", "app", "spool.proto"), []byte(tc.src), 0o644))
			err := pdcli.Gen{Layout: l}.Run(t.Context())
			x.Error(err)
			x.ErrorContains(err, tc.want)
		})
	}
}

// bobbin is an entity of the test app with three unique indexes, of which
// one names a row: `spot`, visible; `serial`, hidden, which the database
// keeps unique and the reference has no member for; and `kinds`, disabled,
// which is no index at all -- not in the database, not in the reference, and
// not two members of number 16 with `spot`.
//
// And reel, whose one unique index is hidden: its reference names a row by
// its key alone.
const bobbin = `edition = "2023";

package app;

import "app/payday/tenant.proto";
import "google/protobuf/timestamp.proto";
import "orm.proto";
import "payday.proto";

option features.field_presence = IMPLICIT;
option go_package = "github.com/lesomnus/payday/internal/apptest";

message Bobbin {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string kind = 16;
  int64 rank = 17;
  string serial = 18;
  google.protobuf.Timestamp date_updated = 13 [(orm.field) = {version: {}}];
  google.protobuf.Timestamp date_erased = 14 [(orm.field) = {erased: {}}];
  google.protobuf.Timestamp date_created = 15 [(orm.field) = {immutable: true, default: ""}];

  option (orm.message) = {
    rpc: {add: {}, get: {}, patch: {}, erase: {}}
    indexes: [
      {name: "page", refs: [{name: "tenant", number: 2}, {name: "date_created", number: 15}, {name: "id", number: 1}]},
      {name: "spot", refs: [{name: "kind", number: 16}, {name: "rank", number: 17}], unique: true},
      {name: "serial", refs: [{name: "serial", number: 18}], unique: true, hidden: true},
      {name: "kinds", refs: [{name: "kind", number: 16}], unique: true, disabled: true}
    ]
  };
  option (payday.entity) = {
    domain: 140
    list: {
      order: [{field: {name: "date_created"}}, {field: {name: "id"}}]
      with: [{name: "tenant"}]
      by: [{name: "ref"}, {name: "tenant"}, {name: "kind"}, {name: "serial"}]
      size: 50
      max: 100
    }
    watch: {}
  };
}

message Reel {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string serial = 16;
  google.protobuf.Timestamp date_updated = 13 [(orm.field) = {version: {}}];
  google.protobuf.Timestamp date_erased = 14 [(orm.field) = {erased: {}}];
  google.protobuf.Timestamp date_created = 15 [(orm.field) = {immutable: true, default: ""}];

  option (orm.message) = {
    rpc: {add: {}, get: {}, patch: {}, erase: {}}
    indexes: [
      {name: "page", refs: [{name: "tenant", number: 2}, {name: "date_created", number: 15}, {name: "id", number: 1}]},
      {name: "serial", refs: [{name: "tenant", number: 2}, {name: "serial", number: 16}], unique: true, hidden: true}
    ]
  };
  option (payday.entity) = {
    domain: 141
    list: {
      order: [{field: {name: "date_created"}}, {field: {name: "id"}}]
      with: [{name: "tenant"}]
      by: [{name: "ref"}, {name: "tenant"}, {name: "serial"}]
      size: 50
      max: 100
    }
    watch: {}
  };
}
`

// TestAHiddenAndADisabledIndexAreNoMemberOfTheReference: [bobbin] generates,
// builds, and is written, read and listed through the stack an app serves.
// Nothing `pd gen` writes names a row by `serial` or by `kinds`: no member of
// the reference, no message for one, in the Go, the contracts or the page's
// TypeScript. And `serial` is still unique in the database, and `kinds` is
// not there.
//
// The page's half needs protoc-gen-es, which is installed only where
// `npm ci --prefix internal/apptest/ts` has run: it is a subtest that runs
// there and skips, saying so, anywhere else -- CI's `postgres` job among
// them. It is not left unheld by that: CI's `go` job installs the plugin and
// runs `pd gen --check --ts`, which fails loudly if the install is dropped.
func TestAHiddenAndADisabledIndexAreNoMemberOfTheReference(t *testing.T) {
	x := require.New(t)

	l := genApp(t)
	x.NoError(os.WriteFile(filepath.Join(l.Root, "proto", "app", "bobbin.proto"), []byte(bobbin), 0o644))
	x.NoError(pdcli.Gen{Layout: l}.Run(t.Context()))

	x.Positive(namesNoHiddenIndex(t, l.Root, ".go", ".proto"), "no Go or proto file names BobbinRef: the walk reads the wrong tree")

	x.NoError(os.WriteFile(filepath.Join(l.Root, "cmd", "bobbin_test.go"), []byte(bobbinTest), 0o644))
	run := exec.CommandContext(t.Context(), "go", "test", "./cmd", "-run", "^TestABobbinIsWrittenAndRead$", "-count=1", "-v")
	run.Dir = l.Root
	run.WaitDelay = 2 * time.Second
	out, err := run.CombinedOutput()
	x.NoError(err, "%s", out)
	x.Contains(string(out), "--- PASS: TestABobbinIsWrittenAndRead", "%s", out)

	t.Run("the page's TypeScript", func(t *testing.T) {
		x := require.New(t)

		payday, err := filepath.Abs(filepath.Join("..", ".."))
		x.NoError(err)
		modules := filepath.Join(payday, "internal", "apptest", "ts", "node_modules")
		if _, err := os.Stat(filepath.Join(modules, ".bin", "protoc-gen-es")); err != nil {
			t.Skip("the test app's page has no protoc-gen-es installed, so its TypeScript is not generated here: npm ci --prefix internal/apptest/ts")
		}

		x.NoError(os.MkdirAll(filepath.Join(l.Root, "ts"), 0o755))
		x.NoError(os.Symlink(modules, filepath.Join(l.Root, "ts", "node_modules")))
		x.NoError(pdcli.Gen{Layout: l}.Ts(t.Context()))

		x.Positive(namesNoHiddenIndex(t, filepath.Join(l.Root, "ts"), ".ts"), "no TypeScript file names BobbinRef: the walk reads the wrong tree")
	})
}

// namesNoHiddenIndex walks the files under `root` that end in one of `exts`,
// holds each to naming no row by [bobbin]'s `serial` or `kinds` or by reel's
// `serial`, and answers how many name BobbinRef at all.
func namesNoHiddenIndex(t *testing.T, root string, exts ...string) int {
	t.Helper()
	x := require.New(t)

	n := 0
	x.NoError(filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !slices.ContainsFunc(exts, func(ext string) bool { return strings.HasSuffix(p, ext) }) {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if strings.Contains(string(b), "BobbinRef") {
			n++
		}
		for _, v := range []string{"BobbinRefBySerial", "BobbinRefByKinds", "BobbinBySerial", "BobbinByKinds", "BobbinRef_Serial", "BobbinRef_Kinds", "ReelRefBySerial", "ReelBySerial", "ReelRef_Serial"} {
			x.NotContains(string(b), v, "%s names a row by an index that is not a member of the reference", p)
		}
		return nil
	}))
	return n
}

// bobbinTest is the test app's own test of [bobbin], in its `cmd` package.
const bobbinTest = `package cmd_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	app "github.com/lesomnus/payday/internal/apptest"
)

func TestABobbinIsWrittenAndRead(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	ctx = b.as(ctx)
	tenant := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()

	one, err := b.Walled.Bobbin().Add(ctx, app.BobbinAddRequest_builder{
		Tenant: tenant, Kind: "arm", Rank: 1, Serial: "s-1",
	}.Build())
	x.NoError(err)

	// kinds is disabled: two of one kind are two rows.
	two, err := b.Walled.Bobbin().Add(ctx, app.BobbinAddRequest_builder{
		Tenant: tenant, Kind: "arm", Rank: 2, Serial: "s-2",
	}.Build())
	x.NoError(err)

	// serial is hidden, and unique in the database all the same.
	_, err = b.Walled.Bobbin().Add(ctx, app.BobbinAddRequest_builder{
		Tenant: tenant, Kind: "arm", Rank: 3, Serial: "s-1",
	}.Build())
	x.Equal(codes.AlreadyExists, status.Code(err), "%v", err)

	// spot is the one index that names a row.
	got, err := b.Walled.Bobbin().Get(ctx, app.BobbinGetRequest_builder{
		Ref: app.BobbinRef_builder{Spot: app.BobbinRefBySpot_builder{
			Kind: new("arm"), Rank: new(int64(2)),
		}.Build()}.Build(),
	}.Build())
	x.NoError(err)
	x.Equal(two.GetId(), got.GetId())

	res, err := b.Walled.Bobbin().List(ctx, app.BobbinListRequest_builder{
		Filters: []*app.BobbinFilter{app.BobbinFilter_builder{Serial: new("s-1")}.Build()},
	}.Build())
	x.NoError(err)
	x.Len(res.GetItems(), 1)
	x.Equal(one.GetId(), res.GetItems()[0].GetId())

	// And a reel, whose reference is its key alone.
	reel, err := b.Walled.Reel().Add(ctx, app.ReelAddRequest_builder{Tenant: tenant, Serial: "r-1"}.Build())
	x.NoError(err)
	_, err = b.Walled.Reel().Add(ctx, app.ReelAddRequest_builder{Tenant: tenant, Serial: "r-1"}.Build())
	x.Equal(codes.AlreadyExists, status.Code(err), "%v", err)
	gotReel, err := b.Walled.Reel().Get(ctx, reel.Pick())
	x.NoError(err)
	x.Equal(reel.GetId(), gotReel.GetId())
	rs, err := b.Walled.Reel().List(ctx, app.ReelListRequest_builder{
		Filters: []*app.ReelFilter{app.ReelFilter_builder{Serial: new("r-1")}.Build()},
	}.Build())
	x.NoError(err)
	x.Len(rs.GetItems(), 1)
}
`

// spool is an entity of the test app with two unique indexes that hold an
// integer: `spot`, a string and an integer, and `cell`, two integers.
const spool = `edition = "2023";

package app;

import "app/payday/tenant.proto";
import "google/protobuf/timestamp.proto";
import "orm.proto";
import "payday.proto";

option features.field_presence = IMPLICIT;
option go_package = "github.com/lesomnus/payday/internal/apptest";

message Spool {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string kind = 16;
  int64 rank = 17;
  int64 col = 18;
  int64 row = 19;
  google.protobuf.Timestamp date_updated = 13 [(orm.field) = {version: {}}];
  google.protobuf.Timestamp date_erased = 14 [(orm.field) = {erased: {}}];
  google.protobuf.Timestamp date_created = 15 [(orm.field) = {immutable: true, default: ""}];

  option (orm.message) = {
    rpc: {add: {}, get: {}, patch: {}, erase: {}}
    indexes: [
      {name: "page", refs: [{name: "tenant", number: 2}, {name: "date_created", number: 15}, {name: "id", number: 1}]},
      {name: "spot", refs: [{name: "kind", number: 16}, {name: "rank", number: 17}], unique: true},
      {name: "cell", refs: [{name: "col", number: 18}, {name: "row", number: 19}], unique: true}
    ]
  };
  option (payday.entity) = {
    domain: 142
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

// TestAZeroInAnIndexIsAValue: a row of [spool] whose index holds a zero is
// named by that index, from a message that holds the index and no key, and
// read through the stack an app serves (protoc-gen-orm-go#9). payday decides
// nowhere of its own whether a key is set from a message: what it writes and
// what its page reads name a row by its key, so `Ref` is the one place, and
// this holds what reaches an app of it.
func TestAZeroInAnIndexIsAValue(t *testing.T) {
	x := require.New(t)

	l := genApp(t)
	x.NoError(os.WriteFile(filepath.Join(l.Root, "proto", "app", "spool.proto"), []byte(spool), 0o644))
	x.NoError(pdcli.Gen{Layout: l}.Run(t.Context()))
	x.NoError(os.WriteFile(filepath.Join(l.Root, "cmd", "spool_test.go"), []byte(spoolTest), 0o644))

	run := exec.CommandContext(t.Context(), "go", "test", "./cmd", "-run", "^TestASpoolIsNamedByAZero$", "-count=1", "-v")
	run.Dir = l.Root
	run.WaitDelay = 2 * time.Second
	out, err := run.CombinedOutput()
	x.NoError(err, "%s", out)
	x.Contains(string(out), "--- PASS: TestASpoolIsNamedByAZero", "%s", out)
}

// spoolTest is the test app's own test of [spool], in its `cmd` package.
const spoolTest = `package cmd_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	app "github.com/lesomnus/payday/internal/apptest"
)

func TestASpoolIsNamedByAZero(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	ctx = b.as(ctx)
	tenant := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()

	zero, err := b.Walled.Spool().Add(ctx, app.SpoolAddRequest_builder{
		Tenant: tenant, Kind: "arm", Rank: 0, Col: 0, Row: 3,
	}.Build())
	x.NoError(err)
	_, err = b.Walled.Spool().Add(ctx, app.SpoolAddRequest_builder{
		Tenant: tenant, Kind: "arm", Rank: 1, Col: 1, Row: 3,
	}.Build())
	x.NoError(err)

	// A string and an integer: the string says the index is meant, and the
	// integer's zero is the value it holds.
	half := app.Spool_builder{Kind: "arm", Rank: 0}.Build()
	x.Equal(app.SpoolRef_Spot_case, half.Ref().WhichKey())
	got, err := b.Walled.Spool().Get(ctx, half.Pick())
	x.NoError(err)
	x.Equal(zero.GetId(), got.GetId())

	// Two integers: a zero in one of them is a value.
	half = app.Spool_builder{Col: 0, Row: 3}.Build()
	x.Equal(app.SpoolRef_Cell_case, half.Ref().WhichKey())
	got, err = b.Walled.Spool().Get(ctx, half.Pick())
	x.NoError(err)
	x.Equal(zero.GetId(), got.GetId())

	// And zero in both is a message that names nothing.
	x.Nil(app.Spool_builder{}.Build().Ref())
}
`
