package authoidc_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/auth/authoidc"
)

func TestAServerSaysHowATerminalSignsIn(t *testing.T) {
	x := require.New(t)
	way := authoidc.TerminalWay{Issuer: "https://sso.example.com", ClientId: "widget-cli", Audience: "widget", Scopes: []string{"openid", "offline"}}
	mux := http.NewServeMux()
	mux.Handle(authoidc.TerminalWayPath, way.Handler())
	mux.Handle("/under"+authoidc.TerminalWayPath, way.Handler())
	srv := httptest.NewServer(mux)
	defer srv.Close()

	for _, base := range []string{srv.URL, srv.URL + "/", srv.URL + "/under"} {
		got, err := authoidc.AskTerminalWay(t.Context(), nil, base)
		x.NoError(err)
		x.Equal(way, got)
	}
	x.Equal(authoidc.TerminalConfig{
		Issuer: way.Issuer, ClientId: way.ClientId, Audience: way.Audience, Scopes: way.Scopes, File: "f",
	}, way.Config("f"))
}

func TestTheTerminalWayIsReadAndNothingElse(t *testing.T) {
	way := authoidc.TerminalWay{Issuer: "https://sso.example.com", ClientId: "widget-cli"}
	for _, c := range []struct {
		way    authoidc.TerminalWay
		method string
		code   int
	}{
		{way, http.MethodGet, http.StatusOK},
		{way, http.MethodHead, http.StatusOK},
		{way, http.MethodPost, http.StatusMethodNotAllowed},
		{way, http.MethodPut, http.StatusMethodNotAllowed},
		{way, http.MethodOptions, http.StatusMethodNotAllowed},
		{authoidc.TerminalWay{}, http.MethodGet, http.StatusNotFound},
		{authoidc.TerminalWay{}, http.MethodHead, http.StatusNotFound},
	} {
		t.Run(c.method+" "+c.way.Issuer, func(t *testing.T) {
			x := require.New(t)
			w := httptest.NewRecorder()
			c.way.Handler().ServeHTTP(w, httptest.NewRequest(c.method, authoidc.TerminalWayPath, nil))
			x.Equal(c.code, w.Code)
			switch c.code {
			case http.StatusOK:
				x.Equal("application/json", w.Header().Get("Content-Type"))
				x.JSONEq(`{"issuer":"https://sso.example.com","client_id":"widget-cli"}`, w.Body.String())
			case http.StatusMethodNotAllowed:
				x.Equal("GET, HEAD", w.Header().Get("Allow"))
			}
		})
	}
}

func TestAServerThatDoesNotSayHowToSignInIsRefused(t *testing.T) {
	const good = `{"issuer":"https://sso.example.com","client_id":"widget-cli"}`
	answer := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }
	}
	for name, c := range map[string]struct {
		h    http.HandlerFunc
		says string
		is   error
	}{
		"none":     {h: authoidc.TerminalWay{}.Handler().ServeHTTP, is: authoidc.ErrNoTerminalWay},
		"a fault":  {h: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }, says: "answered 500"},
		"no JSON":  {h: answer("<html>"), says: "does not read"},
		"too long": {h: answer(`{"pad":"` + strings.Repeat("a", authoidc.IssuerLimit) + `",` + good[1:]), says: "more than"},
		"a redirect": {h: func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/elsewhere" {
				_, _ = w.Write([]byte(good))
				return
			}
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		}, says: "answered 302"},
		"an issuer over HTTP":     {h: answer(`{"issuer":"http://sso.example.com","client_id":"widget-cli"}`), is: authoidc.ErrInsecureIssuer},
		"no issuer":               {h: answer(`{"client_id":"widget-cli"}`), says: "is not an issuer"},
		"no client":               {h: answer(`{"issuer":"https://sso.example.com"}`), says: "client_id"},
		"an escape in the client": {h: answer(`{"issuer":"https://sso.example.com","client_id":"w\u001b[2J"}`), says: "not text to show"},
	} {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)
			srv := httptest.NewServer(c.h)
			defer srv.Close()
			got, err := authoidc.AskTerminalWay(t.Context(), nil, srv.URL)
			x.Error(err)
			x.Zero(got)
			if c.is != nil {
				x.ErrorIs(err, c.is)
			}
			x.ErrorContains(err, c.says)
		})
	}
}

// asked is a transport that answers anything, so that a refusal is this
// package's and not the network's.
type asked struct{ n int }

func (a *asked) RoundTrip(r *http.Request) (*http.Response, error) {
	a.n++
	w := httptest.NewRecorder()
	authoidc.TerminalWay{Issuer: "https://sso.example.com", ClientId: "widget-cli"}.Handler().ServeHTTP(w, r)
	return w.Result(), nil
}

func TestAServerIsAskedHowToSignInOverHTTPSOnly(t *testing.T) {
	x := require.New(t)
	a := &asked{}
	c := &http.Client{Transport: a}
	_, err := authoidc.AskTerminalWay(t.Context(), c, "http://widget.example.com")
	x.ErrorIs(err, authoidc.ErrInsecureIssuer)
	_, err = authoidc.AskTerminalWay(t.Context(), c, "widget.example.com")
	x.Error(err)
	x.Zero(a.n, "nothing was sent")
	_, err = authoidc.AskTerminalWay(t.Context(), c, "https://widget.example.com")
	x.NoError(err)
	x.Equal(1, a.n)
}
