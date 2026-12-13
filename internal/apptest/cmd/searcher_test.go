package cmd_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/config/searchtest"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/search"
	"github.com/lesomnus/payday/spin"

	"github.com/lesomnus/payday/internal/apptest/cmd"
)

// TestASearcherMakesEverythingOfOneEngine: what `pd.NewSearcher` makes of the
// deployment's `search` block, as Build wires it. Named, the one engine is
// what the queue's switch, the loop, Fresh and a search are made of, and the
// loop is spun and told the lease it is handed; named none, no write is
// queued, no interceptor is put in the chain, and the loop that says so on
// the queue is spun instead.
func TestASearcherMakesEverythingOfOneEngine(t *testing.T) {
	t.Run("an engine", func(t *testing.T) {
		x := require.New(t)
		e := pdtest.NewSearchEngine(t)
		b, _ := buildFrom(t, cmd.Config{
			Db:     dbOf(t),
			Watch:  config.WatchConfig{Broker: config.BrokerMemory},
			Search: searchtest.Named(t, e),
		})
		x.Same(e, b.Searcher.Engine())
		x.True(b.Contents.Search, "a write is queued")
		x.NotNil(b.Index)
		x.Same(e, b.Index.Engine)
		x.NotEmpty(b.Index.Shape)
		x.NotNil(b.Fresh)
		x.Same(e, b.Fresh.Indexer.Engine)
		x.Len(b.Searcher.Unary(), 1)
		x.Contains(b.Spin, any(b.Index), "the loop is spun")

		lease := spin.Local()
		x.Equal([]any{b.Index}, b.Searcher.Loops(lease))
		x.Equal(search.Lease(lease), b.Index.Lease)

		b.Fresh = nil
		x.Empty(b.Searcher.Unary(), "a test that wants writes found only after a pass")
	})

	t.Run("none", func(t *testing.T) {
		x := require.New(t)
		b, _ := build(t)
		x.Nil(b.Searcher.Engine())
		x.False(b.Contents.Search, "no write is queued")
		x.Nil(b.Index)
		x.Nil(b.Fresh)
		x.Empty(b.Searcher.Unary())
		loops := b.Searcher.Loops(nil)
		x.Len(loops, 1)
		u, ok := loops[0].(search.Unkept)
		x.True(ok, "%T is not the loop saying it runs with no engine", loops[0])
		x.NotNil(u.Queue)
		x.Contains(b.Spin, loops[0])
	})
}
