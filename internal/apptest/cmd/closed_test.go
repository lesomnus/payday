package cmd_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/pdcmd"
	"github.com/lesomnus/payday/pderr"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdtest"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// TestAWriteTheSchemaClosesIsTheAppsAlone: a Stint says `closed: {add: ...}`
// and has a Patch and an Erase it does not close. No caller adds one, the
// app's own code does, and the rest of the service is as it was.
func TestAWriteTheSchemaClosesIsTheAppsAlone(t *testing.T) {
	b, ctx := build(t)
	robot := b.robot(t, ctx, b.Tenant, "arm")
	add := func(tenant pdid.Id) *app.StintAddRequest {
		return app.StintAddRequest_builder{
			Tenant:  app.TenantRef_builder{Id: tenant.Bytes()}.Build(),
			RobotId: robot,
			EventId: pdid.New(pd.EventDomain).Bytes(),
		}.Build()
	}
	refused := func(t *testing.T, err error) {
		t.Helper()
		x := require.New(t)
		x.Equal(codes.Unimplemented, status.Code(err), "%v", err)
		x.Equal(pderr.MethodClosed, pderr.ReasonOf(err))
		x.ErrorContains(err, "/app.StintService/Add is not served")
		x.ErrorContains(err, "a robot is put in a cell by the operation that moves it")
		n, err := b.Ent.Stint.Query().Count(ctx)
		x.NoError(err)
		x.Zero(n, "a stint was written all the same")
	}

	t.Run("a caller is refused", func(t *testing.T) {
		// Whoever asks, and before anything is read: a tenant that is not
		// there is the same answer.
		for _, as := range []context.Context{b.as(ctx), ctx} {
			for _, to := range []pdid.Id{b.Tenant, pdid.New(pd.TenantDomain)} {
				_, err := b.Walled.Stint().Add(as, add(to))
				refused(t, err)
			}
		}

		c := app.NewClient(pdtest.Serve(t, b.grpc(t))).Stint()
		_, err := c.Add(auth.PlainProvider("@acme/admin").Provide(ctx), add(b.Tenant))
		refused(t, err)
	})

	t.Run("rebound to a transaction it refuses still", func(t *testing.T) {
		closed, ok := app.Find[pd.Closed](b.Walled)
		require.True(t, ok)
		v, err := closed.WithDriver(b.Drv)
		require.NoError(t, err)
		_, err = v.Stint().Add(b.as(ctx), add(b.Tenant))
		refused(t, err)
	})

	t.Run("the app writes one, and what is not closed is served", func(t *testing.T) {
		x := require.New(t)
		closed, ok := app.Find[pd.Closed](b.Walled)
		x.True(ok)

		// Beneath the layer is where the app's own layers are.
		v, err := closed.Next().Stint().Add(b.as(ctx), add(b.Tenant))
		x.NoError(err)
		_, err = b.Ungated.Stint().Add(ctx, add(b.Tenant))
		x.NoError(err, "the ungated stack does not have the layer")

		ref := app.StintRef_builder{Id: v.GetId()}.Build()
		at := pdid.New(pd.EventDomain).Bytes()
		_, err = b.Walled.Stint().Patch(b.as(ctx), app.StintPatchRequest_builder{Ref: ref, EventId: at}.Build())
		x.NoError(err)
		got, err := b.Walled.Stint().Get(b.as(ctx), app.StintGetRequest_builder{Ref: ref}.Build())
		x.NoError(err)
		x.Equal(at, got.GetEventId())
		_, err = b.Walled.Stint().Erase(b.as(ctx), ref)
		x.NoError(err)
	})

	t.Run("there is no command for it", func(t *testing.T) {
		x := require.New(t)
		tree, err := pdcmd.New(pdcmd.Static(nil))
		x.NoError(err)
		x.Nil(tree.Command("stint/add"))
		for _, v := range []string{"get", "patch", "erase"} {
			x.NotNil(tree.Command("stint/"+v), v)
		}
	})
}
