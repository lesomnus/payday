package webcall_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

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
