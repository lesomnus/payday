package web

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"strings"
	"sync"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"google.golang.org/grpc"
)

// hop is the HTTP client the forwarding side of [Transcode] calls through: a
// gRPC request handed to the server's own `ServeHTTP` in this process, and its
// answer read back as an [http.Response], with no connection in between.
//
// # Why a request and not a registration
//
// connect-go v2 could serve grpc-go's handlers itself (vanguard's
// `vanguardgrpc`), and that would be a second server: it calls a handler with
// no interceptor, so the wall, the credential, the limits and the stats
// handlers would all be somewhere a call from a page does not pass. Handing the
// call to `ServeHTTP` is what grpc-go offers for being served by somebody
// else's HTTP, and through it a call from a page is a gRPC call to the one
// server like any other. It is what vanguard v0.4 did too, rewriting the
// request as HTTP/2 before handing it over.
//
// # Who is calling
//
// grpc-go makes a call's peer of the request: the remote address, and the TLS
// state as its own TLS credentials say it, which is what reads a client
// certificate. Both are the HTTP client's, and both are read off the call's
// context -- connect's [connect.CallInfo] of the request that came in -- and
// never off a header. A header is what the caller writes; an address it could
// write is an address `auth.PlainInProcess` would believe.
type hop struct{ s *grpc.Server }

// inProcess is the host the forwarding client is pointed at. Nothing resolves
// it: [hop] is the whole of the network it is reached over.
const inProcess = "http://payday.in-process"

func (h hop) Do(req *http.Request) (*http.Response, error) {
	// Its own context, so that what ends the response -- its body closed by a
	// client that has read all it wants -- ends the call at the server too, as
	// a reset stream does on a real connection.
	ctx, cancel := context.WithCancel(req.Context())

	// The body is closed however the call ends, as a RoundTripper's must be.
	// For a client or bidirectional stream it is the pipe connect's client
	// sends into, and a server that ends the call first stops reading it: left
	// open, the next `Send` waits on a reader that has gone. grpc-go closes it
	// itself once its transport is serving the call, but not on the ways out
	// of `ServeHTTP` before that -- a request its transport refuses, a server
	// that has stopped -- and which ways those are is grpc-go's to change.
	closeBody := sync.OnceFunc(func() {
		if req.Body != nil {
			_ = req.Body.Close()
		}
	})

	r := req.WithContext(ctx)
	r.Proto, r.ProtoMajor, r.ProtoMinor = "HTTP/2.0", 2, 0
	r.RemoteAddr, r.TLS = "", nil
	if in, ok := connect.CallInfoForServerContext(ctx); ok {
		r.RemoteAddr = in.PeerAddr
		if v, ok := in.TransportInfo.(*connecthttp.ServerInfo); ok {
			r.TLS = v.TLS()
		}

		// The `:authority` of the gRPC call is the host the page addressed, as
		// it was when vanguard v0.4 handed the page's own request on --
		// including none, for an HTTP/1.0 request that named none. connect's
		// handler puts the request's host in the call's header, and the
		// forward leaves it out of what it copies across, a `Host` being one
		// connection's: without this every call would be to the name above.
		// It says nothing a caller could not already say, the host being the
		// caller's to write.
		r.Host = in.RequestHeader().Get("Host")
	}

	pr, pw := io.Pipe()
	w := &sink{
		header: http.Header{},
		ready:  make(chan struct{}),
		body:   pw,
		res: &http.Response{
			Proto:         "HTTP/2.0",
			ProtoMajor:    2,
			ContentLength: -1,
			Trailer:       http.Header{},
			Request:       req,
		},
	}
	w.res.Body = &body{r: pr, w: w, cancel: cancel}

	// A write the client is no longer reading would hold the server's
	// goroutine for good; a call that ends, however it ends, lets it go.
	stop := context.AfterFunc(ctx, func() { pr.CloseWithError(context.Cause(ctx)) })
	go func() {
		defer cancel()
		defer stop()

		h.s.ServeHTTP(w, r)
		closeBody()
		w.finish()
	}()

	res, err := w.made(ctx)
	if err != nil {
		// grpc-go may still be reading it; a closed pipe is an error to that
		// reader, not a race.
		closeBody()
	}

	return res, err
}

// closedAfterSend keeps a forward's `Close` from overtaking its `Send`
// (payday#497).
//
// # What it stands in front of
//
// vanguard's forward sends on one goroutine and, once the answer has ended --
// a page that went away ends it with no answer at all -- closes the stream on
// another without waiting for the first, where connect's [connect.ClientStream]
// lets `Close` run alongside `Receive` and nothing else. A `Close` before
// anything was sent starts the request (connect's `CloseWrite` does), and that
// request's header is the map the first `Send` then writes into -- while [hop]
// has handed the same map to grpc-go, which reads it: a concurrent map read and
// write, which the runtime ends the process for. One page that leaves at the
// wrong instant is every caller's server gone.
//
// It is vanguard's to mend and is reported there
// (connectrpc/vanguard-go#219): it shows with vanguard, connect and `net/http`
// alone, and no hop. This goes when a vanguard that waits for its sender is
// the one payday builds with, and
// `TestAPageThatLeavesEarlyLeavesTheForwardNothingToRace` under the race
// detector is what says so.
//
// # Why here
//
// So the two take turns: `Close` waits for a `Send` already under way, and a
// `Send` after it is the end of the stream. It is the narrowest place that
// holds both calls, and an app gets it with payday and nothing else.
//
//   - A vanguard of payday's own, by `replace`, mends payday's tests and no
//     app: a `replace` is read only in the module being built, and an app
//     builds payday as a dependency.
//   - A later connect (v2.2.0) was not seen to race on the header, and still
//     races on the request's body between the same two calls.
//
// # What a `Close` waits for
//
// No longer than the call. A `Send` under way ends when its request does, and
// the hop ends that when the server has answered or the caller has gone,
// closing the body it was given either way
// (`TestTheHopClosesTheBodyItWasGiven`).
func closedAfterSend(next connect.ClientFunc) connect.ClientFunc {
	return func(ctx context.Context, spec connect.Spec) (connect.ClientStream, error) {
		s, err := next(ctx, spec)
		if err != nil {
			return nil, err
		}

		return &turns{ClientStream: s}, nil
	}
}

