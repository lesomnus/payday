package cmd_test

import (
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"testing"

	"github.com/lesomnus/xli/cfg/ref"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/auth/authoidc"
	"github.com/lesomnus/payday/auth/authoidc/oidctest"
	"github.com/lesomnus/payday/auth/authsession"
	"github.com/lesomnus/payday/config"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/cmd"
)

// A browser signing in through an issuer, all the way through.
//
// `auth/authoidc` proves the round trip ends in a session, and the session
// test beside this proves a session is served as somebody. What is only true
// joined is this: somebody the issuer vouches for comes back from it and the
// next call is served **as them**, behind the wall -- and once they signed out,
// is not.

// browsingThroughIssuer is the app with a page's sign-in through an issuer on
// it, the issuer, and a browser.
func (b *built) browsingThroughIssuer(t *testing.T) (*httptest.Server, *http.Client, *oidctest.Issuer) {
	t.Helper()
	x := require.New(t)

	sessions := authsession.New(authsession.NewMemStore(), authsession.Insecure())
	b.Auth = sessions.Handler()
	b.Recheck = sessions.Recheck()

	h, err := b.Http(t.Context(), cmd.Config{Server: config.ServerConfig{Http: config.HttpConfig{AllowWeb: true}}}, b.grpc(t))
	x.NoError(err)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	is := oidctest.New(t)
	var secret ref.String
	x.NoError(secret.UnmarshalText([]byte("the app's secret")))
	page, err := authoidc.NewPage(authoidc.PageConfig{
		Issuer: is.URL, ClientId: "apptest", ClientSecret: secret, Origin: srv.URL,
	}, sessions)
	x.NoError(err)
	page.Mount(h)
	is.Register(oidctest.Client{
		Id: "apptest", Secret: "the app's secret",
		Redirects: []string{page.Redirect()}, PostLogout: []string{srv.URL + "/"},
	})

	jar, err := cookiejar.New(nil)
	x.NoError(err)

	return srv, &http.Client{Jar: jar}, is
}

func TestAPageSignsInThroughAnIssuerAndIsServedAsSomebody(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	_, err := b.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant[:]}.Build(),
		Alias:  "arm-01",
	}.Build())
	x.NoError(err)

	srv, c, is := b.browsingThroughIssuer(t)
	is.SignInAs(b.Holder.String())

	code, _ := calls(t, c, srv, "/app.RobotService/List", `{}`)
	x.Equal(http.StatusUnauthorized, code, "the wall was open before anybody signed in")

	// The browser goes to the issuer and comes back; the app's own page is
	// where it lands, which this app does not have.
	res, err := c.Get(srv.URL + "/oidc/login?next=/landed")
	x.NoError(err)
	res.Body.Close()
	x.Equal("/landed", res.Request.URL.Path)

	code, out := calls(t, c, srv, "/app.RobotService/List", `{}`)
	x.Equal(http.StatusOK, code, out)
	x.Contains(out, "arm-01")

	// Signed out from the app's own page, and back from the issuer.
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/oidc/logout", nil)
	x.NoError(err)
	req.Header.Set("Origin", srv.URL)
	res, err = c.Do(req)
	x.NoError(err)
	res.Body.Close()
	x.Len(is.Logouts(), 1)

	code, _ = calls(t, c, srv, "/app.RobotService/List", `{}`)
	x.Equal(http.StatusUnauthorized, code, "a signed-out browser was still served")
}
