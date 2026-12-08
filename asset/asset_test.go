package asset

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/pderr"
	"github.com/lesomnus/payday/pdpb"
)

func ref(url, digest string, size int64) *pdpb.Asset {
	return pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Url: url, Digest: digest, Size: size}.Build()}.Build()
}

// field is where a refusal placed itself, or "-" for one that placed nothing.
func field(err error) string {
	vs := pderr.Violations(err)
	if len(vs) != 1 {
		return "-"
	}
	return vs[0].Field
}

// served is an Opener answering `body` for any ref, counting the opens.
type served struct {
	body  []byte
	opens int
}

func (s *served) Open(context.Context, *pdpb.Asset_Ref) (io.ReadCloser, error) {
	s.opens++
	return io.NopCloser(bytes.NewReader(s.body)), nil
}

func TestDigest(t *testing.T) {
	d := Sum([]byte("hello"))
	require.Equal(t, "sha256:2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824", d)
	sum, err := ParseDigest(d)
	require.NoError(t, err)
	require.Len(t, sum, 32)

	for _, s := range []string{"", "2cf24d", "md5:5d41402abc4b2a76b9719d911017c592", "sha256:2CF24DBA5FB0A30E26E83B2AC5B9E29E1B161E5C1FA7425E73043362938B9824", "sha256:zz", "sha256:" + strings.Repeat("g", 64)} {
		_, err := ParseDigest(s)
		require.Error(t, err, s)
	}
}

func TestResolver(t *testing.T) {
	ctx := context.Background()
	body := []byte("the bytes")
	own := &served{body: body}
	fetch := &served{body: body}
	r := Resolver{Limit: 16, Own: own, Fetch: fetch}

	t.Run("embedded is the bytes, within the limit", func(t *testing.T) {
		b, err := r.Bytes(ctx, pdpb.Asset_builder{Embedded: body}.Build())
		require.NoError(t, err)
		require.Equal(t, body, b)

		_, err = r.Bytes(ctx, pdpb.Asset_builder{Embedded: make([]byte, 17)}.Build())
		require.Equal(t, codes.InvalidArgument, status.Code(err))
		require.Equal(t, "embedded", field(err))
	})

	t.Run("a relative ref is the server's own, an absolute one is fetched", func(t *testing.T) {
		b, err := r.Bytes(ctx, ref("files/a.zip", Sum(body), int64(len(body))))
		require.NoError(t, err)
		require.Equal(t, body, b)
		require.Equal(t, 1, own.opens)

		b, err = r.Bytes(ctx, ref("https://example.com/a.zip", Sum(body), 0))
		require.NoError(t, err)
		require.Equal(t, body, b)
		require.Equal(t, 1, fetch.opens)
	})

	refused := []struct {
		why   string
		r     Resolver
		asset *pdpb.Asset
		code  codes.Code
		field string
	}{
		{"neither", r, pdpb.Asset_builder{}.Build(), codes.InvalidArgument, ""},
		{"no digest", r, ref("files/a.zip", "", 0), codes.InvalidArgument, "ref.digest"},
		{"a digest of another algorithm", r, ref("files/a.zip", "md5:5d41402abc4b2a76b9719d911017c592", 0), codes.InvalidArgument, "ref.digest"},
		{"a size past the limit", r, ref("files/a.zip", Sum(body), 17), codes.InvalidArgument, "ref.size"},
		{"a negative size", r, ref("files/a.zip", Sum(body), -1), codes.InvalidArgument, "ref.size"},
		{"no URL", r, ref("", Sum(body), 0), codes.InvalidArgument, "ref.url"},
		{"a host with no scheme", r, ref("//example.com/a.zip", Sum(body), 0), codes.InvalidArgument, "ref.url"},
		{"a relative URL with nobody to own it", Resolver{Limit: 16, Fetch: fetch}, ref("files/a.zip", Sum(body), 0), codes.InvalidArgument, "ref.url"},
		{"an absolute URL with nothing to fetch it", Resolver{Limit: 16, Own: own}, ref("https://example.com/a.zip", Sum(body), 0), codes.InvalidArgument, "ref.url"},
		{"the bytes of another digest", r, ref("files/a.zip", Sum([]byte("other")), 0), codes.FailedPrecondition, "-"},
		{"fewer bytes than the ref says", r, ref("files/a.zip", Sum(body), 10), codes.FailedPrecondition, "-"},
		{"more bytes than the ref says", r, ref("files/a.zip", Sum(body), 8), codes.FailedPrecondition, "-"},
		{"more bytes than the limit", Resolver{Limit: 4, Own: own}, ref("files/a.zip", Sum(body), 0), codes.FailedPrecondition, "-"},
		{"no limit", Resolver{Own: own}, ref("files/a.zip", Sum(body), 0), codes.Internal, "-"},
		{"no limit, embedded", Resolver{}, pdpb.Asset_builder{Embedded: body}.Build(), codes.Internal, "-"},
	}
	for _, tc := range refused {
		t.Run(tc.why, func(t *testing.T) {
			_, err := tc.r.Bytes(ctx, tc.asset)
			require.Equal(t, tc.code, status.Code(err), err)
			require.Equal(t, tc.field, field(err), err)
		})
	}

	t.Run("a refusal is placed under the field the handler names", func(t *testing.T) {
		_, err := r.Bytes(ctx, ref("files/a.zip", "", 0))
		require.Equal(t, "source.ref.digest", field(pderr.At("source", err)))
	})

	t.Run("a mismatch fails the read that would have ended it", func(t *testing.T) {
		rc, err := r.Open(ctx, ref("files/a.zip", Sum([]byte("other")), 0))
		require.NoError(t, err)
		defer rc.Close()
		b, err := io.ReadAll(rc)
		require.Equal(t, codes.FailedPrecondition, status.Code(err))
		require.Equal(t, body, b)
		// Nor does the error say the digest of what arrived.
		require.NotContains(t, err.Error(), Sum(body))
	})
}

