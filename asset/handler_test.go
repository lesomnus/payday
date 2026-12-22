package asset

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lesomnus/flob"
	"github.com/lesomnus/otx/log"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/grpcx"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
)

// The handler on its own, on a memory store, with a chain made by hand: what
// it does with a request, what it hands the chain and what it writes back.
// `internal/apptest/cmd/files_test.go` has it on the app, behind the app's
// own chain.

// as is a chain of one interceptor, which puts a frame of `tenant` that sees
// `scope` on the call, as the app's authentication does.
func as(tenant pdid.Id, scope ...pdid.Id) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		f := frame.New(pdid.New(pdid.Domain(2)), tenant, frame.Whole()).WithScope(frame.Only(scope...))
		return next(frame.Into(ctx, f), req)
	}
}

func chain(vs ...grpc.UnaryServerInterceptor) grpc.UnaryServerInterceptor {
	return grpcx.ChainUnary(vs)
}

// serve is `s`'s handler through `icp`, mounted as an app mounts it.
func serve(t *testing.T, s *Store, icp grpc.UnaryServerInterceptor) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	NewHandler(context.Background(), s, icp).Mount(mux)

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	return srv
}

func do(t *testing.T, method, url string, body io.Reader, h ...string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, body)
	require.NoError(t, err)
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	for i := 0; i+1 < len(h); i += 2 {
		req.Header.Set(h[i], h[i+1])
	}

	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	require.NoError(t, err)

	return res, b
}

// refusal is the code and message of a Connect error's JSON.
func refusal(t *testing.T, b []byte) (string, string) {
	t.Helper()
	var e struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	require.NoError(t, json.Unmarshal(b, &e), string(b))
	return e.Code, e.Message
}

func TestHandlerUploadsClaimsAndDownloads(t *testing.T) {
	x := require.New(t)
	s := newStore(t, flob.NewMemStores(), Options{})
	tenant := newTenant()
	srv := serve(t, s, as(tenant, tenant))

	content := []byte("hello, file")
	digest := string(flob.DigestFromBytes(content))

	res, b := do(t, http.MethodPost, srv.URL+"/assets/", bytes.NewReader(content))
	x.Equal(http.StatusCreated, res.StatusCode, string(b))
	x.Equal("application/json", res.Header.Get("Content-Type"))
	x.Equal(`"`+digest+`"`, res.Header.Get("ETag"))
	x.Empty(res.Header.Get("Location"))
	x.JSONEq(`{"ref":{"digest":"`+digest+`","size":"11"}}`, string(b), "no url: a url is a row's")

	// The same bytes again, which the namespace holds: the same answer, not
	// new.
	res, b = do(t, http.MethodPost, srv.URL+"/assets/"+tenant.String(), bytes.NewReader(content))
	x.Equal(http.StatusOK, res.StatusCode, string(b))

	// Downloaded from the namespace by its digest at once: a claim is what
	// a row is checked by, not what the file is.
	url := srv.URL + "/assets/" + tenant.String() + "/" + digest
	res, b = do(t, http.MethodGet, url, nil)
	x.Equal(http.StatusOK, res.StatusCode, string(b))
	x.Equal(content, b)

	a, err := s.Claim(t.Context(), tenant, ref(digest, 0))
	x.NoError(err)
	x.Equal("/assets/"+tenant.String()+"/"+digest, a.GetRef().GetUrl())

	res, b = do(t, http.MethodGet, srv.URL+a.GetRef().GetUrl(), nil)
	x.Equal(http.StatusOK, res.StatusCode)
	x.Equal(content, b)
	x.Equal("application/octet-stream", res.Header.Get("Content-Type"))
	x.Equal("nosniff", res.Header.Get("X-Content-Type-Options"))
	x.Equal("attachment", res.Header.Get("Content-Disposition"))
	x.Equal("default-src 'none'; sandbox", res.Header.Get("Content-Security-Policy"))
	x.Equal("private, no-cache", res.Header.Get("Cache-Control"))
	x.Equal(`"`+digest+`"`, res.Header.Get("ETag"))
	x.Equal("bytes", res.Header.Get("Accept-Ranges"))

	res, b = do(t, http.MethodGet, url, nil, "Range", "bytes=7-")
	x.Equal(http.StatusPartialContent, res.StatusCode)
	x.Equal("file", string(b))
	x.Equal("bytes 7-10/11", res.Header.Get("Content-Range"))

	res, b = do(t, http.MethodGet, url, nil, "If-None-Match", `"`+digest+`"`)
	x.Equal(http.StatusNotModified, res.StatusCode)
	x.Empty(b)

	res, b = do(t, http.MethodHead, url, nil)
	x.Equal(http.StatusOK, res.StatusCode)
	x.Empty(b)
	x.Equal("11", res.Header.Get("Content-Length"))
}

