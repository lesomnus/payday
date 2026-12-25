package sandbox_test

import (
	"context"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/lesomnus/flob"
	"github.com/lesomnus/protobuf-patch/patch"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/config/searchtest"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/gate"
	"github.com/lesomnus/payday/grpcx"
	"github.com/lesomnus/payday/pderr"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/pdtest"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/cmd"
	"github.com/lesomnus/payday/internal/apptest/sandbox"
)

// page is what `wasm/main.go` stands up, served natively: the same Build, the
// same script, the same chain and the same services, over a channel rather
// than a message port and on the process's SQLite rather than the page's.
type page struct {
	*cmd.Server

	// conn is the `app` door and dev the `dev` one: `box.transport` and
	// `box.dev` in a page.
	conn *grpc.ClientConn
	dev  *grpc.ClientConn

	// acme is the tenant the page signs in to, as the script made it.
	acme []byte
}

// served stands the page up with `p` as the app's policy -- nil is what the
// page has.
func served(t *testing.T, p gate.Policy) *page {
	t.Helper()
	return servedWith(t, func(s *cmd.Server) { s.Policy = p })
}

// servedWith stands the page up with what `set` changes of the app's server
// before the chain is built.
func servedWith(t *testing.T, set func(*cmd.Server)) *page {
	t.Helper()
	x := require.New(t)
	ctx := t.Context()

	c := cmd.Config{
		Db: config.DbConfig{
			Driver:       "sqlite3",
			Dsn:          "file:" + filepath.Join(t.TempDir(), "page.db"),
			MaxOpenConns: 1,
		},
		Watch: config.WatchConfig{Broker: config.BrokerMemory},

		// In memory, as the page keeps them; see `wasm/main.go`.
		AssetStores: flob.NewMemStores(),
	}
	s, err := cmd.Build(ctx, c)
	x.NoError(err)
	t.Cleanup(func() { s.Close() })
	x.NoError(sandbox.Load(ctx, s.Db))
	set(s)

	door := func(chain grpcx.Chain) *grpc.ClientConn {
		g := grpc.NewServer(chain.ServerOptions()...)
		x.NoError(sandbox.Register(ctx, g, s, c))
		return pdtest.Serve(t, g)
	}

	w := &page{Server: s, conn: door(sandbox.Chain(s, c)), dev: door(sandbox.DevChain(s))}
	tenant, err := s.Ungated.Tenant().Get(ctx, app.TenantGetRequest_builder{
		Ref: app.TenantRef_builder{Alias: proto.String("acme")}.Build(),
	}.Build())
	x.NoError(err)
	w.acme = tenant.GetId()

	return w
}

// admin is the caller the page signs in as.
func admin(ctx context.Context) context.Context {
	return auth.PlainProvider("@acme/admin").Provide(ctx)
}

// robot adds a robot in the page, as the page would.
func (w *page) robot(t *testing.T, alias string) *app.Robot {
	t.Helper()
	v, err := app.NewRobotServiceClient(w.conn).Add(admin(t.Context()), app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: w.acme}.Build(),
		Alias:  alias,
	}.Build())
	require.NoError(t, err)
	return v
}

// aliases is the alias of each hit, and its type.
func aliases(t *testing.T, res *pdpb.SearchResponse) []string {
	t.Helper()
	out := []string{}
	for _, h := range res.GetHits() {
		v, err := h.GetValue().UnmarshalNew()
		require.NoError(t, err)
		alias, _ := v.ProtoReflect().Get(v.ProtoReflect().Descriptor().Fields().ByName("alias")).Interface().(string)
		out = append(out, string(v.ProtoReflect().Descriptor().FullName())+" "+alias)
	}
	return out
}

