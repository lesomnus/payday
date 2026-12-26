package watch

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/pdid"
)

// openedBroker is the memory broker that also remembers the interest each
// subscription was opened with, which is what a native subscription is made of
// and the only way to see the routing a stream asked for.
type openedBroker struct {
	hub Fanout

	mu     sync.Mutex
	opened []Interest
	ready  chan struct{}
}

func newOpenedBroker() *openedBroker { return &openedBroker{ready: make(chan struct{})} }

func (b *openedBroker) Publish(_ context.Context, v Event) { b.hub.Publish(v) }
func (b *openedBroker) Subscribe() (<-chan Event, func()) {
	s, _ := b.hub.Open(context.Background(), Interest{})
	return s.Events, s.Close
}
func (b *openedBroker) Open(ctx context.Context, interest Interest) (*Subscription, error) {
	s, err := b.hub.Open(ctx, interest)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	b.opened = append(b.opened, interest.clone())
	b.mu.Unlock()
	close(b.ready)
	return s, nil
}

// streamOf opens a Stream on `prefix` and answers with what each call of its
// `send` was given. It returns once the subscription is installed, so what the
// test publishes next is what the stream is told of.
func streamOf(t *testing.T, prefix string) (*openedBroker, <-chan map[pdid.Id]string) {
	t.Helper()
	// Only so that a stream that hears nothing fails this test rather than
	// the whole run; nothing below is timed against it.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)

	b := newOpenedBroker()
	sends := make(chan map[pdid.Id]string)
	done := make(chan error, 1)
	go func() {
		done <- Stream(ctx, New(b), prefix, nil, func(ks map[pdid.Id]string, _ Seen) error {
			select {
			case sends <- ks:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	select {
	case <-b.ready:
	case err := <-done:
		t.Fatalf("the stream ended before it subscribed: %v", err)
	}

	out := make(chan map[pdid.Id]string)
	go func() {
		defer close(out)
		for {
			select {
			case ks := <-sends:
				out <- ks
			case <-done:
				return
			}
		}
	}()
	return b, out
}

func wrote(by string, key pdid.Id) Event {
	return Event{Method: by, Changes: []Change{{Method: by, By: by, Key: key}}}
}

func heard(t *testing.T, sends <-chan map[pdid.Id]string, want map[pdid.Id]string) {
	t.Helper()
	ks, ok := <-sends
	require.True(t, ok, "the stream ended without being sent %v", want)
	require.Equal(t, want, ks)
}

func TestStreamOnAPrefixServicesShareHearsEachOfThem(t *testing.T) {
	b, sends := streamOf(t, "/app.")

	job, robot := pdid.New(3), pdid.New(3)
	b.Publish(t.Context(), wrote("/app.JobService/Patch", job))
	heard(t, sends, map[pdid.Id]string{job: "/app.JobService/Patch"})
	b.Publish(t.Context(), wrote("/app.RobotService/Add", robot))
	heard(t, sends, map[pdid.Id]string{robot: "/app.RobotService/Add"})

	require.Equal(t, []Interest{{}}, b.opened, "no one service is this stream's")
}

func TestStreamOnOneServiceIsRoutedToItAndHearsOnlyIt(t *testing.T) {
	b, sends := streamOf(t, "/app.JobService/")
	require.Equal(t, []Interest{{Service: "/app.JobService/"}}, b.opened)

	job, robot := pdid.New(3), pdid.New(3)
	// Another service's first, so that being sent only the job's says the
	// robot's was not let through.
	b.Publish(t.Context(), wrote("/app.RobotService/Patch", robot))
	b.Publish(t.Context(), wrote("/app.JobService/Patch", job))
	heard(t, sends, map[pdid.Id]string{job: "/app.JobService/Patch"})
}

func TestStreamOnAnyOtherPrefixHearsWhatItCovers(t *testing.T) {
	t.Run("a service's name without its closing slash", func(t *testing.T) {
		b, sends := streamOf(t, "/app.JobService")

		job, other := pdid.New(3), pdid.New(3)
		b.Publish(t.Context(), wrote("/app.RobotService/Patch", pdid.New(3)))
		b.Publish(t.Context(), wrote("/app.JobService/Patch", job))
		heard(t, sends, map[pdid.Id]string{job: "/app.JobService/Patch"})
		// A prefix and not a service, as it always was.
		b.Publish(t.Context(), wrote("/app.JobServiceTwo/Patch", other))
		heard(t, sends, map[pdid.Id]string{other: "/app.JobServiceTwo/Patch"})

		require.Equal(t, []Interest{{}}, b.opened)
	})
	t.Run("empty", func(t *testing.T) {
		b, sends := streamOf(t, "")

		job, robot := pdid.New(3), pdid.New(3)
		b.Publish(t.Context(), wrote("/app.JobService/Patch", job))
		heard(t, sends, map[pdid.Id]string{job: "/app.JobService/Patch"})
		b.Publish(t.Context(), wrote("/other.RobotService/Add", robot))
		heard(t, sends, map[pdid.Id]string{robot: "/other.RobotService/Add"})

		require.Equal(t, []Interest{{}}, b.opened)
	})
}

// leaving is a context whose caller leaves as soon as no more than `left`
// events are queued, seen from either way of asking: it puts the cancellation
// between two receives of one Next, which nothing outside of it can time.
type leaving struct {
	context.Context
	cancel context.CancelFunc
	events <-chan Event
	left   int
}

func (c leaving) look() {
	if len(c.events) <= c.left {
		c.cancel()
	}
}
func (c leaving) Done() <-chan struct{} { c.look(); return c.Context.Done() }
func (c leaving) Err() error            { c.look(); return c.Context.Err() }

const jobs = "/app.JobService/"

// queuedUp is a channel that holds `n` events and has room for no more.
func queuedUp(n int, at func(i int) Event) chan Event {
	c := make(chan Event, n)
	for i := range n {
		c <- at(i)
	}
	return c
}

func TestNextEndsWithItsCallerWhateverIsQueued(t *testing.T) {
	x := require.New(t)
	events := queuedUp(10, func(int) Event { return wrote(jobs+"Patch", pdid.New(3)) })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	// The first is taken, and the caller leaves before the second.
	_, err := Next(leaving{ctx, cancel, events, 9}, events, jobs)
	x.ErrorIs(err, context.Canceled)
	x.Len(events, 9, "it went on taking changes for a caller who had left")

	// One who had left already is told so, and not only when the channel is
	// empty. Repeated because a select picks either of two that are ready.
	for range 9 {
		_, err := Next(ctx, events, jobs)
		x.ErrorIs(err, context.Canceled)
	}
}

// TestNextAnswersWhileChangesGoOn: the channel is never found empty before the
// last call, as it is not while changes arrive as fast as they are taken.
func TestNextAnswersWhileChangesGoOn(t *testing.T) {
	method := func(i int) string { return fmt.Sprintf("%s%d", jobs, i) }

	t.Run("one row, as it was last", func(t *testing.T) {
		x := require.New(t)
		job := pdid.New(3)
		events := queuedUp(2*Backlog+10, func(i int) Event { return wrote(method(i), job) })
		for _, last := range []int{Backlog - 1, 2*Backlog - 1, 2*Backlog + 9} {
			ks, err := Next(t.Context(), events, jobs)
			x.NoError(err)
			x.Equal(map[pdid.Id]string{job: method(last)}, ks)
			x.Len(events, 2*Backlog+10-last-1)
		}
	})
	t.Run("counted in changes, and an event is taken whole", func(t *testing.T) {
		x := require.New(t)
		job := pdid.New(3)
		const rows = 1000
		events := queuedUp(7, func(i int) Event {
			v := Event{Method: method(i)}
			for range rows {
				v.Changes = append(v.Changes, Change{By: jobs + "Patch", Key: job})
			}
			return v
		})
		// The fifth is the one that passes the bound.
		for _, last := range []int{4, 6} {
			ks, err := Next(t.Context(), events, jobs)
			x.NoError(err)
			x.Equal(map[pdid.Id]string{job: method(last)}, ks)
			x.Len(events, 7-last-1)
		}
	})
	t.Run("of nothing but another service it answers nothing", func(t *testing.T) {
		x := require.New(t)
		job := pdid.New(3)
		events := queuedUp(2*Backlog+1, func(i int) Event {
			if i == 2*Backlog {
				return wrote(jobs+"Patch", job)
			}
			return wrote("/app.RobotService/Patch", job)
		})
		ks, err := Next(t.Context(), events, jobs)
		x.NoError(err)
		x.Equal(map[pdid.Id]string{job: jobs + "Patch"}, ks)
	})
}

// TestNextTakesAllThatWaits: as much as a subscriber may have waiting is one
// answer, each row once.
func TestNextTakesAllThatWaits(t *testing.T) {
	x := require.New(t)
	rows := []pdid.Id{pdid.New(3), pdid.New(3), pdid.New(3)}
	events := queuedUp(Backlog, func(i int) Event { return wrote(jobs+"Patch", rows[i%len(rows)]) })
	ks, err := Next(t.Context(), events, jobs)
	x.NoError(err)
	x.Len(ks, len(rows))
	x.Empty(events)
}

func TestNextOfAClosedChannelIsBehind(t *testing.T) {
	x := require.New(t)
	for _, n := range []int{0, 1, 10} {
		events := queuedUp(n, func(int) Event { return wrote(jobs+"Patch", pdid.New(3)) })
		close(events)
		_, err := Next(t.Context(), events, jobs)
		x.ErrorIs(err, ErrBehind)
	}

	// Past the bound the end is the next call's to reach.
	events := queuedUp(Backlog+1, func(int) Event { return wrote(jobs+"Patch", pdid.New(3)) })
	close(events)
	_, err := Next(t.Context(), events, jobs)
	x.NoError(err)
	_, err = Next(t.Context(), events, jobs)
	x.ErrorIs(err, ErrBehind)
}
