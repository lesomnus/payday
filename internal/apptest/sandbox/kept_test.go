package sandbox_test

import (
	"io"
	"path/filepath"
	"testing"

	"github.com/lesomnus/flob"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/config/dbsqlite3wasm"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/pdtest"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/cmd"
	"github.com/lesomnus/payday/internal/apptest/sandbox"
)

// kept is what `wasm/main.go` stands up on a directory the page keeps, served
// natively on one of its own: the database a file in it on one connection,
// the files in a directory beside it, and [sandbox.Prepare] -- the page's
// start, the first time or any later one.
//
// The page's files are flob's store in the browser's private file system,
// which no process reaches; flob's store on the disk is the same store over
// another directory, and what is the browser's -- that the page takes the
// directory whole on a reset, and that a new leader opens what the last one
// kept -- is the browser test's.
func kept(t *testing.T, x *require.Assertions, dir string) (*cmd.Server, app.RobotServiceClient) {
	t.Helper()
	ctx := t.Context()

	c := cmd.Config{
		Db: config.DbConfig{
			Driver:       "sqlite3",
			Dsn:          "file:" + filepath.Join(dir, "sandbox.db"),
			MaxOpenConns: 1,
		},
		Watch:       config.WatchConfig{Broker: config.BrokerMemory},
		AssetStores: flob.NewOsStores(filepath.Join(dir, dbsqlite3wasm.SandboxFilesDir)),
	}
	s, err := cmd.Build(ctx, c)
	x.NoError(err)
	t.Cleanup(func() { s.Close() })
	x.NoError(sandbox.Prepare(ctx, s))

	g := grpc.NewServer(sandbox.Chain(s, c).ServerOptions()...)
	x.NoError(sandbox.Register(ctx, g, s, c))

	return s, app.NewRobotServiceClient(pdtest.Serve(t, g))
}

// TestAKeptPageStartsAgainOnWhatItKept: the second server on a kept database
// loads nothing -- the script creates every table, so loading it again is a
// server that does not start -- and serves the rows and the files the first
// wrote.
func TestAKeptPageStartsAgainOnWhatItKept(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	dir := t.TempDir()

	first, robots := kept(t, x, dir)
	tenant, err := first.Ungated.Tenant().Get(ctx, app.TenantGetRequest_builder{
		Ref: app.TenantRef_builder{Alias: proto.String("acme")}.Build(),
	}.Build())
	x.NoError(err)

	content := []byte("how to keep a robot")
	v, err := robots.Add(admin(ctx), app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: tenant.GetId()}.Build(),
		Alias:  "kept",
		Manual: pdpb.Asset_builder{Embedded: content, Name: "manual.txt"}.Build(),
	}.Build())
	x.NoError(err)
	x.True(v.GetManual().HasRef())
	x.NoError(first.Close())

	// The script, once more, on what is there: what a second start would do
	// if it did not ask first.
	again, _ := kept(t, x, t.TempDir())
	x.Error(sandbox.Load(ctx, again.Db), "the script loads into a database that has it")

	second, robots := kept(t, x, dir)
	got, err := robots.Get(admin(ctx), app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: v.GetId()}.Build()}.Build())
	x.NoError(err)
	x.Equal("kept", got.GetAlias())

	// One tenant, as the script made it: nothing was seeded twice.
	n := 0
	x.NoError(second.Db.QueryRowContext(ctx, "SELECT count(*) FROM tenant").Scan(&n))
	x.Equal(1, n)

	id, err := pdid.From(tenant.GetId())
	x.NoError(err)
	r, _, _, err := second.Assets.Open(ctx, id, got.GetManual().GetRef().GetDigest())
	x.NoError(err)
	defer r.Close()
	b, err := io.ReadAll(r)
	x.NoError(err)
	x.Equal(content, b)
}
