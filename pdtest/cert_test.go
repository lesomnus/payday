package pdtest_test

import (
	"crypto/tls"
	"crypto/x509"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/pdtest"
)

func TestCert(t *testing.T) {
	c := pdtest.Cert(t)

	// What the files hold is what is served, so that a dial below is about them
	// as well as about Pair.
	pair, err := tls.LoadX509KeyPair(c.CertFile, c.KeyFile)
	require.NoError(t, err)
	require.Equal(t, c.Pair.Certificate, pair.Certificate)

	l, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{pair}})
	require.NoError(t, err)
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			_ = conn.(*tls.Conn).Handshake()
			conn.Close()
		}
	}()

	dial := func(name string, pool *x509.CertPool) error {
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 10 * time.Second}, "tcp", l.Addr().String(),
			&tls.Config{ServerName: name, RootCAs: pool})
		if err == nil {
			conn.Close()
		}

		return err
	}

	for _, name := range []string{"127.0.0.1", "::1", "localhost"} {
		require.NoError(t, dial(name, c.Pool), name)
	}

	var host x509.HostnameError
	require.ErrorAs(t, dial("example.com", c.Pool), &host)

	var unknown x509.UnknownAuthorityError
	require.ErrorAs(t, dial("localhost", pdtest.Cert(t).Pool), &unknown, "another call's certificate")
}
