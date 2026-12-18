package web_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
	_ "google.golang.org/protobuf/types/known/timestamppb" // the schema below imports it

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/web"
)

// What a call through the entrance carries across to the gRPC server and back,
// held against a service of the test's own rather than health's: one message
// with every kind of field whose JSON is a decision -- a 64-bit integer, bytes,
// an enum, a timestamp, a nested message, and each left at its default -- and a
// server stream that can be held open.
//
// The schema is built here and registered the way generated code registers
// one, because the entrance finds a service's schema in the global registry,
// and generated code for a test-only service is a `.proto`, a generator run
// and a file nobody reads for the sake of nine fields.

var sampleSchema = sync.OnceValue(func() protoreflect.FileDescriptor {
	field := func(name string, n int32, t descriptorpb.FieldDescriptorProto_Type, typeName string) *descriptorpb.FieldDescriptorProto {
		f := &descriptorpb.FieldDescriptorProto{
			Name:   proto.String(name),
			Number: proto.Int32(n),
			Type:   t.Enum(),
			Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
		}
		if typeName != "" {
			f.TypeName = proto.String(typeName)
		}

		return f
	}

	list := field("list", 9, descriptorpb.FieldDescriptorProto_TYPE_STRING, "")
	list.Label = descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum()

	fd, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name:       proto.String("payday/web/sample_test.proto"),
		Package:    proto.String("payday.webtest"),
		Syntax:     proto.String("proto3"),
		Dependency: []string{"google/protobuf/timestamp.proto"},
		EnumType: []*descriptorpb.EnumDescriptorProto{{
			Name: proto.String("Kind"),
			Value: []*descriptorpb.EnumValueDescriptorProto{
				{Name: proto.String("KIND_UNSPECIFIED"), Number: proto.Int32(0)},
				{Name: proto.String("KIND_ONE"), Number: proto.Int32(1)},
			},
		}},
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name:  proto.String("Inner"),
				Field: []*descriptorpb.FieldDescriptorProto{field("name", 1, descriptorpb.FieldDescriptorProto_TYPE_STRING, "")},
			},
			{
				Name: proto.String("Sample"),
				Field: []*descriptorpb.FieldDescriptorProto{
					field("text", 1, descriptorpb.FieldDescriptorProto_TYPE_STRING, ""),
					field("count", 2, descriptorpb.FieldDescriptorProto_TYPE_INT64, ""),
					field("blob", 3, descriptorpb.FieldDescriptorProto_TYPE_BYTES, ""),
					field("kind", 4, descriptorpb.FieldDescriptorProto_TYPE_ENUM, ".payday.webtest.Kind"),
					field("at", 5, descriptorpb.FieldDescriptorProto_TYPE_MESSAGE, ".google.protobuf.Timestamp"),
					field("inner", 6, descriptorpb.FieldDescriptorProto_TYPE_MESSAGE, ".payday.webtest.Inner"),
					field("zero", 7, descriptorpb.FieldDescriptorProto_TYPE_INT32, ""),
					field("empty", 8, descriptorpb.FieldDescriptorProto_TYPE_STRING, ""),
					list,
					field("spare", 10, descriptorpb.FieldDescriptorProto_TYPE_MESSAGE, ".payday.webtest.Inner"),
				},
			},
		},
		Service: []*descriptorpb.ServiceDescriptorProto{{
			Name: proto.String("Samples"),
			Method: []*descriptorpb.MethodDescriptorProto{
				{Name: proto.String("Echo"), InputType: proto.String(".payday.webtest.Sample"), OutputType: proto.String(".payday.webtest.Sample")},
				{Name: proto.String("Count"), InputType: proto.String(".payday.webtest.Sample"), OutputType: proto.String(".payday.webtest.Sample"), ServerStreaming: proto.Bool(true)},
				{Name: proto.String("Gather"), InputType: proto.String(".payday.webtest.Sample"), OutputType: proto.String(".payday.webtest.Sample"), ClientStreaming: proto.Bool(true)},
				{Name: proto.String("Talk"), InputType: proto.String(".payday.webtest.Sample"), OutputType: proto.String(".payday.webtest.Sample"), ClientStreaming: proto.Bool(true), ServerStreaming: proto.Bool(true)},
			},
		}},
	}, protoregistry.GlobalFiles)
	if err != nil {
		panic(err)
	}
	if err := protoregistry.GlobalFiles.RegisterFile(fd); err != nil {
		panic(err)
	}

	return fd
})

func sampleOf(t *testing.T, json string) proto.Message {
	t.Helper()

	m := dynamicpb.NewMessage(sampleSchema().Messages().ByName("Sample"))
	require.NoError(t, protojson.Unmarshal([]byte(json), m))

	return m
}