func TestHandlerRoutes(t *testing.T) {
	s := newStore(t, flob.NewMemStores(), Options{})
	tenant := newTenant()
	srv := serve(t, s, as(tenant, tenant))
	digest := string(flob.DigestFromBytes([]byte("x")))

	for _, path := range []string{
		"/assets/" + strings.ToUpper(tenant.String()),
		"/assets/" + strings.ReplaceAll(tenant.String(), "-", ""),
		"/assets/" + pdid.Nil.String(),
		"/assets/robots",
		"/assets/@acme",
		"/assets/@acme/" + digest,
		"/assets/@",
		"/assets/__",
		"/assets/_/",
		"/assets/" + tenant.String() + "/",
		"/assets/" + tenant.String() + "/" + strings.ToUpper(digest),
		"/assets/" + tenant.String() + "/" + strings.TrimPrefix(digest, "sha256:"),
		"/assets/" + tenant.String() + "/" + digest + "/x",
	} {
		for _, m := range []string{http.MethodGet, http.MethodPost} {
			res, b := do(t, m, srv.URL+path, strings.NewReader("x"))
			require.Equal(t, http.StatusNotFound, res.StatusCode, "%s %s", m, path)
			code, _ := refusal(t, b)
			require.Equal(t, "unimplemented", code, "a path that is no route is answered as the app's are")
		}
	}

	res, _ := do(t, http.MethodGet, srv.URL+"/assets/", nil)
	require.Equal(t, http.StatusMethodNotAllowed, res.StatusCode)
	require.Equal(t, "POST", res.Header.Get("Allow"))

	res, _ = do(t, http.MethodPost, srv.URL+"/assets/"+tenant.String()+"/"+digest, strings.NewReader("x"))
	require.Equal(t, http.StatusMethodNotAllowed, res.StatusCode)
	require.Equal(t, "GET, HEAD", res.Header.Get("Allow"))

	res, _ = do(t, http.MethodDelete, srv.URL+"/assets/"+tenant.String()+"/"+digest, nil)
	require.Equal(t, http.StatusMethodNotAllowed, res.StatusCode)

	// The path without its last slash is the upload, and not a redirect a
	// client follows with a GET.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/assets", strings.NewReader("x"))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/octet-stream")
	got, err := client.Do(req)
	require.NoError(t, err)
	got.Body.Close()
	require.Equal(t, http.StatusCreated, got.StatusCode)
}

