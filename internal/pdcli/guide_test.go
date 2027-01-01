package pdcli

import (
	"os"
	"path/filepath"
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

// TestTheDocumentationIndexNamesEveryDocument holds docs/readme.md, the one full
// index, to the files there are: a document left out of it is found by nobody who
// starts there.
//
// The link is to the whole document. One to a section of it, as another
// document's row may have, is not its row.
func TestTheDocumentationIndexNamesEveryDocument(t *testing.T) {
	const docs = "../../docs"
	b, err := os.ReadFile(filepath.Join(docs, "readme.md"))
	if err != nil {
		t.Fatal(err)
	}

	for _, dir := range []string{"", "guide/"} {
		files, err := filepath.Glob(filepath.Join(docs, dir, "*.md"))
		if err != nil {
			t.Fatal(err)
		}
		if len(files) < 2 {
			t.Fatalf("docs/%s has no documents, so this asserted nothing", dir)
		}
		for _, f := range files {
			name := dir + filepath.Base(f)
			if name == "readme.md" {
				continue
			}
			if !strings.Contains(string(b), "]("+name+")") {
				t.Errorf("docs/%s is not linked from docs/readme.md: give it a row there", name)
			}
		}
	}
}
