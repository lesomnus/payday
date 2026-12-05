package searchopensearch_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/search"
	"github.com/lesomnus/payday/search/searchopensearch"
	"github.com/lesomnus/payday/search/searchopensearch/opensearchtest"
)

// What a request of the cluster's that fails, or is answered late, leaves
// when it is one of a reindex's: a generation left with what it holds, an
// alias moved after its answer was lost, an alias given after the index was
// put out.

// script is a transport a test tells what to do with the next request of a
// kind, once each: lose it -- not sent, its body kept, the client told the
// connection failed -- or call a function before it is sent.
type script struct {
	rt http.RoundTripper

	mu       sync.Mutex
	lose     func(*http.Request) bool
	lost     []byte
	holdWhen func(*http.Request) bool
	held     func()
}

func (s *script) RoundTrip(req *http.Request) (*http.Response, error) {
	s.mu.Lock()
	lose := s.lose != nil && s.lose(req)
	if lose {
		s.lose = nil
	}
	var held func()
	if s.holdWhen != nil && s.holdWhen(req) {
		held, s.held, s.holdWhen = s.held, nil, nil
	}
	s.mu.Unlock()
	if lose {
		if req.Body != nil {
			b, _ := io.ReadAll(req.Body)
			s.mu.Lock()
			s.lost = b
			s.mu.Unlock()
		}
		return nil, errors.New("the answer was lost")
	}
	if held != nil {
		held()
	}
	return s.rt.RoundTrip(req)
}

func (s *script) loseNext(f func(*http.Request) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lose = f
}

func (s *script) holdNext(when func(*http.Request) bool, f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.holdWhen, s.held = when, f
}

func deleting(r *http.Request) bool { return r.Method == http.MethodDelete }
func aliasing(r *http.Request) bool { return r.Method == http.MethodPost && r.URL.Path == "/_aliases" }
func notListing(r *http.Request) bool {
	return !(r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/_alias"))
}

// logged keeps what an engine says in its log.
type logged struct {
	mu   sync.Mutex
	msgs []string
}

func (l *logged) Enabled(context.Context, slog.Level) bool { return true }
func (l *logged) WithAttrs([]slog.Attr) slog.Handler       { return l }
func (l *logged) WithGroup(string) slog.Handler            { return l }
func (l *logged) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.msgs = append(l.msgs, r.Message)
	return nil
}

func (l *logged) said() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.msgs)
}

// scripted is an engine of the test's whose requests `s` is told about, and
// whose log `l` keeps, with its configuration.
func scripted(t *testing.T) (*searchopensearch.Engine, *script, *logged, searchopensearch.Config) {
	t.Helper()
	s, l := &script{}, &logged{}
	c := opensearchtest.Config(t)
	c.Wrap = func(rt http.RoundTripper) http.RoundTripper { s.rt = rt; return s }
	c.Log = slog.New(l)
	return opensearchtest.New(t, c), s, l, c
}

// TestAGenerationASwapCouldNotRemoveIsSaidAndRemovedAfter: the old
// generation's removal after a Swap fails -- the node blinked -- and the Swap
// is still a success, since the new one answers; what is left, with what it
// holds, is said in the log, and the next IndexState -- which the loop and
// `search status` ask -- removes it rather than answer it as a fill that
// stopped, which would hold every removal's second write until a reindex.
func TestAGenerationASwapCouldNotRemoveIsSaidAndRemovedAfter(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	e, s, l, _ := scripted(t)
	made(t, e, "s1")
	x.NoError(e.Write(ctx, []search.Op{search.Put(doc(pdid.New(robotDomain), pdid.New(tenantDomain), at(1), name("old")))}))
	f, err := e.Begin(ctx, "s2")
	x.NoError(err)
	x.NoError(f.Write(ctx, []search.Op{search.Put(doc(pdid.New(robotDomain), pdid.New(tenantDomain), at(1), name("new")))}))

	s.loseNext(deleting)
	x.NoError(f.Swap(ctx))
	x.Len(l.said(), 1)
	x.Contains(l.said()[0], "left behind")
	gens, err := e.Indexes(ctx)
	x.NoError(err)
	x.Len(gens, 2, "the generation put out is there, with what it holds")

	st, err := e.IndexState(ctx)
	x.NoError(err)
	x.Equal(search.IndexState{Exists: true, Shape: "s2"}, st, "and is no fill")
	gens, err = e.Indexes(ctx)
	x.NoError(err)
	x.Len(gens, 1, "removed")
}

