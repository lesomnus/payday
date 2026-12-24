package serve_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/lesomnus/otx/log"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/serve"
)

const (
	saidNotReady = "not ready"
	saidReady    = "ready again"
)

// probe is what `h` answers a prober.
func probe(ctx context.Context, h http.Handler) (int, string) {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil))

	return w.Code, w.Body.String()
}

func TestLiveAnswers(t *testing.T) {
	x := require.New(t)

	code, body := probe(t.Context(), serve.Live())
	x.Equal(http.StatusOK, code)
	x.Equal("ok\n", body)
}

// TestReadyIsWhatItsChecksSay: and what one failed with is in the log, once,
// and not in the answer.
func TestReadyIsWhatItsChecksSay(t *testing.T) {
	x := require.New(t)

	said := &stopLog{}
	ctx, stop := context.WithCancel(log.Into(context.Background(), slog.New(said)))
	defer stop()

	var first, second error
	h := serve.Ready(ctx,
		func(context.Context) error { return first },
		func(context.Context) error { return second },
	)
	is := func(want int, lines int, again int) {
		t.Helper()
		code, body := probe(t.Context(), h)
		x.Equal(want, code)
		x.NotContains(body, "10.0.0.1", "whoever asks is told where the database is")
		x.Equal(lines, said.about(saidNotReady))
		x.Equal(again, said.about(saidReady))
	}

	is(200, 0, 0)
	second = errors.New("dial 10.0.0.1: refused")
	is(503, 1, 0)
	is(503, 1, 0)
	first = errors.New("another")
	is(503, 2, 0)
	first, second = nil, nil
	is(200, 2, 1)
	is(200, 2, 1)

	stop()
	code, body := probe(t.Context(), h)
	x.Equal(503, code, "a server that is stopping is ready")
	x.Equal("stopping\n", body)
	x.Equal(2, said.about(saidNotReady), "a stop is said as a check that fails")

	code, _ = probe(t.Context(), serve.Ready(t.Context()))
	x.Equal(200, code, "with nothing to check")
}

// TestReadyAnswersInTime: the checks have one bound between them, and a prober
// that hangs up is not a check that failed.
func TestReadyAnswersInTime(t *testing.T) {
	x := require.New(t)

	said := &stopLog{}
	ctx := log.Into(t.Context(), slog.New(said))
	h := serve.Ready(ctx,
		func(ctx context.Context) error {
			select {
			case <-time.After(500 * time.Millisecond):
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
		func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() },
	)

	gone, hangup := context.WithCancel(t.Context())
	hangup()
	probe(gone, h)
	x.Zero(said.about(saidNotReady), "a prober hung up, and the log says a check fails")

	began := time.Now()
	code, _ := probe(t.Context(), h)
	x.Equal(503, code)
	x.GreaterOrEqual(time.Since(began), 700*time.Millisecond)
	x.Less(time.Since(began), 1200*time.Millisecond, "each check had a bound of its own")
	x.Equal(1, said.about(saidNotReady))
}
