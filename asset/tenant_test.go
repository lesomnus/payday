package asset

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lesomnus/flob"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/lesomnus/payday/internal/s3test"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
)

// What puts a file in a tenant's namespace: bytes sent for that tenant, and
// never a digest some other tenant's upload put in the store's pool. Each rule
// is tried on every kind of store a deployment has -- memory, a directory, a
// bucket a client uploads straight to -- and the bucket twice: a fake of the
// part a signed URL reaches, which always runs, and the real one, S3 on the
// service PDTEST_S3 names, which runs where one is.

// eachKind runs `fn` on each kind of store, recorded, and says whether an
// ask of it is answered with a URL the store signed for the namespace.
func eachKind(t *testing.T, fn func(t *testing.T, stores *recorded, direct bool)) {
	t.Run("memory", func(t *testing.T) { fn(t, &recorded{Stores: flob.NewMemStores()}, false) })
	t.Run("directory", func(t *testing.T) { fn(t, &recorded{Stores: flob.NewOsStores(t.TempDir())}, false) })
	t.Run("bucket", func(t *testing.T) { fn(t, &recorded{Stores: newBucketStores(t)}, true) })
	t.Run("s3", func(t *testing.T) {
		stores, _ := s3Stores(t)
		fn(t, &recorded{Stores: stores}, true)
	})
}

// s3Stores is a pool on the S3 service PDTEST_S3 names ([s3test.Config]), and
// the requests it sends the service.
func s3Stores(t *testing.T) (*flob.S3Stores, *s3Requests) {
	t.Helper()
	c := s3test.Config(t)
	sent := &s3Requests{base: "/" + c.Bucket + "/" + c.Prefix}
	c.Client = &http.Client{Transport: sent}
	stores, err := flob.NewS3Stores(c)
	require.NoError(t, err)

	return stores, sent
}

// s3Requests is every request payday's store sends the service, as its
// method and the first segment of its key under the prefix: `HEAD refs`,
// `PUT up`.
type s3Requests struct {
	base string

	mu   sync.Mutex
	sent []string
}

func (r *s3Requests) RoundTrip(req *http.Request) (*http.Response, error) {
	// flob writes the key as it is signed, which is the request URI.
	p, _, _ := strings.Cut(req.URL.RequestURI(), "?")
	key, ok := strings.CutPrefix(p, r.base)
	if !ok {
		key = "?" + p
	}
	class, _, _ := strings.Cut(key, "/")
	if strings.HasPrefix(key, "?") {
		class = key
	}
	m := req.Method
	if req.Method == http.MethodPut && req.Header.Get("X-Amz-Copy-Source") != "" {
		m = "COPY"
	}
	r.mu.Lock()
	r.sent = append(r.sent, m+" "+class)
	r.mu.Unlock()

	return http.DefaultTransport.RoundTrip(req)
}

func (r *s3Requests) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	v := r.sent
	r.sent = nil
	return v
}

// recorded is stores that write down every call made of a namespace, as the
// operation and the namespace, so that a test can hold two answers to the
// same calls; and that would write down a [flob.PoolLinker] taken, which
// nothing may take.
type recorded struct {
	flob.Stores

	mu    sync.Mutex
	calls []string
}

func (r *recorded) Use(id string) flob.Store {
	st := r.Stores.Use(id)
	base := recordedStore{Store: st, ns: id, of: r}
	if _, ok := flob.AsNamespaceUploader(st); ok {
		return recordedUploader{base}
	}
	return base
}

func (r *recorded) note(op, ns string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, op+" "+ns)
}

// take is the calls made since the last take.
func (r *recorded) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	v := r.calls
	r.calls = nil
	return v
}

type recordedStore struct {
	flob.Store
	ns string
	of *recorded
}

func (s recordedStore) Unwrap() flob.Store { return s.Store }

func (s recordedStore) Stat(ctx context.Context, d flob.Digest) (flob.Info, error) {
	s.of.note("Stat", s.ns)
	return s.Store.Stat(ctx, d)
}

