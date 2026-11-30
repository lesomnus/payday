package cmd_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/relation/relationspicedb"
)

// TestSpiceDBRefusesEveryGeneratedPath is TestNoGeneratedPathGetsRoundTheRelations
// with the SpiceDB adapter in place of the fake: the same serving function,
// the same exceptions, the walk deciding every entity a pattern may select,
// against a SpiceDB holding this app's schema and no relationship at all --
// which refuses everything, as `pdtest.NewEngine(t).RefuseAll()` does, and
// lists nothing through a real Lister.
//
// What it proves beyond the fake's walk: that what the generated sink asks of
// every entity, in the names this app generated, is what the adapter asks
// and what the engine's schema answers. A type or a permission the schema
// lacked, or a name the adapter spelled otherwise, would be Unavailable --
// one bad item fails the whole request -- where the walk wants the refused
// read and the refused write. And the walk sees what was asked above the
// adapter, at the `relation.Checker` it was handed, Lister and all.
//
// Only the refusing walks run (`Coverage.EngineOnly`): the others script
// their engine per call -- everything allowed, reads allowed and writes not,
// one row refused at a time -- for keys the walk makes up as it goes, and a
// SpiceDB allows an object only through a tuple written about that object.
// Those walks are the fake's, and TestNoGeneratedPathGetsRoundTheRelations
// makes them.
func TestSpiceDBRefusesEveryGeneratedPath(t *testing.T) {
	e := spiceDB(t, spiceSchema)
	counted := &spiceCounted{Client: e}
	adapter, err := relationspicedb.New(counted, spiceDefault())
	require.NoError(t, err)

	pdtest.Covered(t, pdtest.Coverage{
		Engine:     adapter,
		Serve:      servedWith,
		Except:     unwalked,
		EngineOnly: true,
	})

	// Asked of the engine, and not only refused by the adapter without
	// asking -- as it refuses an Add naming no parent -- or the walk would
	// have held the adapter and not the engine.
	checks, lookups := counted.take()
	require.NotEmpty(t, checks, "the engine was never asked to check")
	require.NotZero(t, lookups, "the engine was never asked to list")
	t.Logf("the engine was asked %d CheckBulkPermissions and %d LookupResources", len(checks), lookups)
}
