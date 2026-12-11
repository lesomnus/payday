package asset

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/lesomnus/otx/log"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// The bridge is how a page reaches the [Handler] of the server it runs inside
// -- the sandbox, an app compiled to `GOOS=js` -- which has no listener to
// serve it on. Each HTTP request the page's file client would have sent is one
// stream of [methodBridge] on the connection the page's calls already travel,
// and on this side it is handed to the handler as an `http.Request`: the same
// `ServeHTTP`, so the same routes, the same chain admitting it as
// [MethodUpload] or [MethodDownload], the same limit, the same store and the
// same answers, written back as they were written.
//
// On the wire, every message each way is a `google.protobuf.BytesValue`:
//
//	page -> server   {"method": "POST", "path": "/assets/…", "headers": {"k": ["v"]}, "length": 12}
//	                 the body, a chunk a message, then the half-close
//	server -> page   {"status": 201, "headers": {"k": ["v"]}}
//	                 the body, a chunk a message, then the stream's status
//
// The head is JSON and not a message of its own because it is HTTP's and not
// a call's, and a message of its own would be a `.proto` -- a type in payday's
// schema, pushed to the registry and generated into every client, for two
// halves that are both in this repository and are never anyone else's.
// The stream ends OK once a response was written whole; one cut short -- a
// store that failed half way, a handler that gave up -- ends `Unavailable`,
// which is what the page's client says of an HTTP response that ended early.
//
// It is a stream rather than a call because a file is not a message: a call is
// held whole in memory, on both sides, and is capped at the message size. A
// chunk at a time, under the connection's flow control, a page holds a few of
// them in flight and the server reads the body as the handler asks for it, as
// it reads a request body over HTTP.
//
// # Not on a real server
//
// It is registered by [Handler.RegisterBridge], which exists only in a build
// for a page: a server with a listener serves the handler on it, and has no
// method that carries bytes in messages -- the package comment says why that
// is the wrong door. And it is passed by the stream interceptors
// ([SkipBridge]): the stream is not a request of the app's, it carries them,
// and each request it carries is a call of [MethodUpload] or [MethodDownload]
// through the unary chain, which is what admits it. Asked of the policy as a
// method of its own, it would be one every policy has to name, for nothing.
const methodBridge = "/payday.AssetBridge/Fetch"

// bridgeChunk is the most one message of the bridge carries of a body: what
// a page and the server each hold of a file in flight is this times the
// stream's window, 32 messages -- 2 MiB -- however large the file.
const bridgeChunk = 64 << 10

// maxBridgeHead is the most the head of a request may be: a method, a path and
// headers, which a page's file client writes in a few hundred bytes.
const maxBridgeHead = 64 << 10

// bridgeAsk is the head of a request over the bridge.
type bridgeAsk struct {
	Method  string              `json:"method"`
	Path    string              `json:"path"`
	Headers map[string][]string `json:"headers,omitempty"`
	// Length is the body's, as `Content-Length` says one; none is a body of
	// a length nobody said, read to its end.
	Length *int64 `json:"length,omitempty"`
}

// bridgeAnswer is the head of a response over the bridge.
type bridgeAnswer struct {
	Status  int                 `json:"status"`
	Headers map[string][]string `json:"headers,omitempty"`
}

var bridgeDesc = grpc.ServiceDesc{
	ServiceName: "payday.AssetBridge",
	HandlerType: (*http.Handler)(nil),
	Streams: []grpc.StreamDesc{{
		StreamName:    "Fetch",
		Handler:       func(srv any, ss grpc.ServerStream) error { return bridge(srv.(http.Handler), ss) },
		ServerStreams: true,
		ClientStreams: true,
	}},
}

