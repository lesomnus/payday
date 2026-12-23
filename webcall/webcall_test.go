package webcall_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/lesomnus/otx/log"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/grpcx"
	"github.com/lesomnus/payday/webcall"
)

// The package on its own, with a chain made by hand. `asset`'s handler tests
// are the long version, and `internal/apptest/cmd/portrait_test.go` has a
// route of an app's own behind the app's chain.

// asked and answered are an app's own messages, which are not `pdpb.Asset`.
type asked struct{ Name string }
type answered struct{ Greeting string }

// TestCallIsACallOfItsMethod: the chain is asked of the method and the
// request, the handler is handed what the chain handed on, and what the chain
// set in headers is on the response whether it admitted or refused.
func TestCallIsACallOfItsMethod(t *testing.T) {
	const method = "/app.GreetService/Greet"

	var seen []string
	chain := func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		seen = append(seen, info.FullMethod, grpc.ServerTransportStreamFromContext(ctx).Method(), md.Get("x-who")[0])
		_ = grpc.SetHeader(ctx, metadata.Pairs("x-said", "hello"))
		if req.(*asked).Name == "nobody" {
			return nil, status.Error(codes.PermissionDenied, "not you")
		}

		return next(ctx, &asked{Name: req.(*asked).Name + "!"})
	}
	door := webcall.New(context.Background(), chain)

	serve := func(name string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/greet", nil)
		r.Header.Set("X-Who", "a test")
		v, err := webcall.Call(door, w, r, method, &asked{Name: name}, func(_ context.Context, req *asked) (*answered, error) {
			return &answered{Greeting: "hi " + req.Name}, nil
		})
		if err != nil {
			webcall.Refuse(door.Context(r), w, method, err)
			return w
		}
		_, _ = w.WriteString(v.Greeting)

		return w
	}

	x := require.New(t)
	w := serve("kim")
	x.Equal("hi kim!", w.Body.String())
	x.Equal("hello", w.Header().Get("X-Said"))
	x.Equal([]string{method, method, "a test"}, seen)

	w = serve("nobody")
	x.Equal(http.StatusForbidden, w.Code)
	x.Equal("hello", w.Header().Get("X-Said"), "on a refusal too")
	x.JSONEq(`{"code":"permission_denied","message":"not you"}`, w.Body.String())
}

// TestTransferKeepsTheValuesAndNotTheDeadline.
func TestTransferKeepsTheValuesAndNotTheDeadline(t *testing.T) {
	x := require.New(t)
	type key struct{}

	ctx, cancel := context.WithCancel(t.Context())
	r := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)

	admitted, done := context.WithTimeout(context.WithValue(t.Context(), key{}, "framed"), time.Nanosecond)
	done()

	moved, stop := webcall.Transfer(admitted, r)
	defer stop()
	x.NoError(moved.Err(), "the call's end is not the body's")
	x.Equal("framed", moved.Value(key{}))

	cancel()
	<-moved.Done()
}

// TestRecoverAnswersWhatNothingWasWrittenOf: a panic before the answer is
// `Internal`; one after a byte of it has left is a cut, which net/http ends
// the connection for.
func TestRecoverAnswersWhatNothingWasWrittenOf(t *testing.T) {
	x := require.New(t)

	w := httptest.NewRecorder()
	func() {
		rw := &webcall.Response{ResponseWriter: w}
		defer webcall.Recover(t.Context(), rw, "/m")
		panic("a bug")
	}()
	x.Equal(http.StatusInternalServerError, w.Code)
	var e struct{ Code, Message string }
	x.NoError(json.Unmarshal(w.Body.Bytes(), &e))
	x.Equal("internal", e.Code)
	x.Equal("internal error", e.Message)

	x.PanicsWithValue(http.ErrAbortHandler, func() {
		rw := &webcall.Response{ResponseWriter: httptest.NewRecorder()}
		defer webcall.Recover(t.Context(), rw, "/m")
		_, _ = rw.Write([]byte("half"))
		panic("a bug")
	})
}

// over is a status in words of its own over the error that is why, as a
// store's failure is answered.
type over struct{ cause error }

func (e *over) Error() string              { return e.GRPCStatus().Err().Error() }
func (e *over) GRPCStatus() *status.Status { return status.New(codes.Internal, "the store failed") }
func (e *over) Unwrap() error              { return e.cause }

