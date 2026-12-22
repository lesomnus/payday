package second_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/protobuf-orm/ent/dialect"
	entsql "github.com/protobuf-orm/ent/dialect/sql"
	"github.com/protobuf-orm/protoc-gen-orm-ent/runtime/enttx"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"

	"github.com/lesomnus/payday/access"
	"github.com/lesomnus/payday/audit"
	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdtest"

	app "github.com/lesomnus/payday/internal/apptest"
	appent "github.com/lesomnus/payday/internal/apptest/internal/ent"
	appentmigrate "github.com/lesomnus/payday/internal/apptest/internal/ent/migrate"
	appbare "github.com/lesomnus/payday/internal/apptest/server/bare"
	apppd "github.com/lesomnus/payday/internal/apptest/server/pd"

	"github.com/lesomnus/payday/internal/apptest/second"
	"github.com/lesomnus/payday/internal/apptest/second/internal/ent"
	entaudit "github.com/lesomnus/payday/internal/apptest/second/internal/ent/audit"
	entmigrate "github.com/lesomnus/payday/internal/apptest/second/internal/ent/migrate"
	"github.com/lesomnus/payday/internal/apptest/second/server/bare"
	"github.com/lesomnus/payday/internal/apptest/second/server/pd"
)

// What a call carries for the app serving it besides its frame -- its access
// record's call, the reason it was made for, what a layer said it concerns --
// is that app's, as its frame is: the embedded app's servers read a call of
// the test app's with none of it. The two share identifiers, so the person
// the test app's call shows is a holder of the embedded app's too, by the
// same identifier in the same tenant.

// two is the test app and the app embedded in it, each on its own database
// with the access record's recorder and the trail's, as `pd new` writes them.
type two struct {
	tenant, person pdid.Id

	// The test app: its sink, and its database.
	a   app.Server
	aDb *appent.Client
	aDr dialect.Driver

	// The embedded app: its ungated stack, and its database.
	b   second.Server
	bDb *ent.Client
	bDr dialect.Driver
}

func db(t *testing.T) (dialect.Driver, string) {
	t.Helper()

	drv, dsn := pdtest.DB(t)
	c, err := sql.Open(drv, dsn)
	require.NoError(t, err)
	dia := dialect.Postgres
	if drv == "sqlite3" {
		c.SetMaxOpenConns(1)
		dia = dialect.SQLite
	}

	return entsql.OpenDB(dia, c), dia
}

func openTwo(t *testing.T) *two {
	t.Helper()
	x := require.New(t)
	ctx := t.Context()
	v := &two{tenant: pdid.New(pd.TenantDomain), person: pdid.New(pd.HolderDomain)}

	var err error
	v.aDr, _ = db(t)
	v.aDb = appent.NewClient(appent.Driver(v.aDr))
	t.Cleanup(func() { v.aDb.Close() })
	x.NoError(appentmigrate.NewSchema(v.aDr).Create(ctx))
	aSink, err := apppd.NewSink(v.aDb, appbare.WithMinter(apppd.Minter()),
		appbare.WithRecorder(appbare.Recorders{apppd.Recorder(audit.Contents{}), apppd.AccessRecorder()}))
	x.NoError(err)
	v.a = aSink

	v.bDr, _ = db(t)
	v.bDb = ent.NewClient(ent.Driver(v.bDr))
	t.Cleanup(func() { v.bDb.Close() })
	x.NoError(entmigrate.NewSchema(v.bDr).Create(ctx))
	bSink, err := pd.NewSink(v.bDb, bare.WithMinter(pd.Minter()),
		bare.WithRecorder(bare.Recorders{pd.Recorder(audit.Contents{}), pd.AccessRecorder()}))
	x.NoError(err)
	v.b, err = second.Build(bSink, pd.AuditBuild())
	x.NoError(err)

	// The tenant and the person, in both, by one identifier each.
	_, err = v.a.Tenant().Add(ctx, app.TenantAddRequest_builder{Id: v.tenant.Bytes(), Alias: "acme"}.Build())
	x.NoError(err)
	_, err = v.a.Holder().Add(ctx, app.HolderAddRequest_builder{
		Id: v.person.Bytes(), Tenant: app.TenantRef_builder{Id: v.tenant.Bytes()}.Build(), Alias: "alice",
	}.Build())
	x.NoError(err)
	_, err = v.b.Tenant().Add(ctx, second.TenantAddRequest_builder{Id: v.tenant.Bytes(), Alias: "acme"}.Build())
	x.NoError(err)
	_, err = v.b.Holder().Add(ctx, second.HolderAddRequest_builder{
		Id: v.person.Bytes(), Tenant: second.TenantRef_builder{Id: v.tenant.Bytes()}.Build(), Alias: "alice",
	}.Build())
	x.NoError(err)

	// What setting up wrote is nobody's call.
	x.Zero(v.aDb.Access.Query().CountX(ctx))
	x.Zero(v.bDb.Access.Query().CountX(ctx))

	return v
}

