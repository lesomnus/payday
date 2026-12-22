package relationspicedb

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"uuid"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pderr"
	"github.com/lesomnus/payday/relation"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// SetsOptions is how [Adapter.Sets] asks. The zero value is fully
// consistent.
type SetsOptions struct {
	// Reads is the consistency of the lookup -- see [Consistency] -- and it
	// is not only a read's: a set narrows every query of the sink it is
	// installed on, the ones a Patch, an Apply and an Erase match their row
	// by and the gate's read of the cell an Add names among them, and a
	// frame.Sets is not told which it is serving. So what is relaxed here is
	// relaxed for **the writes the set narrows too**: a membership revoked a
	// moment ago may still let one through for as long as the engine's
	// caches keep it. That is why it is an option of its own, and not
	// [Options.Reads].
	Reads Consistency

	// Token answers the ZedToken an [AtLeastAsFresh] lookup is held to, and
	// ok=false for none, which is fully consistent. It is called with the
	// request's own context -- nothing withholds its values here, as a Guard
	// does from a Checker.
	Token func(ctx context.Context) (token string, ok bool)
}

// Sets is the [frame.Sets] of a schema's set at field 3 -- `pd.Grouped(of)`'s
// `of` -- answered by the engine: the objects of `entity` the caller may
// read, by the same LookupResources [Adapter.Readable] makes. It is the
// container-level narrowing an app can write by hand, written once:
//
//	cells, err := adapter.Sets("app.Cell", relationspicedb.SetsOptions{})
//	sink, err := pd.NewSink(db, /* … */, bare.WithScope(bare.Scopes{pd.Wall(), pd.Grouped(cells)}))
//
// It asks for the frame's actor alone: `frame.NarrowSet`, which generated
// code calls it through, asks it once for the person and once for the device
// of a represented call and meets the two, so asking both here would ask the
// device twice. Nobody to ask about is no set at all.
//
// It is called once per query and a call is several, so the answer is kept
// for the call when the context carries a place for it -- [Remember], or the
// interceptor [Remembered] -- by subject, and asked again otherwise. A stream
// keeps none: an answer kept for as long as a Watch is open is a membership
// nobody can take away.
//
// An engine that cannot answer is Unavailable, and more sets than
// [relation.DefaultMost] is FailedPrecondition, for
// [pderr.TooManyReadable] -- that bound and not the
// Guard's `relation.Options.Most`, which nothing tells this: no Guard stands
// between it and the caller, to say a bound or to turn a plain error into a
// status, and an empty answer for an engine that failed would read as "no
// sets".
func (a *Adapter) Sets(entity string, o SetsOptions) (frame.Sets, error) {
	n, ok := a.named[entity]
	if !ok {
		return nil, fmt.Errorf("relationspicedb: %s is not among the entities this adapter was made for", entity)
	}
	switch o.Reads {
	case FullyConsistent, MinimizeLatency:
	case AtLeastAsFresh:
		if o.Token == nil {
			return nil, errors.New("relationspicedb: sets at least as fresh as a token need Token")
		}
	default:
		return nil, fmt.Errorf("relationspicedb: no consistency %d", o.Reads)
	}
	// Each Sets is its own in the memo: two of one adapter asked differently,
	// or of two adapters, are different questions, and a fully consistent
	// one answered from a relaxed one's lookup would be relaxed. A byte and
	// not a struct{}: two pointers to zero-size values may be equal.
	self := new(byte)
	return func(ctx context.Context) ([]uuid.UUID, bool, error) {
		f, ok := frame.From(ctx)
		if !ok {
			return nil, false, status.Error(codes.Unauthenticated, "who is asking?")
		}
		p, ok, err := a.party(f)
		if err != nil {
			return nil, false, status.Error(codes.Unavailable, "relationships are unavailable")
		}
		if !ok {
			return nil, false, nil
		}
		ask := func() ([]uuid.UUID, error) {
			ids, over, err := a.lookup(ctx, entity, n.typ, p, relation.DefaultMost, consistency(ctx, o.Reads, o.Token))
			if err != nil {
				if ctx.Err() != nil {
					// The caller went away or ran out of time, which is
					// theirs to be told, and not the engine failing.
					return nil, status.FromContextError(ctx.Err()).Err()
				}
				return nil, status.Error(codes.Unavailable, "relationships are unavailable")
			}
			if over {
				return nil, pderr.Refusef(pderr.TooManyReadable, "relations: this caller may read more than %d of %s", relation.DefaultMost, entity)
			}
			vs := make([]uuid.UUID, len(ids))
			for i, v := range ids {
				vs[i] = v.Uuid()
			}
			return vs, nil
		}

		m, _ := ctx.Value(memoCtx{}).(*memo)
		if m == nil {
			vs, err := ask()
			return vs, false, err
		}
		key := memoKey{sets: self, typ: p.GetObject().GetObjectType(), id: p.GetObject().GetObjectId()}
		for {
			v, lead := m.take(key)
			if lead {
				vs, err := m.ask(key, v, ask)
				return vs, false, err
			}
			select {
			case <-v.done:
			case <-ctx.Done():
				return nil, false, status.FromContextError(ctx.Err()).Err()
			}
			if c := status.Code(v.err); (c == codes.Canceled || c == codes.DeadlineExceeded) && ctx.Err() == nil {
				// The query it waited on was cancelled, or ran out of its own
				// time, and this one has neither happened to it: that answer
				// is the other caller's, so this one asks again.
				continue
			}
			return v.vs, false, v.err
		}
	}, nil
}

