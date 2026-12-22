package watch

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/lesomnus/payday/frame"
)

func TestCustomTransactionDiscardsFailedAttempt(t *testing.T) {
	w := New(Memory())
	events, stop := w.Subscribe()
	defer stop()
	_, err := w.Unary()(t.Context(), nil, &grpc.UnaryServerInfo{FullMethod: "/app/Custom"}, func(ctx context.Context, _ any) (any, error) {
		err := w.Transaction(ctx, "/direct/attempt", func(ctx context.Context) error {
			w.Note(ctx, Change{Method: "rolled-back"})
			return errors.New("rollback")
		})
		require.Error(t, err)
		return nil, w.Transaction(ctx, "/direct/attempt", func(ctx context.Context) error {
			require.Equal(t, "/app/Custom", CallMethod(ctx, "fallback"))
			w.Note(ctx, Change{Method: "committed"})
			return nil
		})
	})
	require.NoError(t, err)
	got := <-events
	require.Len(t, got.Changes, 1)
	require.Equal(t, "committed", got.Changes[0].Method)
}

// What a call wrote and which call it is are one app's, as its frame is: a
// server of another app in the same process, entered with the context of this
// app's call, announces nothing on this app's broker and names its own method.
func TestAnotherAppsWritesAreNotThisCallsChanges(t *testing.T) {
	w := New(Memory())
	events, stop := w.Subscribe()
	defer stop()

	ctx := frame.Serving(t.Context(), "app")
	_, err := w.Unary()(ctx, nil, &grpc.UnaryServerInfo{FullMethod: "/app/Custom"}, func(ctx context.Context, _ any) (any, error) {
		other := frame.For(ctx, "other")
		require.Equal(t, "/other/Own", CallMethod(other, "/other/Own"), "the other app named this app's method")
		w.Note(other, Change{Method: "the other app's"})

		require.Equal(t, "/app/Custom", CallMethod(frame.For(ctx, "app"), "fallback"))
		w.Note(frame.For(ctx, "app"), Change{Method: "this app's"})
		return nil, nil
	})
	require.NoError(t, err)
	got := <-events
	require.Len(t, got.Changes, 1)
	require.Equal(t, "this app's", got.Changes[0].Method)
}
