package asset

import (
	"bytes"
	"context"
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
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
)

// askBody is an ask for `content`: its digest and size, as JSON.
func askBody(content []byte) string {
	return askOf(string(flob.DigestFromBytes(content)), int64(len(content)))
}

func askOf(digest string, size int64) string {
	b, err := json.Marshal(map[string]any{"ref": map[string]any{"digest": digest, "size": size}})
	if err != nil {
		panic(err)
	}
	return string(b)
}

// answered is an answer to an ask, read as a client reads it.
type answered struct {
	Asset  *json.RawMessage `json:"asset"`
	Upload *struct {
		Method  string            `json:"method"`
		URL     string            `json:"url"`
		Headers map[string]string `json:"headers"`
		Expires string            `json:"expires"`
	} `json:"upload"`
}

// ask is a POST of an ask to `path`, and its answer.
func ask(t *testing.T, srv string, path, body string, h ...string) (*http.Response, answered, []byte) {
	t.Helper()
	res, b := do(t, http.MethodPost, srv+path, strings.NewReader(body), append([]string{"Content-Type", "application/json"}, h...)...)
	var a answered
	if res.StatusCode == http.StatusOK {
		require.Equal(t, "application/json", res.Header.Get("Content-Type"))
		require.NoError(t, json.Unmarshal(b, &a), string(b))
		require.True(t, (a.Asset == nil) != (a.Upload == nil), "one of the two: %s", b)
	}
	return res, a, b
}

// TestAnAskOfAStoreThatSignsNothing: memory and a directory sign no upload,
// so a file they hold nowhere is sent to this server's own upload path, with
// the identifier in it whatever the ask's path named; and one they hold --
// in the namespace or the pool -- is nothing to send.
func TestAnAskOfAStoreThatSignsNothing(t *testing.T) {
	eachStores(t, func(t *testing.T, stores flob.Stores) {
		x := require.New(t)
		s := newStore(t, stores, Options{})
		mine, other := newTenant(), newTenant()
		srv := serve(t, s, as(mine, mine))
		content := []byte("asked about")

		for _, p := range []string{"/assets/", "/assets", "/assets/_", "/assets/" + mine.String()} {
			res, a, b := ask(t, srv.URL, p, askBody(content))
			x.Equal(http.StatusOK, res.StatusCode, "%s: %s", p, b)
			x.NotNil(a.Upload, p)
			x.Equal(http.MethodPost, a.Upload.Method)
			x.Equal("/assets/"+mine.String(), a.Upload.URL, "the identifier, whatever the path said")
			x.Empty(a.Upload.Headers)
			x.Empty(a.Upload.Expires)
			x.Equal("no-store", res.Header.Get("Cache-Control"))
		}

		// Sent where it was told, as the bytes always were.
		res, b := do(t, http.MethodPost, srv.URL+"/assets/"+mine.String(), bytes.NewReader(content))
		x.Equal(http.StatusCreated, res.StatusCode, string(b))

		res, a, b := ask(t, srv.URL, "/assets/", askBody(content))
		x.Equal(http.StatusOK, res.StatusCode, string(b))
		x.JSONEq(`{"asset":{"ref":{"digest":"`+string(flob.DigestFromBytes(content))+`","size":"11"}}}`, string(b), "nothing to send")

		res, _, b = ask(t, srv.URL, "/assets/", askOf(string(flob.DigestFromBytes(content)), 12))
		x.Equal(http.StatusBadRequest, res.StatusCode, string(b))
		code, msg := refusal(t, b)
		x.Equal("invalid_argument", code)
		x.Contains(msg, "ref.size")

		// Held by another tenant's namespace: in the pool, and taken from
		// there into the namespace the ask is for.
		theirs := []byte("theirs, asked about")
		d := upload(t, s, other, theirs)
		_, err := read(t, s, mine, d)
		x.Equal(codes.NotFound, status.Code(err))
		res, a, b = ask(t, srv.URL, "/assets/", askBody(theirs))
		x.Equal(http.StatusOK, res.StatusCode, string(b))
		x.NotNil(a.Asset, string(b))
		v, err := read(t, s, mine, d)
		x.NoError(err, "taken into the namespace")
		x.Equal(theirs, v)
	})
}

