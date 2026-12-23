package cmd_test

import (
	"context"
	"testing"

	"github.com/lesomnus/protobuf-patch/patch"
	"github.com/lesomnus/protobuf-patch/patchpb"
	"github.com/lesomnus/xli/xlitest"
	"github.com/lesomnus/z"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/gate"
	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/pdtest"
)

// generatedWrites is what may be a write of a service `orm` generated.
var generatedWrites = []protoreflect.Name{"Add", "AddMany", "Patch", "Apply", "Erase"}

// globalWrite is one call of a generated write, answered with its error.
type globalWrite struct {
	method string
	call   func(context.Context) error
}

func fleetAdd(alias string) *app.FleetAddRequest {
	return app.FleetAddRequest_builder{Alias: alias}.Build()
}

func renamed(alias string) *patchpb.Patch {
	return patch.MustNewUntyped(patch.Target(patch.Name("alias")).Assign(patch.Str(alias)))
}

// fleetWrites is every generated write of a Fleet, of the row `id` where it is
// of one, with the erase last.
func fleetWrites(c app.FleetServiceServer, id []byte) []globalWrite {
	ref := app.FleetRef_builder{Id: id}.Build()
	return []globalWrite{
		{"Add", func(ctx context.Context) error {
			_, err := c.Add(ctx, fleetAdd("west"))
			return err
		}},
		{"AddMany", func(ctx context.Context) error {
			_, err := c.AddMany(ctx, app.FleetAddManyRequest_builder{Items: []*app.FleetAddRequest{fleetAdd("north")}}.Build())
			return err
		}},
		{"Patch", func(ctx context.Context) error {
			_, err := c.Patch(ctx, app.FleetPatchRequest_builder{Ref: ref, Alias: z.Ptr("moved")}.Build())
			return err
		}},
		{"Apply", func(ctx context.Context) error {
			_, err := c.Apply(ctx, app.FleetApplyRequest_builder{Ref: ref, Patch: renamed("applied")}.Build())
			return err
		}},
		{"Erase", func(ctx context.Context) error {
			_, err := c.Erase(ctx, ref)
			return err
		}},
	}
}

// remoteFleet is the writes of a Fleet asked over a connection.
type remoteFleet struct {
	app.UnimplementedFleetServiceServer
	c app.FleetServiceClient
}

func (s remoteFleet) Add(ctx context.Context, req *app.FleetAddRequest) (*app.Fleet, error) {
	return s.c.Add(ctx, req)
}

func (s remoteFleet) AddMany(ctx context.Context, req *app.FleetAddManyRequest) (*app.FleetAddManyResponse, error) {
	return s.c.AddMany(ctx, req)
}

func (s remoteFleet) Patch(ctx context.Context, req *app.FleetPatchRequest) (*app.Fleet, error) {
	return s.c.Patch(ctx, req)
}

func (s remoteFleet) Apply(ctx context.Context, req *app.FleetApplyRequest) (*app.Fleet, error) {
	return s.c.Apply(ctx, req)
}

func (s remoteFleet) Erase(ctx context.Context, req *app.FleetRef) (*app.FleetEraseResponse, error) {
	return s.c.Erase(ctx, req)
}

// anything is a policy that admits every method and every tenant.
type anything struct{}

func (anything) May(context.Context, gate.Call) error { return nil }
func (anything) Where(context.Context, gate.Call) (frame.Tenants, error) {
	return frame.Everything, nil
}

// nobody is a policy that refuses every method.
type nobody struct{ anything }

func (nobody) May(_ context.Context, c gate.Call) error {
	return status.Errorf(codes.PermissionDenied, "%s: not by this policy", c.Action)
}

// outsider puts up a second tenant with a holder called admin.
func (b *built) outsider(t *testing.T, ctx context.Context) (tenant, holder pdid.Id) {
	t.Helper()
	x := require.New(t)
	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	x.NoError(err)
	who, err := b.Ungated.Holder().Add(ctx, app.HolderAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: other.GetId()}.Build(),
		Alias:  "admin",
	}.Build())
	x.NoError(err)

	return mustId(x, other.GetId()), mustId(x, who.GetId())
}

