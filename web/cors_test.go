package web_test

import (
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/lesomnus/flob"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/lesomnus/payday/asset"
	"github.com/lesomnus/payday/auth/authsession"
	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/web"
)

// preflight is what a browser asks before a request from a named origin that
// is not a simple one, and the lists it is answered with, in lower case.
func preflight(t *testing.T, s *httptest.Server, method string, headers ...string) (methods []string, allowed []string) {
	t.Helper()

	r, err := http.NewRequest(http.MethodOptions, s.URL+"/anywhere", nil)
	require.NoError(t, err)
	r.Header.Set("Origin", "http://localhost:5173")
	r.Header.Set("Access-Control-Request-Method", method)
	if len(headers) > 0 {
		r.Header.Set("Access-Control-Request-Headers", strings.Join(headers, ","))
	}

	res, err := http.DefaultClient.Do(r)
	require.NoError(t, err)
	defer res.Body.Close()
	require.Equal(t, http.StatusNoContent, res.StatusCode)

	return strings.Split(strings.ToLower(res.Header.Get("Access-Control-Allow-Methods")), ", "),
		strings.Split(strings.ToLower(res.Header.Get("Access-Control-Allow-Headers")), ", ")
}

// TestAPageMaySendEveryMethodPaydaysHandlersTake: a named origin may send
// whatever payday's own HTTP handlers serve, which is the rule [web.Cors]
// states.
//
// What each handler takes is asked of the handler, rather than written here:
// every method a page can send, and what it does not answer 405 it takes. A
// list of the handlers' methods kept beside them would be a second list for
// somebody to remember, which is the thing this is here to make unnecessary;
// the list of handlers is the one that stays, and a handler payday adds is
// one more line below.
func TestAPageMaySendEveryMethodPaydaysHandlersTake(t *testing.T) {
	x := require.New(t)

	s, _ := served(t, config.HttpConfig{
		AllowWeb: true,
		Origins:  []string{"http://localhost:5173"},
	})

	files, err := asset.New(flob.NewMemStores(), asset.Options{})
	x.NoError(err)
	tenant := pdid.New(pdid.Domain(1))

	refuse := func(context.Context, *http.Request) (authsession.Session, error) {
		return authsession.Session{}, authsession.ErrNobody
	}
	handlers := []struct {
		name string
		path string
		h    http.Handler
	}{
		{"authsession.Serve", "/session", authsession.New(authsession.NewMemStore()).Serve(refuse)},
		{"asset's upload", asset.DefaultPath, asset.NewHandler(context.Background(), files, nil)},
		{"asset's download", asset.DefaultPath + tenant.String() + "/sha256:" + strings.Repeat("0", 64), asset.NewHandler(context.Background(), files, nil)},
	}

	// Every method a page's `fetch` can send but `OPTIONS`, which [web.Cors]
	// answers itself before any route is asked. `CONNECT` and `TRACE` a
	// browser refuses to send at all.
	sendable := []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}

	// The methods a browser sends from another origin without finding them in
	// the preflight's answer (the Fetch standard's CORS-safelisted methods).
	safelisted := []string{http.MethodGet, http.MethodHead, http.MethodPost}

	for _, c := range handlers {
		refused := 0
		for _, m := range sendable {
			w := httptest.NewRecorder()
			c.h.ServeHTTP(w, httptest.NewRequest(m, c.path, nil))
			if w.Code == http.StatusMethodNotAllowed {
				refused++

				continue
			}
			if slices.Contains(safelisted, m) {
				continue
			}

			methods, _ := preflight(t, s, m)
			x.Contains(methods, strings.ToLower(m), "%s takes %s, and a page on a named origin is refused it at the preflight", c.name, m)
		}

		// A handler that refused nothing was not asked anything: the path
		// is not one it routes, and every answer was a 404.
		x.NotZero(refused, "%s refused no method at %s, so this asked it nothing", c.name, c.path)
	}
}

