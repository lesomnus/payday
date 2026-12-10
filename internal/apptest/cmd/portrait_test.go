package cmd_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/lesomnus/flob"
	"github.com/lesomnus/otx/log"
	"github.com/lesomnus/z"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/pdid"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/cmd"
)

// A route of the app's own served through the chain (`payday/webcall`):
// `GET /holders/{id}/portrait`, a holder's picture as an image, served as
// `HolderService/Get` (`cmd/portrait.go`). What is shown is that it is the
// same door the RPC is -- the credential, the policy, the bucket, the access
// record, the headers the chain sets and the frame it makes -- and that what
// panics after the chain is answered as a call's panic is.

// aFace is the bytes of a picture: enough of a PNG for a browser's sniffing,
// and `http.DetectContentType`'s, to call it one.
var aFace = []byte("\x89PNG\r\n\x1a\n" + "a face")

// portrayed is the holder's portrait put on them, as a write of their own
// through the walled stack would, and the route's path for it.
func (b *built) portrayed(t *testing.T, ctx context.Context, holder pdid.Id, tenant pdid.Id) string {
	t.Helper()

	a := uploadedFor(t, b, ctx, tenant, string(aFace))
	_, err := b.Ungated.Holder().Patch(ctx, app.HolderPatchRequest_builder{
		Ref:              app.HolderRef_builder{Id: holder.Bytes()}.Build(),
		Portrait:         must(b.Assets.Claim(ctx, tenant, a)),
		DateUpdatedForce: z.Ptr(true),
	}.Build())
	require.NoError(t, err)

	return "/holders/" + holder.String() + "/portrait"
}

// getHolder is the RPC the route is served as, called over Connect as a page
// calls it: what the route's refusals are held to.
func getHolder(t *testing.T, srv *httptest.Server, holder pdid.Id, as string) (int, string) {
	t.Helper()

	return call(t, srv, app.HolderService_Get_FullMethodName,
		`{"ref":{"id":"`+base64.StdEncoding.EncodeToString(holder.Bytes())+`"},"select":{"portrait":true}}`, as)
}

// TestAPortraitIsTheHoldersGet: the picture, as an image, to whoever the RPC
// shows the holder to; and to nobody else, in the RPC's words. The holder is
// read by the RPC's own handler on the context the chain made: without its
// frame, the wall would let nothing through.
func TestAPortraitIsTheHoldersGet(t *testing.T) {
	x := require.New(t)
	b, ctx := filing(t)
	path := b.portrayed(t, ctx, b.Holder, b.Tenant)

	other := b.another(t, ctx, "other")
	theirs, err := b.Ungated.Holder().Add(ctx, app.HolderAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: other.Bytes()}.Build(),
		Alias:  "admin",
	}.Build())
	x.NoError(err)
	them := must(pdid.From(theirs.GetId()))
	theirPath := b.portrayed(t, ctx, them, other)

	srv := b.serving(t)

	res, body := send(t, srv, http.MethodGet, path, nil, "@acme/admin")
	x.Equal(http.StatusOK, res.StatusCode, body)
	x.Equal(string(aFace), body)
	x.Equal("image/png", res.Header.Get("Content-Type"))
	x.Equal("nosniff", res.Header.Get("X-Content-Type-Options"))

	// Another tenant's holder is one the wall does not show, so there is no
	// picture of them either -- in the words the RPC says it in.
	res, body = send(t, srv, http.MethodGet, theirPath, nil, "@acme/admin")
	code, rpc := getHolder(t, srv, them, "@acme/admin")
	x.Equal(http.StatusNotFound, code, rpc)
	x.Equal(code, res.StatusCode, body)
	x.JSONEq(rpc, body)

	// And to them, theirs.
	res, body = send(t, srv, http.MethodGet, theirPath, nil, "@other/admin")
	x.Equal(http.StatusOK, res.StatusCode, body)
}

