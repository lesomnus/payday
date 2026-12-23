package cmd_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lesomnus/flob"
	"github.com/lesomnus/xli"
	"github.com/lesomnus/xli/xlitest"
	"github.com/lesomnus/z"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/asset"
	"github.com/lesomnus/payday/asset/assetclient"
	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/gate"
	"github.com/lesomnus/payday/pdcmd"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"

	app "github.com/lesomnus/payday/internal/apptest"
)

// The clients of files (payday#415): Go's `assetclient` and the command line's
// `"@path"`, against the app as it is served -- its HTTP listener for the
// files and its gRPC server for the rows, both through the app's chain.

// filesOf is a file client of `srv` as `as`, or as nobody for "".
func filesOf(t *testing.T, srv *httptest.Server, as string) *assetclient.Client {
	t.Helper()

	opts := []assetclient.Option{}
	if as != "" {
		opts = append(opts, assetclient.WithAuth(auth.PlainProvider(as)))
	}
	c, err := assetclient.New(srv.URL, opts...)
	require.NoError(t, err)

	return c
}

// TestTheGoClientGoesUpAndComesDown: uploaded by the client, written on a row
// by a call, read back, and downloaded by the client the same.
func TestTheGoClientGoesUpAndComesDown(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	c := filesOf(t, b.serving(t), "@acme/admin")
	robots := app.NewRobotServiceClient(b.dialed(t, ctx))
	content := []byte("how to keep a robot, from Go")

	up, err := c.Upload(ctx, bytes.NewReader(content), assetclient.Name("manual.txt"), assetclient.MediaType("text/plain"))
	x.NoError(err)

	v, err := robots.Add(b.travels(ctx), app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Alias:  "arm-01",
		Manual: up,
	}.Build())
	x.NoError(err)
	got, err := robots.Get(b.travels(ctx), app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: v.GetId()}.Build()}.Build())
	x.NoError(err)
	x.Equal("manual.txt", got.GetManual().GetName())
	x.Equal("text/plain", got.GetManual().GetMediaType())
	x.Equal(b.Assets.URL(b.Tenant, up.GetRef().GetDigest()), got.GetManual().GetRef().GetUrl())

	r, err := c.Download(ctx, got.GetManual())
	x.NoError(err)
	defer r.Close()
	down, err := io.ReadAll(r)
	x.NoError(err)
	x.Equal(content, down)
}

// TestTheGoClientIsRefusedByCode: each refusal is a status of the code the
// server refused with -- no credential, too large, a file not there -- and
// the write the upload was for is refused at its field.
func TestTheGoClientIsRefusedByCode(t *testing.T) {
	b, ctx := filing(t, func(c *config.AssetsConfig) { c.MaxUploadSize = 8 })
	srv := b.serving(t)
	c := filesOf(t, srv, "@acme/admin")

	t.Run("no credential", func(t *testing.T) {
		_, err := filesOf(t, srv, "").Upload(ctx, strings.NewReader("x"))
		require.Equal(t, codes.Unauthenticated, status.Code(err), err)
	})
	t.Run("too large", func(t *testing.T) {
		_, err := c.Upload(ctx, strings.NewReader("nine byte"))
		require.Equal(t, codes.ResourceExhausted, status.Code(err), err)
	})
	t.Run("a file not there", func(t *testing.T) {
		a := pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Url: b.Assets.URL(b.Tenant, string(flob.DigestFromBytes([]byte("never"))))}.Build()}.Build()
		_, err := c.Download(ctx, a)
		require.Equal(t, codes.NotFound, status.Code(err), err)
	})
	t.Run("a name that is not one, at the write", func(t *testing.T) {
		up, err := c.Upload(ctx, strings.NewReader("x"), assetclient.Name("a/b"))
		require.NoError(t, err)
		_, err = b.Walled.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{
			Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
			Alias:  "arm-01",
			Manual: up,
		}.Build())
		require.Equal(t, codes.InvalidArgument, status.Code(err), err)
		require.Equal(t, []string{"manual.name"}, violated(err))
	})
}

// callCounting is a connection that counts the calls made on it.
type callCounting struct {
	grpc.ClientConnInterface
	n atomic.Int32
}

func (c *callCounting) Invoke(ctx context.Context, method string, args, reply any, opts ...grpc.CallOption) error {
	c.n.Add(1)
	return c.ClientConnInterface.Invoke(ctx, method, args, reply, opts...)
}

// written is a file of `content` named `name`, in a directory of the test's.
func written(t *testing.T, name string, content []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(p, content, 0o600))

	return p
}

