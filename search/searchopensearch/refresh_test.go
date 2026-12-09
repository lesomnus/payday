package searchopensearch_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/search"
	"github.com/lesomnus/payday/search/searchopensearch"
	"github.com/lesomnus/payday/search/searchopensearch/opensearchtest"
)

func refreshingAtOnce(c *searchopensearch.Config) { c.ForceRefresh = true }

// TestAWriteWaitsForARefreshOrForcesOne: the bulk a Write sends asks for the
// index's next refresh, and with ForceRefresh for one at once.
func TestAWriteWaitsForARefreshOrForcesOne(t *testing.T) {
	for _, c := range []struct {
		opts []func(*searchopensearch.Config)
		want string
	}{
		{nil, "wait_for"},
		{[]func(*searchopensearch.Config){refreshingAtOnce}, "true"},
	} {
		x := require.New(t)
		r := &recorder{}
		conf := opensearchtest.Config(t)
		for _, o := range c.opts {
			o(&conf)
		}
		conf.Wrap = func(rt http.RoundTripper) http.RoundTripper { r.rt = rt; return r }
		e := made(t, opensearchtest.New(t, conf), "s")
		r.take()
		x.NoError(e.Write(t.Context(), []search.Op{search.Put(doc(pdid.New(robotDomain), pdid.New(tenantDomain), at(1), name("x")))}))
		bulks := 0
		for _, q := range r.take() {
			if strings.HasSuffix(q.Path, "/_bulk") {
				bulks++
				v, err := url.ParseQuery(q.Query)
				x.NoError(err)
				x.Equal(c.want, v.Get("refresh"))
			}
		}
		x.Equal(1, bulks)
	}
}

// TestAForcedRefreshDoesNotWaitForTheInterval: on an index refreshed every
// thirty seconds, a Write with ForceRefresh answers well inside that, and a
// search right after finds what it wrote.
func TestAForcedRefreshDoesNotWaitForTheInterval(t *testing.T) {
	x := require.New(t)
	e := deployment(t, "forced", refreshingAtOnce)
	e.IndexSetting("refresh_interval", "30s")
	made(t, e, "s")
	tn := pdid.New(tenantDomain)
	for i := range 3 {
		id := pdid.New(robotDomain)
		start := time.Now()
		x.NoError(e.Write(t.Context(), []search.Op{search.Put(doc(id, tn, at(1), name("forced")))}))
		took := time.Since(start)
		t.Logf("write %d answered in %s", i, took)
		x.Less(took, 10*time.Second)
		cs, _, err := e.Find(t.Context(), search.Query{Text: "forced", Mode: search.Exact, Kinds: []search.Kind{robots(5)}, Limit: 10})
		x.NoError(err)
		x.Len(cs, i+1)
		x.Contains(cs, search.Candidate{Type: "robot", ID: id})
	}
}