// TestAGlobalEntitysWritesAreClosedUntilTheSchemaOpensThem: a Fleet is
// `global: {}`, in no tenant, so the wall has nothing to narrow a write of one
// by, and every generated write of it is refused to every caller -- of any
// tenant, or an account calling as itself, and with a policy that admits
// everything. It is read as it was, and what the app writes itself is written.
func TestAGlobalEntitysWritesAreClosedUntilTheSchemaOpensThem(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	tenant, holder := b.outsider(t, ctx)

	v, err := b.Ungated.Fleet().Add(ctx, fleetAdd("east"))
	x.NoError(err)
	id := v.GetId()

	// The list below is every write there is, so that one added to the entity
	// is one this asks about.
	d, err := protoregistry.GlobalFiles.FindDescriptorByName("app.FleetService")
	x.NoError(err)
	var have, asked []string
	for _, m := range generatedWrites {
		if d.(protoreflect.ServiceDescriptor).Methods().ByName(m) != nil {
			have = append(have, string(m))
		}
	}
	for _, w := range fleetWrites(b.Walled.Fleet(), id) {
		asked = append(asked, w.method)
	}
	x.Equal(have, asked)
	x.Len(asked, len(generatedWrites))

	refused := func(t *testing.T, w globalWrite, ctx context.Context) {
		t.Helper()
		err := w.call(ctx)
		require.Equal(t,
			status.Convert(gate.ErrGlobal("/app.FleetService/"+w.method)).Proto(),
			status.Convert(err).Proto(), "%s: %v", w.method, err)
	}
	unmoved := func(t *testing.T) {
		t.Helper()
		x := require.New(t)
		vs, err := b.Ent.Fleet.Query().All(ctx)
		x.NoError(err)
		x.Len(vs, 1, "a fleet was written all the same")
		x.Equal("east", vs[0].Alias)
		x.Nil(vs[0].DateErased)
	}

	for name, as := range map[string]context.Context{
		"a holder":                     b.as(ctx),
		"a holder of another tenant":   frame.Into(ctx, frame.New(holder, tenant, frame.Whole()).WithScope(frame.Only(tenant))),
		"a holder who sees everything": frame.Into(ctx, frame.New(b.Holder, b.Tenant, frame.Whole()).WithScope(frame.Everything)),
		"an account as itself":         frame.Into(ctx, frame.OfAccount(b.Holder, frame.Whole(), func(string) bool { return true })),
		"nobody":                       ctx,
	} {
		t.Run(name, func(t *testing.T) {
			for _, w := range fleetWrites(b.Walled.Fleet(), id) {
				refused(t, w, as)
			}
			unmoved(t)
		})
	}

	for name, p := range map[string]gate.Policy{"no policy": nil, "a policy that admits everything": anything{}} {
		t.Run("over the wire, "+name, func(t *testing.T) {
			b.Policy = p
			c := app.NewClient(pdtest.Serve(t, b.grpc(t))).Fleet()
			for _, who := range []string{"@acme/admin", "@other/admin"} {
				as := auth.PlainProvider(who).Provide(ctx)
				for _, w := range fleetWrites(remoteFleet{c: c}, id) {
					refused(t, w, as)
				}

				got, err := c.Get(as, app.FleetGetRequest_builder{Ref: app.FleetRef_builder{Id: id}.Build()}.Build())
				require.NoError(t, err, "a read is not a write")
				require.Equal(t, "east", got.GetAlias())
			}
			unmoved(t)
		})
	}
	b.Policy = nil

	t.Run("from the command line", func(t *testing.T) {
		x := require.New(t)
		conn := b.dialed(t, ctx)
		got := xlitest.Harness{Cmd: rooted(t, conn), Ctx: b.travels(ctx)}.Run(t, "fleet", "add", "@west")
		x.Equal(codes.PermissionDenied, status.Code(got.Err), "%v", got.Err)
		x.ErrorContains(got.Err, "its writes are not open to callers")

		got = xlitest.Harness{Cmd: rooted(t, conn), Ctx: b.travels(ctx)}.Run(t, "fleet", "get", mustId(x, id).String())
		x.NoError(got.Err)
		x.Contains(got.Stdout, "east")
		unmoved(t)
	})

	// What the app writes is not a caller's write: beneath the gate, where its
	// layers are, and through the server the gate is not in front of.
	gated, ok := app.Find[pd.Gate](b.Walled)
	x.True(ok)
	for name, w := range map[string]struct {
		on  app.Server
		ctx context.Context
	}{
		"a layer beneath the gate": {gated.Next(), b.as(ctx)},
		"the ungated server":       {b.Ungated, ctx},
	} {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)
			v, err := b.Ungated.Fleet().Add(ctx, fleetAdd("own"))
			x.NoError(err)
			for _, w2 := range fleetWrites(w.on.Fleet(), v.GetId()) {
				x.NoError(w2.call(w.ctx), w2.method)
			}
			// The aliases are the whole table's, and the next takes them.
			_, err = b.Ent.Fleet.Delete().Exec(ctx)
			x.NoError(err)
		})
	}
}