// skipBridge is `is`, each passing [methodBridge] on to what follows it
// untouched; see [SkipBridge].
func skipBridge(is []grpc.StreamServerInterceptor) []grpc.StreamServerInterceptor {
	out := make([]grpc.StreamServerInterceptor, len(is))
	for i, f := range is {
		out[i] = func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, next grpc.StreamHandler) error {
			if info.FullMethod == methodBridge {
				return next(srv, ss)
			}
			return f(srv, ss, info, next)
		}
	}

	return out
}

// errBridgeDone is what a body the handler stopped reading is closed with, so
// that the stream's reader stops writing into it.
var errBridgeDone = errors.New("asset: the request was answered")

// bridge serves one request of the stream `ss` with `h`, and writes its
// response back on the stream.
func bridge(h http.Handler, ss grpc.ServerStream) (err error) {
	ctx := ss.Context()

	r, body, err := bridgeRequest(ctx, ss)
	if err != nil {
		return err
	}
	// The stream's reader stops at the next chunk once the handler is done,
	// whether or not it read the body to its end.
	defer body.Close()

	w := &bridgeWriter{ss: ss, method: r.Method, header: http.Header{}}
	defer func() {
		p := recover()
		if p == nil {
			return
		}
		// What `webcall.Recover` panics with once some of the answer has
		// left -- net/http's own way to cut a response -- and anything else
		// that escaped the handler, which net/http would have recovered and
		// cut the same way.
		if p != http.ErrAbortHandler {
			log.From(ctx).ErrorContext(ctx, "asset: the bridge's handler panicked",
				slog.String("grpc.method", methodBridge),
				slog.Any("panic", p),
			)
		}
		err = errCut
	}()

	h.ServeHTTP(w, r)

	return w.finish()
}

// errCut is a response that ended before all of it was written.
var errCut = status.Error(codes.Unavailable, "the answer was cut short")

// bridgeRequest is the request the head `ss` begins with says, with the rest
// of the stream as its body.
func bridgeRequest(ctx context.Context, ss grpc.ServerStream) (*http.Request, *bridgeBody, error) {
	m := &wrapperspb.BytesValue{}
	if err := ss.RecvMsg(m); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, nil, status.Error(codes.InvalidArgument, "the bridge carries a request, and this stream ended before its head")
		}
		return nil, nil, err
	}
	if len(m.GetValue()) > maxBridgeHead {
		return nil, nil, status.Errorf(codes.InvalidArgument, "the head of a request is at most %d bytes", maxBridgeHead)
	}

	var ask bridgeAsk
	if err := json.Unmarshal(m.GetValue(), &ask); err != nil {
		return nil, nil, status.Errorf(codes.InvalidArgument, "the head of a request is JSON of its method, path and headers: %v", err)
	}
	// A path on this server and nothing else, as the page's client only ever
	// sends: the bridge is not a way to name another host.
	if !strings.HasPrefix(ask.Path, "/") || strings.HasPrefix(ask.Path, "//") {
		return nil, nil, status.Errorf(codes.InvalidArgument, "the path %q is not a path on this server", ask.Path)
	}
	// Said, since net/http reads none as GET, and a request is what was sent.
	if ask.Method == "" {
		return nil, nil, status.Error(codes.InvalidArgument, "the head of a request says its method")
	}
	if ask.Length != nil && *ask.Length < 0 {
		return nil, nil, status.Error(codes.InvalidArgument, "the length of a body is not less than nothing")
	}

	pr, pw := io.Pipe()
	body := &bridgeBody{pr: pr, rest: -1}
	if ask.Length != nil {
		body.rest = *ask.Length
	}

	r, err := http.NewRequestWithContext(ctx, ask.Method, ask.Path, body)
	if err != nil {
		return nil, nil, status.Errorf(codes.InvalidArgument, "the head of a request: %v", err)
	}
	r.RequestURI = ask.Path
	r.ContentLength = body.rest
	for k, vs := range ask.Headers {
		for _, v := range vs {
			r.Header.Add(k, v)
		}
	}
	// The connection is the peer, as it is of a call on it: what the
	// handler's chain is told the request came from.
	if p, ok := peer.FromContext(ctx); ok && p.Addr != nil {
		r.RemoteAddr = p.Addr.String()
	}

	// The rest of the stream is the body, handed to the handler as it reads
	// it: a pipe holds nothing, so what is in memory of an upload is the
	// message being read and the ones the flow control let the page send.
	go func() {
		for {
			m := &wrapperspb.BytesValue{}
			if err := ss.RecvMsg(m); err != nil {
				if errors.Is(err, io.EOF) {
					pw.Close()
				} else {
					pw.CloseWithError(err)
				}
				return
			}
			if _, err := pw.Write(m.GetValue()); err != nil {
				return
			}
		}
	}()

	return r, body, nil
}

