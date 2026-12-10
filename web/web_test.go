package web_test

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"

	"github.com/lesomnus/payday/access"
	"github.com/lesomnus/payday/auth/authsession"
	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/web"
)

// served is a server with one real service on it, and whatever metadata the
// last call arrived with.
func served(t *testing.T, c config.HttpConfig) (*httptest.Server, *metadata.MD) {
	t.Helper()

	seen := &metadata.MD{}

	g := grpc.NewServer(grpc.UnaryInterceptor(
		func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
			if md, ok := metadata.FromIncomingContext(ctx); ok {
				*seen = md
			}

			return h(ctx, req)
		}))
	healthpb.RegisterHealthServer(g, health.NewServer())

	m, err := web.New(config.ServerConfig{Http: c}, g)
	require.NoError(t, err)

	s := httptest.NewServer(m)
	t.Cleanup(s.Close)

	return s, seen
}

// call is what a page makes: a Connect POST with a Json body.
func call(t *testing.T, s *httptest.Server, f func(*http.Request)) *http.Response {
	t.Helper()

	r, err := http.NewRequest(http.MethodPost,
		s.URL+"/grpc.health.v1.Health/Check", strings.NewReader(`{}`))
	require.NoError(t, err)

	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Connect-Protocol-Version", "1")
	if f != nil {
		f(r)
	}

	res, err := http.DefaultClient.Do(r)
	require.NoError(t, err)
	t.Cleanup(func() { res.Body.Close() })

	return res
}

// TestACookieReachesTheInterceptor is what `auth/authsession` rests on.
//
// A browser cannot speak gRPC, so its call comes through the transcoder, and a
// session cookie is only useful if it survives that hop -- as `cookie`, in the
// ordinary metadata an [auth.Handler] reads. Nothing in payday would fail to
// compile if it did not; every request would simply be anonymous.
func TestACookieReachesTheInterceptor(t *testing.T) {
	x := require.New(t)

	s, seen := served(t, config.HttpConfig{AllowWeb: true})

	res := call(t, s, func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: "__Host-pd_session", Value: "abc123"})
	})
	x.Equal(http.StatusOK, res.StatusCode)

	x.Equal([]string{"__Host-pd_session=abc123"}, seen.Get("cookie"))
}

// TestTheAuthorizationHeaderReachesItToo, which is the path every other handler
// in `auth` reads.
func TestTheAuthorizationHeaderReachesItToo(t *testing.T) {
	x := require.New(t)

	s, seen := served(t, config.HttpConfig{AllowWeb: true})

	call(t, s, func(r *http.Request) { r.Header.Set("Authorization", "Plain @acme/someone") })

	x.Equal([]string{"Plain @acme/someone"}, seen.Get("authorization"))
}

// TestANamedOriginMayUseCookies.
//
// Without `Access-Control-Allow-Credentials` a page on another origin -- every
// `npm run dev` -- neither receives the cookie a sign-in sets nor sends it
// back, and the symptom is a login that works in `curl` and does nothing in a
// browser.
func TestANamedOriginMayUseCookies(t *testing.T) {
	x := require.New(t)

	s, _ := served(t, config.HttpConfig{
		AllowWeb: true,
		Origins:  []string{"http://localhost:5173"},
	})

	res := call(t, s, func(r *http.Request) {
		r.Header.Set("Origin", "http://localhost:5173")
	})

	x.Equal("http://localhost:5173", res.Header.Get("Access-Control-Allow-Origin"))
	x.Equal("true", res.Header.Get("Access-Control-Allow-Credentials"))

	// Never `*`, which a browser refuses to combine with credentials -- and
	// which is why echoing the origin is what makes this safe to send at all.
	x.NotEqual("*", res.Header.Get("Access-Control-Allow-Origin"))
}

