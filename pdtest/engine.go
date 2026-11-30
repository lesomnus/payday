package pdtest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/relation"
)

// Engine is a relationship engine for a test: a [relation.Checker] and a
// [relation.Lister] that answers from what the test told it, and keeps every
// question it was asked.
//
//	e := pdtest.NewEngine(t).Refuse(robot)
//	g, err := pd.NewRelations(e, relation.Options{Entities: []string{"app.*"}})
//	// …
//	x.Len(e.Items("app.Robot"), 1)
//
// It allows everything until it is told what to refuse -- objects, an action,
// an entity, an action of one entity, everything, or a function for whatever
// those do not say -- and a refusal is never taken back by another: an item is
// refused when any of them says so. [Engine.Allow] forgets them all.
//
// What it lists is held to what it checks, by one rule, which holds while
// every refusal it was told decides by the item alone -- objects, actions,
// entities, and a [Engine.RefuseWith] function that reads only the item and
// keeps no state: **it never lists a row a read of which Check would refuse,
// and it lists fewer than Check allows only of rows it was not told of.** A
// fake whose two halves disagree the other way is a test that passes for a
// reason nobody wrote: a List that shows the row a Get of it refused, through
// an engine no adapter would be. A function that reads the method a query was
// asked under, or keeps a count, scripts a Check; the Lister cannot ask it
// what a Get would be answered, and a test that uses one and lists says what
// it lists with [Engine.ListWith]. See [Engine.Readable] for how it lists,
// and for when it cannot answer at all.
//
// It is safe to use from many goroutines, which is how the Guard calls it: one
// call may be abandoned at its deadline while the next is asked.
type Engine struct {
	mu sync.Mutex

	all      bool
	objects  map[pdid.Id]bool
	actions  map[relation.Action]bool
	entities map[string]bool
	pairs    map[actionOf]bool
	refuse   func(relation.Query, relation.Item) bool

	rows     map[pdid.Id]bool
	readable func(relation.Listing) ([]pdid.Id, bool)

	before func(context.Context) error
	err    error
	panic  any
	delay  time.Duration
	short  bool

	queries  []relation.Query
	listings []relation.Listing

	tb   testing.TB
	done bool // the test has finished: it can no longer be failed
}

// actionOf is an action of one entity.
type actionOf struct {
	action relation.Action
	entity string
}

// NewEngine is an engine that allows everything and has been asked nothing,
// for the test `tb`.
//
// It takes the test for one thing: to fail it, saying why, when it is asked
// to list what it cannot list honestly ([ErrUnlistable]). The Guard answers a
// Lister's error as Unavailable, in its own words, and logs none of the
// Lister's: the reason would reach nobody. A test that wants a Lister that
// fails says so with [Engine.Fail].
//
// A server can outlive its test by a moment and ask after the test has
// ended, when failing it would panic; that answer is the error alone.
func NewEngine(tb testing.TB) *Engine {
	e := &Engine{tb: tb}
	if tb != nil {
		tb.Cleanup(func() {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.done = true
		})
	}
	e.Allow()
	e.rows = map[pdid.Id]bool{}
	return e
}

// Checker is this engine with no [relation.Lister]: an adapter whose engine
// cannot say which objects a caller may read, which is a configuration an app
// may well have. A Guard made from it refuses a List that names none of its
// rows, Unimplemented. It records into, and answers from, this engine.
func (e *Engine) Checker() relation.Checker { return hidden{e} }

// hidden is a Checker with its Lister hidden from `relation.New`, which finds
// one by asserting for it.
type hidden struct{ c relation.Checker }

func (h hidden) Check(ctx context.Context, q relation.Query) ([]bool, error) {
	return h.c.Check(ctx, q)
}

// Refuse refuses every action on the objects `ids`.
func (e *Engine) Refuse(ids ...pdid.Id) *Engine {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, v := range ids {
		e.objects[v] = true
	}
	return e
}

// RefuseAction refuses `a` of every object.
func (e *Engine) RefuseAction(a relation.Action) *Engine {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.actions[a] = true
	return e
}

// RefuseEntity refuses every action of every object of `entity`, a full name
// such as `app.Robot`.
func (e *Engine) RefuseEntity(entity string) *Engine {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.entities[entity] = true
	return e
}

// RefuseActionOf refuses `a` of every object of `entity`.
func (e *Engine) RefuseActionOf(a relation.Action, entity string) *Engine {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.pairs[actionOf{a, entity}] = true
	return e
}

// RefuseAll refuses everything.
func (e *Engine) RefuseAll() *Engine {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.all = true
	return e
}