// TestACauseBeneathAnInternalStatusIsLoggedOnce: a route answers an Internal
// status over a cause in its words, and the cause is on the log once, at
// ERROR -- whether the chain answered it first, which says it, or the route
// answers it of its own, which [webcall.StatusOf] says. Through the chain it
// is still the error it was: its status, and its cause by errors.As.
func TestACauseBeneathAnInternalStatusIsLoggedOnce(t *testing.T) {
	const method = "/app.GreetService/Greet"
	disk := errors.New("open /srv/files/ab/cd: no space left on device")

	for _, through := range []bool{true, false} {
		t.Run(map[bool]string{true: "through the chain", false: "the route's own"}[through], func(t *testing.T) {
			x := require.New(t)
			b := &bytes.Buffer{}
			ctx := log.Into(context.Background(), slog.New(slog.NewTextHandler(b, nil)))
			door := webcall.New(ctx, grpcx.ChainUnary(grpcx.Serving(ctx).Unary))

			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, "/greet", nil)
			var err error = &over{cause: disk}
			if through {
				_, err = webcall.Call(door, w, r, method, &asked{Name: "kim"}, func(context.Context, *asked) (*answered, error) {
					return nil, &over{cause: disk}
				})
				var o *over
				x.True(errors.As(err, &o), "the error the handler answered is reachable")
				x.ErrorIs(err, disk)
				x.Equal("the store failed", status.Convert(err).Message())
			}
			webcall.Refuse(door.Context(r), w, method, err)

			x.Equal(http.StatusInternalServerError, w.Code)
			x.JSONEq(`{"code":"internal","message":"the store failed"}`, w.Body.String())
			x.NotContains(w.Body.String(), "no space")

			lines := []string{}
			for _, l := range strings.Split(b.String(), "\n") {
				if strings.Contains(l, "answered Internal over a cause its words do not say") {
					lines = append(lines, l)
				}
			}
			x.Len(lines, 1, b.String())
			x.Contains(lines[0], "level=ERROR")
			x.Contains(lines[0], "grpc.method="+method)
			x.Contains(lines[0], "no space left on device")
		})
	}
}

// TestARouteAnswersAnErrorAsTheChainDoes: an error that carries no status,
// answered by the chain it came through and by a route that met it after the
// chain -- opening a file, say -- is one code and one sentence, neither of
// them the error's own, and one record that says it.
func TestARouteAnswersAnErrorAsTheChainDoes(t *testing.T) {
	const method = "/app.GreetService/Greet"

	for _, c := range []struct {
		name string
		err  error
		code codes.Code
		// logged is whether the error is on the log: not where the caller left.
		logged bool
	}{
		{"anything", errors.New("robots: no such table hunter2"), codes.Internal, true},
		{"a store not reached", fmt.Errorf("user=hunter2: %w", &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}), codes.Unavailable, true},
		{"a context cancelled", fmt.Errorf("read hunter2: %w", context.Canceled), codes.Canceled, false},
		{"a context past its deadline", fmt.Errorf("read hunter2: %w", context.DeadlineExceeded), codes.DeadlineExceeded, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := require.New(t)

			answer := func(through bool) (*httptest.ResponseRecorder, string) {
				b := &bytes.Buffer{}
				ctx := log.Into(context.Background(), slog.New(slog.NewJSONHandler(b, &slog.HandlerOptions{
					ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
						if a.Key == slog.TimeKey {
							return slog.Attr{}
						}
						return a
					},
				})))
				door := webcall.New(ctx, grpcx.ChainUnary(grpcx.Serving(ctx).Unary))

				w := httptest.NewRecorder()
				r := httptest.NewRequest(http.MethodGet, "/greet", nil)
				err := c.err
				if through {
					_, err = webcall.Call(door, w, r, method, &asked{Name: "kim"}, func(context.Context, *asked) (*answered, error) {
						return nil, c.err
					})
					x.Equal(c.code, status.Code(err), "the chain's own answer")
				}
				webcall.Refuse(door.Context(r), w, method, err)

				return w, b.String()
			}

			chain, chained := answer(true)
			route, routed := answer(false)

			x.Equal(webcall.HTTPStatus(c.code), chain.Code)
			x.Equal(chain.Code, route.Code)
			x.Equal(chain.Body.String(), route.Body.String())
			x.NotContains(route.Body.String(), "hunter2")

			// The record is the same one too: the method, the code, the peer.
			x.Equal(chained, routed)
			if !c.logged {
				x.Empty(routed)
				return
			}
			x.Equal(1, strings.Count(routed, "\n"), routed)
			x.Contains(routed, "hunter2")
			x.Contains(routed, `"rpc.grpc.status":"`+c.code.String()+`"`)
			x.Contains(routed, `"network.peer.address"`)
		})
	}
}
