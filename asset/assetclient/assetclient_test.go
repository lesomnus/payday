package assetclient_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lesomnus/flob"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/asset"
	"github.com/lesomnus/payday/asset/assetclient"
	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/grpcx"
	"github.com/lesomnus/payday/pderr"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
)

// The client against the `asset` package's own handler, on a memory store,
// with a chain made by hand that believes `authorization: Plain <tenant>`:
// what the client sends is what the handler reads, and what the handler
// answers is what the client reads. `internal/apptest/cmd` has it against the
// app, behind the app's chain.

// believing is a chain that frames a call as the tenant its `authorization`
// names, seeing that tenant and `also`, and refuses one that names none.
func believing(also ...pdid.Id) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		v, ok := strings.CutPrefix(strings.Join(md.Get(auth.Header), ""), auth.PlainScheme+" ")
		if !ok {
			return nil, status.Error(codes.Unauthenticated, "say who you are")
		}
		tenant, err := pdid.Parse(v)
		if err != nil {
			return nil, status.Error(codes.Unauthenticated, "not a tenant")
		}

		f := frame.New(pdid.New(pdid.Domain(2)), tenant, frame.Whole()).WithScope(frame.Only(append([]pdid.Id{tenant}, also...)...))
		return next(frame.Into(ctx, f), req)
	}
}

type served struct {
	store  *asset.Store
	srv    *httptest.Server
	tenant pdid.Id
}

func serve(t *testing.T, o asset.Options, chain ...grpc.UnaryServerInterceptor) *served {
	t.Helper()
	return serveWith(t, o, nil, chain...)
}

// serveWith is [serve] with the handler given `opts`.
func serveWith(t *testing.T, o asset.Options, opts []asset.HandlerOption, chain ...grpc.UnaryServerInterceptor) *served {
	t.Helper()
	s, err := asset.New(flob.NewMemStores(), o)
	require.NoError(t, err)

	mux := http.NewServeMux()
	asset.NewHandler(context.Background(), s, grpcx.ChainUnary(chain), opts...).Mount(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	return &served{store: s, srv: srv, tenant: pdid.New(pdid.Domain(1))}
}

func (s *served) client(t *testing.T, opts ...assetclient.Option) *assetclient.Client {
	t.Helper()
	c, err := assetclient.New(s.srv.URL, append([]assetclient.Option{assetclient.WithAuth(auth.PlainProvider(s.tenant.String()))}, opts...)...)
	require.NoError(t, err)

	return c
}

// TestAFileGoesUpAndComesDown: the round, with the claim a row's write makes
// in between, made here by hand.
func TestAFileGoesUpAndComesDown(t *testing.T) {
	x := require.New(t)
	s := serve(t, asset.Options{}, believing())
	c := s.client(t)
	content := []byte("how to keep a robot")

	up, err := c.Upload(t.Context(), bytes.NewReader(content), assetclient.Name("manual.txt"), assetclient.MediaType("text/plain"))
	x.NoError(err)
	x.Equal(string(flob.DigestFromBytes(content)), up.GetRef().GetDigest())
	x.EqualValues(len(content), up.GetRef().GetSize())
	x.Empty(up.GetRef().GetUrl(), "nothing downloads an upload until a row claims it")
	x.Equal("manual.txt", up.GetName())
	x.Equal("text/plain", up.GetMediaType())

	_, err = c.URL(up)
	x.Equal(codes.FailedPrecondition, status.Code(err), err)

	row, err := s.store.Claim(t.Context(), s.tenant, up)
	x.NoError(err)

	u, err := c.URL(row)
	x.NoError(err)
	x.Equal(s.srv.URL+s.store.URL(s.tenant, up.GetRef().GetDigest()), u)

	r, err := c.Download(t.Context(), row)
	x.NoError(err)
	got, err := io.ReadAll(r)
	x.NoError(err)
	x.NoError(r.Close())
	x.Equal(content, got)
}

// TestTheCredentialIsTheCallsOne: what the provider puts on a call is what the
// request carries, a `-bin` value among it; with none, the handler's chain
// refuses as it would a call.
func TestTheCredentialIsTheCallsOne(t *testing.T) {
	x := require.New(t)

	var said atomic.Value
	s := serve(t, asset.Options{}, func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		said.Store(md.Get("trace-bin"))
		return next(ctx, req)
	}, believing())

	anon, err := assetclient.New(s.srv.URL)
	x.NoError(err)
	_, err = anon.Upload(t.Context(), strings.NewReader("x"))
	x.Equal(codes.Unauthenticated, status.Code(err), err)
	x.Equal("say who you are", status.Convert(err).Message())

	ctx := metadata.AppendToOutgoingContext(t.Context(), "trace-bin", "\x00\x01binary")
	_, err = s.client(t).Upload(ctx, strings.NewReader("x"))
	x.NoError(err)
	x.Equal([]string{"\x00\x01binary"}, said.Load())
}

