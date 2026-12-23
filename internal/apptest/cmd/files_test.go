package cmd_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lesomnus/flob"
	"github.com/lesomnus/z"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/asset"
	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/gate"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/cmd"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// Files, through the app as it is served (payday#411): uploaded over HTTP,
// claimed as an app's own write that does not pass the gate claims one, and
// downloaded over HTTP, all of it through the chain the gRPC server runs. What
// the gate claims of a row's file is in `asset_test.go` (payday#413).

// filing is [build] with files kept, in a directory of the test's own -- or
// in its database, with `PDTEST_ASSETS=database` ([assetsIn]) -- and `with`
// written over the block first.
func filing(t *testing.T, with ...func(*config.AssetsConfig)) (*built, context.Context) {
	t.Helper()

	c := config.AssetsConfig{Dir: t.TempDir()}
	if assetsInDatabase(t) {
		c = config.AssetsConfig{Database: true}
	}
	for _, f := range with {
		f(&c)
	}

	return buildFrom(t, cmd.Config{
		Db:     dbOf(t),
		Watch:  config.WatchConfig{Broker: config.BrokerMemory},
		Assets: c,
	})
}

// servingAs is [built.serving] with a gRPC server built from `c`: a limit, a
// timeout.
func (b *built) servingAs(t *testing.T, c cmd.Config) *httptest.Server {
	t.Helper()
	x := require.New(t)

	g, err := b.Grpc(t.Context(), c)
	x.NoError(err)
	h, err := b.Http(t.Context(), cmd.Config{Server: config.ServerConfig{Http: config.HttpConfig{AllowWeb: true}}}, g)
	x.NoError(err)

	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	return srv
}

// send is one request, as `as` when that names somebody: a POST of
// `application/octet-stream`, and `h` as pairs of a header and its value.
func send(t *testing.T, srv *httptest.Server, method, path string, body io.Reader, as string, h ...string) (*http.Response, string) {
	t.Helper()

	return sendBy(t, http.DefaultClient, srv, method, path, body, as, h...)
}

func sendBy(t *testing.T, c *http.Client, srv *httptest.Server, method, path string, body io.Reader, as string, h ...string) (*http.Response, string) {
	t.Helper()
	x := require.New(t)

	req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+path, body)
	x.NoError(err)
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	if as != "" {
		req.Header.Set(auth.Header, auth.PlainScheme+" "+as)
	}
	for i := 0; i+1 < len(h); i += 2 {
		req.Header.Set(h[i], h[i+1])
	}

	res, err := c.Do(req)
	x.NoError(err)
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	x.NoError(err)

	return res, string(out)
}

// uploaded is what an upload answered, read as a client reads it.
func uploaded(t *testing.T, body string) *pdpb.Asset {
	t.Helper()
	var v struct {
		Ref struct {
			Digest string `json:"digest"`
			Size   string `json:"size"`
			Url    string `json:"url"`
		} `json:"ref"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &v), body)
	require.Empty(t, v.Ref.Url, "a URL is a row's, which a claim writes")

	return pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Digest: v.Ref.Digest}.Build()}.Build()
}

func codeOf(t *testing.T, body string) string {
	t.Helper()
	var e struct {
		Code string `json:"code"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &e), body)

	return e.Code
}

