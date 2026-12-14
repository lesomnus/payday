package authsession_test

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/auth/authsession"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/web"
)

// signer is a sign-in served as an **Rpc**, which is what [Sessions.Mint] is
// for.
//
// It borrows `TokenService` rather than declaring one, because what is being
// checked is the mechanism and not the contract: an app defines its own, so
// that every language gets the same sign-in from generated code rather than one
// language reading a document.
type signer struct {
	pdpb.UnimplementedTokenServiceServer

	sessions *authsession.Sessions
	who      pdid.Id
}

func (s signer) Introspect(ctx context.Context, req *pdpb.TokenIntrospectRequest) (*pdpb.TokenIntrospectResponse, error) {
	if req.GetToken() == "out" {
		var was string
		if md, ok := metadata.FromIncomingContext(ctx); ok {
			was = s.sessions.KeyOf(md.Get("cookie"))
		}

		return &pdpb.TokenIntrospectResponse{}, grpc.SetHeader(ctx,
			metadata.Pairs("set-cookie", s.sessions.End(ctx, was).String()))
	}

	v, c, err := s.sessions.Mint(ctx, authsession.Session{
		Id:    s.who.String(),
		Grant: frame.Whole(),
	})
	if err != nil {
		return nil, err
	}

	// The one line the whole arrangement rests on: response metadata named
	// `set-cookie`, which `web.Transcode` hands to the browser as a header like
	// any other.
	if err := grpc.SetHeader(ctx, metadata.Pairs("set-cookie", c.String())); err != nil {
		return nil, err
	}

	return pdpb.TokenIntrospectResponse_builder{Alias: v.Id}.Build(), nil
}

