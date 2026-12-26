package config

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/goccy/go-yaml"

	"github.com/lesomnus/payday/search"
)

// SearchConfig is which search engine keeps this deployment's index
// (payday#379), and what its adapter is told.
//
//	search:
//	  engine: opensearch          # a name an imported adapter registered
//	  options:                    # the adapter's own; see its package
//	    addrs: [https://search-0:9200]
//	    username: app
//	    password: ${env:SEARCH_PASSWORD}
//	    index: app
//
// # Nothing named is no engine
//
// Unlike a broker or a lease, saying nothing is an answer, and the right one
// for most deployments: `ResourceService.Search` reads each type's List and
// matches what it answers, no search queue is written, and no index is kept.
// It goes wrong loudly rather than quietly -- a deployment with many rows
// searches slowly, where one that forgot its broker loses events -- so it is
// not one of the few things a deployment has to write out.
//
// # What an adapter is told
//
// Where its engine is, who it is there, the certificate authority it is
// verified by, the prefix of its indexes' names: an adapter's, each, since no
// two engines name them alike. [SearchConfig.Options] is the place they are
// carried in, and the adapter reads its own out of it ([SearchConfig.Decode]).
// What hides a secret when configuration is printed is the rule every block
// has, and it goes by name: under a key that is `token`, `password`,
// `secret`, `secrets`, `seal`, `key`, `keys`, `credential` or `credentials`,
// or that ends in `_token`, `_password`, `_secret`, `_key` or `_keys` -- in
// any case -- a value is printed redacted, and so is everything beneath it, at
// any depth; and under `dsn`, or a key ending in `_dsn`, the password in a URL
// or a `password=` is. A value read through `${env:NAME}` is printed as the
// reference, which says where it is and not what it is.
//
// A file is not read inside the options: `${file:/path}` there is refused as
// the process starts. The configuration library reads a file only into a
// field declared for one (a `ref.String`, which reads it again when it
// changes), and Options is a map, whose fields are the adapter's.
//
// The options are the adapter's own, so the rule sees only the names it
// gives them, and two shapes it does not see are printed in the clear: a
// secret under a name in camel case -- `apiKey`, `accessToken` -- and a
// password inside an address under a name that is not a DSN's -- `addrs:
// [https://app:hunter2@search-0:9200]`. So payday's OpenSearch adapter:
//
//   - names its one secret so that the rule sees it: `password`;
//   - has an option that names the secret's file beside it, `password_file`,
//     which it reads itself as the engine is built, as the library reads a
//     file into a `ref.String`: without one trailing newline;
//   - and refuses an address that carries credentials, naming the options
//     they go in instead.
//
// A value read through a reference, or from a file an adapter names, is read
// once, when the process starts: an engine's password rotated in its file is
// read by the next process.
type SearchConfig struct {
	// Engine is a name an adapter registered with [RegisterSearch], or
	// nothing, which is no engine.
	Engine string `yaml:"engine"`

	// Options is what the adapter is told, as it was written: its own block,
	// read with [SearchConfig.Decode]. It means nothing with no engine, and
	// options with none are refused rather than ignored.
	Options map[string]any `yaml:"options"`
}

// searchers holds what each registered name builds.
var searchers = map[string]func(ctx context.Context, c SearchConfig) (search.Engine, error){}

// RegisterSearch records how to build the engine named `name`, so that a
// deployment selects it by naming it in `search.engine`. It is
// [RegisterBroker]'s shape and for its reason: an engine's client is linked in
// whether or not anything searches with it, so the adapter is a package --
// a module -- of its own, which an app blank imports:
//
//	import _ "github.com/lesomnus/payday/search/searchopensearch"
//
// That import is how an app links the engine payday provides. The adapter
// calls this function, and so does `config/searchtest` for a test's engine; it
// is not there for an app to register an engine of its own.
//
// `build` is told the context the server is built under -- what it dials under
// and the log it says things in later, held on to for its values and not its
// cancellation -- and the configuration, its options included. It is called
// as a broker's is: when the server is built, and again for up to ten seconds
// while what it answers is that nothing could be reached, so it leaves nothing
// open behind an error. An engine that is down for longer than that later is
// the index's to wait for, not the process's: see `search.Indexer`.
//
// A name is registered once; a second registration of one name panics, as a
// program put together with two adapters for one name is one nobody can say
// which of them it runs.
func RegisterSearch(name string, build func(ctx context.Context, c SearchConfig) (search.Engine, error)) {
	if name == "" {
		panic("config.RegisterSearch: an engine is registered under a name")
	}
	if _, ok := searchers[name]; ok {
		panic(fmt.Sprintf("config.RegisterSearch: %q is registered twice", name))
	}
	searchers[name] = build
}

// Searches lists every engine a deployment may name, in lexical order.
func Searches() []string {
	return slices.Sorted(maps.Keys(searchers))
}

// Build answers with the engine this deployment named, and nil -- and no
// error -- for none.
//
// `ctx` is what the adapter dials under and logs into; see [RegisterSearch].
// A name this binary has no adapter for is refused, and so are options
// written for no engine.
func (c SearchConfig) Build(ctx context.Context) (search.Engine, error) {
	if c.Engine == "" {
		if len(c.Options) > 0 {
			return nil, fmt.Errorf(
				"search.options: says %s, and search.engine names no engine to be told them; "+
					"name one, or take the options out", strings.Join(slices.Sorted(maps.Keys(c.Options)), ", "))
		}
		return nil, nil
	}

	build, ok := searchers[c.Engine]
	if !ok {
		has := "none"
		if vs := Searches(); len(vs) > 0 {
			has = strings.Join(vs, ", ")
		}
		return nil, fmt.Errorf(
			"search.engine: %q is not one this binary has; it has %s.\n\n"+
				"    an engine is linked in, like a database driver: payday's is \"opensearch\", "+
				"which `import _ \"github.com/lesomnus/payday/search/searchopensearch\"` registers",
			c.Engine, has)
	}

	// Its first contact, waited for as the database's is; see [RegisterSearch].
	var e search.Engine
	err := reach(ctx, "search.engine: "+c.Engine, func(ctx context.Context) (err error) {
		e, err = build(ctx, c)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("search.engine: %s: %w", c.Engine, err)
	}
	if v := reflect.ValueOf(e); !v.IsValid() || v.Kind() == reflect.Pointer && v.IsNil() {
		// An adapter that answers nothing is no engine under a name, which
		// is a thing to write -- by naming none -- rather than arrive at.
		return nil, fmt.Errorf("search.engine: %s built no engine; name none if that is what was meant", c.Engine)
	}

	return e, nil
}

// Decode reads [SearchConfig.Options] into `into`, a pointer to the adapter's
// own struct, by its `yaml` tags. A key `into` has no field for is an error,
// as one is anywhere else in a configuration: a typo in an engine's options
// is otherwise an option that silently takes its default.
func (c SearchConfig) Decode(into any) error {
	b, err := yaml.Marshal(c.Options)
	if err != nil {
		return fmt.Errorf("search.options: %w", err)
	}
	if err := yaml.UnmarshalWithOptions(b, into, yaml.Strict()); err != nil {
		return fmt.Errorf("search.options: %s", yaml.FormatError(err, false, false))
	}

	return nil
}
