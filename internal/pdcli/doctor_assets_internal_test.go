package pdcli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// What `pd doctor` asks of an app whose schema has files (payday#416): that
// the loop it runs is the one that compares them with the rows.

// filed is what the doctor says of an app of `files` whose schema has the
// columns `cols`.
func filed(t *testing.T, cols []string, files map[string]string) string {
	t.Helper()
	x := require.New(t)

	root := t.TempDir()
	for name, src := range files {
		p := filepath.Join(root, name)
		x.NoError(os.MkdirAll(filepath.Dir(p), 0o755))
		x.NoError(os.WriteFile(p, []byte(src), 0o644))
	}

	l := Layout{Root: root, Work: root, Module: "github.com/acme/thing"}
	said := []string{}
	for _, v := range doctorAssets(l, cols) {
		said = append(said, v.String())
	}

	return strings.Join(said, "\n")
}

const sweepingOld = `package cmd

import (
	"github.com/lesomnus/payday/asset"
)

type Server struct {
	Assets *asset.Store
	Spin   []any
}

func spin(s *Server) {
	s.Spin = append(s.Spin, asset.Sweeping(s.Assets, 0))
}
`

const sweepingNew = `package cmd

import (
	"github.com/lesomnus/payday/asset"

	"github.com/acme/thing/internal/ent"
	"github.com/acme/thing/server/pd"
)

type Server struct {
	Assets *asset.Store
	Spin   []any
}

func spin(s *Server, client *ent.Client) {
	s.Spin = append(s.Spin, pd.AssetSweeping(client, s.Assets, 0))
}
`

func TestDoctorAsksForTheLoopThatComparesTheFiles(t *testing.T) {
	cols := []string{"acme.Report.file"}

	t.Run("the sweep of an earlier payday", func(t *testing.T) {
		x := require.New(t)
		v := filed(t, cols, map[string]string{"cmd/serve.go": sweepingOld})
		x.Contains(v, "acme.Report.file")
		x.Contains(v, "`pd.AssetSweeping` is called nowhere")
		x.Contains(v, "pd.AssetSweeping(client, s.Assets, c.Assets.Every)")
	})
	t.Run("the loop that compares", func(t *testing.T) {
		x := require.New(t)
		x.Empty(filed(t, cols, map[string]string{"cmd/serve.go": sweepingNew}))
	})
	t.Run("called only by a test", func(t *testing.T) {
		x := require.New(t)
		v := filed(t, cols, map[string]string{"cmd/serve.go": sweepingOld, "cmd/serve_test.go": strings.Replace(sweepingNew, "package cmd", "package cmd_test", 1)})
		x.Contains(v, "is called nowhere", "what a test wires is not what the app serves")
	})
	t.Run("no files", func(t *testing.T) {
		x := require.New(t)
		x.Empty(filed(t, nil, map[string]string{"cmd/serve.go": sweepingOld}))
	})
}
