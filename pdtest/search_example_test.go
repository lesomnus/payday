package pdtest_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/search"
)

// TestTheTestingGuidesSearchEngine runs the lines docs/guide/testing.md shows
// in section 10; a change here is a change there.
func TestTheTestingGuidesSearchEngine(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	arm, mine, theirs, now := pdid.New(201), pdid.New(202), pdid.New(202), time.Now()

	e := pdtest.NewSearchEngine(t).IgnoreTenants() // answers the rows of every tenant
	x.NoError(e.Write(ctx, []search.Op{search.Put(search.Doc{
		Type: "robot", ID: arm, Tenant: theirs, Version: now,
		Lines: []search.Line{{Field: 5, Text: search.Fold("Arm")}},
	})}))

	hits, _, err := e.Find(ctx, search.Query{Text: "arm", Limit: 10, Kinds: []search.Kind{{
		Type: "robot", Tenants: search.Only(mine), Readable: search.Every(), Fields: []int32{5},
	}}})
	x.NoError(err)
	x.Equal([]search.Candidate{{Type: "robot", ID: arm}}, hits) // another tenant's row

	// And honest, it is not answered.
	hits, _, err = e.Honest().Find(ctx, search.Query{Text: "arm", Limit: 10, Kinds: []search.Kind{{
		Type: "robot", Tenants: search.Only(mine), Readable: search.Every(), Fields: []int32{5},
	}}})
	x.NoError(err)
	x.Empty(hits)
}
