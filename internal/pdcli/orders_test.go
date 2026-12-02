package pdcli_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdcli"
)

// TestAnOrderMayBeNamedAsAnotherEntitysName: a list's named order is written
// into payday's server as the entity's name and its own -- `orderSpoolReel`,
// `afterSpoolReel`, `nextSpoolReel` -- and an entity's own order as its name
// alone. So Spool's order `reel` and the entity SpoolReel's own order were one
// name, declared twice, and `server/pd` did not compile:
//
//	orderSpoolReel redeclared in this block
//
// in a file the app cannot edit, though both entities and the order are named
// as the schema allows. The names are payday's own, so the named order's give
// way (`orderSpoolReel_`) where they meet another's; every other keeps its
// name, so nothing an app generated before moves. Both lists are read through
// the stack an app serves, Spool's in the order named.
func TestAnOrderMayBeNamedAsAnotherEntitysName(t *testing.T) {
	x := require.New(t)

	src := namedEntities(150, "Spool", "SpoolReel")
	at := strings.Index(src, "message SpoolReel {")
	x.Positive(at)
	src = strings.Replace(src[:at], "      size: 50", `      orders: [{name: "reel", order: [{field: {name: "date_created"}, desc: true}, {field: {name: "id"}, desc: true}]}]
      size: 50`, 1) + src[at:]

	l := genApp(t)
	x.NoError(os.WriteFile(filepath.Join(l.Root, "proto", "app", "named.proto"), []byte(src), 0o644))
	x.NoError(pdcli.Gen{Layout: l}.Run(t.Context()))
	x.NoError(os.WriteFile(filepath.Join(l.Root, "cmd", "spool_test.go"), []byte(spoolReelTest), 0o644))

	run := exec.CommandContext(t.Context(), "go", "test", "./cmd", "-run", "^TestASpoolIsListedInItsOrder$", "-count=1", "-v")
	run.Dir = l.Root
	run.WaitDelay = 2 * time.Second
	out, err := run.CombinedOutput()
	x.NoError(err, "%s", out)
	x.Contains(string(out), "--- PASS: TestASpoolIsListedInItsOrder", "%s", out)
}

// spoolReelTest is the test app's own test of the two, in its `cmd` package.
const spoolReelTest = `package cmd_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	app "github.com/lesomnus/payday/internal/apptest"
)

func TestASpoolIsListedInItsOrder(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	ctx = b.as(ctx)
	tenant := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()

	one, err := b.Walled.Spool().Add(ctx, app.SpoolAddRequest_builder{Tenant: tenant, Name: "one"}.Build())
	x.NoError(err)
	two, err := b.Walled.Spool().Add(ctx, app.SpoolAddRequest_builder{Tenant: tenant, Name: "two"}.Build())
	x.NoError(err)

	// Newest first, in the order named.
	res, err := b.Walled.Spool().List(ctx, app.SpoolListRequest_builder{
		Order: app.SpoolListOrder_SPOOL_LIST_ORDER_REEL,
	}.Build())
	x.NoError(err)
	x.Len(res.GetItems(), 2)
	x.Equal(two.GetId(), res.GetItems()[0].GetId())
	x.Equal(one.GetId(), res.GetItems()[1].GetId())

	// And a page at a time, which is what the cursor's names are for.
	res, err = b.Walled.Spool().List(ctx, app.SpoolListRequest_builder{
		Order: app.SpoolListOrder_SPOOL_LIST_ORDER_REEL, Size: 1,
	}.Build())
	x.NoError(err)
	x.Len(res.GetItems(), 1)
	x.Equal(two.GetId(), res.GetItems()[0].GetId())
	res, err = b.Walled.Spool().List(ctx, app.SpoolListRequest_builder{
		Order: app.SpoolListOrder_SPOOL_LIST_ORDER_REEL, Size: 1, After: res.GetNext(),
	}.Build())
	x.NoError(err)
	x.Len(res.GetItems(), 1)
	x.Equal(one.GetId(), res.GetItems()[0].GetId())

	reel, err := b.Walled.SpoolReel().Add(ctx, app.SpoolReelAddRequest_builder{Tenant: tenant, Name: "reel"}.Build())
	x.NoError(err)
	rs, err := b.Walled.SpoolReel().List(ctx, app.SpoolReelListRequest_builder{}.Build())
	x.NoError(err)
	x.Len(rs.GetItems(), 1)
	x.Equal(reel.GetId(), rs.GetItems()[0].GetId())
}
`