func (s recordedStore) Add(ctx context.Context, m flob.Meta, r io.Reader) (flob.Meta, error) {
	s.of.note("Add", s.ns)
	return s.Store.Add(ctx, m, r)
}

func (s recordedStore) Open(ctx context.Context, d flob.Digest) (io.ReadSeekCloser, flob.Info, error) {
	s.of.note("Open", s.ns)
	return s.Store.Open(ctx, d)
}

func (s recordedStore) Link(ctx context.Context, d flob.Digest, from flob.Store) (flob.Meta, error) {
	s.of.note("Link", s.ns)
	l, ok := flob.AsLinker(s.Store)
	if !ok {
		return flob.Meta{}, flob.ErrIncompatibleStore
	}
	return l.Link(ctx, d, from)
}

func (s recordedStore) LinkPool(ctx context.Context, m flob.Meta) (flob.Meta, error) {
	s.of.note("LinkPool", s.ns)
	l, ok := flob.AsPoolLinker(s.Store)
	if !ok {
		return flob.Meta{}, flob.ErrNotExist
	}
	return l.LinkPool(ctx, m)
}

type recordedUploader struct{ recordedStore }

func (s recordedUploader) PresignUpload(ctx context.Context, d flob.Digest, size int64, ttl time.Duration) (flob.PresignedUpload, error) {
	s.of.note("PresignUpload", s.ns)
	u, _ := flob.AsNamespaceUploader(s.Store)
	return u.PresignUpload(ctx, d, size, ttl)
}

func (s recordedUploader) TakeUpload(ctx context.Context, m flob.Meta) (flob.Meta, error) {
	s.of.note("TakeUpload", s.ns)
	u, _ := flob.AsNamespaceUploader(s.Store)
	return u.TakeUpload(ctx, m)
}

func (s recordedUploader) DropUploads(ctx context.Context) error {
	s.of.note("DropUploads", s.ns)
	u, _ := flob.AsNamespaceUploader(s.Store)
	return u.DropUploads(ctx)
}

// bucketStores is stores whose namespaces a client uploads straight to, as
// flob's S3 stores' do ([flob.NamespaceUploader]), over a memory pool: a PUT
// signed for `/up/<namespace>/<digest>` of a bucket that holds the body to
// the checksum the request says, and a take that adds a namespace's own
// upload to it and nobody else's. `fail` makes every signature fail, and
// `unavailable` makes each one [flob.ErrPresignUnavailable]; `held` has each
// say the namespace holds the file, which nothing else says.
type bucketStores struct {
	*flob.MemStores
	srv *httptest.Server

	mu          sync.Mutex
	ups         map[string][]byte
	fail        bool
	unavailable bool
	held        bool
	signed      int
}

func newBucketStores(t *testing.T) *bucketStores {
	b := &bucketStores{MemStores: flob.NewMemStores(), ups: map[string][]byte{}}
	b.srv = httptest.NewServer(http.HandlerFunc(b.serve))
	t.Cleanup(b.srv.Close)
	return b
}

