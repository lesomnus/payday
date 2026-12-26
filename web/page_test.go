package web_test

import (
	"bytes"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/web"
)

const (
	immutable = "public, max-age=31536000, immutable"

	theIndex = "<!doctype html><title>the page</title>"
)

// built is a page as a bundler leaves one.
var built = map[string]string{
	"index.html":              theIndex,
	"favicon.svg":             "<svg/>",
	"app.wasm":                "\x00asm",
	".well-known/thing":       "a dot-file",
	"docs/index.html":         "another page",
	"assets/main-1a2b.js":     "main()",
	"assets/deep/font.woff2":  "wOF2",
	"static/main-1a2b.js":     "main()",
	"assetsish/not-hashed.js": "main()",
}

// unseekable is a file system whose files only read, as a zip's do.
type unseekable struct{ fs.FS }

func (u unseekable) Open(name string) (fs.File, error) {
	f, err := u.FS.Open(name)
	if err != nil {
		return nil, err
	}

	return struct{ fs.File }{f}, nil
}

// each runs `f` on the built page in a directory, in memory with no
// modification times, as an `embed.FS` is, and on files that do not seek.
func each(t *testing.T, f func(t *testing.T, fsys fs.FS)) {
	m := fstest.MapFS{}
	dir := t.TempDir()
	for name, v := range built {
		m[name] = &fstest.MapFile{Data: []byte(v)}
		write(t, dir, name, v)
	}

	t.Run("memory", func(t *testing.T) { f(t, m) })
	t.Run("directory", func(t *testing.T) { f(t, os.DirFS(dir)) })
	t.Run("unseekable", func(t *testing.T) { f(t, unseekable{m}) })
}

func write(t *testing.T, dir, name, v string) {
	t.Helper()

	at := filepath.Join(dir, filepath.FromSlash(name))
	require.NoError(t, os.MkdirAll(filepath.Dir(at), 0o755))
	require.NoError(t, os.WriteFile(at, []byte(v), 0o644))
}

// ask is one request to the handler, with the path as it is written and none
// of the cleaning a mux or a client does first.
func ask(t *testing.T, h http.Handler, method, at string, headers ...string) *httptest.ResponseRecorder {
	t.Helper()

	r := httptest.NewRequest(method, "/", nil)
	u, err := url.ParseRequestURI(at)
	require.NoError(t, err)
	r.URL = u
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}

	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	return w
}

func TestAPagesFilesAreKeptByTheirNames(t *testing.T) {
	each(t, func(t *testing.T, fsys fs.FS) {
		h := web.Page(fsys)

		for _, tc := range []struct {
			at, body, cache, kind string
		}{
			{"/assets/main-1a2b.js", "main()", immutable, "text/javascript; charset=utf-8"},
			{"/assets/deep/font.woff2", "wOF2", immutable, ""},
			{"/", theIndex, "no-cache", "text/html; charset=utf-8"},
			{"/index.html", theIndex, "no-cache", "text/html; charset=utf-8"},
			{"/favicon.svg", "<svg/>", "no-cache", "image/svg+xml"},
			{"/app.wasm", "\x00asm", "no-cache", "application/wasm"},
			{"/.well-known/thing", "a dot-file", "no-cache", ""},
			{"/docs/index.html", "another page", "no-cache", ""},

			// Not under the directory, only named like it.
			{"/assetsish/not-hashed.js", "main()", "no-cache", ""},
		} {
			t.Run(tc.at, func(t *testing.T) {
				x := require.New(t)

				w := ask(t, h, http.MethodGet, tc.at)
				x.Equal(http.StatusOK, w.Code)
				x.Equal(tc.body, w.Body.String())
				x.Equal(tc.cache, w.Header().Get("Cache-Control"))
				x.Equal("nosniff", w.Header().Get("X-Content-Type-Options"))
				x.NotEmpty(w.Header().Get("ETag"))
				x.Empty(w.Header().Get("Last-Modified"))
				x.Empty(w.Header().Get("Cross-Origin-Embedder-Policy"))
				if tc.kind != "" {
					x.Equal(tc.kind, w.Header().Get("Content-Type"))
				}

				head := ask(t, h, http.MethodHead, tc.at)
				x.Equal(http.StatusOK, head.Code)
				x.Empty(head.Body.String())
				x.Equal(w.Header(), head.Header())
			})
		}
	})
}