// TestARefusalIsTheStatusTheServerRefusedWith: every code the handler can
// answer, read back as that code, its message and its details -- so
// `status.Code` and `pderr.Violations` read a refusal of a file as they read
// one of a call. This is what holds the client's table of code names to the
// handler's.
func TestARefusalIsTheStatusTheServerRefusedWith(t *testing.T) {
	for c := codes.Canceled; c <= codes.Unauthenticated; c++ {
		t.Run(c.String(), func(t *testing.T) {
			x := require.New(t)
			var refused error = status.Error(c, "refused with "+c.String())
			if c == codes.InvalidArgument {
				refused = pderr.Invalidf("manual.name", "not a name")
			}

			s := serve(t, asset.Options{}, believing(), func(context.Context, any, *grpc.UnaryServerInfo, grpc.UnaryHandler) (any, error) {
				return nil, refused
			})
			_, err := s.client(t).Upload(t.Context(), strings.NewReader("x"))
			x.Equal(c, status.Code(err), err)
			x.Equal(status.Convert(refused).Message(), status.Convert(err).Message())
			x.Equal(pderr.Violations(refused), pderr.Violations(err))
		})
	}
}

// TestTheRefusalsOfTheWire: what the handler refuses before or beside the
// chain -- too large, a file not there -- each the code it is.
func TestTheRefusalsOfTheWire(t *testing.T) {
	other := pdid.New(pdid.Domain(1))

	t.Run("too large, said up front", func(t *testing.T) {
		s := serve(t, asset.Options{UploadLimit: 4}, believing())
		_, err := s.client(t).Upload(t.Context(), bytes.NewReader([]byte("too long")))
		require.Equal(t, codes.ResourceExhausted, status.Code(err), err)
	})
	t.Run("too large, found reading", func(t *testing.T) {
		s := serve(t, asset.Options{UploadLimit: 4}, believing())
		// No length to tell: sent chunked, and cut at the limit.
		_, err := s.client(t).Upload(t.Context(), io.MultiReader(strings.NewReader("too "), strings.NewReader("long")))
		require.Equal(t, codes.ResourceExhausted, status.Code(err), err)
	})
	t.Run("a tenant named", func(t *testing.T) {
		_, err := serve(t, asset.Options{}, believing(other)).client(t).Upload(t.Context(), strings.NewReader("theirs"), assetclient.Tenant(other))
		require.Equal(t, codes.NotFound, status.Code(err), "the caller's own alone, unless the server says otherwise: %v", err)

		s := serveWith(t, asset.Options{}, []asset.HandlerOption{asset.WithTenantRule(asset.InScope)}, believing(other))
		a, err := s.client(t).Upload(t.Context(), strings.NewReader("theirs"), assetclient.Tenant(other))
		require.NoError(t, err)
		_, err = s.store.Claim(t.Context(), other, a)
		require.NoError(t, err, "uploaded to another namespace than the one named")
		_, _, _, err = s.store.Open(t.Context(), s.tenant, a.GetRef().GetDigest())
		require.Equal(t, codes.NotFound, status.Code(err), "uploaded to the caller's own as well")
	})
	t.Run("a file not there", func(t *testing.T) {
		s := serve(t, asset.Options{}, believing())
		a := pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Url: s.store.URL(s.tenant, string(flob.DigestFromBytes([]byte("never"))))}.Build()}.Build()
		_, err := s.client(t).Download(t.Context(), a)
		require.Equal(t, codes.NotFound, status.Code(err), err)
	})
}

