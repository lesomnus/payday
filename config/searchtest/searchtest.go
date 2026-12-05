// Package searchtest names a search engine a test made in configuration, as a
// deployment names one an adapter registered: `config.SearchConfig` naming
// it, so that a server built from that configuration is given the engine in
// every place the engine reaches.
//
// A package of its own, and not part of `pdtest`, because it imports
// `config`: `pdtest` is imported by the tests of modules that link nothing of
// `config`, and every module that imports it would carry what `config`
// imports.
package searchtest

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/search"
)

// Named is the configuration of a deployment whose search engine is `e`: `e`
// registered with [config.RegisterSearch] under a name of its own, and that
// name.
//
//	e := pdtest.NewSearchEngine(t)
//	s, err := cmd.Build(ctx, cmd.Config{..., Search: searchtest.Named(t, e)})
//
// So a test builds a server with an engine the way a deployment does, and
// every place the engine reaches is reached from the one value; an engine
// handed to a built server would reach what reads it then and not what was
// decided when it was built. The name is registered only in a test binary
// that calls this, and no two calls share one: it is no engine a deployment
// can name.
func Named(tb testing.TB, e search.Engine) config.SearchConfig {
	tb.Helper()
	name := fmt.Sprintf("searchtest-%d", named.Add(1))
	config.RegisterSearch(name, func(context.Context, config.SearchConfig) (search.Engine, error) { return e, nil })
	return config.SearchConfig{Engine: name}
}

var named atomic.Int64
