package searchopensearch_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/searchcontract"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/search"
	"github.com/lesomnus/payday/search/searchopensearch"
	"github.com/lesomnus/payday/search/searchopensearch/opensearchtest"
)

// The adapter against a real OpenSearch, at the address PDTEST_OPENSEARCH
// names (`scripts/with-opensearch.sh` starts one); every test here skips
// without it. First the contract every engine is held to -- the tests
// `internal/searchindex` puts pdtest's engine through too -- and then what is
// this adapter's own: nori, the order, the requests it sends, and what it does
// with a cluster that is not there.

// TestContract is `internal/searchcontract` against the cluster: each
// deployment a test names is a prefix of its own under the test's, and two
// engines of one name are two processes of one deployment.
func TestContract(t *testing.T) {
	contract(t)
}

// TestContractFindingByEveryWord is the contract with
// [searchopensearch.Config.EveryWord] set: what it asks of the unspecified
// mode holds without the tier it leaves out.
func TestContractFindingByEveryWord(t *testing.T) {
	contract(t, findingByEveryWord)
}

func findingByEveryWord(c *searchopensearch.Config) { c.EveryWord = true }

// TestContractRefreshingAtOnce is the contract with
// [searchopensearch.Config.ForceRefresh] set: a Write that refreshes at once
// keeps every promise one that waits for a refresh does.
func TestContractRefreshingAtOnce(t *testing.T) {
	contract(t, refreshingAtOnce)
}

func contract(t *testing.T, opts ...func(*searchopensearch.Config)) {
	opensearchtest.Config(t) // skips without a cluster, before any subtest is named
	searchcontract.Run(t, searchcontract.Subject{
		New: func(t *testing.T, name string) searchcontract.Engine {
			return deployment(t, name, opts...)
		},
		Hold: func(t *testing.T, e searchcontract.Engine, held func()) {
			holdersMu.Lock()
			h := holders[e.(*searchopensearch.Engine)]
			holdersMu.Unlock()
			require.NotNil(t, h, "an engine deployment made")
			h.hold(held)
		},
	})
}

// holder holds the first request an engine sends after it is told to, but a
// list of its indexes -- which every call that writes or begins starts with,
// so that the call is held once it has read which indexes it acts on and
// before it acts on any ([searchcontract.Subject.Hold]). The request goes on
// with its own context, as it was made: one that ended meanwhile is the
// transport's error.
type holder struct {
	rt   http.RoundTripper
	mu   sync.Mutex
	held func()
}

func (h *holder) hold(f func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.held = f
}

func (h *holder) RoundTrip(req *http.Request) (*http.Response, error) {
	if !(req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/_alias")) {
		h.mu.Lock()
		f := h.held
		h.held = nil
		h.mu.Unlock()
		if f != nil {
			f()
		}
	}
	return h.rt.RoundTrip(req)
}

var (
	holdersMu sync.Mutex
	holders   = map[*searchopensearch.Engine]*holder{}
)

// deployments is each running test's base configuration.
var (
	deploymentsMu sync.Mutex
	deployments   = map[*testing.T]searchopensearch.Config{}
	named         = map[*testing.T]map[string]bool{}
)

// deployment is an engine of the deployment `name` in the test `t`, its
// configuration as each of `opts` changes it.
func deployment(t *testing.T, name string, opts ...func(*searchopensearch.Config)) *searchopensearch.Engine {
	t.Helper()
	deploymentsMu.Lock()
	base, ok := deployments[t]
	deploymentsMu.Unlock()
	if !ok {
		base = opensearchtest.Config(t)
		deploymentsMu.Lock()
		deployments[t], named[t] = base, map[string]bool{}
		deploymentsMu.Unlock()
		t.Cleanup(func() {
			deploymentsMu.Lock()
			defer deploymentsMu.Unlock()
			delete(deployments, t)
			delete(named, t)
		})
	}
	c := base
	c.Index = base.Index + "-" + name
	for _, o := range opts {
		o(&c)
	}
	h := &holder{}
	c.Wrap = func(rt http.RoundTripper) http.RoundTripper { h.rt = rt; return h }
	e := opensearchtest.New(t, c)
	holdersMu.Lock()
	holders[e] = h
	holdersMu.Unlock()
	t.Cleanup(func() {
		holdersMu.Lock()
		defer holdersMu.Unlock()
		delete(holders, e)
	})

	deploymentsMu.Lock()
	first := !named[t][name]
	named[t][name] = true
	deploymentsMu.Unlock()
	if first {
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if err := e.RemoveIndexes(ctx); err != nil {
				t.Errorf("remove %s's indexes: %v", c.Index, err)
			}
		})
	}
	return e
}

