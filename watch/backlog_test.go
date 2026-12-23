package watch

import (
	"fmt"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"
)

func call(rows int) Event {
	return Event{Changes: make([]Change, rows)}
}

// TestABacklogIsCountedInChanges: a subscriber that reads nothing is cut once
// it has [Backlog] changes waiting and one more, however few events they came
// in, since that is the broker's to decide.
func TestABacklogIsCountedInChanges(t *testing.T) {
	for _, rows := range []int{1, 64, 1024} {
		t.Run(fmt.Sprint(rows), func(t *testing.T) {
			var hub Fanout
			s, err := hub.Open(t.Context(), Interest{})
			require.NoError(t, err)
			defer s.Close()

			for range Backlog / rows {
				hub.Publish(call(rows))
			}
			require.Len(t, hub.to, 1, "cut at the backlog, and not past it")
			hub.Publish(call(1))
			require.Empty(t, hub.to)

			// Told, and not left on what it had.
			for range s.Events {
			}
		})
	}
}

// TestWhatWaitsIsTakenInOrder: a backlog larger than the channel is all there,
// each once and in the order it was published, with what is published while it
// is being read after it.
func TestWhatWaitsIsTakenInOrder(t *testing.T) {
	var hub Fanout
	s, err := hub.Open(t.Context(), Interest{})
	require.NoError(t, err)
	defer s.Close()

	publish := func(i int) { hub.Publish(Event{Method: fmt.Sprint(i), Changes: make([]Change, 1)}) }
	for i := range Backlog {
		publish(i)
	}
	for i := range 2 * Backlog {
		require.Equal(t, fmt.Sprint(i), (<-s.Events).Method)
		// One in, for one out: what was taken makes room.
		if i < Backlog {
			publish(Backlog + i)
		}
	}
}

// TestACallLargerThanTheBacklogReachesOneWhoKeptUp: with nothing waiting it is
// no sign of having fallen behind.
func TestACallLargerThanTheBacklogReachesOneWhoKeptUp(t *testing.T) {
	var hub Fanout
	s, err := hub.Open(t.Context(), Interest{})
	require.NoError(t, err)
	defer s.Close()

	for range 3 {
		hub.Publish(call(3 * Backlog))
		require.Len(t, (<-s.Events).Changes, 3*Backlog)
	}
}

// TestABacklogIsBoundedInBytes, since a few changes can hold as much as many.
func TestABacklogIsBoundedInBytes(t *testing.T) {
	var hub Fanout
	s, err := hub.Open(t.Context(), Interest{})
	require.NoError(t, err)
	defer s.Close()

	large := Event{Changes: []Change{{Patch: make([]byte, BacklogBytes/8)}}}
	for range 8 {
		hub.Publish(large)
	}
	require.Len(t, hub.to, 1)
	hub.Publish(large)
	require.Empty(t, hub.to)
}

// TestClosingWhileMoreWaitsThanFits: a stream may end while what waits for it
// is being handed over.
func TestClosingWhileMoreWaitsThanFits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var hub Fanout
		s, err := hub.Open(t.Context(), Interest{})
		require.NoError(t, err)
		for range 2 * ready {
			hub.Publish(call(1))
		}
		synctest.Wait()
		s.Close()
		s.Close()
		n := 0
		for range s.Events {
			n++
		}
		require.LessOrEqual(t, n, ready+1)
	})
}
