package watch

import (
	"context"
	"log/slog"
	"time"

	"github.com/lesomnus/otx/log"
)

// DrainRate is how many queued changes a second the outbox's drain publishes.
//
// Everything the drain publishes reaches the subscribers at once, and a queue
// that has been building since a broker went down holds any number of changes:
// published as fast as they are read, they would cut every subscriber there is,
// one that keeps up included, which is the outbox ending the streams it is for.
// No broker tells a publisher how far behind the subscribers of another replica
// are, so it is a rate and not something waited for.
//
// It is a ceiling on what a deployment writes, too: one that goes on writing
// more rows a second than this has a queue that grows, and [WarnLate] says so.
//
// A subscriber takes what is written as it is written beside this, and one
// slower than the two together is cut once [Backlog] changes have waited.
const DrainRate = 2000

// drainBytes is the same of what the changes hold: a [BacklogBytes] takes two
// seconds, as a [Backlog] does.
const drainBytes = BacklogBytes / 2

// Pace holds a publisher of what was queued to [DrainRate]. Its zero value is
// ready, and it is one loop's: it is not safe to share.
type Pace struct{ at time.Time }

// Published says `v` was published, and returns once the next may be. It waits
// a few at a time rather than after each, and returns at once when ctx is done.
func (p *Pace) Published(ctx context.Context, v Event) {
	w := weigh(v)
	cost := max(
		time.Duration(w.changes)*time.Second/DrainRate,
		time.Duration(w.bytes)*time.Second/drainBytes,
	)

	now := time.Now()
	if p.at.Before(now) {
		p.at = now
	}
	p.at = p.at.Add(cost)

	wait := p.at.Sub(now)
	if wait < 10*time.Millisecond {
		return
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// Late is how long a queued change may wait, past the interval the queue is
// drained at, before [WarnLate] says so.
//
// Long enough that a failover, a broker's restart and the queue those leave
// behind are over with nothing said, and short beside how long a queue nobody
// drains goes on growing.
const Late = 5 * time.Minute

// WarnLate logs a warning, once every [Late], for as long as the oldest queued
// change has waited longer than `every` and [Late]. `oldest` answers with when
// that change was made, and with the zero time for an empty queue. It returns
// when ctx is done.
//
// It is run by every process that has the drain and not only by the one that
// holds its lease, since the mistake it is for is that none does: with
// `spin.lease: none` in every process of a deployment each is configured as it
// may be, the queue is written to and never read, and no one of them can tell
// but by the queue.
func WarnLate(ctx context.Context, every time.Duration, oldest func(context.Context) (time.Time, error)) {
	t := time.NewTicker(Late)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}

		at, err := oldest(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			log.From(ctx).WarnContext(ctx, "outbox: cannot tell how long its changes have waited", slog.Any("err", err))
			continue
		}
		if at.IsZero() {
			continue
		}
		if waited := time.Since(at); waited > every+Late {
			log.From(ctx).WarnContext(ctx, "outbox: queued changes are not being published: "+
				"no process drains the queue (spin.lease is none in every one), the broker does not take them, "+
				"or more is written than is drained",
				slog.Time("oldest", at), slog.Duration("waited", waited.Round(time.Second)))
		}
	}
}