func TestSchemes(t *testing.T) {
	ctx := context.Background()
	body := []byte("x")
	r := Resolver{Limit: 16, Fetch: Schemes{"https": &served{body: body}}}

	_, err := r.Bytes(ctx, ref("https://example.com/x", Sum(body), 0))
	require.NoError(t, err)
	for _, u := range []string{"file:///etc/passwd", "http://example.com/x", "s3://bucket/x"} {
		_, err := r.Bytes(ctx, ref(u, Sum(body), 0))
		require.Equal(t, codes.InvalidArgument, status.Code(err), u)
		require.Equal(t, "ref.url", field(err), u)
	}
}

func TestPublic(t *testing.T) {
	for _, a := range []string{
		"127.0.0.1", "::1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "fd00::1",
		"169.254.169.254", "fe80::1", "100.64.0.1", "0.0.0.0", "::", "224.0.0.1", "ff02::1",
		"::ffff:127.0.0.1", "::ffff:10.0.0.1",
	} {
		require.ErrorIs(t, Public("tcp", netip.AddrPortFrom(netip.MustParseAddr(a), 443).String(), nil), ErrNotPublic, a)
	}
	for _, a := range []string{"1.1.1.1", "140.82.112.3", "2606:4700:4700::1111"} {
		require.NoError(t, Public("tcp", netip.AddrPortFrom(netip.MustParseAddr(a), 443).String(), nil), a)
	}
}

func TestHTTPS(t *testing.T) {
	ctx := context.Background()
	body := []byte("the archive")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a.zip":
			_, _ = w.Write(body)
		case "/away":
			http.Redirect(w, r, "http://example.com/a.zip", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Run("the default client will not reach this server, which is on loopback", func(t *testing.T) {
		r := Resolver{Limit: 64, Fetch: HTTPS{}}
		_, err := r.Bytes(ctx, ref(srv.URL+"/a.zip", Sum(body), 0))
		require.Equal(t, codes.InvalidArgument, status.Code(err), err)
		require.Equal(t, "ref.url", field(err))
	})

	// The test server's certificate is its own; trusting it is the test's.
	c := client(&net.Dialer{})
	c.Transport.(*http.Transport).TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig
	r := Resolver{Limit: 64, Fetch: HTTPS{Client: c}}

	b, err := r.Bytes(ctx, ref(srv.URL+"/a.zip", Sum(body), int64(len(body))))
	require.NoError(t, err)
	require.Equal(t, body, b)

	_, err = r.Bytes(ctx, ref(srv.URL+"/missing", Sum(body), 0))
	require.Equal(t, codes.FailedPrecondition, status.Code(err), err)

	_, err = r.Bytes(ctx, ref(srv.URL+"/away", Sum(body), 0))
	require.Equal(t, codes.InvalidArgument, status.Code(err), err)
	require.Equal(t, "ref.url", field(err))

	_, err = r.Bytes(ctx, ref(strings.Replace(srv.URL, "https:", "http:", 1)+"/a.zip", Sum(body), 0))
	require.Equal(t, codes.InvalidArgument, status.Code(err), err)
}
