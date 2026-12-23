package searchopensearch_test

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/search/searchopensearch"
	"github.com/lesomnus/payday/search/searchopensearch/opensearchtest"
)

// TestADeploymentNamesIt: the adapter registers `opensearch` as it is linked,
// and reads its options strictly -- a key it has no field for, an address with
// a password in it, a password to a node over plain http on another host, no
// prefix, a prefix ending in a dash or a dot or holding a pattern, a CA with
// no certificate, and a timeout longer than the minute payday holds a write to
// are each refused as the process starts.
func TestADeploymentNamesIt(t *testing.T) {
	x := require.New(t)
	x.True(slices.Contains(config.Searches(), searchopensearch.Name))

	for _, c := range []struct {
		options map[string]any
		says    string
	}{
		{map[string]any{"addrs": []any{"http://127.0.0.1:1"}, "index": "app", "indexes": "app"}, "indexes"},
		{map[string]any{"addrs": []any{"http://127.0.0.1:1"}}, "index: names no prefix"},
		{map[string]any{"addrs": []any{"http://127.0.0.1:1"}, "index": "_app"}, "is not the start of an index name"},
		{map[string]any{"addrs": []any{"http://127.0.0.1:1"}, "index": "App"}, "is not the start of an index name"},
		{map[string]any{"index": "app"}, "addrs: names no node"},
		{map[string]any{"addrs": []any{"https://app:hunter2@search-0:9200"}, "index": "app"}, "signs in in the address"},
		{map[string]any{"addrs": []any{"search-0:9200"}, "index": "app"}, "is not a node's address"},
		{map[string]any{"addrs": []any{"http://127.0.0.1:1"}, "index": "app", "ca": "not a certificate"}, "ca: holds no PEM certificate"},
		{map[string]any{"addrs": []any{"http://127.0.0.1:1"}, "index": "app", "password": "x"}, "username is not"},
		{map[string]any{"addrs": []any{"http://127.0.0.1:1"}, "index": "app", "timeout": "2m"}, "longer than the minute a write must land within"},
		{map[string]any{"addrs": []any{"http://127.0.0.1:1"}, "index": "app", "timeout": "-1s"}, "timeout: -1s is less than nothing"},
		{map[string]any{"addrs": []any{"https://search-0:9200", "http://search-1:9200"}, "index": "app", "username": "app", "password": "hunter2"}, "http://search-1:9200 is plain http, and the password would cross the network in the clear"},
		{map[string]any{"addrs": []any{"http://127.0.0.1:1"}, "index": "app-"}, "not ending in `-` or `.`"},
		{map[string]any{"addrs": []any{"http://127.0.0.1:1"}, "index": "app."}, "not ending in `-` or `.`"},
		{map[string]any{"addrs": []any{"http://127.0.0.1:1"}, "index": "app*"}, "is not the start of an index name"},
	} {
		_, err := config.SearchConfig{Engine: searchopensearch.Name, Options: c.options}.Build(t.Context())
		x.ErrorContains(err, c.says, "%v", c.options)
		x.NotContains(err.Error(), "hunter2", "a password is not repeated")
	}

	// A password to a node on this host's loopback over plain http is not
	// sent across any network, and is taken.
	for _, addr := range []string{"http://127.0.0.1:9200", "http://localhost:9200", "http://[::1]:9200", "https://search-0:9200"} {
		_, err := searchopensearch.New(searchopensearch.Config{Addrs: []string{addr}, Index: "app", Username: "app", Password: "hunter2"})
		x.NoError(err, addr)
	}
	_, err := searchopensearch.New(searchopensearch.Config{Addrs: []string{"http://search-0:9200"}, Index: "app", Username: "app"})
	x.NoError(err, "a name with no password says nothing worth keeping from the network")

	var v searchopensearch.Config
	x.NoError(config.SearchConfig{Engine: searchopensearch.Name, Options: map[string]any{
		"addrs": []any{"https://search-0:9200"}, "index": "app", "timeout": "30s",
	}}.Decode(&v))
	x.Equal(30*time.Second, v.Timeout)
}