// TestAPortraitWithNoCredentialIsRefusedAsTheCallIs: the authentication is
// the chain's, so the refusal is the call's, to the byte.
//
// And with a credential it cannot read, which is the one of the two only the
// chain says: a request with none reaches nothing either way, since the wall
// behind refuses a call that is nobody's in the same words.
func TestAPortraitWithNoCredentialIsRefusedAsTheCallIs(t *testing.T) {
	b, ctx := filing(t)
	path := b.portrayed(t, ctx, b.Holder, b.Tenant)
	srv := b.serving(t)

	for _, as := range []string{"", "not a name"} {
		t.Run(as, func(t *testing.T) {
			x := require.New(t)

			res, body := send(t, srv, http.MethodGet, path, nil, as)
			code, rpc := getHolder(t, srv, b.Holder, as)
			x.Equal(http.StatusUnauthorized, code, rpc)
			x.Equal(code, res.StatusCode, body)
			x.Equal("application/json", res.Header.Get("Content-Type"))
			x.JSONEq(rpc, body)
		})
	}
}

// TestAPolicyThatRefusesTheGetRefusesThePortrait: the route is asked of the
// policy by the RPC's name, so a rule about the RPC is a rule about it.
func TestAPolicyThatRefusesTheGetRefusesThePortrait(t *testing.T) {
	x := require.New(t)
	b, ctx := filing(t)
	path := b.portrayed(t, ctx, b.Holder, b.Tenant)

	p := &refusesOne{method: app.HolderService_Get_FullMethodName}
	b.Policy = p
	srv := b.serving(t)

	res, body := send(t, srv, http.MethodGet, path, nil, "@acme/admin")
	x.Equal(http.StatusForbidden, res.StatusCode, body)
	x.Equal("permission_denied", codeOf(t, body))
	x.Equal([]string{app.HolderService_Get_FullMethodName}, p.asked)
}

// TestAPortraitDrawsOnTheCallersBucket: one limiter, the gRPC server's.
func TestAPortraitDrawsOnTheCallersBucket(t *testing.T) {
	x := require.New(t)
	b, ctx := filing(t)
	path := b.portrayed(t, ctx, b.Holder, b.Tenant)
	srv := b.servingAs(t, cmd.Config{Server: config.ServerConfig{
		AllowGeneralWrites: true,
		Limit:              config.LimitConfig{Rate: 0.001, Burst: 2},
	}})

	code, body := getHolder(t, srv, b.Holder, "@acme/admin")
	x.Equal(http.StatusOK, code, body)
	res, body := send(t, srv, http.MethodGet, path, nil, "@acme/admin")
	x.Equal(http.StatusOK, res.StatusCode, body)

	// Two of two: the portrait took the second, so neither has another.
	code, body = getHolder(t, srv, b.Holder, "@acme/admin")
	x.Equal(http.StatusTooManyRequests, code, body)
	res, body = send(t, srv, http.MethodGet, path, nil, "@acme/admin")
	x.Equal(http.StatusTooManyRequests, res.StatusCode, body)
	x.Equal("resource_exhausted", codeOf(t, body))
}

// TestAPortraitIsOnTheAccessRecord: a picture of somebody is their data, and
// the record has the request under the RPC it was served as, of whom, and
// from where.
func TestAPortraitIsOnTheAccessRecord(t *testing.T) {
	x := require.New(t)
	b, ctx := filing(t)
	path := b.portrayed(t, ctx, b.Holder, b.Tenant)
	before := len(b.accessed(t, ctx))

	srv := b.serving(t)
	res, body := send(t, srv, http.MethodGet, path, nil, "@acme/admin")
	x.Equal(http.StatusOK, res.StatusCode, body)

	rs := b.accessed(t, ctx)[before:]
	x.Len(rs, 1)
	r := rs[0]
	x.Equal("read", r.Kind)
	x.Equal(app.HolderService_Get_FullMethodName, r.Action)
	x.Equal("ok", r.Result)
	x.Equal(subjects(b.Holder), r.Subjects)
	x.NotEmpty(detail(t, r).GetAddress(), "where the request came from")
}

