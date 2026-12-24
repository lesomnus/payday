package config

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/lesomnus/xli/cfg/ref"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"

	"github.com/lesomnus/payday/auth"
)

// ClientConfig is how a person's terminal reaches this app's server:
//
//	client:
//	  addr: https://widget.example.com
//	  auth:
//	    credential: ${file:/home/me/.config/widget/token}
//
// It is one address and one credential. Whether a command goes to a server at
// all or to one in this process (`grpcx.Pipe`), and a login that is kept and
// renewed, are the app's.
//
// # TLS, unless the address is this machine
//
// The opposite default of [DialConfig], which is for one service reaching
// another. A terminal is wherever the person is, and what it sends is that
// person's credential. So an address that is not this machine's is dialled
// with TLS, plaintext to it is written down as Insecure, and no credential is
// sent that way whatever is written down.
//
// Nothing here is checked as the configuration is loaded: a server reads the
// same file, and a mistake in how a terminal reaches it is no reason for it
// not to start. [ClientConfig.Dial] refuses it.
type ClientConfig struct {
	// Addr is the server, as one of:
	//
	//	https://host[:port]  TLS; port 443 when it names none
	//	http://host[:port]   plaintext; port 80 when it names none
	//	host:port            TLS, or plaintext where host is this machine
	//	:port                localhost:port
	//
	// This machine is `localhost` or a loopback address, and no other name: one
	// that resolves to a loopback address today is still somebody's to change.
	// There is no default. An app that takes an empty one for something else,
	// its own server's address or a server in this process, asks before it
	// dials.
	Addr string `yaml:"addr"`

	// Insecure is plaintext to an address that is not this machine, for a
	// network that is trusted whole. No credential is sent over it.
	Insecure bool `yaml:"insecure"`

	// Tls is what the server is verified against and what this client presents.
	// It needs no `enabled` but to use TLS with this machine.
	Tls DialConfig `yaml:"tls"`

	// Auth is who a command says it is.
	Auth ClientAuthConfig `yaml:"auth"`
}

// ClientAuthConfig is the credential a command presents. Empty is none, which
// is right for a client certificate and for an app that hands
// [ClientConfig.Dial] a login of its own.
type ClientAuthConfig struct {
	// Scheme is `bearer`, a token for [auth.Bearer] or a handler like it, or
	// `plain`, a name for [auth.Plain]. A credential with no scheme is `bearer`.
	Scheme string `yaml:"scheme"`

	// Credential is what goes after the scheme: the token, or the name as
	// `@tenant/holder`. `<app> config` redacts it.
	Credential ref.String `yaml:"credential"`
}

// Dial is a connection to the server the block names, with the credential it
// names on every call. The caller closes it.
//
// Nothing is reached until the first call. What the block cannot mean is
// refused here, by the key to change.
//
// opts are the caller's own, and a login the app keeps is one of them:
//
//	conn, err := c.Client.Dial(grpc.WithPerRPCCredentials(terminal.Credentials()))
//
// Give it that or `client.auth`, and not both: a call would carry two
// credentials.
//
// # A login on this machine
//
// `authoidc.Terminal` sends its token over transport security only, and gRPC
// holds plaintext to have none. Plaintext to this machine is passed as secure
// here, once the connection made is seen to end at a loopback address, so
// `http://localhost:50051` takes a login with nothing else written.
//
// # Plaintext to another machine
//
// Under `insecure: true` a call that carries an `authorization` or a `cookie`
// is refused, whoever put it there, as is `client.auth`. gRPC refuses
// credentials that ask for transport security; ones that say they need none
// are believed.
func (c ClientConfig) Dial(opts ...grpc.DialOption) (*grpc.ClientConn, error) {
	at, err := c.target()
	if err != nil {
		return nil, err
	}
	who, err := c.Auth.provider()
	if err != nil {
		return nil, err
	}

	var (
		creds credentials.TransportCredentials
		last  []grpc.DialOption
	)
	switch {
	case at.plain && at.local:
		creds = loopbackCredentials{insecure.NewCredentials()}

	case at.plain:
		if who != nil {
			return nil, fmt.Errorf("client.auth: a credential is not sent in plaintext to another machine, and client.insecure "+
				"makes %q that; use TLS, or leave the credential out", c.Addr)
		}
		// Which says, once, that what is sent can be read on the way.
		if creds, err = c.Tls.Credentials(); err != nil {
			return nil, fmt.Errorf("client.%w", err)
		}
		last = uncredentialed()

	default:
		v := c.Tls
		v.Enabled = true
		if creds, err = v.Credentials(); err != nil {
			return nil, fmt.Errorf("client.%w", err)
		}
	}

	all := []grpc.DialOption{grpc.WithTransportCredentials(creds)}
	if who != nil {
		all = append(all, auth.Inject(who)...)
	}
	all = append(all, opts...)
	// Innermost, so that it sees what the caller's own interceptors added.
	all = append(all, last...)

	conn, err := grpc.NewClient("dns:///"+at.addr, all...)
	if err != nil {
		return nil, fmt.Errorf("client.addr: %q: %w", c.Addr, err)
	}

	return conn, nil
}

// clientTarget is what an address comes to.
type clientTarget struct {
	addr  string // host:port
	local bool   // this machine
	plain bool   // without TLS
}

