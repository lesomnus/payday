package pdcli

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
)

// doctorSearchQueue says when the app declares a search queue and none of its
// own Go calls `pd.SearchRecorder` (payday#379), in the way [doctorAccess]
// finds a missing `AccessRecorder`.
//
// It is quiet in the direction that costs. With no recorder in the servers'
// stack, every write they make is one nothing queues: the engine's index keeps
// what it had, a search answers rows by what they used to hold, and nothing
// fails -- `pd.Record` and the whole-tenant lines go on writing theirs, so the
// queue is not even empty, and looks kept.
//
// Found by a call to `SearchRecorder` on any package, outside the app's tests:
// what a test wires is not what the app serves. What it cannot see, since it
// reads syntax and runs nothing: whether the call's recorder is in the stack
// the servers are built with rather than beside it, whether every server the
// app builds is given that stack, and whether a deployment with an engine
// says so in the `audit.Contents` the recorder is handed -- a recorder told
// there is no engine writes nothing, which is right until there is one.
func doctorSearchQueue(l Layout) []Finding {
	if l.SearchQueue == nil {
		return nil
	}

	called := false
	_ = filepath.WalkDir(l.Work, func(p string, d fs.DirEntry, err error) error {
		if err != nil || called {
			return nil
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", "testdata", "vendor", ".git", "ent":
				return fs.SkipDir
			}

			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}

		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil
		}

		ast.Inspect(f, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			// Called, and not only named: a recorder that is never made is not
			// in any stack.
			if sel, ok := c.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "SearchRecorder" {
				called = true
			}

			return !called
		})

		return nil
	})
	if called {
		return nil
	}

	return []Finding{{
		What: l.SearchQueue.At + " declares a search queue, and no `pd.SearchRecorder` is among the servers' recorders, " +
			"so no write the servers make is queued: a deployment's engine keeps every document as it was, and a " +
			"search finds rows by what they used to hold",
		Fix: `// The trail's content, told whether this deployment keeps an engine's index.
content.Search = engine != nil

rec := bare.Recorders{pd.Recorder(content), ..., pd.SearchRecorder(content)}

docs/guide/search.md, "The queue", says what it is for.`,
	}}
}
