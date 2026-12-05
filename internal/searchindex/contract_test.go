package searchindex_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/lesomnus/payday/internal/searchcontract"
	"github.com/lesomnus/payday/pdtest"
)

// TestTheFakeKeepsTheContract: pdtest's engine through the tests an adapter is
// put through (`search/searchopensearch` puts OpenSearch through the same).
// The fake is what payday's own tests believe an engine does; where it and an
// adapter part, one of them is wrong, and this is where the fake's half is.
func TestTheFakeKeepsTheContract(t *testing.T) {
	searchcontract.Run(t, searchcontract.Subject{
		New: func(t *testing.T, name string) searchcontract.Engine {
			// One engine per deployment in a test: two processes of one
			// deployment share its index, as they would share a cluster's.
			if engines[t] == nil {
				engines[t] = map[string]*pdtest.SearchEngine{}
				t.Cleanup(func() { delete(engines, t) })
			}
			e, ok := engines[t][name]
			if !ok {
				e = pdtest.NewSearchEngine(t)
				engines[t][name] = e
			}
			return e
		},
		// Before is called by Write and RemoveTenant once they have chosen
		// their indexes, and by Begin and a Fill's calls before they read
		// any; the context's error after it is what an engine that heeds
		// its context answers, as the fake with no delay does not.
		Hold: func(t *testing.T, e searchcontract.Engine, held func()) {
			var fired atomic.Bool
			hook := func(ctx context.Context) error {
				if !fired.CompareAndSwap(false, true) {
					return nil
				}
				held()
				return ctx.Err()
			}
			f := e.(*pdtest.SearchEngine)
			f.OnWrite().Before(hook)
			f.OnFill().Before(hook)
		},
	})
}

// engines is each running test's engines, by deployment. The tests are not
// parallel.
var engines = map[*testing.T]map[string]*pdtest.SearchEngine{}
