package serve_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/lesomnus/otx/log"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/lesomnus/payday/access"
	"github.com/lesomnus/payday/serve"
)

// soon is a stop whose parts are short, for what is not about their length.
var soon = serve.Stop{ShutdownGrace: time.Second, CutGrace: 300 * time.Millisecond, LastWrite: 300 * time.Millisecond, CloseGrace: 100 * time.Millisecond, TelemetryGrace: 100 * time.Millisecond}

func listen(t *testing.T) net.Listener {
	t.Helper()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { l.Close() })

	return l
}

// healthy is a gRPC server `s` made, with a call to make and a stream to hold.
func healthy(s serve.Stop) *grpc.Server {
	g := s.NewServer()
	healthpb.RegisterHealthServer(g, health.NewServer())

	return g
}

// holds opens a stream at `addr`, which keeps its server from draining.
func holds(t *testing.T, addr string) {
	t.Helper()
	x := require.New(t)

	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	x.NoError(err)
	t.Cleanup(func() { conn.Close() })
	v, err := healthpb.NewHealthClient(conn).Watch(t.Context(), &healthpb.HealthCheckRequest{})
	x.NoError(err)
	_, err = v.Recv()
	x.NoError(err)
}

// TestWhatCouldNotBeStoppedIsNotServed: what a stop needs is asked for as the
// server starts, and not found missing as it stops; and a listener that was
// handed over is closed all the same, so that nothing waits on one nobody
// answers.
func TestWhatCouldNotBeStoppedIsNotServed(t *testing.T) {
	handler := &http.Server{Handler: http.NotFoundHandler()}

	for _, tc := range []struct {
		name   string
		planes func(on []net.Listener) []serve.Plane
		says   string
	}{
		{"a server gRPC made", func(on []net.Listener) []serve.Plane {
			return []serve.Plane{{Grpc: grpc.NewServer(), On: on}}
		}, "make it with serve.Stop's NewServer"},
		{"the second of two", func(on []net.Listener) []serve.Plane {
			return []serve.Plane{{Grpc: soon.NewServer(), Http: []serve.Http{{Server: handler, On: on}}}, {Grpc: grpc.NewServer(), On: on}}
		}, "plane 1"},
		{"a server made for another grace", func(on []net.Listener) []serve.Plane {
			return []serve.Plane{{Grpc: serve.Stop{}.NewServer(), On: on}}
		}, "made to stop within 5s, and is served to stop within 1s"},
		{"one server twice", func(on []net.Listener) []serve.Plane {
			g := soon.NewServer()
			return []serve.Plane{{Grpc: g, On: on}, {Grpc: g, On: on}}
		}, "served already"},
		{"no server", func(on []net.Listener) []serve.Plane {
			return []serve.Plane{{On: on}}
		}, "no gRPC server"},
		{"no HTTP server", func(on []net.Listener) []serve.Plane {
			return []serve.Plane{{Grpc: soon.NewServer(), Http: []serve.Http{{On: on}}}}
		}, "an HTTP server with no listener, or a listener with no server"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)

			l := listen(t)
			x.ErrorContains(soon.Serve(t.Context(), tc.planes([]net.Listener{l})...), tc.says)
			_, err := net.Dial("tcp", l.Addr().String())
			x.Error(err, "it was refused, and its listener is open")
		})
	}

	require.ErrorContains(t, soon.Serve(t.Context()), "no plane")
	require.ErrorContains(t, soon.Serve(t.Context(), serve.Plane{}), "neither a gRPC server nor an HTTP one")
	require.ErrorContains(t, soon.Serve(t.Context(), serve.Plane{Grpc: soon.NewServer()}), "no listener")
}

