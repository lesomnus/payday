package pdtest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/search"
)

// SearchEngine is a search engine for a test: a [search.Engine] that keeps the
// documents it is written and answers from them, keeps every write and query
// it was handed, and can be told to lie and to fail.
//
//	e := pdtest.NewSearchEngine(t)
//	x.NoError(e.Write(ctx, []search.Op{search.Put(doc)}))
//	hits, more, err := e.Find(ctx, search.Query{Text: "arm", Kinds: kinds, Limit: 10})
//
// It is not [Engine], which is a relationship engine.
//
// Until it is told otherwise it is an honest engine, and answers as the
// contract on [search.Engine] says one must: of a row it keeps what the newest
// version wrote, a removal's included, and dropping an older write is not an
// error. A query is answered by [search.Line.Match] over each document's
// lines, held to every condition of each [search.Kind] -- the tenants, the
// readable rows, the fields, the keys -- and to the limit, with `more` true
// exactly when it left a match out. Its order is the better [search.Degree]
// first; of one degree, the order of the kinds in the query, then the
// identifier's bytes, which for identifiers payday minted is the order they
// were made in.
//
// The lies are what a test of the caller needs to say "whatever the engine
// answers, a row the caller may not read is not shown": a candidate that is no
// row at all ([SearchEngine.Invent]), rows of every tenant
// ([SearchEngine.IgnoreTenants]), rows the caller may not read
// ([SearchEngine.IgnoreReadable]), rows that do not match
// ([SearchEngine.IgnoreText]), a `more` that is wrong ([SearchEngine.FlipMore]),
// more than the limit ([SearchEngine.IgnoreLimit]), and, for anything those do
// not say, an answer of the test's own ([SearchEngine.FindWith]).
// [SearchEngine.Honest] takes them all back.
//
// It is safe to use from many goroutines.
type SearchEngine struct {
	mu sync.Mutex

	held map[heldKey]held

	invented       []search.Candidate
	ignoreTenants  bool
	ignoreReadable bool
	ignoreText     bool
	ignoreLimit    bool
	flipMore       bool
	findWith       func(search.Query) ([]search.Candidate, bool)

	write, find faults

	ops     []search.Op
	queries []search.Query
	tenants []pdid.Id

	tb   testing.TB
	done bool // the test has finished: it can no longer be failed
}

type heldKey struct {
	typ string
	id  pdid.Id
}

// held is what it keeps of one row: its document, or that it was removed, and
// the version of the write that left it so. A removal keeps the tenant of the
// document it removed, when it held one.
type held struct {
	doc     search.Doc
	removed bool
}

// faults is how one of its two methods fails.
type faults struct {
	before func(context.Context) error
	err    error
	panic  any
	delay  time.Duration
}

// NewSearchEngine is an honest engine that holds nothing and has been asked
// nothing, for the test `tb`.
//
// It takes the test for one thing: to fail it, saying why, when it is handed
// what the contract says no caller hands an engine ([ErrSearchMisused]) -- a
// write the caller would log and retry, or a query whose error the caller
// would answer Unavailable, carry the reason to nobody. After the test has
// ended that answer is the error alone.
func NewSearchEngine(tb testing.TB) *SearchEngine {
	e := &SearchEngine{tb: tb, held: map[heldKey]held{}}
	if tb != nil {
		tb.Cleanup(func() {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.done = true
		})
	}
	return e
}

// ErrSearchMisused is what it answers a write or a query the contract on
// [search.Engine] says a caller never makes -- a document with no type or no
// identifier, a line that is not folded or a field that is no field, an
// identifier's line that is not [search.ID] of the document's identifier, a
// query whose text is not folded or whose limit is less than zero. The test
// is failed beside it, saying which.
var ErrSearchMisused = errors.New("pdtest: the search engine was handed what no caller hands one")

// Invent makes every Find answer `cs` too, first, as candidates of rows that
// are nowhere -- or of rows it holds that the query did not let through.
func (e *SearchEngine) Invent(cs ...search.Candidate) *SearchEngine {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.invented = append(e.invented, cs...)
	return e
}

// IgnoreTenants makes it answer the rows of every tenant, as if each kind's
// Tenants were [search.Every].
func (e *SearchEngine) IgnoreTenants() *SearchEngine {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ignoreTenants = true
	return e
}

// IgnoreReadable makes it answer rows the query does not say may be read, as
// if each kind's Readable were [search.Every].
func (e *SearchEngine) IgnoreReadable() *SearchEngine {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ignoreReadable = true
	return e
}

// IgnoreText makes it answer, after the rows that match, the rows the other
// conditions let through that do not match at all.
func (e *SearchEngine) IgnoreText() *SearchEngine {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ignoreText = true
	return e
}

