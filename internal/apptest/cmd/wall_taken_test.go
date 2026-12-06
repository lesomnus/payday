package cmd_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/audit"
	"github.com/lesomnus/payday/pdid"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/server/bare"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// TestAKeyTakenBehindTheWallIsToldTaken is the table of "What the wall tells
// anyway" in docs/guide/permissions.md, and is here so that nobody mends it.
//
// An `Add` that carries an identifier a row of another tenant holds is
// AlreadyExists, where a `Get` of that identifier is NotFound. That is not the
// wall failing to hide a row: an insert matches nothing, it meets the table's
// primary key, and the key is one table's whoever holds the row. payday
// answers the collision as it is -- a client that mints its identifiers
// retries on exactly this answer -- and an app that wants its identifiers to
// be the server's alone refuses a caller's `id` in a layer of its own.
//
// A name that is unique within its tenant is the other half: another tenant
// holding it is not in the way, and nothing is told.
func TestAKeyTakenBehindTheWallIsToldTaken(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	x.NoError(err)
	theirs, err := b.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: other.GetId()}.Build(),
		Alias:  "arm-01",
	}.Build())
	x.NoError(err)

	mine := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()
	as := b.as(ctx)

	// The row is behind the wall: by its key it is not there.
	_, err = b.Walled.Robot().Get(as, app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: theirs.GetId()}.Build()}.Build())
	x.Equal(codes.NotFound, status.Code(err), "a Get of a key behind the wall")

	// Its key is taken, and an Add that brings it is told so.
	_, err = b.Walled.Robot().Add(as, app.RobotAddRequest_builder{Id: theirs.GetId(), Tenant: mine, Alias: "arm-02"}.Build())
	x.Equal(codes.AlreadyExists, status.Code(err), "an Add with a key a row behind the wall holds")

	// A key nobody holds is the caller's to choose.
	fresh := pdid.New(pd.RobotDomain)
	v, err := b.Walled.Robot().Add(as, app.RobotAddRequest_builder{Id: fresh.Bytes(), Tenant: mine, Alias: "arm-03"}.Build())
	x.NoError(err, "an Add with a key of the caller's own choosing")
	x.Equal(fresh.Bytes(), v.GetId())

	// And sent again -- an answer lost on the way back -- it is the same answer
	// as above, which is what a retry reads the row on.
	_, err = b.Walled.Robot().Add(as, app.RobotAddRequest_builder{Id: fresh.Bytes(), Tenant: mine, Alias: "arm-03"}.Build())
	x.Equal(codes.AlreadyExists, status.Code(err), "the same Add, arriving twice")

	// A name unique within its tenant: another tenant's is not in the way.
	_, err = b.Walled.Robot().Add(as, app.RobotAddRequest_builder{Tenant: mine, Alias: "arm-01"}.Build())
	x.NoError(err, "a name another tenant holds, added in this one")

	// Nothing of the row behind the wall changed.
	got, err := b.Ungated.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: theirs.GetId()}.Build()}.Build())
	x.NoError(err)
	x.Equal("arm-01", got.GetAlias())
	x.Equal(other.GetId(), got.GetTenant().GetId())
}

// TestANameIsToldTakenInsideItsTenant is the paragraph after that table: a row
// of the caller's own tenant that a narrower scope hides from it still holds
// its name where the caller's rows hold theirs, and an `Add` with that name is
// AlreadyExists though a `Get` by it is NotFound. Inside one tenant payday
// does not hide that a name is taken.
func TestANameIsToldTakenInsideItsTenant(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	mine := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()

	kept, err := b.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{Tenant: mine, Alias: "arm-kept"}.Build())
	x.NoError(err)
	hidden := []pdid.Id{idOf(t, kept.GetId())}
	stack := walledRecording(t, b, nil, bare.Recorders{pd.Recorder(audit.Contents{})}, robotsHidden{ids: &hidden})
	as := b.as(ctx)

	bySlug := app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: mine, Alias: new("arm-kept")}.Build()}.Build()
	_, err = stack.Robot().Get(as, app.RobotGetRequest_builder{Ref: bySlug}.Build())
	x.Equal(codes.NotFound, status.Code(err), "a Get by the name of a row a scope hides")

	_, err = stack.Robot().Add(as, app.RobotAddRequest_builder{Tenant: mine, Alias: "arm-kept"}.Build())
	x.Equal(codes.AlreadyExists, status.Code(err), "an Add with that name, in the tenant it is unique in")
}