// sample is the service, and what its interceptor saw of the last call.
type sample struct {
	mu       sync.Mutex
	peer     *peer.Peer
	deadline time.Time
	timed    bool
	unknown  int

	// authority is the `:authority` of the last Echo, as its handler reads it.
	authority []string

	// called is how many times Echo or Count has been handed a request.
	called int

	// held is sent on when a Count asked to be held has sent its first
	// message, and ended is closed when it is let go.
	held  chan struct{}
	ended chan struct{}

	// done is sent on when a Gather or a Talk has had its first message and
	// is about to end the call.
	done chan struct{}
}

func (s *sample) saw(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.peer, _ = peer.FromContext(ctx)
	s.deadline, s.timed = ctx.Deadline()
}

func (s *sample) seen() (*peer.Peer, time.Time, bool, int) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.peer, s.deadline, s.timed, s.unknown
}

func (s *sample) echo(ctx context.Context, req proto.Message) (proto.Message, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	s.mu.Lock()
	s.called++
	s.unknown = len(req.ProtoReflect().GetUnknown())
	s.authority = md.Get(":authority")
	s.mu.Unlock()

	if err := grpc.SetHeader(ctx, metadata.Pairs("x-head", "h")); err != nil {
		return nil, err
	}
	if err := grpc.SetTrailer(ctx, metadata.Pairs("x-tail", "t")); err != nil {
		return nil, err
	}

	return req, nil
}

func (s *sample) count(req proto.Message, ss grpc.ServerStream) error {
	s.mu.Lock()
	s.called++
	s.mu.Unlock()

	if err := ss.SetHeader(metadata.Pairs("x-head", "h")); err != nil {
		return err
	}
	ss.SetTrailer(metadata.Pairs("x-tail", "t"))

	if err := ss.SendMsg(req); err != nil {
		return err
	}

	text := req.ProtoReflect().Get(req.ProtoReflect().Descriptor().Fields().ByName("text")).String()
	if text != "hold" {
		return ss.SendMsg(req)
	}

	s.held <- struct{}{}
	<-ss.Context().Done()
	close(s.ended)

	return ss.Context().Err()
}

// enough is Gather and Talk: the call is over after the first message, though
// the client has more to send -- unless the first says "more", when the call
// waits for the next and ends with whatever receiving it ends with.
func (s *sample) enough(ss grpc.ServerStream) error {
	req := dynamicpb.NewMessage(sampleSchema().Messages().ByName("Sample"))
	if err := ss.RecvMsg(req); err != nil {
		return err
	}

	s.done <- struct{}{}

	text := req.ProtoReflect().Get(req.Descriptor().Fields().ByName("text")).String()
	if text == "more" {
		if err := ss.RecvMsg(req); err != nil {
			return err
		}

		return status.Error(codes.FailedPrecondition, "a second message")
	}

	return status.Error(codes.FailedPrecondition, "enough")
}

func (s *sample) desc() *grpc.ServiceDesc {
	in := dynamicpb.NewMessageType(sampleSchema().Messages().ByName("Sample"))

	return &grpc.ServiceDesc{
		ServiceName: "payday.webtest.Samples",
		HandlerType: (*any)(nil),
		Methods: []grpc.MethodDesc{{
			MethodName: "Echo",
			Handler: func(_ any, ctx context.Context, dec func(any) error, icp grpc.UnaryServerInterceptor) (any, error) {
				req := in.New().Interface()
				if err := dec(req); err != nil {
					return nil, err
				}
				h := func(ctx context.Context, req any) (any, error) { return s.echo(ctx, req.(proto.Message)) }
				if icp == nil {
					return h(ctx, req)
				}

				return icp(ctx, req, &grpc.UnaryServerInfo{Server: s, FullMethod: "/payday.webtest.Samples/Echo"}, h)
			},
		}},
		Streams: []grpc.StreamDesc{{
			StreamName:    "Count",
			ServerStreams: true,
			Handler: func(_ any, ss grpc.ServerStream) error {
				req := in.New().Interface()
				if err := ss.RecvMsg(req); err != nil {
					return err
				}

				return s.count(req, ss)
			},
		}, {
			StreamName:    "Gather",
			ClientStreams: true,
			Handler:       func(_ any, ss grpc.ServerStream) error { return s.enough(ss) },
		}, {
			StreamName:    "Talk",
			ClientStreams: true,
			ServerStreams: true,
			Handler:       func(_ any, ss grpc.ServerStream) error { return s.enough(ss) },
		}},
	}
}

// entrance is the sample served the way an app serves its listener, and the
// address the HTTP server saw the last request come from.
type entrance struct {
	url    string
	client *http.Client
	sample *sample

	mu     sync.Mutex
	remote string
}

