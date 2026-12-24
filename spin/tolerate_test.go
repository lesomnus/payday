package spin_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lesomnus/otx/log"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/spin"
)

// TestAToleratedPassDoesNotEndTheLoop, and each failure is said.
func TestAToleratedPassDoesNotEndTheLoop(t *testing.T) {
	x := require.New(t)

	var said bytes.Buffer
	ctx, cancel := context.WithCancel(log.Into(t.Context(), slog.New(slog.NewTextHandler(&said, nil))))
	defer cancel()

	var n atomic.Int32
	err := spin.Run(ctx, seq(spin.Every(time.Millisecond, spin.Tolerate("acme: a sweep", func(context.Context) error {
		if n.Add(1) == 3 {
			cancel()
			return nil
		}

		return errors.New("the database blinked")
	}))))
	x.NoError(err)
	x.Equal(int32(3), n.Load())
	x.Equal(2, bytes.Count(said.Bytes(), []byte(`level=WARN msg="acme: a sweep failed"`)), said.String())
	x.Contains(said.String(), `err="the database blinked"`)
}

func TestToleratedAndTheContextEnding(t *testing.T) {
	for _, tc := range []struct {
		name  string
		ended bool
		err   error
		said  bool
	}{
		{"the end", true, fmt.Errorf("list: %w", context.Canceled), false},
		{"the end, as a server says it", true, status.Error(codes.Canceled, "context canceled"), false},
		{"another failure while it ends", true, errors.New("the table is gone"), true},
		{"a cancellation out of nowhere", false, context.Canceled, true},
		{"a timeout of the pass's own", false, context.DeadlineExceeded, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)

			var said bytes.Buffer
			ctx, cancel := context.WithCancel(log.Into(t.Context(), slog.New(slog.NewTextHandler(&said, nil))))
			defer cancel()
			if tc.ended {
				cancel()
			}

			x.NoError(spin.Tolerate("acme: a sweep", func(context.Context) error { return tc.err })(ctx))
			x.Equal(tc.said, said.Len() > 0, said.String())
		})
	}
}
