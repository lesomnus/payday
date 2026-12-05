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
func doctorSearchIndex(l Layout) []Finding {
	if l.SearchQueue == nil {
		return nil
	}
	w := readWiring(l, searchPkg, "Indexer", "", "Queue", "Rows", "Engine")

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
		Log:    log.From(ctx),
	}
	s.Spin = append(s.Spin, s.Index)
}

docs/guide/search.md, section 13, has the rest.`,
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

		if w.spins(r) {
			continue
		}
		vs = append(vs, Finding{
			What: fmt.Sprintf("%s builds a search.Indexer that is never handed to spin.Run, so the queue is "+
				"taken by nothing: it grows by a line a write, and the engine's index stays as it was", r.at),
			Fix: fmt.Sprintf("s.Spin = append(s.Spin, %s)", r.shownAs("s.Index")),
		})
	}

	return vs
}