func (e *entrance) from() string {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.remote
}

func enter(t *testing.T, secure bool) *entrance {
	t.Helper()

	return enterWith(t, secure, config.ServerConfig{})
}

// enterWith is the entrance in front of a server built from `c`, as an app
// builds both from its configuration; `opts` are said to the gRPC server after
// what `c` says, and so over it.
func enterWith(t *testing.T, secure bool, c config.ServerConfig, opts ...grpc.ServerOption) *entrance {
	t.Helper()

	return serve(t, func(srv *httptest.Server) {
		if secure {
			srv.StartTLS()
		} else {
			srv.Start()
		}
	}, c, opts...)
}

// enter2 is the entrance over HTTP/2, which a Connect bidirectional stream
// needs, and gRPC.
func enter2(t *testing.T, c config.ServerConfig, opts ...grpc.ServerOption) *entrance {
	t.Helper()

	return serve(t, func(srv *httptest.Server) {
		srv.EnableHTTP2 = true
		srv.StartTLS()
	}, c, opts...)
}

func serve(t *testing.T, start func(*httptest.Server), c config.ServerConfig, opts ...grpc.ServerOption) *entrance {
	t.Helper()

	built, err := c.GrpcOptions()
	require.NoError(t, err)

	s := &sample{held: make(chan struct{}, 1), ended: make(chan struct{}), done: make(chan struct{}, 1)}
	g := grpc.NewServer(append(append(built, opts...),
		grpc.UnaryInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
			s.saw(ctx)
			return h(ctx, req)
		}),
		grpc.StreamInterceptor(func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, h grpc.StreamHandler) error {
			s.saw(ss.Context())
			return h(srv, ss)
		}),
	)...)
	g.RegisterService(s.desc(), s)

	c.Http.AllowWeb = true
	m, err := web.New(c, g)
	require.NoError(t, err)

	e := &entrance{sample: s}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		e.remote = r.RemoteAddr
		e.mu.Unlock()

		m.ServeHTTP(w, r)
	}))
	start(srv)
	t.Cleanup(srv.Close)

	e.url, e.client = srv.URL, srv.Client()

	return e
}

// post is one request to a method of the sample, as `ct`.
func (e *entrance) post(t *testing.T, ctx context.Context, method, ct string, body []byte, header ...string) *http.Response {
	t.Helper()

	return e.send(t, ctx, method, ct, bytes.NewReader(body), int64(len(body)), header...)
}

// send is [entrance.post] with a body of `size` bytes read from `body`, which
// the request does not hold.
func (e *entrance) send(t *testing.T, ctx context.Context, method, ct string, body io.Reader, size int64, header ...string) *http.Response {
	t.Helper()

	r, err := http.NewRequestWithContext(ctx, http.MethodPost, e.url+"/payday.webtest.Samples/"+method, body)
	require.NoError(t, err)
	r.ContentLength = size
	r.Header.Set("Content-Type", ct)
	if strings.HasPrefix(ct, "application/json") || ct == "application/proto" {
		r.Header.Set("Connect-Protocol-Version", "1")
	}
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Add(header[i], header[i+1])
	}

	res, err := e.client.Do(r)
	require.NoError(t, err)
	t.Cleanup(func() { _ = res.Body.Close() })

	return res
}

// framed is a message in the envelope both streaming wires put one in: a byte
// of flags, four of length, then the message.
func framed(flags byte, b []byte) []byte {
	f := make([]byte, 5, 5+len(b))
	f[0] = flags
	binary.BigEndian.PutUint32(f[1:], uint32(len(b)))

	return append(f, b...)
}

func frame(r io.Reader) (byte, []byte, error) {
	var head [5]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return 0, nil, err
	}
	b := make([]byte, binary.BigEndian.Uint32(head[1:]))
	if _, err := io.ReadFull(r, b); err != nil {
		return 0, nil, err
	}

	return head[0], b, nil
}

// TestThePeerIsTheHttpClients: an interceptor of the gRPC server sees the
// address of whoever made the HTTP request, and over TLS the TLS state of that
// connection -- which is what `auth.PlainInProcess` and `auth.MTls` read -- and
// nothing a request says about itself moves either.
func TestThePeerIsTheHttpClients(t *testing.T) {
	for _, secure := range []bool{false, true} {
		e := enter(t, secure)

		res := e.post(t, t.Context(), "Echo", "application/json", []byte(`{}`),
			"X-Forwarded-For", "203.0.113.9",
			"X-Real-Ip", "203.0.113.9",
			"Forwarded", "for=203.0.113.9",
			"Remote-Addr", "203.0.113.9:1",
		)
		require.Equal(t, http.StatusOK, res.StatusCode)

		p, _, _, _ := e.sample.seen()
		require.NotNil(t, p, "no peer at all")
		require.Equal(t, "tcp", p.Addr.Network())
		require.Equal(t, e.from(), p.Addr.String())
		require.NotContains(t, p.Addr.String(), "203.0.113.9")

		if !secure {
			require.Nil(t, p.AuthInfo)
			continue
		}

		info, ok := p.AuthInfo.(credentials.TLSInfo)
		require.True(t, ok, "%T", p.AuthInfo)
		require.True(t, info.State.HandshakeComplete)
		require.GreaterOrEqual(t, info.State.Version, uint16(tls.VersionTLS12))
	}
}

