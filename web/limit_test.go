package web_test

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/web"
)

// What the listener reads of a call: up to the largest message the server
// takes, and no further.

// limit is the server's limit in these tests, small enough that a message of
// it is cheap to make.
const limit = 1 << 20

// sentence is what a caller is told of a message larger than `max`.
func sentence(max int) string {
	return fmt.Sprintf("the request is larger than this server takes, %d bytes", max)
}

// filled is `n` bytes made from one small chunk read over and over, so that
// nothing but its reader ever holds more than the chunk.
type filled struct {
	chunk []byte
	n     int64
}

func (f *filled) Read(p []byte) (int, error) {
	if f.n <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > f.n {
		p = p[:f.n]
	}

	n := 0
	for n < len(p) {
		n += copy(p[n:], f.chunk)
	}
	f.n -= int64(n)

	return n, nil
}

// counted is a reader that says how much was read of it.
//
// Atomic, because the transport reads the body on a goroutine of its own.
type counted struct {
	r io.Reader
	n atomic.Int64
}

func (c *counted) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))

	return n, err
}

// made is `head`, then `n` bytes of `b`, then `tail`, and how many bytes that
// is.
func made(head []byte, b byte, n int64, tail []byte) (io.Reader, int64) {
	return io.MultiReader(bytes.NewReader(head), &filled{bytes.Repeat([]byte{b}, 32<<10), n}, bytes.NewReader(tail)),
		int64(len(head)) + n + int64(len(tail))
}

// enveloped is [made] in the envelope both streaming wires put a message in,
// which says the whole length.
func enveloped(head []byte, b byte, n int64, tail []byte) (io.Reader, int64) {
	r, size := made(head, b, n, tail)

	var prefix [5]byte
	binary.BigEndian.PutUint32(prefix[1:], uint32(size))

	return io.MultiReader(bytes.NewReader(prefix[:]), r), 5 + size
}

// blobbed is the head of a protobuf Sample whose `blob` is `n` bytes: the tag
// and the length, with the bytes themselves to follow.
func blobbed(n int64) []byte {
	b := protowire.AppendTag(nil, 3, protowire.BytesType)

	return protowire.AppendVarint(b, uint64(n))
}

// ofSize is a protobuf Sample of exactly `size` bytes.
func ofSize(t *testing.T, size int) []byte {
	t.Helper()

	// The length's own length depends on the length.
	n := size - len(blobbed(int64(size)))
	for n+len(blobbed(int64(n))) < size {
		n++
	}

	m := dynamicpb.NewMessage(sampleSchema().Messages().ByName("Sample"))
	m.Set(m.Descriptor().Fields().ByName("blob"), protoreflect.ValueOfBytes(bytes.Repeat([]byte{'a'}, n)))

	b, err := proto.Marshal(m)
	require.NoError(t, err)
	require.Equal(t, size, len(b))

	return b
}

// padded is the JSON of a small Sample, with whitespace after it to `size`
// bytes.
func padded(size int) []byte {
	b := []byte(`{"text":"a"}`)

	return append(b, bytes.Repeat([]byte{' '}, size-len(b))...)
}

// refusal is how a call ended: its HTTP status, and the code and message of
// the error it ended with, read the way the call's protocol carries them -- a
// Connect unary call's body, a Connect stream's last frame, gRPC-Web's
// headers or its trailer frame. A call that ended well has no code.
type refusal struct {
	status  int
	code    string
	message string
}