// TestACommandUploadsAFileItNames: `"@path"` where a `payday.Asset` is
// expected is that file, uploaded by the client the tree was handed and
// written as the `ref` the upload answered, with the file's name and the type
// its extension says.
func TestACommandUploadsAFileItNames(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	var uploads atomic.Int32
	srv := b.serving(t)
	counted := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uploads.Add(1)
		srv.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(counted.Close)

	content := []byte("%PDF-1.7 how to keep a robot")
	p := written(t, "manual.pdf", content)

	opts := pdcmd.Options{Files: pdcmd.StaticFiles(filesOf(t, counted, "@acme/admin"))}
	got := xlitest.Harness{Cmd: rooted(t, b.dialed(t, ctx), opts), Ctx: b.travels(ctx)}.
		Run(t, "robot", "add", "-o", "json", "@acme/arm-01", `{"manual": "@`+p+`"}`)
	x.NoError(got.Err, got.Stderr)
	x.EqualValues(2, uploads.Load(), "the file was not asked about and sent over HTTP")

	v, err := b.Walled.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Alias:  z.Ptr("arm-01"),
	}.Build()}.Build()}.Build())
	x.NoError(err)
	x.Equal(string(flob.DigestFromBytes(content)), v.GetManual().GetRef().GetDigest())
	x.Equal("manual.pdf", v.GetManual().GetName())
	x.Equal("application/pdf", v.GetManual().GetMediaType())
	x.Contains(got.Stdout, v.GetManual().GetRef().GetUrl())

	// And a patch, as the issue writes it, with an extension the table does
	// not know: no type at all, rather than a guess.
	other := []byte("revised")
	q := written(t, "manual.rev7", other)
	got = xlitest.Harness{Cmd: rooted(t, b.dialed(t, ctx), opts), Ctx: b.travels(ctx)}.
		Run(t, "robot", "patch", "@acme/arm-01", `{"manual": "@`+q+`", "date_updated_force": true}`)
	x.NoError(got.Err, got.Stderr)
	v, err = b.Walled.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: v.GetId()}.Build()}.Build())
	x.NoError(err)
	x.Equal(string(flob.DigestFromBytes(other)), v.GetManual().GetRef().GetDigest())
	x.Equal("manual.rev7", v.GetManual().GetName())
	x.Empty(v.GetManual().GetMediaType())
}

// TestACommandWithNoClientSendsTheFileInTheCall: with no client the file's
// bytes are written inside the call, and the server keeps them as it keeps an
// upload; one larger than it takes there is refused by the server, saying
// what the command was missing.
func TestACommandWithNoClientSendsTheFileInTheCall(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	content := []byte("small enough for the call")
	p := written(t, "note.txt", content)

	got := xlitest.Harness{Cmd: rooted(t, b.dialed(t, ctx)), Ctx: b.travels(ctx)}.
		Run(t, "robot", "add", "@acme/arm-01", `{"manual": "@`+p+`"}`)
	x.NoError(got.Err, got.Stderr)

	v, err := b.Walled.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Alias:  z.Ptr("arm-01"),
	}.Build()}.Build()}.Build())
	x.NoError(err)
	x.Equal("note.txt", v.GetManual().GetName())
	x.Equal("text/plain", v.GetManual().GetMediaType())
	r, _, _, err := b.Assets.Open(ctx, b.Tenant, v.GetManual().GetRef().GetDigest())
	x.NoError(err)
	defer r.Close()
	kept, err := io.ReadAll(r)
	x.NoError(err)
	x.Equal(content, kept)

	large := written(t, "large.bin", bytes.Repeat([]byte{7}, 70<<10))
	got = xlitest.Harness{Cmd: rooted(t, b.dialed(t, ctx)), Ctx: b.travels(ctx)}.
		Run(t, "robot", "add", "@acme/arm-02", `{"manual": "@`+large+`"}`)
	x.Error(got.Err)
	x.Equal(codes.InvalidArgument, status.Code(got.Err), got.Err)
	x.Equal([]string{"manual.embedded"}, violated(got.Err))
	x.Contains(got.Err.Error(), large)
	x.Contains(got.Err.Error(), "server's HTTP address")
}

// TestACommandRefusesAFileItCannotReadBeforeAnyCall: a file not there, or a
// directory, is the command line's mistake, said before anything is uploaded
// or called -- even with another file before it that could be.
func TestACommandRefusesAFileItCannotReadBeforeAnyCall(t *testing.T) {
	b, ctx := build(t)
	var uploads atomic.Int32
	srv := b.serving(t)
	counted := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uploads.Add(1)
		srv.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(counted.Close)
	there := written(t, "there.txt", []byte("there"))
	missing := filepath.Join(t.TempDir(), "missing.pdf")

	for what, reqs := range map[string][]string{
		"missing":   {`{"manual": "@` + missing + `"}`},
		"directory": {`{"manual": "@` + t.TempDir() + `"}`},
		"the second of two": {
			`{"manual": "@` + there + `"}`,
			`{"manual": "@` + missing + `"}`,
		},
	} {
		t.Run(what, func(t *testing.T) {
			x := require.New(t)
			conn := &callCounting{ClientConnInterface: b.dialed(t, ctx)}
			tree, err := pdcmd.New(pdcmd.Static(conn), pdcmd.Options{Files: pdcmd.StaticFiles(filesOf(t, counted, "@acme/admin"))})
			x.NoError(err)

			got := xlitest.Harness{Cmd: &xli.Command{Name: "app", Commands: tree.Commands()}, Ctx: b.travels(ctx)}.
				Run(t, append([]string{"robot", "add", "@acme/arm-01"}, reqs...)...)
			x.Error(got.Err)
			x.Contains(got.Err.Error(), "REQ: manual:")
			x.Zero(conn.n.Load(), "a call was made")
			x.Zero(uploads.Load(), "a file was uploaded")
		})
	}
}