// RefuseWith refuses, beside what it was told already, each item `f` says
// yes to; nil takes the function away. It is called with the engine's lock
// held and must not call the engine.
//
// Its Lister asks it too: with one set, an open List lists the rows told
// with [Engine.Exist] that `f` lets a read of through, each asked as a read
// under the List's own method -- and nothing it was not told of, even when
// `f` refuses no read at all. So the two halves agree only while `f` decides
// by the item alone and is pure. One that reads `q.By` or `q.Method`, or
// keeps a count (the Lister's questions would use it up), scripts a Check:
// say what such a test lists with [Engine.ListWith]. A function is not asked
// "would you refuse any read of this entity" with a made-up object: it could
// answer no and refuse the row the list would then show. To refuse a write
// and keep open lists whole, say it with [Engine.RefuseAction] or
// [Engine.RefuseActionOf].
func (e *Engine) RefuseWith(f func(relation.Query, relation.Item) bool) *Engine {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.refuse = f
	return e
}

// Allow forgets every refusal it was told, the function included: it allows
// everything again. What it was asked, the rows it was told of, what it lists
// and how it fails are kept.
func (e *Engine) Allow() *Engine {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.all = false
	e.objects = map[pdid.Id]bool{}
	e.actions = map[relation.Action]bool{}
	e.entities = map[string]bool{}
	e.pairs = map[actionOf]bool{}
	e.refuse = nil
	return e
}

// Exist tells it which rows there are, so that it can list those of them a
// read of is allowed. See [Engine.Readable].
func (e *Engine) Exist(ids ...pdid.Id) *Engine {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, v := range ids {
		e.rows[v] = true
	}
	return e
}

// ListWith answers each Readable with `f` instead of what the engine would
// check, for a test about a Lister that disagrees -- one that lists an object
// it would refuse, or too many; nil goes back to agreeing.
func (e *Engine) ListWith(f func(relation.Listing) (ids []pdid.Id, all bool)) *Engine {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.readable = f
	return e
}

// Before is called first by every Check and every Readable, after the question
// is recorded and with no lock held, and a non-nil error is the answer. It is
// how a test holds the engine -- until it says so, or past a deadline -- or
// makes it fail on its own terms; nil takes it away.
func (e *Engine) Before(f func(context.Context) error) *Engine {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.before = f
	return e
}

// Fail makes every Check and every Readable answer `err`; nil stops it.
func (e *Engine) Fail(err error) *Engine {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.err = err
	return e
}

// Panic makes every Check and every Readable panic with `v`; nil stops it.
func (e *Engine) Panic(v any) *Engine {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.panic = v
	return e
}

// Delay makes every Check and every Readable take `d` before it answers, or
// end with the context, as an adapter that honours cancellation does; zero
// stops it. An engine that ignores cancellation is one [Engine.Before] can
// make.
func (e *Engine) Delay(d time.Duration) *Engine {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.delay = d
	return e
}

// Short makes every Check answer one item fewer than it was asked about, as a
// broken adapter might; false stops it. A Readable has no length to get
// wrong, and is not touched.
func (e *Engine) Short(short bool) *Engine {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.short = short
	return e
}

// Heal takes away every failure: [Engine.Before], [Engine.Fail],
// [Engine.Panic], [Engine.Delay] and [Engine.Short].
func (e *Engine) Heal() *Engine {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.before, e.err, e.panic, e.delay, e.short = nil, nil, nil, 0, false
	return e
}

// Check answers whether each item is allowed: no, when anything it was told
// refuses it.
func (e *Engine) Check(ctx context.Context, q relation.Query) ([]bool, error) {
	e.mu.Lock()
	e.queries = append(e.queries, q)
	e.mu.Unlock()
	if err := e.failing(ctx); err != nil {
		return nil, err
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]bool, len(q.Items))
	for i, v := range q.Items {
		out[i] = !e.refused(q, v)
	}
	if e.short && len(out) > 0 {
		out = out[:len(out)-1]
	}
	return out, nil
}

// ErrUnlistable is what [Engine.Readable] answers when it cannot list
// without breaking the rule on [Engine]; the test is failed beside it, saying
// so.
var ErrUnlistable = errors.New("pdtest: the engine refuses particular objects of this entity, or refuses by a function, and was not told which rows there are; call Exist with the rows, ListWith with an answer, or say a refusal that keeps reads whole with RefuseAction or RefuseActionOf")