func TestHandlerRefusesTheWrongBody(t *testing.T) {
	s := newStore(t, flob.NewMemStores(), Options{UploadLimit: 8})
	tenant := newTenant()
	srv := serve(t, s, as(tenant, tenant))

	t.Run("type", func(t *testing.T) {
		for _, ct := range []string{"", "text/plain", "multipart/form-data; boundary=x", "application/x-www-form-urlencoded", "application/xml"} {
			res, b := do(t, http.MethodPost, srv.URL+"/assets/", strings.NewReader("x"), "Content-Type", ct)
			require.Equal(t, http.StatusUnsupportedMediaType, res.StatusCode, ct)
			code, _ := refusal(t, b)
			require.Equal(t, "invalid_argument", code)
		}

		res, _ := do(t, http.MethodPost, srv.URL+"/assets/", strings.NewReader("x"), "Content-Type", "application/octet-stream; charset=binary")
		require.Equal(t, http.StatusCreated, res.StatusCode, "parameters are fine")

		// JSON is an ask, and a body that is not one is refused as one, and
		// not kept as a file.
		res, b := do(t, http.MethodPost, srv.URL+"/assets/", strings.NewReader("x"), "Content-Type", "application/json")
		require.Equal(t, http.StatusBadRequest, res.StatusCode, string(b))
		code, _ := refusal(t, b)
		require.Equal(t, "invalid_argument", code)
		_, err := s.Claim(t.Context(), tenant, ref(string(flob.DigestFromBytes([]byte("x"))), 0))
		require.NoError(t, err, "the bytes the upload above sent, and nothing else")
	})

	t.Run("a length said to be too long is not read", func(t *testing.T) {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/assets/", unread{t})
		req.ContentLength = 9
		req.Header.Set("Content-Type", "application/octet-stream")
		w := httptest.NewRecorder()
		NewHandler(context.Background(), s, as(tenant, tenant)).ServeHTTP(w, req)

		require.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
		code, msg := refusal(t, w.Body.Bytes())
		require.Equal(t, "resource_exhausted", code, "the code a gRPC caller is told; the status is what tells it from the rate limit")
		require.Contains(t, msg, "8 bytes")
	})

	t.Run("a body that is longer than it said", func(t *testing.T) {
		stores := flob.NewMemStores()
		srv := serve(t, newStore(t, stores, Options{UploadLimit: 8}), as(tenant, tenant))

		// No length, which is what a stream from a client is: found out
		// only by reading, and nothing of it kept.
		res, b := do(t, http.MethodPost, srv.URL+"/assets/", io.MultiReader(strings.NewReader("0123456789"), strings.NewReader("more")))
		require.Equal(t, http.StatusRequestEntityTooLarge, res.StatusCode, string(b))
		code, _ := refusal(t, b)
		require.Equal(t, "resource_exhausted", code)
		require.True(t, res.Close, "the server stops reading it and closes the connection rather than drain it")
		require.Empty(t, namespaces(t, stores))

		res, _ = do(t, http.MethodPost, srv.URL+"/assets/", strings.NewReader("01234567"))
		require.Equal(t, http.StatusCreated, res.StatusCode, "exactly the limit is taken")
	})
}

// unread is a body a test fails if anything reads.
type unread struct{ t *testing.T }

func (r unread) Read([]byte) (int, error) {
	r.t.Error("the body was read")
	return 0, io.EOF
}

// TestHandlerIsACallToTheChain: what an interceptor reads of a call and what
// it says back are what they are for a call the transcoder hands over.
func TestHandlerIsACallToTheChain(t *testing.T) {
	x := require.New(t)
	s := newStore(t, flob.NewMemStores(), Options{})
	tenant := newTenant()

	var (
		mu   sync.Mutex
		seen []string
	)
	look := func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		m, _ := grpc.Method(ctx)
		md, _ := metadata.FromIncomingContext(ctx)
		p, _ := peer.FromContext(ctx)
		a, _ := req.(*pdpb.Asset)
		mu.Lock()
		seen = append(seen, info.FullMethod, m, strings.Join(md.Get("authorization"), ","), string(md.Get("x-trace-bin")[0]),
			strings.Join(md.Get(":authority"), ","), p.Addr.Network(), a.GetRef().GetUrl(), a.GetRef().GetDigest())
		mu.Unlock()

		x.NoError(grpc.SetHeader(ctx, metadata.Pairs("set-cookie", "s=1; Path=/", "x-said-bin", "\x00\x01")))
		x.NoError(grpc.SetTrailer(ctx, metadata.Pairs("x-after", "yes")))
		if md.Get("x-refuse") != nil {
			return nil, status.Error(codes.PermissionDenied, "no")
		}

		return next(ctx, req)
	}
	srv := serve(t, s, chain(look, as(tenant, tenant)))
	host := strings.TrimPrefix(srv.URL, "http://")

	bin := base64.StdEncoding.EncodeToString([]byte("\x07"))
	res, b := do(t, http.MethodPost, srv.URL+"/assets/"+tenant.String(), strings.NewReader("x"), "Authorization", "Plain @a/b", "X-Trace-Bin", bin)
	x.Equal(http.StatusCreated, res.StatusCode, string(b))
	x.Equal("s=1; Path=/", res.Header.Get("Set-Cookie"))
	x.Equal(base64.RawStdEncoding.EncodeToString([]byte("\x00\x01")), res.Header.Get("X-Said-Bin"))
	x.Equal("yes", res.Header.Get("Trailer-X-After"))

	digest := string(flob.DigestFromBytes([]byte("x")))
	res, b = do(t, http.MethodGet, srv.URL+"/assets/"+tenant.String()+"/"+digest, nil, "Authorization", "Plain @a/b", "X-Trace-Bin", bin, "X-Refuse", "1")
	x.Equal(http.StatusForbidden, res.StatusCode)
	code, msg := refusal(t, b)
	x.Equal("permission_denied", code)
	x.Equal("no", msg)
	x.Equal("s=1; Path=/", res.Header.Get("Set-Cookie"), "a refusal carries what the chain said as much as an answer does")

	// The request names the namespace -- and for a download the digest --
	// so that an interceptor of the app's own can decide by either.
	x.Equal([]string{
		MethodUpload, MethodUpload, "Plain @a/b", "\x07", host, "tcp", "/assets/" + tenant.String(), "",
		MethodDownload, MethodDownload, "Plain @a/b", "\x07", host, "tcp", "/assets/" + tenant.String() + "/" + digest, digest,
	}, seen)
}