// TestAFileGoesUpIsToldAndComesDown: the whole of it, round once.
func TestAFileGoesUpIsToldAndComesDown(t *testing.T) {
	x := require.New(t)
	b, ctx := filing(t)
	srv := b.serving(t)

	content := []byte("a file a row refers to")
	res, body := send(t, srv, http.MethodPost, "/files/", bytes.NewReader(content), "@acme/admin")
	x.Equal(http.StatusCreated, res.StatusCode, body)
	a := uploaded(t, body)
	x.Equal(`"`+a.GetRef().GetDigest()+`"`, res.Header.Get("ETag"))

	// Before a row has it, too: the tenant and the digest are all a
	// download names.
	path := "/files/" + b.Tenant.String() + "/" + a.GetRef().GetDigest()
	res, body = send(t, srv, http.MethodGet, path, nil, "@acme/admin")
	x.Equal(http.StatusOK, res.StatusCode, body)
	x.Equal(string(content), body)

	// What a write of the app's own does with the request's asset.
	kept, err := b.Assets.Claim(ctx, b.Tenant, a)
	x.NoError(err)
	x.Equal(path, kept.GetRef().GetUrl())
	x.EqualValues(len(content), kept.GetRef().GetSize())

	res, body = send(t, srv, http.MethodGet, kept.GetRef().GetUrl(), nil, "@acme/admin")
	x.Equal(http.StatusOK, res.StatusCode, body)
	x.Equal(string(content), body)
	x.Equal("application/octet-stream", res.Header.Get("Content-Type"))
	x.Equal("attachment", res.Header.Get("Content-Disposition"))
	x.Equal("nosniff", res.Header.Get("X-Content-Type-Options"))

	res, body = send(t, srv, http.MethodGet, path, nil, "@acme/admin", "Range", "bytes=2-5")
	x.Equal(http.StatusPartialContent, res.StatusCode)
	x.Equal("file", body)

	res, body = send(t, srv, http.MethodGet, path, nil, "@acme/admin", "If-None-Match", res.Header.Get("ETag"))
	x.Equal(http.StatusNotModified, res.StatusCode)
	x.Empty(body)

	res, body = send(t, srv, http.MethodHead, path, nil, "@acme/admin")
	x.Equal(http.StatusOK, res.StatusCode)
	x.Empty(body)
	x.EqualValues(len(content), res.ContentLength)
}

// TestAFileIsForWhoeverKnowsItsDigest: with `asset.AnyTenant`. No credential is
// nobody, whom the chain refuses; anybody it admits downloads a file by its
// digest, whichever tenant's namespace the URL names, and puts a file in any
// namespace. What a namespace does not hold is NotFound, in one set of words.
func TestAFileIsForWhoeverKnowsItsDigest(t *testing.T) {
	x := require.New(t)
	b, ctx := filing(t)

	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	x.NoError(err)
	_, err = b.Ungated.Holder().Add(ctx, app.HolderAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: other.GetId()}.Build(),
		Alias:  "admin",
	}.Build())
	x.NoError(err)
	ot, err := pdid.From(other.GetId())
	x.NoError(err)

	b.FileTenants = asset.AnyTenant
	srv := b.serving(t)
	res, body := send(t, srv, http.MethodPost, "/files/"+b.Tenant.String(), strings.NewReader("acme's"), "@acme/admin")
	x.Equal(http.StatusCreated, res.StatusCode, body)
	kept, err := b.Assets.Claim(ctx, b.Tenant, uploaded(t, body))
	x.NoError(err)

	res, _ = send(t, srv, http.MethodPost, "/files/", strings.NewReader("anybody's"), "")
	x.Equal(http.StatusUnauthorized, res.StatusCode)
	res, _ = send(t, srv, http.MethodGet, kept.GetRef().GetUrl(), nil, "")
	x.Equal(http.StatusUnauthorized, res.StatusCode)

	res, body = send(t, srv, http.MethodGet, kept.GetRef().GetUrl(), nil, "@other/admin")
	x.Equal(http.StatusOK, res.StatusCode, body)
	x.Equal("acme's", body)

	missing := string(flob.DigestFromBytes([]byte("never uploaded")))
	theirs, theirsBody := send(t, srv, http.MethodGet, "/files/"+b.Tenant.String()+"/"+missing, nil, "@other/admin")
	none, noneBody := send(t, srv, http.MethodGet, "/files/"+ot.String()+"/"+missing, nil, "@other/admin")
	x.Equal(http.StatusNotFound, theirs.StatusCode, theirsBody)
	x.Equal(none.StatusCode, theirs.StatusCode)
	x.Equal(noneBody, theirsBody)

	res, body = send(t, srv, http.MethodPost, "/files/"+b.Tenant.String(), strings.NewReader("other's"), "@other/admin")
	x.Equal(http.StatusCreated, res.StatusCode, body)
	_, err = b.Assets.Claim(ctx, b.Tenant, uploaded(t, body))
	x.NoError(err, "put in the namespace the path named")
}

