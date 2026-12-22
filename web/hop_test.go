package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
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

// held is a client stream whose sending side stays under way until it is let
// go, and which says when it was closed.
type held struct {
	connect.ClientStream

	entered chan struct{}
	leave   chan struct{}
	closed  chan struct{}

	sent atomic.Int32
}

func (h *held) hold() error {
	h.sent.Add(1)
	h.entered <- struct{}{}
	<-h.leave

	return nil
}

func (h *held) SendHeaders() error { return h.hold() }
func (h *held) Send(any) error     { return h.hold() }
func (h *held) CloseSend() error   { return h.hold() }

func (h *held) Close() error {
	close(h.closed)

	return nil
}

// TestACloseWaitsForWhatIsBeingSent: the stream [Transcode] forwards on is not
// closed while anything of its sending side is under way, and sends nothing
// once it is closed (payday#497).
//
// Inside the package and against a stream of the test's own, because the two
// calls meeting is otherwise seen only by the race detector
// (`TestAPageThatLeavesEarlyLeavesTheForwardNothingToRace`): here the stream
// underneath says whether it was closed while it was sending, with no
// detector. The fifty milliseconds are how long a `Close` that does not wait
// is given to arrive; one that waits is never there, so a slow machine cannot
// fail this, only pass it wrongly.
func TestACloseWaitsForWhatIsBeingSent(t *testing.T) {
	for _, tc := range []struct {
		name string
		send func(connect.ClientStream) error
	}{
		{"Send", func(s connect.ClientStream) error { return s.Send(nil) }},
		{"SendHeaders", func(s connect.ClientStream) error { return s.SendHeaders() }},
		{"CloseSend", func(s connect.ClientStream) error { return s.CloseSend() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)

			// Room in `entered` for every send below, so that one this lets
			// through by mistake is counted and not waited on.
			under := &held{entered: make(chan struct{}, 4), leave: make(chan struct{}), closed: make(chan struct{})}
			s, err := closedAfterSend(func(context.Context, connect.Spec) (connect.ClientStream, error) {
				return under, nil
			})(t.Context(), connect.Spec{})
			x.NoError(err)

			sent := make(chan error, 1)
			go func() { sent <- tc.send(s) }()
			<-under.entered

			done := make(chan error, 1)
			go func() { done <- s.Close() }()

			select {
			case <-under.closed:
				x.FailNow("the stream was closed while it was sending")
			case <-time.After(50 * time.Millisecond):
			}

			close(under.leave)
			x.NoError(<-sent)
			x.NoError(<-done)
			<-under.closed

			// Closed, each is the end of the stream, and none reaches the
			// stream underneath.
			x.ErrorIs(s.Send(nil), io.EOF)
			x.ErrorIs(s.SendHeaders(), io.EOF)
			x.ErrorIs(s.CloseSend(), io.EOF)
			x.EqualValues(1, under.sent.Load(), "something was sent on a closed stream")
		})
	}
}