func (c ClientConfig) target() (clientTarget, error) {
	if c.Addr == "" {
		return clientTarget{}, errors.New("client.addr: no server is named; write one as https://host, http://host, host:port or :port")
	}
	no := fmt.Errorf("client.addr: %q is no address of a server; write it as https://host, http://host, host:port or :port", c.Addr)

	scheme, rest, ok := strings.Cut(c.Addr, "://")
	if !ok {
		scheme, rest = "", c.Addr
	}
	scheme = strings.ToLower(scheme)
	standard := ""
	switch {
	case !ok:
	case scheme == "https":
		standard = "443"
	case scheme == "http":
		standard = "80"
	default:
		return clientTarget{}, no
	}
	if ok {
		rest = strings.TrimSuffix(rest, "/")
	}

	host, port, err := net.SplitHostPort(rest)
	if err != nil && ok {
		host, port, err = net.SplitHostPort(rest + ":" + standard)
	}
	if err != nil {
		return clientTarget{}, no
	}
	if host == "" && !ok {
		host = "localhost"
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 || host == "" || strings.ContainsAny(host, "/?#@ ") {
		return clientTarget{}, no
	}

	ip := net.ParseIP(host)
	local := strings.EqualFold(host, "localhost") || ip != nil && ip.IsLoopback()
	// A name to verify is TLS asked for, though [DialConfig] alone would not
	// turn it on for one.
	secure := c.Tls.Active() || c.Tls.ServerName != ""

	switch {
	case c.Insecure && (scheme == "https" || secure):
		return clientTarget{}, fmt.Errorf("client.insecure: true is plaintext, and %s asks for TLS; keep one of them", asksTls(scheme))
	case scheme == "http" && secure:
		return clientTarget{}, fmt.Errorf("client.addr: %q is plaintext, and client.tls asks for TLS; write https://, or leave client.tls out", c.Addr)
	case scheme == "http" && !local && !c.Insecure:
		return clientTarget{}, fmt.Errorf("client.addr: %q is plaintext to another machine; write https://, or say client.insecure: true", c.Addr)
	}

	return clientTarget{
		addr:  net.JoinHostPort(host, port),
		local: local,
		plain: c.Insecure || scheme == "http" || scheme == "" && local && !secure,
	}, nil
}

func asksTls(scheme string) string {
	if scheme == "https" {
		return "client.addr"
	}

	return "client.tls"
}

// provider says who the caller is, and is nil when nothing is written.
func (c ClientAuthConfig) provider() (auth.Provider, error) {
	if c.Credential.IsZero() {
		if c.Scheme != "" {
			return nil, fmt.Errorf("client.auth.scheme: %q has no client.auth.credential beside it; write both, or neither", c.Scheme)
		}

		return nil, nil
	}

	var of func(string) auth.Provider
	switch c.Scheme {
	case "", "bearer":
		of = auth.BearerProvider
	case "plain":
		of = auth.PlainProvider
	default:
		return nil, fmt.Errorf("client.auth.scheme: %q is neither bearer nor plain", c.Scheme)
	}

	v, err := c.Credential.Value()
	if err != nil {
		return nil, fmt.Errorf("client.auth.credential: %w", err)
	}

	return of(v), nil
}

// loopbackCredentials is plaintext to this machine, and to nowhere else.
//
// What makes it as good as TLS is that nobody is between the two ends, so that
// is what is looked at: where the connection that was made ends, rather than
// the name it was made by. `localhost` is what a resolver says it is.
type loopbackCredentials struct {
	credentials.TransportCredentials
}

func (loopbackCredentials) ClientHandshake(_ context.Context, _ string, conn net.Conn) (net.Conn, credentials.AuthInfo, error) {
	if a, ok := conn.RemoteAddr().(*net.TCPAddr); !ok || !a.IP.IsLoopback() {
		return nil, nil, fmt.Errorf("config: client.addr names this machine and was answered from %s, which is not; "+
			"nothing is sent there in plaintext", conn.RemoteAddr())
	}

	return conn, loopbackInfo{credentials.CommonAuthInfo{SecurityLevel: credentials.PrivacyAndIntegrity}}, nil
}

// Info is not `insecure`, which is the name gRPC refuses a login by.
func (loopbackCredentials) Info() credentials.ProtocolInfo {
	return credentials.ProtocolInfo{SecurityProtocol: "loopback"}
}

func (c loopbackCredentials) Clone() credentials.TransportCredentials {
	return loopbackCredentials{c.TransportCredentials.Clone()}
}

type loopbackInfo struct{ credentials.CommonAuthInfo }

func (loopbackInfo) AuthType() string { return "loopback" }

// uncredentialed refuses a call that carries a credential.
func uncredentialed() []grpc.DialOption {
	check := func(ctx context.Context) error {
		md, _ := metadata.FromOutgoingContext(ctx)
		for _, k := range []string{auth.Header, "cookie"} {
			if len(md.Get(k)) > 0 {
				return fmt.Errorf("client.insecure: this call carries a credential (%s), which is not sent in plaintext to another machine; use TLS", k)
			}
		}

		return nil
	}

	return []grpc.DialOption{
		grpc.WithChainUnaryInterceptor(func(ctx context.Context, method string, req, res any, cc *grpc.ClientConn, invoke grpc.UnaryInvoker, opts ...grpc.CallOption) error {
			if err := check(ctx); err != nil {
				return err
			}

			return invoke(ctx, method, req, res, cc, opts...)
		}),
		grpc.WithChainStreamInterceptor(func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, stream grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
			if err := check(ctx); err != nil {
				return nil, err
			}

			return stream(ctx, desc, cc, method, opts...)
		}),
	}
}