// made is `e` with an index made for `shape`, empty.
func made(t *testing.T, e *searchopensearch.Engine, shape string) *searchopensearch.Engine {
	t.Helper()
	x := require.New(t)
	f, err := e.Begin(t.Context(), shape)
	x.NoError(err)
	x.NoError(f.Swap(t.Context()))
	return e
}

var (
	t0           = time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	robotDomain  = pdid.Domain(91)
	tenantDomain = pdid.Domain(93)
)

func at(n int) time.Time { return t0.Add(time.Duration(n) * time.Microsecond) }

// doc is a robot in `tenant` with `lines` at field number and text.
func doc(id, tenant pdid.Id, v time.Time, lines ...search.Line) search.Doc {
	return search.Doc{Type: "robot", ID: id, Tenant: tenant, Version: v,
		Lines: append([]search.Line{{Field: search.IDField, Text: search.ID(id)}}, lines...)}
}

func name(text string) search.Line   { return search.Line{Field: 5, Text: search.Fold(text)} }
func alias(text string) search.Line  { return search.Line{Field: 4, Text: search.Fold(text)} }
func desc(text string) search.Line   { return search.Line{Field: 6, Text: search.Fold(text)} }
func serial(text string) search.Line { return search.Line{Field: 9, Text: search.Fold(text)} }

func robots(fields ...int32) search.Kind {
	if len(fields) == 0 {
		fields = []int32{search.IDField, 4, 5, 6, 7, 9}
	}
	return search.Kind{Type: "robot", Tenants: search.Every(), Readable: search.Every(), Fields: fields}
}

// find is what the unspecified mode answers for `text`, in order.
func find(t *testing.T, e search.Engine, text string, kinds ...search.Kind) []pdid.Id {
	t.Helper()
	if len(kinds) == 0 {
		kinds = []search.Kind{robots()}
	}
	cs, _, err := e.Find(t.Context(), search.Query{Text: search.Fold(text), Kinds: kinds, Limit: 50})
	require.NoError(t, err)
	out := []pdid.Id{}
	for _, c := range cs {
		out = append(out, c.ID)
	}
	return out
}

// TestKoreanIsFoundByItsWords: nori in the unspecified mode -- a compound
// written together found by a part, a word with a particle, part of a given
// name of two letters, and a name with a letter wrong.
func TestKoreanIsFoundByItsWords(t *testing.T) {
	x := require.New(t)
	e := made(t, deployment(t, "ko"), "s")
	tn := pdid.New(tenantDomain)
	chair, server, person, other := pdid.New(robotDomain), pdid.New(robotDomain), pdid.New(robotDomain), pdid.New(robotDomain)
	x.NoError(e.Write(t.Context(), []search.Op{
		search.Put(doc(chair, tn, at(1), name("회의실의자"))),
		search.Put(doc(server, tn, at(1), name("웹서버"))),
		search.Put(doc(person, tn, at(1), name("김민수"))),
		search.Put(doc(other, tn, at(1), name("책상"))),
	}))

	x.Equal([]pdid.Id{chair}, find(t, e, "의자"), "a compound by its part")
	x.Equal([]pdid.Id{server}, find(t, e, "서버"))
	x.Equal([]pdid.Id{chair}, find(t, e, "의자를"), "a word with a particle")
	x.Equal([]pdid.Id{person}, find(t, e, "민수"), "part of a given name of two letters")
	x.Equal([]pdid.Id{person}, find(t, e, "김민주"), "a name with a letter wrong")
	x.Equal([]pdid.Id{chair}, find(t, e, "회의실"))
	x.Empty(find(t, e, "의"), "one letter is matched by prefix only, not inside a word")
	x.Equal([]pdid.Id{chair}, find(t, e, "회"), "and is matched as a prefix")

	// The analyzer says the same, for an operator who asks why.
	ws, err := e.Analyze(t.Context(), "ko", "회의실의자")
	x.NoError(err)
	x.Subset(ws, []string{"회의실", "의자"})
	ws, err = e.Analyze(t.Context(), "ko_search", "의자를")
	x.NoError(err)
	x.Equal([]string{"의자"}, ws)
}