// TestAnAnswerThatIsNotTheServersIsReadByItsStatus: a proxy in front that
// refuses a body over its own limit, or has no server behind it, answers a
// page; it is still a status, of the code its HTTP status means.
func TestAnAnswerThatIsNotTheServersIsReadByItsStatus(t *testing.T) {
	for st, want := range map[int]codes.Code{
		http.StatusRequestEntityTooLarge: codes.ResourceExhausted,
		http.StatusBadGateway:            codes.Unavailable,
		http.StatusNotFound:              codes.Unimplemented,
		http.StatusTeapot:                codes.Unknown,
	} {
		t.Run(http.StatusText(st), func(t *testing.T) {
			x := require.New(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				w.WriteHeader(st)
				_, _ = io.WriteString(w, "<html>nginx says no</html>\n<p>more</p>")
			}))
			t.Cleanup(srv.Close)

			c, err := assetclient.New(srv.URL)
			x.NoError(err)
			_, err = c.Upload(t.Context(), strings.NewReader("x"))
			x.Equal(want, status.Code(err), err)
			x.Contains(status.Convert(err).Message(), "nginx says no")
		})
	}
}

// TestNoServerIsUnavailable: nothing listening is what a call with nothing
// to reach is, and a cancelled context is the context's code.
func TestNoServerIsUnavailable(t *testing.T) {
	x := require.New(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()

	c, err := assetclient.New(srv.URL)
	x.NoError(err)
	_, err = c.Upload(t.Context(), strings.NewReader("x"))
	x.Equal(codes.Unavailable, status.Code(err), err)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = c.Upload(ctx, strings.NewReader("x"))
	x.Equal(codes.Canceled, status.Code(err), err)
}

// TestAnEmbeddedFileIsItsOwnBytes: no request for what the asset carries --
// the server here is gone, and the bytes come back.
func TestAnEmbeddedFileIsItsOwnBytes(t *testing.T) {
	x := require.New(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	c, err := assetclient.New(srv.URL)
	x.NoError(err)

	r, err := c.Download(t.Context(), pdpb.Asset_builder{Embedded: []byte("small")}.Build())
	x.NoError(err)
	b, err := io.ReadAll(r)
	x.NoError(err)
	x.Equal("small", string(b))
}

// TestAURLOfAnotherHostIsNotFollowed: the credential goes to the server and
// nowhere else, whatever a row says.
func TestAURLOfAnotherHostIsNotFollowed(t *testing.T) {
	var asked atomic.Bool
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked.Store(true) }))
	t.Cleanup(elsewhere.Close)

	s := serve(t, asset.Options{}, believing())
	c := s.client(t)
	for _, u := range []string{elsewhere.URL + "/files/x", "//" + strings.TrimPrefix(elsewhere.URL, "http://") + "/files/x", "assets/x"} {
		a := pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Url: u}.Build()}.Build()
		_, err := c.Download(t.Context(), a)
		require.Equal(t, codes.InvalidArgument, status.Code(err), u)
		_, err = c.URL(a)
		require.Equal(t, codes.InvalidArgument, status.Code(err), u)
	}
	require.False(t, asked.Load(), "a request went to another host")
}

