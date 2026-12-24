package serve_test

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/lesomnus/otx/log"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/lesomnus/payday/serve"
)

const (
	saidDraining = "stopping: draining"
	saidFell     = "stopping: a gRPC listener failed"
)

// draining is an app that stops as `s` says, with its loops beside it and
// [serve.Ready] on its HTTP listener.
type draining struct {
	grpcAt string
	httpAt string
	said   *stopLog

	// told is closed when the loop is told to stop, and a loop that is sent an
	// error fails with it.
	told  chan struct{}
	fails chan error

	ended chan error
}

func drains(t *testing.T, ctx context.Context, s serve.Stop, on ...net.Listener) *draining {
	t.Helper()

	v := &draining{said: &stopLog{}, told: make(chan struct{}), fails: make(chan error, 1), ended: make(chan error, 1)}
	ctx = log.Into(ctx, slog.New(v.said))
	l, hl := listen(t), listen(t)
	v.grpcAt, v.httpAt = l.Addr().String(), hl.Addr().String()

	go func() {
		v.ended <- s.Beside(ctx,
			func(ctx context.Context) error {
				select {
				case <-ctx.Done():
					close(v.told)
					return nil
				case err := <-v.fails:
					return err
				}
			},
			func(ctx context.Context) error {
				return s.Serve(ctx, serve.Plane{
					Grpc: healthy(s),
					On:   append(on, l),
					Http: []serve.Http{{Server: serve.NewHttp(ctx, serve.Ready(ctx), nil), On: []net.Listener{hl}}},
				})
			},
		)
	}()
	require.Equal(t, http.StatusOK, v.probe(t))

	return v
}

// probe asks over a connection of its own, as a prober does, and is 0 where
// nobody answers.
func (v *draining) probe(t *testing.T) int {
	t.Helper()

	res, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Get("http://" + v.httpAt)
	if err != nil {
		return 0
	}
	res.Body.Close()

	return res.StatusCode
}