// TestHandlerMovesTheBytesAfterTheDeadline: the deadline a call is given is
// the chain's, and a file that takes longer to send is not cut by it.
//
// On both stores: the directory's reads the context it is handed as it writes,
// and memory's does not, so it is the first that would be cut.
func TestHandlerMovesTheBytesAfterTheDeadline(t *testing.T) {
	eachStores(t, func(t *testing.T, stores flob.Stores) {
		x := require.New(t)
		s := newStore(t, stores, Options{})
		tenant := newTenant()
		srv := serve(t, s, chain(grpcx.DeadlineUnary(50*time.Millisecond), as(tenant, tenant)))

		r, w := io.Pipe()
		go func() {
			for range 5 {
				time.Sleep(40 * time.Millisecond)
				_, _ = w.Write([]byte("slow "))
			}
			w.Close()
		}()

		res, b := do(t, http.MethodPost, srv.URL+"/assets/", r)
		x.Equal(http.StatusCreated, res.StatusCode, string(b))

		digest := string(flob.DigestFromBytes([]byte(strings.Repeat("slow ", 5))))
		_, err := s.Claim(t.Context(), tenant, ref(digest, 25))
		x.NoError(err, "the whole of it was kept")
	})
}

// TestHandlerAsksNothingOfTheNamespace: the handler does not hold the
// tenant in the path to the caller's -- that is the app's policy, or an
// interceptor's -- so it adds nothing to what the chain admitted. A digest the namespace does not hold is NotFound, in the
// words every such download is answered with.
func TestHandlerAsksNothingOfTheNamespace(t *testing.T) {
	x := require.New(t)
	s := newStore(t, flob.NewMemStores(), Options{})
	mine, other := newTenant(), newTenant()

	content := []byte("theirs")
	digest := upload(t, s, other, content)
	missing := string(flob.DigestFromBytes([]byte("nothing")))

	srv := serve(t, s, as(mine, mine))
	res, b := do(t, http.MethodGet, srv.URL+"/assets/"+other.String()+"/"+digest, nil)
	x.Equal(http.StatusOK, res.StatusCode, "the tenant in the path is the app's policy's to hold to the caller's")
	x.Equal(content, b)

	theirs, theirsBody := do(t, http.MethodGet, srv.URL+"/assets/"+other.String()+"/"+missing, nil)
	none, noneBody := do(t, http.MethodGet, srv.URL+"/assets/"+mine.String()+"/"+missing, nil)
	x.Equal(http.StatusNotFound, theirs.StatusCode)
	x.Equal(none.StatusCode, theirs.StatusCode)
	x.Equal(string(noneBody), string(theirsBody))
	code, msg := refusal(t, noneBody)
	x.Equal("not_found", code)
	x.Equal(status.Convert(errNotFound).Message(), msg)

	more := []byte("into another namespace")
	res, b = do(t, http.MethodPost, srv.URL+"/assets/"+other.String(), bytes.NewReader(more))
	x.Equal(http.StatusCreated, res.StatusCode, string(b))
	_, err := read(t, s, other, string(flob.DigestFromBytes(more)))
	x.NoError(err, "landed in the namespace the path named")
	_, err = read(t, s, mine, string(flob.DigestFromBytes(more)))
	x.Equal(codes.NotFound, status.Code(err), "and in no other")

	// A caller of no tenant names the one it means.
	srv = serve(t, s, as(pdid.Nil, mine))
	res, b = do(t, http.MethodPost, srv.URL+"/assets/", bytes.NewReader(content))
	x.Equal(http.StatusBadRequest, res.StatusCode)
	code, _ = refusal(t, b)
	x.Equal("failed_precondition", code)
	res, _ = do(t, http.MethodPost, srv.URL+"/assets/"+mine.String(), bytes.NewReader(content))
	x.Equal(http.StatusCreated, res.StatusCode)

	// And with no chain at all, there is nobody whose own tenant an upload
	// that names none could mean.
	srv = serve(t, s, nil)
	res, _ = do(t, http.MethodPost, srv.URL+"/assets/", bytes.NewReader(content))
	x.Equal(http.StatusBadRequest, res.StatusCode)
}