// FlipMore makes it answer `more` as the opposite of what is so: that there
// were more when there were none, and none when there were.
func (e *SearchEngine) FlipMore() *SearchEngine {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.flipMore = true
	return e
}

// IgnoreLimit makes it answer every candidate, however many the limit says,
// and that there were no more.
func (e *SearchEngine) IgnoreLimit() *SearchEngine {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ignoreLimit = true
	return e
}

// FindWith answers every Find with `f` instead of what it holds -- the lie a
// test writes itself; nil goes back to what it holds. The other lies do not
// touch what `f` answers; failures still come first. It is called with the
// engine's lock held and must not call the engine.
func (e *SearchEngine) FindWith(f func(search.Query) (hits []search.Candidate, more bool)) *SearchEngine {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.findWith = f
	return e
}

// Honest takes back every lie it was told, the function included. What it
// holds, what it was handed and how it fails are kept.
func (e *SearchEngine) Honest() *SearchEngine {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.invented = nil
	e.ignoreTenants, e.ignoreReadable, e.ignoreText, e.ignoreLimit, e.flipMore = false, false, false, false, false
	e.findWith = nil
	return e
}

// SearchFaults is how one of a [SearchEngine]'s two methods fails:
// [SearchEngine.OnWrite] or [SearchEngine.OnFind]. Each method answers the
// engine, so a test goes on telling it what to do.
type SearchFaults struct {
	e    *SearchEngine
	find bool
}

// OnWrite is how every Write fails, apart from Find: an engine that takes no
// writes while it answers from what it held, as one does whose writes queue up
// behind a full disk.
func (e *SearchEngine) OnWrite() SearchFaults { return SearchFaults{e: e} }

// OnFind is how every Find fails, apart from Write.
func (e *SearchEngine) OnFind() SearchFaults { return SearchFaults{e: e, find: true} }

func (f SearchFaults) set(do func(*faults)) *SearchEngine {
	f.e.mu.Lock()
	defer f.e.mu.Unlock()
	if f.find {
		do(&f.e.find)
	} else {
		do(&f.e.write)
	}
	return f.e
}

// Fail makes every call answer `err`; nil stops it.
func (f SearchFaults) Fail(err error) *SearchEngine {
	return f.set(func(v *faults) { v.err = err })
}

// Panic makes every call panic with `v`; nil stops it.
func (f SearchFaults) Panic(v any) *SearchEngine {
	return f.set(func(x *faults) { x.panic = v })
}

// Delay makes every call take `d` before it answers, or end with the context,
// as an adapter that honours cancellation does; zero stops it.
func (f SearchFaults) Delay(d time.Duration) *SearchEngine {
	return f.set(func(v *faults) { v.delay = d })
}

// Before is called first by every call, after what it was handed is recorded
// and with no lock held, and a non-nil error is the answer: how a test holds
// the engine, or makes one that ignores cancellation. Nil takes it away.
func (f SearchFaults) Before(fn func(context.Context) error) *SearchEngine {
	return f.set(func(v *faults) { v.before = fn })
}

// Heal takes away every failure of these calls.
func (f SearchFaults) Heal() *SearchEngine {
	return f.set(func(v *faults) { *v = faults{} })
}

// Fail makes every Write and every Find answer `err`; nil stops it.
func (e *SearchEngine) Fail(err error) *SearchEngine {
	e.OnWrite().Fail(err)
	return e.OnFind().Fail(err)
}

// Panic makes every Write and every Find panic with `v`; nil stops it.
func (e *SearchEngine) Panic(v any) *SearchEngine {
	e.OnWrite().Panic(v)
	return e.OnFind().Panic(v)
}

// Delay makes every Write and every Find take `d`, or end with the context;
// zero stops it.
func (e *SearchEngine) Delay(d time.Duration) *SearchEngine {
	e.OnWrite().Delay(d)
	return e.OnFind().Delay(d)
}

// Before is [SearchFaults.Before] of every Write and every Find.
func (e *SearchEngine) Before(f func(context.Context) error) *SearchEngine {
	e.OnWrite().Before(f)
	return e.OnFind().Before(f)
}

// Heal takes away every failure of both methods. Lies are not failures; see
// [SearchEngine.Honest].
func (e *SearchEngine) Heal() *SearchEngine {
	e.OnWrite().Heal()
	return e.OnFind().Heal()
}

