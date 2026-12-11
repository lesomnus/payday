package grpcx_test

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/lesomnus/otx"
	"github.com/lesomnus/otx/otxtest"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/propagation"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/test/bufconn"

	"github.com/lesomnus/payday/grpcx"
)

// serve puts a health server behind the options the app is served with and
// returns a client of it, and what tells the test that the server is done with
// a call. Health is used because it is a service that is already here; what is
// under test is what every call goes through.
func serve(t *testing.T, ctx context.Context) (grpc_health_v1.HealthClient, ends) {
	t.Helper()
	conn, e := serveConn(t, ctx)
	return grpc_health_v1.NewHealthClient(conn), e
}

// serveConn is [serve] for a test that has something of its own to register or
// to call.
func serveConn(t *testing.T, ctx context.Context, also ...func(*grpc.Server)) (*grpc.ClientConn, ends) {
	t.Helper()
	return serveConnWith(t, ctx, nil, also...)
}

// serveConnWith is [serveConn] for a test of what [grpcx.ServerOptions] is
// told.
func serveConnWith(t *testing.T, ctx context.Context, opts []grpcx.Option, also ...func(*grpc.Server)) (*grpc.ClientConn, ends) {
	t.Helper()
	x := require.New(t)

	// Last, so that it hears a call end after every handler the app is served
	// with has; see [ends].
	e := make(ends, 64)

	l := bufconn.Listen(1 << 20)
	g := grpc.NewServer(append(grpcx.ServerOptions(ctx, opts...), grpc.StatsHandler(e))...)
	grpc_health_v1.RegisterHealthServer(g, health.NewServer())
	for _, f := range also {
		f(g)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := g.Serve(l); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			t.Errorf("serve: %s", err)
		}
	}()

	conn, err := grpc.NewClient(
		"passthrough://bufconn",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return l.DialContext(ctx)
		}),
	)
	x.NoError(err)

	t.Cleanup(func() {
		conn.Close()
		g.GracefulStop()
		<-done
	})

	return conn, e
}

// ends hears the server say that a call is over, once every handler the app
// is served with has heard it.
//
// A test needs it because a call returns to the client before the server is
// done with it. The client is answered when the status arrives, and gRPC tells
// the stats handlers a call has ended only after it has written that status,
// from a deferred call on the server's own goroutine. That is where
// [grpcx.Otel]'s handler ends the span and [grpcx.Log]'s writes the record of
// the answer, so a test that reads either the moment the call returns finds
// it there nearly always -- and once in CI found no span at all. gRPC hands each event to the stats
// handlers one after another, in the order they were registered, on that one
// goroutine: one registered after the app's own hears the end only when theirs
// are done with it, span recorded and record written.
//
// A wait for the event rather than polling for the span or the record until a
// timeout. Polling needs a time to give up after: too short fails a slow
// runner, too long hides a hang for as long as it lasts, and for a record that
// must not be written it proves nothing -- it holds at once, before the
// handler that would have written it has run. A call that never ends is the
// test binary's timeout, with every goroutine's stack.
//
// Buffered, so that the server is never held up by a test that does not wait
// for a call; no test here makes as many as that.
type ends chan struct{}

// wait blocks until the server is done with one more call.
func (e ends) wait() { <-e }

func (e ends) HandleRPC(_ context.Context, s stats.RPCStats) {
	if _, ok := s.(*stats.End); ok {
		e <- struct{}{}
	}
}

func (ends) TagRPC(ctx context.Context, _ *stats.RPCTagInfo) context.Context   { return ctx }
func (ends) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context { return ctx }
func (ends) HandleConn(context.Context, stats.ConnStats)                       {}

var _ stats.Handler = ends(nil)

func TestOtel(t *testing.T) {
	t.Run("the trace a caller started is continued", func(t *testing.T) {
		x := require.New(t)

		h := otxtest.New(t)
		c, e := serve(t, h.Into(t.Context()))

		// What a caller that is already tracing sends along.
		const (
			traceId = "4bf92f3577b34da6a3ce929d0e0e4736"
			spanId  = "00f067aa0ba902b7"
		)
		ctx := metadata.AppendToOutgoingContext(t.Context(),
			"traceparent", "00-"+traceId+"-"+spanId+"-01",
		)

		_, err := c.Check(ctx, &grpc_health_v1.HealthCheckRequest{})
		x.NoError(err)

		e.wait()
		spans := h.Ended()
		x.Len(spans, 1)

		// The same trace, and the caller's span is the parent of ours.
		x.Equal(traceId, spans[0].SpanContext().TraceID().String())
		x.Equal(spanId, spans[0].Parent().SpanID().String())
		x.True(spans[0].Parent().IsRemote())
	})
	t.Run("a call that says nothing starts a trace of its own", func(t *testing.T) {
		x := require.New(t)

		h := otxtest.New(t)
		c, e := serve(t, h.Into(t.Context()))

		_, err := c.Check(t.Context(), &grpc_health_v1.HealthCheckRequest{})
		x.NoError(err)

		e.wait()
		spans := h.Ended()
		x.Len(spans, 1)
		x.True(spans[0].SpanContext().TraceID().IsValid())
		x.False(spans[0].Parent().IsValid())
	})
	t.Run("the propagator is the one of the context", func(t *testing.T) {
		x := require.New(t)

		// Not what otx falls back to, and not the empty global either.
		h := otxtest.New(t, otx.WithPropagator(nothing{}))
		c, e := serve(t, h.Into(t.Context()))

		ctx := metadata.AppendToOutgoingContext(t.Context(),
			"traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		)

		_, err := c.Check(ctx, &grpc_health_v1.HealthCheckRequest{})
		x.NoError(err)

		e.wait()
		spans := h.Ended()
		x.Len(spans, 1)
		x.False(spans[0].Parent().IsValid())
	})
}

// nothing is a propagator that reads and writes no context at all.
type nothing struct{}

func (nothing) Inject(context.Context, propagation.TextMapCarrier) {}

func (nothing) Extract(ctx context.Context, _ propagation.TextMapCarrier) context.Context {
	return ctx
}

func (nothing) Fields() []string { return nil }

var _ propagation.TextMapPropagator = nothing{}
