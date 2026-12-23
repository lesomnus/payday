package watch

import (
	"context"
	"sync"

	"google.golang.org/grpc/status"
)

// Fanout dispatches one transport event to interested local listeners. Its zero
// value is ready. It shares interpretation, never merges distinct mutations,
// and cuts only the local listener with too much waiting ([Backlog]). Close cuts all
// listeners permanently; a reconnected transport must use a fresh Fanout.
type Fanout struct {
	mu     sync.Mutex
	closed bool
	to     map[*backlog]Interest
}

func (f *Fanout) Open(ctx context.Context, interest Interest) (*Subscription, error) {
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return nil, ErrBehind
	}
	if f.to == nil {
		f.to = make(map[*backlog]Interest)
	}
	b := newBacklog()
	f.to[b] = interest.clone()
	return NewSubscription(b.c, func() {
		f.mu.Lock()
		delete(f.to, b)
		f.mu.Unlock()
		b.end()
	}), nil
}

func (f *Fanout) Publish(v Event) {
	if v.shared == nil {
		v.shared = &sync.Map{}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var w weight
	for b, interest := range f.to {
		if !interest.Matches(v) {
			continue
		}
		// Once for all of them, and not at all for an event nobody asked for.
		if w.changes == 0 {
			w = weigh(v)
		}
		if !b.put(v, w) {
			delete(f.to, b)
		}
	}
}

func (f *Fanout) Close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	for b := range f.to {
		delete(f.to, b)
		b.end()
	}
}
