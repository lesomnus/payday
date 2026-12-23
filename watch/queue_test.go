package watch

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lesomnus/otx/log"
	"github.com/stretchr/testify/require"
)

// TestAQueueNobodyDrainsIsSaid: while the oldest change has waited longer than
// it may, and not for a queue that is empty, moving, or drained at an interval
// that is itself long.
func TestAQueueNobodyDrainsIsSaid(t *testing.T) {
	for _, c := range []struct {
		name  string
		every time.Duration
		age   time.Duration
		err   error
		want  string
	}{
		{name: "empty", age: -1},
		{name: "moving", every: time.Second, age: time.Minute},
		{name: "at the bound", every: time.Second, age: Late + time.Second},
		{name: "past it", every: time.Second, age: Late + 2*time.Second, want: "queued changes are not being published"},
		{name: "an interval as long", every: time.Hour, age: time.Hour},
		{name: "cannot tell", err: errors.New("no such table"), want: "cannot tell"},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var out bytes.Buffer
				ctx, cancel := context.WithCancel(log.Into(t.Context(), slog.New(slog.NewTextHandler(&out, nil))))
				done := make(chan struct{})
				go func() {
					defer close(done)
					WarnLate(ctx, c.every, func(context.Context) (time.Time, error) {
						if c.age < 0 || c.err != nil {
							return time.Time{}, c.err
						}
						return time.Now().Add(-c.age), nil
					})
				}()

				time.Sleep(Late - time.Second)
				synctest.Wait()
				require.Empty(t, out.String(), "a deployment just started has a queue it has not come to yet")

				time.Sleep(2*Late + 2*time.Second)
				cancel()
				<-done
				if c.want == "" {
					require.Empty(t, out.String())
					return
				}
				require.Equal(t, 3, strings.Count(out.String(), "level=WARN"), "once each interval:\n%s", out.String())
				require.Contains(t, out.String(), c.want)
			})
		})
	}
}

// TestAPacedCatchUpDoesNotCutWhoTakesAtItsRate: a queue many times a backlog,
// published to a subscriber that takes exactly as many a second as the drain
// may publish.
func TestAPacedCatchUpDoesNotCutWhoTakesAtItsRate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const queued = 5 * Backlog
		var hub Fanout
		s, err := hub.Open(t.Context(), Interest{})
		require.NoError(t, err)
		defer s.Close()

		go func() {
			var p Pace
			for range queued {
				hub.Publish(call(1))
				p.Published(t.Context(), call(1))
			}
		}()
		for i := range queued {
			_, ok := <-s.Events
			require.True(t, ok, "cut after %d of %d", i, queued)
			time.Sleep(time.Second / DrainRate)
		}
	})
}

func TestAPaceHoldsWhatChangesHoldToo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var p Pace
		began := time.Now()
		p.Published(t.Context(), Event{Changes: []Change{{Patch: make([]byte, drainBytes)}}})
		require.Equal(t, time.Second, time.Since(began))

		// Time that went by is not saved up.
		time.Sleep(time.Hour)
		began = time.Now()
		p.Published(t.Context(), call(DrainRate))
		require.Equal(t, time.Second, time.Since(began))

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		began = time.Now()
		p.Published(ctx, call(DrainRate))
		require.Zero(t, time.Since(began), "a loop that was stopped waits for nothing")
	})
}