func (b *bucketStores) serve(w http.ResponseWriter, r *http.Request) {
	key, ok := strings.CutPrefix(r.URL.Path, "/up/")
	if !ok || r.Method != http.MethodPut {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	sum := sha256.Sum256(body)
	if r.Header.Get("X-Amz-Checksum-Sha256") != base64.StdEncoding.EncodeToString(sum[:]) || !strings.HasSuffix(key, "/"+string(flob.DigestFromBytes(body))) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	b.mu.Lock()
	b.ups[key] = body
	b.mu.Unlock()
}

func (b *bucketStores) Use(id string) flob.Store {
	return bucketStore{Store: b.MemStores.Use(id), ns: id, of: b}
}

type bucketStore struct {
	flob.Store
	ns string
	of *bucketStores
}

func (s bucketStore) Unwrap() flob.Store { return s.Store }

func (s bucketStore) key(d flob.Digest) string { return s.ns + "/" + string(d) }

func (s bucketStore) PresignUpload(ctx context.Context, d flob.Digest, size int64, ttl time.Duration) (flob.PresignedUpload, error) {
	s.of.mu.Lock()
	defer s.of.mu.Unlock()
	switch {
	case s.of.fail:
		return flob.PresignedUpload{}, fmt.Errorf("the bucket is away")
	case s.of.unavailable:
		return flob.PresignedUpload{}, flob.ErrPresignUnavailable
	case s.of.held:
		return flob.PresignedUpload{}, flob.ErrAlreadyExists
	case size > 5<<30:
		return flob.PresignedUpload{}, flob.ErrBlobTooLarge
	}
	if _, err := s.Store.Stat(ctx, d); err == nil {
		return flob.PresignedUpload{}, flob.ErrAlreadyExists
	}
	s.of.signed++

	raw, err := d.Sanitize()
	if err != nil {
		return flob.PresignedUpload{}, err
	}
	sum, err := hex.DecodeString(raw.Encoded())
	if err != nil {
		return flob.PresignedUpload{}, err
	}
	h := http.Header{}
	h.Set("Content-Length", fmt.Sprint(size))
	h.Set("Content-Type", "application/octet-stream")
	h.Set("X-Amz-Checksum-Sha256", base64.StdEncoding.EncodeToString(sum))
	return flob.PresignedUpload{Method: http.MethodPut, URL: s.of.srv.URL + "/up/" + s.key(d) + "?ttl=" + ttl.String(), Header: h}, nil
}

func (s bucketStore) TakeUpload(ctx context.Context, m flob.Meta) (flob.Meta, error) {
	s.of.mu.Lock()
	defer s.of.mu.Unlock()
	v, ok := s.of.ups[s.key(m.Digest)]
	if !ok {
		return flob.Meta{Digest: m.Digest}, flob.ErrNotExist
	}
	if m.Size > 0 && m.Size != int64(len(v)) {
		return flob.Meta{Digest: m.Digest}, flob.ErrDigestMismatch
	}
	got, err := s.Store.Add(ctx, flob.Meta{Digest: m.Digest}, bytes.NewReader(v))
	if err != nil && !errors.Is(err, flob.ErrAlreadyExists) {
		return flob.Meta{Digest: m.Digest}, err
	}
	delete(s.of.ups, s.key(m.Digest))
	got.Size = int64(len(v))
	return got, err
}

// Erase takes the namespace's own upload with the file, as flob's S3 store
// does.
func (s bucketStore) Erase(ctx context.Context, d flob.Digest) error {
	s.of.mu.Lock()
	delete(s.of.ups, s.key(d))
	s.of.mu.Unlock()
	return s.Store.Erase(ctx, d)
}

func (s bucketStore) DropUploads(ctx context.Context) error {
	s.of.mu.Lock()
	defer s.of.mu.Unlock()
	for k := range s.of.ups {
		if strings.HasPrefix(k, s.ns+"/") {
			delete(s.of.ups, k)
		}
	}
	return nil
}

// put sends `b` by the request `tk` says, as a client sends it to a URL a
// store signed: with exactly its headers.
func put(t *testing.T, tk ticket, b []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), tk.method, tk.url, bytes.NewReader(b))
	require.NoError(t, err)
	for k, vs := range tk.header {
		if http.CanonicalHeaderKey(k) == "Content-Length" {
			continue
		}
		req.Header[k] = vs
	}
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	require.Equal(t, 2, res.StatusCode/100, "%s %s: %s", tk.method, tk.url, body)
}