// Write records `ops` and, unless it was told to fail, applies them in order,
// each that is not older than what it holds of its row. A misused op fails the
// test, and none of `ops` is applied.
func (e *SearchEngine) Write(ctx context.Context, ops []search.Op) error {
	e.mu.Lock()
	for _, op := range ops {
		op.Doc = cloneDoc(op.Doc)
		e.ops = append(e.ops, op)
	}
	e.mu.Unlock()
	for i, op := range ops {
		if why := misusedOp(op); why != "" {
			return e.misused(fmt.Sprintf("op %d of %d, of %s %s: %s", i, len(ops), op.Doc.Type, op.Doc.ID, why))
		}
	}
	if err := e.failing(ctx, false); err != nil {
		return err
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	for _, op := range ops {
		k := heldKey{op.Doc.Type, op.Doc.ID}
		if h, ok := e.held[k]; ok && op.Doc.Version.Before(h.doc.Version) {
			continue
		}
		if op.Remove {
			// The tenant of what it removed is kept with the removal, for
			// RemoveTenant to forget the removal with the tenant.
			e.held[k] = held{doc: search.Doc{Type: op.Doc.Type, ID: op.Doc.ID, Tenant: e.held[k].doc.Tenant, Version: op.Doc.Version}, removed: true}
			continue
		}
		e.held[k] = held{doc: cloneDoc(op.Doc)}
	}
	return nil
}

func misusedOp(op search.Op) string {
	d := op.Doc
	switch {
	case d.Type == "":
		return "no type"
	case d.ID.IsZero():
		return "no identifier"
	case op.Remove:
		return ""
	}
	for _, l := range d.Lines {
		switch {
		case l.Field <= 0:
			return fmt.Sprintf("a line at field %d, which is no field", l.Field)
		case l.Field == search.IDField && (l.Key != "" || l.Text != search.ID(d.ID)):
			return fmt.Sprintf("the identifier's line holds %q, not %q", l.Text, search.ID(d.ID))
		case search.Fold(l.Text) != l.Text:
			return fmt.Sprintf("field %d holds %q, which is not folded", l.Field, l.Text)
		}
	}
	return ""
}

// Find records `q` and, unless it was told to fail, answers it: from what it
// holds, as told to lie, or as [SearchEngine.FindWith] says.
func (e *SearchEngine) Find(ctx context.Context, q search.Query) ([]search.Candidate, bool, error) {
	e.mu.Lock()
	e.queries = append(e.queries, cloneQuery(q))
	e.mu.Unlock()
	switch {
	case search.Fold(q.Text) != q.Text:
		return nil, false, e.misused(fmt.Sprintf("the query %q is not folded", q.Text))
	case q.Limit < 0:
		return nil, false, e.misused(fmt.Sprintf("the limit is %d", q.Limit))
	}
	if err := e.failing(ctx, true); err != nil {
		return nil, false, err
	}

	// Outside the lock: the function is the test's, and one that reads what
	// the engine holds ([SearchEngine.Docs]) to make its answer would wait on
	// itself.
	e.mu.Lock()
	with := e.findWith
	e.mu.Unlock()
	if with != nil {
		hits, more := with(cloneQuery(q))
		return slices.Clone(hits), more, nil
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	type hit struct {
		c   search.Candidate
		deg search.Degree
	}
	keys := make([]heldKey, 0, len(e.held))
	for k := range e.held {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b heldKey) int { return slices.Compare(a.id[:], b.id[:]) })

	found := []hit{}
	seen := map[heldKey]bool{}
	for _, kind := range q.Kinds {
		for _, k := range keys {
			h := e.held[k]
			if k.typ != kind.Type || h.removed || seen[k] {
				continue
			}
			if !e.ignoreTenants && !kind.Tenants.Has(h.doc.Tenant) {
				continue
			}
			if !e.ignoreReadable && !kind.Readable.Has(h.doc.ID) {
				continue
			}
			deg := matched(h.doc, kind, q)
			if deg == search.Missed && !e.ignoreText {
				continue
			}
			seen[k] = true
			found = append(found, hit{search.Candidate{Type: k.typ, ID: k.id}, deg})
		}
	}
	// Stable, so that of one degree the kinds' order and then the
	// identifiers' stand.
	slices.SortStableFunc(found, func(a, b hit) int { return int(b.deg) - int(a.deg) })

	hits := slices.Clone(e.invented)
	for _, v := range found {
		hits = append(hits, v.c)
	}
	more := false
	if !e.ignoreLimit && len(hits) > q.Limit {
		hits, more = hits[:q.Limit], true
	}
	if e.flipMore {
		more = !more
	}
	return hits, more, nil
}

// matched is the best degree of the lines of `d` that `k` lets a query match:
// those of the fields it names, and of a map field only the keys it names, or
// every key when it names none.
func matched(d search.Doc, k search.Kind, q search.Query) search.Degree {
	best := search.Missed
	for _, l := range d.Lines {
		if !slices.Contains(k.Fields, l.Field) {
			continue
		}
		if l.Key != "" && len(k.Keys) > 0 && !slices.Contains(k.Keys, l.Key) {
			continue
		}
		best = max(best, l.Match(q.Mode, q.Text))
	}
	return best
}

// misused fails the test with `why`, when it still can, and answers
// [ErrSearchMisused] with it.
func (e *SearchEngine) misused(why string) error {
	err := fmt.Errorf("%w: %s", ErrSearchMisused, why)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.tb != nil && !e.done {
		e.tb.Error(err)
	}
	return err
}

// failing is the failure of Write, or of Find, it was told to answer with.
func (e *SearchEngine) failing(ctx context.Context, find bool) error {
	e.mu.Lock()
	f := e.write
	if find {
		f = e.find
	}
	e.mu.Unlock()

	if f.before != nil {
		if err := f.before(ctx); err != nil {
			return err
		}
	}
	if f.panic != nil {
		panic(f.panic)
	}
	if f.delay > 0 {
		t := time.NewTimer(f.delay)
		defer t.Stop()
		select {
		case <-t.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return f.err
}

// RemoveTenant takes out every document of `tenant`, and forgets every
// removal of a row it held a document of in it: what it held of the tenant is
// gone, as [search.TenantRemover] says. It is recorded, and fails as Write
// does ([SearchEngine.OnWrite]).
//
// A test of an engine that cannot do it hides it:
//
//	var engine search.Engine = struct{ search.Engine }{e}
func (e *SearchEngine) RemoveTenant(ctx context.Context, tenant pdid.Id) error {
	e.mu.Lock()
	e.tenants = append(e.tenants, tenant)
	e.mu.Unlock()
	if err := e.failing(ctx, false); err != nil {
		return err
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	for k, h := range e.held {
		if h.doc.Tenant == tenant {
			delete(e.held, k)
		}
	}
	return nil
}

// RemovedTenants is every tenant [SearchEngine.RemoveTenant] was handed, in
// order, done or not.
func (e *SearchEngine) RemovedTenants() []pdid.Id {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.tenants)
}

// Docs is every document it holds now, by type and then identifier: what an
// index would answer from.
func (e *SearchEngine) Docs() []search.Doc {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := []search.Doc{}
	for _, h := range e.held {
		if !h.removed {
			out = append(out, cloneDoc(h.doc))
		}
	}
	slices.SortFunc(out, func(a, b search.Doc) int {
		if c := strings.Compare(a.Type, b.Type); c != 0 {
			return c
		}
		return slices.Compare(a.ID[:], b.ID[:])
	})
	return out
}

// Doc is the document it holds of row `id` of `typ`, and whether it holds one;
// a row removed it holds none of.
func (e *SearchEngine) Doc(typ string, id pdid.Id) (search.Doc, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	h, ok := e.held[heldKey{typ, id}]
	if !ok || h.removed {
		return search.Doc{}, false
	}
	return cloneDoc(h.doc), true
}

// Clear forgets every document it holds and every removal, as an index lost
// and made again empty does. What it was handed is kept.
func (e *SearchEngine) Clear() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.held = map[heldKey]held{}
}

// Ops is every op it was handed since it was made or [SearchEngine.Reset], in
// order, applied or not.
func (e *SearchEngine) Ops() []search.Op {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.ops)
}

// Queries is every query it was asked since it was made or
// [SearchEngine.Reset], in order, answered or not.
func (e *SearchEngine) Queries() []search.Query {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.queries)
}