// turns is a client stream whose sending side and whose `Close` are never
// under way together. `Receive` is not held: connect lets `Close` run beside
// it, and a `Close` is what unblocks one.
type turns struct {
	connect.ClientStream

	mu     sync.Mutex
	closed bool
}

func (t *turns) SendHeaders() error {
	return t.sending(t.ClientStream.SendHeaders)
}

func (t *turns) Send(msg any) error {
	return t.sending(func() error { return t.ClientStream.Send(msg) })
}

func (t *turns) CloseSend() error {
	return t.sending(t.ClientStream.CloseSend)
}

func (t *turns) sending(f func() error) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return io.EOF
	}

	return f()
}

func (t *turns) Close() error {
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()

	return t.ClientStream.Close()
}

// made is the response once its head is ready, or the error of a call that
// ended with none: a caller that went away first.
//
// The call's own end cancels `ctx` too, after `finish` has made the head. A
// response with a body cannot get there before `Do` waits, its first write
// waiting on the pipe for a reader; one with none can -- every refusal made
// before anything is written, which gRPC answers in trailers only -- and both
// are then ready, and a `select` takes either of two ready cases at random. So
// a done context is not yet a call with no answer: the head is looked at once
// more, and a call that was answered is answered however fast it ended. Waiting
// on the head alone and leaving the context out would wait for good on a
// caller that went away before a stream wrote anything.
func (w *sink) made(ctx context.Context) (*http.Response, error) {
	select {
	case <-w.ready:
		return w.res, nil
	case <-ctx.Done():
	}

	select {
	case <-w.ready:
		return w.res, nil
	default:
		return nil, ctx.Err()
	}
}

// sink is the response writer grpc-go answers into: what it writes before the
// body is the response, the body goes through a pipe as it is written, and what
// it sets after is the trailers -- the three things an HTTP/2 response is.
//
// Every method is called from the one goroutine `ServeHTTP` runs on, grpc-go
// funnelling its writes there, so none of it is locked but the trailers, which
// the reading side takes.
type sink struct {
	header http.Header
	status int

	res   *http.Response
	ready chan struct{}
	body  *io.PipeWriter

	mu      sync.Mutex
	trailer http.Header
}

func (w *sink) Header() http.Header { return w.header }

func (w *sink) WriteHeader(code int) {
	if w.status != 0 {
		return
	}
	w.status = code
	w.commit()
}

// Write is on the wire when it returns: the pipe holds nothing, so a message a
// server stream sends is with the client when `Send` returns rather than when
// the stream ends.
func (w *sink) Write(b []byte) (int, error) {
	w.commit()

	return w.body.Write(b)
}

func (w *sink) Flush() { w.commit() }

// commit is the response's head, said once: the status and a copy of the
// headers as they are now. grpc-go goes on setting its status on the same map
// after it has flushed -- that is how a handler's ResponseWriter is given
// trailers -- so the response cannot share it.
func (w *sink) commit() {
	select {
	case <-w.ready:
		return
	default:
	}

	if w.status == 0 {
		w.status = http.StatusOK
	}

	h := make(http.Header, len(w.header))
	for k, v := range w.header {
		if k == "Trailer" || strings.HasPrefix(k, http.TrailerPrefix) {
			continue
		}
		h[k] = v
	}

	w.res.StatusCode = w.status
	w.res.Status = http.StatusText(w.status)
	w.res.Header = h
	close(w.ready)
}

// finish is what `ServeHTTP` left: the trailers, both the kinds net/http has --
// declared in `Trailer` and set after the head, or named with
// [http.TrailerPrefix] -- and the end of the body.
func (w *sink) finish() {
	w.commit()

	t := http.Header{}
	for _, v := range w.header.Values("Trailer") {
		for k := range strings.SplitSeq(v, ",") {
			k = http.CanonicalHeaderKey(strings.TrimSpace(k))
			if vs := w.header[k]; len(vs) > 0 {
				t[k] = vs
			}
		}
	}
	for k, vs := range w.header {
		if k, ok := strings.CutPrefix(k, http.TrailerPrefix); ok {
			k = http.CanonicalHeaderKey(k)
			t[k] = append(t[k], vs...)
		}
	}

	w.mu.Lock()
	w.trailer = t
	w.mu.Unlock()

	_ = w.body.Close()
}

// body is the response's, and puts the trailers on it when it reaches the end,
// which is when [http.Response] says they are there.
//
// On the goroutine that reads rather than the one that writes because the
// reader is the only one that looks: connect reads `Trailer` after it reads to
// the end, and also -- when a call is abandoned -- without reading at all. Set
// from the server's side, that second read is a race with nothing to order it.
type body struct {
	r      *io.PipeReader
	w      *sink
	cancel context.CancelFunc
}

func (b *body) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if errors.Is(err, io.EOF) {
		b.w.mu.Lock()
		maps.Copy(b.w.res.Trailer, b.w.trailer)
		b.w.mu.Unlock()
	}

	return n, err
}

func (b *body) Close() error {
	b.cancel()
	_ = b.r.Close()

	return nil
}