// TestThePageSearches: the page answers ResourceService.Search, with no
// engine, through the chain and the services it serves -- a robot written in
// the page is found by a fragment of its alias, and one of another tenant,
// behind the wall, is not, by its whole alias or by the fragment both share.
func TestThePageSearches(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	w := served(t, nil)

	w.robot(t, "arm-07")

	other, err := w.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	x.NoError(err)
	_, err = w.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: other.GetId()}.Build(),
		Alias:  "arm-99",
	}.Build())
	x.NoError(err)

	c := pdpb.NewResourceServiceClient(w.conn)
	res, err := c.Search(admin(ctx), pdpb.SearchRequest_builder{Query: "arm-0"}.Build())
	x.NoError(err)
	x.Equal([]string{"app.Robot arm-07"}, aliases(t, res))
	x.False(res.GetMore())

	for _, q := range []string{"arm-99", "arm"} {
		res, err := c.Search(admin(ctx), pdpb.SearchRequest_builder{Query: q, Types: []string{"app.Robot"}}.Build())
		x.NoError(err)
		x.NotContains(aliases(t, res), "app.Robot arm-99", "a robot of another tenant, by %q", q)
	}
}

// TestThePageSearchesAsItsPolicySays: the guard the page's search holds each
// type to is the page's own policy, the one its gate asks, and not one that
// allows everything. A caller the policy refuses robots' List is refused the
// List, finds no robot in a search of every type, and is refused a search
// that names robots; what the policy allows it still finds.
func TestThePageSearchesAsItsPolicySays(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	w := served(t, refusing{app.RobotService_List_FullMethodName: true})

	w.robot(t, "arm-07")

	_, err := app.NewRobotServiceClient(w.conn).List(admin(ctx), app.RobotListRequest_builder{}.Build())
	x.Equal(codes.PermissionDenied, status.Code(err), "the List itself")

	c := pdpb.NewResourceServiceClient(w.conn)
	res, err := c.Search(admin(ctx), pdpb.SearchRequest_builder{Query: "a"}.Build())
	x.NoError(err)
	x.NotContains(aliases(t, res), "app.Robot arm-07")
	x.Contains(aliases(t, res), "app.Tenant acme", "what the policy allows is still searched")

	_, err = c.Search(admin(ctx), pdpb.SearchRequest_builder{Query: "arm", Types: []string{"app.Robot"}}.Build())
	x.Equal(codes.PermissionDenied, status.Code(err), "a search that names the type")
}

// TestThePageWatches: a Watch with no filter is answered in the page with what
// is written there -- a robot added by a call is sent to a subscriber -- and
// is never a stream that opens and sends nothing.
//
// One with a filter is refused in the page, which links no language to
// evaluate it in, and that is not asked here: this test binary links `cli`
// for the process's SQLite, and `cli` links CEL. `resource`'s own tests serve
// a server with no language, and `TestTheSandboxCarriesNoEngine` says the page
// has none.
func TestThePageWatches(t *testing.T) {
	x := require.New(t)
	w := served(t, nil)

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	c := pdpb.NewResourceServiceClient(w.conn)
	s, err := c.Watch(admin(ctx), pdpb.WatchRequest_builder{}.Build())
	x.NoError(err)

	// The header is the stream saying it has subscribed: a write before it
	// could be missed and would make this test a race.
	_, err = s.Header()
	x.NoError(err)

	r := w.robot(t, "arm-07")

	e, err := s.Recv()
	x.NoError(err, "nothing was sent for a robot added in the page")
	v, err := e.GetValue().UnmarshalNew()
	x.NoError(err)
	x.Equal("app.Robot", string(v.ProtoReflect().Descriptor().FullName()))
	x.Equal(r.GetId(), v.(*app.Robot).GetId())
}

// TestThePageServesNobodyWhatItsPublicSetNames: the page's chain and the
// guard of its stream are given one public set, [cmd.Server.Public], so a
// method made public there reaches both: a caller with no credential opens
// the stream, and is sent a Thing once the Thing's Get is named too.
func TestThePageServesNobodyWhatItsPublicSetNames(t *testing.T) {
	x := require.New(t)
	w := servedWith(t, func(s *cmd.Server) {
		s.Public = func(m string) bool {
			return auth.PublicDefault(m) || m == pdpb.ResourceService_Watch_FullMethodName || m == app.ThingService_Get_FullMethodName
		}
	})

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	s, err := pdpb.NewResourceServiceClient(w.conn).Watch(ctx, pdpb.WatchRequest_builder{}.Build())
	x.NoError(err)
	_, err = s.Header()
	x.NoError(err)

	thing, err := app.NewThingServiceClient(w.conn).Add(admin(ctx), app.ThingAddRequest_builder{Alias: "page-thing"}.Build())
	x.NoError(err)
	for {
		e, err := s.Recv()
		x.NoError(err, "nothing was sent nobody for a Thing added in the page")
		v, err := e.GetValue().UnmarshalNew()
		x.NoError(err)
		if got, ok := v.(*app.Thing); ok {
			x.Equal(thing.GetId(), got.GetId())
			return
		}
	}
}