// signing is stores whose namespaces sign download URLs, as flob's S3 stores
// do: the URL names the namespace, the digest and the time it is good for,
// and a namespace that does not hold the digest signs nothing. `fail` makes
// every signature fail.
type signing struct {
	*flob.MemStores
	fail bool
}

func (s *signing) Use(id string) flob.Store {
	return signingStore{Store: s.MemStores.Use(id), id: id, fail: &s.fail}
}

type signingStore struct {
	flob.Store
	id   string
	fail *bool
}

func (s signingStore) PresignOpen(ctx context.Context, d flob.Digest, ttl time.Duration) (string, flob.Meta, error) {
	if *s.fail {
		return "", flob.Meta{}, errors.New("the bucket is away")
	}
	if _, err := s.Store.Stat(ctx, d); err != nil {
		return "", flob.Meta{}, err
	}
	return "https://bucket.example/" + s.id + "/" + string(d) + "?ttl=" + ttl.String(), flob.Meta{Digest: d}, nil
}

// TestHandlerRedirectsToWhatTheStoreSigned: an admitted GET of a store that
// signs URLs is a 307 to one, good for the store's RedirectTTL; a HEAD, a
// refused call and a failure to sign are not.
func TestHandlerRedirectsToWhatTheStoreSigned(t *testing.T) {
	x := require.New(t)
	stores := &signing{MemStores: flob.NewMemStores()}
	s := newStore(t, stores, Options{RedirectTTL: 90 * time.Second})
	tenant := newTenant()
	content := []byte("from the bucket")
	digest := upload(t, s, tenant, content)
	path := "/assets/" + tenant.String() + "/" + digest

	refuse := func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		if md, _ := metadata.FromIncomingContext(ctx); md.Get("x-refuse") != nil {
			return nil, status.Error(codes.PermissionDenied, "no")
		}
		return next(ctx, req)
	}
	srv := serve(t, s, chain(refuse, as(tenant, tenant)))
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(method string, h ...string) (*http.Response, []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+path, nil)
		x.NoError(err)
		for i := 0; i+1 < len(h); i += 2 {
			req.Header.Set(h[i], h[i+1])
		}
		res, err := client.Do(req)
		x.NoError(err)
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		x.NoError(err)
		return res, b
	}

	res, _ := get(http.MethodGet)
	x.Equal(http.StatusTemporaryRedirect, res.StatusCode)
	x.Equal("https://bucket.example/"+NamespaceOf(tenant)+"/"+digest+"?ttl=1m30s", res.Header.Get("Location"))
	x.Equal("no-store", res.Header.Get("Cache-Control"))

	res, b := get(http.MethodHead)
	x.Equal(http.StatusOK, res.StatusCode, "a HEAD is answered here")
	x.Empty(b)
	x.Equal("15", res.Header.Get("Content-Length"))

	res, b = get(http.MethodGet, "X-Refuse", "1")
	x.Equal(http.StatusForbidden, res.StatusCode, "a refused call is signed nothing")
	x.Empty(res.Header.Get("Location"))
	code, _ := refusal(t, b)
	x.Equal("permission_denied", code)

	res, _ = func() (*http.Response, []byte) {
		path = "/assets/" + tenant.String() + "/" + string(flob.DigestFromBytes([]byte("never")))
		defer func() { path = "/assets/" + tenant.String() + "/" + digest }()
		return get(http.MethodGet)
	}()
	x.Equal(http.StatusNotFound, res.StatusCode)
	x.Empty(res.Header.Get("Location"))

	stores.fail = true
	res, b = get(http.MethodGet)
	x.Equal(http.StatusOK, res.StatusCode, "a store that failed to sign is served from")
	x.Equal(content, b)
	x.Empty(res.Header.Get("Location"))

	x.Equal(DefaultRedirectTTL, newStore(t, stores, Options{}).redirect)
}

