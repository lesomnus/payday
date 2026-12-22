package pdcli_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdcli"
)

// TestThePaydayStampedIsTheOneThatGenerated: a release's version where the app
// builds with that release, and "(devel)" where a `replace` or a workspace puts
// a checkout in its place. go lists the *required* version for a replaced
// module, so code a checkout generated was stamped as a release's -- and passed
// for it, once the `replace` was gone.
func TestThePaydayStampedIsTheOneThatGenerated(t *testing.T) {
	const (
		payday = "module github.com/lesomnus/payday\n\ngo 1.24\n"
		app    = "module example.com/app\n\ngo 1.24\n\nrequire github.com/lesomnus/payday v0.2.0\n"
	)

	for _, tc := range []struct {
		what string
		mod  string
		work string
		want string
	}{
		{"a release", app, "", "v0.2.0"},
		{"replaced by a checkout", app + "\nreplace github.com/lesomnus/payday => ../payday\n", "", "(devel)"},
		{"replaced at one version", app + "\nreplace github.com/lesomnus/payday v0.2.0 => ../payday\n", "", "(devel)"},
		{"replaced by another release", app + "\nreplace github.com/lesomnus/payday => github.com/lesomnus/payday v0.3.0\n", "", "(devel)"},
		{"a workspace that uses a checkout", app, "go 1.24\n\nuse (\n\t./app\n\t./payday\n)\n", "(devel)"},
		{"a workspace that replaces it", app, "go 1.24\n\nuse ./app\n\nreplace github.com/lesomnus/payday => ./payday\n", "(devel)"},
		{"a workspace that leaves it alone", app, "go 1.24\n\nuse ./app\n", "v0.2.0"},
		{"payday itself", "", "", "(devel)"},
	} {
		t.Run(tc.what, func(t *testing.T) {
			root := t.TempDir()
			write := func(at, body string) {
				p := filepath.Join(root, at)
				require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
				require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
			}

			// Two releases, on a proxy that is a directory.
			for _, v := range []string{"v0.2.0", "v0.3.0"} {
				at := "proxy/github.com/lesomnus/payday/@v/" + v
				write(at+".mod", payday)
				write(at+".info", `{"Version": "`+v+`"}`)
			}
			t.Setenv("GOPROXY", "file://"+filepath.Join(root, "proxy"))
			t.Setenv("GOSUMDB", "off")
			t.Setenv("GOMODCACHE", filepath.Join(root, "cache"))
			t.Setenv("GOTOOLCHAIN", "local")
			// So that go does not want a go.sum beside each.
			t.Setenv("GOFLAGS", "-modcacherw")
			t.Setenv("GOWORK", "")

			write("payday/go.mod", payday)
			at := "payday"
			if tc.mod != "" {
				at = "app"
				write("app/go.mod", tc.mod)
			}
			if tc.work != "" {
				write("go.work", tc.work)
			} else {
				t.Setenv("GOFLAGS", "-modcacherw -mod=mod")
			}

			require.Equal(t, tc.want, pdcli.PaydayVersion(pdcli.Layout{Work: filepath.Join(root, at)}))
		})
	}
}
