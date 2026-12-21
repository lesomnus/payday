package second_test

import (
	"context"
	"database/sql"
	"sync"
	"testing"

	"github.com/lesomnus/flob"
	"github.com/protobuf-orm/ent/dialect"
	entsql "github.com/protobuf-orm/ent/dialect/sql"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/lesomnus/payday/asset"
	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdtest"

	apppd "github.com/lesomnus/payday/internal/apptest/server/pd"

	"github.com/lesomnus/payday/internal/apptest/second"
	"github.com/lesomnus/payday/internal/apptest/second/internal/ent"
	entmigrate "github.com/lesomnus/payday/internal/apptest/second/internal/ent/migrate"
	"github.com/lesomnus/payday/internal/apptest/second/server/bare"
	"github.com/lesomnus/payday/internal/apptest/second/server/pd"
)

// Two payday apps in one process (`docs/guide/packages.md` §3): the test app,
// whose authentication chain serves a person, and this one, embedded, whose
// servers a handler of the test app calls in Go with the context of the
// request it is serving. The two share identifiers -- the tenant and the
// person are one identifier in both -- so this app has a row of that tenant
// and a holder that is that person, and a read of its walled server as them
// would find the row.

// embedded is this app's two stacks, as an app that embeds it holds them,
// with a layer of its own beneath that writes down the frame it was called
// with -- what a layer of the embedded app's own code would act on.
type embedded struct {
	walled  second.Server
	ungated second.Server

	// gated is a walled stack with no trail: the gate alone over the app's
	// own layer, so that what the gate's own entry does is told apart from
	// what the trail's beneath it does.
	gated second.Server

	// assets is the store the gate claims a note's attachment in, in
	// memory: a gate of an app with files does not build without one.
	assets *asset.Store

	mu   sync.Mutex
	seen []seen
}

type seen struct {
	framed bool
	f      *frame.Frame
}

func (e *embedded) last(t *testing.T) seen {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	require.NotEmpty(t, e.seen)
	return e.seen[len(e.seen)-1]
}

// probe is a layer of the embedded app's own, as its `core` would be.
type probe struct {
	second.Overlay
	e *embedded
}

func (p probe) Note() second.NoteServiceServer { return probeNote{p.Next().Note(), p.e} }

type probeNote struct {
	second.NoteServiceServer
	e *embedded
}

func (p probeNote) Get(ctx context.Context, req *second.NoteGetRequest) (*second.Note, error) {
	f, ok := frame.From(ctx)
	p.e.mu.Lock()
	p.e.seen = append(p.e.seen, seen{framed: ok, f: f})
	p.e.mu.Unlock()

	return p.NoteServiceServer.Get(ctx, req)
}

func open(t *testing.T) (*embedded, pdid.Id, pdid.Id, *second.Note) {
	t.Helper()
	x := require.New(t)

	drv, dsn := pdtest.DB(t)
	db, err := sql.Open(drv, dsn)
	x.NoError(err)
	dia := dialect.Postgres
	if drv == "sqlite3" {
		db.SetMaxOpenConns(1)
		dia = dialect.SQLite
	}
	d := entsql.OpenDB(dia, db)
	c := ent.NewClient(ent.Driver(d))
	t.Cleanup(func() { c.Close() })
	x.NoError(entmigrate.NewSchema(d).Create(t.Context()))

	assets, err := asset.New(flob.NewMemStores(), asset.Options{})
	x.NoError(err)
	e := &embedded{assets: assets}
	layer := second.BuilderFunc(func(next second.Server) (second.Server, error) {
		return probe{second.NewOverlay(next), e}, nil
	})

	sink, err := pd.NewSink(c, bare.WithMinter(pd.Minter()))
	x.NoError(err)
	walledSink, err := pd.NewSink(c, bare.WithMinter(pd.Minter()), bare.WithScope(pd.Wall()))
	x.NoError(err)

	// As an app is written: the walled stack ends in the gate, the ungated one
	// in the trail.
	e.walled, err = second.Build(walledSink, layer, pd.AuditBuild(), pd.GateBuild(pd.GateAssets(assets)))
	x.NoError(err)
	e.ungated, err = second.Build(sink, layer, pd.AuditBuild())
	x.NoError(err)
	e.gated, err = second.Build(walledSink, layer, pd.GateBuild(pd.GateAssets(assets)))
	x.NoError(err)

	// The tenant and the person, by the identifiers the test app knows them
	// by, and a row of that tenant.
	tenant, person := pdid.New(pd.TenantDomain), pdid.New(pd.HolderDomain)
	ctx := t.Context()
	_, err = e.ungated.Tenant().Add(ctx, second.TenantAddRequest_builder{Id: tenant.Bytes(), Alias: "acme"}.Build())
	x.NoError(err)
	_, err = e.ungated.Holder().Add(ctx, second.HolderAddRequest_builder{
		Id: person.Bytes(), Tenant: second.TenantRef_builder{Id: tenant.Bytes()}.Build(), Alias: "alice",
	}.Build())
	x.NoError(err)
	note, err := e.ungated.Note().Add(ctx, second.NoteAddRequest_builder{
		Tenant: second.TenantRef_builder{Id: tenant.Bytes()}.Build(), Alias: "hers",
	}.Build())
	x.NoError(err)

	return e, tenant, person, note
}

