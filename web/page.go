package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"time"
)

// PageOption is something [Page] is told.
type PageOption func(*page)

// PageAssets is the directory of the build whose files are named by a digest
// of their content, for a build that does not call it `assets` as Vite does.
// It is a path in the build, `static` or `_app/immutable`; empty is none, and
// then no file is kept without asking.
func PageAssets(dir string) PageOption {
	return func(p *page) { p.assets = strings.TrimPrefix(path.Clean("/"+dir), "/") }
}

// PageIsolated serves the page cross-origin isolated, which one that runs the
// sandbox needs: `Cross-Origin-Opener-Policy: same-origin` and
// `Cross-Origin-Embedder-Policy: require-corp`, on every answer, since a
// worker's script needs the second as the page does. It is not the default
// because such a page can no longer show what another origin serves without
// that origin's leave.
func PageIsolated() PageOption {
	return func(p *page) { p.isolated = true }
}

// Page serves a built single-page app: what `npm run build` left in `dist`, as
// an [embed.FS] or an [os.DirFS].
//
//	h.Handle("/", web.Page(os.DirFS("ts/dist")))
//
// Mount it at `/` and not at `GET /`, which [http.ServeMux] refuses beside a
// route that names a longer path and no method, as pprof's do.
//
// # What a path is answered with
//
//   - A regular file, with that file.
//   - Nothing by that name under the asset directory ([PageAssets]), with 404:
//     a script answered with HTML would hide that its bundle is gone. So the
//     page's own router cannot have a route under that directory.
//   - Any other path, a directory and one that ends in `/` among them, with
//     `index.html`, since the path is the page's router's. Nothing is listed.
//
// Everything in `fsys` is served to whoever asks, a file whose name begins with
// a dot too: hand over the build and not the project. A path cannot name what
// is outside `fsys`, but [os.DirFS] follows a symbolic link that leads there.
//
// A method other than GET and HEAD is 405, written as [Mux] writes its own.
//
// # What a browser keeps
//
// A file under the asset directory is `immutable` for a year, because its name
// changes with its content. Everything else is `no-cache`, the index and a
// `favicon.svg` alike: kept, and asked about before each use. With no header
// at all a browser guesses how long to keep a file, and draws yesterday's page
// after a deploy. A `Cache-Control` already on the response is kept instead.
//
// What it asks with is an ETag, a digest of the content made **for each
// request** and remembered nowhere, so a directory built again under a running
// server is served as it now is. A digest kept by size and modification time
// would not do: an index naming other bundles is often the same size, and a
// build may set every time to one value. The cost is reading a file once more
// for a request, which for a page's files is little. There is no
// `Last-Modified`, for the same reason and because an embedded file has none.
//
// # When there is no page
//
// With no `index.html` in `fsys`, what would be answered with it is 503 and one
// sentence. It is looked for on each request, so a page built after the server
// started is served; that it is missing at the start is said on the log once.
//
// # What is the app's
//
// Content-Security-Policy, framing and Referrer-Policy, which depend on what the
// page loads and who may embed it: set them on the response in a handler around
// this one. Compression is a proxy's; a `.br` or `.gz` beside a file is a file
// like any other and is not chosen for a request that would take it. One
// handler serves one page, and renders nothing.
func Page(fsys fs.FS, opts ...PageOption) http.Handler {
	p := &page{fsys: fsys, assets: "assets"}
	for _, opt := range opts {
		if opt != nil {
			opt(p)
		}
	}

	if f, _, err := p.open(index); err != nil {
		slog.Warn("web: there is no page to serve until it is built", "err", err)
	} else {
		f.Close()
	}

	return p
}

// index is the page itself.
const index = "index.html"

type page struct {
	fsys     fs.FS
	assets   string
	isolated bool
}

func (p *page) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	if p.isolated {
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Embedder-Policy", "require-corp")
	}

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		// As the mux answers it, because mounted at `/` this is what a call to a
		// service that is not here meets, and its client reads JSON.
		h.Set("Allow", "GET, HEAD")
		a := &answer{ResponseWriter: w, r: r}
		a.WriteHeader(http.StatusMethodNotAllowed)
		a.finish()

		return
	}

	h.Set("X-Content-Type-Options", "nosniff")
	cache := func(v string) {
		if _, ok := h["Cache-Control"]; !ok {
			h.Set("Cache-Control", v)
		}
	}

	// Rooted before it is cleaned, so that no `..` is left in it.
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	asset := p.assets != "" && strings.HasPrefix(name, p.assets+"/")

	f, etag, err := p.open(name)
	if err == nil && strings.HasSuffix(r.URL.Path, "/") {
		// The page's relative URLs would resolve against a directory that is not.
		f.Close()
		err = fs.ErrNotExist
	}
	switch {
	case err == nil && asset:
		cache("public, max-age=31536000, immutable")

	case err == nil:
		cache("no-cache")

	case asset:
		cache("no-cache")
		http.Error(w, "there is no such file in the page", http.StatusNotFound)

		return

	default:
		cache("no-cache")
		name = index
		if f, etag, err = p.open(name); err != nil {
			http.Error(w, "the page is not built: there is no index.html where this server looks for it", http.StatusServiceUnavailable)

			return
		}
	}
	defer f.Close()

	h.Set("ETag", etag)
	http.ServeContent(w, r, name, time.Time{}, f)
}

// open is the regular file `name` and its ETag. Whatever keeps it from being
// read makes it a file that is not there.
func (p *page) open(name string) (file, string, error) {
	f, err := p.fsys.Open(name)
	if err != nil {
		return nil, "", err
	}

	v, etag, err := digested(f)
	if err != nil {
		f.Close()

		return nil, "", &fs.PathError{Op: "open", Path: name, Err: err}
	}

	return v, etag, nil
}

// file is what [http.ServeContent] reads, and is closed after it.
type file interface {
	io.ReadSeeker
	io.Closer
}

func digested(f fs.File) (file, string, error) {
	i, err := f.Stat()
	if err != nil {
		return nil, "", err
	}
	if !i.Mode().IsRegular() {
		return nil, "", errors.New("not a regular file")
	}

	v, ok := f.(file)
	if !ok {
		// An [fs.File] need not seek, a zip's among them.
		b, err := io.ReadAll(f)
		if err != nil {
			return nil, "", err
		}
		v = struct {
			io.ReadSeeker
			io.Closer
		}{bytes.NewReader(b), f}
	}

	d := sha256.New()
	if _, err := io.Copy(d, v); err != nil {
		return nil, "", err
	}
	if _, err := v.Seek(0, io.SeekStart); err != nil {
		return nil, "", err
	}

	return v, `"` + base64.RawURLEncoding.EncodeToString(d.Sum(nil)) + `"`, nil
}