// TestTheDeadlineIsTheCallers: the time a client gives a call is the time the
// handler has, over Connect and over gRPC-Web, and a call that gives none has
// none.
func TestTheDeadlineIsTheCallers(t *testing.T) {
	e := enter(t, false)

	within := func(t *testing.T, d time.Duration) {
		t.Helper()

		_, deadline, timed, _ := e.sample.seen()
		require.True(t, timed, "the handler has no deadline")
		left := time.Until(deadline)
		require.LessOrEqual(t, left, d)
		require.Greater(t, left, d-10*time.Second)
	}

	res := e.post(t, t.Context(), "Echo", "application/json", []byte(`{}`), "Connect-Timeout-Ms", "30000")
	require.Equal(t, http.StatusOK, res.StatusCode)
	within(t, 30*time.Second)

	msg, err := proto.Marshal(sampleOf(t, `{}`))
	require.NoError(t, err)
	res = e.post(t, t.Context(), "Echo", "application/grpc-web+proto", framed(0, msg), "Grpc-Timeout", "45S")
	require.Equal(t, http.StatusOK, res.StatusCode)
	_, _ = io.Copy(io.Discard, res.Body)
	within(t, 45*time.Second)

	res = e.post(t, t.Context(), "Echo", "application/json", []byte(`{}`))
	require.Equal(t, http.StatusOK, res.StatusCode)
	_, _, timed, _ := e.sample.seen()
	require.False(t, timed, "a deadline nobody gave")
}