func refusalOf(t *testing.T, ct string, res *http.Response) refusal {
	t.Helper()
	x := require.New(t)

	got := refusal{status: res.StatusCode}
	switch {
	case strings.HasPrefix(ct, "application/connect+"):
		r := bufio.NewReader(res.Body)
		for {
			flags, b, err := frame(r)
			x.NoError(err)
			if flags&0b10 == 0 {
				continue
			}

			var end struct {
				Error *struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			x.NoError(json.Unmarshal(b, &end), "%s", b)
			if end.Error != nil {
				got.code, got.message = end.Error.Code, end.Error.Message
			}

			return got
		}

	case strings.HasPrefix(ct, "application/grpc-web"):
		trailer := http.Header{}
		for k, v := range res.Header {
			trailer[k] = v
		}
		if trailer.Get("Grpc-Status") == "" {
			r := bufio.NewReader(res.Body)
			for {
				flags, b, err := frame(r)
				x.NoError(err)
				if flags&0x80 == 0 {
					continue
				}

				for line := range strings.SplitSeq(strings.TrimSpace(string(b)), "\r\n") {
					k, v, _ := strings.Cut(line, ":")
					trailer.Set(k, strings.TrimSpace(v))
				}

				break
			}
		}

		n, err := strconv.Atoi(trailer.Get("Grpc-Status"))
		x.NoError(err, "%v", trailer)
		if n != 0 {
			got.code = connect.Code(n).String()
		}
		got.message, err = url.PathUnescape(trailer.Get("Grpc-Message"))
		x.NoError(err)

		return got

	default:
		b, err := io.ReadAll(res.Body)
		x.NoError(err)
		if res.StatusCode == http.StatusOK {
			return got
		}

		var e struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		x.NoError(json.Unmarshal(b, &e), "%.200s", b)
		got.code, got.message = e.Code, e.Message

		return got
	}
}

// TestARefusedCallCostsNoMoreThanTheLimit: a body far larger than the server
// takes is refused as it arrives, and what refusing it costs does not grow
// with the body -- in each protocol a page speaks, and with the handler never
// called.
//
// Measured as `TotalAlloc`, which only grows, so it is what was allocated
// while the call was made whenever the collector ran. The bound is a few times
// the limit with room to spare, and nothing near the body.
func TestARefusedCallCostsNoMoreThanTheLimit(t *testing.T) {
	const huge = 256 << 20

	e := enterWith(t, false, config.ServerConfig{MaxRecvMsgSize: limit})

	for _, tc := range []struct {
		name   string
		method string
		ct     string
		body   func() (io.Reader, int64)
	}{
		{"connect unary json", "Echo", "application/json", func() (io.Reader, int64) {
			return made([]byte(`{"text":"`), 'a', huge, []byte(`"}`))
		}},
		{"connect unary protobuf", "Echo", "application/proto", func() (io.Reader, int64) {
			return made(blobbed(huge), 'a', huge, nil)
		}},
		{"connect stream", "Count", "application/connect+json", func() (io.Reader, int64) {
			return enveloped([]byte(`{"text":"`), 'a', huge, []byte(`"}`))
		}},
		{"grpc-web", "Echo", "application/grpc-web+proto", func() (io.Reader, int64) {
			return enveloped(blobbed(huge), 'a', huge, nil)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)
			called := e.sample.calls()

			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)

			body, size := tc.body()
			sent := &counted{r: body}
			res := e.send(t, t.Context(), tc.method, tc.ct, sent, size)
			got := refusalOf(t, tc.ct, res)

			runtime.ReadMemStats(&after)

			x.Equal("resource_exhausted", got.code, "%+v", got)
			x.Equal(sentence(limit), got.message)
			if tc.ct == "application/json" || tc.ct == "application/proto" {
				x.Equal(http.StatusRequestEntityTooLarge, got.status)
			}
			x.Equal(called, e.sample.calls(), "the handler was called")
			x.Equal(size, sent.n.Load(), "the body was not sent whole")

			grew := after.TotalAlloc - before.TotalAlloc
			x.Less(grew, uint64(32<<20), "refusing %d bytes allocated %d", size, grew)
		})
	}
}

// TestAMessageOfTheLimitIsTakenAndNoMore: the edge is the server's -- a
// protobuf message of exactly the limit is taken and one byte more is not --
// and a JSON body of the limit is taken.
func TestAMessageOfTheLimitIsTakenAndNoMore(t *testing.T) {
	e := enterWith(t, false, config.ServerConfig{MaxRecvMsgSize: limit})

	for _, tc := range []struct {
		ct   string
		body func([]byte) []byte
	}{
		{"application/proto", func(b []byte) []byte { return b }},
		{"application/grpc-web+proto", func(b []byte) []byte { return framed(0, b) }},
	} {
		t.Run(tc.ct, func(t *testing.T) {
			x := require.New(t)

			res := e.post(t, t.Context(), "Echo", tc.ct, tc.body(ofSize(t, limit)))
			got := refusalOf(t, tc.ct, res)
			x.Equal(http.StatusOK, got.status)
			x.Empty(got.code, "%+v", got)

			res = e.post(t, t.Context(), "Echo", tc.ct, tc.body(ofSize(t, limit+1)))
			got = refusalOf(t, tc.ct, res)
			x.Equal("resource_exhausted", got.code, "%+v", got)
			x.Equal(sentence(limit), got.message)
		})
	}

	t.Run("json", func(t *testing.T) {
		x := require.New(t)

		res := e.post(t, t.Context(), "Echo", "application/json", padded(limit))
		got := refusalOf(t, "application/json", res)
		x.Equal(http.StatusOK, got.status, "%+v", got)
	})
}