// sendFor is `b` sent for `tenant` as a client sends it: asked about, then
// sent where the answer says -- straight to the bucket by the URL it signed,
// or to this server's own path -- and then claimed by a row of the tenant.
func sendFor(t *testing.T, s *Store, tenant pdid.Id, b []byte) string {
	t.Helper()
	d := flob.DigestFromBytes(b)
	tk, err := s.ask(t.Context(), tenant, d, int64(len(b)))
	require.NoError(t, err)
	switch {
	case tk.held != nil:
	case strings.HasPrefix(tk.url, "/"):
		upload(t, s, tenant, b)
	default:
		put(t, tk, b)
	}
	_, err = s.Claim(t.Context(), tenant, ref(string(d), 0))
	require.NoError(t, err)
	return string(d)
}

// shape is what a caller can tell of `tk` without knowing the digest it was
// asked for: whether it is the file or a request, the request's method and
// headers, and its URL with the digest -- and on S3 the signature and the
// time it was signed at -- taken out.
func shape(tk ticket, d string) string {
	if tk.held != nil {
		return "held " + fmt.Sprint(tk.held.GetRef().GetSize())
	}
	u, err := url.Parse(strings.ReplaceAll(strings.ReplaceAll(tk.url, d, "<d>"), flob.Digest(d).Encoded(), "<hex>"))
	if err != nil {
		return "unparsed " + tk.url
	}
	q := slices.Sorted(func(yield func(string) bool) {
		for k := range u.Query() {
			if !yield(k) {
				return
			}
		}
	})
	h := []string{}
	for k, vs := range tk.header {
		if http.CanonicalHeaderKey(k) == "X-Amz-Checksum-Sha256" {
			vs = []string{"<sum>"}
		}
		h = append(h, k+"="+strings.Join(vs, ","))
	}
	slices.Sort(h)
	return fmt.Sprintf("%s %s://%s%s %v %v expires:%v", tk.method, u.Scheme, u.Host, u.Path, q, h, !tk.expires.IsZero())
}

// TestADigestAloneReachesNothing: a caller of tenant B who knows the digest
// of A's file -- with its size, a wrong one, or none -- gets from an ask
// the answer a digest nobody holds gets, by the same calls of the store, and
// from a claim the same refusal; nothing comes to B's namespace, and A's
// file is as it was. The ways that work are beside it: the bytes sent for B,
// or the file copied by the app's own code, or written in the call.
func TestADigestAloneReachesNothing(t *testing.T) {
	eachKind(t, func(t *testing.T, stores *recorded, direct bool) {
		x := require.New(t)
		ctx := t.Context()
		s := newStore(t, stores, Options{})
		a, b := newTenant(), newTenant()

		content := []byte("A's own file")
		d := sendFor(t, s, a, content)
		nobody := digestOf([]byte("nobody's own"))
		x.Len("nobody's own", len(content))

		for _, size := range []int64{0, int64(len(content)), int64(len(content)) + 1} {
			stores.take()
			theirs, err := s.ask(ctx, b, flob.Digest(d), size)
			x.NoError(err, size)
			theirCalls := stores.take()
			none, err := s.ask(ctx, b, flob.Digest(nobody), size)
			x.NoError(err, size)
			x.Equal(shape(none, nobody), shape(theirs, d), "an ask, size %d", size)
			x.Equal(stores.take(), theirCalls, "the calls of an ask, size %d", size)
			x.Nil(theirs.held, "size %d", size)
			if direct {
				x.Equal(http.MethodPut, theirs.method, "signed, size %d", size)
			} else {
				x.Equal("/assets/"+b.String(), theirs.url)
			}

			_, claimed := s.Claim(ctx, b, ref(d, size))
			theirCalls = stores.take()
			_, refused := s.Claim(ctx, b, ref(nobody, size))
			x.Equal(codes.FailedPrecondition, status.Code(claimed), "size %d: %v", size, claimed)
			x.True(proto.Equal(status.Convert(refused).Proto(), status.Convert(claimed).Proto()), "a claim, size %d: %v and %v", size, claimed, refused)
			x.Equal(stores.take(), theirCalls, "the calls of a claim, size %d", size)
			x.NotContains(theirCalls, "LinkPool "+NamespaceOf(b))
		}

		_, err := read(t, s, b, d)
		x.Equal(codes.NotFound, status.Code(err), "B's namespace took nothing")
		x.False(in(t, s, NamespaceOf(b), d))
		v, err := read(t, s, a, d)
		x.NoError(err)
		x.Equal(content, v, "A's file is A's")

		// Within A, an ask of A's own file is nothing to send.
		tk, err := s.ask(ctx, a, flob.Digest(d), int64(len(content)))
		x.NoError(err)
		x.NotNil(tk.held)
		x.EqualValues(len(content), tk.held.GetRef().GetSize())

		// The bytes sent for B: B's.
		x.Equal(d, sendFor(t, s, b, content))
		v, err = read(t, s, b, d)
		x.NoError(err)
		x.Equal(content, v)

		// A file of A's the app copies to B: B's.
		copied := []byte("A's, copied to B")
		d2 := sendFor(t, s, a, copied)
		_, err = s.Claim(ctx, b, ref(d2, 0))
		x.Equal(codes.FailedPrecondition, status.Code(err))
		_, err = s.Copy(ctx, a, b, d2)
		x.NoError(err)
		got, err := s.Claim(ctx, b, ref(d2, int64(len(copied))))
		x.NoError(err)
		x.Equal(s.URL(b, d2), got.GetRef().GetUrl())

		// The bytes written in the call: B's.
		written := []byte("A's, and written by B")
		d3 := sendFor(t, s, a, written)
		got, err = s.Claim(ctx, b, pdpb.Asset_builder{Embedded: written}.Build())
		x.NoError(err)
		x.Equal(d3, got.GetRef().GetDigest())
		v, err = read(t, s, b, d3)
		x.NoError(err)
		x.Equal(written, v)

		for _, c := range stores.take() {
			x.NotContains(c, "LinkPool")
		}
	})
}

