package config_test

import (
	"context"
	"net"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/config"
)

// heard is a server on loopback, and what the last call to it said of who is
// calling.
type heard struct {
	addr  string
	calls int
	auth  []string
}

func hears(t *testing.T, opts ...grpc.ServerOption) *heard {
	t.Helper()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	h := &heard{addr: l.Addr().String()}
	g := grpc.NewServer(append(opts, grpc.UnknownServiceHandler(func(_ any, s grpc.ServerStream) error {
		md, _ := metadata.FromIncomingContext(s.Context())
		h.calls++
		h.auth = md.Get(auth.Header)
		if err := s.RecvMsg(&emptypb.Empty{}); err != nil {
			return err
		}

		return s.SendMsg(&emptypb.Empty{})
	}))...)
	go func() { _ = g.Serve(l) }()
	t.Cleanup(g.Stop)

	return h
}

func calls(ctx context.Context, c *grpc.ClientConn) error {
	return c.Invoke(ctx, "/app.ThingService/Get", &emptypb.Empty{}, &emptypb.Empty{})
}

func connected(t *testing.T, c config.ClientConfig, opts ...grpc.DialOption) *grpc.ClientConn {
	t.Helper()

	conn, err := c.Dial(opts...)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	return conn
}

// login is a kept login as `authoidc.Terminal.Credentials` is one: a bearer
// token for a connection with transport security.
type login struct{}

func (login) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	return map[string]string{auth.Header: "Bearer kept"}, nil
}

func (login) RequireTransportSecurity() bool { return true }

var _ credentials.PerRPCCredentials = login{}

func TestAClientSaysWhoItIsOnThisMachine(t *testing.T) {
	h := hears(t)
	_, port, err := net.SplitHostPort(h.addr)
	require.NoError(t, err)

	for _, c := range []struct {
		name string
		addr string
		auth config.ClientAuthConfig
		opts []grpc.DialOption
		want []string
	}{
		{name: "nobody", addr: h.addr},
		{name: "a token", addr: ":" + port, auth: config.ClientAuthConfig{Credential: literal(t, "t0ken")}, want: []string{"Bearer t0ken"}},
		{name: "a name", addr: "http://" + h.addr, auth: config.ClientAuthConfig{Scheme: "plain", Credential: literal(t, "@acme/admin")}, want: []string{"Plain @acme/admin"}},
		{name: "a login", addr: "http://localhost:" + port, opts: []grpc.DialOption{grpc.WithPerRPCCredentials(login{})}, want: []string{"Bearer kept"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := require.New(t)

			conn := connected(t, config.ClientConfig{Addr: c.addr, Auth: c.auth}, c.opts...)
			x.NoError(calls(t.Context(), conn))
			x.Equal(c.want, h.auth)
		})
	}
}

// elsewhere is a connection that says it ends at another machine: what a
// `localhost` that resolves to one comes to.
type elsewhere struct{ net.Conn }

func (elsewhere) RemoteAddr() net.Addr { return &net.TCPAddr{IP: net.IPv4(10, 0, 0, 1), Port: 50051} }

func TestThisMachineIsWhereTheConnectionEnds(t *testing.T) {
	x := require.New(t)
	h := hears(t)

	conn := connected(t, config.ClientConfig{Addr: "localhost:50051", Auth: config.ClientAuthConfig{Credential: literal(t, "t0ken")}},
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			c, err := (&net.Dialer{}).DialContext(ctx, "tcp", h.addr)
			return elsewhere{c}, err
		}))
	x.ErrorContains(calls(t.Context(), conn), "answered from 10.0.0.1:50051, which is not")
	x.Zero(h.calls)
}

func TestAClientVerifiesTheServer(t *testing.T) {
	x := require.New(t)

	cert, key := keypair(t)
	creds, err := config.TlsConfig{Cert: fileRef(t, cert), Key: fileRef(t, key)}.Credentials()
	x.NoError(err)
	h := hears(t, grpc.Creds(creds))

	who := config.ClientAuthConfig{Credential: literal(t, "t0ken")}
	conn := connected(t, config.ClientConfig{Addr: "https://" + h.addr, Auth: who,
		Tls: config.DialConfig{Ca: fileRef(t, cert), ServerName: "test"}})
	x.NoError(calls(t.Context(), conn))
	x.Equal([]string{"Bearer t0ken"}, h.auth)

	// A server the system's roots do not vouch for is sent nothing.
	conn = connected(t, config.ClientConfig{Addr: "https://" + h.addr, Auth: who})
	x.ErrorContains(calls(t.Context(), conn), "certificate")
	x.Equal(1, h.calls)

	_, err = config.ClientConfig{Addr: "https://" + h.addr, Tls: config.DialConfig{Ca: literal(t, "junk")}}.Dial()
	x.EqualError(err, "client.tls.ca: no certificate in it")
}

// TestNoCredentialGoesInPlaintextToAnotherMachine, whichever way it was given.
func TestNoCredentialGoesInPlaintextToAnotherMachine(t *testing.T) {
	x := require.New(t)
	h := hears(t)

	c := config.ClientConfig{Addr: "10.0.0.1:50051", Insecure: true}
	there := grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", h.addr)
	})

	conn := connected(t, c, there)
	x.NoError(calls(t.Context(), conn))
	x.Equal(1, h.calls)

	const says = "not sent in plaintext to another machine"
	x.ErrorContains(calls(auth.BearerProvider("t0ken").Provide(t.Context()), conn), says)
	x.ErrorContains(calls(metadata.AppendToOutgoingContext(t.Context(), "cookie", "session=1"), conn), says)
	_, err := conn.NewStream(auth.BearerProvider("t0ken").Provide(t.Context()), &grpc.StreamDesc{ServerStreams: true}, "/app.ThingService/Watch")
	x.ErrorContains(err, says)

	conn = connected(t, c, append(auth.Inject(auth.PlainProvider("@acme/admin")), there)...)
	x.ErrorContains(calls(t.Context(), conn), says)

	_, err = c.Dial(there, grpc.WithPerRPCCredentials(login{}))
	x.ErrorContains(err, "transport level security")

	c.Auth.Credential = literal(t, "t0ken")
	_, err = c.Dial(there)
	x.ErrorContains(err, says)
	x.Equal(1, h.calls)
}

func TestAClientCredentialThatSaysNothingIsRefused(t *testing.T) {
	for _, c := range []struct {
		auth config.ClientAuthConfig
		says string
	}{
		{config.ClientAuthConfig{Scheme: "plain"}, `client.auth.scheme: "plain" has no client.auth.credential beside it; write both, or neither`},
		{config.ClientAuthConfig{Scheme: "basic", Credential: literal(t, "x")}, `client.auth.scheme: "basic" is neither bearer nor plain`},
		{config.ClientAuthConfig{Credential: fileRef(t, "/nowhere/token")}, "client.auth.credential: "},
	} {
		_, err := config.ClientConfig{Addr: ":50051", Auth: c.auth}.Dial()
		require.ErrorContains(t, err, c.says)
	}
}