// TestAJsonBodyIsMeasuredAsItArrives: a JSON body larger than the limit is
// refused though the message it spells is a few bytes -- one number, held to
// the body as it arrives -- in the same 413 as any other.
func TestAJsonBodyIsMeasuredAsItArrives(t *testing.T) {
	e := enterWith(t, false, config.ServerConfig{MaxRecvMsgSize: limit})

	t.Run("connect unary", func(t *testing.T) {
		x := require.New(t)

		res := e.post(t, t.Context(), "Echo", "application/json", padded(limit+1))
		body, err := io.ReadAll(res.Body)
		x.NoError(err)
		x.Equal(http.StatusRequestEntityTooLarge, res.StatusCode, "%.200s", body)
		x.Equal(`{"code":"resource_exhausted","message":"`+sentence(limit)+`"}`, string(body))
	})

	t.Run("connect stream", func(t *testing.T) {
		x := require.New(t)

		res := e.post(t, t.Context(), "Count", "application/connect+json", framed(0, padded(limit+1)))
		got := refusalOf(t, "application/connect+json", res)
		x.Equal("resource_exhausted", got.code, "%+v", got)
		x.Equal(sentence(limit), got.message)
	})
}

// TestTheRefusalIsOneSentence: a call with a message larger than the server
// takes is told so in one sentence, naming the largest it takes, in every
// protocol -- and whether the listener refused it as it arrived or the gRPC
// server refused it after, which it does for a JSON body that fits and spells
// a protobuf that does not. For a Connect unary call it is the whole body, as
// every other failure on this listener is.
//
// The second half is grpc-go's sentence read back ([tooLarge]): a release that
// changes its words fails here.
func TestTheRefusalIsOneSentence(t *testing.T) {
	big := func(n int) []byte { return []byte(`{"text":"` + strings.Repeat("a", n) + `"}`) }

	for _, tc := range []struct {
		name string

		// what the listener is told the server takes, and what the server
		// takes.
		listener, server int

		// a Connect body the one refusing refuses, and a protobuf one.
		json, proto []byte
	}{
		{"the listener refuses", limit, limit, padded(limit + 1), ofSize(t, limit+1)},
		{"the server refuses", 8 << 20, limit, big(2 << 20), ofSize(t, 2<<20)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := enter2(t, config.ServerConfig{MaxRecvMsgSize: tc.listener}, grpc.MaxRecvMsgSize(tc.server))
			says := sentence(limit)

			t.Run("connect unary", func(t *testing.T) {
				x := require.New(t)

				res := e.post(t, t.Context(), "Echo", "application/json", tc.json)
				body, err := io.ReadAll(res.Body)
				x.NoError(err)
				x.Equal(http.StatusRequestEntityTooLarge, res.StatusCode, "%.200s", body)
				x.Equal("application/json", res.Header.Get("Content-Type"))
				x.Equal(`{"code":"resource_exhausted","message":"`+says+`"}`, string(body))
			})

			t.Run("connect stream", func(t *testing.T) {
				x := require.New(t)

				res := e.post(t, t.Context(), "Count", "application/connect+json", framed(0, tc.json))
				got := refusalOf(t, "application/connect+json", res)
				x.Equal("resource_exhausted", got.code, "%+v", got)
				x.Equal(says, got.message)
			})

			t.Run("grpc-web", func(t *testing.T) {
				x := require.New(t)

				res := e.post(t, t.Context(), "Echo", "application/grpc-web+proto", framed(0, tc.proto))
				got := refusalOf(t, "application/grpc-web+proto", res)
				x.Equal("resource_exhausted", got.code, "%+v", got)
				x.Equal(says, got.message)
			})

			t.Run("grpc", func(t *testing.T) {
				x := require.New(t)

				addr := strings.TrimPrefix(e.url, "https://")
				cc, err := grpc.NewClient("passthrough:///"+addr, grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
					RootCAs: e.client.Transport.(*http.Transport).TLSClientConfig.RootCAs,
				})))
				x.NoError(err)
				defer cc.Close()

				req := dynamicpb.NewMessage(sampleSchema().Messages().ByName("Sample"))
				x.NoError(proto.Unmarshal(tc.proto, req))
				res := dynamicpb.NewMessage(sampleSchema().Messages().ByName("Sample"))

				err = cc.Invoke(t.Context(), "/payday.webtest.Samples/Echo", req, res)
				x.Equal(codes.ResourceExhausted, status.Code(err), "%v", err)
				x.Equal(says, status.Convert(err).Message())
			})
		})
	}
}