// TestTheOrderIsTiersThenIdentifiers: the whole value before every word,
// before a prefix, before a fragment; a name before long text at one tier;
// within one, the identifiers' order -- and nothing of another tenant's
// documents moves it.
func TestTheOrderIsTiersThenIdentifiers(t *testing.T) {
	x := require.New(t)
	e := made(t, deployment(t, "order"), "s")
	tn := pdid.New(tenantDomain)
	equal, words, begun, fragment, inDesc := pdid.New(robotDomain), pdid.New(robotDomain), pdid.New(robotDomain), pdid.New(robotDomain), pdid.New(robotDomain)
	x.NoError(e.Write(t.Context(), []search.Op{
		search.Put(doc(fragment, tn, at(1), name("bigpumpkin"))),
		search.Put(doc(begun, tn, at(1), name("pumpkins galore"))),
		search.Put(doc(words, tn, at(1), name("one pumpkin field"))),
		search.Put(doc(equal, tn, at(1), name("pumpkin"))),
		search.Put(doc(inDesc, tn, at(1), name("nothing"), desc("a pumpkin field"))),
	}))
	got := find(t, e, "pumpkin")
	x.Equal([]pdid.Id{equal, words, inDesc, begun, fragment}, got)

	// Many documents of another tenant holding the word, and none of the
	// caller's, change nothing of the caller's order: no term statistics.
	ops := []search.Op{}
	for range 50 {
		ops = append(ops, search.Put(doc(pdid.New(robotDomain), pdid.New(tenantDomain), at(1), name("one pumpkin"), desc("pumpkin"))))
	}
	x.NoError(e.Write(t.Context(), ops))
	k := robots()
	k.Tenants = search.Only(tn)
	x.Equal(got, find(t, e, "pumpkin", k))

	// Within a tier, by identifier.
	a, b := pdid.New(robotDomain), pdid.New(robotDomain)
	x.NoError(e.Write(t.Context(), []search.Op{search.Put(doc(b, tn, at(1), name("squash"))), search.Put(doc(a, tn, at(1), name("squash")))}))
	x.Equal([]pdid.Id{a, b}, find(t, e, "squash", k))
}

// recorder keeps the body of every request the adapter sends.
type recorder struct {
	mu   sync.Mutex
	rt   http.RoundTripper
	reqs []recorded
}

type recorded struct {
	Method, Path, Query string
	Body                []byte
}

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	var b []byte
	if req.Body != nil {
		b, _ = io.ReadAll(req.Body)
		req.Body = io.NopCloser(bytes.NewReader(b))
	}
	r.mu.Lock()
	r.reqs = append(r.reqs, recorded{req.Method, req.URL.Path, req.URL.RawQuery, b})
	r.mu.Unlock()
	return r.rt.RoundTrip(req)
}

func (r *recorder) take() []recorded {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.reqs
	r.reqs = nil
	return out
}