// TestThePreflightSaysItTooBecauseThatIsWhatTheBrowserAsks.
//
// A credentialed cross-origin request is refused at the preflight, before the
// POST is ever made, so the header has to be on both answers.
func TestThePreflightSaysItTooBecauseThatIsWhatTheBrowserAsks(t *testing.T) {
	x := require.New(t)

	s, _ := served(t, config.HttpConfig{
		AllowWeb: true,
		Origins:  []string{"http://localhost:5173"},
	})

	r, err := http.NewRequest(http.MethodOptions, s.URL+"/grpc.health.v1.Health/Check", nil)
	x.NoError(err)
	r.Header.Set("Origin", "http://localhost:5173")
	r.Header.Set("Access-Control-Request-Method", "POST")

	res, err := http.DefaultClient.Do(r)
	x.NoError(err)
	defer res.Body.Close()

	x.Equal(http.StatusNoContent, res.StatusCode)
	x.Equal("true", res.Header.Get("Access-Control-Allow-Credentials"))
}

// TestAPageMaySayWhichStoreACallIsFor: every call a page's store makes carries
// [authsession.IdentityHeader], so a preflight that does not allow it is every
// call from another origin refused before it is made.
func TestAPageMaySayWhichStoreACallIsFor(t *testing.T) {
	x := require.New(t)

	s, seen := served(t, config.HttpConfig{
		AllowWeb: true,
		Origins:  []string{"http://localhost:5173"},
	})

	r, err := http.NewRequest(http.MethodOptions, s.URL+"/grpc.health.v1.Health/Check", nil)
	x.NoError(err)
	r.Header.Set("Origin", "http://localhost:5173")
	r.Header.Set("Access-Control-Request-Method", "POST")
	r.Header.Set("Access-Control-Request-Headers", authsession.IdentityHeader)

	res, err := http.DefaultClient.Do(r)
	x.NoError(err)
	defer res.Body.Close()

	allowed := strings.Split(strings.ToLower(res.Header.Get("Access-Control-Allow-Headers")), ", ")
	x.Contains(allowed, authsession.IdentityHeader)

	// And it reaches the handler that reads it, as the cookie does.
	call(t, s, func(r *http.Request) { r.Header.Set(authsession.IdentityHeader, "0123456789abcdef") })
	x.Equal([]string{"0123456789abcdef"}, seen.Get(authsession.IdentityHeader))
}

// TestAPageMaySayWhyACallIsMade: a page says what a download is for, and why a
// write is made, in [access.ReasonKey], so a preflight that does not allow it
// is every download from another origin refused before it is made -- and
// every write from one recorded without what it said.
func TestAPageMaySayWhyACallIsMade(t *testing.T) {
	x := require.New(t)

	s, seen := served(t, config.HttpConfig{
		AllowWeb: true,
		Origins:  []string{"http://localhost:5173"},
	})

	r, err := http.NewRequest(http.MethodOptions, s.URL+"/grpc.health.v1.Health/Check", nil)
	x.NoError(err)
	r.Header.Set("Origin", "http://localhost:5173")
	r.Header.Set("Access-Control-Request-Method", "POST")
	r.Header.Set("Access-Control-Request-Headers", access.ReasonKey)

	res, err := http.DefaultClient.Do(r)
	x.NoError(err)
	defer res.Body.Close()

	allowed := strings.Split(strings.ToLower(res.Header.Get("Access-Control-Allow-Headers")), ", ")
	x.Contains(allowed, access.ReasonKey)

	// And it reaches the handler as the text it was, as a `-bin` key does.
	call(t, s, func(r *http.Request) {
		r.Header.Set(access.ReasonKey, base64.RawStdEncoding.EncodeToString([]byte("10월 급여 정산")))
	})
	x.Equal([]string{"10월 급여 정산"}, seen.Get(access.ReasonKey))
}

