package web

import (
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