// TestEveryListenerHasTheOneGrace: planes stop beside each other and not in
// turn, on however many listeners, and what each one's reads wait in is written
// once -- also where another's store does not answer.
func TestEveryListenerHasTheOneGrace(t *testing.T) {
	x := require.New(t)

	wrote := make(chan string, 9)
	tenants := &access.Writer{Sink: func(_ context.Context, rs []access.Record) error {
		for _, r := range rs {
			wrote <- r.Action
		}
		return nil
	}}
	tenants.Queue(access.Record{Action: "a tenant's"})
	operators := &access.Writer{Sink: func(ctx context.Context, _ []access.Record) error {
		<-ctx.Done()
		return ctx.Err()
	}}
	operators.Queue(access.Record{Action: "an operator's"})

	page := func(l net.Listener) []serve.Http {
		return []serve.Http{{Server: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = http.NewResponseController(w).Flush()
			<-r.Context().Done()
		})}, On: []net.Listener{l}}}
	}
	var ls [6]net.Listener
	for i := range ls {
		ls[i] = listen(t)
	}

	said := &stopLog{}
	ctx, stop := context.WithCancel(log.Into(context.Background(), slog.New(said)))
	defer stop()
	served := make(chan error, 1)
	go func() {
		served <- soon.Serve(ctx,
			serve.Plane{Grpc: healthy(soon), On: ls[0:2], Http: page(ls[2]), Access: tenants},
			serve.Plane{Grpc: healthy(soon), On: ls[3:4], Access: operators},
			// Reached through its page alone, and on a record that is another's.
			serve.Plane{Grpc: healthy(soon), Http: page(ls[4]), Access: tenants},
			serve.Plane{Grpc: healthy(soon), On: ls[5:6]},
		)
	}()

	for _, i := range []int{0, 1, 3, 5} {
		holds(t, ls[i].Addr().String())
	}
	for _, i := range []int{2, 4} {
		res, err := http.Get("http://" + ls[i].Addr().String())
		x.NoError(err)
		defer res.Body.Close()
	}

	began := time.Now()
	stop()
	// The first plane has what holds it for the whole grace.
	x.Eventually(func() bool {
		c, err := net.Dial("tcp", ls[4].Addr().String())
		if err == nil {
			c.Close()
		}
		return err != nil
	}, soon.ShutdownGrace/2, 5*time.Millisecond, "one plane's page goes on taking connections while another's drains")
	select {
	case err := <-served:
		x.NoError(err)
	case <-time.After(soon.Limit() + stopSlack):
		x.FailNow("each listener had a grace of its own")
	}
	x.GreaterOrEqual(time.Since(began), soon.ShutdownGrace, "what was open was not given the grace")
	x.Equal(1, said.about(saidStopping))
	x.Equal(1, said.about(saidCut))
	x.Equal(1, said.about(saidLost), "one plane's record was lost, and that is not said once")
	x.Equal(1, operators.Pending())

	close(wrote)
	var got []string
	for v := range wrote {
		got = append(got, v)
	}
	x.Equal([]string{"a tenant's"}, got)
}

// failing is a listener that fails when it is told to.
type failing struct {
	net.Listener
	with <-chan error
}

func (l failing) Accept() (net.Conn, error) { return nil, <-l.with }

// TestAListenerThatFails: gRPC's stops the rest and is answered with, and the
// HTTP one's is said in the log.
func TestAListenerThatFails(t *testing.T) {
	x := require.New(t)

	said := &stopLog{}
	ctx, stop := context.WithCancel(log.Into(context.Background(), slog.New(said)))
	defer stop()

	page, fails, other := make(chan error, 1), make(chan error, 1), listen(t)
	served := make(chan error, 1)
	go func() {
		served <- soon.Serve(ctx, serve.Plane{
			Grpc: healthy(soon),
			On:   []net.Listener{failing{listen(t), fails}, other},
			Http: []serve.Http{{Server: &http.Server{Handler: http.NotFoundHandler()}, On: []net.Listener{failing{listen(t), page}}}},
		})
	}()

	page <- errors.New("the page's fell")
	x.Eventually(func() bool { return said.about("http") == 1 }, 10*time.Second, 10*time.Millisecond, "it failed and the log does not say so")
	holds(t, other.Addr().String())
	select {
	case err := <-served:
		x.FailNow("the server ended with its page's listener", "%v", err)
	default:
	}

	fell := errors.New("fell over")
	fails <- fell
	select {
	case err := <-served:
		x.ErrorIs(err, fell)
	case <-time.After(soon.Limit() + stopSlack):
		x.FailNow("a listener failed, and the rest goes on")
	}
	x.Equal(1, said.about(saidCut), "the stream on the other listener was not given the grace")
	_, err := net.Dial("tcp", other.Addr().String())
	x.Error(err, "the other listener goes on taking connections")
}