// TestAFileIsItsOwnTenantsToReach: the app's handler told nothing. A caller of
// another tenant is refused acme's file by its URL and an upload to acme's
// namespace, as what is not there, though its policy lets it read acme's rows;
// acme's own caller reaches both.
func TestAFileIsItsOwnTenantsToReach(t *testing.T) {
	x := require.New(t)
	b, ctx := filing(t)
	other := b.another(t, ctx, "other")
	_, err := b.Ungated.Holder().Add(ctx, app.HolderAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: other.Bytes()}.Build(),
		Alias:  "admin",
	}.Build())
	x.NoError(err)
	b.Policy = alsoSees{also: b.Tenant}

	srv := b.serving(t)
	res, body := send(t, srv, http.MethodPost, "/files/"+b.Tenant.String(), strings.NewReader("acme's"), "@acme/admin")
	x.Equal(http.StatusCreated, res.StatusCode, body)
	kept, err := b.Assets.Claim(ctx, b.Tenant, uploaded(t, body))
	x.NoError(err)
	at := kept.GetRef().GetUrl()

	res, body = send(t, srv, http.MethodGet, at, nil, "@acme/admin")
	x.Equal(http.StatusOK, res.StatusCode, body)
	res, body = send(t, srv, http.MethodGet, at, nil, "@other/admin")
	x.Equal(http.StatusNotFound, res.StatusCode, body)
	res, body = send(t, srv, http.MethodPost, "/files/"+b.Tenant.String(), strings.NewReader("other's"), "@other/admin")
	x.Equal(http.StatusNotFound, res.StatusCode, body)
}

// TestARowKeepsThePathItWasWrittenAt: the path of `assets.path` is in each
// row's URL, so one written under another is served by nothing here -- and its
// file is held all the same -- until the row is written again with the file it
// holds, which gives it the URL of now.
func TestARowKeepsThePathItWasWrittenAt(t *testing.T) {
	x := require.New(t)
	db, dir := dbOf(t), t.TempDir()
	at := func(path string) (*built, context.Context) {
		return buildFrom(t, cmd.Config{
			Db:     db,
			Watch:  config.WatchConfig{Broker: config.BrokerMemory},
			Assets: config.AssetsConfig{Dir: dir, Path: path},
		})
	}
	b, ctx := at("/assets/")
	res, body := send(t, b.serving(t), http.MethodPost, "/assets/", strings.NewReader("a manual"), "@acme/admin")
	x.Equal(http.StatusCreated, res.StatusCode, body)
	v, err := b.Walled.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Alias:  "arm-01",
		Manual: uploaded(t, body),
	}.Build())
	x.NoError(err)
	old := v.GetManual().GetRef().GetUrl()
	x.True(strings.HasPrefix(old, "/assets/"), old)

	s, err := cmd.Build(ctx, cmd.Config{Db: db, Watch: config.WatchConfig{Broker: config.BrokerMemory}, Assets: config.AssetsConfig{Dir: dir}})
	x.NoError(err)
	t.Cleanup(func() { s.Close() })
	s.Auth = auth.Plain()
	b.Server = s
	srv := b.serving(t)
	res, body = send(t, srv, http.MethodGet, old, nil, "@acme/admin")
	x.Equal(http.StatusNotFound, res.StatusCode, body)
	_, kept, err := pd.AssetErase(ctx, b.Ent, b.Assets, b.Tenant, []string{v.GetManual().GetRef().GetDigest()})
	x.NoError(err)
	x.Len(kept, 1, "a row of the old path refers to its file")

	v, err = b.Walled.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{
		Ref:              app.RobotRef_builder{Id: v.GetId()}.Build(),
		Manual:           v.GetManual(),
		DateUpdatedForce: z.Ptr(true),
	}.Build())
	x.NoError(err)
	x.True(strings.HasPrefix(v.GetManual().GetRef().GetUrl(), "/files/"))
	res, body = send(t, srv, http.MethodGet, v.GetManual().GetRef().GetUrl(), nil, "@acme/admin")
	x.Equal(http.StatusOK, res.StatusCode, body)
	x.Equal("a manual", body)
}

