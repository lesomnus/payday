package cmd_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lesomnus/z"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/config/searchtest"
	"github.com/lesomnus/payday/internal/searchcontract"
	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/resource"
	"github.com/lesomnus/payday/search"
	"github.com/lesomnus/payday/search/searchopensearch"
	"github.com/lesomnus/payday/search/searchopensearch/opensearchtest"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/cmd"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// The OpenSearch adapter under this app's whole served stack, against a
// running OpenSearch (payday#380): a request over a connection, through
// authentication, the gate and the wall, the generated sink and its recorder,
// the search queue and the loop that keeps the index, search.Fresh, the
// adapter, and the cluster. The adapter's own tests hold it to the contract
// with documents made by hand; what only these say is that what this app
// generates -- its documents, its queries, its shape -- and what the adapter
// does meet in an engine.
//
// The cluster is the one PDTEST_OPENSEARCH names -- `scripts/with-opensearch.sh`
// starts one, with nori and the security plugin, and signs the tests in as an
// account whose role is narrowed to its own prefix, so everything here is also
// what such an account is allowed -- and every test skips without it.

// osApp is this app as a deployment that names engine `e`, its index made from
// the rows and the queue drained.
func osApp(t *testing.T, e search.Engine) (*built, context.Context) {
	t.Helper()
	b, ctx := buildFrom(t, cmd.Config{
		Db:     dbOf(t),
		Watch:  config.WatchConfig{Broker: config.BrokerMemory},
		Search: searchtest.Named(t, e),
	})
	osReindex(t, ctx, b)
	return b, ctx
}

func osReindex(t *testing.T, ctx context.Context, b *built) {
	t.Helper()
	_, err := b.Index.Reindex(ctx)
	require.NoError(t, err)
	drain(t, ctx, *b.Index)
}

// osRecorder keeps the body of every search the adapter sends.
type osRecorder struct {
	mu       sync.Mutex
	rt       http.RoundTripper
	searches [][]byte
}

func (r *osRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.HasSuffix(req.URL.Path, "/_search") && req.Body != nil {
		b, _ := io.ReadAll(req.Body)
		req.Body = io.NopCloser(bytes.NewReader(b))
		r.mu.Lock()
		r.searches = append(r.searches, b)
		r.mu.Unlock()
	}
	return r.rt.RoundTrip(req)
}

func (r *osRecorder) take() [][]byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.searches
	r.searches = nil
	return out
}

// osRecording is an engine on the test's cluster whose searches `r` keeps.
func osRecording(t *testing.T) (*searchopensearch.Engine, *osRecorder) {
	t.Helper()
	r := &osRecorder{}
	c := opensearchtest.Config(t)
	c.Wrap = func(rt http.RoundTripper) http.RoundTripper { r.rt = rt; return r }
	return opensearchtest.New(t, c), r
}