// TestAnAddressWithAPathKeepsIt: an app behind a proxy at a prefix is reached
// at the prefix for its files as for its calls, and the URL a row keeps --
// written by a server that does not know the prefix -- is found under it.
func TestAnAddressWithAPathKeepsIt(t *testing.T) {
	x := require.New(t)
	s, err := asset.New(flob.NewMemStores(), asset.Options{})
	x.NoError(err)
	mux := http.NewServeMux()
	asset.NewHandler(context.Background(), s, believing()).Mount(mux)
	srv := httptest.NewServer(http.StripPrefix("/acme", mux))
	t.Cleanup(srv.Close)

	tenant := pdid.New(pdid.Domain(1))
	c, err := assetclient.New(srv.URL+"/acme/", assetclient.WithAuth(auth.PlainProvider(tenant.String())))
	x.NoError(err)

	up, err := c.Upload(t.Context(), strings.NewReader("behind a proxy"))
	x.NoError(err)
	row, err := s.Claim(t.Context(), tenant, up)
	x.NoError(err)

	u, err := c.URL(row)
	x.NoError(err)
	x.Equal(srv.URL+"/acme"+row.GetRef().GetUrl(), u)
	r, err := c.Download(t.Context(), row)
	x.NoError(err)
	defer r.Close()
	b, err := io.ReadAll(r)
	x.NoError(err)
	x.Equal("behind a proxy", string(b))
}

// TestALengthKnownIsSaid: a reader that can tell its length is sent with it --
// a file among them, from where it has got to, after it was read for its
// digest -- and one that cannot is sent chunked.
func TestALengthKnownIsSaid(t *testing.T) {
	x := require.New(t)

	var length atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") != "application/octet-stream" {
			// The ask, answered with the server's own upload path.
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"upload":{"method":"POST","url":"/files/"}}`)
			return
		}
		length.Store(r.ContentLength)
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"ref":{"digest":"sha256:00","size":"1"}}`)
	}))
	t.Cleanup(srv.Close)
	c, err := assetclient.New(srv.URL)
	x.NoError(err)

	p := filepath.Join(t.TempDir(), "f")
	x.NoError(os.WriteFile(p, []byte("0123456789"), 0o600))
	f, err := os.Open(p)
	x.NoError(err)
	defer f.Close()
	_, err = f.Seek(3, io.SeekStart)
	x.NoError(err)

	_, err = c.Upload(t.Context(), f)
	x.NoError(err)
	x.EqualValues(7, length.Load())

	_, err = c.Upload(t.Context(), bytes.NewBufferString("abc"))
	x.NoError(err)
	x.EqualValues(3, length.Load())

	_, err = c.Upload(t.Context(), io.MultiReader(strings.NewReader("abc")))
	x.NoError(err)
	x.EqualValues(-1, length.Load())
}

// TestTheDefaultPathIsTheServers: the one constant the client keeps of the
// server's, held to it here rather than imported; see the package comment.
func TestTheDefaultPathIsTheServers(t *testing.T) {
	require.Equal(t, asset.DefaultPath, assetclient.DefaultPath)
}

// TestTheClientCarriesNoServer: neither the store's package nor flob is
// linked into what imports the client -- a command line, another service.
// Read off the build's own import graph, so an import through any other
// package counts as one made here.
func TestTheClientCarriesNoServer(t *testing.T) {
	x := require.New(t)

	c := exec.CommandContext(t.Context(), "go", "list", "-deps", ".")
	c.Stderr = os.Stderr
	out, err := c.Output()
	x.NoError(err)

	var got []string
	n := 0
	for p := range strings.SplitSeq(string(out), "\n") {
		if p == "" {
			continue
		}
		n++
		if p == "github.com/lesomnus/payday/asset" || p == "github.com/lesomnus/flob" || strings.HasPrefix(p, "github.com/lesomnus/flob/") {
			got = append(got, p)
		}
	}

	// A graph of nothing carries nothing, and would pass.
	x.Greater(n, 20)
	x.Empty(got, "the file client links the server's store")
}
