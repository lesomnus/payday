package watch

import (
	"sync"

	"google.golang.org/protobuf/proto"
)

// Backlog is how many changes one subscriber may have waiting before it is cut
// off, whichever broker carries them.
//
// Changes and not events, because how many changes an event holds is the
// broker's business and not the subscriber's: `memory` and `postgres` hand over
// what a call wrote as one event, NATS hands over one for each row, and the
// outbox's drain publishes one for each row whichever it is. Counted in events,
// one AddMany that a subscriber on `memory` did not notice cut the same
// subscriber on NATS.
//
// 4096 is one call as large as a call may be -- the 1000 rows a generated
// AddMany takes -- published twice, as every change is with the outbox on, and
// as much again. Falling behind costs a client its stream, so it takes more
// than a moment of slowness; and it is not unbounded, because the whole point
// is that somebody eventually pays and it is not the write path.
//
// Every change of a waiting event is counted, those the subscriber did not ask
// about too, since all of them are held. An event is taken whatever its size by
// a subscriber with nothing waiting: a call larger than this is not a reason to
// cut somebody who has kept up.
const Backlog = 4096

// BacklogBytes is how much one subscriber's waiting changes may hold, beside
// [Backlog], which says nothing about how large they are. What waits is shared
// by every subscriber it waits for, so this bounds what a stalled one keeps
// from being freed rather than what each of them costs.
const BacklogBytes = 32 << 20

// ready is how many events wait in a subscriber's channel; past that they wait
// in a slice, which a subscriber that keeps up never has. A channel of
// [Backlog] would hold that many events' worth of memory from the moment a
// stream opened, for each of them.
const ready = 64

// weight is what an event counts for against a backlog.
type weight struct{ changes, bytes int }

func weigh(v Event) weight {
	// An event that says no change is a control event, and waits as one does.
	w := weight{changes: max(1, len(v.Changes))}
	// What a broker in this process carries beside the changes.
	for _, m := range []proto.Message{v.Request, v.Response} {
		if m != nil {
			w.bytes += proto.Size(m)
		}
	}
	for _, c := range v.Changes {
		w.bytes += len(c.Patch) + len(c.Signal)
		if c.Resource != nil {
			w.bytes += proto.Size(c.Resource)
		}
	}
	return w
}

// backlog is what waits for one subscriber.
type backlog struct {
	// c is what the subscriber reads, closed once this has ended.
	c    chan Event
	done chan struct{}

	mu    sync.Mutex
	ended bool
	// rest is what did not fit in c, oldest first, and moving says a goroutine
	// is handing it over; there is one for only as long as there is a rest.
	rest   []Event
	moving bool
	// still is how put stops that goroutine while it holds rest[0], and lets it
	// go on, and moved is closed when it is gone.
	still chan struct{}
	moved chan struct{}
	// waiting is the weight of each event the subscriber has not taken, oldest
	// first, and held is their sum.
	waiting []weight
	held    weight
}

func newBacklog() *backlog {
	return &backlog{c: make(chan Event, ready), done: make(chan struct{}), still: make(chan struct{})}
}

// put adds an event, and answers false for a subscriber that has too much
// waiting, which has been cut.
func (b *backlog) put(v Event, w weight) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ended {
		return false
	}
	fits := b.fits(w)
	if !fits && b.moving {
		// The event being handed over may have been taken a moment ago and
		// still be counted, and nobody is cut for that. The goroutine answers
		// only while it has not been, and stands until it is told to go on:
		// left to, it could hand the event over before what waits is counted
		// here, which is the same doubt again. Otherwise it is gone, and
		// nothing is in its hands.
		moved, stands := b.moved, false
		b.mu.Unlock()
		select {
		case b.still <- struct{}{}:
			stands = true
		case <-moved:
		}
		b.mu.Lock()
		fits = !b.ended && b.fits(w)
		if stands {
			b.still <- struct{}{}
		}
		if b.ended {
			return false
		}
	}
	if !fits {
		b.finish()
		return false
	}
	b.waiting = append(b.waiting, w)
	b.held.changes += w.changes
	b.held.bytes += w.bytes

	if b.moving {
		b.rest = append(b.rest, v)
		return true
	}
	select {
	case b.c <- v:
	default:
		b.rest = append(b.rest, v)
		b.moving, b.moved = true, make(chan struct{})
		go b.move()
	}
	return true
}

// fits is whether an event may wait beside what waits now.
func (b *backlog) fits(w weight) bool {
	// What was taken is known by what is left, so taking an event costs the
	// subscriber no lock.
	for len(b.waiting) > len(b.c)+len(b.rest) {
		b.held.changes -= b.waiting[0].changes
		b.held.bytes -= b.waiting[0].bytes
		b.waiting = b.waiting[1:]
	}
	return len(b.waiting) == 0 ||
		b.held.changes+w.changes <= Backlog && b.held.bytes+w.bytes <= BacklogBytes
}

// move hands over the rest, in order, for as long as there is one.
func (b *backlog) move() {
	for {
		b.mu.Lock()
		if b.ended || len(b.rest) == 0 {
			b.moving, b.rest = false, nil
			if b.ended {
				close(b.c)
			}
			close(b.moved)
			b.mu.Unlock()
			return
		}
		v := b.rest[0]
		b.mu.Unlock()

		select {
		case b.c <- v:
		case <-b.still:
			// Until put has counted. It holds the lock as it says so, and this
			// one waits for nothing else.
			<-b.still
			continue
		case <-b.done:
			continue
		}

		b.mu.Lock()
		if !b.ended {
			b.rest[0] = Event{}
			b.rest = b.rest[1:]
		}
		b.mu.Unlock()
	}
}

// end closes the subscriber's channel, after the events already in it. Twice is
// nothing.
func (b *backlog) end() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.ended {
		b.finish()
	}
}

// finish is end, for a caller that holds the lock.
func (b *backlog) finish() {
	b.ended = true
	b.rest, b.waiting = nil, nil
	close(b.done)
	// One that is moving closes it itself: it may be sending on it now.
	if !b.moving {
		close(b.c)
	}
}
