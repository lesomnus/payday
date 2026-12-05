package config_test

import (
	"context"
	"errors"
	"net"
	"strings"
	"syscall"
	"testing"

	"github.com/lesomnus/xli/cfg"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/search"
)

// opensearchish is what an adapter for an engine with an address, an account,
// a certificate authority and a prefix to its indexes' names might read out of
// its options.
type opensearchish struct {
	Addrs    []string `yaml:"addrs"`
	Username string   `yaml:"username"`
	Password string   `yaml:"password"`
	Ca       string   `yaml:"ca"`
	Index    string   `yaml:"index"`
}

// TestNoEngineIsNamedByNothing: nothing named is no engine and no error, and
// options for no engine are refused rather than ignored.
func TestNoEngineIsNamedByNothing(t *testing.T) {
	x := require.New(t)

	e, err := config.SearchConfig{}.Build(t.Context())
	x.NoError(err)
	x.Nil(e)

	_, err = config.SearchConfig{Options: map[string]any{"addrs": []any{"https://search-0:9200"}}}.Build(t.Context())
	x.ErrorContains(err, "search.options: says addrs")
}

// TestAnEngineIsNamed: a name an adapter registered builds its engine, handed
// the options it reads with Decode; a name this binary has not is refused with
// the names it has; one that builds nothing is refused; and one that reached
// nothing is tried again for a moment, as a broker is.
func TestAnEngineIsNamed(t *testing.T) {
	x := require.New(t)
	fake := pdtest.NewSearchEngine(t)

	var told opensearchish
	config.RegisterSearch("test-named", func(_ context.Context, c config.SearchConfig) (search.Engine, error) {
		if err := c.Decode(&told); err != nil {
			return nil, err
		}
		return fake, nil
	})
	e, err := config.SearchConfig{Engine: "test-named", Options: map[string]any{
		"addrs": []any{"https://search-0:9200", "https://search-1:9200"}, "username": "app", "password": "hunter2", "index": "app",
	}}.Build(t.Context())
	x.NoError(err)
	x.Same(fake, e)
	x.Equal(opensearchish{Addrs: []string{"https://search-0:9200", "https://search-1:9200"}, Username: "app", Password: "hunter2", Index: "app"}, told)
	x.Contains(config.Searches(), "test-named")

	_, err = config.SearchConfig{Engine: "test-named", Options: map[string]any{"adrs": []any{"x"}}}.Build(t.Context())
	x.ErrorContains(err, "adrs", "a key the adapter has no field for is a typo, and said")

	_, err = config.SearchConfig{Engine: "nowhere"}.Build(t.Context())
	x.ErrorContains(err, `"nowhere" is not one this binary has`)
	x.ErrorContains(err, "test-named")

	config.RegisterSearch("test-nothing", func(context.Context, config.SearchConfig) (search.Engine, error) {
		return (*pdtest.SearchEngine)(nil), nil
	})
	_, err = config.SearchConfig{Engine: "test-nothing"}.Build(t.Context())
	x.ErrorContains(err, "built no engine")

	tries := 0
	config.RegisterSearch("test-late", func(context.Context, config.SearchConfig) (search.Engine, error) {
		tries++
		if tries < 3 {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
		}
		return fake, nil
	})
	e, err = config.SearchConfig{Engine: "test-late"}.Build(t.Context())
	x.NoError(err)
	x.Same(fake, e)
	x.Equal(3, tries, "tried again while nothing answered")

	config.RegisterSearch("test-refused", func(context.Context, config.SearchConfig) (search.Engine, error) {
		return nil, errors.New("401 Unauthorized")
	})
	_, err = config.SearchConfig{Engine: "test-refused"}.Build(t.Context())
	x.ErrorContains(err, "search.engine: test-refused: 401 Unauthorized")

	x.Panics(func() {
		config.RegisterSearch("test-named", func(context.Context, config.SearchConfig) (search.Engine, error) { return fake, nil })
	}, "one name, two adapters")
}

// TestTheSearchBlockIsReadAndPrintedByCfg: an engine and its options are read
// from a file and the environment, a password the options hold is redacted
// when the configuration is printed -- written as it is or as a reference --
// and what the adapter reads is the value.
func TestTheSearchBlockIsReadAndPrintedByCfg(t *testing.T) {
	x := require.New(t)
	type App struct {
		Search config.SearchConfig `yaml:"search"`
	}

	p := write(t, t.TempDir(), "acme.yaml", `
search:
  engine: opensearch
  options:
    addrs: [https://search-0:9200]
    username: app
    password: hunter2
    credentials:
      token: ${env:SEARCH_TOKEN}
    index: app
`)
	var c App
	l := cfg.New("acme", &c)
	s, err := l.Load(p, []string{"SEARCH_TOKEN=s3cr3t"})
	x.NoError(err)
	x.Equal("opensearch", c.Search.Engine)

	var told struct {
		Addrs       []string          `yaml:"addrs"`
		Username    string            `yaml:"username"`
		Password    string            `yaml:"password"`
		Credentials map[string]string `yaml:"credentials"`
		Index       string            `yaml:"index"`
	}
	x.NoError(c.Search.Decode(&told))
	x.Equal("hunter2", told.Password)
	x.Equal(map[string]string{"token": "s3cr3t"}, told.Credentials, "a reference is resolved")
	x.Equal([]string{"https://search-0:9200"}, told.Addrs)

	b := &strings.Builder{}
	x.NoError(s.Print(b))
	x.NotContains(b.String(), "hunter2")
	x.NotContains(b.String(), "s3cr3t")
	x.Contains(b.String(), "<redacted>")
	x.Contains(b.String(), "https://search-0:9200", "what is not secret is printed")

	_, err = cfg.New("acme", &c).Load("", []string{"ACME_SEARCH_ENGINE=opensearch", "ACME_SEARCH_OPTIONS={index: app, addrs: [https://search-0:9200]}"})
	x.NoError(err)
	x.Equal("app", c.Search.Options["index"])
}
