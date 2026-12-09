package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

// TestTheHopClosesTheBodyItWasGiven: whatever way `ServeHTTP` ends the call,
// the request's body is closed by the time the answer has been read, as an
// [http.RoundTripper]'s must be.
//
// Inside the package because the ways that matter are the hop's alone. Through
// [Transcode] the forward closes its own side of a client stream when the call
// ends, and grpc-go closes the body once its transport is serving the call; but
// grpc-go returns without closing it when it refuses the request or has been
// stopped, and a forward that waited on the hop for that would wait for good.
func TestTheHopClosesTheBodyItWasGiven(t *testing.T) {
	stopped := grpc.NewServer()
	stopped.Stop()

	for _, tc := range []struct {
		name   string
		s      *grpc.Server
		header http.Header
	}{
		{"a call it serves", grpc.NewServer(), nil},
		{"a request it refuses", grpc.NewServer(), http.Header{"Grpc-Timeout": {"never"}}},
		{"a server that has stopped", stopped, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)

			// Read by nobody but the server, so that a write after the call is
			// answered only if the body was closed.
			pr, pw := io.Pipe()
			t.Cleanup(func() { _ = pw.Close() })

			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, inProcess+"/payday.webtest.Nothing/Here", pr)
			x.NoError(err)
			req.Header.Set("Content-Type", "application/grpc")
			req.Header.Set("Te", "trailers")
			for k, vs := range tc.header {
				req.Header[k] = vs
			}

			res, err := hop{tc.s}.Do(req)
			x.NoError(err)
			_, err = io.Copy(io.Discard, res.Body)
			x.NoError(err)
			x.NoError(res.Body.Close())

			written := make(chan error, 1)
			go func() {
				_, err := pw.Write([]byte{0})
				written <- err
			}()
			select {
			case err := <-written:
				x.True(errors.Is(err, io.ErrClosedPipe), "%v", err)
			case <-time.After(5 * time.Second):
				x.Fail("the body was left open: a send into it waits for good")
			}
		})
	}
}

// TestACallThatHasEndedIsAnswered: a response whose head is ready is what the
// hop answers, though the call's context is done as well -- which is how a call
// the server refused before writing anything is found, if it ran to its end
// before the hop began to wait. Only a call with no head is the context's
// error.
//
// Asked a thousand times because a `select` on the two takes either at
// random: such a wait passes this once in 2^1000, where a call needs the hop's
// goroutine to lose the processor at the wrong moment to meet it at all.
func TestACallThatHasEndedIsAnswered(t *testing.T) {
	x := require.New(t)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	w := &sink{ready: make(chan struct{}), res: &http.Response{StatusCode: http.StatusOK}}
	close(w.ready)
	for range 1000 {
		res, err := w.made(ctx)
		x.NoError(err)
		x.Same(w.res, res)
	}

	w = &sink{ready: make(chan struct{}), res: &http.Response{}}
	res, err := w.made(ctx)
	x.ErrorIs(err, context.Canceled)
	x.Nil(res)
}
