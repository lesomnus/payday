package pdcli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestTheQueueGuideIsWhatIsWritten: the lines docs/guide/search.md § 12 gives
// for wiring a queue's search -- the searcher on `Server`, made before the
// recorders, its loops, its interceptor and its search -- are the test app's,
// which every queue and index test runs, so what a reader copies is what is
// tried; and so is the configuration's block § 13 gives, and the chain § 14
// shows the interceptor in.
func TestTheQueueGuideIsWhatIsWritten(t *testing.T) {
	x := require.New(t)

	guide, err := os.ReadFile(filepath.Join("..", "..", "docs", "guide", "search.md"))
	x.NoError(err)
	goBlocks := func(heading string) []string {
		_, section, ok := strings.Cut(string(guide), heading)
		x.True(ok, "the guide has no %q", heading)
		if strings.HasPrefix(heading, "\n### ") {
			section, _, _ = strings.Cut(section, "\n### ")
		} else {
			section, _, _ = strings.Cut(section, "\n## ")
		}
		blocks := []string{}
		for _, b := range strings.Split(section, "\n```")[1:] {
			lang, body, ok := strings.Cut(b, "\n")
			if ok && lang == "go" {
				blocks = append(blocks, statements(body))
			}
		}
		return blocks
	}

	b, err := os.ReadFile(filepath.Join("..", "apptest", "cmd", "serve.go"))
	x.NoError(err)
	serve := statements(string(b))
	c, err := os.ReadFile(filepath.Join("..", "apptest", "cmd", "config.go"))
	x.NoError(err)
	config := statements(string(c))

	blocks := goBlocks("\n### In `serve.go`\n")
	x.Len(blocks, 6, "Go blocks in the section")
	x.Contains(config, blocks[0], "the configuration's block")
	for i, what := range []string{"the searcher on Server", "made before the recorders", "its loops", "its interceptor", "its search"} {
		x.Contains(serve, blocks[i+1], what)
	}
	x.Contains(serve, "Searcher: searcher}", "and where Build makes the Server")

	blocks = goBlocks("\n## 13. The engine, and the index it keeps\n")
	x.Len(blocks, 4, "Go blocks in the section")
	x.Contains(config, blocks[1], "the configuration's block")

	// And § 14's chain, which is a text block: the interceptor's place.
	_, section, ok := strings.Cut(string(guide), "\n## 14. Saved, then searched; and the index made again\n")
	x.True(ok, "the guide has no section on what a call wrote")
	x.Contains(section, "WithUnary(s.Searcher.Unary()...).")
	x.Contains(serve, "WithUnary(s.Searcher.Unary()...).", "and its place in the chain")
}