// alsoSees is a policy that allows every call and lets each caller see its
// own tenant and `also`: an operator's, or a tenant shared with.
type alsoSees struct{ also pdid.Id }

func (alsoSees) May(context.Context, gate.Call) error { return nil }

func (p alsoSees) Where(_ context.Context, c gate.Call) (frame.Tenants, error) {
	return frame.Only(c.Tenant, p.also), nil
}

// TestAFileIsHeldToTheTenantsTheAppSays: what
// [TestAFileIsForWhoeverKnowsItsDigest] does, with another rule an app writes
// where it makes its handler -- an upload to the caller's own tenant, and a
// download from any the wall lets it see. A caller of another tenant is
// refused acme's file by its URL and by `@acme`, as a file that is not there,
// and its upload to acme's namespace as a tenant that is not there; its own
// namespace is as before. Given a policy that lets it see acme, it downloads
// acme's file, and still does not upload to it.
func TestAFileIsHeldToTheTenantsTheAppSays(t *testing.T) {
	x := require.New(t)
	b, ctx := filing(t)

	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	x.NoError(err)
	_, err = b.Ungated.Holder().Add(ctx, app.HolderAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: other.GetId()}.Build(),
		Alias:  "admin",
	}.Build())
	x.NoError(err)
	ot, err := pdid.From(other.GetId())
	x.NoError(err)

	b.FileTenants = asset.ByMethod(asset.OwnTenant, asset.InScope)
	srv := b.serving(t)

	res, body := send(t, srv, http.MethodPost, "/files/@acme", strings.NewReader("acme's"), "@acme/admin")
	x.Equal(http.StatusCreated, res.StatusCode, body)
	kept, err := b.Assets.Claim(ctx, b.Tenant, uploaded(t, body))
	x.NoError(err)
	digest := kept.GetRef().GetDigest()

	missing := string(flob.DigestFromBytes([]byte("never uploaded")))
	_, notHeld := send(t, srv, http.MethodGet, "/files/"+ot.String()+"/"+missing, nil, "@other/admin")
	for _, p := range []string{kept.GetRef().GetUrl(), "/files/@acme/" + digest, "/files/" + b.Tenant.String() + "/" + missing} {
		res, body = send(t, srv, http.MethodGet, p, nil, "@other/admin")
		x.Equal(http.StatusNotFound, res.StatusCode, "%s: %s", p, body)
		x.Equal(notHeld, body, "%s: as a file that is not there", p)
	}

	_, noTenant := send(t, srv, http.MethodPost, "/files/@nobody", strings.NewReader("x"), "@other/admin")
	res, body = send(t, srv, http.MethodPost, "/files/"+b.Tenant.String(), strings.NewReader("other's"), "@other/admin")
	x.Equal(http.StatusNotFound, res.StatusCode, body)
	x.Equal(noTenant, body)
	_, err = b.Assets.Claim(ctx, b.Tenant, uploaded(t, `{"ref":{"digest":"`+string(flob.DigestFromBytes([]byte("other's")))+`"}}`))
	x.Equal(codes.FailedPrecondition, status.Code(err), "nothing came into acme's namespace")

	for _, p := range []string{"/files/_", "/files/@other", "/files/" + ot.String()} {
		res, body = send(t, srv, http.MethodPost, p, strings.NewReader("other's own"), "@other/admin")
		x.Contains([]int{http.StatusCreated, http.StatusOK}, res.StatusCode, "%s: %s", p, body)
	}
	res, body = send(t, srv, http.MethodGet, "/files/_/"+string(flob.DigestFromBytes([]byte("other's own"))), nil, "@other/admin")
	x.Equal(http.StatusOK, res.StatusCode, body)

	// The wall's answer for the method, which is the policy's: the files
	// follow what it lets the caller see.
	b.Policy = alsoSees{also: b.Tenant}
	srv = b.serving(t)
	res, body = send(t, srv, http.MethodGet, kept.GetRef().GetUrl(), nil, "@other/admin")
	x.Equal(http.StatusOK, res.StatusCode, body)
	x.Equal("acme's", body)
	res, body = send(t, srv, http.MethodPost, "/files/"+b.Tenant.String(), strings.NewReader("other's"), "@other/admin")
	x.Equal(http.StatusNotFound, res.StatusCode, "an upload is its own tenant's: %s", body)
}

