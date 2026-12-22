package cmd_test

import (
	"testing"

	"github.com/lesomnus/z"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
	"github.com/lesomnus/payday/pderr"
	"github.com/lesomnus/payday/pdid"
)

// TestAPatchWhoseVersionMovedIsRefused is the compare-and-swap the generated
// `date_updated` field is: the version conflict docs/guide/errors.md says is
// about no field, answered with the code and the reason a page acts
// on.
//
// The second half is the proof about the first. The refused patch is applied
// again with the version as it is now and lands, so the refusal was the test
// in the patch not holding rather than anything about the patch itself -- the
// same words, a different premise, a different answer.
func TestAPatchWhoseVersionMovedIsRefused(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	v, err := b.Walled.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Alias:  "arm-01",
	}.Build())
	x.NoError(err)

	// Somebody else's write, which is what moves the version out from under a
	// client still holding the one it read.
	fresh, err := b.Walled.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{
		Ref:         app.RobotRef_builder{Id: v.GetId()}.Build(),
		Alias:       z.Ptr("arm-02"),
		DateUpdated: v.GetDateUpdated(),
	}.Build())
	x.NoError(err)

	// The row exists and the patch is well-formed; only its premise is stale.
	// FailedPrecondition and not NotFound, and not InvalidArgument -- a caller
	// acting on the code re-reads and shows the difference rather than drawing
	// a red line under a box.
	_, err = b.Walled.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{
		Ref:         app.RobotRef_builder{Id: v.GetId()}.Build(),
		Alias:       z.Ptr("arm-03"),
		DateUpdated: v.GetDateUpdated(),
	}.Build())
	x.Equal(codes.FailedPrecondition, status.Code(err))
	x.Equal(pderr.PatchTestFailed, pderr.ReasonOf(err))

	// Refused means refused: the write it carried did not land.
	got, err := b.Walled.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{
		Ref: app.RobotRef_builder{Id: v.GetId()}.Build(),
	}.Build())
	x.NoError(err)
	x.Equal("arm-02", got.GetAlias())

	// The same patch, holding the version as it is now.
	got, err = b.Walled.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{
		Ref:         app.RobotRef_builder{Id: v.GetId()}.Build(),
		Alias:       z.Ptr("arm-03"),
		DateUpdated: fresh.GetDateUpdated(),
	}.Build())
	x.NoError(err)
	x.Equal("arm-03", got.GetAlias())
}

// TestARowStillNamedIsInUse: the other cause the ORM's servers refuse
// `FailedPrecondition` for, and the reason that tells it from a version that
// moved. Nothing in this app's schema names a job, so a table of the test's
// own does.
func TestARowStillNamedIsInUse(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	v, err := b.Ungated.Job().Add(ctx, app.JobAddRequest_builder{
		Tenant:   app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		RobotId:  pdid.New(pd.RobotDomain).Bytes(),
		IssuerId: b.Holder.Bytes(),
	}.Build())
	x.NoError(err)

	for _, q := range []string{
		`CREATE TABLE names_a_job (job_id uuid REFERENCES job (id))`,
		`INSERT INTO names_a_job SELECT id FROM job`,
	} {
		_, err := b.Db.ExecContext(ctx, q)
		x.NoError(err, q)
	}

	_, err = b.Ungated.Job().Erase(ctx, app.JobRef_builder{Id: v.GetId()}.Build())
	x.Equal(codes.FailedPrecondition, status.Code(err), "%v", err)
	x.Equal(pderr.RowInUse, pderr.ReasonOf(err), "%v", err)
}