// recording is an engine of the test's whose requests `r` keeps.
func recording(t *testing.T) (*searchopensearch.Engine, *recorder) {
	t.Helper()
	r := &recorder{}
	c := opensearchtest.Config(t)
	c.Wrap = func(rt http.RoundTripper) http.RoundTripper { r.rt = rt; return r }
	return made(t, opensearchtest.New(t, c), "s"), r
}

// TestEveryConditionIsSentAsAFilter: what the cluster is asked carries each
// kind's type, tenants and readable rows as filters, and the text only over
// the fields the kind names; identifiers alone are asked back, and nothing is
// counted.
func TestEveryConditionIsSentAsAFilter(t *testing.T) {
	x := require.New(t)
	e, r := recording(t)
	tn, row := pdid.New(tenantDomain), pdid.New(robotDomain)
	k := robots(5)
	k.Tenants, k.Readable, k.Keys = search.Only(tn), search.Only(row), []string{"cad/file"}
	r.take()
	_, _, err := e.Find(t.Context(), search.Query{Text: "arm", Mode: search.Contains, Kinds: []search.Kind{k}, Limit: 7})
	x.NoError(err)

	reqs := r.take()
	x.Len(reqs, 1, "one request")
	var body struct {
		Size           int  `json:"size"`
		Source         bool `json:"_source"`
		TrackTotalHits bool `json:"track_total_hits"`
		Query          struct {
			Bool struct {
				Should []struct {
					Bool struct {
						Filter []map[string]any `json:"filter"`
						Must   []any            `json:"must"`
					} `json:"bool"`
				} `json:"should"`
			} `json:"bool"`
		} `json:"query"`
	}
	x.NoError(json.Unmarshal(reqs[0].Body, &body))
	x.Equal(8, body.Size, "the limit and one more")
	x.False(body.Source)
	x.False(body.TrackTotalHits)
	x.Len(body.Query.Bool.Should, 1)
	filter, _ := json.Marshal(body.Query.Bool.Should[0].Bool.Filter)
	x.JSONEq(`[
		{"term": {"type": {"value": "robot"}}},
		{"terms": {"tenant": ["`+search.ID(tn)+`"]}},
		{"ids": {"values": ["`+search.ID(row)+`"]}}
	]`, string(filter))
	must, _ := json.Marshal(body.Query.Bool.Should[0].Bool.Must)
	x.NotContains(string(must), "tenant")
	x.NotContains(string(must), `"ids"`)
	x.Contains(string(must), `"f5.gram"`)
	x.Contains(string(must), `"m5.k":["cad/file"]`)
	for _, f := range []string{"f4", "f6", "f7", `"id`} {
		x.NotContains(string(must), f, "a field the kind does not name")
	}
}

// TestFiveThousandIdentifiersAreOneFilter: a relationship engine can answer
// thousands of readable rows, and they are one `ids` filter in one request,
// which the cluster takes and holds.
func TestFiveThousandIdentifiersAreOneFilter(t *testing.T) {
	x := require.New(t)
	e, r := recording(t)
	tn := pdid.New(tenantDomain)
	readable := make([]pdid.Id, 0, 5000)
	ops := []search.Op{}
	for i := range 6000 {
		id := pdid.New(robotDomain)
		if i%6 != 0 {
			readable = append(readable, id)
		}
		ops = append(ops, search.Put(doc(id, tn, at(1), name("same"))))
	}
	x.Len(readable, 5000)
	for part := range slices.Chunk(ops, 500) {
		x.NoError(e.Write(t.Context(), part))
	}
	r.take()

	k := robots(5)
	k.Readable = search.Only(readable...)
	cs, more, err := e.Find(t.Context(), search.Query{Text: "same", Mode: search.Exact, Kinds: []search.Kind{k}, Limit: 1000})
	x.NoError(err)
	x.True(more)
	x.Len(cs, 1000)
	for _, c := range cs {
		x.True(slices.Contains(readable, c.ID))
	}
	reqs := r.take()
	x.Len(reqs, 1)
	t.Logf("a search of 5000 readable identifiers is %d bytes", len(reqs[0].Body))
	x.Less(len(reqs[0].Body), 300_000)
}