// TestAnOriginNobodyNamedGetsNothing, which is the trust decision this rests
// on: credentials are allowed for origins somebody wrote down, and there is no
// other kind.
func TestAnOriginNobodyNamedGetsNothing(t *testing.T) {
	x := require.New(t)

	s, _ := served(t, config.HttpConfig{
		AllowWeb: true,
		Origins:  []string{"http://localhost:5173"},
	})

	res := call(t, s, func(r *http.Request) {
		r.Header.Set("Origin", "https://elsewhere.example")
	})

	x.Empty(res.Header.Get("Access-Control-Allow-Origin"))
	x.Empty(res.Header.Get("Access-Control-Allow-Credentials"))
}

// TestAnAppMountsItsOwnRoutes, which is where a sign-in endpoint goes.
//
// A gRPC path is `/<service>/<method>`, so an ordinary route cannot collide
// with one -- and this asserts the transcoder does not swallow it.
func TestAnAppMountsItsOwnRoutes(t *testing.T) {
	x := require.New(t)

	g := grpc.NewServer()
	healthpb.RegisterHealthServer(g, health.NewServer())

	m, err := web.New(config.ServerConfig{Http: config.HttpConfig{AllowWeb: true}}, g)
	x.NoError(err)

	m.Handle("POST /session", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	s := httptest.NewServer(m)
	defer s.Close()

	res, err := http.Post(s.URL+"/session", "application/json", nil)
	x.NoError(err)
	defer res.Body.Close()

	x.Equal(http.StatusNoContent, res.StatusCode)
}

// TestTheRootIsTheApps is the half of the line above that used to be false.
//
// `/` is not a gRPC path and never will be, so the transcoder has no answer for
// it -- and it was mounted there anyway, as the catch-all, which meant an app
// could not put a page at the address a person types. Two things are asserted
// because either alone reads as the other rule: the app's root is reached, and
// a path that is neither is a plain 404 rather than a transcoder's refusal.
func TestTheRootIsTheApps(t *testing.T) {
	x := require.New(t)

	g := grpc.NewServer()
	healthpb.RegisterHealthServer(g, health.NewServer())

	m, err := web.New(config.ServerConfig{Http: config.HttpConfig{AllowWeb: true}}, g)
	x.NoError(err)

	m.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))

	s := httptest.NewServer(m)
	defer s.Close()

	for _, at := range []string{"/", "/index.html", "/assets/main.js"} {
		res, err := http.Get(s.URL + at) //nolint:noctx // a test
		x.NoError(err)
		res.Body.Close()
		x.Equal(http.StatusTeapot, res.StatusCode, "%s did not reach the app", at)
	}

	// And the service is still where a client looks for it.
	r, err := http.NewRequest(http.MethodPost,
		s.URL+"/grpc.health.v1.Health/Check", strings.NewReader(`{}`))
	x.NoError(err)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Connect-Protocol-Version", "1")

	res, err := http.DefaultClient.Do(r)
	x.NoError(err)
	defer res.Body.Close()
	x.Equal(http.StatusOK, res.StatusCode, "the transcoder is not answering for its own service")
}

// TestNothingIsServedWhereNothingWasMounted is the other half: a listener with
// no app routes answers 404 for a page, rather than the transcoder's idea of
// what a missing procedure is.
func TestNothingIsServedWhereNothingWasMounted(t *testing.T) {
	x := require.New(t)

	g := grpc.NewServer()
	healthpb.RegisterHealthServer(g, health.NewServer())

	m, err := web.New(config.ServerConfig{Http: config.HttpConfig{AllowWeb: true}}, g)
	x.NoError(err)

	s := httptest.NewServer(m)
	defer s.Close()

	res, err := http.Get(s.URL + "/") //nolint:noctx // a test
	x.NoError(err)
	defer res.Body.Close()

	x.Equal(http.StatusNotFound, res.StatusCode)
}

