package web_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/lesomnus/payday/auth/authsession"
	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/web"
)

// TestNoCallIsOneAPageMaySendUnasked holds the rule an RPC is protected by from
// another site's page: a request is a call only by a header or a content type a
// browser asks about first, and the answer to that is no.
//
// What a page may send anywhere without a preflight is the Fetch standard's: GET,
// HEAD and POST, a few headers, and of content types these three.
func TestNoCallIsOneAPageMaySendUnasked(t *testing.T) {
	calls := 0
	g := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		calls++
		return h(ctx, req)
	}))
	healthpb.RegisterHealthServer(g, health.NewServer())
	m, err := web.New(config.ServerConfig{Http: config.HttpConfig{AllowWeb: true, Origins: []string{"http://localhost:5173"}}}, g)
	require.NoError(t, err)
	s := httptest.NewServer(m)
	defer s.Close()

	send := func(t *testing.T, method, query, ct, body string, header ...string) {
		t.Helper()

		r, err := http.NewRequest(method, s.URL+"/grpc.health.v1.Health/Check"+query, strings.NewReader(body))
		require.NoError(t, err)
		if ct != "" {
			r.Header.Set("Content-Type", ct)
		}
		r.Header.Set("Origin", "https://elsewhere.example")
		r.Header.Set("Cookie", authsession.DefaultCookie+"=a-key")
		for i := 0; i < len(header); i += 2 {
			r.Header.Set(header[i], header[i+1])
		}
		res, err := http.DefaultClient.Do(r)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, res.Body)
		res.Body.Close()
	}

	for _, method := range []string{http.MethodPost, http.MethodGet, http.MethodHead} {
		for _, query := range []string{"", "?connect=v1", "?connect=v1&encoding=json&message=%7B%7D"} {
			for _, ct := range []string{
				"", "text/plain", "text/plain;charset=UTF-8", "text/plain; application/grpc-web+proto",
				"application/x-www-form-urlencoded", "multipart/form-data; boundary=x",
			} {
				send(t, method, query, ct, "{}", "Accept", "application/connect+json", "Accept-Language", "connect", "Content-Language", "en")
				require.Zero(t, calls, "%s%s as %q reached the server", method, query, ct)
			}
		}
	}

	// The same request as a call is one, so what was asked above is the sign
	// and not the address.
	send(t, http.MethodPost, "", "application/json", "{}", "Connect-Protocol-Version", "1")
	require.Equal(t, 1, calls)

	// And the question a browser asks before that one is answered no.
	r, err := http.NewRequest(http.MethodOptions, s.URL+"/grpc.health.v1.Health/Check", nil)
	require.NoError(t, err)
	r.Header.Set("Origin", "https://elsewhere.example")
	r.Header.Set("Access-Control-Request-Method", "POST")
	r.Header.Set("Access-Control-Request-Headers", "connect-protocol-version,content-type")
	res, err := http.DefaultClient.Do(r)
	require.NoError(t, err)
	defer res.Body.Close()
	for _, h := range []string{"Access-Control-Allow-Origin", "Access-Control-Allow-Headers", "Access-Control-Allow-Methods", "Access-Control-Allow-Credentials"} {
		require.Empty(t, res.Header.Get(h), h)
	}
}

// TestASignInIsPostedFromAPageOfThisApp is [authsession.Sessions.Serve] on the
// listener it is mounted on, which is where its other origins are named.
func TestASignInIsPostedFromAPageOfThisApp(t *testing.T) {
	const here = "https://app.example.com"

	for _, v := range []struct {
		what         string
		origin, site string
		origins      []string
		served       bool
	}{
		{"its own page", here, "same-origin", nil, true},
		{"its own page, over plain HTTP", here, "", nil, true},
		{"its own page, behind a proxy that says another host", "https://public.example.com", "same-origin", nil, true},
		{"no browser", "", "", nil, true},
		{"an origin the app names", "http://localhost:5173", "cross-site", []string{"http://localhost:5173"}, true},

		{"another site", "https://elsewhere.example", "cross-site", nil, false},
		{"another site, where one is named", "https://elsewhere.example", "cross-site", []string{"http://localhost:5173"}, false},
		{"another site, over plain HTTP", "https://elsewhere.example", "", nil, false},
		{"another host of this site", "https://blog.example.com", "same-site", nil, false},
		{"a page with no origin to say", "null", "cross-site", nil, false},
		{"a page with no origin to say, over plain HTTP", "null", "", nil, false},
		{"a browser that says no origin", "", "cross-site", nil, false},
		// Which a server refuses to start with; see [config.ServerConfig.Validate].
		{"another site, where a star is named", "https://elsewhere.example", "cross-site", []string{"*"}, false},
	} {
		t.Run(v.what, func(t *testing.T) {
			x := require.New(t)

			g := grpc.NewServer()
			healthpb.RegisterHealthServer(g, health.NewServer())
			m, err := web.New(config.ServerConfig{Http: config.HttpConfig{AllowWeb: true, Origins: v.origins}}, g)
			x.NoError(err)

			asked := false
			store := authsession.NewMemStore()
			m.Handle("POST /session", authsession.New(store).Serve(func(context.Context, *http.Request) (authsession.Session, error) {
				asked = true
				return authsession.Session{Id: "somebody"}, nil
			}))

			r := httptest.NewRequest(http.MethodPost, here+"/session", strings.NewReader("{}"))
			r.Header.Set("Content-Type", "text/plain")
			if v.origin != "" {
				r.Header.Set("Origin", v.origin)
			}
			if v.site != "" {
				r.Header.Set("Sec-Fetch-Site", v.site)
			}
			w := httptest.NewRecorder()
			m.ServeHTTP(w, r)

			x.Equal(v.served, asked)
			if v.served {
				x.Equal(http.StatusNoContent, w.Code)
				x.Len(w.Result().Cookies(), 1)
			} else {
				x.Equal(http.StatusForbidden, w.Code)
				x.Empty(w.Result().Cookies())
				x.Zero(store.Len())
			}
		})
	}
}
