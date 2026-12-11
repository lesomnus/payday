package assetclient_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lesomnus/flob"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/asset"
	"github.com/lesomnus/payday/asset/assetclient"
	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/grpcx"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
)

// The client where the bytes do not go through the server: asked about
// first, sent straight to a bucket by a URL the store signed, and downloaded
// from it by a URL it signed. The bucket here is a fake that holds a body to
// the checksum its request says, as S3 does; the real one is tried in the
// pull request that brought this in, against MinIO.

// bucket is a fake of the part of a bucket a signed URL reaches: a PUT of
// `/blob/<digest>` held to its checksum and refused 412 over a blob it has,
// and a GET of the same. It keeps the headers of every request, and answers
// `refuse` to every PUT when that is set.
type bucket struct {
	*httptest.Server

	mu     sync.Mutex
	blobs  map[string][]byte
	seen   []http.Header
	refuse int
}

func newBucket(t *testing.T) *bucket {
	b := &bucket{blobs: map[string][]byte{}}
	b.Server = httptest.NewServer(http.HandlerFunc(b.serve))
	t.Cleanup(b.Close)

	return b
}

func (b *bucket) serve(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seen = append(b.seen, r.Header.Clone())

	d := strings.TrimPrefix(r.URL.Path, "/blob/")
	switch r.Method {
	case http.MethodGet:
		v, ok := b.blobs[d]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write(v)
	case http.MethodPut:
		if b.refuse != 0 {
			w.WriteHeader(b.refuse)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		sum := sha256.Sum256(body)
		if r.Header.Get("X-Amz-Checksum-Sha256") != base64.StdEncoding.EncodeToString(sum[:]) || string(flob.DigestFromBytes(body)) != d {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if _, ok := b.blobs[d]; ok && r.Header.Get("If-None-Match") == "*" {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		b.blobs[d] = body
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// headers is every request's headers the bucket was sent, and forgets them.
func (b *bucket) headers() []http.Header {
	b.mu.Lock()
	defer b.mu.Unlock()
	v := b.seen
	b.seen = nil
	return v
}

// signed is stores whose namespaces sign uploads to `b` and downloads from
// it, as flob's S3 stores sign them, over a memory store for the rest.
type signed struct {
	*flob.MemStores
	b *bucket
}

func (s signed) Use(id string) flob.Store { return signedStore{Store: s.MemStores.Use(id), b: s.b} }

type signedStore struct {
	flob.Store
	b *bucket
}

func (s signedStore) Unwrap() flob.Store { return s.Store }

func (s signedStore) PresignAdd(ctx context.Context, d flob.Digest, size int64, ttl time.Duration) (flob.PresignedUpload, error) {
	sum, err := d.Sanitize()
	if err != nil {
		return flob.PresignedUpload{}, err
	}
	raw := make([]byte, 32)
	for i := range raw {
		v, _ := strconv.ParseUint(sum.Encoded()[2*i:2*i+2], 16, 8)
		raw[i] = byte(v)
	}

	h := http.Header{}
	h.Set("Content-Length", strconv.FormatInt(size, 10))
	h.Set("Content-Type", "application/octet-stream")
	h.Set("If-None-Match", "*")
	h.Set("X-Amz-Checksum-Sha256", base64.StdEncoding.EncodeToString(raw))
	return flob.PresignedUpload{Method: http.MethodPut, URL: s.b.URL + "/blob/" + string(d) + "?X-Amz-Signature=x", Header: h}, nil
}

func (s signedStore) PresignOpen(ctx context.Context, d flob.Digest, ttl time.Duration) (string, flob.Meta, error) {
	if _, err := s.Store.Stat(ctx, d); err != nil {
		return "", flob.Meta{}, err
	}
	return s.b.URL + "/blob/" + string(d) + "?X-Amz-Signature=x", flob.Meta{Digest: d}, nil
}

// asks is a chain link that counts the asks and the uploads of bytes.
type asks struct {
	mu          sync.Mutex
	ask, upload int
}

func (a *asks) count(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
	if info.FullMethod == asset.MethodUpload {
		a.mu.Lock()
		if req.(*pdpb.Asset).GetRef().GetDigest() != "" {
			a.ask++
		} else {
			a.upload++
		}
		a.mu.Unlock()
	}
	return next(ctx, req)
}

func (a *asks) take() (int, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	v, u := a.ask, a.upload
	a.ask, a.upload = 0, 0
	return v, u
}

// TestAnUploadIsAskedAboutFirst: a reader that can be read again is asked
// about, sent where the answer says, and not sent at all for a file the
// server holds; one that cannot is sent as it is read.
func TestAnUploadIsAskedAboutFirst(t *testing.T) {
	x := require.New(t)
	n := &asks{}
	s := serve(t, asset.Options{}, n.count, believing())
	c := s.client(t)
	content := []byte("asked about first")

	up, err := c.Upload(t.Context(), bytes.NewReader(content), assetclient.Name("a.txt"))
	x.NoError(err)
	x.Equal(string(flob.DigestFromBytes(content)), up.GetRef().GetDigest())
	x.EqualValues(len(content), up.GetRef().GetSize())
	x.Equal("a.txt", up.GetName())
	ask, upload := n.take()
	x.Equal([]int{1, 1}, []int{ask, upload}, "asked, and sent to the server, which signs nothing")

	again, err := c.Upload(t.Context(), strings.NewReader(string(content)), assetclient.Name("b.txt"))
	x.NoError(err)
	x.Equal(up.GetRef().GetDigest(), again.GetRef().GetDigest())
	x.EqualValues(len(content), again.GetRef().GetSize())
	x.Equal("b.txt", again.GetName())
	ask, upload = n.take()
	x.Equal([]int{1, 0}, []int{ask, upload}, "held already: nothing sent")

	_, err = c.Upload(t.Context(), io.MultiReader(strings.NewReader("streamed")))
	x.NoError(err)
	ask, upload = n.take()
	x.Equal([]int{0, 1}, []int{ask, upload}, "a reader read once is not asked about")

	// The limit, by the size the ask said.
	small := serve(t, asset.Options{UploadLimit: 4}, believing())
	_, err = small.client(t).Upload(t.Context(), strings.NewReader("too long"))
	x.Equal(codes.ResourceExhausted, status.Code(err), err)
}

// TestAServerBeforeTheAskIsSentTheBytes: a server that does not know the ask
// refuses it 415, as a body of a type it does not take, and keeps nothing;
// the client sends it the bytes.
func TestAServerBeforeTheAskIsSentTheBytes(t *testing.T) {
	x := require.New(t)
	s, err := asset.New(flob.NewMemStores(), asset.Options{})
	x.NoError(err)
	mux := http.NewServeMux()
	asset.NewHandler(context.Background(), s, believing()).Mount(mux)

	var asked int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.Header.Get("Content-Type") != "application/octet-stream" {
			// What 0.1.8's handler answered every type but the bytes.
			asked++
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnsupportedMediaType)
			_, _ = io.WriteString(w, `{"code":"invalid_argument","message":"/assets/ takes a body of application/octet-stream, and this is \"application/json\""}`)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	tenant := pdid.New(pdid.Domain(1))
	c, err := assetclient.New(srv.URL, assetclient.WithAuth(auth.PlainProvider(tenant.String())))
	x.NoError(err)

	content := []byte("to a server before the ask")
	up, err := c.Upload(t.Context(), bytes.NewReader(content))
	x.NoError(err)
	x.Equal(1, asked)
	x.Equal(string(flob.DigestFromBytes(content)), up.GetRef().GetDigest())
	_, err = s.Claim(t.Context(), tenant, up)
	x.NoError(err, "the bytes were sent, from their beginning")
}

// TestABucketIsSentNothingOfTheApps: an upload to the URL a store signed
// carries exactly the headers the server said and nothing of the app's --
// not the credential, not the metadata a call carries -- and so does a
// download from one; a bucket that holds the bytes already, 412, is an
// upload done, and one that refuses is a refusal.
func TestABucketIsSentNothingOfTheApps(t *testing.T) {
	x := require.New(t)
	b := newBucket(t)
	stores := signed{MemStores: flob.NewMemStores(), b: b}
	s, err := asset.New(stores, asset.Options{})
	x.NoError(err)
	mux := http.NewServeMux()
	asset.NewHandler(context.Background(), s, grpcx.ChainUnary([]grpc.UnaryServerInterceptor{believing()})).Mount(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	tenant := pdid.New(pdid.Domain(1))
	c, err := assetclient.New(srv.URL, assetclient.WithAuth(auth.PlainProvider(tenant.String())))
	x.NoError(err)
	ctx := metadata.AppendToOutgoingContext(t.Context(), "payday-identity", "store-1", "trace-bin", "\x01")

	content := []byte("straight to the bucket")
	digest := string(flob.DigestFromBytes(content))
	up, err := c.Upload(ctx, bytes.NewReader(content), assetclient.Name("b.txt"))
	x.NoError(err)
	x.Equal(digest, up.GetRef().GetDigest())
	x.EqualValues(len(content), up.GetRef().GetSize())
	x.Equal("b.txt", up.GetName())
	x.Equal(content, b.blobs[digest], "the bytes went to the bucket")

	sum := sha256.Sum256(content)
	for _, h := range b.headers() {
		x.Equal(base64.StdEncoding.EncodeToString(sum[:]), h.Get("X-Amz-Checksum-Sha256"))
		x.Equal("*", h.Get("If-None-Match"))
		x.Equal("application/octet-stream", h.Get("Content-Type"))
		for _, k := range []string{"Authorization", "Payday-Identity", "Trace-Bin", "Cookie"} {
			x.Empty(h.Values(k), "%s went to the bucket", k)
		}
	}
	_, _, _, err = s.Open(t.Context(), tenant, digest)
	x.Equal(codes.NotFound, status.Code(err), "nothing is in the namespace until a claim")

	// Again, while the bucket holds it and the namespace does not: signed
	// again, and the bucket's 412 is the upload done.
	_, err = c.Upload(ctx, bytes.NewReader(content))
	x.NoError(err)

	b.refuse = http.StatusForbidden
	_, err = c.Upload(ctx, strings.NewReader("refused by the bucket"))
	x.Equal(codes.PermissionDenied, status.Code(err), err)
	b.refuse = 0

	// Downloaded from the bucket, by where the server said the file is.
	_, _, err = s.Upload(t.Context(), tenant, bytes.NewReader(content))
	x.NoError(err)
	row, err := s.Claim(t.Context(), tenant, up)
	x.NoError(err)
	b.headers()
	r, err := c.Download(ctx, row)
	x.NoError(err)
	got, err := io.ReadAll(r)
	x.NoError(err)
	x.NoError(r.Close())
	x.Equal(content, got)
	hs := b.headers()
	x.Len(hs, 1)
	for _, k := range []string{"Authorization", "Payday-Identity", "Trace-Bin", "Cookie", "Accept"} {
		x.Empty(hs[0].Values(k), "%s went to the bucket", k)
	}
}
