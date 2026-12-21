package pdcli_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdcli"
)

// TestPaydaysBufLockIsTheProtosItsGoModRequires: `pd upgrade --payday` moves an
// app's pins to the commits payday's own buf.lock names, as the ones its
// generators were built against. But the generators are Go, and what they were
// built against is what go.mod requires: the lock is only right where each
// commit it pins carries the files of the Go module that ships them. Nothing
// held the two together, and payday's own schema uses nothing the newer protos
// add, so its generation passed either way while its lock pinned
// `buf.build/orm/orm` a week behind go.mod's `protobuf-orm`. An app upgraded
// onto it had its newer pin moved back, and lost `Index.number` (payday#518).
//
// So each module the lock pins is exported at the pinned commit and its
// `.proto` files compared, byte for byte, with those of the Go module go.mod
// requires. A pin with no row below fails: payday hands it to apps, and
// nothing would hold it.
func TestPaydaysBufLockIsTheProtosItsGoModRequires(t *testing.T) {
	if testing.Short() {
		t.Skip("exports each pinned module from the registry")
	}

	// Each buf module payday pins, and the Go module, and the directory in it,
	// that carries the same files.
	carriers := map[string]struct {
		module string
		dir    string
	}{
		"buf.build/orm/orm":     {"github.com/protobuf-orm/protobuf-orm", "proto"},
		"buf.build/patch/patch": {"github.com/lesomnus/protobuf-patch", "proto"},
	}

	root := filepath.Join("..", "..")
	b, err := os.ReadFile(filepath.Join(root, "buf.lock"))
	require.NoError(t, err)
	var lock struct {
		Deps []struct {
			Name   string `yaml:"name"`
			Commit string `yaml:"commit"`
		} `yaml:"deps"`
	}
	require.NoError(t, yaml.Unmarshal(b, &lock))
	require.NotEmpty(t, lock.Deps, "buf.lock pins nothing")

	buf, err := pdcli.Buf(t.Context())
	require.NoError(t, err)

	for _, dep := range lock.Deps {
		t.Run(dep.Name, func(t *testing.T) {
			x := require.New(t)

			carrier, ok := carriers[dep.Name]
			x.True(ok, "buf.lock pins %s, and `pd upgrade --payday` hands an app that pin as one payday's generators were built against, but nothing holds it to the Go module that carries its protos: give it a row in this test", dep.Name)

			// The version go.mod requires, read off this module alone: go.work
			// would select the highest any module of the workspace asks for, and
			// an app gets payday's go.mod alone.
			var mod struct {
				Version string
				Dir     string
				Error   string
			}
			cmd := exec.CommandContext(t.Context(), "go", "mod", "download", "-json", carrier.module)
			cmd.Dir = root
			cmd.Env = append(os.Environ(), "GOWORK=off")
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			x.NoError(err, "%s", stderr.String())
			x.NoError(json.Unmarshal(out, &mod))
			x.Empty(mod.Error)

			exported := t.TempDir()
			cmd = exec.CommandContext(t.Context(), buf, "export", dep.Name+":"+dep.Commit, "--exclude-imports", "-o", exported)
			cmd.Dir = t.TempDir()
			b, err := cmd.CombinedOutput()
			x.NoError(err, "%s", b)

			pinned := protos(t, exported)
			required := protos(t, filepath.Join(mod.Dir, carrier.dir))
			x.NotEmpty(required, "%s %s has no .proto under %s/", carrier.module, mod.Version, carrier.dir)

			names := []string{}
			for name := range pinned {
				names = append(names, name)
			}
			for name := range required {
				if _, ok := pinned[name]; !ok {
					names = append(names, name)
				}
			}
			slices.Sort(names)
			for _, name := range names {
				a, inPin := pinned[name]
				b, inMod := required[name]
				if inPin && inMod && bytes.Equal(a, b) {
					continue
				}

				at := carrier.module + " " + mod.Version + ", which go.mod requires"
				var what string
				switch {
				case !inPin:
					what = fmt.Sprintf("there is no %s, where %s has %s/%s", name, at, carrier.dir, name)
				case !inMod:
					what = fmt.Sprintf("there is %s, where %s has no %s/%s", name, at, carrier.dir, name)
				default:
					what = fmt.Sprintf("%s is not %s/%s of %s", name, carrier.dir, name, at)
				}
				x.Fail("buf.lock is not the protos go.mod requires",
					"buf.lock pins %s at %s, and at that commit %s. "+
						"`pd upgrade --payday` hands an app this pin as the one payday's generators were built against, so the app's protos would not be theirs. "+
						"Move the lock and go.mod together: `go tool pd buf dep update` moves the lock to the label's newest, and where that is ahead of go.mod, go.mod moves to it too.",
					dep.Name, dep.Commit, what)
			}
		})
	}
}

// protos is every `.proto` under dir, by its path from dir.
func protos(t *testing.T, dir string) map[string][]byte {
	t.Helper()

	v := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".proto") {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		v[filepath.ToSlash(rel)] = b
		return nil
	})
	require.NoError(t, err)

	return v
}
