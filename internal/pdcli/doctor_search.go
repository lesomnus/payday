package pdcli

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
)

// doctorSearchQueue says when an app that declares a search queue (payday#379)
// does not build its search with `pd.NewSearcher`, or builds it and never
// places its recorder or its loops.
//
// Everything a queue needs is made by `pd.NewSearcher` from the deployment's
// `search` block, so none of it can be built without its parts or from two
// engines. What is left to the app is where each goes, and two of those are
// quiet when they are missing. With no recorder among the servers' recorders,
// no write they make is queued: the engine's index keeps what it had, a
// search finds rows by what they used to hold, and nothing fails --
// `pd.Record` goes on writing its lines, so the queue is not even empty. With
// no loops in the spin list, a deployment with an engine has every write
// queued and none taken, and one with none leaves nothing on the queue to say
// so, so that an index an engine made before keeps, once one is named again,
// a person erased meanwhile.
//
// Read off the app's own Go, not its tests and not what is generated: a call
// of `NewSearcher`, of a `Recorder()` with no arguments, and of a `Loops`
// with one, on any value. What it cannot see, since it reads syntax and runs
// nothing: whether the recorder is in the stack the servers are built with,
// whether the loops reach the `spin.Run` that runs them, and whether the
// interceptor (`Unary`) and the search (`Search`) are placed -- a deployment
// whose engine is not asked searches every type by its List, slowly, and one
// whose writes are not indexed before a call answers finds them a second
// later; neither is quiet for long.
func doctorSearchQueue(l Layout) []Finding {
	if l.SearchQueue == nil {
		return nil
	}

	built, recorded, looped := false, false, false
	_ = filepath.WalkDir(l.Work, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", "testdata", "vendor", ".git", "ent":
				return fs.SkipDir
			}

			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") || strings.HasSuffix(p, ".g.go") {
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
			sel, ok := c.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			switch {
			case sel.Sel.Name == "NewSearcher":
				built = true
			case sel.Sel.Name == "Recorder" && len(c.Args) == 0:
				recorded = true
			case sel.Sel.Name == "Loops" && len(c.Args) == 1:
				looped = true
			}

			return true
		})

		return nil
	})

	at := l.SearchQueue.At
	if !built {
		return []Finding{{
			What: at + " declares a search queue, and the app builds no pd.NewSearcher: what queues a write, the loop " +
				"that keeps the engine's index and what a search asks are each made from the engine the deployment " +
				"names, and built apart they come to disagree",
			Fix: searcherFix,
		}}
	}

	var vs []Finding
	if !recorded {
		vs = append(vs, Finding{
			What: at + " declares a search queue, and the searcher's Recorder() is among no recorders, so no write " +
				"the servers make is queued: a deployment's engine keeps every document as it was, and a search " +
				"finds rows by what they used to hold",
			Fix: "rec := bare.Recorders{pd.Recorder(content), searcher.Recorder(), ...}",
		})
	}
	if !looped {
		vs = append(vs, Finding{
			What: at + " declares a search queue, and the searcher's Loops are in no spin list: with an engine every " +
				"write is queued and none taken, and with none nothing says so on the queue, so an index made " +
				"before keeps what was erased meanwhile",
			Fix: "s.Spin = append(s.Spin, searcher.Loops(lease)...)",
		})
	}

	return vs
}

// searcherFix is the wiring docs/guide/search.md gives an app that keeps a
// queue.
const searcherFix = `searcher, err := pd.NewSearcher(ctx, c.Search, client, &content) // after c.Audit.Contents()
rec := bare.Recorders{pd.Recorder(content), searcher.Recorder(), ...}
s.Spin = append(s.Spin, searcher.Loops(lease)...)   // lease: the deployment's, or nil
WithUnary(searcher.Unary()...)                      // in the chain, inside the gate and the watch
searched, err := searcher.Search(ctx, s.Walled, guard)
pd.Resources(s.Watch, walled.ResourceProjector(guard), resource.WithGuard(guard), searched)

docs/guide/search.md, "Wiring it", says what each is for.`
