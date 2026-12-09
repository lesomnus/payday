package cmd_test

import (
	"bytes"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/protobuf/proto"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/web"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/cmd"
)

// The browser half, checked the way the TypeScript half is: against the server
// rather than against a description of it.
//
// A page cannot speak gRPC -- it is not a missing library, it is frames the
// platform does not let anything write -- so a UI in front of a payday app
// reaches `web`, which answers the protocols a browser does speak and hands the
// call to the same handlers. What is worth checking is that "the same" is true:
// the wall, the credential and the errors are the ones a gRPC client gets.

// serving is the app on an Http handler, the way a deployment with an address
// in `server.http` serves it: what [cmd.Server.Http] mounts, the files among
// it when the app keeps any.
func (b *built) serving(t *testing.T) *httptest.Server {
	t.Helper()
	x := require.New(t)

	h, err := b.Http(t.Context(), cmd.Config{Server: config.ServerConfig{Http: config.HttpConfig{
		AllowWeb: true,
		Origins:  []string{"http://localhost:5173"},
	}}}, b.grpc(t))
	x.NoError(err)

	// The app's own, which is the half payday cannot fill: `auth` reads a
	// credential and does not issue one, and issuing is an HTTP endpoint.
	h.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"token":"nope"}`)
	})

	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	return srv
}

// call makes one Connect call: a POST with a Json body, which is all a browser
// needs and all `curl` needs either.
func call(t *testing.T, srv *httptest.Server, method string, body string, as string) (int, string) {
	t.Helper()
	x := require.New(t)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+method, strings.NewReader(body))
	x.NoError(err)

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	if as != "" {
		req.Header.Set(auth.Header, auth.PlainScheme+" "+as)
	}

	res, err := http.DefaultClient.Do(req)
	x.NoError(err)
	defer res.Body.Close()

	out, err := io.ReadAll(res.Body)
	x.NoError(err)

	return res.StatusCode, string(out)
}

// TestAPageReachesTheSameServer, which is the whole claim.
//
// It is not a second implementation of anything: the request is re-encoded as
// protobuf and handed to the handler a gRPC client would have reached, so it
// goes through the same interceptors, the same credential handling and the same
// wall.
func TestAPageReachesTheSameServer(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	// A row to find, put there the way a deployment puts the first one there.
	_, err := b.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant[:]}.Build(),
		Alias:  "arm-01",
	}.Build())
	x.NoError(err)

	srv := b.serving(t)

	code, body := call(t, srv, "/app.RobotService/List", `{"filters":[{"ref":{"slug":{"alias":"arm-01","tenant":{"alias":"acme"}}}}]}`, "@acme/admin")
	x.Equal(http.StatusOK, code, body)

	var res struct {
		Items []struct {
			Alias string `json:"alias"`
		} `json:"items"`
	}
	x.NoError(json.Unmarshal([]byte(body), &res))
	x.Len(res.Items, 1)
	x.Equal("arm-01", res.Items[0].Alias)
}

// TestAPageIsBehindTheSameWall.
//
// Another tenant's holder asks for a row by name and is answered with an empty
// page rather than with an error, which is what the wall does everywhere: a row
// that is not yours is a row that is not there, and saying "forbidden" would be
// saying it exists.
//
// This is the one worth having. Everything else here could be got right by a
// second implementation that forgot the wall; nothing about a transcoded call
// looks different until somebody who should not see a row asks for it.
func TestAPageIsBehindTheSameWall(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	_, err := b.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant[:]}.Build(),
		Alias:  "arm-01",
	}.Build())
	x.NoError(err)

	// Somebody else entirely, put there the same way the first tenant was.
	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	x.NoError(err)
	_, err = b.Ungated.Holder().Add(ctx, app.HolderAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: other.GetId()}.Build(),
		Alias:  "admin",
	}.Build())
	x.NoError(err)

	srv := b.serving(t)

	const filter = `{"filters":[{"ref":{"slug":{"alias":"arm-01","tenant":{"alias":"acme"}}}}]}`

	code, body := call(t, srv, "/app.RobotService/List", filter, "@other/admin")
	x.Equal(http.StatusOK, code, body)
	x.NotContains(body, "arm-01")

	// And the same call from the tenant that holds it, so that the emptiness
	// above is the wall rather than the filter naming nothing.
	code, body = call(t, srv, "/app.RobotService/List", filter, "@acme/admin")
	x.Equal(http.StatusOK, code, body)
	x.Contains(body, "arm-01")
}

// TestBothWiresABrowserCanSpeak.
//
// Connect is the one worth reaching for -- a POST with a JSON body, which a
// `curl` reproduces exactly -- and gRPC-Web is served as well, because it is
// what infrastructure that only understands gRPC framing wants and because
// somebody's client library will speak it.
//
// The frame is written out here rather than left to a library: one byte of
// flags, four of length, then the message. That is the whole of what makes it a
// different wire from Connect, and it is worth having in the repository once so
// that "both are served" is a thing this test says rather than a thing a
// dependency says on its behalf.
func TestBothWiresABrowserCanSpeak(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	_, err := b.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant[:]}.Build(),
		Alias:  "arm-01",
	}.Build())
	x.NoError(err)

	srv := b.serving(t)

	// Connect, in JSON, which is what the pages in front of a payday app use.
	code, body := call(t, srv, "/app.RobotService/List",
		`{"filters":[{"ref":{"slug":{"alias":"arm-01","tenant":{"alias":"acme"}}}}]}`, "@acme/admin")
	x.Equal(http.StatusOK, code, body)
	x.Contains(body, "arm-01")

	// And gRPC-Web, in protobuf.
	msg, err := proto.Marshal(app.RobotListRequest_builder{
		Filters: []*app.RobotFilter{
			app.RobotFilter_builder{
				Ref: app.RobotRef_builder{
					Slug: app.RobotRefBySlug_builder{
						Alias:  proto.String("arm-01"),
						Tenant: app.TenantRef_builder{Alias: proto.String("acme")}.Build(),
					}.Build(),
				}.Build(),
			}.Build(),
		},
	}.Build())
	x.NoError(err)

	frame := make([]byte, 5, 5+len(msg))
	frame[0] = 0 // data, as against the 0x80 that marks the trailers
	binary.BigEndian.PutUint32(frame[1:], uint32(len(msg)))
	frame = append(frame, msg...)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
		srv.URL+"/app.RobotService/List", bytes.NewReader(frame))
	x.NoError(err)
	req.Header.Set("Content-Type", "application/grpc-web+proto")
	req.Header.Set(auth.Header, auth.PlainScheme+" @acme/admin")

	res, err := http.DefaultClient.Do(req)
	x.NoError(err)
	defer res.Body.Close()

	out, err := io.ReadAll(res.Body)
	x.NoError(err)

	x.Equal(http.StatusOK, res.StatusCode, string(out))
	x.Contains(res.Header.Get("Content-Type"), "grpc-web")

	// The alias is in there as protobuf rather than as JSON, which is the whole
	// point of asking for this wire.
	x.Contains(string(out), "arm-01")
	x.NotContains(string(out), `"alias"`)
}

// TestAPageIsToldWhatIsWrongInItsOwnTerms.
//
// A gRPC status is a Connect error with the same code in it, so the client
// library a page uses reads the same `NotFound` that a Go client reads. Nothing
// here translates errors: they are the handler's, carried over.
func TestAPageIsToldWhatIsWrongInItsOwnTerms(t *testing.T) {
	x := require.New(t)
	b, _ := build(t)

	srv := b.serving(t)

	code, body := call(t, srv,
		"/app.RobotService/Get", `{"ref":{"slug":{"alias":"nope","tenant":{"alias":"acme"}}}}`,
		"@acme/admin")
	x.Equal(http.StatusNotFound, code, body)
	x.Contains(body, `"not_found"`)
}

// TestWhatCannotBeReadIsTheCallers: a body that is not JSON, or JSON that is
// not the request, is 400, too long is 413, a route that is none 404 and a
// method a route does not take 405, each in the JSON every other failure is.
//
// They were 500 (`unknown`, in protojson's words), 429 like the rate limit, and
// a line of text a Connect client reads no code from.
func TestWhatCannotBeReadIsTheCallers(t *testing.T) {
	b, _ := build(t)
	srv := b.serving(t)

	send := func(t *testing.T, method, path, body string) (int, string, string) {
		t.Helper()
		x := require.New(t)

		req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+path, strings.NewReader(body))
		x.NoError(err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Connect-Protocol-Version", "1")
		req.Header.Set(auth.Header, auth.PlainScheme+" @acme/admin")

		res, err := http.DefaultClient.Do(req)
		x.NoError(err)
		defer res.Body.Close()

		out, err := io.ReadAll(res.Body)
		x.NoError(err)

		return res.StatusCode, res.Header.Get("Content-Type"), string(out)
	}
	failed := func(t *testing.T, code int, ct, body string, status int, says ...string) {
		t.Helper()
		x := require.New(t)

		x.Equal(status, code, body)
		x.Equal("application/json", ct)

		var e struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		x.NoError(json.Unmarshal([]byte(body), &e), body)
		x.NotEmpty(e.Code)
		for _, s := range says {
			x.Contains(e.Message, s)
		}
	}

	t.Run("a body that is not JSON is 400", func(t *testing.T) {
		code, ct, body := send(t, http.MethodPost, "/app.RobotService/List", "not json")
		failed(t, code, ct, body, http.StatusBadRequest, "not JSON")
		require.Contains(t, body, `"invalid_argument"`)
	})
	t.Run("and JSON that is not the request", func(t *testing.T) {
		for _, b := range []string{`[]`, `{"size":"x"}`, `"robot"`} {
			code, ct, body := send(t, http.MethodPost, "/app.RobotService/List", b)
			failed(t, code, ct, body, http.StatusBadRequest, "app.RobotListRequest")
		}
	})
	t.Run("a body too long is 413, and 429 is the rate limit's", func(t *testing.T) {
		long := `{"after":"` + strings.Repeat("a", 5<<20) + `"}`
		code, ct, body := send(t, http.MethodPost, "/app.RobotService/List", long)
		failed(t, code, ct, body, http.StatusRequestEntityTooLarge, "larger than this server takes")
	})
	t.Run("a method no service has is 404", func(t *testing.T) {
		code, ct, body := send(t, http.MethodPost, "/app.RobotService/Nope", "{}")
		failed(t, code, ct, body, http.StatusNotFound, "/app.RobotService/Nope")
	})
	t.Run("and a service this server has not", func(t *testing.T) {
		code, ct, body := send(t, http.MethodPost, "/app.NopeService/List", "{}")
		failed(t, code, ct, body, http.StatusNotFound, "/app.NopeService/List")
	})
	t.Run("and a path no route of the app's takes", func(t *testing.T) {
		code, ct, body := send(t, http.MethodGet, "/nothing", "")
		failed(t, code, ct, body, http.StatusNotFound, "/nothing")
	})
	t.Run("a method a call does not take is 405", func(t *testing.T) {
		code, ct, body := send(t, http.MethodPut, "/app.RobotService/List", "{}")
		failed(t, code, ct, body, http.StatusMethodNotAllowed, "PUT", "POST")
	})

	t.Run("a protobuf body that does not parse is 400", func(t *testing.T) {
		x := require.New(t)

		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/app.RobotService/List", strings.NewReader("\xff\xff\xff"))
		x.NoError(err)
		req.Header.Set("Content-Type", "application/proto")
		req.Header.Set("Connect-Protocol-Version", "1")
		req.Header.Set(auth.Header, auth.PlainScheme+" @acme/admin")
		res, err := http.DefaultClient.Do(req)
		x.NoError(err)
		defer res.Body.Close()
		out, err := io.ReadAll(res.Body)
		x.NoError(err)

		failed(t, res.StatusCode, res.Header.Get("Content-Type"), string(out), http.StatusBadRequest, "not a protobuf of app.RobotListRequest")
		x.Contains(string(out), `"invalid_argument"`)
		x.NotContains(string(out), "grpc:", "in payday's words")
	})
	t.Run("a content type the call does not take is 415", func(t *testing.T) {
		x := require.New(t)

		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/app.RobotService/List", strings.NewReader("{}"))
		x.NoError(err)
		req.Header.Set("Content-Type", "text/plain")
		req.Header.Set("Connect-Protocol-Version", "1")
		req.Header.Set(auth.Header, auth.PlainScheme+" @acme/admin")
		res, err := http.DefaultClient.Do(req)
		x.NoError(err)
		defer res.Body.Close()
		out, err := io.ReadAll(res.Body)
		x.NoError(err)

		failed(t, res.StatusCode, res.Header.Get("Content-Type"), string(out), http.StatusUnsupportedMediaType, "text/plain")
		x.Contains(string(out), `"invalid_argument"`)

		// And a method that is none is still 404, whatever it was sent as.
		req, err = http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/app.RobotService/Nope", strings.NewReader("{}"))
		x.NoError(err)
		req.Header.Set("Content-Type", "text/plain")
		req.Header.Set("Connect-Protocol-Version", "1")
		res2, err := http.DefaultClient.Do(req)
		x.NoError(err)
		res2.Body.Close()
		x.Equal(http.StatusNotFound, res2.StatusCode)
	})

	t.Run("and what a route of the app's answers is the app's", func(t *testing.T) {
		x := require.New(t)
		code, _, body := send(t, http.MethodPost, "/login", "not json")
		x.Equal(http.StatusOK, code)
		x.Contains(body, "token")
	})
}

// TestAnOriginNobodyNamedIsNotAnsweredFor.
//
// The preflight is answered either way -- a browser that gets a 404 there says
// the endpoint is missing, which sends whoever reads the console looking in the
// wrong place -- and what decides it is whether the allow header comes back.
func TestAnOriginNobodyNamedIsNotAnsweredFor(t *testing.T) {
	x := require.New(t)
	b, _ := build(t)

	srv := b.serving(t)

	preflight := func(origin string) *http.Response {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodOptions,
			srv.URL+"/app.RobotService/List", nil)
		x.NoError(err)
		req.Header.Set("Origin", origin)
		req.Header.Set("Access-Control-Request-Method", http.MethodPost)

		res, err := http.DefaultClient.Do(req)
		x.NoError(err)
		res.Body.Close()

		return res
	}

	named := preflight("http://localhost:5173")
	x.Equal("http://localhost:5173", named.Header.Get("Access-Control-Allow-Origin"))
	x.Contains(named.Header.Get("Access-Control-Allow-Headers"), auth.Header)

	other := preflight("http://evil.example.com")
	x.Empty(other.Header.Get("Access-Control-Allow-Origin"))
}

// TestTheAppsOwnRoutesGetTheSameAnswer, which is why the cross-origin answer is
// on the mux rather than on the transcoder.
//
// With it on the transcoder alone, an app mounts `/login` and finds that **only
// that route** is refused by the browser while every RPC works -- and nothing a
// reader can see tells the two apart. This is the assertion that arrangement
// would fail.
func TestTheAppsOwnRoutesGetTheSameAnswer(t *testing.T) {
	x := require.New(t)
	b, _ := build(t)

	srv := b.serving(t)

	for _, path := range []string{"/app.RobotService/List", "/login"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodOptions, srv.URL+path, nil)
		x.NoError(err)
		req.Header.Set("Origin", "http://localhost:5173")
		req.Header.Set("Access-Control-Request-Method", http.MethodPost)

		res, err := http.DefaultClient.Do(req)
		x.NoError(err)
		res.Body.Close()

		x.Equal("http://localhost:5173", res.Header.Get("Access-Control-Allow-Origin"), path)
	}

	// And that the route is actually served, so the check above is not agreeing
	// with a 404.
	res, err := http.Post(srv.URL+"/login", "application/json", strings.NewReader("{}"))
	x.NoError(err)
	defer res.Body.Close()

	out, err := io.ReadAll(res.Body)
	x.NoError(err)
	x.Equal(http.StatusOK, res.StatusCode)
	x.Contains(string(out), "token")
}

// TestAnAddressWithNothingConfiguredIsStillAMux.
//
// It used to be refused, and that was right only while payday owned the whole
// mux. This listener is also where an app puts what it serves over HTTP, and
// payday has no way to know it has routes -- a deployment serving a login
// endpoint and no browser Rpcs is a real one.
func TestAnAddressWithNothingConfiguredIsStillAMux(t *testing.T) {
	x := require.New(t)
	b, _ := build(t)

	h, err := web.New(config.ServerConfig{Http: config.HttpConfig{Addr: ":8080"}}, b.grpc(t))
	x.NoError(err)
	x.NotNil(h)

	h.HandleFunc("/login", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })

	srv := httptest.NewServer(h)
	defer srv.Close()

	res, err := http.Get(srv.URL + "/login")
	x.NoError(err)
	res.Body.Close()
	x.Equal(http.StatusTeapot, res.StatusCode)
}

// TestTheBrowserPortCarriesGrpcToo.
//
// The two listeners are a decision about the transport gRPC brings -- Go's
// HTTP/2 server is not grpc-go's, and grpc-go says so about its own `ServeHTTP`
// -- and **not** about what is reachable where. Under TLS this one takes HTTP/2
// by ALPN and the transcoder takes gRPC as an incoming protocol like any other,
// so a `grpcurl` reaches it.
//
// Worth pinning because it is the sort of thing that gets asserted from memory:
// somebody reads "a browser cannot speak cleartext HTTP/2" and concludes the
// port is browsers-only.
func TestTheBrowserPortCarriesGrpcToo(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	_, err := b.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant[:]}.Build(),
		Alias:  "arm-01",
	}.Build())
	x.NoError(err)

	h, err := web.New(config.ServerConfig{Http: config.HttpConfig{AllowWeb: true}}, b.grpc(t))
	x.NoError(err)

	// Cleartext would be HTTP/1.1, which is the whole reason this is its own
	// listener; TLS is what makes it HTTP/2 without an upgrade dance.
	srv := httptest.NewUnstartedServer(h)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	cc, err := grpc.NewClient(srv.Listener.Addr().String(),
		grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
			RootCAs: srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs,
		})))
	x.NoError(err)
	defer cc.Close()

	res, err := app.NewRobotServiceClient(cc).List(
		auth.PlainProvider("@acme/admin").Provide(ctx),
		app.RobotListRequest_builder{
			Filters: []*app.RobotFilter{
				app.RobotFilter_builder{
					Ref: app.RobotRef_builder{
						Slug: app.RobotRefBySlug_builder{
							Alias:  proto.String("arm-01"),
							Tenant: app.TenantRef_builder{Alias: proto.String("acme")}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
			},
		}.Build())
	x.NoError(err)
	x.Len(res.GetItems(), 1)
	x.Equal("arm-01", res.GetItems()[0].GetAlias())
}