// TestAnAskIsHeldToTheLimit: the size an ask says is held to the upload
// limit, 413 as the bytes are, before the chain is asked anything; and a body
// that is not an ask is refused, not kept.
func TestAnAskIsHeldToTheLimit(t *testing.T) {
	x := require.New(t)
	stores := &presigning{MemStores: flob.NewMemStores()}
	s := newStore(t, stores, Options{UploadLimit: 8})
	tenant := newTenant()
	called := 0
	count := func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		called++
		return next(ctx, req)
	}
	srv := serve(t, s, chain(count, as(tenant, tenant)))

	res, _, b := ask(t, srv.URL, "/assets/", askOf(string(flob.DigestFromBytes([]byte("nine byte"))), 9))
	x.Equal(http.StatusRequestEntityTooLarge, res.StatusCode, string(b))
	code, msg := refusal(t, b)
	x.Equal("resource_exhausted", code)
	x.Contains(msg, "8 bytes")
	x.Zero(called, "refused before the chain")

	res, a, b := ask(t, srv.URL, "/assets/", askOf(string(flob.DigestFromBytes([]byte("eight by"))), 8))
	x.Equal(http.StatusOK, res.StatusCode, string(b))
	x.Equal(http.MethodPut, a.Upload.Method, "exactly the limit is signed")
	x.Equal(1, called)

	for _, body := range []string{
		``,
		`{}`,
		`{"embedded": "eA=="}`,
		`{"ref": {"digest": "sha256:00", "size": "1"}}`,
		`{"ref": {"digest": "` + string(flob.DigestFromBytes([]byte("x"))) + `", "size": "-1"}}`,
		`{"ref": {"digest": "` + string(flob.DigestFromBytes([]byte("x"))) + `", "size": "1", "url": "/elsewhere"}}`,
		`{"ref": {"digest": "` + string(flob.DigestFromBytes([]byte("x"))) + `", "size": "1"}, "mystery": 1}`,
		`{"ref": ` + strings.Repeat(" ", maxAsk) + `{}}`,
	} {
		res, _, b := ask(t, srv.URL, "/assets/", body)
		x.Equal(http.StatusBadRequest, res.StatusCode, "%s: %s", body, b)
		code, _ := refusal(t, b)
		x.Equal("invalid_argument", code, body)
	}
	x.Equal(1, called, "none of them reached the chain")
	x.Empty(namespaces(t, stores.MemStores), "nor was kept")
}

// presigning is stores whose namespaces sign uploads, as flob's S3 stores
// do, over a memory pool: the URL names the digest, the size and the time it
// is good for. `fail` makes every signature fail, and `unavailable` makes
// each one [flob.ErrPresignUnavailable].
type presigning struct {
	*flob.MemStores

	mu          sync.Mutex
	fail        bool
	unavailable bool
	signed      int
}

func (s *presigning) Use(id string) flob.Store {
	return presigningStore{Store: s.MemStores.Use(id), of: s}
}

type presigningStore struct {
	flob.Store
	of *presigning
}

// Unwrap is what has flob find the memory store's [flob.PoolLinker] beneath
// this one, as it finds an S3 store's.
func (s presigningStore) Unwrap() flob.Store { return s.Store }

func (s presigningStore) PresignAdd(ctx context.Context, d flob.Digest, size int64, ttl time.Duration) (flob.PresignedUpload, error) {
	s.of.mu.Lock()
	defer s.of.mu.Unlock()
	switch {
	case s.of.fail:
		return flob.PresignedUpload{}, errors.New("the bucket is away")
	case s.of.unavailable:
		return flob.PresignedUpload{}, flob.ErrPresignUnavailable
	}
	s.of.signed++

	h := http.Header{}
	h.Set("Content-Length", "1")
	h.Set("X-Amz-Checksum-Sha256", "c3VtCg==")
	return flob.PresignedUpload{Method: http.MethodPut, URL: "https://bucket.example/blob/" + string(d) + "?ttl=" + ttl.String(), Header: h}, nil
}

