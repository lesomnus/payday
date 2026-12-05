package pdcli

import (
	"fmt"
)

// searchPkg is the index loop's runtime.
const searchPkg = "github.com/lesomnus/payday/search"

// doctorSearchIndex says when an app that keeps a search queue builds nothing
// that takes it, and when the loop that does is built without its parts or
// never runs (payday#379).
//
// Each is quiet in the direction that costs. With no `search.Indexer`, a
// deployment that names an engine has every write queued and none taken: the
// queue grows by a line a write, the engine's index stays as it was, and a
// search finds rows by what they used to hold. One built and never handed to
// a spin list is the same, and one with no queue, rows or engine ends the
// process as it starts -- loud, but found only by running it.
//
// Read off the app's own Go, as the meters' are ([doctorMeters]): a
// `search.Indexer` literal, with its `Queue`, `Rows` and `Engine`, and that
// literal -- or what it was put in, or the function that builds it -- handed
// to an `append` or in a slice. What it cannot see is whether the literal is
// built in every deployment that names an engine, or whether the engine it is
// given is the one the queue's switch and `pd.Search` were.
//
// Two more, quiet as well. An indexer with no `Shape` never makes the index
// again by itself: a deployment that has just named an engine has no index, and
// every search is Unavailable until an operator asks for one. And an app that
// builds an indexer and no `search.Fresh` has a person who saves a row and
// searches for it at once not find it for up to a second. Whether the Fresh it
// builds is put in the chain the app serves, the syntax does not say.
func doctorSearchIndex(l Layout) []Finding {
	if l.SearchQueue == nil {
		return nil
	}
	w := readWiring(l, searchPkg, "Indexer", "", "Queue", "Rows", "Engine", "Shape")

	var vs []Finding
	if len(w.loops) == 0 {
		vs = append(vs, Finding{
			What: l.SearchQueue.At + " declares a search queue, and no search.Indexer is built to take it: a " +
				"deployment that names an engine has every write queued and none taken, and its index stays as it was",
			Fix: `if engine != nil {
	s.Index = &search.Indexer{
		Queue:  pd.SearchQueue(client),
		Rows:   pd.SearchRows(client),
		Engine: engine,
		Shape:  search.ShapeOf(pd.SearchNames),
		Log:    log.From(ctx),
	}
	s.Spin = append(s.Spin, s.Index)
	s.Fresh = &search.Fresh{Indexer: *s.Index}
}

docs/guide/search.md, sections 13 and 14, have the rest.`,
		})
	}

	for _, r := range w.loops {
		for _, v := range []struct{ field, fix string }{
			{"Queue", "Queue: pd.SearchQueue(client),"},
			{"Rows", "Rows: pd.SearchRows(client),"},
			{"Engine", "Engine: engine, // what config.SearchConfig.Build answered"},
		} {
			if !w.says(r, v.field) {
				vs = append(vs, Finding{
					What: fmt.Sprintf("%s builds a search.Indexer with no %s, and an indexer with none gives up "+
						"as it starts, which ends the process", r.at, v.field),
					Fix: v.fix,
				})
			}
		}
		if !w.says(r, "Shape") {
			vs = append(vs, Finding{
				What: fmt.Sprintf("%s builds a search.Indexer with no Shape, so it never makes the engine's index "+
					"by itself: a deployment that has just named an engine has none, and every search is "+
					"Unavailable until an operator makes one", r.at),
				Fix: "Shape: search.ShapeOf(pd.SearchNames),",
			})
		}

		if w.spins(r) {
			continue
		}
		vs = append(vs, Finding{
			What: fmt.Sprintf("%s builds a search.Indexer that is never handed to spin.Run, so the queue is "+
				"taken by nothing: it grows by a line a write, and the engine's index stays as it was", r.at),
			Fix: fmt.Sprintf("s.Spin = append(s.Spin, %s)", r.shownAs("s.Index")),
		})
	}

	if len(w.loops) > 0 && len(readWiring(l, searchPkg, "Fresh", "").loops) == 0 {
		vs = append(vs, Finding{
			What: w.loops[0].at + " builds a search.Indexer and the app builds no search.Fresh, so what a call " +
				"wrote is found by a search only once the loop has taken its line: a person who saves a row " +
				"and searches for it at once does not find it",
			Fix: `s.Fresh = &search.Fresh{Indexer: *s.Index}

and in the chain the server is built with, inside the watch's interceptor:

	WithUnary(s.Fresh.Unary())`,
		})
	}

	return vs
}