// serve runs `handler` as the test app serves a call of `method` from the
// person: behind its authentication chain, then its access record's
// interceptor, which writes each row as the call ends. `md` is what else the
// call came with.
func (v *two) serve(t *testing.T, method string, md metadata.MD, handler func(ctx context.Context) (proto.Message, error)) {
	t.Helper()
	v.served(t, method, metadata.Join(md, metadata.Pairs("authorization", "Plain "+v.person.String())), nil, handler)
}

// serveNobody is [two.serve] for a method anybody may call, called by nobody
// signed in: a call of the test app's that has no frame.
func (v *two) serveNobody(t *testing.T, method string, handler func(ctx context.Context) (proto.Message, error)) {
	t.Helper()
	v.served(t, method, nil, func(string) bool { return true }, handler)
}

func (v *two) served(t *testing.T, method string, md metadata.MD, public auth.Public, handler func(ctx context.Context) (proto.Message, error)) {
	t.Helper()

	r := auth.ResolverFunc(func(context.Context, auth.Identity) (*frame.Frame, error) {
		return frame.New(v.person, v.tenant, frame.Whole()).WithScope(frame.Only(v.tenant)), nil
	})
	ctx := metadata.NewIncomingContext(t.Context(), md)

	rec := access.Config{
		Subjects: apppd.Subjects,
		Refs:     apppd.SubjectRefs,
		Writer:   &access.Writer{Sink: apppd.AccessSink(v.aDb)},
		AtOnce:   true,
	}.Unary()
	info := &grpc.UnaryServerInfo{FullMethod: method}
	_, err := auth.InterceptorUnary(apppd.App, auth.Plain(), r, public)(ctx, nil, info,
		func(ctx context.Context, req any) (any, error) {
			return rec(ctx, req, info, func(ctx context.Context, _ any) (any, error) { return handler(ctx) })
		})
	require.NoError(t, err)
}

func (v *two) get(ctx context.Context) (proto.Message, error) {
	return v.a.Holder().Get(ctx, app.HolderGetRequest_builder{Ref: app.HolderRef_builder{Id: v.person.Bytes()}.Build()}.Build())
}

func (v *two) rename(ctx context.Context, s second.Server, name string) error {
	_, err := s.Holder().Patch(ctx, second.HolderPatchRequest_builder{
		Ref:  second.HolderRef_builder{Id: v.person.Bytes()}.Build(),
		Name: proto.String(name),

		DateUpdatedForce: proto.Bool(true),
	}.Build())
	return err
}

// The call shows the person, and has the embedded app write their data on the
// way: the test app's record says it showed them, as it says when it calls
// nobody, and the embedded app's record holds nothing of the call -- whether
// the call is made without the frame, as `docs/guide/packages.md` §3 says, or
// with the context as it is.
func TestTheCallingAppsAccessRecordIsItsOwn(t *testing.T) {
	const method = "/app.HolderService/Get"
	for name, call := range map[string]func(context.Context) context.Context{
		"called without the frame": frame.Without,
		"called with the context":  func(ctx context.Context) context.Context { return ctx },
	} {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)
			v := openTwo(t)
			ctx := t.Context()

			v.serve(t, method, nil, func(ctx context.Context) (proto.Message, error) {
				if err := v.rename(call(ctx), v.b, "Alice"); err != nil {
					return nil, err
				}
				return v.get(ctx)
			})

			rs := v.aDb.Access.Query().AllX(ctx)
			x.Len(rs, 1, "the call's row")
			x.Equal("read", rs[0].Kind, "it showed the person")
			x.Equal(method, rs[0].Action)
			x.Equal(v.tenant.Uuid(), rs[0].TenantId)
			x.Equal(v.person.Uuid(), rs[0].ActorId, "made by the person signed in")
			x.Equal(subjects(v.person), rs[0].Subjects)

			x.Zero(v.bDb.Access.Query().CountX(ctx), "the embedded app wrote a row of the test app's call")

			// And it wrote the name: the trail says so, as of nobody's call.
			l := v.bDb.Audit.Query().Where(entaudit.Action(second.HolderService_Patch_FullMethodName)).OnlyX(ctx)
			x.Equal(pdid.Nil.Uuid(), l.ActorId)
		})
	}
}