// TestAPageMayRouteOnAnythingIncludingAServiceName is what routing by the
// request rather than by the path buys, and it is the case the path could not
// do.
//
// A page's route that is shaped like a gRPC address -- first segment with a dot
// in it -- used to be swallowed by the transcoder, silently, because "not a
// known service" was how a page's routes were recognised. Nothing declares
// itself an RPC here, so nothing is one.
func TestAPageMayRouteOnAnythingIncludingAServiceName(t *testing.T) {
	x := require.New(t)

	g := grpc.NewServer()
	healthpb.RegisterHealthServer(g, health.NewServer())

	m, err := web.New(config.ServerConfig{Http: config.HttpConfig{AllowWeb: true}}, g)
	x.NoError(err)

	m.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))

	s := httptest.NewServer(m)
	defer s.Close()

	for _, at := range []string{
		"/",
		"/customers/@contoso/people",
		"/foo.bar/baz",

		// The name of a service that is actually on this server, navigated to.
		// A browser address bar can produce this and it is still not a call.
		"/grpc.health.v1.Health/Check",
	} {
		res, err := http.Get(s.URL + at) //nolint:noctx // a test
		x.NoError(err)
		res.Body.Close()
		x.Equal(http.StatusTeapot, res.StatusCode, "%s did not reach the app", at)
	}
}

// TestEveryProtocolSaysWhatItIs is the other side: each of the four ways a
// generated client announces itself reaches the transcoder.
//
// Four and not one because they are four separate reads of the request, and a
// missed one fails for a subset of calls -- "the idempotent methods are the
// broken ones" being the least findable of them.
func TestEveryProtocolSaysWhatItIs(t *testing.T) {
	x := require.New(t)

	g := grpc.NewServer()
	healthpb.RegisterHealthServer(g, health.NewServer())

	m, err := web.New(config.ServerConfig{Http: config.HttpConfig{AllowWeb: true}}, g)
	x.NoError(err)

	// The app answers a teapot, so anything that is not one reached the
	// transcoder -- whatever it then made of the body.
	m.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))

	s := httptest.NewServer(m)
	defer s.Close()

	at := s.URL + "/grpc.health.v1.Health/Check"
	for _, tc := range []struct {
		name string
		req  func() *http.Request
	}{
		{"connect unary", func() *http.Request {
			r, _ := http.NewRequest(http.MethodPost, at, strings.NewReader(`{}`))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Connect-Protocol-Version", "1")

			return r
		}},
		{"connect streaming", func() *http.Request {
			r, _ := http.NewRequest(http.MethodPost, at, strings.NewReader(``))
			r.Header.Set("Content-Type", "application/connect+json")

			return r
		}},
		{"grpc-web", func() *http.Request {
			r, _ := http.NewRequest(http.MethodPost, at, strings.NewReader(``))
			r.Header.Set("Content-Type", "application/grpc-web+proto")

			return r
		}},
		{"connect get", func() *http.Request {
			r, _ := http.NewRequest(http.MethodGet, at+"?connect=v1&encoding=json&message=%7B%7D", nil)

			return r
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := http.DefaultClient.Do(tc.req())
			require.NoError(t, err)
			defer res.Body.Close()

			require.NotEqual(t, http.StatusTeapot, res.StatusCode, "this reached the app instead of the transcoder")
		})
	}
}

// TestACallThatSaysNothingGetsTheApp is the cost, written down.
//
// A `curl` with no headers at a service address gets the page, not an error
// about the procedure. It is the one thing routing by the path did better, and
// it is a person reading an answer rather than a client misbehaving: every
// generated client sends one of the four above, because the protocols say so.
func TestACallThatSaysNothingGetsTheApp(t *testing.T) {
	x := require.New(t)

	g := grpc.NewServer()
	healthpb.RegisterHealthServer(g, health.NewServer())

	m, err := web.New(config.ServerConfig{Http: config.HttpConfig{AllowWeb: true}}, g)
	x.NoError(err)

	m.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))

	s := httptest.NewServer(m)
	defer s.Close()

	res, err := http.Post(s.URL+"/grpc.health.v1.Health/Check", "application/json", strings.NewReader(`{}`)) //nolint:noctx // a test
	x.NoError(err)
	defer res.Body.Close()

	x.Equal(http.StatusTeapot, res.StatusCode)
}

