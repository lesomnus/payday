package grpcx_test

import (
	"context"
	"testing"

	"github.com/lesomnus/otx/otxtest"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health/grpc_health_v1"

	"github.com/lesomnus/payday/grpcx"
)

// echo is a service of one method, so that a test has something to call that is
// nobody's idea of noise. Health is the only other thing served here and the
// log leaves it out, which is the thing under test.
//
// It is described by hand rather than generated because what it does is
// nothing: a name to call, and a reply to be answered with.
const echoMethod = "/grpcx.test.Echo/Echo"

var echo = grpc.ServiceDesc{
	ServiceName: "grpcx.test.Echo",
	// Anything implements it, and nothing is registered as the implementation
	// anyway -- gRPC only checks this against a non-nil one.
	HandlerType: (*any)(nil),
	Methods: []grpc.MethodDesc{{
		MethodName: "Echo",
		Handler: func(_ any, _ context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
			v := &grpc_health_v1.HealthCheckRequest{}
			if err := dec(v); err != nil {
				return nil, err
			}

			return &grpc_health_v1.HealthCheckResponse{}, nil
		},
	}},
}

func serveEcho(g *grpc.Server) { g.RegisterService(&echo, nil) }

// attr answers with the value of a record's attribute, and whether it has one.
func attr(r sdklog.Record, key string) (string, bool) {
	var (
		v     string
		found bool
	)
	r.WalkAttributes(func(kv attribute.KeyValue) bool {
		if string(kv.Key) != key {
			return true
		}

		v, found = kv.Value.AsString(), true
		return false
	})

	return v, found
}

func TestLog(t *testing.T) {
	t.Run("a call is recorded as it arrives and as it is answered", func(t *testing.T) {
		x := require.New(t)

		h := otxtest.New(t)
		conn, e := serveConn(t, h.Into(t.Context()), serveEcho)

		err := conn.Invoke(t.Context(), echoMethod,
			&grpc_health_v1.HealthCheckRequest{}, &grpc_health_v1.HealthCheckResponse{})
		x.NoError(err)

		e.wait()
		x.Len(h.Records(), 2)

		// Both say which RPC they were about, and they say it because the
		// handler put it on the logger every line of the call is written with
		// -- so a handler that logs on its own says it too, without being told.
		for _, r := range h.Records() {
			v, ok := attr(r, "rpc.method")
			x.True(ok)
			x.Equal("Echo", v)
		}
	})

	t.Run("a health check is not", func(t *testing.T) {
		x := require.New(t)

		h := otxtest.New(t)
		c, e := serve(t, h.Into(t.Context()))

		_, err := c.Check(t.Context(), &grpc_health_v1.HealthCheckRequest{})
		x.NoError(err)

		// Both handlers have had the call's end once the server is done with
		// it, so the log has had its turn and declined to take it. The span is
		// there to say the call was seen at all.
		e.wait()
		x.Len(h.Ended(), 1)
		x.Empty(h.Records())
	})

	t.Run("nor is a method the app says is polled", func(t *testing.T) {
		x := require.New(t)

		h := otxtest.New(t)
		conn, e := serveConnWith(t, h.Into(t.Context()), []grpcx.Option{grpcx.WithPolled(echoMethod)}, serveEcho)

		err := conn.Invoke(t.Context(), echoMethod,
			&grpc_health_v1.HealthCheckRequest{}, &grpc_health_v1.HealthCheckResponse{})
		x.NoError(err)

		// The span is still there -- only the record is left out.
		e.wait()
		x.Len(h.Ended(), 1)
		x.Empty(h.Records())
	})
}
