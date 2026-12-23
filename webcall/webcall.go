// Package webcall serves an HTTP route of an app's own as a call through the
// app's chain: the unary interceptors its gRPC server runs, the same
// instances, so one limiter's bucket, one access record, the authentication,
// the gate's question and the closed methods -- none of them wired again
// beside the route.
//
// A route of the app's own is otherwise a second door, which none of those
// are on unless somebody puts each there by hand, and the one an app forgot
// is the one the door is missing. What it is for is a route that cannot be a
// transcoded call: the answer is not a message -- a row's file, as an image a
// page puts in `<img src>` -- or the request is not one. `asset`'s handler is
// served this way, and so is any route an app writes on the same mux.
//
// # A request as a call
//
// [Call] runs a handler as the call `method` of a request message, through
// the chain, on a context that is what a call the HTTP transcoder hands over
// is served with: the headers are the incoming metadata, by the rules
// grpc-go's own `ServeHTTP` reads them by; the connection is the peer; and a
// [grpc.ServerTransportStream] answers the method and keeps what an
// interceptor sets with `grpc.SetHeader` or `grpc.SetTrailer`, which is
// written on the response once the chain has answered -- whether it admitted
// or refused, so a session cookie cleared on the way to a 401 reaches the
// browser.
//
// It writes no status and no body: what the route answers is the route's.
// A refusal is written with [Refuse], as a transcoded call's is -- the status
// a code is given over HTTP and Connect's JSON of it -- so a page reads both
// alike; [Answer] is the same with a status of the route's choosing, for the
// one place a route means something the code's status would not say.
//
// # The method a route is served as
//
// What the chain is told the call is, and so what a policy is asked about,
// what the limiter costs, what the access record files the request under and
// what a deployment closes. Two honest choices:
//
//   - **A declared RPC's full name, with the handler calling that RPC's own
//     handler** -- the one the gRPC server registered. The route is then
//     another transport of that RPC: every policy, role and scope that names
//     the RPC holds for the route, with nothing added to any of them, and the
//     wall narrows what the handler reads as it narrows the RPC. This is the
//     one to take when there is an RPC to name: a picture of a person is a
//     `HolderService/Get` that asked for the picture.
//   - **A method of no declared service**, in gRPC's shape, as
//     `asset.MethodUpload` and `asset.MethodDownload` are. Nothing names it
//     until a policy, a role and a scoped credential do, and each must, or a
//     caller who may do everything else is refused it -- or, with a policy
//     that allows what it was not told of, allowed it.
//
// A name of the first kind with a handler that does something else is the
// mistake: every rule about the RPC is then about something it does not do.
//
// # After the chain
//
// A body moved once the chain has answered -- a file of any size -- is moved
// on [Transfer]'s context: what the chain put on the call's, the frame and the
// logger, without its deadline, which is a call's and not a gigabyte's, and
// ended when the request is. And what panics there is outside the chain's
// recovery; [Recover] is that recovery for the rest of the route.
//
// # What it does not run
//
// The stream interceptors, which no request here is, and the server's stats
// handlers: neither the trace nor the log's record of a call is made of a
// route served this way, because gRPC calls those and gRPC is not what serves
// it.
//
// # Where it sits
//
// It imports neither `web` nor Connect. `asset` is served by it, and `asset`
// is linked into the sandbox -- the server inside a page -- and is reached
// through `config` by every module an adapter registers itself from; what
// this imports is linked into all of them.
package webcall

import (
	"context"
	"log/slog"
	"net/http"
	"runtime/debug"

	"github.com/lesomnus/otx/log"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/grpcx"
)

// Door is an app's chain, for its routes to be served through. Made with
// [New], once, where the chain is known; the routes share it.
type Door struct {
	app   context.Context
	chain grpc.UnaryServerInterceptor
}

// New is a door through `chain`, the unary half of the chain the app's gRPC
// server runs -- the same value and not a chain made again of the same
// parts, which would be a second limiter with buckets of its own. Nil runs
// none.
//
// `ctx` is the app's, and each request is served with what it carries -- the
// logger and the telemetry -- as a gRPC call is handed what the server was
// started with by its stats handler. A request otherwise logs to nowhere;
// nil is that.
func New(ctx context.Context, chain grpc.UnaryServerInterceptor) *Door {
	return &Door{app: ctx, chain: chain}
}