// Readable answers what [Engine.Check] would allow a read of, unless
// [Engine.ListWith] says otherwise:
//
//   - every object, when nothing it was told can refuse a read of one of the
//     entity: no object of its domain refused, no function, no refusal of
//     reads, of the entity or of everything;
//   - none, when what it was told refuses a read of every one --
//     everything, reads, the entity, or reads of it;
//   - otherwise -- particular objects refused, or a function -- the rows it
//     was told of with [Engine.Exist], of the entity's domain, that a read of
//     is allowed. A row it was not told of is not listed, though Check would
//     allow it.
//
// The last needs the rows: a Lister answers identifiers or every object, and
// "every object but these" is neither. Told of no row of the entity, it fails
// the test with [ErrUnlistable] and answers it, rather than answer every
// object -- a refused one among them -- or none, which would hide every
// allowed one.
func (e *Engine) Readable(ctx context.Context, q relation.Listing) ([]pdid.Id, bool, error) {
	e.mu.Lock()
	e.listings = append(e.listings, q)
	e.mu.Unlock()
	if err := e.failing(ctx); err != nil {
		return nil, false, err
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	if e.readable != nil {
		ids, all := e.readable(q)
		return ids, all, nil
	}

	read := relation.Item{Action: relation.Read, Entity: q.Entity, Type: q.Type}
	if e.all || e.actions[relation.Read] || e.entities[q.Entity] || e.pairs[actionOf{relation.Read, q.Entity}] {
		return nil, false, nil
	}

	// The domain says which objects are of the entity; an entity nothing
	// registered has none, and then any object may be.
	d, known := pdid.Lookup(q.Entity)
	of := func(v pdid.Id) bool { return !known || v.Domain() == d }
	particular := e.refuse != nil
	for v := range e.objects {
		particular = particular || of(v)
	}
	if !particular {
		return nil, true, nil
	}

	asked := relation.Query{Frame: q.Frame, Method: q.Method, By: q.By}
	ids := []pdid.Id{}
	rows := false
	for v := range e.rows {
		if !of(v) {
			continue
		}
		rows = true
		read.Object = v
		asked.Items = []relation.Item{read}
		if !e.refused(asked, read) {
			ids = append(ids, v)
		}
	}
	if !rows {
		err := fmt.Errorf("%w (asked of %s by %s)", ErrUnlistable, q.Entity, q.By)
		if e.tb != nil && !e.done {
			e.tb.Error(err)
		}
		return nil, false, err
	}
	slices.SortFunc(ids, func(a, b pdid.Id) int { return slices.Compare(a[:], b[:]) })
	return ids, false, nil
}

// refused is whether anything it was told refuses `v`; the lock is held.
func (e *Engine) refused(q relation.Query, v relation.Item) bool {
	return e.all ||
		e.objects[v.Object] ||
		e.actions[v.Action] ||
		e.entities[v.Entity] ||
		e.pairs[actionOf{v.Action, v.Entity}] ||
		(e.refuse != nil && e.refuse(q, v))
}

// failing is the failure it was told to answer with, if any.
func (e *Engine) failing(ctx context.Context) error {
	e.mu.Lock()
	before, err, p, delay := e.before, e.err, e.panic, e.delay
	e.mu.Unlock()

	if before != nil {
		if err := before(ctx); err != nil {
			return err
		}
	}
	if p != nil {
		panic(p)
	}
	if delay > 0 {
		t := time.NewTimer(delay)
		defer t.Stop()
		select {
		case <-t.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return err
}

// Queries is every Check it was asked since it was made or [Engine.Reset], in
// the order they came.
func (e *Engine) Queries() []relation.Query {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.queries)
}

// Listings is every Readable it was asked since it was made or
// [Engine.Reset], in the order they came.
func (e *Engine) Listings() []relation.Listing {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.listings)
}

// Checks is how many times Check was called: len([Engine.Queries]).
func (e *Engine) Checks() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.queries)
}

// Items is every item asked about of `entity`, of every Check, in order.
func (e *Engine) Items(entity string) []relation.Item {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := []relation.Item{}
	for _, q := range e.queries {
		for _, v := range q.Items {
			if v.Entity == entity {
				out = append(out, v)
			}
		}
	}
	return out
}

// Take is every Check asked since the last Take or [Engine.Reset], which it
// forgets: what one step of a test asked, read when the step is done. The
// Readables are kept.
func (e *Engine) Take() []relation.Query {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := e.queries
	e.queries = nil
	return out
}

// TakeListings is [Engine.Take] of the Readables.
func (e *Engine) TakeListings() []relation.Listing {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := e.listings
	e.listings = nil
	return out
}

// Reset forgets what it was asked, Checks and Readables alike. What it was
// told is kept.
func (e *Engine) Reset() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.queries, e.listings = nil, nil
}

var (
	_ relation.Checker = (*Engine)(nil)
	_ relation.Lister  = (*Engine)(nil)
)