// TestADigestAloneReachesNothingOverHTTP: the same, as a client of B sees it
// through the handler: an ask of A's digest is answered as one of a digest
// nobody holds, and a download from B's namespace is the 404 of a digest
// nobody holds.
func TestADigestAloneReachesNothingOverHTTP(t *testing.T) {
	eachKind(t, func(t *testing.T, stores *recorded, direct bool) {
		x := require.New(t)
		s := newStore(t, stores, Options{})
		a, b := newTenant(), newTenant()
		srv := serve(t, s, as(b, b))

		content := []byte("A's, asked about by B")
		d := sendFor(t, s, a, content)
		nobody := digestOf([]byte("nobody's, asked by B!"))
		x.Len("nobody's, asked by B!", len(content))

		// What a client can tell of an answer without knowing the digest.
		form := func(an answered, d string) string {
			x.Nil(an.Asset)
			x.NotNil(an.Upload)
			tk := ticket{method: an.Upload.Method, url: an.Upload.URL, header: http.Header{}}
			for k, v := range an.Upload.Headers {
				tk.header.Set(k, v)
			}
			if an.Upload.Expires != "" {
				tk.expires = time.Now()
			}
			return shape(tk, d)
		}
		for _, size := range []int64{0, int64(len(content)), int64(len(content)) + 1} {
			for _, p := range []string{"/assets/", "/assets/_", "/assets/" + b.String()} {
				res, theirs, theirBody := ask(t, srv.URL, p, askOf(d, size))
				x.Equal(http.StatusOK, res.StatusCode, string(theirBody))
				res, none, noneBody := ask(t, srv.URL, p, askOf(nobody, size))
				x.Equal(http.StatusOK, res.StatusCode, string(noneBody))
				x.Equal(form(none, nobody), form(theirs, d), "%s, size %d", p, size)
				if !direct {
					x.Equal(string(noneBody), string(theirBody), "the same body, word for word")
				}
			}
		}

		theirs, theirBody := do(t, http.MethodGet, srv.URL+"/assets/"+b.String()+"/"+d, nil)
		none, noneBody := do(t, http.MethodGet, srv.URL+"/assets/"+b.String()+"/"+nobody, nil)
		x.Equal(http.StatusNotFound, theirs.StatusCode)
		x.Equal(none.StatusCode, theirs.StatusCode)
		x.Equal(string(noneBody), string(theirBody))

		// And within one tenant, an ask of a file it holds is the file.
		mine := serve(t, s, as(a, a))
		res, an, body := ask(t, mine.URL, "/assets/_", askOf(d, int64(len(content))))
		x.Equal(http.StatusOK, res.StatusCode, string(body))
		x.JSONEq(`{"asset":{"ref":{"digest":"`+d+`","size":"`+fmt.Sprint(len(content))+`"}}}`, string(body))
		x.NotNil(an.Asset)
	})
}