// TestAnAppsOwnRouteIsNotACallHoweverItIsAsked is the other half of the
// conjunction, and the one a header alone gets wrong.
//
// A listener that serves `POST /session` beside its Rpcs -- roster's control
// plane does -- loses it the moment a client sends `Connect-Protocol-Version`
// with it, which is what somebody writing a client by hand does after reading
// that this is how you call the thing. The address is what says it is not a
// call: `session` is not a service on this server.
func TestAnAppsOwnRouteIsNotACallHoweverItIsAsked(t *testing.T) {
	x := require.New(t)

	g := grpc.NewServer()
	healthpb.RegisterHealthServer(g, health.NewServer())

	m, err := web.New(config.ServerConfig{Http: config.HttpConfig{AllowWeb: true}}, g)
	x.NoError(err)

	m.Handle("POST /session", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	s := httptest.NewServer(m)
	defer s.Close()

	for _, tc := range []struct {
		name string
		with func(*http.Request)
	}{
		{"plain", func(*http.Request) {}},
		{"with the connect header", func(r *http.Request) { r.Header.Set("Connect-Protocol-Version", "1") }},
		{"with a grpc-web content type", func(r *http.Request) { r.Header.Set("Content-Type", "application/grpc-web+proto") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := http.NewRequest(http.MethodPost, s.URL+"/session", strings.NewReader(`{}`))
			require.NoError(t, err)
			r.Header.Set("Content-Type", "application/json")
			tc.with(r)

			res, err := http.DefaultClient.Do(r)
			require.NoError(t, err)
			defer res.Body.Close()

			require.Equal(t, http.StatusNoContent, res.StatusCode, "the transcoder took the app's route")
		})
	}
}

// TestWhatNoRouteTakesIsJson: the mux's own 404 and 405 are the JSON every
// other failure on this listener is, with web on and with it off, where they
// were a line of text a Connect client reads no code from. What a route of the
// app's answers is not touched.
func TestWhatNoRouteTakesIsJson(t *testing.T) {
	for _, allow := range []bool{true, false} {
		x := require.New(t)

		g := grpc.NewServer()
		healthpb.RegisterHealthServer(g, health.NewServer())

		m, err := web.New(config.ServerConfig{Http: config.HttpConfig{AllowWeb: allow}}, g)
		x.NoError(err)
		m.HandleFunc("POST /login", func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "the app's own words", http.StatusUnauthorized)
		})

		s := httptest.NewServer(m)
		defer s.Close()

		get := func(method, path string) (*http.Response, string) {
			req, err := http.NewRequestWithContext(t.Context(), method, s.URL+path, nil)
			x.NoError(err)
			res, err := http.DefaultClient.Do(req)
			x.NoError(err)
			defer res.Body.Close()

			b := &strings.Builder{}
			_, err = io.Copy(b, res.Body)
			x.NoError(err)

			return res, b.String()
		}

		res, body := get(http.MethodGet, "/nothing")
		x.Equal(http.StatusNotFound, res.StatusCode)
		x.Equal("application/json", res.Header.Get("Content-Type"))
		x.JSONEq(`{"code":"unimplemented","message":"/nothing is not a route of this server"}`, body)

		res, body = get(http.MethodGet, "/login")
		x.Equal(http.StatusMethodNotAllowed, res.StatusCode)
		x.Equal("application/json", res.Header.Get("Content-Type"))
		x.JSONEq(`{"code":"unimplemented","message":"/login does not take GET; it takes POST"}`, body)

		res, body = get(http.MethodPost, "/login")
		x.Equal(http.StatusUnauthorized, res.StatusCode)
		x.Equal("the app's own words\n", body)
	}
}