// notHeaders is every `payday-` name the page package's sources hold that is
// not a request header, and what it is instead.
//
// A name found in the sources is taken for a header unless it is here. The
// other way round -- a list of the names that are headers -- is a list a new
// header is left off, and the test would pass on exactly the change it is for.
// This way a new name that is not a header fails until it is entered here,
// which costs a line; a new header that is not allowed cannot pass.
var notHeaders = map[string]string{
	"payday-sandbox": "the Cache Storage the sandbox keeps the app's module in (sandbox/index.ts)",
}

// headerName is a `payday-` name as a whole string literal, in any of the
// three quotes TypeScript has. A name that goes on -- `payday-queue/...` --
// is a path or a key, and not one of these.
var headerName = regexp.MustCompile("'(payday-[a-z0-9-]+)'|\"(payday-[a-z0-9-]+)\"|`(payday-[a-z0-9-]+)`")

// TestAPageMaySendEveryHeaderThePagePackageSends: a named origin may send
// every request header `@lesomnus/payday` sends, which is the rule
// [web.Cors] states.
//
// The names live in TypeScript (`ts/src`) and the list in Go, so this reads
// the page package's sources -- not its tests, which send what they like at
// servers of their own -- for every `payday-` name and asks a preflight of
// each. Every header of payday's own is named `payday-`; the others a page
// sends are connect's, which [web.Cors] takes from connect, or `Range` and
// `If-None-Match`, which the test app's TestAPageOnAnotherOriginReadsTheDigest
// holds.
//
// The sources are beside this package in payday's module, downloaded or not
// (a module's files are every file under its root but another module's), so a
// directory that is not there is a failure and not a skip.
func TestAPageMaySendEveryHeaderThePagePackageSends(t *testing.T) {
	x := require.New(t)

	s, _ := served(t, config.HttpConfig{
		AllowWeb: true,
		Origins:  []string{"http://localhost:5173"},
	})

	sent := map[string]string{}
	err := filepath.WalkDir(filepath.Join("..", "ts", "src"), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() || !(strings.HasSuffix(name, ".ts") || strings.HasSuffix(name, ".tsx")) {
			return nil
		}
		if strings.HasSuffix(name, ".test.ts") || strings.HasSuffix(name, ".test.tsx") {
			return nil
		}

		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, m := range headerName.FindAllStringSubmatch(string(b), -1) {
			v := m[1] + m[2] + m[3]
			if _, ok := notHeaders[v]; !ok {
				sent[v] = p
			}
		}

		return nil
	})
	x.NoError(err, "the page package's sources are not beside this package")

	// The query layer names its store on every call; a walk that found not
	// even that found nothing.
	x.Contains(sent, authsession.IdentityHeader, "the page package's sources say no header this test knows to be there")

	for name, at := range sent {
		_, allowed := preflight(t, s, http.MethodPost, name)
		x.Contains(allowed, name, "%s sends %s, and a page on a named origin is refused it at the preflight; if it is no header, it goes in notHeaders", at, name)
	}
}

// TestAStarIsNoOrigin, in a configuration nothing validated: a page nobody
// named is given none of the headers, in a preflight or in a call.
func TestAStarIsNoOrigin(t *testing.T) {
	m, err := web.New(config.ServerConfig{Http: config.HttpConfig{Origins: []string{"*"}}}, grpc.NewServer())
	require.NoError(t, err)
	m.HandleFunc("/hello", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })

	for _, method := range []string{http.MethodOptions, http.MethodGet, http.MethodPost} {
		for _, origin := range []string{"https://elsewhere.example", "null"} {
			r := httptest.NewRequest(method, "/hello", nil)
			r.Header.Set("Origin", origin)
			w := httptest.NewRecorder()
			m.ServeHTTP(w, r)
			for h := range w.Header() {
				require.NotContains(t, h, "Access-Control-", "%s from %s", method, origin)
			}
		}
	}
}