// TestARemovalOutlivesOpenSearchsDeleteWindow: a put older than a removal,
// landing after OpenSearch would have forgotten a delete -- `gc_deletes`,
// which these indexes set to the least there is -- is still dropped: a removal is a
// document, not a delete.
func TestARemovalOutlivesOpenSearchsDeleteWindow(t *testing.T) {
	x := require.New(t)
	e := made(t, deployment(t, "gc"), "s")
	id, tn := pdid.New(robotDomain), pdid.New(tenantDomain)
	x.NoError(e.Write(t.Context(), []search.Op{search.Put(doc(id, tn, at(1), name("ghost")))}))
	x.NoError(e.Write(t.Context(), []search.Op{search.Remove("robot", id, at(3))}))
	time.Sleep(2 * time.Second)
	x.NoError(e.Write(t.Context(), []search.Op{search.Put(doc(id, tn, at(2), name("ghost")))}))
	x.Empty(find(t, e, "ghost"))
}

// afterDeletes calls `then`, once, as the cluster answers the search that
// follows the next bulk of deletes an engine sends -- RemoveTenant's, the only
// bulk sent with `refresh=true`, and the search that finds nothing more of
// the tenant, after which RemoveTenant asks nothing -- and before the engine
// reads the answer.
type afterDeletes struct {
	rt      http.RoundTripper
	mu      sync.Mutex
	deleted bool
	then    func()
}

func (a *afterDeletes) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := a.rt.RoundTrip(req)
	if err != nil {
		return res, err
	}
	a.mu.Lock()
	var f func()
	switch {
	case strings.HasSuffix(req.URL.Path, "/_bulk") && req.URL.Query().Get("refresh") == "true":
		a.deleted = true
	case a.deleted && strings.HasSuffix(req.URL.Path, "/_search"):
		f, a.then, a.deleted = a.then, nil, false
	}
	a.mu.Unlock()
	if f != nil {
		f()
	}
	return res, err
}

// TestATenantPutBackTheMomentItWasTakenOutIsFound: the contract's
// ATenantPutBackAtOnceIsFound with the put as soon as a caller could send it
// -- by another process, as the cluster answers RemoveTenant's last request,
// a moment after its deletes. A delete's version is remembered while the
// node's clock has not moved on by `gc_deletes`, and the clock moves every 200
// milliseconds: a put in that tick older than the delete was refused, so a
// client close to the node lost the rows it put back, and one far from it did
// not.
func TestATenantPutBackTheMomentItWasTakenOutIsFound(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	c := opensearchtest.Config(t)
	a := &afterDeletes{}
	wrapped := c
	wrapped.Wrap = func(rt http.RoundTripper) http.RoundTripper { a.rt = rt; return a }
	e := made(t, opensearchtest.New(t, wrapped), "s")
	two := opensearchtest.New(t, c)
	for i := range 10 {
		id, tn := pdid.New(robotDomain), pdid.New(tenantDomain)
		x.NoError(e.Write(ctx, []search.Op{search.Put(doc(id, tn, at(1), name("gone")))}))
		x.NoError(e.Write(ctx, []search.Op{search.Remove("robot", id, at(2))}))
		back := fmt.Sprintf("back%d", i)
		a.mu.Lock()
		a.then = func() {
			x.NoError(two.Write(ctx, []search.Op{search.Put(doc(id, tn, at(1), name(back)))}))
		}
		a.mu.Unlock()
		x.NoError(e.RemoveTenant(ctx, tn))
		cs, _, err := e.Find(ctx, search.Query{Text: back, Mode: search.Exact, Kinds: []search.Kind{robots(5)}, Limit: 10})
		x.NoError(err)
		x.Equal([]search.Candidate{{Type: "robot", ID: id}}, cs, "row %d", i)
	}
}