func TestAPathThatIsNoFileIsThePages(t *testing.T) {
	each(t, func(t *testing.T, fsys fs.FS) {
		h := web.Page(fsys)

		for _, at := range []string{
			"/robots/42",
			"/robots/",
			"/foo.bar/baz.js",
			"/index.html/more",
			"/favicon.svg/",

			// Directories, none of them listed and none with a page of its own.
			"/docs", "/docs/", "/assets", "/assets/", "/.well-known/",

			// Out of the asset directory again before it is looked at.
			"/assets/../robots",
		} {
			t.Run(at, func(t *testing.T) {
				x := require.New(t)

				w := ask(t, h, http.MethodGet, at)
				x.Equal(http.StatusOK, w.Code)
				x.Equal(theIndex, w.Body.String())
				x.Equal("no-cache", w.Header().Get("Cache-Control"))
				x.Equal("text/html; charset=utf-8", w.Header().Get("Content-Type"))
			})
		}

		for _, at := range []string{
			"/assets/main-0000.js",
			"/assets/deep",
			"/assets/deep/",
			"/assets/main-1a2b.js/",
			"/assets%2Fmain-0000.js",
			"/robots/../assets/main-0000.js",
		} {
			t.Run(at, func(t *testing.T) {
				x := require.New(t)

				w := ask(t, h, http.MethodGet, at)
				x.Equal(http.StatusNotFound, w.Code)
				x.NotContains(w.Body.String(), "main-1a2b")
				x.NotContains(w.Body.String(), "<")
				x.Equal("no-cache", w.Header().Get("Cache-Control"))
				x.Equal("nosniff", w.Header().Get("X-Content-Type-Options"))
			})
		}
	})
}

// TestAPathDoesNotLeaveThePage: a file beside the build is there to be found,
// and no spelling of the way to it finds it.
func TestAPathDoesNotLeaveThePage(t *testing.T) {
	x := require.New(t)

	dir := t.TempDir()
	write(t, dir, "secret", "the secret")
	write(t, dir, "dist/index.html", theIndex)
	write(t, dir, "dist/assets/main.js", "main()")
	h := web.Page(os.DirFS(filepath.Join(dir, "dist")))

	for _, at := range []string{
		"/../secret",
		"/assets/../../secret",
		"/..%2fsecret",
		"/%2e%2e/secret",
		"/%2e%2e%2fsecret",
		"/..%5csecret",
		"//../secret",
		"/secret%00",
		"/%2f..%2f..%2fsecret",
	} {
		w := ask(t, h, http.MethodGet, at)
		x.Equal(http.StatusOK, w.Code, at)
		x.Equal(theIndex, w.Body.String(), at)
	}

	// And an encoded slash is a slash, so the file it names is the file.
	w := ask(t, h, http.MethodGet, "/assets%2Fmain.js")
	x.Equal("main()", w.Body.String())
	x.Equal(immutable, w.Header().Get("Cache-Control"))
}

func TestAPageTheBrowserHasIsNotSentAgain(t *testing.T) {
	each(t, func(t *testing.T, fsys fs.FS) {
		x := require.New(t)
		h := web.Page(fsys)

		etag := ask(t, h, http.MethodGet, "/").Header().Get("ETag")
		x.NotEqual(etag, ask(t, h, http.MethodGet, "/favicon.svg").Header().Get("ETag"))

		// A route of the page's is the index, and so is its ETag. A proxy that
		// compresses weakens it, and it is still the one.
		for _, v := range []string{etag, "W/" + etag, `"other", ` + etag} {
			w := ask(t, h, http.MethodGet, "/robots/42", "If-None-Match", v)
			x.Equal(http.StatusNotModified, w.Code)
			x.Empty(w.Body.String())
			x.Equal(etag, w.Header().Get("ETag"))
			x.Equal("no-cache", w.Header().Get("Cache-Control"))
		}

		x.Equal(http.StatusOK, ask(t, h, http.MethodGet, "/", "If-None-Match", `"other"`).Code)

		w := ask(t, h, http.MethodGet, "/assets/main-1a2b.js", "Range", "bytes=0-3")
		x.Equal(http.StatusPartialContent, w.Code)
		x.Equal("main", w.Body.String())
	})
}

// TestAPageBuiltAgainIsServed: of the same size and at the same time, which is
// what an index naming other bundles is where a build sets every time to one.
func TestAPageBuiltAgainIsServed(t *testing.T) {
	x := require.New(t)

	dir := t.TempDir()
	at := time.Unix(1, 0)
	put := func(v string) {
		write(t, dir, "index.html", v)
		x.NoError(os.Chtimes(filepath.Join(dir, "index.html"), at, at))
	}
	h := web.Page(os.DirFS(dir))

	put("main-1111.js")
	etag := ask(t, h, http.MethodGet, "/").Header().Get("ETag")
	x.Equal(http.StatusNotModified, ask(t, h, http.MethodGet, "/", "If-None-Match", etag).Code)

	put("main-2222.js")
	w := ask(t, h, http.MethodGet, "/", "If-None-Match", etag)
	x.Equal(http.StatusOK, w.Code)
	x.Equal("main-2222.js", w.Body.String())
	x.NotEqual(etag, w.Header().Get("ETag"))
}

