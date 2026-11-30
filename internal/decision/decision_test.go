package decision_test

import (
	"context"
	"runtime"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/internal/decision"
)

// Each test runs in a synctest bubble: time is fake, and synctest.Wait says
// every goroutine of the test is blocked -- so "it is waiting" is something a
// test knows rather than sleeps for.

type take = func(context.Context, func() func(context.Context) error) error

func answered() func() func(context.Context) error {
	return func() func(context.Context) error { return func(context.Context) error { return nil } }
}

// occupy takes the one slot of a bound through `by` with a callee that keeps
// it until the returned function is called; that waits for the call to end
// and answers what it did.
func occupy(by take) func() error {
	release, done := make(chan struct{}), make(chan error, 1)
	go func() {
		done <- by(context.Background(), func() func(context.Context) error {
			return func(context.Context) error { <-release; return nil }
		})
	}()
	synctest.Wait()
	return func() error {
		close(release)
		return <-done
	}
}

// TestRunFailsAtOnceWithEverySlotTaken: what admission and a sink's reads are
// held to -- somebody is waiting on them.
func TestRunFailsAtOnceWithEverySlotTaken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := decision.NewBound(time.Minute, 1, "busy", "failed")
		release := occupy(b.Run)

		start := time.Now()
		err := b.Run(t.Context(), answered())
		require.Equal(t, codes.ResourceExhausted, status.Code(err))
		require.Equal(t, "busy", status.Convert(err).Message())
		require.Zero(t, time.Since(start))
		require.NoError(t, release())
	})
}

// TestWaitWaitsForASlotAFinishingCallGivesBack, within its timeout.
func TestWaitWaitsForASlotAFinishingCallGivesBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := decision.NewBound(time.Minute, 1, "busy", "failed")
		release := occupy(b.Wait)

		done := make(chan error, 1)
		go func() { done <- b.Wait(t.Context(), answered()) }()
		time.Sleep(30 * time.Second)
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("answered with every slot taken: %v", err)
		default:
		}

		require.NoError(t, release())
		require.NoError(t, <-done)
	})
}

// TestWaitIsBoundedByTheTimeout: with every slot held by a callee that never
// returns -- one that ignores cancellation keeps its slot until it does -- a
// wait ends after the timeout, ResourceExhausted in the busy words, rather
// than never.
func TestWaitIsBoundedByTheTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := decision.NewBound(time.Second, 1, "busy", "failed")
		never := make(chan struct{})
		defer close(never)
		first := make(chan error, 1)
		go func() {
			first <- b.Wait(t.Context(), func() func(context.Context) error {
				return func(context.Context) error { <-never; return nil }
			})
		}()
		synctest.Wait()

		start := time.Now()
		err := b.Wait(t.Context(), answered())
		require.Equal(t, codes.ResourceExhausted, status.Code(err))
		require.Equal(t, "busy", status.Convert(err).Message())
		require.Equal(t, time.Second, time.Since(start))

		// The one holding the slot was abandoned at its own timeout, and still
		// holds it; so the next waits its timeout and is refused too.
		require.Equal(t, codes.DeadlineExceeded, status.Code(<-first))
		start = time.Now()
		require.Equal(t, codes.ResourceExhausted, status.Code(b.Wait(t.Context(), answered())))
		require.Equal(t, time.Second, time.Since(start))
	})
}

// TestWaitIsAbandonedWhenItsContextEnds while it waits, at once and with the
// context's own answer, and takes no slot with it.
func TestWaitIsAbandonedWhenItsContextEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := decision.NewBound(time.Minute, 1, "busy", "failed")
		release := occupy(b.Run)

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- b.Wait(ctx, answered()) }()
		synctest.Wait() // waiting for the slot, past its first look at ctx
		start := time.Now()
		cancel()
		require.Equal(t, codes.Canceled, status.Code(<-done))
		require.Zero(t, time.Since(start))

		require.NoError(t, release())
		require.NoError(t, b.Run(t.Context(), answered()), "the abandoned wait kept a slot")
	})
}

// TestWaitsTimeoutBoundsTheCalleeOnceItHasASlot: a caller that waited most of
// the timeout for its slot is given the whole of it again for its callee, and
// the callee is bounded by it all the same.
func TestWaitsTimeoutBoundsTheCalleeOnceItHasASlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := decision.NewBound(time.Second, 1, "busy", "failed")
		release := occupy(b.Wait)

		done := make(chan error, 1)
		start := time.Now()
		go func() {
			done <- b.Wait(t.Context(), func() func(context.Context) error {
				return func(ctx context.Context) error { <-ctx.Done(); return nil }
			})
		}()
		time.Sleep(900 * time.Millisecond)
		synctest.Wait()
		require.NoError(t, release())

		require.Equal(t, codes.DeadlineExceeded, status.Code(<-done))
		require.Equal(t, 1900*time.Millisecond, time.Since(start))
	})
}

// TestAPanicWhilePreparingGivesTheSlotBack, for Run and for Wait: it is
// Unavailable in the failed words, as a callee's panic is, and the one slot
// is free afterwards.
func TestAPanicWhilePreparingGivesTheSlotBack(t *testing.T) {
	for name, by := range map[string]func(*decision.Bound) take{
		"run":  func(b *decision.Bound) take { return b.Run },
		"wait": func(b *decision.Bound) take { return b.Wait },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := decision.NewBound(time.Second, 1, "busy", "failed")
				err := by(b)(t.Context(), func() func(context.Context) error { panic("copying") })
				require.Equal(t, codes.Unavailable, status.Code(err))
				require.Equal(t, "failed", status.Convert(err).Message())

				start := time.Now()
				require.NoError(t, by(b)(t.Context(), answered()), "the slot was lost")
				require.Zero(t, time.Since(start))
			})
		})
	}
}

// TestACalleeThatEndsWithoutAnsweringIsNoYes, for Run and for Wait: a callee
// that ends by runtime.Goexit -- a test's fake calling t.FailNow inside it --
// never returned an answer, and is Unavailable in the failed words, as a
// panic is, where it was read as the nil its goroutine left: success. Its
// slot is given back.
func TestACalleeThatEndsWithoutAnsweringIsNoYes(t *testing.T) {
	for name, by := range map[string]func(*decision.Bound) take{
		"run":  func(b *decision.Bound) take { return b.Run },
		"wait": func(b *decision.Bound) take { return b.Wait },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := decision.NewBound(time.Second, 1, "busy", "failed")
				err := by(b)(t.Context(), func() func(context.Context) error {
					return func(context.Context) error { runtime.Goexit(); return nil }
				})
				require.Equal(t, codes.Unavailable, status.Code(err))
				require.Equal(t, "failed", status.Convert(err).Message())

				start := time.Now()
				require.NoError(t, by(b)(t.Context(), answered()), "the slot was lost")
				require.Zero(t, time.Since(start))
			})
		})
	}
}