// TestVersionsKeepTheirOrder: a version is microseconds since the start of
// year one, the zero time 0, and order is kept to the microsecond.
func TestVersionsKeepTheirOrder(t *testing.T) {
	x := require.New(t)
	v, err := searchopensearch.Version(time.Time{})
	x.NoError(err)
	x.Zero(v)
	a, err := searchopensearch.Version(t0)
	x.NoError(err)
	b, err := searchopensearch.Version(t0.Add(time.Microsecond))
	x.NoError(err)
	x.Equal(a+1, b)
	c, err := searchopensearch.Version(time.Date(9999, 12, 31, 23, 59, 59, 999999000, time.UTC))
	x.NoError(err)
	x.Greater(c, b)
	_, err = searchopensearch.Version(time.Time{}.Add(-time.Microsecond))
	x.Error(err)
}

// TestTheZeroVersionIsAVersion: a document of the zero time is written, and
// any later one replaces it.
func TestTheZeroVersionIsAVersion(t *testing.T) {
	x := require.New(t)
	e := made(t, deployment(t, "zero"), "s")
	id, tn := pdid.New(robotDomain), pdid.New(tenantDomain)
	x.NoError(e.Write(t.Context(), []search.Op{search.Put(doc(id, tn, time.Time{}, name("zero")))}))
	x.Equal([]pdid.Id{id}, find(t, e, "zero"))
	x.NoError(e.Write(t.Context(), []search.Op{search.Put(doc(id, tn, at(1), name("one")))}))
	x.Empty(find(t, e, "zero"))
}

// TestAnIndexOfAnotherMappingIsAnotherShape: an index made by a build whose
// mapping is not this one's says a shape that is not the one it was made for,
// so that payday makes it again.
func TestAnIndexOfAnotherMappingIsAnotherShape(t *testing.T) {
	x := require.New(t)
	e := made(t, deployment(t, "mapping"), "1-abcd")
	st, err := e.IndexState(t.Context())
	x.NoError(err)
	x.Equal("1-abcd", st.Shape)
	x.NoError(e.MadeWithMapping(t.Context(), searchopensearch.MappingVersion-1))
	st, err = e.IndexState(t.Context())
	x.NoError(err)
	x.True(st.Exists)
	x.NotEqual("1-abcd", st.Shape)
}

// TestANodeThatDoesNotAnswerIsPassedOver: of two nodes, one not there, every
// request reaches the other.
func TestANodeThatDoesNotAnswerIsPassedOver(t *testing.T) {
	x := require.New(t)
	c := opensearchtest.Config(t)
	c.Addrs = append([]string{"https://127.0.0.1:1"}, c.Addrs...)
	e := made(t, opensearchtest.New(t, c), "s")
	id := pdid.New(robotDomain)
	x.NoError(e.Write(t.Context(), []search.Op{search.Put(doc(id, pdid.New(tenantDomain), at(1), name("passed")))}))
	x.Equal([]pdid.Id{id}, find(t, e, "passed"))
}

// TestAClusterThatIsNotThereIsAnError: every call answers an error, and a
// search's is not "no index".
func TestAClusterThatIsNotThereIsAnError(t *testing.T) {
	x := require.New(t)
	e, err := searchopensearch.New(searchopensearch.Config{Addrs: []string{"http://127.0.0.1:1"}, Index: "app"})
	x.NoError(err)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, _, err = e.Find(ctx, search.Query{Text: "a", Kinds: []search.Kind{robots()}, Limit: 1})
	x.Error(err)
	x.False(errors.Is(err, search.ErrNoIndex))
	x.Error(e.Write(ctx, []search.Op{search.Put(doc(pdid.New(robotDomain), pdid.New(tenantDomain), at(1), name("x")))}))
	_, err = e.IndexState(ctx)
	x.Error(err)
	_, err = searchopensearch.Open(ctx, searchopensearch.Config{Addrs: []string{"http://127.0.0.1:1"}, Index: "app"})
	x.Error(err)
}
