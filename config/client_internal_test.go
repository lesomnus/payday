package config

import (
	"testing"

	"github.com/lesomnus/xli/cfg/ref"
	"github.com/stretchr/testify/require"
)

// TestWhatAClientAddressComesTo is the grammar of `client.addr`: where each
// spelling goes, and whether TLS is on the way.
func TestWhatAClientAddressComesTo(t *testing.T) {
	var ca ref.String
	require.NoError(t, ca.UnmarshalText([]byte("a bundle")))

	const (
		grammar = "write it as https://host, http://host, host:port or :port"
		away    = "is plaintext to another machine"
	)
	for _, c := range []struct {
		c    ClientConfig
		want clientTarget
		says string
	}{
		{c: ClientConfig{Addr: "https://widget.example.com"}, want: clientTarget{addr: "widget.example.com:443"}},
		{c: ClientConfig{Addr: "https://widget.example.com/"}, want: clientTarget{addr: "widget.example.com:443"}},
		{c: ClientConfig{Addr: "HTTPS://widget.example.com:8443"}, want: clientTarget{addr: "widget.example.com:8443"}},
		{c: ClientConfig{Addr: "https://[2001:db8::1]"}, want: clientTarget{addr: "[2001:db8::1]:443"}},
		{c: ClientConfig{Addr: "https://localhost:50051"}, want: clientTarget{addr: "localhost:50051", local: true}},

		{c: ClientConfig{Addr: "http://localhost:50051"}, want: clientTarget{addr: "localhost:50051", local: true, plain: true}},
		{c: ClientConfig{Addr: "http://127.0.0.1"}, want: clientTarget{addr: "127.0.0.1:80", local: true, plain: true}},
		{c: ClientConfig{Addr: "http://widget.internal:50051"}, says: away},
		{c: ClientConfig{Addr: "http://widget.internal:50051", Insecure: true}, want: clientTarget{addr: "widget.internal:50051", plain: true}},

		// No scheme: TLS, and plaintext where nothing is between.
		{c: ClientConfig{Addr: "widget.example.com:50051"}, want: clientTarget{addr: "widget.example.com:50051"}},
		{c: ClientConfig{Addr: "10.1.2.3:50051"}, want: clientTarget{addr: "10.1.2.3:50051"}},
		{c: ClientConfig{Addr: "0.0.0.0:50051"}, want: clientTarget{addr: "0.0.0.0:50051"}},
		{c: ClientConfig{Addr: "localhost.example.com:50051"}, want: clientTarget{addr: "localhost.example.com:50051"}},
		{c: ClientConfig{Addr: "widget.internal:50051", Insecure: true}, want: clientTarget{addr: "widget.internal:50051", plain: true}},
		{c: ClientConfig{Addr: "localhost:50051"}, want: clientTarget{addr: "localhost:50051", local: true, plain: true}},
		{c: ClientConfig{Addr: "127.0.0.2:50051"}, want: clientTarget{addr: "127.0.0.2:50051", local: true, plain: true}},
		{c: ClientConfig{Addr: "[::1]:50051"}, want: clientTarget{addr: "[::1]:50051", local: true, plain: true}},
		{c: ClientConfig{Addr: ":50051"}, want: clientTarget{addr: "localhost:50051", local: true, plain: true}},
		{c: ClientConfig{Addr: ":50051", Insecure: true}, want: clientTarget{addr: "localhost:50051", local: true, plain: true}},

		// Anything of `tls` is TLS to this machine too.
		{c: ClientConfig{Addr: ":50051", Tls: DialConfig{Enabled: true}}, want: clientTarget{addr: "localhost:50051", local: true}},
		{c: ClientConfig{Addr: ":50051", Tls: DialConfig{Ca: ca}}, want: clientTarget{addr: "localhost:50051", local: true}},
		{c: ClientConfig{Addr: ":50051", Tls: DialConfig{ServerName: "widget"}}, want: clientTarget{addr: "localhost:50051", local: true}},

		// Two that say opposite things.
		{c: ClientConfig{Addr: "https://widget.example.com", Insecure: true}, says: "client.insecure: true is plaintext, and client.addr asks for TLS"},
		{c: ClientConfig{Addr: "widget.example.com:1", Insecure: true, Tls: DialConfig{Ca: ca}}, says: "client.insecure: true is plaintext, and client.tls asks for TLS"},
		{c: ClientConfig{Addr: "http://localhost:1", Tls: DialConfig{Enabled: true}}, says: "is plaintext, and client.tls asks for TLS"},

		{c: ClientConfig{}, says: "client.addr: no server is named"},
		{c: ClientConfig{Addr: "widget.example.com"}, says: grammar},
		{c: ClientConfig{Addr: "2001:db8::1"}, says: grammar},
		{c: ClientConfig{Addr: "widget.example.com:grpc"}, says: grammar},
		{c: ClientConfig{Addr: "widget.example.com:0"}, says: grammar},
		{c: ClientConfig{Addr: "widget.example.com:65536"}, says: grammar},
		{c: ClientConfig{Addr: "https://"}, says: grammar},
		{c: ClientConfig{Addr: "https://:443"}, says: grammar},
		{c: ClientConfig{Addr: "https://widget.example.com:"}, says: grammar},
		{c: ClientConfig{Addr: "https://widget.example.com/api"}, says: grammar},
		{c: ClientConfig{Addr: "https://me@widget.example.com"}, says: grammar},
		{c: ClientConfig{Addr: "https://widget.example.com?x=1"}, says: grammar},
		{c: ClientConfig{Addr: "dns:///widget.example.com:50051"}, says: grammar},
		{c: ClientConfig{Addr: "unix:/run/widget.sock"}, says: grammar},
		{c: ClientConfig{Addr: "unix:///run/widget.sock"}, says: grammar},
	} {
		t.Run(c.c.Addr, func(t *testing.T) {
			x := require.New(t)

			v, err := c.c.target()
			if c.says != "" {
				x.ErrorContains(err, c.says)
				_, err := c.c.Dial()
				x.ErrorContains(err, c.says)
				return
			}
			x.NoError(err)
			x.Equal(c.want, v)
		})
	}
}