// TestAnUploadStraightToTheBucketIsTheTenantsOwn: on a store a client uploads
// straight to, an ask is signed for the asking tenant's namespace, the bytes
// go to the bucket, and a claim of that tenant takes them in. A claim before
// the bytes is refused and one after them succeeds; another tenant, knowing
// the digest, signed a URL of its own, claims nothing, before or after the
// owner's claim put the bytes in the pool.
func TestAnUploadStraightToTheBucketIsTheTenantsOwn(t *testing.T) {
	eachKind(t, func(t *testing.T, stores *recorded, direct bool) {
		if !direct {
			t.Skip("a store a client does not upload straight to")
		}
		x := require.New(t)
		ctx := t.Context()
		s := newStore(t, stores, Options{})
		b, c := newTenant(), newTenant()
		content := []byte("B's, straight to the bucket")
		d := string(flob.DigestFromBytes(content))
		size := int64(len(content))

		mine, err := s.ask(ctx, b, flob.Digest(d), size)
		x.NoError(err)
		x.Equal(http.MethodPut, mine.method)
		x.Contains(mine.url, "up/", "an upload place, not the pool's blob")
		x.NotContains(mine.url, "blob/")
		x.False(mine.expires.IsZero())

		// Before the bytes: nothing to take.
		_, err = s.Claim(ctx, b, ref(d, 0))
		x.Equal(errUnclaimable, err)

		// C, knowing the digest, is signed a place of its own.
		theirs, err := s.ask(ctx, c, flob.Digest(d), size)
		x.NoError(err)
		x.NotEqual(mine.url, theirs.url)

		put(t, mine, content)
		_, err = read(t, s, b, d)
		x.Equal(codes.NotFound, status.Code(err), "nothing is in the namespace until a claim")

		// Asked again before the claim: signed again, and sending the bytes
		// again is harmless.
		again, err := s.ask(ctx, b, flob.Digest(d), size)
		x.NoError(err)
		x.Nil(again.held)
		put(t, again, content)

		// C claims nothing of B's upload.
		_, err = s.Claim(ctx, c, ref(d, 0))
		x.Equal(errUnclaimable, err)

		// B: a wrong size takes nothing, and the right one takes it in.
		_, err = s.Claim(ctx, b, ref(d, size+1))
		code, field := violated(t, err)
		x.Equal(codes.InvalidArgument, code)
		x.Equal("ref.size", field)
		x.False(in(t, s, NamespaceOf(b), d))
		got, err := s.Claim(ctx, b, ref(d, 0))
		x.NoError(err)
		x.Equal(size, got.GetRef().GetSize())
		x.Equal(s.URL(b, d), got.GetRef().GetUrl())
		v, err := read(t, s, b, d)
		x.NoError(err)
		x.Equal(content, v)
		_, err = s.Claim(ctx, b, ref(d, size))
		x.NoError(err, "and claimed again from the namespace")

		// The ask now: nothing to send.
		tk, err := s.ask(ctx, b, flob.Digest(d), size)
		x.NoError(err)
		x.NotNil(tk.held)

		// The pool holds the bytes now, and C is refused as before, in
		// the words of a digest nobody holds.
		_, err = s.Claim(ctx, c, ref(d, 0))
		x.Equal(errUnclaimable, err)
		_, err = s.Claim(ctx, c, ref(d, size))
		x.Equal(errUnclaimable, err)
		x.False(in(t, s, NamespaceOf(c), d))

		// Until C sends them to the place signed for it.
		put(t, theirs, content)
		_, err = s.Claim(ctx, c, ref(d, size))
		x.NoError(err)
		v, err = read(t, s, c, d)
		x.NoError(err)
		x.Equal(content, v)

		for _, call := range stores.take() {
			x.NotContains(call, "LinkPool")
		}
	})
}