// TestAnAskOfAStoreThatSignsUploads: a file the store holds nowhere is sent
// straight to it, by the request it signed, good for UploadTTL; one it holds
// is nothing to send and signs nothing; and a store that will not sign, or
// failed to, sends the client to this server's own upload path -- the second
// logged.
func TestAnAskOfAStoreThatSignsUploads(t *testing.T) {
	x := require.New(t)
	stores := &presigning{MemStores: flob.NewMemStores()}
	s := newStore(t, stores, Options{UploadTTL: 40 * time.Second})
	tenant, other := newTenant(), newTenant()
	srv := serve(t, s, as(tenant, tenant))
	content := []byte("to the bucket")
	digest := string(flob.DigestFromBytes(content))

	before := time.Now()
	res, a, b := ask(t, srv.URL, "/assets/_", askBody(content))
	x.Equal(http.StatusOK, res.StatusCode, string(b))
	x.Equal(http.MethodPut, a.Upload.Method)
	x.Equal("https://bucket.example/blob/"+digest+"?ttl=40s", a.Upload.URL)
	x.Equal(map[string]string{"content-length": "1", "x-amz-checksum-sha256": "c3VtCg=="}, a.Upload.Headers)
	expires, err := time.Parse(time.RFC3339, a.Upload.Expires)
	x.NoError(err)
	x.WithinRange(expires, before.Add(40*time.Second).Truncate(time.Second), time.Now().Add(40*time.Second))
	_, err = read(t, s, tenant, digest)
	x.Equal(codes.NotFound, status.Code(err), "nothing is in the namespace until a claim")

	// In the pool: nothing to send, and nothing signed.
	upload(t, s, other, content)
	stores.signed = 0
	res, a, b = ask(t, srv.URL, "/assets/", askBody(content))
	x.Equal(http.StatusOK, res.StatusCode, string(b))
	x.NotNil(a.Asset, string(b))
	x.Zero(stores.signed)

	more := []byte("not signed")
	stores.unavailable = true
	res, a, b = ask(t, srv.URL, "/assets/", askBody(more))
	x.Equal(http.StatusOK, res.StatusCode, string(b))
	x.Equal(http.MethodPost, a.Upload.Method)
	x.Equal("/assets/"+tenant.String(), a.Upload.URL)

	var logged bytes.Buffer
	ctx := log.Into(context.Background(), slog.New(slog.NewTextHandler(&logged, nil)))
	stores.unavailable, stores.fail = false, true
	mux := http.NewServeMux()
	NewHandler(ctx, s, as(tenant, tenant)).Mount(mux)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "/assets/", strings.NewReader(askBody(more)))
	x.NoError(err)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	x.Equal(http.StatusOK, w.Code, w.Body.String())
	x.Contains(w.Body.String(), `"url":"/assets/`+tenant.String()+`"`)
	x.Contains(logged.String(), "did not sign an upload")
	x.NotContains(w.Body.String(), "away")
}