func get(n *second.Note) *second.NoteGetRequest {
	return second.NoteGetRequest_builder{Ref: second.NoteRef_builder{Id: n.GetId()}.Build()}.Build()
}

// served runs `handler` as a handler of the app `app` serving a call from
// `person` in `tenant`: behind that app's authentication chain, which made the
// frame of the call, with the scope its gate would have worked out.
func served(t *testing.T, app string, tenant, person pdid.Id, handler func(ctx context.Context)) {
	t.Helper()

	r := auth.ResolverFunc(func(context.Context, auth.Identity) (*frame.Frame, error) {
		return frame.New(person, tenant, frame.Whole()).WithScope(frame.Only(tenant)), nil
	})
	ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs("authorization", "Plain "+person.String()))
	_, err := auth.InterceptorUnary(app, auth.Plain(), r, nil)(ctx, &emptypb.Empty{}, &grpc.UnaryServerInfo{FullMethod: "/app.RobotService/Get"},
		func(ctx context.Context, _ any) (any, error) {
			f, ok := frame.From(ctx)
			require.True(t, ok)
			require.Equal(t, app, f.App(), "the chain records the app it serves")
			handler(ctx)
			return nil, nil
		})
	require.NoError(t, err)
}

// The failure this closes: a handler of the test app calls the embedded app's
// servers with the context of the request it serves, and the embedded app
// acts as the person signed in to the test app.
func TestAnEmbeddedAppReadsTheCallersFrameAsNone(t *testing.T) {
	e, tenant, person, note := open(t)

	served(t, apppd.App, tenant, person, func(ctx context.Context) {
		x := require.New(t)

		// The walled server refuses it as a call nobody vouched for: read as
		// the person, it would have answered their tenant's row.
		_, err := e.walled.Note().Get(ctx, get(note))
		x.Equal(codes.Unauthenticated, status.Code(err), "%v", err)
		x.False(e.last(t).framed, "the embedded app's own layer saw the caller's frame")

		// So does one whose only layer of payday's is the gate.
		_, err = e.gated.Note().Get(ctx, get(note))
		x.Equal(codes.Unauthenticated, status.Code(err), "%v", err)
		x.False(e.last(t).framed, "the embedded app's own layer saw the caller's frame")

		// And the ungated one is the deployment's door, called by nobody.
		got, err := e.ungated.Note().Get(ctx, get(note))
		x.NoError(err)
		x.Equal(note.GetId(), got.GetId())
		x.False(e.last(t).framed, "the embedded app's own layer saw the caller's frame")

		// The caller's context is its own still.
		f, ok := frame.From(ctx)
		x.True(ok)
		x.Equal(person, f.Actor)
	})
}

// Two instances of one app read each other's frames as they always have: a
// name is an app.
func TestTheSameAppReadsItsFrame(t *testing.T) {
	e, tenant, person, note := open(t)

	served(t, pd.App, tenant, person, func(ctx context.Context) {
		x := require.New(t)

		got, err := e.walled.Note().Get(ctx, get(note))
		x.NoError(err)
		x.Equal(note.GetId(), got.GetId())

		s := e.last(t)
		x.True(s.framed)
		x.Equal(person, s.f.Actor)
		x.Equal(pd.App, s.f.App())
	})
}

// A frame of no app -- built by hand, by a test or by code of the app -- is
// read as it is, by any app: it was built on purpose by code that holds the
// servers it is handed to. Read as none instead, it would be the deployment's
// door on the ungated stack, and a frame that narrows would be a wider call.
func TestAFrameOfNoAppIsReadAsItIs(t *testing.T) {
	x := require.New(t)
	e, tenant, person, note := open(t)

	f := frame.New(person, tenant, frame.Whole()).WithScope(frame.Only(tenant))
	ctx := frame.Into(t.Context(), f)

	got, err := e.walled.Note().Get(ctx, get(note))
	x.NoError(err)
	x.Equal(note.GetId(), got.GetId())
	s := e.last(t)
	x.True(s.framed)
	x.Same(f, s.f, "the frame it was given, not another")
	x.Empty(s.f.App())

	_, err = e.ungated.Note().Get(ctx, get(note))
	x.NoError(err)
	s = e.last(t)
	x.True(s.framed, "read as it is on the ungated stack too, rather than as nobody")
	x.Same(f, s.f)

	// And it narrows as it says: scoped to a tenant the note is not in, the
	// walled stack does not answer with it.
	elsewhere := frame.Into(t.Context(), frame.New(person, tenant, frame.Whole()).WithScope(frame.Only(pdid.New(pd.TenantDomain))))
	_, err = e.walled.Note().Get(elsewhere, get(note))
	x.Error(err)
}