// TestTheJsonIsWhatItWas: what a page reads, byte for byte. It is protojson
// with every field written, the ones at their default included -- `"zero": 0`
// and not nothing, which a page reads as `undefined` -- 64-bit integers as
// strings, bytes in base64, enums by name and timestamps in RFC 3339; and a
// field the request has that the message does not is dropped rather than
// refused or passed on.
func TestTheJsonIsWhatItWas(t *testing.T) {
	e := enter(t, false)

	for _, tc := range []struct {
		name string
		req  string
		want string
	}{
		{
			"everything set",
			`{"text":"a","count":"9007199254740993","blob":"AAEC/w==","kind":"KIND_ONE","at":"2026-12-09T01:02:03.000000004Z","inner":{"name":"n"},"nope":1}`,
			`{"text":"a","count":"9007199254740993","blob":"AAEC/w==","kind":"KIND_ONE","at":"2026-12-09T01:02:03.000000004Z","inner":{"name":"n"},"zero":0,"empty":"","list":[],"spare":null}`,
		},
		{
			"nothing set",
			`{}`,
			`{"text":"","count":"0","blob":"","kind":"KIND_UNSPECIFIED","at":null,"inner":null,"zero":0,"empty":"","list":[],"spare":null}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)

			res := e.post(t, t.Context(), "Echo", "application/json", []byte(tc.req))
			body, err := io.ReadAll(res.Body)
			x.NoError(err)
			x.Equal(http.StatusOK, res.StatusCode, "%s", body)
			x.Equal("application/json", res.Header.Get("Content-Type"))

			x.JSONEq(tc.want, string(body))

			// And the bytes are protojson's own, spacing and order included:
			// what the entrance wrote before, in this binary.
			want, err := protojson.MarshalOptions{EmitUnpopulated: true}.Marshal(sampleOf(t, tc.want))
			x.NoError(err)
			x.Equal(string(want), string(body))

			_, _, _, unknown := e.sample.seen()
			x.Zero(unknown, "a field the message does not have reached the server")
		})
	}
}

// TestWhatTheHandlerSetsIsTheResponses: headers and trailers a handler sets
// with `grpc.SetHeader` and `grpc.SetTrailer` reach the HTTP response, each
// where its wire puts it -- the session cookie `auth/authsession` sets is the
// header, and a header set on a call that ends in an error is in
// TestACookieTheServerHasForgottenIsNobodyAtTheDoor.
func TestWhatTheHandlerSetsIsTheResponses(t *testing.T) {
	e := enter(t, false)

	t.Run("connect unary", func(t *testing.T) {
		x := require.New(t)

		res := e.post(t, t.Context(), "Echo", "application/json", []byte(`{}`))
		x.Equal(http.StatusOK, res.StatusCode)
		x.Equal("h", res.Header.Get("X-Head"))
		x.Equal("t", res.Header.Get("Trailer-X-Tail"))
	})

	t.Run("connect stream", func(t *testing.T) {
		x := require.New(t)

		res := e.post(t, t.Context(), "Count", "application/connect+json", framed(0, []byte(`{"text":"two"}`)))
		x.Equal(http.StatusOK, res.StatusCode)
		x.Equal("h", res.Header.Get("X-Head"))

		r := bufio.NewReader(res.Body)
		for n := 0; ; n++ {
			flags, b, err := frame(r)
			x.NoError(err)
			if flags&0b10 == 0 {
				continue
			}

			x.Equal(2, n, "not every message came")

			var end struct {
				Error    json.RawMessage     `json:"error"`
				Metadata map[string][]string `json:"metadata"`
			}
			x.NoError(json.Unmarshal(b, &end), "%s", b)
			x.Nil(end.Error)

			// By any case: metadata names are not cased, and a key here is
			// lower case from one release and canonical from the next.
			var tail []string
			for k, v := range end.Metadata {
				if strings.EqualFold(k, "x-tail") {
					tail = append(tail, v...)
				}
			}
			x.Equal([]string{"t"}, tail, "%s", b)

			break
		}
	})

	t.Run("grpc-web", func(t *testing.T) {
		x := require.New(t)

		msg, err := proto.Marshal(sampleOf(t, `{}`))
		x.NoError(err)
		res := e.post(t, t.Context(), "Echo", "application/grpc-web+proto", framed(0, msg))
		x.Equal(http.StatusOK, res.StatusCode)
		x.Equal("h", res.Header.Get("X-Head"))

		r := bufio.NewReader(res.Body)
		for {
			flags, b, err := frame(r)
			x.NoError(err)
			if flags&0x80 == 0 {
				continue
			}

			x.Contains(strings.ToLower(string(b)), "grpc-status: 0")
			x.Contains(strings.ToLower(string(b)), "x-tail: t")

			break
		}
	})
}

// hops is how many goroutines are in the in-process hop to the gRPC server, or
// in the forward that calls through it, or in the gRPC server serving one, or
// in the test's handler.
func hops() int {
	b := make([]byte, 1<<20)
	for {
		n := runtime.Stack(b, true)
		if n < len(b) {
			b = b[:n]
			break
		}
		b = make([]byte, 2*len(b))
	}

	n := 0
	for g := range strings.SplitSeq(string(b), "\n\n") {
		if strings.Contains(g, "payday/web.hop.Do") ||
			strings.Contains(g, "connectrpc.com/vanguard.forward") ||
			strings.Contains(g, "serverHandlerTransport") ||
			strings.Contains(g, "payday/web_test.(*sample)") {
			n++
		}
	}

	return n
}

// TestAStreamIsNotHeldBack: a message a server stream sends is with the client
// when it is sent, not when the stream ends -- over Connect and over gRPC-Web,
// the two a page speaks -- and a client that goes away ends the stream at the
// server, which is what a `Watch` a page closed has to do, and leaves nothing
// of the hop behind.
func TestAStreamIsNotHeldBack(t *testing.T) {
	msg, err := proto.Marshal(sampleOf(t, `{"text":"hold"}`))
	require.NoError(t, err)

	for _, tc := range []struct {
		name string
		ct   string
		body []byte
	}{
		{"connect", "application/connect+json", framed(0, []byte(`{"text":"hold"}`))},
		{"grpc-web", "application/grpc-web+proto", framed(0, msg)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)
			e := enter(t, false)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			res := e.post(t, ctx, "Count", tc.ct, tc.body)
			x.Equal(http.StatusOK, res.StatusCode)

			// Read aside, so that a message held back until the stream ends
			// -- which here is never -- fails this rather than hangs it.
			first := make(chan []byte, 1)
			go func() {
				flags, b, err := frame(res.Body)
				if err != nil || flags != 0 {
					b = nil
				}
				first <- b
			}()
			select {
			case b := <-first:
				x.Contains(string(b), "hold")
			case <-time.After(5 * time.Second):
				x.FailNow("the first message did not come while the stream was open")
			}

			select {
			case <-e.sample.held:
			case <-time.After(5 * time.Second):
				x.Fail("the handler never sent")
			}
			select {
			case <-e.sample.ended:
				x.Fail("the message came only when the stream ended")
			default:
			}

			// So that the count below is a count of something: the hop is
			// what this looks for, and it is running now.
			x.Positive(hops(), "the stacks no longer say what the hop is called")

			cancel()
			select {
			case <-e.sample.ended:
			case <-time.After(5 * time.Second):
				x.Fail("the server's stream outlived its client")
			}

			x.Eventually(func() bool { return hops() == 0 }, 5*time.Second, 10*time.Millisecond,
				"a goroutine of the hop outlived its call")
		})
	}
}

// TestNothingOfTheHopOutlivesItsCall: a unary call and a stream that ends leave
// no goroutine behind, any more than the cancelled stream above does.
func TestNothingOfTheHopOutlivesItsCall(t *testing.T) {
	x := require.New(t)
	e := enter(t, false)

	for range 20 {
		res := e.post(t, t.Context(), "Echo", "application/json", []byte(`{}`))
		x.Equal(http.StatusOK, res.StatusCode)
		_, _ = io.Copy(io.Discard, res.Body)

		res = e.post(t, t.Context(), "Count", "application/connect+json", framed(0, []byte(`{"text":"two"}`)))
		x.Equal(http.StatusOK, res.StatusCode)
		_, _ = io.Copy(io.Discard, res.Body)
	}

	x.Eventually(func() bool { return hops() == 0 }, 5*time.Second, 10*time.Millisecond,
		"a goroutine of the hop outlived its call")
}

// TestWhatCannotBeReadIsSaidAsBefore: a body that is not the request is
// refused in payday's sentence, as a JSON body always was and a protobuf one
// was by the server's codec -- and every time, though the refusal races the
// cancellation of the call it was being forwarded to.
func TestWhatCannotBeReadIsSaidAsBefore(t *testing.T) {
	e := enter(t, false)

	for _, tc := range []struct {
		ct   string
		body string
		says string
	}{
		{"application/json", `nope`, "the body is not JSON of payday.webtest.Sample: proto:"},
		{"application/json", `{"count":"x"}`, "the body is not JSON of payday.webtest.Sample: proto:"},
		{"application/proto", "\xff\xff\xff", "the body is not a protobuf of payday.webtest.Sample: proto:"},
	} {
		for range 50 {
			res := e.post(t, t.Context(), "Echo", tc.ct, []byte(tc.body))
			body, err := io.ReadAll(res.Body)
			require.NoError(t, err)
			require.Equal(t, http.StatusBadRequest, res.StatusCode, "%s", body)

			var got struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			}
			require.NoError(t, json.Unmarshal(body, &got), "%s", body)
			require.Equal(t, "invalid_argument", got.Code)
			require.True(t, strings.HasPrefix(got.Message, tc.says), "%s", got.Message)
		}
	}
}

// TestARefusalBeforeAnyWriteIsTheServers: a call the gRPC server refuses
// before it writes anything -- an interceptor's refusal, a message larger than
// it takes -- is answered with the server's code and words, over gRPC-Web and
// Connect, with many calls at once.
//
// Such an answer is trailers only, so the call can be over before the hop
// waits for it, and the hop once took that end, now and then, for a caller
// that had gone away: `canceled`. Many calls at once because that is what
// gives the end its head start, and even so this caught it in about one run in
// four; the hop's own test (TestACallThatHasEndedIsAnswered) is what holds it
// every time.
func TestARefusalBeforeAnyWriteIsTheServers(t *testing.T) {
	refuse := grpc.ChainUnaryInterceptor(func(context.Context, any, *grpc.UnaryServerInfo, grpc.UnaryHandler) (any, error) {
		return nil, status.Error(codes.PermissionDenied, "not this one")
	})

	for _, tc := range []struct {
		name string
		e    *entrance
		msg  []byte

		code, message string
	}{
		{"by an interceptor", enter2(t, config.ServerConfig{}, refuse), ofSize(t, 16), "permission_denied", "not this one"},
		{"as too large", enter2(t, config.ServerConfig{}, grpc.MaxRecvMsgSize(1024)), ofSize(t, 2048), "resource_exhausted", sentence(1024)},
	} {
		for _, p := range []struct {
			ct   string
			body []byte
		}{
			{"application/grpc-web+proto", framed(0, tc.msg)},
			{"application/proto", tc.msg},
		} {
			t.Run(tc.name+"/"+p.ct, func(t *testing.T) {
				// Read whole on the goroutine that asked, and looked at here,
				// where a failure may stop the test.
				answers := make(chan *http.Response, 32*25)
				failures := make(chan error, 32*25)

				var wg sync.WaitGroup
				for range 32 {
					wg.Go(func() {
						for range 25 {
							r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, tc.e.url+"/payday.webtest.Samples/Echo", bytes.NewReader(p.body))
							if err != nil {
								failures <- err
								continue
							}
							r.Header.Set("Content-Type", p.ct)
							if p.ct == "application/proto" {
								r.Header.Set("Connect-Protocol-Version", "1")
							}

							res, err := tc.e.client.Do(r)
							if err != nil {
								failures <- err
								continue
							}

							b, err := io.ReadAll(res.Body)
							_ = res.Body.Close()
							if err != nil {
								failures <- err
								continue
							}
							res.Body = io.NopCloser(bytes.NewReader(b))
							answers <- res
						}
					})
				}
				wg.Wait()
				close(answers)
				close(failures)

				for err := range failures {
					require.NoError(t, err)
				}
				for res := range answers {
					got := refusalOf(t, p.ct, res)
					require.Equal(t, tc.code, got.code, "%+v", got)
					require.Equal(t, tc.message, got.message)
				}
			})
		}
	}
}

// TestAnAnswerIsAsItWasAsked: nothing is compressed on the way out, whatever
// the client accepts, and a compressed request is refused rather than read --
// as the entrance always answered.
func TestAnAnswerIsAsItWasAsked(t *testing.T) {
	x := require.New(t)
	e := enter(t, false)
	e.client.Transport.(*http.Transport).DisableCompression = true

	res := e.post(t, t.Context(), "Echo", "application/json", []byte(`{"text":"a"}`), "Accept-Encoding", "gzip")
	x.Equal(http.StatusOK, res.StatusCode)
	x.Empty(res.Header.Get("Content-Encoding"))

	res = e.post(t, t.Context(), "Count", "application/connect+json", framed(0, []byte(`{"text":"two"}`)), "Connect-Accept-Encoding", "gzip")
	x.Equal(http.StatusOK, res.StatusCode)
	x.Empty(res.Header.Get("Connect-Content-Encoding"))
	flags, b, err := frame(res.Body)
	x.NoError(err)
	x.Zero(flags, "a compressed message")
	x.Contains(string(b), `"text"`)

	res = e.post(t, t.Context(), "Echo", "application/json", []byte("\x1f\x8b"), "Content-Encoding", "gzip")
	x.NotEqual(http.StatusOK, res.StatusCode)
}

func (s *sample) calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.called
}

func (s *sample) addressed() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.authority
}

// TestTheAuthorityIsTheHostThePageAddressed: the `:authority` a handler reads
// off a call that came through the entrance is the host the page's request
// named, over HTTP/1.1 and HTTP/2, Connect and gRPC-Web -- the page's own
// request was what reached the server before -- and not the name the hop's
// client is pointed at.
func TestTheAuthorityIsTheHostThePageAddressed(t *testing.T) {
	msg, err := proto.Marshal(sampleOf(t, `{}`))
	require.NoError(t, err)

	for _, tc := range []struct {
		name  string
		enter func(*testing.T) *entrance
	}{
		{"http/1.1", func(t *testing.T) *entrance { return enter(t, false) }},
		{"http/2", func(t *testing.T) *entrance { return enter2(t, config.ServerConfig{}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := tc.enter(t)

			for _, call := range []struct {
				ct   string
				body []byte
			}{
				{"application/json", []byte(`{}`)},
				{"application/grpc-web+proto", framed(0, msg)},
			} {
				x := require.New(t)

				r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, e.url+"/payday.webtest.Samples/Echo", bytes.NewReader(call.body))
				x.NoError(err)
				r.Host = "page.example:8443"
				r.Header.Set("Content-Type", call.ct)
				r.Header.Set("Connect-Protocol-Version", "1")

				res, err := e.client.Do(r)
				x.NoError(err)
				_, _ = io.Copy(io.Discard, res.Body)
				_ = res.Body.Close()
				x.Equal(http.StatusOK, res.StatusCode)

				x.Equal([]string{"page.example:8443"}, e.sample.addressed(), "%s", call.ct)
			}
		})
	}
}

// TestAServerThatEndsFirstEndsTheCall: a client stream or a bidirectional one
// that the server ends after the first message, while the page still has more
// to send, ends with the server's status -- and leaves nothing of the hop or
// the forward waiting to send what nobody will read.
func TestAServerThatEndsFirstEndsTheCall(t *testing.T) {
	for _, method := range []string{"Gather", "Talk"} {
		t.Run(method, func(t *testing.T) {
			x := require.New(t)
			e := enter2(t, config.ServerConfig{})

			pr, pw := io.Pipe()
			t.Cleanup(func() { _ = pr.Close() })

			// More after the server has ended than any buffer on the way holds,
			// so that the forward is sending into the hop when the call ends.
			go func() {
				defer pw.Close()

				if _, err := pw.Write(framed(0, []byte(`{"text":"first"}`))); err != nil {
					return
				}
				select {
				case <-e.sample.done:
				case <-time.After(5 * time.Second):
					return
				}

				more := framed(0, []byte(`{"text":"`+strings.Repeat("a", 16<<10)+`"}`))
				for range 256 {
					if _, err := pw.Write(more); err != nil {
						return
					}
				}
			}()

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()

			r, err := http.NewRequestWithContext(ctx, http.MethodPost, e.url+"/payday.webtest.Samples/"+method, pr)
			x.NoError(err)
			r.Header.Set("Content-Type", "application/connect+json")

			res, err := e.client.Do(r)
			x.NoError(err, "the call did not end")
			defer res.Body.Close()
			x.Equal(http.StatusOK, res.StatusCode)
			x.Equal(2, res.ProtoMajor)

			br := bufio.NewReader(res.Body)
			for {
				flags, b, err := frame(br)
				x.NoError(err, "the call did not end")
				if flags&0b10 == 0 {
					continue
				}

				var end struct {
					Error struct {
						Code    string `json:"code"`
						Message string `json:"message"`
					} `json:"error"`
				}
				x.NoError(json.Unmarshal(b, &end), "%s", b)
				x.Equal("failed_precondition", end.Error.Code, "%s", b)
				x.Equal("enough", end.Error.Message)

				break
			}

			x.Eventually(func() bool { return hops() == 0 }, 5*time.Second, 10*time.Millisecond,
				"a goroutine of the hop or the forward outlived its call")
		})
	}
}

// TestAPageThatLeavesEarlyLeavesTheForwardNothingToRace: pages that go away at
// once, or a moment into the call, in every wire the entrance speaks -- and
// the forward's `Close` never meets its `Send`, nothing of a call is left
// behind, and the server answers the next one (payday#497).
//
// **It is the race detector that fails this**, which is why CI runs it once
// more under `-race`: the two calls meeting is a read and a write of one map,
// which with no detector is nothing at all on most runs and the process gone
// on the rest. Without the detector it still holds the other two.
//
// A page leaves between at once and two milliseconds in because that is where
// the two meet: the forward closes the stream when the answer ends, and a page
// that has gone is an answer that ended before the request was sent. Three in
// four leave, and the fourth is read to its end, so that the calls that go
// well are among the ones that do not.
func TestAPageThatLeavesEarlyLeavesTheForwardNothingToRace(t *testing.T) {
	x := require.New(t)
	e := enter(t, false)

	msg, err := proto.Marshal(sampleOf(t, `{"text":"two"}`))
	x.NoError(err)

	shapes := []struct {
		method, ct string
		body       []byte
	}{
		{"Echo", "application/json", []byte(`{"text":"two"}`)},
		{"Echo", "application/proto", msg},
		{"Count", "application/connect+json", framed(0, []byte(`{"text":"two"}`))},
		{"Count", "application/grpc-web+proto", framed(0, msg)},
		{"Echo", "application/grpc-web+proto", framed(0, msg)},
	}

	// Two thousand, because the two meet only now and then: with nothing
	// between them, four hundred such calls met in half the runs under the
	// detector, and this many in nearly all.
	var wg sync.WaitGroup
	limit := make(chan struct{}, 32)
	for i := range 2000 {
		limit <- struct{}{}
		wg.Go(func() {
			defer func() { <-limit }()

			sh := shapes[i%len(shapes)]
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			r, err := http.NewRequestWithContext(ctx, http.MethodPost, e.url+"/payday.webtest.Samples/"+sh.method, bytes.NewReader(sh.body))
			if err != nil {
				return
			}
			r.Header.Set("Content-Type", sh.ct)
			if strings.HasPrefix(sh.ct, "application/json") || sh.ct == "application/proto" {
				r.Header.Set("Connect-Protocol-Version", "1")
			}
			if i%4 != 0 {
				go func() {
					time.Sleep(time.Duration(rand.IntN(2000)) * time.Microsecond)
					cancel()
				}()
			}

			res, err := e.client.Do(r)
			if err != nil {
				return
			}
			_, _ = io.Copy(io.Discard, res.Body)
			_ = res.Body.Close()
		})
	}
	wg.Wait()

	x.Eventually(func() bool { return hops() == 0 }, 5*time.Second, 10*time.Millisecond,
		"a goroutine of the hop or the forward outlived a page that left")

	res := e.post(t, t.Context(), "Echo", "application/json", []byte(`{"text":"two"}`))
	x.Equal(http.StatusOK, res.StatusCode)
	b, err := io.ReadAll(res.Body)
	x.NoError(err)

	var got struct {
		Text string `json:"text"`
	}
	x.NoError(json.Unmarshal(b, &got), "%s", b)
	x.Equal("two", got.Text)
}
