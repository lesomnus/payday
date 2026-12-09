package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectproto"
	"google.golang.org/protobuf/proto"
)

// jsonCodec is the JSON a call is read and answered in: protojson, with
// unknown fields discarded and every field written, the default ones included.
//
// It is what vanguard v0.4 wrote, which is what every page in front of a payday
// app has been reading, and connect-go's own leaves a field at its default out.
// A page that reads `count` off an answer and finds it missing is not told zero
// -- in TypeScript it is told `undefined` -- so the field stays.
func jsonCodec() *connectproto.JSONCodec {
	c := connectproto.NewJSONCodec()
	c.MarshalOptions.EmitUnpopulated = true

	return c
}

// readable is a codec with what it cannot read said to be the caller's, in
// payday's words: "the body is not JSON of app.RobotListRequest: " and then the
// codec's reason.
//
// connect-go already answers such a body `invalid_argument`, 400, but in a
// sentence of its own around the codec's error, and the sentence is not what a
// page was told before -- nor is the refusal of a protobuf body, which used to
// reach the gRPC server as it came and is now read here first. So the codec
// says it in an error of its own ([unreadable]), and [readably] makes that the
// whole of the answer.
type readable struct {
	connect.Codec

	// what is the body the codec reads, as the sentence names it.
	what string
}

func (c readable) UnmarshalRead(ctx context.Context, src io.Reader, msg any) error {
	err := c.Codec.UnmarshalRead(ctx, src, msg)
	if err == nil {
		return nil
	}

	name := fmt.Sprintf("%T", msg)
	if m, ok := msg.(proto.Message); ok {
		name = string(m.ProtoReflect().Descriptor().FullName())
	}

	return &unreadable{fmt.Sprintf("the body is not %s of %s: %v", c.what, name, err)}
}

// unreadable is a request [readable] could not read.
type unreadable struct{ msg string }

func (e *unreadable) Error() string { return e.msg }

// readably is the front server's interceptor: what a request it could not read
// is answered, which is the refusal of the request and nothing else.
//
// Nothing else because of how a forward ends. A request that cannot be read
// cancels the call it was being forwarded to, and the forward then has two
// errors -- the request's and the cancellation's -- and returns whichever it
// sees first. A page told `canceled` for a body it got wrong is told nothing it
// can act on, so the request's refusal is kept here, where it happened, and
// answered in place of whatever the forward returns.
func readably(next connect.ServerFunc) connect.ServerFunc {
	return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
		s := &receiving{ServerStream: stream}
		err := next(ctx, spec, s)
		if failed := s.failed(); failed != nil {
			return failed
		}

		return err
	}
}

// receiving is a server stream that remembers why it could not receive.
type receiving struct {
	connect.ServerStream

	// Locked, because the forward receives on a goroutine of its own and may
	// return before that goroutine does.
	mu  sync.Mutex
	err error
}

func (s *receiving) Receive(msg any) error {
	err := s.ServerStream.Receive(msg)
	if err == nil || errors.Is(err, io.EOF) {
		return err
	}
	if u, ok := errors.AsType[*unreadable](err); ok {
		err = connect.NewError(connect.CodeInvalidArgument, u.msg)
	}

	s.mu.Lock()
	if s.err == nil {
		s.err = err
	}
	s.mu.Unlock()

	return err
}

func (s *receiving) failed() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.err
}

// answered is the transcoder, with what it answers that is not an answer
// written as the JSON every other failure is.
//
// Two kinds, and neither is a status a handler chose:
//
//   - the transcoder's own refusals before any handler -- a path that is no
//     method, a content type a method does not take (415), an HTTP method a
//     call does not take (405) -- which connect-go answers with a status and no
//     body, and a path that is no method with a line of text, where a Connect
//     client reads the body for its code;
//   - a message larger than the server takes, which gRPC refuses as
//     `ResourceExhausted` and the transcoder answers 429, the rate limit's
//     status. A client told 429 waits and asks again, and the same request is
//     refused again however long it waits: it is 413, and the code in the body
//     stays `resource_exhausted`, as a gRPC caller of the same request is told.
//
// A message too large is told by grpc-go's sentence, the one thing that tells
// it from a rate limit; TestWhatCannotBeReadIsTheCallers holds the words, so a
// grpc-go that changes them fails there. It is answered here rather than where
// it happens because the status is connect-go's: an error carries a code, and
// connect-go alone says which status a code is.
//
// What a request that cannot be read is answered is said where it is read
// ([readable]), and is already the caller's.
func answered(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a := &answer{ResponseWriter: w, r: r, rpc: true}
		h.ServeHTTP(a, r)
		a.finish()
	})
}