// TestTheDirectUploadThroughTheHandler: what an ask answers through the
// handler on a store that signs uploads is a URL for the namespace the path
// names, and a PUT to it followed by the claim of a row of that tenant is the
// file; the same PUT does not make the file another tenant's. Of a bucket the
// download is a redirect to it, which has the bytes and none of which this
// server sent.
func TestTheDirectUploadThroughTheHandler(t *testing.T) {
	eachKind(t, func(t *testing.T, stores *recorded, direct bool) {
		if !direct {
			t.Skip("a store a client does not upload straight to")
		}
		x := require.New(t)
		s := newStore(t, stores, Options{UploadTTL: 40 * time.Second})
		b, c := newTenant(), newTenant()
		srv := serve(t, s, as(b, b, c))
		content := []byte("B's, through the handler")
		d := string(flob.DigestFromBytes(content))

		res, an, body := ask(t, srv.URL, "/assets/"+b.String(), askBody(content))
		x.Equal(http.StatusOK, res.StatusCode, string(body))
		x.NotNil(an.Upload, string(body))
		x.Equal(http.MethodPut, an.Upload.Method)
		x.NotEmpty(an.Upload.Expires)
		tk := ticket{method: an.Upload.Method, url: an.Upload.URL, header: http.Header{}}
		for k, v := range an.Upload.Headers {
			tk.header.Set(k, v)
		}
		put(t, tk, content)

		_, err := s.Claim(t.Context(), c, ref(d, 0))
		x.Equal(errUnclaimable, err, "uploaded for B, written on a row of C")
		_, err = s.Claim(t.Context(), b, ref(d, 0))
		x.NoError(err)

		res, got := sendTo(t, http.MethodGet, srv.URL+"/assets/"+b.String()+"/"+d, "", nil)
		if _, signs := flob.AsPresigner(stores.Stores.Use(NamespaceOf(b))); signs {
			x.Equal(http.StatusTemporaryRedirect, res.StatusCode, got)
			x.NotContains(got, string(content))
			at := res.Header.Get("Location")
			x.NotContains(at, srv.URL)
			res, got = sendTo(t, http.MethodGet, at, "", nil)
		}
		x.Equal(http.StatusOK, res.StatusCode, got)
		x.Equal(string(content), got)
		res, _ = do(t, http.MethodGet, srv.URL+"/assets/"+c.String()+"/"+d, nil)
		x.Equal(http.StatusNotFound, res.StatusCode)
	})
}