// refusesOne is a policy that refuses one method and allows every other, and
// says which it was asked of.
type refusesOne struct {
	method string

	mu    sync.Mutex
	asked []string
}

func (p *refusesOne) May(_ context.Context, c gate.Call) error {
	p.mu.Lock()
	p.asked = append(p.asked, c.Action)
	p.mu.Unlock()

	if c.Action == p.method {
		return status.Errorf(codes.PermissionDenied, "%s: not here", c.Action)
	}

	return nil
}

func (p *refusesOne) Where(_ context.Context, c gate.Call) (frame.Tenants, error) {
	return frame.Only(c.Tenant), nil
}

// TestAPolicyDecidesTheFileMethods: an upload and a download are asked of a
// policy by their names, as any call is.
func TestAPolicyDecidesTheFileMethods(t *testing.T) {
	x := require.New(t)
	b, ctx := filing(t)

	digest := upload(t, b, ctx, "already here")

	p := &refusesOne{method: asset.MethodUpload}
	b.Policy = p
	srv := b.serving(t)

	res, body := send(t, srv, http.MethodPost, "/files/", strings.NewReader("x"), "@acme/admin")
	x.Equal(http.StatusForbidden, res.StatusCode, body)
	x.Equal("permission_denied", codeOf(t, body))

	// And the other is allowed, which is what this app's own policy -- none
	// -- does for both.
	res, body = send(t, srv, http.MethodGet, "/files/"+b.Tenant.String()+"/"+digest, nil, "@acme/admin")
	x.Equal(http.StatusOK, res.StatusCode, body)

	x.Equal([]string{asset.MethodUpload, asset.MethodDownload}, p.asked)
}

// upload puts `content` in the tenant's namespace and claims it, as an app's
// write would, and answers with its digest.
func upload(t *testing.T, b *built, ctx context.Context, content string) string {
	t.Helper()
	a, _, err := b.Assets.Upload(ctx, b.Tenant, strings.NewReader(content))
	require.NoError(t, err)
	_, err = b.Assets.Claim(ctx, b.Tenant, a)
	require.NoError(t, err)

	return a.GetRef().GetDigest()
}