// TestTheCAIsWhatTheNodeIsVerifiedBy: a node whose certificate chains to the
// CA the configuration names is reached; with none named, the system's roots
// do not know it and the request is refused.
func TestTheCAIsWhatTheNodeIsVerifiedBy(t *testing.T) {
	x := require.New(t)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "app" || pass != "hunter2" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))

	c := searchopensearch.Config{Addrs: []string{srv.URL}, Index: "app", Username: "app", Password: "hunter2", CA: ca}
	_, err := searchopensearch.Open(t.Context(), c)
	x.NoError(err)

	c.CA = ""
	_, err = searchopensearch.Open(t.Context(), c)
	x.ErrorContains(err, "certificate")

	c.CA, c.Password = ca, "wrong"
	_, err = searchopensearch.Open(t.Context(), c)
	x.ErrorContains(err, "401")
}

// TestItIsBuiltFromConfiguration: what a deployment writes, built through
// payday's configuration, reaches the cluster.
func TestItIsBuiltFromConfiguration(t *testing.T) {
	x := require.New(t)
	c := opensearchtest.Config(t)
	addrs := []any{}
	for _, v := range c.Addrs {
		addrs = append(addrs, v)
	}
	e, err := config.SearchConfig{Engine: searchopensearch.Name, Options: map[string]any{
		"addrs": addrs, "username": c.Username, "password": c.Password, "ca": c.CA, "index": c.Index,
	}}.Build(t.Context())
	x.NoError(err)
	x.IsType(&searchopensearch.Engine{}, e)
	defer e.(*searchopensearch.Engine).Close()
	x.NoError(e.(*searchopensearch.Engine).Ping(t.Context()))
}

// TestEveryWordIsAnOption: `every_word` is read as a boolean, false unless
// said, and a value that is not one is refused, by the field it is for, as
// any option's is.
func TestEveryWordIsAnOption(t *testing.T) {
	x := require.New(t)
	for _, c := range []struct {
		options map[string]any
		want    bool
	}{
		{map[string]any{"addrs": []any{"https://search-0:9200"}, "index": "app"}, false},
		{map[string]any{"addrs": []any{"https://search-0:9200"}, "index": "app", "every_word": false}, false},
		{map[string]any{"addrs": []any{"https://search-0:9200"}, "index": "app", "every_word": true}, true},
	} {
		var v searchopensearch.Config
		x.NoError(config.SearchConfig{Engine: searchopensearch.Name, Options: c.options}.Decode(&v), "%v", c.options)
		x.Equal(c.want, v.EveryWord, "%v", c.options)
	}

	var v searchopensearch.Config
	err := config.SearchConfig{Engine: searchopensearch.Name, Options: map[string]any{
		"addrs": []any{"https://search-0:9200"}, "index": "app", "every_word": "yes-please",
	}}.Decode(&v)
	x.ErrorContains(err, "Config.EveryWord of type bool")
	_, err = config.SearchConfig{Engine: searchopensearch.Name, Options: map[string]any{
		"addrs": []any{"http://127.0.0.1:1"}, "index": "app", "every_word": "yes-please",
	}}.Build(t.Context())
	x.ErrorContains(err, "Config.EveryWord of type bool")
}

// TestTheNewOptionsAreOptions: `force_refresh` is read as a boolean, false
// unless said, and refused as any option's wrong type is; `password_file` and
// `ca_file` are read as paths.
func TestTheNewOptionsAreOptions(t *testing.T) {
	x := require.New(t)
	base := func(kv ...any) map[string]any {
		m := map[string]any{"addrs": []any{"https://search-0:9200"}, "index": "app"}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		return m
	}
	var v searchopensearch.Config
	x.NoError(config.SearchConfig{Engine: searchopensearch.Name, Options: base()}.Decode(&v))
	x.False(v.ForceRefresh)
	x.NoError(config.SearchConfig{Engine: searchopensearch.Name, Options: base("force_refresh", true, "password_file", "/run/secrets/search", "ca_file", "/etc/ca.pem")}.Decode(&v))
	x.True(v.ForceRefresh)
	x.Equal("/run/secrets/search", v.PasswordFile)
	x.Equal("/etc/ca.pem", v.CAFile)
	err := config.SearchConfig{Engine: searchopensearch.Name, Options: base("force_refresh", "yes-please")}.Decode(&searchopensearch.Config{})
	x.ErrorContains(err, "Config.ForceRefresh of type bool")
}
