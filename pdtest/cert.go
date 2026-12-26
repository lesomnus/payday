package pdtest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Certificate is what [Cert] made, in each form something asks for it in.
type Certificate struct {
	// CertFile and KeyFile are PEM files that go when the test ends, for what
	// reads a path: `server.tls.cert` and `server.tls.key`.
	CertFile string
	KeyFile  string

	// Pair is the same two for a [tls.Config] that serves.
	Pair tls.Certificate

	// Pool holds the certificate and nothing else, for a [tls.Config] that
	// dials: its `RootCAs`.
	Pool *x509.CertPool
}

// Cert is a self-signed certificate for 127.0.0.1, ::1 and localhost, good for
// an hour.
//
// Each call makes another, which nobody who trusts the first one trusts. It is
// a server's and nothing more: no authority signed it and it is no client's
// identity, so a test about a chain or about client certificates makes its own.
func Cert(tb testing.TB) *Certificate {
	tb.Helper()

	must := func(err error) {
		tb.Helper()
		if err != nil {
			tb.Fatalf("pdtest: a certificate: %v", err)
		}
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(err)

	now := time.Now()
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "pdtest"},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
		NotBefore:    now.Add(-time.Minute),
		NotAfter:     now.Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	must(err)
	keyDer, err := x509.MarshalPKCS8PrivateKey(key)
	must(err)

	certPem := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPem := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDer})

	dir := tb.TempDir()
	v := &Certificate{
		CertFile: filepath.Join(dir, "cert.pem"),
		KeyFile:  filepath.Join(dir, "key.pem"),
		Pool:     x509.NewCertPool(),
	}
	must(os.WriteFile(v.CertFile, certPem, 0o600))
	must(os.WriteFile(v.KeyFile, keyPem, 0o600))
	v.Pair, err = tls.X509KeyPair(certPem, keyPem)
	must(err)
	v.Pool.AppendCertsFromPEM(certPem)

	return v
}
