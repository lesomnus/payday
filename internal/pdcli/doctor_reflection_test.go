package pdcli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdcli"
)

// TestAKeyForReflectionNothingRegistersIsTold: with the file that turns it on,
// and what to write; and not an app that registers it, or that leaves it off.
func TestAKeyForReflectionNothingRegistersIsTold(t *testing.T) {
	const (
		told = "nothing in this app registers the reflection service"
		on   = "server:\n  allow_reflection: true\n"
		off  = "server:\n  allow_reflection: false\n"
	)
	registers := func(name, call string) string {
		return "package cmd\n\nimport " + name + "\"google.golang.org/grpc/reflection\"\n\nfunc grpc(g any) { " + call + ".Register(g) }\n"
	}

	for _, tc := range []struct {
		name  string
		files map[string]string
		at    string
	}{
		{"on, and registered nowhere", map[string]string{"thing.yaml": on}, "is on in thing.yaml "},
		{"on in a deployment's file", map[string]string{"deploy/prod.yml": on}, "is on in deploy/prod.yml "},
		{"on, and registered by a test alone", map[string]string{"thing.yaml": on, "cmd/serve_test.go": registers("", "reflection")}, "is on in thing.yaml "},

		{"on, and registered", map[string]string{"thing.yaml": on, "cmd/serve.go": registers("", "reflection")}, ""},
		{"on, and registered under another name", map[string]string{"thing.yaml": on, "cmd/serve.go": registers("rpc ", "rpc")}, ""},
		{"off", map[string]string{"thing.yaml": off}, ""},
		{"not said", map[string]string{"thing.yaml": "server:\n  addr: :1\n"}, ""},
		{"somebody else's key", map[string]string{"other.yaml": "allow_reflection: true\n"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)

			root := app(t, "github.com/acme/thing")
			writeTree(t, root, tc.files)
			said := found(t, must(pdcli.Discover(root)))
			if tc.at == "" {
				x.NotContains(said, told)
				return
			}
			x.Contains(said, tc.at)
			x.Contains(said, told)
			x.Contains(said, "reflection.Register(g)", "the fix is what to type")
		})
	}
}

// TestWhatPdNewWritesServesReflectionWhenAsked: turning the key on in the file
// it writes is all there is to do.
func TestWhatPdNewWritesServesReflectionWhenAsked(t *testing.T) {
	x := require.New(t)

	dir := filepath.Join(t.TempDir(), "app")
	x.NoError((pdcli.New{Dir: dir, Module: "github.com/acme/thing"}).Write())
	p := filepath.Join(dir, "thing.yaml")
	b, err := os.ReadFile(p)
	x.NoError(err)
	s := strings.Replace(string(b), "\nserver:\n", "\nserver:\n  allow_reflection: true\n", 1)
	x.NotEqual(string(b), s)
	x.NoError(os.WriteFile(p, []byte(s), 0o644))

	x.NotContains(found(t, must(pdcli.Discover(dir))), "allow_reflection")
}