// Context is what a request of the door is served with before the chain: its
// own context, and the app's values beneath. What a route says of a request
// that never reached the chain -- a path that names nothing, a panic -- is
// said on it. The connection is its peer, as it is the call's, so that a record
// made on either says whose request it was.
func (d *Door) Context(r *http.Request) context.Context {
	ctx := r.Context()
	if d.app != nil {
		ctx = served{Context: ctx, app: d.app}
	}

	return peer.NewContext(ctx, peerOf(r))
}

// Call runs `next` as the call `method` of `req` through the door's chain, on
// a context that is what a call the transcoder hands over is served with, and
// writes on `w`'s headers what the chain set, whether it admitted or refused.
// It writes no status and no body; an error is the chain's, or `next`'s, for
// the route to answer -- with [Refuse], as a call's would be.
//
// `req` is what the chain's interceptors see as the request, and `next` is
// handed it as they leave it, as a gRPC handler is. `I` and `O` are pointers,
// as [grpcx.RunUnary]'s are and for its reason: every pointer is one shape,
// and a message taken by value would put a copy of this in the binary for
// each type.
//
// Its context is what [Door.Context] answers for `r`, not one the caller
// made: what the chain is handed is the request's and the app's, as a call's
// is.
func Call[I, O any](d *Door, w http.ResponseWriter, r *http.Request, method string, req I, next func(context.Context, I) (O, error)) (O, error) {
	md, err := incoming(r)
	if err != nil {
		var zero O
		return zero, err
	}

	st := &stream{method: method}
	ctx := d.Context(r)
	ctx = metadata.NewIncomingContext(ctx, md)
	ctx = grpc.NewContextWithServerTransportStream(ctx, st)
	ctx, said := grpcx.TrackCauses(ctx)

	v, err := grpcx.RunUnary(ctx, d.chain, nil, method, req, next)

	// What the chain said, on the response, before anything else is: a
	// refusal carries it as much as an answer does.
	st.writeTo(w.Header())

	if err != nil && said() {
		// The chain answered it and said its cause ([grpcx.RecordCause]);
		// [StatusOf] does not say it again. Anything else is left as it is,
		// and [StatusOf] answers it as it would.
		err = &chained{err: err}
	}

	return v, err
}

// Transfer is the context a body is moved on once the chain has answered:
// the values of `admitted`, the context the chain handed `next` -- the frame,
// the logger -- with neither its deadline nor its cancellation, ended when
// `r` is. The function ends it sooner, and is called when the body is moved.
func Transfer(admitted context.Context, r *http.Request) (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(admitted))
	unhook := context.AfterFunc(r.Context(), cancel)

	return ctx, func() {
		unhook()
		cancel()
	}
}

// Response is a response, and whether anything of it has been written: what
// [Recover] decides between an answer and a cut by. A route that recovers
// writes through one, `&webcall.Response{ResponseWriter: w}`.
type Response struct {
	http.ResponseWriter
	wrote bool
}

// Wrote is whether a status or a byte of the body has been written.
func (w *Response) Wrote() bool { return w.wrote }

func (w *Response) WriteHeader(code int) {
	w.wrote = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *Response) Write(b []byte) (int, error) {
	w.wrote = true
	return w.ResponseWriter.Write(b)
}

func (w *Response) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Recover is what `grpcx.RecoverUnary` does for a call, for the part of a
// route that is not one: deferred, as it is, at the top of the handler --
//
//	defer webcall.Recover(ctx, rw, method)
//
// -- so that what panics after the chain, whose own recovery covers only what
// ran inside it, is said as a call's panic is, under `method`, and answered
// `Internal` if nothing of the answer has left. If some has, the response is
// cut rather than ended: a body that stopped early and ended cleanly is a
// file a client keeps as whole. [http.ErrAbortHandler] is net/http's own and
// is let through.
//
// Deferred directly and not from inside another deferred function, which is
// the only place `recover` sees the panic from.
func Recover(ctx context.Context, w *Response, method string) {
	p := recover()
	if p == nil {
		return
	}
	if p == http.ErrAbortHandler {
		panic(p)
	}

	log.From(ctx).ErrorContext(ctx, "panic",
		slog.String("grpc.method", method),
		slog.Any("panic", p),
		slog.String("stack", string(debug.Stack())),
	)
	if w.wrote {
		panic(http.ErrAbortHandler)
	}
	Refuse(ctx, w, method, status.Error(codes.Internal, "internal error"))
}

// served is the request's context with the app's values beneath it: its own
// cancellation, and what net/http put there, first.
type served struct {
	context.Context
	app context.Context
}

func (c served) Value(k any) any {
	if v := c.Context.Value(k); v != nil {
		return v
	}

	return c.app.Value(k)
}