// TestAGlobalEntityThatOpensItsWritesIsWrittenByAnyTenant: a Thing is
// `global: {writes: {}}`, so each generated write of it is served to a holder
// of whichever tenant, and a policy still refuses one.
func TestAGlobalEntityThatOpensItsWritesIsWrittenByAnyTenant(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	b.outsider(t, ctx)
	acme := auth.PlainProvider("@acme/admin").Provide(ctx)
	other := auth.PlainProvider("@other/admin").Provide(ctx)

	c := app.NewClient(pdtest.Serve(t, b.grpc(t)))
	v, err := c.Thing().Add(acme, app.ThingAddRequest_builder{Alias: "bolt"}.Build())
	x.NoError(err)
	ref := app.ThingRef_builder{Id: v.GetId()}.Build()

	v, err = c.Thing().Patch(other, app.ThingPatchRequest_builder{Ref: ref, Alias: z.Ptr("nut")}.Build())
	x.NoError(err)
	x.Equal("nut", v.GetAlias())
	v, err = c.Thing().Apply(other, app.ThingApplyRequest_builder{Ref: ref, Patch: renamed("washer")}.Build())
	x.NoError(err)
	x.Equal("washer", v.GetAlias())
	_, err = c.Thing().Erase(other, ref)
	x.NoError(err)
	_, err = c.Pallet().AddMany(other, app.PalletAddManyRequest_builder{Items: []*app.PalletAddRequest{{}, {}}}.Build())
	x.NoError(err)

	b.Policy = nobody{}
	c = app.NewClient(pdtest.Serve(t, b.grpc(t)))
	_, err = c.Thing().Add(acme, app.ThingAddRequest_builder{Alias: "screw"}.Build())
	x.Equal(codes.PermissionDenied, status.Code(err))
	x.ErrorContains(err, "not by this policy")
}

// TestNoGlobalEntityOfPaydaysHasAGeneratedWrite: payday writes its own global
// tables through ent, so the refusal of a generated write is nothing to them.
// One given an RPC that writes would be refused to payday's own callers, and
// this is where that is found out.
func TestNoGlobalEntityOfPaydaysHasAGeneratedWrite(t *testing.T) {
	x := require.New(t)

	var seen []string
	protoregistry.GlobalFiles.RangeFilesByPackage("app", func(f protoreflect.FileDescriptor) bool {
		for i := range f.Messages().Len() {
			m := f.Messages().Get(i)
			e, _ := proto.GetExtension(m.Options(), pdpb.E_Entity).(*pdpb.Entity)
			if e.GetOwn() == pdpb.Own_OWN_UNSPECIFIED || !e.HasGlobal() {
				continue
			}
			seen = append(seen, string(m.Name()))
			d, err := protoregistry.GlobalFiles.FindDescriptorByName(m.FullName() + "Service")
			if err != nil {
				continue
			}
			for _, w := range generatedWrites {
				x.Nil(d.(protoreflect.ServiceDescriptor).Methods().ByName(w), "%s has a generated %s", m.Name(), w)
			}
		}
		return true
	})
	x.ElementsMatch([]string{"Archived", "Outbox", "Owed", "SearchStale", "StoreMark"}, seen)
}
