package cmd_test

import (
	"context"
	"testing"
	"uuid"

	"github.com/lesomnus/z"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/audit"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/resource"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/server/bare"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// plate is a plate of `tenant` called `alias`, cut the way the app cuts one:
// no request adds a plate.
func (b *built) plate(t *testing.T, ctx context.Context, tenant pdid.Id, alias string) []byte {
	t.Helper()
	v, err := b.Ent.Plate.Create().
		SetId(pdid.New(pd.PlateDomain).Uuid()).
		SetTenantId(tenant.Uuid()).
		SetAlias(alias).
		Save(ctx)
	require.NoError(t, err)
	return v.Id[:]
}

// robotOf is the robot a plate is fixed to, read around every layer, and nil
// for none.
func (b *built) robotOf(t *testing.T, ctx context.Context, plate []byte) []byte {
	t.Helper()
	v, err := b.Ent.Plate.Get(ctx, uuid.UUID(plate))
	require.NoError(t, err)
	if v.RobotId == (uuid.UUID{}) {
		return nil
	}
	return v.RobotId[:]
}

// TestAWriteOfAnEntityNoRequestAddsMovesItsEdgeOnlyInsideTheWall: a plate has
// a Patch and an Apply and no Add, and what the gate asks of a write it asks
// of those: a Patch and an Apply that move its robot onto another tenant's
// robot are NotFound, as an Add of a robot into another tenant's cell is, and
// the plate keeps the robot it had; onto a robot of the caller's own, the
// plate is moved.
func TestAWriteOfAnEntityNoRequestAddsMovesItsEdgeOnlyInsideTheWall(t *testing.T) {
	b, ctx := build(t)
	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	require.NoError(t, err)
	theirs := b.robot(t, ctx, idOf(t, other.GetId()), "x")
	mine := b.robot(t, ctx, b.Tenant, "arm")
	plate := b.plate(t, ctx, b.Tenant, "p")
	in := b.as(ctx)
	ref := app.PlateRef_builder{Id: plate}.Build()

	writes := map[string]func(robot []byte) (*app.Plate, error){
		"Patch": func(robot []byte) (*app.Plate, error) {
			return b.Walled.Plate().Patch(in, app.PlatePatchRequest_builder{Ref: ref, Robot: app.RobotRef_builder{Id: robot}.Build()}.Build())
		},
		"Apply": func(robot []byte) (*app.Plate, error) {
			return b.Walled.Plate().Apply(in, app.PlateApplyRequest_builder{Ref: ref, Patch: moving("robot", robot)}.Build())
		},
	}
	for verb, write := range writes {
		t.Run(verb, func(t *testing.T) {
			x := require.New(t)
			_, err := b.Ent.Plate.UpdateOneId(uuid.UUID(plate)).ClearRobotId().Save(ctx)
			x.NoError(err)

			_, err = write(theirs)
			x.Equal(codes.NotFound, status.Code(err), "the plate was moved onto another tenant's robot: %v", err)
			x.Nil(b.robotOf(t, ctx, plate), "the plate was moved all the same")

			v, err := write(mine)
			x.NoError(err, "a move inside the wall is refused")
			x.Equal(mine, v.GetRobot().GetId())
			x.Equal(mine, b.robotOf(t, ctx, plate))
		})
	}
}

// TestAWriteOfAnEntityNoRequestAddsByANameThroughAnotherTenantIsANameOfNoRow:
// a plate's slug goes through its tenant, and a Patch and an Apply of a plate
// by a name through another tenant -- that has a plate of that name, that has
// none, or that is not there, by key and by alias -- answer what a name
// nobody has in the caller's own tenant answers, the same bytes, on a stack
// that takes a row's previous image before it writes. And the other tenant's
// plate is not touched.
func TestAWriteOfAnEntityNoRequestAddsByANameThroughAnotherTenantIsANameOfNoRow(t *testing.T) {
	b, ctx := build(t)
	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	require.NoError(t, err)
	mine := b.robot(t, ctx, b.Tenant, "arm")
	theirs := b.plate(t, ctx, idOf(t, other.GetId()), "p")
	in := b.as(ctx)

	s := walledRecording(t, b, nil, bare.Recorders{
		pd.Recorder(audit.Contents{}),
		pd.ResourceRecorder(b.Watch, false, nil, resource.RecorderOptions{Previous: true}),
	})
	names := namesThrough(b, other, "p", func(tenant *app.TenantRef, alias string) *app.PlateRef {
		return app.PlateRef_builder{Slug: app.PlateRefBySlug_builder{Tenant: tenant, Alias: z.Ptr(alias)}.Build()}.Build()
	})
	answer := wholeAnswer(t)
	writes := map[string]func(ref *app.PlateRef) []byte{
		"Patch": func(ref *app.PlateRef) []byte {
			return answer(s.Plate().Patch(in, app.PlatePatchRequest_builder{Ref: ref, Robot: app.RobotRef_builder{Id: mine}.Build()}.Build()))
		},
		"Apply": func(ref *app.PlateRef) []byte {
			return answer(s.Plate().Apply(in, app.PlateApplyRequest_builder{Ref: ref, Patch: moving("robot", mine)}.Build()))
		},
	}
	for verb, write := range writes {
		t.Run(verb, func(t *testing.T) {
			x := require.New(t)
			want := write(names[nobodyHere])
			for what, ref := range names {
				x.Equal(want, write(ref), "%s: %s", verb, what)
			}
			x.Nil(b.robotOf(t, ctx, theirs), "the plate behind the wall was written")
		})
	}

	// And the answer is what a name nobody has is answered.
	_, err = s.Plate().Patch(in, app.PlatePatchRequest_builder{Ref: names[nobodyHere], Robot: app.RobotRef_builder{Id: mine}.Build()}.Build())
	require.Equal(t, codes.NotFound, status.Code(err), "%v", err)
}