// TestADownloadToldWhereTheFileIs: a GET that accepts JSON alone is answered
// with the URL a signing store signed, rather than redirected to it, so that
// the client sends the bucket nothing of its own; any other GET is answered
// as before, and a store that signs nothing answers with the bytes.
func TestADownloadToldWhereTheFileIs(t *testing.T) {
	x := require.New(t)
	stores := &signing{MemStores: flob.NewMemStores()}
	s := newStore(t, stores, Options{RedirectTTL: 90 * time.Second})
	tenant := newTenant()
	content := []byte("from the bucket")
	digest := upload(t, s, tenant, content)
	srv := serve(t, s, as(tenant, tenant))
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(url string, h ...string) (*http.Response, []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
		x.NoError(err)
		for i := 0; i+1 < len(h); i += 2 {
			req.Header.Add(h[i], h[i+1])
		}
		res, err := client.Do(req)
		x.NoError(err)
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		x.NoError(err)
		return res, b
	}

	before := time.Now()
	res, b := get(srv.URL+"/assets/"+tenant.String()+"/"+digest, "Accept", "application/json")
	x.Equal(http.StatusOK, res.StatusCode, string(b))
	x.Equal("application/json", res.Header.Get("Content-Type"))
	x.Equal("no-store", res.Header.Get("Cache-Control"))
	x.Equal("Accept", res.Header.Get("Vary"))
	var loc struct {
		URL     string `json:"url"`
		Expires string `json:"expires"`
	}
	x.NoError(json.Unmarshal(b, &loc))
	x.Equal("https://bucket.example/"+NamespaceOf(tenant)+"/"+digest+"?ttl=1m30s", loc.URL)
	expires, err := time.Parse(time.RFC3339, loc.Expires)
	x.NoError(err)
	x.WithinRange(expires, before.Add(90*time.Second).Truncate(time.Second), time.Now().Add(90*time.Second))

	for _, accept := range [][]string{
		nil,
		{"Accept", "*/*"},
		{"Accept", "application/json, text/plain, */*"},
		{"Accept", "application/json", "Accept", "image/*"},
		{"Accept", "image/avif,image/webp,*/*"},
	} {
		res, _ := get(srv.URL+"/assets/"+tenant.String()+"/"+digest, accept...)
		x.Equal(http.StatusTemporaryRedirect, res.StatusCode, "%v", accept)
	}

	// A store that signs nothing: the bytes, which the client tells from a
	// location by their type.
	plainSrv := serve(t, newStore(t, stores.MemStores, Options{}), as(tenant, tenant))
	res, b = get(plainSrv.URL+"/assets/"+tenant.String()+"/"+digest, "Accept", "application/json")
	x.Equal(http.StatusOK, res.StatusCode)
	x.Equal("application/octet-stream", res.Header.Get("Content-Type"))
	x.Equal(content, b)

	// And one that failed to: the bytes too.
	stores.fail = true
	res, b = get(srv.URL+"/assets/"+tenant.String()+"/"+digest, "Accept", "application/json")
	x.Equal(http.StatusOK, res.StatusCode)
	x.Equal("application/octet-stream", res.Header.Get("Content-Type"))
	x.Equal(content, b)
}

// aliases is a lookup of the tenants `byAlias` names, as an app's
// `Tenant().Get` by alias answers: NotFound for an alias of nobody. It counts
// the lookups.
type aliases struct {
	byAlias map[string]pdid.Id
	asked   []string
}

func (a *aliases) resolve(_ context.Context, alias string) (pdid.Id, error) {
	a.asked = append(a.asked, alias)
	id, ok := a.byAlias[alias]
	if !ok {
		return pdid.Nil, status.Error(codes.NotFound, "Tenant not found: \""+alias+"\"")
	}
	return id, nil
}