// TestThePageIsGivenNoEngine: a server handed a search engine is refused,
// rather than served with a search the page cannot have.
func TestThePageIsGivenNoEngine(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()

	c := cmd.Config{
		Db: config.DbConfig{
			Driver:       "sqlite3",
			Dsn:          "file:" + filepath.Join(t.TempDir(), "page.db"),
			MaxOpenConns: 1,
		},
		Watch:  config.WatchConfig{Broker: config.BrokerMemory},
		Search: searchtest.Named(t, pdtest.NewSearchEngine(t)),

		AssetStores: flob.NewMemStores(),
	}
	s, err := cmd.Build(ctx, c)
	x.NoError(err)
	t.Cleanup(func() { s.Close() })
	x.NotNil(s.SearchEngine())

	x.Error(sandbox.Register(ctx, grpc.NewServer(), s, c))
}

// refusing is a policy that refuses the methods in it, and gives every caller
// its own tenant, as no policy does.
type refusing map[string]bool

func (p refusing) May(_ context.Context, c gate.Call) error {
	if p[c.Action] {
		return status.Errorf(codes.PermissionDenied, "%s is not for this caller", c.Action)
	}
	return nil
}

func (refusing) Where(_ context.Context, c gate.Call) (frame.Tenants, error) {
	if c.Tenant.IsZero() {
		return frame.Only(), nil
	}
	return frame.Only(c.Tenant), nil
}

// TestThePageKeepsAFileWrittenInTheCall: the page has no HTTP to upload over,
// so a file reaches it `embedded` -- claimed by the page's gate as the
// server's is, kept in the page's memory, and read back from there by the
// digest the row keeps.
func TestThePageKeepsAFileWrittenInTheCall(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	w := served(t, nil)
	content := []byte("a manual, embedded")

	robots := app.NewRobotServiceClient(w.conn)
	v, err := robots.Add(admin(ctx), app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: w.acme}.Build(),
		Alias:  "arm-01",
		Manual: pdpb.Asset_builder{Embedded: content, Name: "manual.txt"}.Build(),
	}.Build())
	x.NoError(err)

	got, err := robots.Get(admin(ctx), app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: v.GetId()}.Build()}.Build())
	x.NoError(err)
	x.False(got.GetManual().HasEmbedded())
	x.Equal("manual.txt", got.GetManual().GetName())
	x.EqualValues(len(content), got.GetManual().GetRef().GetSize())

	tenant, err := pdid.From(w.acme)
	x.NoError(err)
	r, _, _, err := w.Assets.Open(ctx, tenant, got.GetManual().GetRef().GetDigest())
	x.NoError(err)
	defer r.Close()
	b, err := io.ReadAll(r)
	x.NoError(err)
	x.Equal(content, b)
}

// TestThePageClaimsAFileInsideAColumn: [TestThePageKeepsAFileWrittenInTheCall]
// of files inside a column (payday#510): the page's gate claims each, and a
// write inside the column is refused there as it is by a server's.
func TestThePageClaimsAFileInsideAColumn(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	w := served(t, nil)
	original, variant := []byte("an original, embedded"), []byte("a variant, embedded")

	// On `dev`, where the Apply below reaches the gate.
	robots := app.NewRobotServiceClient(w.dev)
	v, err := robots.Add(admin(ctx), app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: w.acme}.Build(),
		Alias:  "arm-01",
		Picture: app.Picture_builder{
			Original: app.Picture_Image_builder{File: pdpb.Asset_builder{Embedded: original}.Build()}.Build(),
			Variants: []*app.Picture_Image{app.Picture_Image_builder{File: pdpb.Asset_builder{Embedded: variant}.Build()}.Build()},
		}.Build(),
	}.Build())
	x.NoError(err)

	tenant, err := pdid.From(w.acme)
	x.NoError(err)
	for i, f := range []*pdpb.Asset{v.GetPicture().GetOriginal().GetFile(), v.GetPicture().GetVariants()[0].GetFile()} {
		x.False(f.HasEmbedded(), i)
		r, _, _, err := w.Assets.Open(ctx, tenant, f.GetRef().GetDigest())
		x.NoError(err)
		b, err := io.ReadAll(r)
		r.Close()
		x.NoError(err)
		x.Equal([][]byte{original, variant}[i], b)
	}

	_, err = robots.Apply(admin(ctx), app.RobotApplyRequest_builder{
		Ref: app.RobotRef_builder{Id: v.GetId()}.Build(),
		Patch: patch.MustNewUntyped(patch.Target(patch.Append()).In(patch.Name("photos")).Insert(patch.Msg(
			patch.F(patch.Name("embedded"), patch.Bytes(variant)),
		))),
	}.Build())
	x.Equal(codes.Unimplemented, status.Code(err), err)
	x.NotEqual(pderr.MethodClosed, pderr.ReasonOf(err), "refused by the gate, and not for being closed")
}