// call makes a call over a connection of its own.
func (v *draining) call(t *testing.T) error {
	t.Helper()

	conn, err := grpc.NewClient(v.grpcAt, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer conn.Close()
	_, err = healthpb.NewHealthClient(conn).Check(t.Context(), &healthpb.HealthCheckRequest{})

	return err
}

// within is what the app ended with, which it did before `d`.
func (v *draining) within(t *testing.T, d time.Duration, why string) error {
	t.Helper()

	select {
	case err := <-v.ended:
		return err
	case <-time.After(d):
		require.FailNow(t, why)
		return nil
	}
}

func isTold(told <-chan struct{}) bool {
	select {
	case <-told:
		return true
	default:
		return false
	}
}

// long is a stop whose drain is longer than any of these tests, for what ends
// one early.
var long = func() serve.Stop {
	s := soon
	s.Drain = time.Hour

	return s
}()

func TestADrainIsInWhatAStopTakes(t *testing.T) {
	x := require.New(t)

	x.Equal(soon.Limit()+time.Hour, long.Limit())
	x.Equal(soon.Total()+time.Hour, long.Total())
	x.Equal(payday.Limit(), serve.Stop{Drain: -time.Second}.Limit(), "less than none")
}

// TestAServerThatDrainsStillAnswers: new calls on new connections, with its
// loops beside it, and says it is not ready; and stops as ever when that is
// over.
func TestAServerThatDrainsStillAnswers(t *testing.T) {
	x := require.New(t)

	s := soon
	s.Drain = 2 * time.Second
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	v := drains(t, ctx, s)

	began := time.Now()
	stop()
	x.Equal(http.StatusServiceUnavailable, v.probe(t), "ready, and told to stop")
	x.NoError(v.call(t))
	x.False(isTold(v.told), "calls are answered, and the loops were told to stop")
	x.Zero(v.said.about(saidStopping), "the stop began before the drain was over")
	x.Less(time.Since(began), s.Drain, "too slow a machine for this to say anything")

	x.NoError(v.within(t, s.Limit()+stopSlack, "the drain is not in what the stop takes"))
	x.GreaterOrEqual(time.Since(began), s.Drain, "the drain was cut short")
	x.True(isTold(v.told), "the loops were not told")
	x.Zero(v.probe(t))
	x.Error(v.call(t))
	x.Equal(1, v.said.about(saidDraining))
	x.Equal(1, v.said.about(saidStopping))
	x.Zero(v.said.about(saidLoop))
}

// TestAServerWithNoDrainHasNone: the zero, and the listeners close and the
// loops are told at the signal.
func TestAServerWithNoDrainHasNone(t *testing.T) {
	x := require.New(t)

	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	v := drains(t, ctx, soon)
	holds(t, v.grpcAt)

	stop()
	refuses(t, v.grpcAt, "the listener is open")
	x.Eventually(func() bool { return isTold(v.told) }, soon.ShutdownGrace/2, 5*time.Millisecond)
	x.NoError(v.within(t, soon.Limit()+stopSlack, "it does not end"))
	x.Zero(v.said.about(saidDraining))
}

// TestAListenerThatFailsEndsTheDrain: there is nothing left to go on with. The
// stop was asked for all the same, so it is the log that says it.
func TestAListenerThatFailsEndsTheDrain(t *testing.T) {
	x := require.New(t)

	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	fails := make(chan error, 1)
	v := drains(t, ctx, long, failing{listen(t), fails})

	stop()
	x.Eventually(func() bool { return v.said.about(saidDraining) == 1 }, 10*time.Second, 5*time.Millisecond)
	fails <- errors.New("fell over")
	x.NoError(v.within(t, soon.Limit()+stopSlack, "a listener failed, and the drain goes on"))
	x.Equal(1, v.said.about(saidFell))
	x.True(isTold(v.told))
}

// TestALoopThatFailsLeavesNoDrain: what is answered after it would be left for
// a loop that is not there, whether it fails before the signal or after.
func TestALoopThatFailsLeavesNoDrain(t *testing.T) {
	fell := errors.New("fell over")

	t.Run("before the signal", func(t *testing.T) {
		x := require.New(t)
		v := drains(t, t.Context(), long)

		v.fails <- fell
		x.ErrorIs(v.within(t, soon.Limit()+stopSlack, "a loop failed, and the server drains"), fell)
		x.Zero(v.said.about(saidDraining))
	})
	t.Run("while it drains", func(t *testing.T) {
		x := require.New(t)
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		v := drains(t, ctx, long)

		stop()
		x.Eventually(func() bool { return v.said.about(saidDraining) == 1 }, 10*time.Second, 5*time.Millisecond)
		v.fails <- fell
		x.ErrorIs(v.within(t, soon.Limit()+stopSlack, "a loop failed, and the drain goes on"), fell)
	})
}

// TestASecondSignalChangesNoDrain: a context ends once, so with the signals
// taken as `pd new` writes it, a second is taken and says nothing new. A stop
// is bounded, and whoever cannot wait for it kills.
func TestASecondSignalChangesNoDrain(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a process cannot signal itself")
	}
	x := require.New(t)

	// Beside the app's own, so that this knows when each has come.
	came := make(chan os.Signal, 2)
	signal.Notify(came, syscall.SIGTERM)
	defer signal.Stop(came)
	ctx, stop := signal.NotifyContext(t.Context(), syscall.SIGTERM)
	defer stop()

	s := soon
	s.Drain = 2 * time.Second
	v := drains(t, ctx, s)
	self, err := os.FindProcess(os.Getpid())
	x.NoError(err)

	began := time.Now()
	for range 2 {
		x.NoError(self.Signal(syscall.SIGTERM))
		<-came
		x.Eventually(func() bool { return v.probe(t) == http.StatusServiceUnavailable }, s.Drain/2, 5*time.Millisecond)
		x.NoError(v.call(t))
	}
	x.NoError(v.within(t, s.Limit()+stopSlack, "it does not end"))
	x.GreaterOrEqual(time.Since(began), s.Drain, "the second signal cut the drain short")
}

// TestALoopHasTheRestOfTheStopAfterADrain: one that does not end is left within
// what the whole takes, the drain counted once.
func TestALoopHasTheRestOfTheStopAfterADrain(t *testing.T) {
	x := require.New(t)

	s := soon
	s.Drain = 500 * time.Millisecond
	said := &stopLog{}
	ctx, stop := context.WithCancel(log.Into(context.Background(), slog.New(said)))
	stop()
	never := make(chan struct{})
	defer close(never)

	var told atomic.Int64
	began := time.Now()
	x.NoError(s.Beside(ctx,
		func(ctx context.Context) error {
			<-ctx.Done()
			told.Store(int64(time.Since(began)))
			<-never
			return nil
		},
		func(ctx context.Context) error { <-ctx.Done(); time.Sleep(s.Limit()); return nil },
	))
	x.GreaterOrEqual(time.Duration(told.Load()), s.Drain)
	x.Less(time.Since(began), s.Limit()+time.Second)
	x.Equal(1, said.about(saidLoop))
}