// TestAPageNotBuiltIsSaid, on the log once and to whoever asks, and is served
// once it is there. Not parallel: the log is the process's.
func TestAPageNotBuiltIsSaid(t *testing.T) {
	x := require.New(t)

	said := &bytes.Buffer{}
	was := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(said, nil)))
	defer slog.SetDefault(was)

	dir := filepath.Join(t.TempDir(), "dist")
	h := web.Page(os.DirFS(dir))

	for _, at := range []string{"/", "/robots/42"} {
		w := ask(t, h, http.MethodGet, at)
		x.Equal(http.StatusServiceUnavailable, w.Code)
		x.Equal("the page is not built: there is no index.html where this server looks for it\n", w.Body.String())
		x.Equal("no-cache", w.Header().Get("Cache-Control"))
		x.NotContains(w.Body.String(), dir)
	}
	x.Equal(1, bytes.Count(said.Bytes(), []byte("\n")), said.String())
	x.Contains(said.String(), "level=WARN")

	write(t, dir, "index.html", theIndex)
	x.Equal(theIndex, ask(t, h, http.MethodGet, "/").Body.String())

	said.Reset()
	web.Page(os.DirFS(dir))
	x.Empty(said.String())
}

func TestWhatACallerSetIsKept(t *testing.T) {
	x := require.New(t)

	p := web.Page(fstest.MapFS{"index.html": {Data: []byte(theIndex)}})
	w := ask(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'self'")
		p.ServeHTTP(w, r)
	}), http.MethodGet, "/")

	x.Equal(http.StatusOK, w.Code)
	x.Equal([]string{"no-store"}, w.Header().Values("Cache-Control"))
	x.Equal("default-src 'self'", w.Header().Get("Content-Security-Policy"))
}

func TestThePagesOptions(t *testing.T) {
	each(t, func(t *testing.T, fsys fs.FS) {
		x := require.New(t)

		for _, dir := range []string{"static", "/static/", "./static"} {
			h := web.Page(fsys, web.PageAssets(dir))
			x.Equal(immutable, ask(t, h, http.MethodGet, "/static/main-1a2b.js").Header().Get("Cache-Control"))
			x.Equal(http.StatusNotFound, ask(t, h, http.MethodGet, "/static/none.js").Code)
			x.Equal("no-cache", ask(t, h, http.MethodGet, "/assets/main-1a2b.js").Header().Get("Cache-Control"))
			x.Equal(theIndex, ask(t, h, http.MethodGet, "/assets/none.js").Body.String())
		}

		h := web.Page(fsys, web.PageAssets(""))
		x.Equal("no-cache", ask(t, h, http.MethodGet, "/assets/main-1a2b.js").Header().Get("Cache-Control"))
		x.Equal(theIndex, ask(t, h, http.MethodGet, "/assets/none.js").Body.String())

		h = web.Page(fsys, web.PageIsolated())
		for _, at := range []string{"/", "/assets/main-1a2b.js", "/assets/none.js"} {
			w := ask(t, h, http.MethodGet, at)
			x.Equal("same-origin", w.Header().Get("Cross-Origin-Opener-Policy"), at)
			x.Equal("require-corp", w.Header().Get("Cross-Origin-Embedder-Policy"), at)
		}
	})
}

// TestAPageIsMountedBesideTheRest: at `/`, beside pprof's routes, which name no
// method, and the app's own; and a call to a service this server does not have
// still reads its refusal as JSON.
func TestAPageIsMountedBesideTheRest(t *testing.T) {
	x := require.New(t)

	g := grpc.NewServer()
	healthpb.RegisterHealthServer(g, health.NewServer())

	m, err := web.New(config.ServerConfig{Http: config.HttpConfig{AllowWeb: true, AllowPprof: true}}, g)
	x.NoError(err)
	m.HandleFunc("GET /session", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	m.Handle("/", web.Page(fstest.MapFS{"index.html": {Data: []byte(theIndex)}}))

	s := httptest.NewServer(m)
	defer s.Close()

	do := func(method, at string) (*http.Response, string) {
		r, err := http.NewRequestWithContext(t.Context(), method, s.URL+at, nil)
		x.NoError(err)
		if method == http.MethodPost {
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Connect-Protocol-Version", "1")
		}
		res, err := http.DefaultClient.Do(r)
		x.NoError(err)
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		x.NoError(err)

		return res, string(b)
	}

	res, body := do(http.MethodGet, "/robots/42")
	x.Equal(http.StatusOK, res.StatusCode)
	x.Equal(theIndex, body)

	res, _ = do(http.MethodGet, "/session")
	x.Equal(http.StatusNoContent, res.StatusCode)

	res, body = do(http.MethodGet, "/debug/pprof/cmdline")
	x.Equal(http.StatusOK, res.StatusCode)
	x.NotEqual(theIndex, body)

	res, body = do(http.MethodPost, "/app.NoService/Get")
	x.Equal(http.StatusMethodNotAllowed, res.StatusCode)
	x.Equal("GET, HEAD", res.Header.Get("Allow"))
	x.JSONEq(`{"code":"unimplemented","message":"/app.NoService/Get does not take POST; it takes GET, HEAD"}`, body)
}