// TestTheFileMethodsDrawOnTheCallersBucket: one limiter, the gRPC server's,
// and an upload is a call of it as an RPC is.
func TestTheFileMethodsDrawOnTheCallersBucket(t *testing.T) {
	x := require.New(t)
	b, ctx := filing(t)
	digest := upload(t, b, ctx, "here")

	srv := b.servingAs(t, cmd.Config{Server: config.ServerConfig{
		AllowGeneralWrites: true,
		Limit:              config.LimitConfig{Rate: 0.001, Burst: 2},
	}})

	code, body := call(t, srv, "/app.RobotService/List", `{}`, "@acme/admin")
	x.Equal(http.StatusOK, code, body)
	res, body := send(t, srv, http.MethodPost, "/files/", strings.NewReader("x"), "@acme/admin")
	x.Equal(http.StatusCreated, res.StatusCode, body)

	// Two of two: the upload took the second, so the RPC has none.
	code, body = call(t, srv, "/app.RobotService/List", `{}`, "@acme/admin")
	x.Equal(http.StatusTooManyRequests, code, body)
	res, body = send(t, srv, http.MethodGet, "/files/"+b.Tenant.String()+"/"+digest, nil, "@acme/admin")
	x.Equal(http.StatusTooManyRequests, res.StatusCode, body)
	x.Equal("resource_exhausted", codeOf(t, body))
}

// TestAFileTooLargeOrOfAnotherTypeIsNotKept.
func TestAFileTooLargeOrOfAnotherTypeIsNotKept(t *testing.T) {
	x := require.New(t)
	b, ctx := filing(t, func(c *config.AssetsConfig) { c.MaxUploadSize = 8 })
	srv := b.serving(t)

	content := "nine byte"
	res, body := send(t, srv, http.MethodPost, "/files/", strings.NewReader(content), "@acme/admin")
	x.Equal(http.StatusRequestEntityTooLarge, res.StatusCode, body)
	x.Equal("resource_exhausted", codeOf(t, body))

	// Streamed, with no length to refuse it by: found out by reading.
	res, body = send(t, srv, http.MethodPost, "/files/", io.MultiReader(strings.NewReader(content)), "@acme/admin")
	x.Equal(http.StatusRequestEntityTooLarge, res.StatusCode, body)

	_, err := b.Assets.Claim(ctx, b.Tenant, pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{
		Digest: string(flob.DigestFromBytes([]byte(content))),
	}.Build()}.Build())
	x.Equal(codes.FailedPrecondition, status.Code(err), "nothing of it was kept")

	res, body = send(t, srv, http.MethodPost, "/files/", strings.NewReader("x"), "@acme/admin", "Content-Type", "multipart/form-data; boundary=x")
	x.Equal(http.StatusUnsupportedMediaType, res.StatusCode, body)
}

// TestAnUploadOutlastsTheCallTimeout: the chain's deadline is the admission's,
// and a file that takes longer to arrive is not cut by it.
func TestAnUploadOutlastsTheCallTimeout(t *testing.T) {
	x := require.New(t)
	b, ctx := filing(t)
	srv := b.servingAs(t, cmd.Config{Server: config.ServerConfig{AllowGeneralWrites: true, Timeout: 100 * time.Millisecond}})

	r, w := io.Pipe()
	go func() {
		for range 6 {
			time.Sleep(60 * time.Millisecond)
			_, _ = w.Write([]byte("slow "))
		}
		w.Close()
	}()

	res, body := send(t, srv, http.MethodPost, "/files/", r, "@acme/admin")
	x.Equal(http.StatusCreated, res.StatusCode, body)

	kept, err := b.Assets.Claim(ctx, b.Tenant, uploaded(t, body))
	x.NoError(err)
	x.EqualValues(len("slow ")*6, kept.GetRef().GetSize())
}

// TestASessionCookieIsAnsweredOnAFileRequest: what the chain says back -- a
// dead session's cookie cleared, on the way to a 401 -- reaches the browser
// from a file request as it does from a call.
func TestASessionCookieIsAnsweredOnAFileRequest(t *testing.T) {
	x := require.New(t)
	b, _ := filing(t)
	srv, c := b.browsing(t)

	x.Equal(http.StatusNoContent, signedIn(t, c, srv, b.Holder.String()))
	res, body := sendBy(t, c, srv, http.MethodPost, "/files/", strings.NewReader("x"), "")
	x.Equal(http.StatusCreated, res.StatusCode, body)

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

	res, body = sendBy(t, c, srv, http.MethodPost, "/files/", strings.NewReader("x"), "")
	x.Equal(http.StatusUnauthorized, res.StatusCode, body)
	x.Contains(res.Header.Get("Set-Cookie"), cookies[0].Name+"=")
	x.Empty(c.Jar.Cookies(u), "the browser was told to drop it")
}