// TestTheLastListenerThatFails: a server reached over HTTP alone goes on while
// one of its listeners answers, and ends with the failure of the last, since a
// process that answers nobody is one nothing starts again.
func TestTheLastListenerThatFails(t *testing.T) {
	x := require.New(t)

	said := &stopLog{}
	ctx, stop := context.WithCancel(log.Into(context.Background(), slog.New(said)))
	defer stop()

	first, last := make(chan error, 1), make(chan error, 1)
	served := make(chan error, 1)
	go func() {
		served <- soon.Serve(ctx, serve.Plane{
			Grpc: healthy(soon),
			Http: []serve.Http{
				{Server: &http.Server{Handler: http.NotFoundHandler()}, On: []net.Listener{failing{listen(t), first}}},
				{Server: &http.Server{Handler: http.NotFoundHandler()}, On: []net.Listener{failing{listen(t), last}}},
			},
		})
	}()

	first <- errors.New("one of two fell")
	x.Eventually(func() bool { return said.about("http") == 1 }, 10*time.Second, 10*time.Millisecond, "it failed and the log does not say so")
	select {
	case err := <-served:
		x.FailNow("the server ended with a listener left", "%v", err)
	case <-time.After(100 * time.Millisecond):
	}

	fell := errors.New("fell over")
	last <- fell
	select {
	case err := <-served:
		x.ErrorIs(err, fell)
	case <-time.After(soon.Limit() + stopSlack):
		x.FailNow("no listener is left, and the server goes on")
	}
}

// TestAStopAfterAPagesListenerFailedIsNoFailure: what the log said while the
// rest went on is not what a stop asked for later is answered with.
func TestAStopAfterAPagesListenerFailedIsNoFailure(t *testing.T) {
	x := require.New(t)

	said := &stopLog{}
	ctx, stop := context.WithCancel(log.Into(context.Background(), slog.New(said)))
	defer stop()

	page, l := make(chan error, 1), listen(t)
	served := make(chan error, 1)
	go func() {
		served <- soon.Serve(ctx, serve.Plane{
			Grpc: healthy(soon),
			On:   []net.Listener{l},
			Http: []serve.Http{{Server: &http.Server{Handler: http.NotFoundHandler()}, On: []net.Listener{failing{listen(t), page}}}},
		})
	}()

	page <- errors.New("the page's fell")
	x.Eventually(func() bool { return said.about("http") == 1 }, 10*time.Second, 10*time.Millisecond, "it failed and the log does not say so")
	holds(t, l.Addr().String())

	stop()
	select {
	case err := <-served:
		x.NoError(err)
	case <-time.After(soon.Limit() + stopSlack):
		x.FailNow("the server was told to stop, and goes on")
	}
}

// TestWhatIsNotGivenBackHoldsNoStop: what the server was built on is given back
// as the process goes, for the grace and no longer, and the log says what was
// not -- though the context it is said with has ended.
func TestWhatIsNotGivenBackHoldsNoStop(t *testing.T) {
	never := make(chan struct{})
	t.Cleanup(func() { close(never) })

	for _, tc := range []struct {
		name  string
		close func() error
		said  string
	}{
		{"given back", func() error { return nil }, ""},
		{"refused", func() error { return errors.New("no") }, saidRefused},
		{"not answered", func() error { <-never; return nil }, saidNotGiven},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)

			said := &stopLog{}
			ctx, stop := context.WithCancel(log.Into(context.Background(), slog.New(said)))
			stop()

			ended := make(chan struct{})
			go func() {
				defer close(ended)
				soon.Close(ctx, tc.close)
			}()
			select {
			case <-ended:
			case <-time.After(soon.CloseGrace + stopSlack):
				x.FailNow("the exit waits on what is not given back")
			}

			if tc.said == "" {
				x.Zero(said.about("stopping"))
			} else {
				x.Equal(1, said.about("stopping"))
				x.Equal(1, said.about(tc.said))
			}
		})
	}
}

type shutdown func(context.Context) error

func (f shutdown) Shutdown(ctx context.Context) error { return f(ctx) }

// TestTheTelemetryIsShutDownWithTimeLeft: with a context the stop did not end,
// and one that does end.
func TestTheTelemetryIsShutDownWithTimeLeft(t *testing.T) {
	x := require.New(t)

	ctx, stop := context.WithCancel(t.Context())
	stop()

	called := false
	soon.Telemetry(ctx, shutdown(func(ctx context.Context) error {
		called = true
		x.NoError(ctx.Err(), "an exporter handed this gives up its last batch")
		<-ctx.Done()

		return io.EOF
	}))
	x.True(called)
}