// TestThePageHasTwoDoors: the `app` door closes the general writes as the
// process does, the `dev` one serves them, and that is the whole of the
// difference: one server and its rows, the same caller, the same policy, and
// what the schema closes closed on both.
func TestThePageHasTwoDoors(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	w := served(t, nil)

	closed := func(err error, what string) {
		t.Helper()
		x.Equal(codes.Unimplemented, status.Code(err), "%s: %v", what, err)
		x.Equal(pderr.MethodClosed, pderr.ReasonOf(err), what)
	}

	r := w.robot(t, "arm-07")
	ref := app.RobotRef_builder{Id: r.GetId()}.Build()
	patched := app.RobotPatchRequest_builder{Ref: ref, Alias: proto.String("arm-08"), DateUpdated: r.GetDateUpdated()}.Build()
	applied := app.RobotApplyRequest_builder{Ref: ref, Patch: patch.MustNewUntyped(patch.Target(patch.Name("alias")).Assign(patch.Str("arm-08")))}.Build()
	page, dev := app.NewRobotServiceClient(w.conn), app.NewRobotServiceClient(w.dev)

	_, err := page.Patch(admin(ctx), patched)
	closed(err, "Patch on app")
	_, err = page.Apply(admin(ctx), applied)
	closed(err, "Apply on app")

	// Who is asking comes first, on either.
	for _, c := range []app.RobotServiceClient{page, dev} {
		_, err := c.Patch(ctx, patched)
		x.Equal(codes.Unauthenticated, status.Code(err), "%v", err)
		x.Empty(pderr.ReasonOf(err))
	}

	_, err = dev.Patch(admin(ctx), patched)
	x.NoError(err)
	got, err := page.Get(admin(ctx), app.RobotGetRequest_builder{Ref: ref}.Build())
	x.NoError(err)
	x.Equal("arm-08", got.GetAlias(), "a write on dev is a row on app")

	for _, c := range []*grpc.ClientConn{w.conn, w.dev} {
		_, err := app.NewStintServiceClient(c).Add(admin(ctx), app.StintAddRequest_builder{
			Tenant:  app.TenantRef_builder{Id: w.acme}.Build(),
			RobotId: r.GetId(),
			EventId: r.GetId(),
		}.Build())
		closed(err, "what the schema closes")
	}
}

// TestThePagesDoorsHaveOnePolicy: a method the policy refuses is refused on
// both doors, and on `app` before it is said to be closed.
func TestThePagesDoorsHaveOnePolicy(t *testing.T) {
	x := require.New(t)
	w := served(t, refusing{app.RobotService_Patch_FullMethodName: true})
	r := w.robot(t, "arm-07")

	for _, c := range []*grpc.ClientConn{w.conn, w.dev} {
		_, err := app.NewRobotServiceClient(c).Patch(admin(t.Context()), app.RobotPatchRequest_builder{
			Ref:         app.RobotRef_builder{Id: r.GetId()}.Build(),
			Alias:       proto.String("arm-08"),
			DateUpdated: r.GetDateUpdated(),
		}.Build())
		x.Equal(codes.PermissionDenied, status.Code(err), "%v", err)
	}
}
