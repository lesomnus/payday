package asset

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"testing"

	"github.com/lesomnus/flob"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/lesomnus/payday/frame"
)

// The bridge on its own: a stream of messages in, the handler's response out,
// as a page's sandbox sends and reads them. `internal/apptest/ts` has it in a
// browser, against the app's own chain.

// pipeStream is a server stream fed by a test: what `in` holds is received,
// in order, and its close is the page's half-close; what is sent is kept.
type pipeStream struct {
	grpc.ServerStream
	ctx context.Context
	in  chan []byte

	mu   sync.Mutex
	sent [][]byte
}

func (s *pipeStream) Context() context.Context { return s.ctx }

func (s *pipeStream) RecvMsg(m any) error {
	select {
	case b, ok := <-s.in:
		if !ok {
			return io.EOF
		}
		m.(*wrapperspb.BytesValue).Value = b
		return nil
	case <-s.ctx.Done():
		return status.FromContextError(s.ctx.Err()).Err()
	}
}

func (s *pipeStream) SendMsg(m any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, bytes.Clone(m.(*wrapperspb.BytesValue).GetValue()))
	return nil
}

// bridged is what one request over the bridge was answered with.
type bridged struct {
	status int
	header http.Header
	body   []byte
	chunks []int
	err    error
}

// fetch sends one request over the bridge to `h`: the head as `ask` says it
// -- the length among it, which a test says or leaves out -- and the body in
// chunks of `chunk` bytes.
func fetch(t *testing.T, h http.Handler, ask bridgeAsk, body []byte, chunk int) bridged {
	t.Helper()

	ctx := peer.NewContext(t.Context(), &peer.Peer{Addr: &net.UnixAddr{Name: "page", Net: "js"}})
	ss := &pipeStream{ctx: ctx, in: make(chan []byte)}
	head, err := json.Marshal(ask)
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() { done <- bridge(h, ss) }()

	// Sent as the page sends it: the head, the chunks, the half-close -- and
	// given up on once the handler has answered, as a page's pump is when
	// the stream ends.
	go func() {
		defer close(ss.in)
		for _, b := range append([][]byte{head}, chunks(body, chunk)...) {
			select {
			case ss.in <- b:
			case <-ctx.Done():
				return
			}
		}
	}()

	out := bridged{err: <-done}
	if len(ss.sent) == 0 {
		return out
	}

	var a bridgeAnswer
	require.NoError(t, json.Unmarshal(ss.sent[0], &a), string(ss.sent[0]))
	out.status, out.header = a.Status, http.Header(a.Headers)
	for _, b := range ss.sent[1:] {
		out.body = append(out.body, b...)
		out.chunks = append(out.chunks, len(b))
	}

	return out
}

func chunks(b []byte, n int) [][]byte {
	var out [][]byte
	for len(b) > 0 {
		k := min(n, len(b))
		out = append(out, b[:k])
		b = b[k:]
	}
	return out
}

func lengthOf(n int64) *int64 { return &n }

func TestTheBridgeUploadsAndDownloadsThroughTheChain(t *testing.T) {
	x := require.New(t)
	s := newStore(t, flob.NewMemStores(), Options{})
	tenant := newTenant()

	// The chain the handler was made with, and what it was told: the method,
	// the headers of the head as the call's metadata, and the connection as
	// the peer.
	var told []string
	seen := func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		p, _ := peer.FromContext(ctx)
		told = append(told, info.FullMethod+" "+first(md.Get("authorization"))+" "+p.Addr.String())
		return next(ctx, req)
	}
	h := NewHandler(context.Background(), s, chain(seen, as(tenant, tenant)))

	// More than a chunk and not a whole number of them, so the body goes
	// over several messages each way and the last is short.
	content := bytes.Repeat([]byte("0123456789abcdef"), (3*bridgeChunk+100)/16)
	digest := string(flob.DigestFromBytes(content))

	up := fetch(t, h, bridgeAsk{
		Method:  http.MethodPost,
		Path:    "/assets/",
		Headers: map[string][]string{"Content-Type": {"application/octet-stream"}, "authorization": {"Plain @acme/admin"}},
		Length:  lengthOf(int64(len(content))),
	}, content, 1000)
	x.NoError(up.err)
	x.Equal(http.StatusCreated, up.status, string(up.body))
	x.Equal(`"`+digest+`"`, up.header.Get("ETag"))
	x.JSONEq(`{"ref":{"digest":"`+digest+`","size":"`+strconv.Itoa(len(content))+`"}}`, string(up.body))

	down := fetch(t, h, bridgeAsk{
		Method:  http.MethodGet,
		Path:    "/assets/" + tenant.String() + "/" + digest,
		Headers: map[string][]string{"Accept": {"application/json"}, "authorization": {"Plain @acme/admin"}},
	}, nil, 0)
	x.NoError(down.err)
	x.Equal(http.StatusOK, down.status)
	x.Equal("application/octet-stream", down.header.Get("Content-Type"))
	x.Equal(content, down.body)
	x.Equal([]int{bridgeChunk, bridgeChunk, bridgeChunk, len(content) - 3*bridgeChunk}, down.chunks, "a chunk a message, none larger")

	x.Equal([]string{
		MethodUpload + " Plain @acme/admin page",
		MethodDownload + " Plain @acme/admin page",
	}, told)
}

