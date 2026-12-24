package pdcli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdcli"
)

// TestALimitThatDoesNotCountStreamsIsTold: with the file that has the unary
// half, and what to write; and not an app that has both, or neither.
func TestALimitThatDoesNotCountStreamsIsTold(t *testing.T) {
	const told = "`server.limit` does not count the streams"
	uses := func(name string, calls ...string) string {
		return "package cmd\n\nimport " + name + "\"github.com/lesomnus/payday/grpcx\"\n\nvar _ = []any{" + strings.Join(calls, ", ") + "}\n"
	}

	for _, tc := range []struct {
		name  string
		files map[string]string
		told  bool
	}{
		{"the unary half alone", map[string]string{"cmd/serve.go": uses("", "grpcx.LimitUnary(l, by, cost)")}, true},
		{"the stream half in a test alone", map[string]string{"cmd/serve.go": uses("", "grpcx.LimitUnary(l, by, cost)"), "cmd/serve_test.go": uses("", "grpcx.LimitStream(l, by)")}, true},

		{"both halves", map[string]string{"cmd/serve.go": uses("", "grpcx.LimitUnary(l, by, cost)", "grpcx.LimitStream(l, by)")}, false},
		{"both halves, under another name", map[string]string{"cmd/serve.go": uses("gx ", "gx.LimitUnary(l, by, cost)", "gx.LimitStream(l, by)")}, false},
		{"both at once", map[string]string{"cmd/serve.go": uses("", "grpcx.Limit(l, by, cost)")}, false},
		{"no limit", map[string]string{"cmd/serve.go": uses("", "grpcx.Serving(ctx)")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)

			root := app(t, "github.com/acme/thing")
			writeTree(t, root, tc.files)
			said := found(t, must(pdcli.Discover(root)))
			if !tc.told {
				x.NotContains(said, told)
				return
			}
			x.Contains(said, told)
			x.Contains(said, "cmd/serve.go ")
			x.Contains(said, "WithStream(grpcx.LimitStream(limiter, gate.ByTenant()))", "the fix is what to type")
		})
	}
}

// TestWhatPdNewWritesLimitsStreams, by the count its calls are in: a second
// `Limiter()` would be a second budget.
func TestWhatPdNewWritesLimitsStreams(t *testing.T) {
	x := require.New(t)

	dir := filepath.Join(t.TempDir(), "app")
	x.NoError((pdcli.New{Dir: dir, Module: "github.com/acme/thing"}).Write())
	b, err := os.ReadFile(filepath.Join(dir, "cmd", "serve.go"))
	x.NoError(err)
	s := string(b)

	x.Equal(1, strings.Count(s, ".Limiter()"))
	x.Contains(s, "WithUnary(grpcx.LimitUnary(limiter, gate.ByTenant(), pd.Cost))")
	x.Contains(s, "WithStream(grpcx.LimitStream(limiter, gate.ByTenant()))")
	x.NotContains(found(t, must(pdcli.Discover(dir))), "LimitStream")
}