// TestAPageOnAnotherOriginReadsTheDigest: the preflight allows what a page
// asks a download with, and the answer shows it the ETag.
func TestAPageOnAnotherOriginReadsTheDigest(t *testing.T) {
	x := require.New(t)
	b, _ := filing(t)
	srv := b.serving(t)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodOptions, srv.URL+"/files/", nil)
	x.NoError(err)
	req.Header.Set("Origin", "http://localhost:5173")
	req.Header.Set("Access-Control-Request-Method", http.MethodGet)
	req.Header.Set("Access-Control-Request-Headers", "range, if-none-match")
	res, err := http.DefaultClient.Do(req)
	x.NoError(err)
	res.Body.Close()
	x.Equal(http.StatusNoContent, res.StatusCode)
	allowed := strings.Split(strings.ToLower(res.Header.Get("Access-Control-Allow-Headers")), ", ")
	x.Contains(allowed, "range")
	x.Contains(allowed, "if-none-match")

	res, body := send(t, srv, http.MethodPost, "/files/", strings.NewReader("x"), "@acme/admin", "Origin", "http://localhost:5173")
	x.Equal(http.StatusCreated, res.StatusCode, body)
	x.Equal("http://localhost:5173", res.Header.Get("Access-Control-Allow-Origin"))
	exposed := strings.Split(res.Header.Get("Access-Control-Expose-Headers"), ", ")
	x.Contains(exposed, "ETag")
	x.Contains(exposed, "Content-Range")
	x.Contains(exposed, "Accept-Ranges")
	x.NotEmpty(res.Header.Get("ETag"))
}

// TestNoDirectoryIsNoStart: this app's schema has files, which its gate
// claims as a write sets them (payday#413), so a deployment that names
// nowhere to keep them is refused as it starts, told what to write -- and one
// that keeps them and has no listener to serve them on is refused too.
func TestNoDirectoryIsNoStart(t *testing.T) {
	x := require.New(t)

	_, err := cmd.Build(t.Context(), cmd.Config{
		Db:    dbOf(t),
		Watch: config.WatchConfig{Broker: config.BrokerMemory},
	})
	x.ErrorContains(err, "app.Robot.manual")
	x.ErrorContains(err, "name a directory in `assets.dir`")
	x.ErrorContains(err, "`assets.database: true`")

	b, _ := filing(t)

	l, err := net.Listen("tcp", "127.0.0.1:0")
	x.NoError(err)
	defer l.Close()
	err = b.Serve(t.Context(), cmd.Config{}, l)
	x.ErrorContains(err, "server.http.addr")
}

// TestTheFilesAreKeptInOnePlace: a directory and the database both is
// refused as the app is built, naming both.
func TestTheFilesAreKeptInOnePlace(t *testing.T) {
	_, err := cmd.Build(t.Context(), cmd.Config{
		Db:     dbOf(t),
		Watch:  config.WatchConfig{Broker: config.BrokerMemory},
		Assets: config.AssetsConfig{Dir: t.TempDir(), Database: true},
	})
	require.ErrorContains(t, err, "assets.dir and assets.database")
}