// TestOpenSearchFindsWhatACallSavedAtOnce: a deployment names the engine in
// its configuration, as an operator writes it; its index is made from the
// rows; a row saved over the wire is found by the search that follows, by its
// alias and, through nori, by part of its keeper's name -- with its line still
// the loop's to take.
func TestOpenSearchFindsWhatACallSavedAtOnce(t *testing.T) {
	x := require.New(t)
	c := opensearchtest.Config(t)
	addrs := []any{}
	for _, v := range c.Addrs {
		addrs = append(addrs, v)
	}
	b, ctx := buildFrom(t, cmd.Config{
		Db:    dbOf(t),
		Watch: config.WatchConfig{Broker: config.BrokerMemory},
		Search: config.SearchConfig{Engine: searchopensearch.Name, Options: map[string]any{
			"addrs": addrs, "username": c.Username, "password": c.Password, "ca": c.CA, "index": c.Index,
		}},
	})
	x.IsType(&searchopensearch.Engine{}, b.SearchEngine())
	st, err := b.SearchEngine().(search.Reindexer).IndexState(ctx)
	x.NoError(err)
	x.False(st.Exists, "a deployment that has just named it has no index")
	osReindex(t, ctx, b)
	st, err = b.SearchEngine().(search.Reindexer).IndexState(ctx)
	x.NoError(err)
	x.Equal(search.IndexState{Exists: true, Shape: b.Index.Shape}, st)

	// What is tried is that the call's own write is in the index before the
	// call answers, not how long a deployment is willing to wait for that:
	// two seconds is a server's bound, and a write here waits for the engine's
	// refresh, which on a runner busy with the rest of this suite has taken
	// longer once. Left at two seconds, a slow engine is a failed test that
	// says nothing of the interceptor.
	b.Fresh.Wait = 30 * time.Second

	conn := pdtest.Serve(t, b.grpc(t))
	as := b.travels(ctx)
	_, err = app.NewRobotServiceClient(conn).Add(as, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "zz-saved", Keeper: "김민수",
	}.Build())
	x.NoError(err)
	rs := pdpb.NewResourceServiceClient(conn)
	res, err := rs.Search(as, searchFor("zz-saved"))
	x.NoError(err)
	x.Equal([]string{"zz-saved"}, foundNames(t, res))
	res, err = rs.Search(as, searchFor("민수"))
	x.NoError(err)
	x.Equal([]string{"zz-saved"}, foundNames(t, res), "part of a given name")
	x.Equal(1, inQueue(t, ctx, b), "and its line is the loop's still")
}

// proxy is a way to the cluster that a test can take away and give back, as
// a cluster that goes down and comes up again is to a process.
type proxy struct {
	t      *testing.T
	target string
	port   string

	mu    sync.Mutex
	l     net.Listener
	conns []net.Conn
}

func newProxy(t *testing.T, target string) *proxy {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	_, port, _ := net.SplitHostPort(l.Addr().String())
	p := &proxy{t: t, target: target, port: port}
	p.serve(l)
	t.Cleanup(p.down)
	return p
}

func (p *proxy) serve(l net.Listener) {
	p.mu.Lock()
	p.l = l
	p.mu.Unlock()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			u, err := net.Dial("tcp", p.target)
			if err != nil {
				c.Close()
				continue
			}
			p.mu.Lock()
			p.conns = append(p.conns, c, u)
			p.mu.Unlock()
			go func() { _, _ = io.Copy(u, c); u.Close() }()
			go func() { _, _ = io.Copy(c, u); c.Close() }()
		}
	}()
}

// down closes the way and every connection on it.
func (p *proxy) down() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.l != nil {
		p.l.Close()
		p.l = nil
	}
	for _, c := range p.conns {
		c.Close()
	}
	p.conns = nil
}

// up opens it again, on the port it had.
func (p *proxy) up() {
	l, err := net.Listen("tcp", "127.0.0.1:"+p.port)
	require.NoError(p.t, err)
	p.serve(l)
}

// TestOpenSearchDownIsUnavailableAndWritesGoOn: with the cluster gone, a save
// succeeds and on time, a search is Unavailable, and the loop's pass fails
// and keeps the line; with it back, the loop takes the line and the row is
// found. The cluster is taken away by a proxy in front of it rather than
// stopped: the engine the tests run on is the script's, one container, and
// stopping it from a test is not this test's to do -- what the process sees is
// the same, connections that are refused and dropped.
func TestOpenSearchDownIsUnavailableAndWritesGoOn(t *testing.T) {
	x := require.New(t)
	c := opensearchtest.Config(t)
	u, err := url.Parse(c.Addrs[0])
	x.NoError(err)
	p := newProxy(t, u.Host)
	c.Addrs = []string{"https://localhost:" + p.port}
	if u.Scheme == "http" {
		c.Addrs = []string{"http://localhost:" + p.port}
	}
	b, ctx := osApp(t, opensearchtest.New(t, c))
	b.Fresh.Wait = 500 * time.Millisecond

	conn := pdtest.Serve(t, b.grpc(t))
	as := b.travels(ctx)
	rs := pdpb.NewResourceServiceClient(conn)
	p.down()

	began := time.Now()
	_, err = app.NewRobotServiceClient(conn).Add(as, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "zz-down",
	}.Build())
	x.NoError(err, "a save does not wait on the engine")
	x.Less(time.Since(began), 5*time.Second)

	_, err = rs.Search(as, searchFor("zz-down"))
	x.Equal(codes.Unavailable, status.Code(err), "%v", err)
	_, err = b.Index.Pass(ctx)
	x.Error(err)
	x.Equal(1, inQueue(t, ctx, b), "the line waits")

	p.up()
	// The pass that failed put the line off, as a pass the engine took
	// nothing of puts each of its lines off for a while: drained as the loop
	// is a minute later (`ahead`), not waited for.
	later := *b.Index
	later.Queue = ahead{later.Queue, time.Minute}
	drain(t, ctx, later)
	res, err := rs.Search(as, searchFor("zz-down"))
	x.NoError(err)
	x.Equal([]string{"zz-down"}, foundNames(t, res))
}