// TestCopy: a file one tenant's namespace holds is put in another's by the
// app's own call, and found there as an upload for it would be; the first
// keeps it. A digest the first does not hold, or that is not one, is
// NotFound, and a nil tenant the Internal of a call that named none.
func TestCopy(t *testing.T) {
	eachKind(t, func(t *testing.T, stores *recorded, _ bool) {
		x := require.New(t)
		ctx := t.Context()
		s := newStore(t, stores, Options{})
		a, b := newTenant(), newTenant()
		content := []byte("A's, for B too")
		d := sendFor(t, s, a, content)

		stores.take()
		got, err := s.Copy(ctx, a, b, d)
		x.NoError(err)
		x.Equal(d, got.GetRef().GetDigest())
		x.EqualValues(len(content), got.GetRef().GetSize())
		x.Empty(got.GetRef().GetUrl(), "a URL is a row's, which a claim writes")
		x.Contains(stores.take(), "Link "+NamespaceOf(b), "linked, not read")
		for _, tenant := range []pdid.Id{a, b} {
			v, err := read(t, s, tenant, d)
			x.NoError(err)
			x.Equal(content, v)
		}

		_, err = s.Copy(ctx, a, b, d)
		x.NoError(err, "held already")
		_, err = s.Copy(ctx, a, a, d)
		x.NoError(err, "to where it is")

		_, err = s.Copy(ctx, b, newTenant(), digestOf([]byte("not B's")))
		x.Equal(codes.NotFound, status.Code(err))
		_, err = s.Copy(ctx, a, b, "sha256:no")
		x.Equal(codes.NotFound, status.Code(err))
		_, err = s.Copy(ctx, pdid.Nil, b, d)
		x.Equal(codes.Internal, status.Code(err))
		_, err = s.Copy(ctx, a, pdid.Nil, d)
		x.Equal(codes.Internal, status.Code(err))
	})

	// Stores that keep two tenants in two pools cannot link between them,
	// and the bytes are read and added.
	t.Run("two pools", func(t *testing.T) {
		x := require.New(t)
		a, b := newTenant(), newTenant()
		stores := split{of: NamespaceOf(a), first: flob.NewMemStores(), rest: flob.NewMemStores()}
		s := newStore(t, stores, Options{})
		content := []byte("from one pool to the other")
		d := upload(t, s, a, content)

		_, err := s.Copy(t.Context(), a, b, d)
		x.NoError(err)
		v, err := read(t, s, b, d)
		x.NoError(err)
		x.Equal(content, v)
		_, err = stores.first.Use(NamespaceOf(b)).Stat(t.Context(), flob.Digest(d))
		x.ErrorIs(err, flob.ErrNotExist, "in B's own pool")
	})
}

// split is stores that keep the namespace `of` in `first` and every other in
// `rest`, as an app that keeps some tenants' files in another bucket does.
type split struct {
	of          string
	first, rest *flob.MemStores
}

func (s split) Use(id string) flob.Store {
	if id == s.of {
		return s.first.Use(id)
	}
	return s.rest.Use(id)
}

// TestTheRequestsOfOneNewFileOnS3: what payday sends the bucket for one file
// nobody holds, from the ask to the row's claim, the probe flob makes once
// aside -- and what the client sends it, which is the bytes and nothing else.
// A digest another tenant holds is the same requests: nothing payday sends
// looks at what is not this tenant's.
func TestTheRequestsOfOneNewFileOnS3(t *testing.T) {
	x := require.New(t)
	stores, sent := s3Stores(t)
	s := newStore(t, stores, Options{})
	ctx := t.Context()
	b, other := newTenant(), newTenant()

	// The probe, which flob makes on its first signature.
	sendFor(t, s, other, []byte("the probe's"))
	held := sendFor(t, s, other, []byte("another tenant's, held"))

	for _, content := range [][]byte{[]byte("nobody's, new"), []byte("another tenant's, held")} {
		d := flob.DigestFromBytes(content)
		sent.take()
		tk, err := s.ask(ctx, b, d, int64(len(content)))
		x.NoError(err)
		x.Equal([]string{"HEAD refs", "HEAD refs"}, sent.take(), "the ask: Stat, then PresignUpload's own look")
		put(t, tk, content)
		x.Empty(sent.take(), "the client's PUT is its own")
		_, err = s.Claim(ctx, b, ref(string(d), 0))
		x.NoError(err)
		claim := sent.take()
		if string(d) == held {
			x.Equal([]string{"HEAD refs", "HEAD up", "HEAD blob", "PUT refs", "DELETE up"}, claim, "the claim, the pool holding it")
		} else {
			x.Equal([]string{"HEAD refs", "HEAD up", "HEAD blob", "COPY blob", "PUT refs", "DELETE up"}, claim, "the claim: Stat, then TakeUpload")
		}
	}
}