// TestAFileInTheDatabaseIsInItsTablesForTheNextProcess: under `database:
// true` an upload and its claim are rows beside the app's, made when the
// app's tables are and not before, and a second process on the same database
// -- the next start, or another replica -- serves the file the first was sent.
func TestAFileInTheDatabaseIsInItsTablesForTheNextProcess(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	db := dbOf(t)
	c := cmd.Config{
		Db:     db,
		Watch:  config.WatchConfig{Broker: config.BrokerMemory},
		Assets: config.AssetsConfig{Database: true},
	}

	// Built and not migrated, as a process that serves with `db.migrate`
	// off: its files' tables are no more made than its own.
	s, err := cmd.Build(ctx, c)
	x.NoError(err)
	var n int
	x.Error(s.Db.QueryRowContext(ctx, `SELECT count(*) FROM flob_meta`).Scan(&n), "no table before the migration")
	x.NoError(s.Close())

	b, _ := buildFrom(t, c)
	srv := b.serving(t)

	content := []byte("a file kept beside the rows")
	res, body := send(t, srv, http.MethodPost, "/files/", bytes.NewReader(content), "@acme/admin")
	x.Equal(http.StatusCreated, res.StatusCode, body)
	kept, err := b.Assets.Claim(ctx, b.Tenant, uploaded(t, body))
	x.NoError(err)

	x.NoError(b.Db.QueryRowContext(ctx, `SELECT count(*) FROM flob_ref`).Scan(&n))
	x.Equal(1, n, "the upload's, which the claim found where it was")
	x.NoError(b.Db.QueryRowContext(ctx, `SELECT count(*) FROM flob_blob`).Scan(&n))
	x.Equal(1, n, "one copy of the bytes")

	again, _ := buildFrom(t, c)
	res, body = send(t, again.serving(t), http.MethodGet, kept.GetRef().GetUrl(), nil, "@acme/admin")
	x.Equal(http.StatusOK, res.StatusCode, body)
	x.Equal(string(content), body)
}

// TestAFileIsNamedByAliasOrAsTheCallersOwn: `@acme` is the tenant of that
// alias, by this app's own lookup, and `_` the caller's; each for an upload,
// an ask and a download. An alias of nobody is a file that is not there, and
// what the server writes holds the identifier.
func TestAFileIsNamedByAliasOrAsTheCallersOwn(t *testing.T) {
	x := require.New(t)
	b, ctx := filing(t)
	srv := b.serving(t)
	content := "named by alias"
	digest := string(flob.DigestFromBytes([]byte(content)))

	res, body := send(t, srv, http.MethodPost, "/files/@acme", strings.NewReader(content), "@acme/admin")
	x.Equal(http.StatusCreated, res.StatusCode, body)
	_, _, _, err := b.Assets.Open(ctx, b.Tenant, digest)
	x.NoError(err, "in acme's namespace")

	for _, p := range []string{"/files/@acme/" + digest, "/files/_/" + digest, b.Assets.URL(b.Tenant, digest)} {
		res, body = send(t, srv, http.MethodGet, p, nil, "@acme/admin")
		x.Equal(http.StatusOK, res.StatusCode, "%s: %s", p, body)
		x.Equal(content, body)
	}

	res, body = send(t, srv, http.MethodPost, "/files/@acme", strings.NewReader(`{"ref": {"digest": "`+string(flob.DigestFromBytes([]byte("asked")))+`", "size": "5"}}`), "@acme/admin", "Content-Type", "application/json")
	x.Equal(http.StatusOK, res.StatusCode, body)
	x.JSONEq(`{"upload": {"method": "POST", "url": "/files/`+b.Tenant.String()+`"}}`, body)

	missing := string(flob.DigestFromBytes([]byte("nowhere")))
	none, noneBody := send(t, srv, http.MethodGet, b.Assets.URL(b.Tenant, missing), nil, "@acme/admin")
	nobody, nobodyBody := send(t, srv, http.MethodGet, "/files/@nobody/"+digest, nil, "@acme/admin")
	x.Equal(http.StatusNotFound, nobody.StatusCode, nobodyBody)
	x.Equal(none.StatusCode, nobody.StatusCode)
	x.Equal(noneBody, nobodyBody)

	res, body = send(t, srv, http.MethodGet, "/files/@acme/"+digest, nil, "")
	x.Equal(http.StatusUnauthorized, res.StatusCode, body)
}