// TestAStrictRequestNamesNoFile: `--in protojson` reads no `"@path"`, as it
// reads no reference -- a string is not a `payday.Asset` in protojson.
func TestAStrictRequestNamesNoFile(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	p := written(t, "note.txt", []byte("x"))

	got := xlitest.Harness{Cmd: rooted(t, b.dialed(t, ctx)), Ctx: b.travels(ctx)}.
		Run(t, "robot", "add", "--in", "protojson", "@acme/arm-01", `{"manual": "@`+p+`"}`)
	x.Error(got.Err)
	x.Contains(got.Err.Error(), "REQ:")

	_, err := b.Walled.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Alias:  z.Ptr("arm-01"),
	}.Build()}.Build()}.Build())
	x.Equal(codes.NotFound, status.Code(err))
}

// seesBoth is a policy under which every caller sees two tenants: a
// headquarters' operator, who writes in a tenant other than their own.
type seesBoth struct{ a, b pdid.Id }

func (seesBoth) May(context.Context, gate.Call) error { return nil }

func (p seesBoth) Where(context.Context, gate.Call) (frame.Tenants, error) {
	return frame.Only(p.a, p.b), nil
}

// TestACommandUploadsForTheTenantItIsTold: a caller who sees two tenants
// attaches a file to a row of the one that is not their own. Without
// --files-for the file goes to their own tenant's namespace, which the row
// does not take from, and the refusal says to name the row's; with it, to the
// row's, which it takes.
func TestACommandUploadsForTheTenantItIsTold(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	other := b.another(t, ctx, "other")
	b.Policy = seesBoth{b.Tenant, other}

	content := []byte("a manual for the other tenant's arm")
	p := written(t, "manual.pdf", content)

	// A server told nothing takes files for the caller's own tenant alone.
	closed := xlitest.Harness{Cmd: rooted(t, b.dialed(t, ctx), pdcmd.Options{Files: pdcmd.StaticFiles(filesOf(t, b.serving(t), "@acme/admin"))}), Ctx: b.travels(ctx)}.
		Run(t, "robot", "add", "--files-for", other.String(), "@other/arm-01", `{"manual": "@`+p+`"}`)
	x.Equal(codes.NotFound, status.Code(closed.Err), closed.Err)
	x.ErrorContains(closed.Err, "the server takes no file from this caller for tenant "+other.String())

	b.FileTenants = asset.InScope
	opts := pdcmd.Options{Files: pdcmd.StaticFiles(filesOf(t, b.serving(t), "@acme/admin"))}
	conn := b.dialed(t, ctx)

	// Without the flag, to the caller's own tenant, which a row of the
	// other does not take a file from.
	got := xlitest.Harness{Cmd: rooted(t, conn, opts), Ctx: b.travels(ctx)}.
		Run(t, "robot", "add", "@other/arm-01", `{"manual": "@`+p+`"}`)
	x.Error(got.Err)
	x.Equal(codes.FailedPrecondition, status.Code(got.Err), got.Err)
	x.Contains(got.Err.Error(), "manual.ref.digest")
	x.Contains(got.Err.Error(), "was uploaded for the caller's own tenant, and a row takes only a file uploaded for its own: for a row of another tenant, say that tenant with --files-for <tenant>")
	_, err := b.Ungated.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{
		Tenant: app.TenantRef_builder{Id: other.Bytes()}.Build(),
		Alias:  z.Ptr("arm-01"),
	}.Build()}.Build()}.Build())
	x.Equal(codes.NotFound, status.Code(err), "the refused write stored a row")

	// With it, to the row's.
	for _, alias := range []string{"arm-01", "arm-03"} {
		got = xlitest.Harness{Cmd: rooted(t, conn, opts), Ctx: b.travels(ctx)}.
			Run(t, "robot", "add", "--files-for", other.String(), "@other/"+alias, `{"manual": "@`+p+`"}`)
		x.NoError(got.Err, got.Stderr)
	}

	for _, alias := range []string{"arm-01", "arm-03"} {
		v, err := b.Ungated.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{
			Tenant: app.TenantRef_builder{Id: other.Bytes()}.Build(),
			Alias:  z.Ptr(alias),
		}.Build()}.Build()}.Build())
		x.NoError(err)
		x.Equal(string(flob.DigestFromBytes(content)), v.GetManual().GetRef().GetDigest())
		x.Equal(b.Assets.URL(other, v.GetManual().GetRef().GetDigest()), v.GetManual().GetRef().GetUrl())
	}

	// An identifier of something else is the command line's mistake, refused
	// as a wrong flag is.
	got = xlitest.Harness{Cmd: rooted(t, conn, opts), Ctx: b.travels(ctx)}.
		Run(t, "robot", "add", "--files-for", b.Holder.String(), "@other/arm-02", `{"manual": "@`+p+`"}`)
	var usage *xli.UsageError
	x.ErrorAs(got.Err, &usage)
	x.Contains(got.Err.Error(), "--files-for")
}