// TestARaisedLimitIsRaisedHereToo: a deployment that raises
// `server.max_recv_msg_size` raises it for a page as well as for a gRPC
// client, from the one field -- `web.New` is handed the configuration the
// server was built from -- and a body over it is refused naming it.
func TestARaisedLimitIsRaisedHereToo(t *testing.T) {
	x := require.New(t)
	e := enterWith(t, false, config.ServerConfig{MaxRecvMsgSize: 8 << 20})

	text := strings.Repeat("a", 6<<20)
	res := e.post(t, t.Context(), "Echo", "application/json", []byte(`{"text":"`+text+`"}`))
	body, err := io.ReadAll(res.Body)
	x.NoError(err)
	x.Equal(http.StatusOK, res.StatusCode, "%.200s", body)
	x.Contains(string(body), text)

	res = e.post(t, t.Context(), "Echo", "application/json", padded(8<<20))
	body, err = io.ReadAll(res.Body)
	x.NoError(err)
	x.Equal(http.StatusOK, res.StatusCode, "%.200s", body)

	for _, b := range [][]byte{
		[]byte(`{"text":"` + strings.Repeat("a", 9<<20) + `"}`),
		padded(9 << 20),
	} {
		res = e.post(t, t.Context(), "Echo", "application/json", b)
		body, err = io.ReadAll(res.Body)
		x.NoError(err)
		x.Equal(http.StatusRequestEntityTooLarge, res.StatusCode, "%.200s", body)
		x.Equal(`{"code":"resource_exhausted","message":"`+sentence(8<<20)+`"}`, string(body))
	}
}

// sampled is the sample on a gRPC server built with `opts` and nothing else.
func sampled(opts ...grpc.ServerOption) *grpc.Server {
	s := &sample{held: make(chan struct{}, 1), ended: make(chan struct{}), done: make(chan struct{}, 1)}
	g := grpc.NewServer(opts...)
	g.RegisterService(s.desc(), s)

	return g
}

// TestGrpcsDefaultIsTheOneWrittenDown: a gRPC server built with no limit takes
// a message of [web.DefaultMaxRecvMsgSize] and refuses one byte more, which is
// what the listener reads up to for a server it is told nothing about. A
// grpc-go that moves its default fails here.
func TestGrpcsDefaultIsTheOneWrittenDown(t *testing.T) {
	x := require.New(t)

	g := sampled()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	x.NoError(err)
	go func() { _ = g.Serve(l) }()
	t.Cleanup(g.Stop)

	cc, err := grpc.NewClient("passthrough:///"+l.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	x.NoError(err)
	defer cc.Close()

	call := func(size int) error {
		req := dynamicpb.NewMessage(sampleSchema().Messages().ByName("Sample"))
		x.NoError(proto.Unmarshal(ofSize(t, size), req))
		res := dynamicpb.NewMessage(sampleSchema().Messages().ByName("Sample"))

		return cc.Invoke(t.Context(), "/payday.webtest.Samples/Echo", req, res, grpc.MaxCallRecvMsgSize(2*size))
	}

	x.NoError(call(web.DefaultMaxRecvMsgSize))

	err = call(web.DefaultMaxRecvMsgSize + 1)
	x.Equal(codes.ResourceExhausted, status.Code(err), "%v", err)
}

// TestTranscodeAloneHoldsAServerToItsDefault: [web.Transcode] told nothing
// reads a call up to what a server built with no limit takes, and no further.
func TestTranscodeAloneHoldsAServerToItsDefault(t *testing.T) {
	x := require.New(t)

	h, err := web.Transcode(sampled())
	x.NoError(err)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	e := &entrance{url: srv.URL, client: srv.Client()}

	res := e.post(t, t.Context(), "Count", "application/connect+json", framed(0, padded(web.DefaultMaxRecvMsgSize)))
	got := refusalOf(t, "application/connect+json", res)
	x.Empty(got.code, "%+v", got)

	res = e.post(t, t.Context(), "Count", "application/connect+json", framed(0, padded(web.DefaultMaxRecvMsgSize+1)))
	got = refusalOf(t, "application/connect+json", res)
	x.Equal("resource_exhausted", got.code, "%+v", got)
	x.Equal(sentence(web.DefaultMaxRecvMsgSize), got.message)
}