func serveWith(t *testing.T, s *Store, icp grpc.UnaryServerInterceptor, opts ...HandlerOption) string {
	t.Helper()
	mux := http.NewServeMux()
	NewHandler(context.Background(), s, icp, opts...).Mount(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	return srv.URL
}

// TestANameIsSpelledThreeWays: a tenant in a path is its identifier, `_` for
// the caller's own and `@alias` for the tenant of that alias, each for an
// upload, an ask and a download; resolved inside the chain, after it
// admitted the call; and every URL written in an answer holds the identifier.
func TestANameIsSpelledThreeWays(t *testing.T) {
	x := require.New(t)
	s := newStore(t, flob.NewMemStores(), Options{})
	mine, theirs := newTenant(), newTenant()
	names := &aliases{byAlias: map[string]pdid.Id{"acme": theirs}}

	var (
		mu   sync.Mutex
		seen []string
	)
	refuse := func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		mu.Lock()
		seen = append(seen, req.(*pdpb.Asset).GetRef().GetUrl())
		mu.Unlock()
		if md, _ := metadata.FromIncomingContext(ctx); md.Get("x-refuse") != nil {
			return nil, status.Error(codes.PermissionDenied, "no")
		}
		res, err := next(ctx, req)
		if a, ok := res.(*pdpb.Asset); ok && err == nil && a.GetRef().GetUrl() != "" {
			mu.Lock()
			seen = append(seen, "answered "+a.GetRef().GetUrl())
			mu.Unlock()
		}
		return res, err
	}
	srv := serveWith(t, s, chain(refuse, as(mine, mine)), WithAliases(names.resolve))

	content := []byte("by name")
	digest := string(flob.DigestFromBytes(content))

	// An upload to `@acme` lands in its tenant's namespace, and one to `_`
	// in the caller's.
	res, b := do(t, http.MethodPost, srv+"/assets/@acme", bytes.NewReader(content))
	x.Equal(http.StatusCreated, res.StatusCode, string(b))
	_, err := read(t, s, theirs, digest)
	x.NoError(err)
	res, b = do(t, http.MethodPost, srv+"/assets/_", bytes.NewReader(content))
	x.Equal(http.StatusCreated, res.StatusCode, string(b))
	_, err = read(t, s, mine, digest)
	x.NoError(err)

	// Downloaded by each.
	for _, p := range []string{"@acme/" + digest, theirs.String() + "/" + digest, "_/" + digest, mine.String() + "/" + digest} {
		res, b = do(t, http.MethodGet, srv+"/assets/"+p, nil)
		x.Equal(http.StatusOK, res.StatusCode, "%s: %s", p, b)
		x.Equal(content, b)
	}

	// The chain saw the path as sent, and the answer with the identifier.
	mu.Lock()
	x.Contains(seen, "/assets/@acme/"+digest)
	x.Contains(seen, "answered /assets/"+theirs.String()+"/"+digest)
	x.Contains(seen, "answered /assets/"+mine.String()+"/"+digest)
	for _, v := range seen {
		x.NotContains(v, "answered /assets/@", "an alias in a URL the server wrote")
		x.NotContains(v, "answered /assets/_", "`_` in a URL the server wrote")
	}
	mu.Unlock()

	// An ask's answer names the identifier.
	other := []byte("asked by alias")
	res, a, b := ask(t, srv, "/assets/@acme", askBody(other))
	x.Equal(http.StatusOK, res.StatusCode, string(b))
	x.Equal("/assets/"+theirs.String(), a.Upload.URL)

	// An alias of nobody is a digest that is not there, in the same words.
	missing := string(flob.DigestFromBytes([]byte("nowhere")))
	none, noneBody := do(t, http.MethodGet, srv+"/assets/"+mine.String()+"/"+missing, nil)
	nobody, nobodyBody := do(t, http.MethodGet, srv+"/assets/@nobody/"+digest, nil)
	x.Equal(http.StatusNotFound, nobody.StatusCode)
	x.Equal(none.StatusCode, nobody.StatusCode)
	x.Equal(string(noneBody), string(nobodyBody))
	res, b = do(t, http.MethodPost, srv+"/assets/@nobody", bytes.NewReader(content))
	x.Equal(http.StatusNotFound, res.StatusCode, string(b))

	// Looked up only for a call the chain admitted.
	names.asked = nil
	res, _ = do(t, http.MethodGet, srv+"/assets/@acme/"+digest, nil, "X-Refuse", "1")
	x.Equal(http.StatusForbidden, res.StatusCode)
	res, _ = do(t, http.MethodPost, srv+"/assets/@acme", bytes.NewReader(content), "X-Refuse", "1")
	x.Equal(http.StatusForbidden, res.StatusCode)
	x.Empty(names.asked, "an alias looked up for a call the chain refused")

	// `_` is the caller's own, which only the chain knows: with no caller,
	// it is nobody's.
	bare := serveWith(t, s, nil, WithAliases(names.resolve))
	for _, m := range []string{http.MethodGet, http.MethodPost} {
		p := "/assets/_"
		if m == http.MethodGet {
			p += "/" + digest
		}
		res, b = do(t, m, bare+p, bytes.NewReader(content))
		x.Equal(http.StatusBadRequest, res.StatusCode, "%s %s: %s", m, p, b)
		code, _ := refusal(t, b)
		x.Equal("failed_precondition", code)
	}
	res, _, b = ask(t, bare, "/assets/_", askBody(content))
	x.Equal(http.StatusBadRequest, res.StatusCode, string(b))

	// And without a lookup, `@alias` is no route.
	plain := serveWith(t, s, as(mine, mine))
	res, b = do(t, http.MethodGet, plain+"/assets/@acme/"+digest, nil)
	x.Equal(http.StatusNotFound, res.StatusCode)
	code, _ := refusal(t, b)
	x.Equal("unimplemented", code)
}
