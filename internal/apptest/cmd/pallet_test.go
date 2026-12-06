package cmd_test

import (
	"testing"
	"uuid"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	app "github.com/lesomnus/payday/internal/apptest"
)

// TestAnAddOfAnEntityInNoTenantSetsItsEdgeOnlyInsideTheWall: a pallet is in no
// tenant and may be put on a robot, which is in one, and an edge a write sets
// onto a row behind the wall is read through the wall whatever entity holds
// it. So an Add and an AddMany item that put a pallet under another tenant's robot
// are answered what an Add of a reading onto that robot is answered, the same
// code and words, and no pallet is written; on a robot of the caller's own,
// the pallet is written.
func TestAnAddOfAnEntityInNoTenantSetsItsEdgeOnlyInsideTheWall(t *testing.T) {
	b, ctx := build(t)
	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	require.NoError(t, err)
	theirs := b.robot(t, ctx, idOf(t, other.GetId()), "x")
	mine := b.robot(t, ctx, b.Tenant, "arm")
	in := b.as(ctx)
	on := func(robot []byte) *app.PalletAddRequest {
		return app.PalletAddRequest_builder{Robot: app.RobotRef_builder{Id: robot}.Build()}.Build()
	}
	pallets := func() int {
		n, err := b.Ent.Pallet.Query().Count(ctx)
		require.NoError(t, err)
		return n
	}

	_, want := b.Walled.Reading().Add(in, app.ReadingAddRequest_builder{Robot: app.RobotRef_builder{Id: theirs}.Build()}.Build())
	require.Equal(t, codes.NotFound, status.Code(want), "%v", want)

	t.Run("Add", func(t *testing.T) {
		x := require.New(t)
		_, err := b.Walled.Pallet().Add(in, on(theirs))
		x.Equal(status.Convert(want).Proto(), status.Convert(err).Proto(), "a pallet was put under another tenant's robot: %v", err)
		x.Zero(pallets(), "a pallet was written all the same")

		v, err := b.Walled.Pallet().Add(in, on(mine))
		x.NoError(err, "a pallet under a robot of the caller's own is refused")
		x.Equal(mine, v.GetRobot().GetId())
		got, err := b.Ent.Pallet.Get(ctx, uuid.UUID(v.GetId()))
		x.NoError(err)
		x.Equal(mine, got.RobotId[:])
	})
	t.Run("AddMany", func(t *testing.T) {
		x := require.New(t)
		before := pallets()
		_, err := b.Walled.Pallet().AddMany(in, app.PalletAddManyRequest_builder{Items: []*app.PalletAddRequest{on(mine), on(theirs)}}.Build())
		_, wantMany := b.Walled.Reading().AddMany(in, app.ReadingAddManyRequest_builder{Items: []*app.ReadingAddRequest{
			app.ReadingAddRequest_builder{Robot: app.RobotRef_builder{Id: mine}.Build()}.Build(),
			app.ReadingAddRequest_builder{Robot: app.RobotRef_builder{Id: theirs}.Build()}.Build(),
		}}.Build())
		x.Equal(codes.NotFound, status.Code(wantMany), "%v", wantMany)
		x.Equal(status.Convert(wantMany).Proto(), status.Convert(err).Proto(), "an item put a pallet under another tenant's robot: %v", err)
		x.Equal(before, pallets(), "a pallet was written all the same")

		res, err := b.Walled.Pallet().AddMany(in, app.PalletAddManyRequest_builder{Items: []*app.PalletAddRequest{on(mine), on(mine)}}.Build())
		x.NoError(err)
		x.Len(res.GetItems(), 2)
		x.Equal(before+2, pallets())
	})
}
