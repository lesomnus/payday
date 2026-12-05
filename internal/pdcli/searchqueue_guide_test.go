package pdcli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestTheQueueGuideIsWhatIsWritten: the recorder lines docs/guide/search.md
// § 12 gives for `serve.go` are the test app's, which every queue test runs,
// and so is the line its `serve` command writes for a deployment with no engine,
// so what a reader copies is what is tried; and so are the lines § 13 gives
// for its configuration and its index loop, which every index test runs, and
// the interceptor § 14 gives.
func TestTheQueueGuideIsWhatIsWritten(t *testing.T) {
	x := require.New(t)

	guide, err := os.ReadFile(filepath.Join("..", "..", "docs", "guide", "search.md"))
	x.NoError(err)
	_, section, ok := strings.Cut(string(guide), "\n### In `serve.go`\n")
	x.True(ok, "the guide has no section on the queue's wiring")
	section, _, _ = strings.Cut(section, "\n### ")

	blocks := []string{}
	for _, b := range strings.Split(section, "\n```")[1:] {
		lang, body, ok := strings.Cut(b, "\n")
		if ok && lang == "go" {
			blocks = append(blocks, statements(body))
		}
	}
	x.Len(blocks, 2, "Go blocks in the section")

	b, err := os.ReadFile(filepath.Join("..", "apptest", "cmd", "serve.go"))
	x.NoError(err)
	x.Contains(statements(string(b)), blocks[0])
	serve, err := os.ReadFile(filepath.Join("..", "apptest", "cli", "cli.go"))
	x.NoError(err)
	x.Contains(statements(string(serve)), blocks[1], "the line a deployment with no engine leaves, in `serve`")

	_, section, ok = strings.Cut(string(guide), "\n## 13. The engine, and the index it keeps\n")
	x.True(ok, "the guide has no section on the index")
	section, _, _ = strings.Cut(section, "\n## ")
	blocks = blocks[:0]
	for _, b := range strings.Split(section, "\n```")[1:] {
		lang, body, ok := strings.Cut(b, "\n")
		if ok && lang == "go" {
			blocks = append(blocks, statements(body))
		}
	}
	x.Len(blocks, 4, "Go blocks in the section")

	c, err := os.ReadFile(filepath.Join("..", "apptest", "cmd", "config.go"))
	x.NoError(err)
	x.Contains(statements(string(c)), blocks[1], "the configuration's block")
	x.Contains(statements(string(b)), blocks[2], "the index loop")

	// And § 14's interceptor, as the chain is given it.
	_, section, ok = strings.Cut(string(guide), "\n## 14. Saved, then searched; and the index made again\n")
	x.True(ok, "the guide has no section on what a call wrote")
	section, _, _ = strings.Cut(section, "\n## ")
	blocks = blocks[:0]
	for _, b := range strings.Split(section, "\n```")[1:] {
		lang, body, ok := strings.Cut(b, "\n")
		if ok && lang == "go" {
			blocks = append(blocks, statements(body))
		}
	}
	x.Len(blocks, 1, "Go blocks in the section")
	x.Contains(statements(string(b)), blocks[0], "the interceptor")
	x.Contains(string(b), "WithUnary(fresh...).", "and its place in the chain")
}