// TestASignInCanBeAnRpc is why [Sessions.Mint] is exported.
//
// It sounds as though it should not work -- a cookie is an HTTP response header
// and a gRPC handler has no response writer -- and it does: `set-cookie` as
// response metadata reaches the browser through the transcoder, and the cookie
// it sends back arrives as request metadata, which is where
// [Sessions.Handler] already reads one.
//
// So an app can define its own sign-in as a service and serve it, rather than
// leaving one endpoint in a different protocol from everything else it offers.
func TestASignInCanBeAnRpc(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()

	who := pdid.New(1)
	sessions := authsession.New(authsession.NewMemStore(), authsession.Insecure())

	g := grpc.NewServer()
	pdpb.RegisterTokenServiceServer(g, signer{sessions: sessions, who: who})

	h, err := web.Transcode(g)
	x.NoError(err)

	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	jar, err := cookiejar.New(nil)
	x.NoError(err)
	c := &http.Client{Jar: jar}

	call := func(body string) *http.Response {
		t.Helper()

		req, err := http.NewRequestWithContext(ctx, http.MethodPost,
			srv.URL+"/payday.TokenService/Introspect", strings.NewReader(body))
		x.NoError(err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Connect-Protocol-Version", "1")

		res, err := c.Do(req)
		x.NoError(err)
		t.Cleanup(func() { _ = res.Body.Close() })

		return res
	}

	res := call(`{"token":"in"}`)
	x.Equal(http.StatusOK, res.StatusCode)

	// The browser has it, which is the half a page never sees.
	cs := jar.Cookies(mustUrl(t, srv.URL))
	x.Len(cs, 1, "the browser was not given a session")
	x.Equal("pd_session", cs[0].Name)
	x.NotEmpty(cs[0].Value)

	// And the server reads it back where it already read one: request metadata.
	t.Run("and the handler reads it back", func(t *testing.T) {
		x := require.New(t)

		id, err := sessions.Handler().Handle(metadata.NewIncomingContext(ctx,
			metadata.Pairs("cookie", "pd_session="+cs[0].Value)))
		x.NoError(err)
		x.Equal(who.String(), id.Id)
	})

	t.Run("and signing out ends it", func(t *testing.T) {
		x := require.New(t)

		res := call(`{"token":"out"}`)
		x.Equal(http.StatusOK, res.StatusCode)

		_, err := sessions.Handler().Handle(metadata.NewIncomingContext(ctx,
			metadata.Pairs("cookie", "pd_session="+cs[0].Value)))
		x.Error(err, "the session outlived the sign-out")
		x.False(errorsIsNoCredential(err), "a dead cookie fell through as a missing one")
	})
}

// TestACookieTheServerHasForgottenIsNobodyAtTheDoor is lesomnus/roster#70 over
// the wire.
//
// A session that idled out leaves its cookie in the browser, and the methods a
// page then reaches for -- what the form should be, and the sign-in -- are the
// public ones. Refused there, it draws a form that cannot work either, and
// nothing short of somebody deleting the cookie by hand gets out.
//
// Both halves cross the transcoder, and the second is the one worth a real
// server for: the public method is served, as nobody; and every answer to the
// dead cookie carries the header that drops it -- **the refusal included**,
// which is a header set on a call that ends in an error, and whether a
// transport delivers one is not a thing to assume.
func TestACookieTheServerHasForgottenIsNobodyAtTheDoor(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()

	who := pdid.New(1)
	store := authsession.NewMemStore()
	sessions := authsession.New(store, authsession.Insecure())

	// One method of each: the sign-in is public, as one has to be, and health
	// is not -- backwards from the default, so that the refusal has somewhere
	// to happen.
	public := func(method string) bool { return method == pdpb.TokenService_Introspect_FullMethodName }
	resolver := auth.ResolverFunc(func(context.Context, auth.Identity) (*frame.Frame, error) {
		return frame.New(who, pdid.New(2), frame.Whole()), nil
	})

	g := grpc.NewServer(auth.Interceptor("app", sessions.Handler(), resolver, public)...)
	pdpb.RegisterTokenServiceServer(g, signer{sessions: sessions, who: who})
	healthpb.RegisterHealthServer(g, health.NewServer())

	h, err := web.Transcode(g)
	x.NoError(err)

	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	call := func(method, body string, c *http.Cookie) *http.Response {
		t.Helper()

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+method, strings.NewReader(body))
		x.NoError(err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Connect-Protocol-Version", "1")
		if c != nil {
			req.AddCookie(c)
		}

		res, err := http.DefaultClient.Do(req)
		x.NoError(err)
		t.Cleanup(func() { _ = res.Body.Close() })

		return res
	}
	dropped := func(res *http.Response) bool {
		for _, c := range res.Cookies() {
			if c.Name == "pd_session" && c.Value == "" && c.MaxAge < 0 {
				return true
			}
		}

		return false
	}

	// A session, and then the row gone from under it: ended here, idled out
	// in the wild, and one answer for both.
	res := call(pdpb.TokenService_Introspect_FullMethodName, `{"token":"in"}`, nil)
	x.Equal(http.StatusOK, res.StatusCode)
	x.Len(res.Cookies(), 1)
	live := res.Cookies()[0]

	res = call(healthpb.Health_Check_FullMethodName, `{}`, live)
	x.Equal(http.StatusOK, res.StatusCode, "the cookie it minted was refused")

	x.NoError(store.Del(ctx, live.Value))

	t.Run("where the method asks who is calling, it is refused and dropped", func(t *testing.T) {
		x := require.New(t)

		res := call(healthpb.Health_Check_FullMethodName, `{}`, live)
		x.Equal(http.StatusUnauthorized, res.StatusCode)
		x.True(dropped(res), "the browser was left carrying a key nothing holds: %v", res.Header.Values("Set-Cookie"))
	})

	t.Run("where it does not, it is served as nobody and dropped", func(t *testing.T) {
		x := require.New(t)

		res := call(pdpb.TokenService_Introspect_FullMethodName, `{"token":"in"}`, live)
		x.Equal(http.StatusOK, res.StatusCode, "a dead cookie shut the door it exists to open")
		x.True(dropped(res), "the browser was left carrying a key nothing holds: %v", res.Header.Values("Set-Cookie"))

		// And the sign-in this call was still wins: the cookie it minted comes
		// after the one that clears, so a browser applying them in order ends
		// signed in.
		cs := res.Cookies()
		x.NotEmpty(cs[len(cs)-1].Value, "the sign-in was undone by its own answer")
	})
}

// TestACallForAnotherStoreIsRefusedAtTheDoor is [ErrOtherIdentity] over the
// wire: a page's call carries the browser's cookie and the name of the store
// it was made for, and a session that store is not named by is
// `Unauthenticated` -- which is what a page waits for a sign-in on -- with the
// cookie left where it is, since it is alive and the browser's.
func TestACallForAnotherStoreIsRefusedAtTheDoor(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()

	who := pdid.New(1)
	sessions := authsession.New(authsession.NewMemStore(), authsession.Insecure())

	public := func(method string) bool { return method == pdpb.TokenService_Introspect_FullMethodName }
	resolver := auth.ResolverFunc(func(context.Context, auth.Identity) (*frame.Frame, error) {
		return frame.New(who, pdid.New(2), frame.Whole()), nil
	})

	g := grpc.NewServer(auth.Interceptor("app", sessions.Handler(), resolver, public)...)
	pdpb.RegisterTokenServiceServer(g, signer{sessions: sessions, who: who})
	healthpb.RegisterHealthServer(g, health.NewServer())

	h, err := web.Transcode(g)
	x.NoError(err)

	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	call := func(method, body string, c *http.Cookie, identity string) *http.Response {
		t.Helper()

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+method, strings.NewReader(body))
		x.NoError(err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Connect-Protocol-Version", "1")
		if c != nil {
			req.AddCookie(c)
		}
		if identity != "" {
			req.Header.Set(authsession.IdentityHeader, identity)
		}

		res, err := http.DefaultClient.Do(req)
		x.NoError(err)
		t.Cleanup(func() { _ = res.Body.Close() })

		return res
	}

	res := call(pdpb.TokenService_Introspect_FullMethodName, `{"token":"in"}`, nil, "")
	x.Equal(http.StatusOK, res.StatusCode)
	x.Len(res.Cookies(), 1)
	live := res.Cookies()[0]

	mine := authsession.IdentityOf(authsession.Session{Id: who.String(), Grant: frame.Whole()})

	res = call(healthpb.Health_Check_FullMethodName, `{}`, live, mine)
	x.Equal(http.StatusOK, res.StatusCode, "a call for the session's own store was refused")

	res = call(healthpb.Health_Check_FullMethodName, `{}`, live, authsession.IdentityOf(authsession.Session{Id: pdid.New(1).String(), Grant: frame.Whole()}))
	x.Equal(http.StatusUnauthorized, res.StatusCode, "a call for another store was served as this session")
	x.Empty(res.Cookies(), "a session that is alive was cleared")
}

func errorsIsNoCredential(err error) bool {
	return err != nil && err == auth.ErrNoCredential
}

func mustUrl(t *testing.T, v string) *url.URL {
	t.Helper()

	u, err := url.Parse(v)
	require.NoError(t, err)

	return u
}
