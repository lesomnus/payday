package pdcli

import (
	"os"
	"strings"
	"testing"

	"github.com/lesomnus/xli"
)

// TestTheServerGuideNamesEveryCommand holds the table in docs/guide/server.md,
// "The commands", to the tree: a command nobody added a row for is one a person
// finds by reading `pd --help`.
func TestTheServerGuideNamesEveryCommand(t *testing.T) {
	b, err := os.ReadFile("../../docs/guide/server.md")
	if err != nil {
		t.Fatal(err)
	}

	seen := 0

	var walk func(path string, c *xli.Command)
	walk = func(path string, c *xli.Command) {
		if len(c.Commands) == 0 {
			seen++
			if !strings.Contains(string(b), "\n| `"+path+"`") && !strings.Contains(string(b), "\n| `"+path+" ") {
				t.Errorf("%s has no row in docs/guide/server.md", path)
			}
		}
		for _, sub := range c.Commands {
			walk(path+" "+sub.Name, sub)
		}
	}
	walk("pd", NewCmdRoot())

	if seen < 2 {
		t.Fatal("no command was found, so this asserted nothing")
	}
}
