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
// so what a reader copies is what is tried.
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
	x.Len(blocks, 1, "Go blocks in the section")

	b, err := os.ReadFile(filepath.Join("..", "apptest", "cmd", "serve.go"))
	x.NoError(err)
	x.Contains(statements(string(b)), blocks[0])
}