func first(vs []string) string {
	if len(vs) == 0 {
		return ""
	}
	return vs[0]
}

func TestTheBridgeAnswersARefusalAsTheHandlerWritesIt(t *testing.T) {
	x := require.New(t)
	s := newStore(t, flob.NewMemStores(), Options{})

	refuse := func(context.Context, any, *grpc.UnaryServerInfo, grpc.UnaryHandler) (any, error) {
		return nil, status.Error(codes.Unauthenticated, "who is this")
	}
	h := NewHandler(context.Background(), s, refuse)

	res := fetch(t, h, bridgeAsk{
		Method:  http.MethodPost,
		Path:    "/assets/",
		Headers: map[string][]string{"Content-Type": {"application/octet-stream"}},
		Length:  lengthOf(10),
	}, []byte("never kept"), 4)

	// A response, and the stream OK: the refusal is the handler's answer,
	// which the page's client reads as it reads one over HTTP.
	x.NoError(res.err)
	x.Equal(http.StatusUnauthorized, res.status)
	code, _ := refusal(t, res.body)
	x.Equal("unauthenticated", code)
	x.Empty(namespaces(t, s.stores))
}

func TestTheBridgeHoldsAnUploadToTheLimit(t *testing.T) {
	s := newStore(t, flob.NewMemStores(), Options{UploadLimit: 100})
	tenant := newTenant()
	h := NewHandler(context.Background(), s, as(tenant, tenant))

	octets := map[string][]string{"Content-Type": {"application/octet-stream"}}
	for name, tc := range map[string]struct {
		length *int64
		body   []byte
	}{
		// Said, and refused before a byte is read.
		"said": {lengthOf(101), bytes.Repeat([]byte{1}, 101)},
		// Not said, and refused as the body passes the limit.
		"unsaid": {nil, bytes.Repeat([]byte{1}, 1000)},
	} {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)
			res := fetch(t, h, bridgeAsk{Method: http.MethodPost, Path: "/assets/", Headers: octets, Length: tc.length}, tc.body, 10)
			x.NoError(res.err)
			x.Equal(http.StatusRequestEntityTooLarge, res.status, string(res.body))
			code, _ := refusal(t, res.body)
			x.Equal("resource_exhausted", code)
		})
	}

	// And an ask, by the size it says.
	x := require.New(t)
	said := []byte(askOf(digestOf([]byte("x")), 101))
	res := fetch(t, h, bridgeAsk{
		Method:  http.MethodPost,
		Path:    "/assets/",
		Headers: map[string][]string{"Content-Type": {"application/json"}},
		Length:  lengthOf(int64(len(said))),
	}, said, 1000)
	x.Equal(http.StatusRequestEntityTooLarge, res.status, string(res.body))
	x.Empty(namespaces(t, s.stores))
}

func TestTheBridgeReadsNoMoreThanTheLengthSaid(t *testing.T) {
	x := require.New(t)

	var got []byte
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var err error
		got, err = io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, err.Error())
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	// Fewer than said is a body that did not arrive whole.
	res := fetch(t, h, bridgeAsk{Method: http.MethodPost, Path: "/x", Length: lengthOf(10)}, []byte("12345"), 2)
	x.NoError(res.err)
	x.Equal(http.StatusBadRequest, res.status)
	x.Equal(io.ErrUnexpectedEOF.Error(), string(res.body))

	// More than said is not read.
	res = fetch(t, h, bridgeAsk{Method: http.MethodPost, Path: "/x", Length: lengthOf(3)}, []byte("12345"), 2)
	x.NoError(res.err)
	x.Equal(http.StatusNoContent, res.status)
	x.Equal([]byte("123"), got)
}

