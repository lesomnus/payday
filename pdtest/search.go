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
// # Its indexes
//
// It keeps an index that answers, as a deployment's engine does once one has
// been made, and implements every ability `search` asks for beside Engine:
// [search.TenantRemover], [search.Reindexer] -- a second index begun beside
// the first ([SearchEngine.Begin]), written to by every Write and RemoveTenant
// that begins after it alongside the first, and by its [search.Fill] alone,
// and swapped in for it at once or abandoned, each Fill acting on its own
// index only --
// [search.Counter] and [search.IndexRemover]. It starts with an index made for
// no shape at all, "", so a loop told a shape makes it again as it starts; a
// test says what it was made for ([SearchEngine.Made]), or that there is none
// ([SearchEngine.RemoveIndexes]), after which Find answers [search.ErrNoIndex]
// and Write writes nothing. Find answers from the index that answers, and
// never from one being filled. A test of an engine without these hides them:
//
//	var engine search.Engine = struct{ search.Engine }{e}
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

	// answering is the index Find answers from, nil for none; filling is the
	// one a fill is writing, nil for none.
	answering *searchIndex
	filling   *searchIndex

	invented       []search.Candidate
	ignoreTenants  bool
	ignoreReadable bool
	ignoreText     bool
	ignoreLimit    bool
	flipMore       bool
	findWith       func(search.Query) ([]search.Candidate, bool)

	write, find, fill faults

	ops     []search.Op
	queries []search.Query
	tenants []pdid.Id
	begun   int

	tb   testing.TB
	done bool // the test has finished: it can no longer be failed
}

// searchIndex is one index: what it was made for, and what it holds.
type searchIndex struct {
	shape string
	held  map[heldKey]held
}