// TakeOps is every op handed since the last TakeOps or [SearchEngine.Reset],
// which it forgets: what one step of a test wrote. The queries are kept.
func (e *SearchEngine) TakeOps() []search.Op {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := e.ops
	e.ops = nil
	return out
}

// TakeQueries is [SearchEngine.TakeOps] of the queries.
func (e *SearchEngine) TakeQueries() []search.Query {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := e.queries
	e.queries = nil
	return out
}

// Reset forgets what it was handed, ops, queries and tenants alike. What it
// holds and what it was told are kept.
func (e *SearchEngine) Reset() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ops, e.queries, e.tenants = nil, nil, nil
}

func cloneDoc(d search.Doc) search.Doc {
	d.Lines = slices.Clone(d.Lines)
	return d
}

func cloneQuery(q search.Query) search.Query {
	q.Kinds = slices.Clone(q.Kinds)
	for i, k := range q.Kinds {
		k.Tenants.IDs = slices.Clone(k.Tenants.IDs)
		k.Readable.IDs = slices.Clone(k.Readable.IDs)
		k.Fields = slices.Clone(k.Fields)
		k.Keys = slices.Clone(k.Keys)
		q.Kinds[i] = k
	}
	return q
}

var (
	_ search.Engine        = (*SearchEngine)(nil)
	_ search.TenantRemover = (*SearchEngine)(nil)
)