// TestOpenSearchReindexesWithoutInterruption: while the index is made again,
// every search answers, and answers every row; rows saved meanwhile are in the
// index that is swapped in.
func TestOpenSearchReindexesWithoutInterruption(t *testing.T) {
	x := require.New(t)
	e := opensearchtest.Engine(t)
	b, ctx := osApp(t, e)
	tenant := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()
	for i := range 30 {
		_, err := b.Walled.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{Tenant: tenant, Alias: fmt.Sprintf("zz-r-%02d", i)}.Build())
		x.NoError(err)
	}
	drain(t, ctx, *b.Index)
	before, err := e.IndexState(ctx)
	x.NoError(err)

	conn := pdtest.Serve(t, b.grpc(t))
	as := b.travels(ctx)
	rs := pdpb.NewResourceServiceClient(conn)
	robots := app.NewRobotServiceClient(conn)

	stop := make(chan struct{})
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		failures []string
		searches int
	)
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			res, err := rs.Search(as, searchFor("zz-r-", limited(100), matching(pdpb.SearchMatch_SEARCH_MATCH_PREFIX)))
			mu.Lock()
			searches++
			switch {
			case err != nil:
				failures = append(failures, err.Error())
			case len(foundNames(t, res)) < 30:
				failures = append(failures, fmt.Sprintf("%d rows", len(foundNames(t, res))))
			}
			mu.Unlock()
		}
	})
	wg.Go(func() {
		for i := range 5 {
			_, err := robots.Add(as, app.RobotAddRequest_builder{Tenant: tenant, Alias: fmt.Sprintf("zz-r-new-%d", i)}.Build())
			if err != nil {
				mu.Lock()
				failures = append(failures, err.Error())
				mu.Unlock()
			}
			time.Sleep(50 * time.Millisecond)
		}
	})
	_, err = b.Index.Reindex(ctx)
	x.NoError(err)
	time.Sleep(200 * time.Millisecond)
	close(stop)
	wg.Wait()
	x.Empty(failures)
	x.Greater(searches, 0)

	after, err := e.IndexState(ctx)
	x.NoError(err)
	x.Equal(before, after, "made for the same shape")
	drain(t, ctx, *b.Index)
	res, err := rs.Search(as, searchFor("zz-r-", limited(100), matching(pdpb.SearchMatch_SEARCH_MATCH_PREFIX)))
	x.NoError(err)
	x.Len(foundNames(t, res), 35)
}

// TestOpenSearchForgetsAValueCleared: a keeper's name cleared from a row is
// not found any more -- the row's document is made again from the row as it
// is, and its old name is not in it.
func TestOpenSearchForgetsAValueCleared(t *testing.T) {
	x := require.New(t)
	b, ctx := osApp(t, opensearchtest.Engine(t))
	conn := pdtest.Serve(t, b.grpc(t))
	as := b.travels(ctx)
	rs := pdpb.NewResourceServiceClient(conn)
	v, err := app.NewRobotServiceClient(conn).Add(as, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "zz-kept", Keeper: "Zelda Fitzgerald",
	}.Build())
	x.NoError(err)
	res, err := rs.Search(as, searchFor("fitzgerald"))
	x.NoError(err)
	x.Equal([]string{"zz-kept"}, foundNames(t, res))

	_, err = app.NewRobotServiceClient(conn).Patch(as, app.RobotPatchRequest_builder{
		Ref: app.RobotRef_builder{Id: v.GetId()}.Build(), Keeper: z.Ptr(""), DateUpdatedForce: new(true),
	}.Build())
	x.NoError(err)
	res, err = rs.Search(as, searchFor("fitzgerald"))
	x.NoError(err)
	x.Empty(foundNames(t, res), "the name cleared is not found, at once")
	drain(t, ctx, *b.Index)
	res, err = rs.Search(as, searchFor("fitzgerald"))
	x.NoError(err)
	x.Empty(foundNames(t, res), "nor after the loop")
}