// TestHandlerIsClosedAsACallIs: a method the deployment closes is answered
// as a closed RPC is.
func TestHandlerIsClosedAsACallIs(t *testing.T) {
	s := newStore(t, flob.NewMemStores(), Options{})
	tenant := newTenant()
	srv := serve(t, s, chain(as(tenant, tenant), grpcx.ClosedUnary(func(m string) bool { return m == MethodUpload })))

	res, b := do(t, http.MethodPost, srv.URL+"/assets/", strings.NewReader("x"))
	require.Equal(t, http.StatusNotImplemented, res.StatusCode)
	code, msg := refusal(t, b)
	require.Equal(t, "unimplemented", code)
	require.Equal(t, status.Convert(grpcx.ErrClosed(MethodUpload)).Message(), msg)
}

func TestHandlerLogsAStoreFailureAndSaysNothingOfIt(t *testing.T) {
	x := require.New(t)
	s := newStore(t, broken{flob.NewMemStores()}, Options{})
	tenant := newTenant()

	var logged bytes.Buffer
	ctx := log.Into(context.Background(), slog.New(slog.NewTextHandler(&logged, nil)))
	mux := http.NewServeMux()
	NewHandler(ctx, s, as(tenant, tenant)).Mount(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	res, b := do(t, http.MethodGet, srv.URL+"/assets/"+tenant.String()+"/"+string(flob.DigestFromBytes([]byte("x"))), nil)
	x.Equal(http.StatusInternalServerError, res.StatusCode)
	code, msg := refusal(t, b)
	x.Equal("internal", code)
	x.Equal(storeFailed.Message(), msg)
	x.NotContains(string(b), "secret")
	x.Contains(logged.String(), "/srv/secret", "the cause is for the log")
}

// TestHandlerAnswersAPanicInTheTransfer: what panics after the chain has
// answered is a call's panic, logged and answered Internal.
func TestHandlerAnswersAPanicInTheTransfer(t *testing.T) {
	x := require.New(t)
	stores := flob.NewMemStores()
	s := newStore(t, seekless{stores}, Options{})
	tenant := newTenant()

	digest := upload(t, s, tenant, []byte("x"))
	_, err := s.Claim(t.Context(), tenant, ref(digest, 0))
	x.NoError(err)

	var logged bytes.Buffer
	ctx := log.Into(context.Background(), slog.New(slog.NewTextHandler(&logged, nil)))
	mux := http.NewServeMux()
	NewHandler(ctx, s, as(tenant, tenant)).Mount(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	res, b := do(t, http.MethodGet, srv.URL+"/assets/"+tenant.String()+"/"+digest, nil)
	x.Equal(http.StatusInternalServerError, res.StatusCode)
	code, msg := refusal(t, b)
	x.Equal("internal", code)
	x.Equal("internal error", msg)
	x.Contains(logged.String(), "panic")
	x.Contains(logged.String(), MethodDownload)
}

// seekless is stores whose files panic when one seeks in them.
type seekless struct{ *flob.MemStores }

func (s seekless) Use(id string) flob.Store { return seeklessStore{s.MemStores.Use(id)} }

type seeklessStore struct{ flob.Store }

func (s seeklessStore) Unwrap() flob.Store { return s.Store }

func (s seeklessStore) Open(ctx context.Context, d flob.Digest) (io.ReadSeekCloser, flob.Info, error) {
	r, info, err := s.Store.Open(ctx, d)
	if err != nil {
		return nil, nil, err
	}
	return panicky{r}, info, nil
}

type panicky struct{ io.ReadSeekCloser }

func (panicky) Seek(int64, int) (int64, error) { panic(errors.New("a seek that fails as a bug does")) }
