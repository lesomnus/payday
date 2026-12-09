package web

import (
	"encoding/binary"
	"io"
	"mime"
	"net/http"
	"strings"
)

// stopped is `h` with a request's body read the way its call frames its
// messages, and ended at the first message known to be larger than `limit`:
// what the front reads of a call it refuses for its size is bounded by the
// limit and not by the body.
//
// # Why the body, and not connect-go's limit alone
//
// connect-go refuses a message over the limit it is mounted with, and then
// reads the rest of it to throw away -- a Connect unary body to its end, to
// name its size in its sentence; an envelope's payload for the length its
// prefix declares, which is up to 4 GiB -- so that the connection can carry
// the next request. Nothing of it is held, but all of it is read, and the
// option that would stop it is not one connect-go has. Ending the body where
// the message is known to be too large leaves connect-go nothing to read:
// it reads, is told [http.MaxBytesError] -- which it already answers
// `resource_exhausted` ([receiving] makes that the one sentence) -- and
// returns.
//
// What is left of the body is then `net/http`'s, as it is for any handler that
// did not read a request: an HTTP/1.1 connection with more unread than it
// drains is answered `Connection: close`, and closed once the client has had
// time to read the answer; an HTTP/2 stream is ended after its answer, and what
// the client may still send on it is bounded by the stream's flow control.
// That is not done again here. TestARefusedCallIsReadAsFarAsTheLimitAndNoFurther
// holds what the server reads, under both.
//
// [http.MaxBytesReader] was turned down. It reads a body as one message,
// which is right for Connect unary alone, and it reads up to its limit before
// it fails where the body has already said it is longer; and it tells
// `net/http` to close the connection only through the server's own
// ResponseWriter, which a handler behind [answered] is not handed.
func stopped(h http.Handler, limit int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body == nil || r.Body == http.NoBody {
			h.ServeHTTP(w, r)

			return
		}

		// A copy, as `http.MaxBytesHandler` makes one: the request is the
		// server's, and the body it holds is what `net/http` drains or ends
		// after.
		r2 := *r
		if enveloped(r.Header.Get("Content-Type")) {
			r2.Body = &envelopes{r: r.Body, limit: int64(limit)}
		} else {
			r2.Body = whole(r.Body, r.ContentLength, int64(limit))
		}

		h.ServeHTTP(w, &r2)
	})
}

// enveloped is whether a call of this content type sends its messages in
// envelopes -- Connect's streams, gRPC-Web and gRPC -- rather than as the body
// itself, which is Connect unary.
//
// Read as connect-go reads it to choose the protocol: the media type with its
// parameters set aside, in lower case. A call framed one way and read as the
// other would be refused for a size it does not have.
func enveloped(ct string) bool {
	if base, _, err := mime.ParseMediaType(ct); err == nil {
		ct = base
	}

	return strings.HasPrefix(ct, "application/connect+") || strings.HasPrefix(ct, "application/grpc")
}

// one is a Connect unary body: one message, which is the body.
type one struct {
	r io.ReadCloser

	// left is how much more of the body is the message's to have.
	left  int64
	limit int64
	err   error
}

// whole is a body of one message that fails once more than `limit` bytes
// would have been read of it, and at once -- with nothing read -- where the
// body declares a length larger than that.
func whole(r io.ReadCloser, length, limit int64) *one {
	o := &one{r: r, left: limit, limit: limit}
	if length > limit {
		o.err = &http.MaxBytesError{Limit: limit}
	}

	return o
}

func (o *one) Read(p []byte) (int, error) {
	if o.err != nil {
		return 0, o.err
	}
	if len(p) == 0 {
		return 0, nil
	}

	// One byte past what is left, and no more: that byte is what tells a body
	// of exactly the limit from a larger one.
	if int64(len(p)) > o.left+1 {
		p = p[:o.left+1]
	}

	n, err := o.r.Read(p)
	if int64(n) <= o.left {
		o.left -= int64(n)

		return n, err
	}

	n = int(o.left)
	o.left = 0
	o.err = &http.MaxBytesError{Limit: o.limit}

	return n, o.err
}

func (o *one) Close() error { return o.r.Close() }

// envelopes is a body of messages in envelopes -- a byte of flags, four of
// big-endian length, then the message -- that ends after a prefix declaring a
// message larger than `limit`.
//
// The prefix itself is handed on, so that connect-go refuses the message by
// its own check, as it would have; its next read, which would have been the
// message, is the end of the body.
//
// A read is never let past the end of the envelope it is in -- a prefix is read
// up to its fifth byte, a message up to its last -- so nothing after a prefix
// is read before the prefix has been looked at. That is also how connect-go
// reads an envelope, a prefix and then exactly its length, so it costs no read
// connect-go would not have made.
type envelopes struct {
	r     io.ReadCloser
	limit int64

	// prefix is the prefix being read, `got` bytes of it so far; `left` is
	// how much of the message after the last prefix is still to come.
	prefix [5]byte
	got    int
	left   int64

	err error
}

func (e *envelopes) Read(p []byte) (int, error) {
	if e.err != nil {
		return 0, e.err
	}
	if len(p) == 0 {
		return 0, nil
	}

	if e.left > 0 {
		if int64(len(p)) > e.left {
			p = p[:e.left]
		}
		n, err := e.r.Read(p)
		e.left -= int64(n)

		return n, err
	}

	if len(p) > len(e.prefix)-e.got {
		p = p[:len(e.prefix)-e.got]
	}
	n, err := e.r.Read(p)
	e.got += copy(e.prefix[e.got:], p[:n])
	if e.got < len(e.prefix) {
		return n, err
	}

	e.got = 0
	size := int64(binary.BigEndian.Uint32(e.prefix[1:]))
	if size > e.limit {
		// Not with the prefix but on the read after it: the prefix is handed
		// on as any other is, and connect-go, reading it with `io.ReadFull`,
		// would set aside an error that came with its last byte anyway.
		e.err = &http.MaxBytesError{Limit: e.limit}

		return n, nil
	}
	e.left = size

	return n, err
}

func (e *envelopes) Close() error { return e.r.Close() }