// TestALateSwapAndAnAbandonLeaveAnIndexAnswering: a Swap's request of aliases
// whose answer is lost, so that the Swap lists the aliases, finds the old
// generation answering and answers an error -- and which the cluster applies
// only after the Abandon that follows has listed the same, before it removes
// anything. Something answers after: the generation swapped in, which the
// Abandon then leaves. (An Abandon that deleted the generation it listed
// deleted the one answering.)
func TestALateSwapAndAnAbandonLeaveAnIndexAnswering(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	e, s, _, c := scripted(t)
	made(t, e, "s1")
	tn := pdid.New(tenantDomain)
	x.NoError(e.Write(ctx, []search.Op{search.Put(doc(pdid.New(robotDomain), tn, at(1), name("old")))}))
	f, err := e.Begin(ctx, "s2")
	x.NoError(err)
	filled := pdid.New(robotDomain)
	x.NoError(f.Write(ctx, []search.Op{search.Put(doc(filled, tn, at(1), name("new")))}))

	s.loseNext(aliasing)
	x.Error(f.Swap(ctx), "the swap's answer lost, and the old generation answering as far as it can tell")

	// The lost request, applied as the Abandon has listed and acts next.
	late := func() {
		s.mu.Lock()
		body := s.lost
		s.mu.Unlock()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Addrs[0]+"/_aliases", bytes.NewReader(body))
		x.NoError(err)
		req.Header.Set("Content-Type", "application/json")
		req.SetBasicAuth(c.Username, c.Password)
		res, err := s.rt.RoundTrip(req)
		x.NoError(err)
		res.Body.Close()
		x.Equal(http.StatusOK, res.StatusCode, "the swap applied, late")
	}
	s.holdNext(notListing, late)
	x.NoError(f.Abandon(ctx))

	x.Equal([]pdid.Id{filled}, find(t, e, "new"), "the generation swapped in answers")
	st, err := e.IndexState(ctx)
	x.NoError(err)
	x.Equal(search.IndexState{Exists: true, Shape: "s2"}, st)
}

// TestAnIndexPutOutIsNotGivenTheAliasesOfOneThatAnswers: a Write lists the
// generation that answers, one of whose indexes has not got its aliases yet,
// and is held before it gives them; meanwhile a Swap puts the generation out
// and could not remove it. The Write gives nothing: the index put out does
// not answer beside the one swapped in, with what it held.
func TestAnIndexPutOutIsNotGivenTheAliasesOfOneThatAnswers(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	e, s, _, _ := scripted(t)
	made(t, e, "s1")
	tn := pdid.New(tenantDomain)
	stale := pdid.New(robotDomain)
	m := doc(stale, tn, at(1), name("stale"))
	m.Type = "machine"
	x.NoError(e.Write(ctx, []search.Op{search.Put(doc(pdid.New(robotDomain), tn, at(1), name("r"))), search.Put(m)}))
	x.NoError(e.Unaliased(ctx, "machine"))
	f, err := e.Begin(ctx, "s2")
	x.NoError(err)

	s.holdNext(notListing, func() {
		s.loseNext(deleting)
		x.NoError(f.Swap(ctx))
	})
	x.NoError(e.Write(ctx, []search.Op{search.Put(doc(pdid.New(robotDomain), tn, at(2), name("held")))}))

	machines := search.Kind{Type: "machine", Tenants: search.Every(), Readable: search.Every(), Fields: []int32{5}}
	cs, _, err := e.Find(ctx, search.Query{Text: "stale", Mode: search.Exact, Kinds: []search.Kind{machines}, Limit: 10})
	x.NoError(err)
	x.Empty(cs, "what the generation put out held does not answer")
}