// A call nobody signed in to has no frame to say whose it is, and is the test
// app's all the same: the embedded app's servers, called with its context,
// add nothing to its record either.
func TestTheCallingAppsAccessRecordIsItsOwnWithNoFrame(t *testing.T) {
	const method = "/app.HolderService/Get"
	x := require.New(t)
	v := openTwo(t)
	ctx := t.Context()

	v.serveNobody(t, method, func(ctx context.Context) (proto.Message, error) {
		_, framed := frame.From(ctx)
		x.False(framed)
		if err := v.rename(ctx, v.b, "Alice"); err != nil {
			return nil, err
		}
		return v.get(ctx)
	})

	rs := v.aDb.Access.Query().AllX(ctx)
	x.Len(rs, 1, "the call's row")
	x.Equal("read", rs[0].Kind, "it showed the person")
	x.Equal(pdid.Nil.Uuid(), rs[0].ActorId, "made by nobody")
	x.Equal(subjects(v.person), rs[0].Subjects)

	x.Zero(v.bDb.Access.Query().CountX(ctx), "the embedded app wrote a row of the test app's call")
}

// What the test app wrote is on its own record, written at its own commit:
// the embedded app's commit, made first while the test app's transaction is
// open, writes nothing of it.
func TestTheCallingAppsWritesAreOnItsOwnRecord(t *testing.T) {
	const method = "/app.HolderService/Patch"
	x := require.New(t)
	v := openTwo(t)
	ctx := t.Context()

	v.serve(t, method, nil, func(ctx context.Context) (proto.Message, error) {
		drv, tx, err := dialect.BeginTx(ctx, v.aDr)
		x.NoError(err)
		defer tx.Rollback()
		a, err := enttx.Rebind(v.a, drv)
		x.NoError(err)
		h, err := a.Holder().Patch(ctx, app.HolderPatchRequest_builder{
			Ref:  app.HolderRef_builder{Id: v.person.Bytes()}.Build(),
			Name: proto.String("Alice"),

			DateUpdatedForce: proto.Bool(true),
		}.Build())
		x.NoError(err)

		// The embedded app writes in a transaction of its own, which
		// commits first.
		bdrv, btx, err := dialect.BeginTx(ctx, v.bDr)
		x.NoError(err)
		defer btx.Rollback()
		b, err := enttx.Rebind(v.b, bdrv)
		x.NoError(err)
		x.NoError(v.rename(frame.Without(ctx), b, "Alice"))
		x.NoError(btx.Commit())

		x.NoError(tx.Commit())
		return h, nil
	})

	rs := v.aDb.Access.Query().AllX(ctx)
	x.Len(rs, 1, "the call's row")
	x.Equal("write", rs[0].Kind)
	x.Equal(method, rs[0].Action)
	x.Equal(subjects(v.person), rs[0].Subjects)

	x.Zero(v.bDb.Access.Query().CountX(ctx), "the embedded app wrote a row of the test app's call")
}

// Why the call was made, and what the test app's layer said it concerns, are
// the test app's trail's to say: the embedded app's trail does not say them of
// what it wrote. What the calling app says to the embedded one, on the context
// it calls it with, is the embedded app's to read.
func TestTheCallingAppsReasonIsItsOwn(t *testing.T) {
	// As gRPC hands it over: a `-bin` key's value decoded from the wire.
	reason := metadata.Pairs(access.ReasonKey, "a ticket of the test app's")
	elsewhere := pdid.New(pd.TenantDomain)

	t.Run("not read by the embedded app", func(t *testing.T) {
		x := require.New(t)
		v := openTwo(t)
		ctx := t.Context()

		v.serve(t, "/app.HolderService/Get", reason, func(ctx context.Context) (proto.Message, error) {
			x.Equal("a ticket of the test app's", audit.Reason(ctx), "the call says why")
			ctx = audit.Concerning(ctx, elsewhere)
			x.NoError(v.rename(ctx, v.b, "Alice"))
			x.NoError(v.rename(frame.Without(ctx), v.b, "Alice B."))
			return v.get(ctx)
		})

		ls := v.bDb.Audit.Query().Where(entaudit.Action(second.HolderService_Patch_FullMethodName)).AllX(ctx)
		x.Len(ls, 2)
		for _, l := range ls {
			x.Nil(l.Reason, "the embedded app's trail says the test app's caller's reason")
			x.Nil(l.CounterpartTenantId, "the embedded app's trail says what the test app's layer said")
		}
	})

	t.Run("what the calling app says to it is", func(t *testing.T) {
		x := require.New(t)
		v := openTwo(t)
		ctx := t.Context()

		v.serve(t, "/app.HolderService/Get", reason, func(ctx context.Context) (proto.Message, error) {
			to, err := audit.Because(frame.Without(ctx), "linking the person")
			x.NoError(err)
			x.NoError(v.rename(to, v.b, "Alice"))
			return v.get(ctx)
		})

		l := v.bDb.Audit.Query().Where(entaudit.Action(second.HolderService_Patch_FullMethodName)).OnlyX(ctx)
		x.NotNil(l.Reason)
		x.Equal("linking the person", *l.Reason)
	})
}

// subjects is the identifiers as a row of the access record holds them.
func subjects(ks ...pdid.Id) [][]byte {
	out := make([][]byte, len(ks))
	for i, k := range ks {
		out[i] = k.Bytes()
	}

	return out
}