type memoCtx struct{}

// memoKey is one Sets -- which says the adapter, the entity and how it asks
// -- and the subject it was asked for.
type memoKey struct {
	sets    *byte
	typ, id string
}

// memo is one call's answers of [Adapter.Sets], by Sets and subject: by
// subject, because a represented call is asked once for each party under
// the same context, and one slot would answer the device with the person's.
type memo struct {
	mu sync.Mutex
	by map[memoKey]*memoed
}

// memoed is one answer, which is ready once done is closed.
type memoed struct {
	done chan struct{}
	vs   []uuid.UUID
	err  error
}

// take is the entry for `key`, and lead=true when there was none and this
// caller is to ask. The lock is held around the map and not the lookup, so
// that the call's other queries are not queued behind one round trip; a
// query that finds the lookup it would make under way waits for it rather
// than make a second.
func (m *memo) take(key memoKey) (v *memoed, lead bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if v, ok := m.by[key]; ok {
		return v, false
	}
	v = &memoed{done: make(chan struct{})}
	m.by[key] = v
	return v, true
}

// ask answers `v` with what `ask` does, and wakes whoever waits on it on
// every path out -- a panic among them, or they would wait out their own
// deadlines for an answer nobody is going to give. A failure is taken out of
// the memo before they wake, so that a query after it asks again rather than
// keep it.
//
// A panic is the caller's that made it, raised again as it was: a lookup
// that panics is a bug, which the server's own recovery is there to say, and
// this one turning it into an answer would hide it. Those waiting are told
// Unavailable, which is what the engine's failing would have told them.
func (m *memo) ask(key memoKey, v *memoed, ask func() ([]uuid.UUID, error)) (vs []uuid.UUID, err error) {
	returned := false
	defer func() {
		if !returned {
			v.vs, v.err = nil, status.Error(codes.Unavailable, "relationships are unavailable")
		}
		if v.err != nil {
			m.mu.Lock()
			delete(m.by, key)
			m.mu.Unlock()
		}
		close(v.done)
	}()
	v.vs, v.err = ask()
	returned = true
	return v.vs, v.err
}

// Remember is `ctx` with a place to keep [Adapter.Sets]'s answers for as
// long as it lives: one call's.
func Remember(ctx context.Context) context.Context {
	return context.WithValue(ctx, memoCtx{}, &memo{by: map[memoKey]*memoed{}})
}

// Remembered is a unary interceptor that gives each call a place to keep
// [Adapter.Sets]'s answers ([Remember]). There is no stream one, on purpose.
func Remembered(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
	return next(Remember(ctx), req)
}