// answer passes a response through, but for one that is a failure written as
// text or as no body at all, or gRPC's refusal of a message too large, which it
// holds and writes again in [answer.finish].
type answer struct {
	http.ResponseWriter
	r *http.Request

	// rpc is whether this is the transcoder's answer, where a 429 may be a
	// message too large.
	rpc bool

	// held is the status of a response being held, and 0 for one that is
	// passed through.
	held int
	body bytes.Buffer

	passed bool
}

func (a *answer) WriteHeader(code int) {
	if a.passed || a.held != 0 {
		a.ResponseWriter.WriteHeader(code)
		return
	}

	ct := a.Header().Get("Content-Type")
	switch {
	case code >= 400 && (ct == "" || strings.HasPrefix(ct, "text/plain")):
		a.held = code
	case a.rpc && code == http.StatusTooManyRequests && strings.HasPrefix(ct, "application/json"):
		a.held = code
	default:
		a.passed = true
		a.ResponseWriter.WriteHeader(code)
	}
}

func (a *answer) Write(b []byte) (int, error) {
	if !a.passed && a.held == 0 {
		a.WriteHeader(http.StatusOK)
	}
	if a.held != 0 {
		return a.body.Write(b)
	}

	return a.ResponseWriter.Write(b)
}

// Flush is the writer's, for a stream; a response held is not one.
func (a *answer) Flush() {
	if a.held != 0 {
		return
	}
	if f, ok := a.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (a *answer) Unwrap() http.ResponseWriter { return a.ResponseWriter }

// finish writes what was held.
func (a *answer) finish() {
	if a.held == 0 {
		return
	}

	switch a.held {
	case http.StatusTooManyRequests:
		if max, ok := tooLarge(a.body.Bytes()); ok {
			a.fail(http.StatusRequestEntityTooLarge, connect.CodeResourceExhausted,
				fmt.Sprintf("the request is larger than this server takes, %s bytes", max))
			return
		}

		// The rate limit's, or a handler's: as it was.
		a.ResponseWriter.WriteHeader(a.held)
		_, _ = a.ResponseWriter.Write(a.body.Bytes())

	case http.StatusNotFound:
		a.fail(http.StatusNotFound, connect.CodeUnimplemented,
			fmt.Sprintf("%s is not a route of this server", a.r.URL.Path))

	case http.StatusUnsupportedMediaType:
		a.fail(http.StatusUnsupportedMediaType, connect.CodeInvalidArgument,
			fmt.Sprintf("%s does not take a body of %q", a.r.URL.Path, a.r.Header.Get("Content-Type")))

	case http.StatusMethodNotAllowed:
		msg := fmt.Sprintf("%s does not take %s", a.r.URL.Path, a.r.Method)
		if allow := a.Header().Get("Allow"); allow != "" {
			msg += "; it takes " + allow
		}
		a.fail(http.StatusMethodNotAllowed, connect.CodeUnimplemented, msg)

	default:
		// What connect-go refuses with a status alone -- a bidi stream over
		// HTTP/1.1, 505 -- is said in the status's own words rather than as an
		// empty message.
		msg := strings.TrimSpace(a.body.String())
		if msg == "" {
			msg = http.StatusText(a.held)
		}
		a.fail(a.held, connect.CodeUnknown, msg)
	}
}

// fail writes the error as Connect writes one: `{"code": ..., "message": ...}`,
// which is what a page's client reads its code from.
func (a *answer) fail(status int, code connect.Code, msg string) {
	h := a.Header()
	h.Del("Content-Length")
	h.Del("X-Content-Type-Options")
	h.Set("Content-Type", "application/json")

	b, _ := json.Marshal(struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}{code.String(), msg})

	a.ResponseWriter.WriteHeader(status)
	_, _ = a.ResponseWriter.Write(b)
}

// tooLarge is whether a Connect error is gRPC's refusal of a message larger
// than the server takes, and the largest it takes.
//
// Read off gRPC's sentence, which is the one thing that tells it from the rate
// limit's: both are `ResourceExhausted`. TestWhatCannotBeReadIsTheCallers
// holds it to grpc-go's words, so a release that changes them fails there.
func tooLarge(body []byte) (string, bool) {
	var e struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &e); err != nil || e.Code != connect.CodeResourceExhausted.String() {
		return "", false
	}

	for _, prefix := range []string{
		"grpc: received message larger than max (",
		"grpc: received message after decompression larger than max (",
	} {
		rest, ok := strings.CutPrefix(e.Message, prefix)
		if !ok {
			continue
		}

		// "(5242885 vs. 4194304)": what came, and the most it takes.
		_, max, _ := strings.Cut(strings.TrimSuffix(rest, ")"), " vs. ")
		return max, true
	}

	return "", false
}