// osServer is ResourceService made of `stack`, as `cmd.Server.Resources`
// makes it, asking `e`.
func (w *searched) osServer(t *testing.T, e search.Engine) *resource.Server {
	t.Helper()
	x := require.New(t)
	guard := cmd0.Server.Guard(nil)
	s, err := pd.Search(w.stack, guard, e)
	x.NoError(err)
	walled, ok := app.Find[pd.Sink](w.stack)
	x.True(ok)
	srv, err := pd.Resources(w.Watch, walled.ResourceProjector(guard), resource.WithSearch(s))
	x.NoError(err)
	return srv
}

// TestOpenSearchAnswersNoRowItsReadWouldNot: the engine holds a row of
// another tenant and a row the relationship engine refuses the caller, both
// matching; neither is answered, and the request the cluster received carried
// the wall and the relations as filters -- the tenant, and the identifiers
// the caller may read.
func TestOpenSearchAnswersNoRowItsReadWouldNot(t *testing.T) {
	x := require.New(t)
	e, r := osRecording(t)
	b, ctx := osApp(t, e)
	w := newSearchedOn(t, b, ctx)
	w.guarded(t)
	mine := w.robot(t, w.Tenant, "zk-mine", "")
	w.robot(t, w.other, "zk-theirs", "")
	refused := w.robot(t, w.Tenant, "zk-refused", "")
	w.rels.Refuse(refused)
	drain(t, ctx, *b.Index)
	n, err := e.Count(ctx)
	x.NoError(err)
	x.GreaterOrEqual(n["robot"], 3, "the engine holds all three")

	r.take()
	res, err := w.osServer(t, e).Search(w.as(ctx), searchFor("zk", ofTypes("app.Robot")))
	x.NoError(err)
	x.Equal([]string{"zk-mine"}, foundNames(t, res))
	x.False(res.GetMore())

	sent := r.take()
	x.NotEmpty(sent)
	for _, body := range sent {
		var q struct {
			Query struct {
				Bool struct {
					Should []struct {
						Bool struct {
							Filter []map[string]map[string]any `json:"filter"`
						} `json:"bool"`
					} `json:"should"`
				} `json:"bool"`
			} `json:"query"`
		}
		x.NoError(json.Unmarshal(body, &q))
		x.Len(q.Query.Bool.Should, 1)
		var tenants, ids []any
		for _, f := range q.Query.Bool.Should[0].Bool.Filter {
			if v, ok := f["terms"]; ok {
				tenants = v["tenant"].([]any)
			}
			if v, ok := f["ids"]; ok {
				ids = v["values"].([]any)
			}
		}
		x.Equal([]any{search.ID(w.Tenant)}, tenants, "the wall, as a filter")
		x.Contains(ids, search.ID(mine), "the relations, as a filter")
		x.NotContains(ids, search.ID(refused))
		// The other tenant's row may be among the identifiers -- the
		// relationship engine lists what it allows, and knows no tenant --
		// which is what the tenant's filter beside them is for.
	}
}

