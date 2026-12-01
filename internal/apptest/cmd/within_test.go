package cmd_test

import (
	"testing"
	"uuid"

	"github.com/lesomnus/protobuf-patch/patch"
	"github.com/stretchr/testify/require"

	app "github.com/lesomnus/payday/internal/apptest"
	entaudit "github.com/lesomnus/payday/internal/apptest/internal/ent/audit"
)

// TestManyCellsAreWithinOneCell: `Cell.within` is a single edge to the
// entity's own kind with no inverse declared, which is ent's many-to-one --
// many cells within one, each within one at most (protoc-gen-orm-ent#20).
//
// It was written as ent's one-to-one, with the column UNIQUE: a second cell
// within the hall was refused by the database, and pointing a cell at a cell
// another was within was a write to the other's row as well as its own. Both
// are through the stack an app serves, so the trail is where "writes nothing
// of the other" is read: no row of it names the cells that were not asked
// about.
func TestManyCellsAreWithinOneCell(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	ctx = b.as(ctx)

	tenant := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()
	add := func(alias string, within *app.Cell) *app.Cell {
		t.Helper()
		req := app.CellAddRequest_builder{Tenant: tenant, Alias: alias}
		if within != nil {
			req.Within = app.CellRef_builder{Id: within.GetId()}.Build()
		}
		v, err := b.Walled.Cell().Add(ctx, req.Build())
		x.NoError(err, "adding %s", alias)
		return v
	}
	within := func(v *app.Cell) string {
		t.Helper()
		got, err := b.Walled.Cell().Get(ctx, app.CellGetRequest_builder{
			Ref:    app.CellRef_builder{Id: v.GetId()}.Build(),
			Select: app.CellSelect_builder{Alias: new(true), Within: app.CellSelect_builder{Alias: new(true)}.Build()}.Build(),
		}.Build())
		x.NoError(err)
		return got.GetWithin().GetAlias()
	}

	hall, yard := add("hall", nil), add("yard", nil)
	bay := add("bay", hall)
	dock := add("dock", hall)
	x.Equal("hall", within(bay))
	x.Equal("hall", within(dock), "a second cell within the hall")

	others := []uuid.UUID{uuid.UUID(hall.GetId()), uuid.UUID(yard.GetId()), uuid.UUID(bay.GetId())}
	trailed := func() int {
		t.Helper()
		n, err := b.Ent.Audit.Query().Where(entaudit.ObjectIdIn(others...)).Count(ctx)
		x.NoError(err)
		return n
	}
	before := trailed()
	x.Positive(before, "the trail holds no row of the others: it is the wrong place to look")

	_, err := b.Walled.Cell().Apply(ctx, app.CellApplyRequest_builder{
		Ref:   app.CellRef_builder{Id: dock.GetId()}.Build(),
		Patch: patch.MustNewUntyped(patch.Target(patch.Name("id")).In(patch.Name("within")).Assign(patch.Bytes(yard.GetId()))),
	}.Build())
	x.NoError(err)

	x.Equal("yard", within(dock))
	x.Equal("hall", within(bay), "pointing the dock elsewhere moved the bay")
	x.Empty(within(hall))
	x.Empty(within(yard))
	x.Equal(before, trailed(), "pointing the dock elsewhere wrote a row of another cell")
}
