package searchopensearch_test

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/search"
	"github.com/lesomnus/payday/search/searchopensearch"
)

// canned is a cluster that is not there: every request is answered after
// `wait`, or when its context ends, with what a cluster holding one
// generation that answers and no index of any type would say. What the tests
// below are about is how many requests a call makes and how long it is
// allowed, which no running cluster says as plainly.
type canned struct {
	wait time.Duration

	mu   sync.Mutex
	reqs []*http.Request
}

func (c *canned) RoundTrip(req *http.Request) (*http.Response, error) {
	c.mu.Lock()
	c.reqs = append(c.reqs, req)
	c.mu.Unlock()
	t := time.NewTimer(c.wait)
	defer t.Stop()
	select {
	case <-req.Context().Done():
		return nil, req.Context().Err()
	case <-t.C:
	}
	body := `{}`
	switch {
	case req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/_alias"):
		body = `{"app-_00000000000000000001": {"aliases": {"app-_answering": {}}}}`
	case req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/_mapping"):
		body = `{"app-_00000000000000000001": {"mappings": {"_meta": {"payday": {"shape": "s", "mapping": ` +
			strconv.Itoa(searchopensearch.MappingVersion) + `}}}}}`
	case req.Method == http.MethodPut:
		body = `{"acknowledged": true, "shards_acknowledged": true}`
	case strings.HasSuffix(req.URL.Path, "/_bulk"):
		body = `{"errors": false, "items": []}`
	}
	return &http.Response{
		StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(body)), Request: req,
	}, nil
}

func (c *canned) take() []*http.Request {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.reqs
	c.reqs = nil
	return out
}

func cannedEngine(t *testing.T, c *canned, timeout time.Duration) *searchopensearch.Engine {
	t.Helper()
	e, err := searchopensearch.New(searchopensearch.Config{
		Addrs: []string{"http://search-0:9200"}, Index: "app", Timeout: timeout,
		Wrap: func(http.RoundTripper) http.RoundTripper { return c },
	})
	require.NoError(t, err)
	t.Cleanup(e.Close)
	return e
}

// TestACallWithNoDeadlineIsBoundedWhole: with no deadline in its context, a
// Write is bounded by the configured timeout as a whole -- every request it
// makes -- and not each request by it: a write of a type new to the index is
// four requests, each well inside the timeout, which together are not. payday
// stands on a write landing within a minute of when it began
// (search.Reindexer), and a timeout per request would allow several.
func TestACallWithNoDeadlineIsBoundedWhole(t *testing.T) {
	x := require.New(t)
	c := &canned{wait: 400 * time.Millisecond}
	e := cannedEngine(t, c, time.Second)
	op := search.Put(doc(pdid.New(robotDomain), pdid.New(tenantDomain), at(1), name("bounded")))

	began := time.Now()
	err := e.Write(context.Background(), []search.Op{op})
	x.ErrorIs(err, context.DeadlineExceeded)
	x.Less(time.Since(began), 1500*time.Millisecond)

	// And with time enough, the same call is those four.
	c.take()
	c.wait = 0
	x.NoError(e.Write(context.Background(), []search.Op{op}))
	x.Len(c.take(), 4, "list, make the index, list again, write")
}

// TestTheClusterIsToldHowLongABulkMayWait: a bulk write carries what is left
// of its context as its `timeout` -- the time the cluster may wait for a
// shard before it gives the write up -- so that a write the client stopped
// waiting for is not applied a minute later, when the cluster's default
// would have it.
func TestTheClusterIsToldHowLongABulkMayWait(t *testing.T) {
	x := require.New(t)
	c := &canned{}
	e := cannedEngine(t, c, 0)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	x.NoError(e.Write(ctx, []search.Op{search.Put(doc(pdid.New(robotDomain), pdid.New(tenantDomain), at(1), name("w")))}))
	bulks := 0
	for _, req := range c.take() {
		if !strings.HasSuffix(req.URL.Path, "/_bulk") {
			continue
		}
		bulks++
		v := req.URL.Query().Get("timeout")
		x.True(strings.HasSuffix(v, "ms"), "%q", v)
		ms, err := strconv.Atoi(strings.TrimSuffix(v, "ms"))
		x.NoError(err)
		x.Positive(ms)
		x.LessOrEqual(ms, 2000)
	}
	x.Equal(1, bulks)
}

// TestIndexStateIsTwoRequests: IndexState "answers in about the time a write
// takes" (search.Reindexer) -- the loop asks it once a minute, and in a pass
// with a removal due its second write -- and it is two small reads, whatever
// the index holds: the list of indexes a write begins with too, and the
// marker's mapping.
func TestIndexStateIsTwoRequests(t *testing.T) {
	x := require.New(t)
	c := &canned{}
	e := cannedEngine(t, c, 0)
	st, err := e.IndexState(t.Context())
	x.NoError(err)
	x.Equal(search.IndexState{Exists: true, Shape: "s"}, st)
	x.Len(c.take(), 2)
}