// TestOpenSearchLiteralModesAreTheSearchWithNoEngine: Exact, Prefix and
// Contains through the whole stack answer the same rows with the engine as
// with none, over keepers' names of awkward letters -- Hangul, full-width
// forms, punctuation, what a query language would read as syntax.
func TestOpenSearchLiteralModesAreTheSearchWithNoEngine(t *testing.T) {
	x := require.New(t)
	e := opensearchtest.Engine(t)
	b, ctx := osApp(t, e)
	w := newSearchedOn(t, b, ctx)
	texts, queries := searchcontract.Corpus(rand.New(rand.NewPCG(380, 6)), 60, 40)
	for i, v := range texts {
		w.robot(t, w.Tenant, fmt.Sprintf("lit-%02d", i), v)
	}
	drain(t, ctx, *b.Index)

	with, without := w.osServer(t, e), w.osServer(t, nil)
	modes := []pdpb.SearchMatch{pdpb.SearchMatch_SEARCH_MATCH_EXACT, pdpb.SearchMatch_SEARCH_MATCH_PREFIX, pdpb.SearchMatch_SEARCH_MATCH_CONTAINS}
	compared := 0
	for _, q := range queries {
		for _, m := range modes {
			req := searchFor(q, ofTypes("app.Robot"), inFields("keeper"), limited(100), matching(m))
			a, err := with.Search(w.as(ctx), req)
			if status.Code(err) == codes.InvalidArgument {
				// A query the server refuses -- white space alone -- is
				// refused alike either way.
				_, err2 := without.Search(w.as(ctx), req)
				x.Equal(codes.InvalidArgument, status.Code(err2))
				continue
			}
			x.NoError(err, "%s %q", m, q)
			n, err := without.Search(w.as(ctx), req)
			x.NoError(err)
			got, want := foundNames(t, a), foundNames(t, n)
			slices.Sort(got)
			slices.Sort(want)
			x.Equal(want, got, "%s %q", m, q)
			compared++
		}
	}
	x.Greater(compared, 100)
}

// TestOpenSearchPutsOffARowItCannotHold: a machine of more settings than one
// OpenSearch document holds (the adapter's `index.mapping.nested_objects.limit`,
// ten thousand), saved between two others. The loop writes the three in one
// batch, which the adapter refuses whole; tried again a row at a time, the two
// are indexed and found, the one is put off and counted -- `search status`
// says a line is put off -- and the loop goes on.
//
// The pass after, if the row is due again by then, has nothing else to write,
// and a row refused by itself is then what an engine that is down looks like
// (search.Indexer: "counted only once a pass writes something besides it"):
// the pass fails with the adapter's sentence and the row is held. Either
// way it is put off and nothing else is due.
func TestOpenSearchPutsOffARowItCannotHold(t *testing.T) {
	x := require.New(t)
	b, ctx := osApp(t, opensearchtest.Engine(t))
	tenant := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()
	many := map[string]string{}
	for i := range 10_001 {
		many[fmt.Sprintf("k%05d", i)] = "v"
	}
	for _, v := range []struct {
		alias    string
		settings map[string]string
	}{{"zz-held-1", map[string]string{"speed": "fast"}}, {"zz-too-many", many}, {"zz-held-2", nil}} {
		_, err := b.Ungated.Machine().Add(ctx, app.MachineAddRequest_builder{Tenant: tenant, Alias: v.alias, Model: "m", Settings: v.settings}.Build())
		x.NoError(err)
	}
	n, err := b.Index.Pass(ctx)
	x.NoError(err)
	x.Equal(2, n, "the two it can hold")
	if _, err := b.Index.Pass(ctx); err != nil {
		x.ErrorContains(err, "has 10001 map entries to search")
	}

	st, err := b.Index.Status(ctx)
	x.NoError(err)
	x.Equal(1, st.Behind.PutOff, "the row the engine cannot hold, put off and counted")
	x.Zero(st.Behind.Due)
	x.Equal(1, inQueue(t, ctx, b))

	conn := pdtest.Serve(t, b.grpc(t))
	res, err := pdpb.NewResourceServiceClient(conn).Search(b.travels(ctx), searchFor("zz-", ofTypes("app.Machine"), limited(10), matching(pdpb.SearchMatch_SEARCH_MATCH_PREFIX)))
	x.NoError(err)
	got := foundNames(t, res)
	slices.Sort(got)
	x.Equal([]string{"zz-held-1", "zz-held-2"}, got)
}