// TestASessionCookieIsAnsweredOnAPortrait: what the chain says back with
// `grpc.SetHeader` -- a dead session's cookie cleared -- reaches the browser
// on the refusal too.
func TestASessionCookieIsAnsweredOnAPortrait(t *testing.T) {
	x := require.New(t)
	b, ctx := filing(t)
	path := b.portrayed(t, ctx, b.Holder, b.Tenant)
	srv, c := b.browsing(t)

	x.Equal(http.StatusNoContent, signedIn(t, c, srv, b.Holder.String()))
	res, body := sendBy(t, c, srv, http.MethodGet, path, nil, "")
	x.Equal(http.StatusOK, res.StatusCode, body)

	// Signed out by somebody else holding the same cookie, so that this
	// browser still has it, and the server no longer does.
	u, err := url.Parse(srv.URL)
	x.NoError(err)
	cookies := c.Jar.Cookies(u)
	x.Len(cookies, 1)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodDelete, srv.URL+"/session", nil)
	x.NoError(err)
	req.AddCookie(cookies[0])
	out, err := http.DefaultClient.Do(req)
	x.NoError(err)
	out.Body.Close()

	res, body = sendBy(t, c, srv, http.MethodGet, path, nil, "")
	x.Equal(http.StatusUnauthorized, res.StatusCode, body)
	x.Contains(res.Header.Get("Set-Cookie"), cookies[0].Name+"=")
	x.Empty(c.Jar.Cookies(u), "the browser was told to drop it")
}

// TestAPanicAfterTheChainIsAnsweredAsACallsIs: the file is opened once the
// chain has answered, outside its recovery, and what panics there is said on
// the app's log under the method and answered `Internal`, as a call's panic
// is -- not a connection dropped with nothing said.
func TestAPanicAfterTheChainIsAnsweredAsACallsIs(t *testing.T) {
	x := require.New(t)
	stores := &opening{Stores: flob.NewMemStores()}
	b, ctx := buildFrom(t, cmd.Config{
		Db:          dbOf(t),
		Watch:       config.WatchConfig{Broker: config.BrokerMemory},
		AssetStores: stores,
	})
	path := b.portrayed(t, ctx, b.Holder, b.Tenant)

	var logged bytes.Buffer
	logging := log.Into(t.Context(), slog.New(slog.NewTextHandler(&logged, nil)))
	g, err := b.Grpc(logging, cmd.Config{})
	x.NoError(err)
	h, err := b.Http(logging, cmd.Config{Server: config.ServerConfig{Http: config.HttpConfig{AllowWeb: true}}}, g)
	x.NoError(err)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	stores.panics.Store(true)
	res, body := send(t, srv, http.MethodGet, path, nil, "@acme/admin")
	x.Equal(http.StatusInternalServerError, res.StatusCode, body)
	x.Equal("internal", codeOf(t, body))
	x.Contains(body, `"internal error"`, "the words a call's panic is answered with")
	x.Contains(logged.String(), "msg=panic")
	x.Contains(logged.String(), "grpc.method="+app.HolderService_Get_FullMethodName)
	x.Contains(logged.String(), "a store that opens nothing")
}

// opening is stores whose files panic as they are opened, once told to.
type opening struct {
	flob.Stores
	panics atomic.Bool
}

func (s *opening) Use(id string) flob.Store { return openingStore{s.Stores.Use(id), &s.panics} }

type openingStore struct {
	flob.Store
	panics *atomic.Bool
}

func (s openingStore) Unwrap() flob.Store { return s.Store }

func (s openingStore) Open(ctx context.Context, d flob.Digest) (io.ReadSeekCloser, flob.Info, error) {
	if s.panics.Load() {
		panic("a store that opens nothing")
	}

	return s.Store.Open(ctx, d)
}
