package watch

import (
	"fmt"
	"runtime"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// These two are for the race detector, which CI runs them under
// (`.github/workflows/ci.yml`), and hold without it too. Each is in a bubble of
// synctest's, which does not end while a goroutine of it is left: a backlog's
// that did not go is a test that fails.

// numbered is event `i` of publisher `p`, of so many changes a service made.
func numbered(p, i, changes int, service string) Event {
	v := Event{Method: fmt.Sprintf("%d/%d", p, i), Changes: make([]Change, changes)}
	for j := range v.Changes {
		v.Changes[j].By = service + "Patch"
	}
	return v
}

// unbroken fails the test unless each publisher's events are there from its
// first and in its order, with none skipped, and answers how many each had.
func unbroken(t *testing.T, who string, vs []Event) map[int]int {
	t.Helper()
	n := map[int]int{}
	for _, v := range vs {
		var p, i int
		_, err := fmt.Sscanf(v.Method, "%d/%d", &p, &i)
		require.NoError(t, err)
		require.Equal(t, n[p], i, "%s: what it was sent of publisher %d has a gap or is out of order", who, p)
		n[p]++
	}
	return n
}

// TestAFanoutInUseFromEverySide: several publishers at once, to subscribers that
// read at once, read slowly, leave part way and never read, with the Fanout
// closed at the end or in the middle of it.
func TestAFanoutInUseFromEverySide(t *testing.T) {
	const (
		publishers = 4
		each       = 500
		own        = "/app.RobotService/"
		others     = "/app.JobService/"
	)
	for _, closed := range []bool{false, true} {
		t.Run(fmt.Sprintf("closed in the middle=%v", closed), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var hub Fanout
				type subscriber struct {
					name string
					// after how many it leaves; 0 stays, and -1 reads
					// nothing until everything was published.
					leaves int
					// gone is one that reads nothing once it left, as a
					// stream that returned does not.
					gone  bool
					pause func(n int)
					got   []Event
					s     *Subscription
				}
				at := func(name string, leaves int, pause func(int)) *subscriber {
					// Its own service's alone: all of that together fits in a
					// backlog, so however slowly it reads it may not be cut.
					interest := Interest{Service: own}
					if leaves < 0 {
						interest = Interest{}
					}
					s, err := hub.Open(t.Context(), interest)
					require.NoError(t, err)
					return &subscriber{name: name, leaves: leaves, pause: pause, s: s}
				}
				require.LessOrEqual(t, publishers*each, Backlog)

				subs := []*subscriber{
					at("quick", 0, func(int) {}),
					at("yielding", 0, func(int) { runtime.Gosched() }),
					// Time passes here once everybody waits, so this is one
					// that reads after all of it was published.
					at("slow", 0, func(n int) {
						if n%100 == 0 {
							time.Sleep(time.Millisecond)
						}
					}),
					at("leaves early", 10, func(int) {}),
					at("leaves behind", 300, func(int) { runtime.Gosched() }),
					at("leaves for good", 300, func(n int) {
						if n == 300 {
							// What is handed over next is waiting for room
							// by then, and nobody will make it any.
							time.Sleep(time.Millisecond)
						}
					}),
					at("stalled", -1, func(int) {}),
					at("stalled too", -1, func(int) {}),
				}

				subs[5].gone = true

				published := make(chan struct{})
				var reading sync.WaitGroup
				for _, v := range subs {
					reading.Go(func() {
						if v.leaves < 0 {
							<-published
						}
						// Ends when the channel is closed, which every one of
						// them is, and once: closing it again is a panic.
						for e := range v.s.Events {
							v.got = append(v.got, e)
							v.pause(len(v.got))
							if len(v.got) == v.leaves {
								v.s.Close()
								if v.gone {
									return
								}
							}
						}
						v.s.Close()
					})
				}

				var publishing sync.WaitGroup
				half := make(chan struct{})
				for p := range publishers {
					publishing.Go(func() {
						for i := range each {
							if p == 0 && i == each/2 {
								close(half)
							}
							hub.Publish(numbered(p, i, 1, own))
						}
					})
				}
				// What the stalled two are cut by, among the rest.
				publishing.Go(func() {
					for i := range 10 {
						hub.Publish(numbered(publishers, i, Backlog/8, others))
						runtime.Gosched()
					}
				})
				if closed {
					publishing.Go(func() {
						<-half
						hub.Close()
					})
				}
				publishing.Wait()
				close(published)
				if !closed {
					// The stalled are gone, and those that stay are not.
					hub.mu.Lock()
					for b := range hub.to {
						require.Equal(t, own, hub.to[b].Service, "a subscriber that read nothing was not cut")
					}
					hub.mu.Unlock()
					// Everything published is theirs before the end is.
					synctest.Wait()
					time.Sleep(time.Second)
					hub.Close()
				}
				reading.Wait()

				for _, v := range subs {
					n := unbroken(t, v.name, v.got)
					if closed || v.leaves != 0 {
						continue
					}
					for p := range publishers {
						require.Equal(t, each, n[p], "%s: lost what publisher %d said last", v.name, p)
					}
					// One order for everybody, across publishers too.
					for i := range v.got {
						require.Equal(t, subs[0].got[i].Method, v.got[i].Method, "%s: event %d", v.name, i)
					}
				}
			})
		})
	}
}

// TestASubscriberAtItsLimitIsNotCut: one that always has as much waiting as it
// may and never more, because an event is published for each it took. It is
// there that whether an event was just taken decides whether it is cut. Then
// the same, with it leaving in the middle.
func TestASubscriberAtItsLimitIsNotCut(t *testing.T) {
	const (
		changes = 32
		room    = Backlog / changes
		events  = 20 * room
	)
	require.Greater(t, room, ready, "or none of it waits past the channel")
	for _, leaves := range []int{0, events / 2} {
		t.Run(fmt.Sprintf("leaves after %d", leaves), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var hub Fanout
				s, err := hub.Open(t.Context(), Interest{})
				require.NoError(t, err)

				taken := make(chan struct{}, room+events)
				for range room {
					taken <- struct{}{}
				}
				full := make(chan struct{})
				var publishing sync.WaitGroup
				publishing.Go(func() {
					for i := range events {
						if _, ok := <-taken; !ok {
							return
						}
						hub.Publish(numbered(0, i, changes, "/app.RobotService/"))
						if i == room-1 {
							close(full)
						}
					}
				})

				<-full
				var got []Event
				for v := range s.Events {
					got = append(got, v)
					taken <- struct{}{}
					// Leaving is beside a Publish that may be asking about it
					// now, and nothing is read after, as a stream does not.
					if len(got) == leaves || len(got) == events {
						break
					}
				}
				s.Close()
				close(taken)
				publishing.Wait()

				unbroken(t, "the subscriber", got)
				if leaves == 0 {
					require.Len(t, got, events, "cut with no more waiting than it may have")
				}
			})
		})
	}
}