func newSearchIndex(shape string) *searchIndex {
	return &searchIndex{shape: shape, held: map[heldKey]held{}}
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
	e := &SearchEngine{tb: tb, answering: newSearchIndex("")}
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

// SearchFaults is how a kind of a [SearchEngine]'s calls fails:
// [SearchEngine.OnWrite], [SearchEngine.OnFind] or [SearchEngine.OnFill]. Each
// method answers the engine, so a test goes on telling it what to do.
type SearchFaults struct {
	e *SearchEngine
	f func(*SearchEngine) *faults
}

// OnWrite is how every Write fails, apart from Find: an engine that takes no
// writes while it answers from what it held, as one does whose writes queue up
// behind a full disk.
//
// RemoveTenant and RemoveIndexes fail as Write does.
func (e *SearchEngine) OnWrite() SearchFaults {
	return SearchFaults{e: e, f: func(e *SearchEngine) *faults { return &e.write }}
}

// OnFind is how every Find fails, apart from Write; IndexState and Count,
// which read as Find does, fail with it.
func (e *SearchEngine) OnFind() SearchFaults {
	return SearchFaults{e: e, f: func(e *SearchEngine) *faults { return &e.find }}
}

// OnFill is how a reindex's calls fail, apart from Write and Find: Begin, and
// a Fill's Write and Swap. Abandon never fails.
func (e *SearchEngine) OnFill() SearchFaults {
	return SearchFaults{e: e, f: func(e *SearchEngine) *faults { return &e.fill }}
}

func (f SearchFaults) set(do func(*faults)) *SearchEngine {
	f.e.mu.Lock()
	defer f.e.mu.Unlock()
	do(f.f(f.e))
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

// Heal takes away every failure of every call, a reindex's too. Lies are not
// failures; see [SearchEngine.Honest].
func (e *SearchEngine) Heal() *SearchEngine {
	e.OnWrite().Heal()
	e.OnFill().Heal()
	return e.OnFind().Heal()
}

// Write records `ops` and, unless it was told to fail, applies them in order,
// each that is not older than what it holds of its row, to the index that
// answered and to the one being filled as the Write began; with neither, to
// nothing. Chosen as it begins, as [search.Reindexer] says an adapter does,
// and not as it applies: a Write held -- by [SearchFaults.Before] or a delay
// -- across a Begin does not reach the index Begin made, and one held across
// a swap reaches the index it began with, swapped in or gone. A misused op
// fails the test, and none of `ops` is applied.
func (e *SearchEngine) Write(ctx context.Context, ops []search.Op) error {
	e.mu.Lock()
	for _, op := range ops {
		op.Doc = cloneDoc(op.Doc)
		e.ops = append(e.ops, op)
	}
	to := []*searchIndex{e.answering, e.filling}
	e.mu.Unlock()
	for i, op := range ops {
		if why := misusedOp(op); why != "" {
			return e.misused(fmt.Sprintf("op %d of %d, of %s %s: %s", i, len(ops), op.Doc.Type, op.Doc.ID, why))
		}
	}
	if err := e.failing(ctx, &e.write); err != nil {
		return err
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	for _, ix := range to {
		ix.apply(ops)
	}
	return nil
}

// apply applies `ops` to the index, each that is not older than what it holds
// of its row; to no index, nothing.
func (ix *searchIndex) apply(ops []search.Op) {
	if ix == nil {
		return
	}
	for _, op := range ops {
		k := heldKey{op.Doc.Type, op.Doc.ID}
		if h, ok := ix.held[k]; ok && op.Doc.Version.Before(h.doc.Version) {
			continue
		}
		if op.Remove {
			// The tenant of what it removed is kept with the removal, for
			// RemoveTenant to forget the removal with the tenant.
			ix.held[k] = held{doc: search.Doc{Type: op.Doc.Type, ID: op.Doc.ID, Tenant: ix.held[k].doc.Tenant, Version: op.Doc.Version}, removed: true}
			continue
		}
		ix.held[k] = held{doc: cloneDoc(op.Doc)}
	}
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

// Find records `q` and, unless it was told to fail, answers it: from what the
// index that answers holds, as told to lie, or as [SearchEngine.FindWith]
// says. With no index it answers [search.ErrNoIndex].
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
	if err := e.failing(ctx, &e.find); err != nil {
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
	if e.answering == nil {
		return nil, false, search.ErrNoIndex
	}
	answering := e.answering.held

	type hit struct {
		c   search.Candidate
		deg search.Degree
	}
	keys := make([]heldKey, 0, len(answering))
	for k := range answering {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b heldKey) int { return slices.Compare(a.id[:], b.id[:]) })

	found := []hit{}
	seen := map[heldKey]bool{}
	for _, kind := range q.Kinds {
		for _, k := range keys {
			h := answering[k]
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

// failing is the failure of the calls `which` is of that it was told to
// answer with.
func (e *SearchEngine) failing(ctx context.Context, which *faults) error {
	e.mu.Lock()
	f := *which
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
// removal of a row it held a document of in it, in every index it has -- the
// one that answers and one being filled, chosen as it begins, as Write
// chooses them: what it held of the tenant is gone, as [search.TenantRemover]
// says. It is recorded, and fails as Write does ([SearchEngine.OnWrite]).
//
// A test of an engine that cannot do it hides it:
//
//	var engine search.Engine = struct{ search.Engine }{e}
func (e *SearchEngine) RemoveTenant(ctx context.Context, tenant pdid.Id) error {
	e.mu.Lock()
	e.tenants = append(e.tenants, tenant)
	to := []*searchIndex{e.answering, e.filling}
	e.mu.Unlock()
	if err := e.failing(ctx, &e.write); err != nil {
		return err
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	for _, ix := range to {
		if ix == nil {
			continue
		}
		for k, h := range ix.held {
			if h.doc.Tenant == tenant {
				delete(ix.held, k)
			}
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

// Docs is every document the index that answers holds now, by type and then
// identifier: what a search is answered from. None with no index.
func (e *SearchEngine) Docs() []search.Doc {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.answering.docs()
}

// Filling is every document the index being filled holds now, as Docs says
// them, and whether one is.
func (e *SearchEngine) Filling() ([]search.Doc, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.filling.docs(), e.filling != nil
}

func (ix *searchIndex) docs() []search.Doc {
	out := []search.Doc{}
	if ix == nil {
		return out
	}
	for _, h := range ix.held {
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

// Doc is the document the index that answers holds of row `id` of `typ`, and
// whether it holds one; a row removed it holds none of.
func (e *SearchEngine) Doc(typ string, id pdid.Id) (search.Doc, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.answering == nil {
		return search.Doc{}, false
	}
	h, ok := e.answering.held[heldKey{typ, id}]
	if !ok || h.removed {
		return search.Doc{}, false
	}
	return cloneDoc(h.doc), true
}

// Clear forgets every document the index that answers holds and every
// removal, as an index lost and made again empty does; it keeps what the index
// was made for, and with none, it makes one made for nothing, "". What it was
// handed is kept.
func (e *SearchEngine) Clear() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.answering == nil {
		e.answering = newSearchIndex("")
		return
	}
	e.answering.held = map[heldKey]held{}
}

// Made says the index that answers was made for `shape`, as one a reindex
// swapped in would have been, and makes an empty one if there is none.
func (e *SearchEngine) Made(shape string) *SearchEngine {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.answering == nil {
		e.answering = newSearchIndex(shape)
	}
	e.answering.shape = shape
	return e
}

// IndexState is what index answers, as [search.Reindexer] says it; it fails
// as Find does ([SearchEngine.OnFind]).
func (e *SearchEngine) IndexState(ctx context.Context) (search.IndexState, error) {
	if err := e.failing(ctx, &e.find); err != nil {
		return search.IndexState{}, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	st := search.IndexState{Filling: e.filling != nil}
	if e.answering != nil {
		st.Exists, st.Shape = true, e.answering.shape
	}
	return st, nil
}

// Begin starts an empty index made for `shape` beside the one that answers,
// which every Write that begins from now on reaches as well, and removes one
// an earlier Begin left -- or is still filling; it fails as
// [SearchEngine.OnFill] says. A Fill of an index that was since swapped in,
// abandoned or replaced answers an error to Write and Swap, and its Abandon
// removes nothing but its own: two fills at once are one wasted, never one
// index removed by the other's fill.
func (e *SearchEngine) Begin(ctx context.Context, shape string) (search.Fill, error) {
	if err := e.failing(ctx, &e.fill); err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.filling = newSearchIndex(shape)
	e.begun++
	return &searchFill{e: e, ix: e.filling}, nil
}

// Begun is how many times Begin made an index, failed or not after.
func (e *SearchEngine) Begun() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.begun
}

// searchFill is a [search.Fill] of a [SearchEngine].
type searchFill struct {
	e  *SearchEngine
	ix *searchIndex
}

// errFillGone is what a Fill answers once its index is no longer being filled.
var errFillGone = errors.New("pdtest: this index is not being filled any more: it was swapped in, abandoned, or replaced by another Begin")

func (f *searchFill) Write(ctx context.Context, ops []search.Op) error {
	for i, op := range ops {
		if why := misusedOp(op); why != "" {
			return f.e.misused(fmt.Sprintf("a fill's op %d of %d, of %s %s: %s", i, len(ops), op.Doc.Type, op.Doc.ID, why))
		}
	}
	if err := f.e.failing(ctx, &f.e.fill); err != nil {
		return err
	}
	f.e.mu.Lock()
	defer f.e.mu.Unlock()
	if f.e.filling != f.ix {
		return errFillGone
	}
	f.ix.apply(ops)
	return nil
}

func (f *searchFill) Swap(ctx context.Context) error {
	if err := f.e.failing(ctx, &f.e.fill); err != nil {
		return err
	}
	f.e.mu.Lock()
	defer f.e.mu.Unlock()
	if f.e.filling != f.ix {
		return errFillGone
	}
	f.e.answering, f.e.filling = f.ix, nil
	return nil
}

func (f *searchFill) Abandon(context.Context) error {
	f.e.mu.Lock()
	defer f.e.mu.Unlock()
	if f.e.filling == f.ix {
		f.e.filling = nil
	}
	return nil
}

// Count is how many documents of each type the index that answers holds, as
// [search.Counter] says; it fails as Find does.
func (e *SearchEngine) Count(ctx context.Context) (map[string]int, error) {
	if err := e.failing(ctx, &e.find); err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.answering == nil {
		return nil, search.ErrNoIndex
	}
	out := map[string]int{}
	for k, h := range e.answering.held {
		if !h.removed {
			out[k.typ]++
		}
	}
	return out, nil
}

// RemoveIndexes removes every index it has, as [search.IndexRemover] says:
// Find answers [search.ErrNoIndex] after, and Write writes nothing. It fails
// as Write does.
func (e *SearchEngine) RemoveIndexes(ctx context.Context) error {
	if err := e.failing(ctx, &e.write); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.answering, e.filling = nil, nil
	return nil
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
	_ search.Reindexer     = (*SearchEngine)(nil)
	_ search.Counter       = (*SearchEngine)(nil)
	_ search.IndexRemover  = (*SearchEngine)(nil)
)
