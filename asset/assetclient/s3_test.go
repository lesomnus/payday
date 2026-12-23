package assetclient_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/lesomnus/flob"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/lesomnus/payday/asset"
	"github.com/lesomnus/payday/asset/assetclient"
	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/grpcx"
	"github.com/lesomnus/payday/internal/s3test"
	"github.com/lesomnus/payday/pdid"
)

// counting is `h`, and how many bytes of a body went into it and came out.
type counting struct {
	h       http.Handler
	in, out atomic.Int64
}

func (c *counting) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r.Body = countedBody{r.Body, &c.in}
	c.h.ServeHTTP(countedWriter{w, &c.out}, r)
}

type countedBody struct {
	io.ReadCloser
	n *atomic.Int64
}

func (b countedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.n.Add(int64(n))
	return n, err
}

type countedWriter struct {
	http.ResponseWriter
	n *atomic.Int64
}

func (w countedWriter) Write(p []byte) (int, error) {
	w.n.Add(int64(len(p)))
	return w.ResponseWriter.Write(p)
}

// TestAFileOnS3NeverPassesThroughTheServer: on a real bucket, a megabyte sent
// and read back by the client is what was sent, and the server between saw the
// asks and nothing near the file, either way.
func TestAFileOnS3NeverPassesThroughTheServer(t *testing.T) {
	x := require.New(t)
	s, err := asset.New(s3test.Stores(t), asset.Options{})
	x.NoError(err)
	mux := http.NewServeMux()
	asset.NewHandler(context.Background(), s, grpcx.ChainUnary([]grpc.UnaryServerInterceptor{believing()})).Mount(mux)
	seen := &counting{h: mux}
	srv := httptest.NewServer(seen)
	t.Cleanup(srv.Close)

	tenant := pdid.New(pdid.Domain(1))
	c, err := assetclient.New(srv.URL, assetclient.WithAuth(auth.PlainProvider(tenant.String())))
	x.NoError(err)

	content := bytes.Repeat([]byte("0123456789abcdef"), 1<<16)
	up, err := c.Upload(t.Context(), bytes.NewReader(content))
	x.NoError(err)
	x.Equal(string(flob.DigestFromBytes(content)), up.GetRef().GetDigest())
	row, err := s.Claim(t.Context(), tenant, up)
	x.NoError(err)

	r, err := c.Download(t.Context(), row)
	x.NoError(err)
	got, err := io.ReadAll(r)
	x.NoError(err)
	x.NoError(r.Close())
	x.True(bytes.Equal(content, got))

	x.Positive(seen.in.Load(), "the ask")
	x.Less(seen.in.Load(), int64(8<<10))
	x.Less(seen.out.Load(), int64(8<<10))
}