// bridgeBody is a request's body as net/http hands a handler one: no more
// than the length the head said -- the rest is not read -- and a body that
// ends before it is [io.ErrUnexpectedEOF]. A rest of -1 is a length nobody
// said, read to its end.
type bridgeBody struct {
	pr   *io.PipeReader
	rest int64
}

func (b *bridgeBody) Read(p []byte) (int, error) {
	if b.rest == 0 {
		return 0, io.EOF
	}
	if b.rest > 0 && int64(len(p)) > b.rest {
		p = p[:b.rest]
	}

	n, err := b.pr.Read(p)
	if b.rest > 0 {
		b.rest -= int64(n)
		if errors.Is(err, io.EOF) && b.rest > 0 {
			err = io.ErrUnexpectedEOF
		}
	}

	return n, err
}

func (b *bridgeBody) Close() error {
	return b.pr.CloseWithError(errBridgeDone)
}

// bridgeWriter is the response written back on the stream: its head on the
// first write, and then the body in chunks of [bridgeChunk].
type bridgeWriter struct {
	ss     grpc.ServerStream
	method string
	header http.Header

	status int
	// length is what the head said the body is, or -1 for nothing said or
	// a response that has none.
	length int64
	sent   int64
	buf    []byte
	err    error
}

func (w *bridgeWriter) Header() http.Header { return w.header }

func (w *bridgeWriter) WriteHeader(code int) {
	// Once, as net/http writes it; and nothing of a 1xx, which is not the
	// answer.
	if w.status != 0 || code < 200 {
		return
	}
	w.status = code

	w.length = -1
	if v := w.header.Get("Content-Length"); v != "" && w.method != http.MethodHead && code != http.StatusNoContent && code != http.StatusNotModified {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
			w.length = n
		}
	}

	b, err := json.Marshal(bridgeAnswer{Status: code, Headers: w.header.Clone()})
	if err == nil {
		err = w.ss.SendMsg(wrapperspb.Bytes(b))
	}
	w.err = err
}

func (w *bridgeWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if w.err != nil {
		return 0, w.err
	}

	n := 0
	for len(p) > 0 {
		if w.buf == nil {
			// A new one each message rather than one reused: a message is
			// not to be changed once sent, since what reads it -- the stats
			// handler among them -- may read it later.
			w.buf = make([]byte, 0, bridgeChunk)
		}
		k := min(len(p), bridgeChunk-len(w.buf))
		w.buf = append(w.buf, p[:k]...)
		p, n = p[k:], n+k
		if len(w.buf) == bridgeChunk {
			if err := w.flush(); err != nil {
				return n, err
			}
		}
	}

	return n, nil
}

func (w *bridgeWriter) flush() error {
	if w.err != nil || len(w.buf) == 0 {
		return w.err
	}
	w.sent += int64(len(w.buf))
	w.err = w.ss.SendMsg(wrapperspb.Bytes(w.buf))
	w.buf = nil

	return w.err
}

// finish is the response once the handler returned: written, if it wrote
// nothing, and refused as cut if it wrote less than its head said.
func (w *bridgeWriter) finish() error {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if err := w.flush(); err != nil {
		return err
	}
	if w.length >= 0 && w.sent != w.length {
		return errCut
	}

	return nil
}
