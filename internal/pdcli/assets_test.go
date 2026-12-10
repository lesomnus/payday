package pdcli_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdcli"
)

// TestASchemaWithNoFileComparesNothing: the reference app with its files
// taken out of the schema, generated again, and its files' loop run
// (payday#416). A schema with no column that is a file has the loop all the
// same, and the loop sweeps the inboxes and leaves what a tenant holds:
// what an RPC of the app's own claimed is referred to from where generated
// code cannot read. Told what the app refers to, it compares.
func TestASchemaWithNoFileComparesNothing(t *testing.T) {
	x := require.New(t)
	l := genApp(t)

	field := regexp.MustCompile(`\n[ \t]*payday\.Asset \w+ = \d+ \[[^\]]*\];`)
	for _, f := range []string{
		filepath.Join("proto", "app", "robot.proto"),
		filepath.Join("proto", "ext", "payday", "holder.ext.proto"),
		filepath.Join("proto", "ext", "payday", "tenant.ext.proto"),
	} {
		at := filepath.Join(l.Root, f)
		b, err := os.ReadFile(at)
		x.NoError(err)
		v := field.ReplaceAll(b, nil)
		v = regexp.MustCompile(`(?m)^import "payday/asset\.proto";\n`).ReplaceAll(v, nil)
		x.NotEqual(string(b), string(v), "%s held no file to take out", f)
		x.NoError(os.WriteFile(at, v, 0o644))
	}

	// And the app's own route that serves the holder's portrait
	// (`cmd/portrait.go`), which reads the field taken out: a route of the
	// app's, and not anything generated, so it goes as the app's code would.
	x.NoError(os.WriteFile(filepath.Join(l.Root, "cmd", "portrait.go"), []byte(noPortrait), 0o644))
	x.NoError(os.Remove(filepath.Join(l.Root, "cmd", "portrait_test.go")))

	l, err := pdcli.Discover(l.Root)
	x.NoError(err)
	ctx, cancel := context.WithTimeout(t.Context(), 180*time.Second)
	defer cancel()
	x.NoError((pdcli.Gen{Layout: l, Log: os.Stderr}).Run(ctx))
	x.NoError(os.WriteFile(filepath.Join(l.Root, "server", "pd", "assets_none_test.go"), []byte(noFileRuntimeTest), 0o644))

	command := exec.CommandContext(ctx, "go", "test", "./server/pd", "-run", "^TestASchemaWithNoFileComparesNothing$", "-count=1")
	command.Dir = l.Root
	command.WaitDelay = 2 * time.Second
	out, err := command.CombinedOutput()
	x.NoError(err, "%s", out)
}

const noFileRuntimeTest = `package pd_test

import (
	"context"
	"iter"
	"strings"
	"testing"
	"time"

	"github.com/lesomnus/flob"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/asset"
	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdtest"

	"github.com/lesomnus/payday/internal/apptest/cli"
	"github.com/lesomnus/payday/internal/apptest/cmd"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

func TestASchemaWithNoFileComparesNothing(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	driver, dsn := pdtest.DB(t)
	stores := flob.NewMemStores()
	server, err := cmd.Build(ctx, cmd.Config{Db: config.DbConfig{Driver: driver, Dsn: dsn}, Watch: config.WatchConfig{Broker: config.BrokerMemory}, AssetStores: stores})
	x.NoError(err)
	defer server.Close()
	x.NoError(cli.Migrate(ctx, server))

	// A file an RPC of the app's own claimed, long ago by the clock of the
	// store the passes run on.
	store, err := asset.New(stores, asset.Options{Now: func() time.Time { return time.Now().Add(1000 * time.Hour) }})
	x.NoError(err)
	tenant := pdid.New(pd.TenantDomain)
	up, _, err := store.Upload(ctx, tenant, strings.NewReader("claimed by an RPC of the app's own"))
	x.NoError(err)
	_, err = store.Claim(ctx, tenant, up)
	x.NoError(err)
	d := up.GetRef().GetDigest()

	v, err := pd.AssetTidy(ctx, server.Ent, store)
	x.NoError(err)
	x.False(v.Compares, "a schema with no file compared")
	x.Equal(1, v.Swept, "the inbox was not swept")
	r, _, _, err := store.Open(ctx, tenant, d)
	x.NoError(err, "a file of the tenant's was taken by a pass of a schema with no file")
	r.Close()

	none := pd.AssetsReferredBy(func(context.Context) iter.Seq2[asset.Ref, error] {
		return func(func(asset.Ref, error) bool) {}
	})
	v, err = pd.AssetTidy(ctx, server.Ent, store, none)
	x.NoError(err)
	x.True(v.Compares)
	x.Equal(1, v.Moved)
	_, _, _, err = store.Open(ctx, tenant, d)
	x.Equal(codes.NotFound, status.Code(err))
}
`

const noPortrait = `package cmd

import (
	"context"
	"net/http"
)

func (s *Server) portrait(context.Context) http.Handler { return http.NotFoundHandler() }
`