func TestTheBridgeSaysAResponseCutShort(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		// Fewer bytes than the head said, as `http.ServeContent` leaves a
		// file whose reader failed half way.
		"short": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "10")
			_, _ = w.Write([]byte("123"))
		},
		// And net/http's own way to cut one, which `webcall.Recover` takes
		// once some of the answer has left.
		"aborted": func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("123"))
			panic(http.ErrAbortHandler)
		},
	} {
		t.Run(name, func(t *testing.T) {
			res := fetch(t, h, bridgeAsk{Method: http.MethodGet, Path: "/x"}, nil, 0)
			require.Equal(t, codes.Unavailable, status.Code(res.err), res.err)
			require.Equal(t, http.StatusOK, res.status)
		})
	}

	// A HEAD says a length and sends none, which is whole.
	res := fetch(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "10")
		w.WriteHeader(http.StatusOK)
	}), bridgeAsk{Method: http.MethodHead, Path: "/x"}, nil, 0)
	require.NoError(t, res.err)
}

func TestTheBridgeRefusesWhatIsNotARequest(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("served %s %s", r.Method, r.URL)
	})

	for name, head := range map[string]string{
		"not json":       `GET /`,
		"another host":   `{"method":"GET","path":"//example.com/assets/"}`,
		"a url":          `{"method":"GET","path":"https://example.com/assets/"}`,
		"no method":      `{"method":"","path":"/assets/"}`,
		"a bad method":   `{"method":"G T","path":"/assets/"}`,
		"less than none": `{"method":"POST","path":"/assets/","length":-1}`,
	} {
		t.Run(name, func(t *testing.T) {
			ss := &pipeStream{ctx: t.Context(), in: make(chan []byte, 1)}
			ss.in <- []byte(head)
			close(ss.in)
			err := bridge(h, ss)
			require.Equal(t, codes.InvalidArgument, status.Code(err), err)
			require.Empty(t, ss.sent)
		})
	}

	t.Run("no head", func(t *testing.T) {
		ss := &pipeStream{ctx: t.Context(), in: make(chan []byte)}
		close(ss.in)
		require.Equal(t, codes.InvalidArgument, status.Code(bridge(h, ss)))
	})
}

func TestTheBridgeIsPassedByTheStreamInterceptors(t *testing.T) {
	x := require.New(t)

	refused := errors.New("refused")
	refuse := func(any, grpc.ServerStream, *grpc.StreamServerInfo, grpc.StreamHandler) error { return refused }
	is := skipBridge([]grpc.StreamServerInterceptor{refuse, refuse})
	x.Len(is, 2)

	served := 0
	next := func(any, grpc.ServerStream) error { served++; return nil }
	for _, i := range is {
		x.NoError(i(nil, nil, &grpc.StreamServerInfo{FullMethod: methodBridge}, next))
		x.ErrorIs(i(nil, nil, &grpc.StreamServerInfo{FullMethod: "/app.RobotService/Watch"}, next), refused)
	}
	x.Equal(2, served)

	// And the name the page sends to.
	x.Equal(methodBridge, "/"+bridgeDesc.ServiceName+"/"+bridgeDesc.Streams[0].StreamName)
}

// A frame is put on the call by the chain the handler was made with, and by
// nothing the bridge's stream carried: [SkipBridge] passes the stream by the
// authentication, so a frame on its context would be one nobody vouched for.
func TestTheBridgeAddsNothingOfItsStreamToTheCall(t *testing.T) {
	x := require.New(t)
	s := newStore(t, flob.NewMemStores(), Options{})
	tenant := newTenant()

	var had bool
	look := func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		_, had = frame.From(ctx)
		md, _ := metadata.FromIncomingContext(ctx)
		x.Empty(md.Get("stream-only"), "the stream's own metadata is not the call's")
		return next(ctx, req)
	}
	h := NewHandler(context.Background(), s, chain(look, as(tenant, tenant)))

	ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs("stream-only", "1"))
	ss := &pipeStream{ctx: ctx, in: make(chan []byte, 2)}
	ss.in <- []byte(`{"method":"POST","path":"/assets/","headers":{"Content-Type":["application/octet-stream"]},"length":1}`)
	ss.in <- []byte("a")
	close(ss.in)
	x.NoError(bridge(h, ss))
	x.False(had)

	var a bridgeAnswer
	x.NoError(json.Unmarshal(ss.sent[0], &a))
	x.Equal(http.StatusCreated, a.Status)
	x.True(in(t, s, NamespaceOf(tenant), digestOf([]byte("a"))))
}
