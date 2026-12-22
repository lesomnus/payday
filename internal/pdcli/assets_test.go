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

// TestASchemaWithNoFileErasesWhatItIsTold: the reference app with its files
// taken out of the schema, generated again, and its files erased (payday#416).
// A schema with no column that is a file has `pd.AssetErase` all the same,
// so one wiring serves both, and with no row to refer to a file it keeps
// none of what it is told to erase.
func TestASchemaWithNoFileErasesWhatItIsTold(t *testing.T) {
	x := require.New(t)
	l := genApp(t)

	// A field that is a file, a list or a map of them, the file inside
	// `Picture`, and `Robot.picture` that holds it (payday#510); and
	// `Robot.portrait`, payday's own `EditableImage` (payday#499).
	field := regexp.MustCompile(`\n[ \t]*(repeated |map<\w+, )?payday\.Asset>? \w+ = \d+( \[[^\]]*\])?;|\n[ \t]*Picture picture = \d+ \[[^\]]*\];|\n[ \t]*payday\.EditableImage \w+ = \d+ \[[^\]]*\];`)
	for _, f := range []string{
		filepath.Join("proto", "app", "robot.proto"),
		filepath.Join("proto", "ext", "payday", "holder.ext.proto"),
		filepath.Join("proto", "ext", "payday", "tenant.ext.proto"),
	} {
		at := filepath.Join(l.Root, f)
		b, err := os.ReadFile(at)
		x.NoError(err)
		v := field.ReplaceAll(b, nil)
		v = regexp.MustCompile(`(?m)^import "payday/(asset|image)\.proto";\n`).ReplaceAll(v, nil)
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

	command := exec.CommandContext(ctx, "go", "test", "./server/pd", "-run", "^TestASchemaWithNoFileErasesWhatItIsTold$", "-count=1")
	command.Dir = l.Root
	command.WaitDelay = 2 * time.Second
	out, err := command.CombinedOutput()
	x.NoError(err, "%s", out)
}

const noFileRuntimeTest = `package pd_test

import (
	"strings"
	"testing"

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

func TestASchemaWithNoFileErasesWhatItIsTold(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	driver, dsn := pdtest.DB(t)
	stores := flob.NewMemStores()
	server, err := cmd.Build(ctx, cmd.Config{Db: config.DbConfig{Driver: driver, Dsn: dsn}, Watch: config.WatchConfig{Broker: config.BrokerMemory}, AssetStores: stores})
	x.NoError(err)
	defer server.Close()
	x.NoError(cli.Migrate(ctx, server))

	store, err := asset.New(stores, asset.Options{})
	x.NoError(err)
	tenant := pdid.New(pd.TenantDomain)
	up, _, err := store.Upload(ctx, tenant, strings.NewReader("claimed by an RPC of the app's own"))
	x.NoError(err)
	d := up.GetRef().GetDigest()

	erased, kept, err := pd.AssetErase(ctx, server.Ent, store, tenant, []string{d})
	x.NoError(err)
	x.Equal([]string{d}, erased)
	x.Empty(kept)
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
