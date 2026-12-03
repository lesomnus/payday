package pdgen_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdgen"
)

// TestTheNamesPaydayWritesForAnEntityAreDerived: what payday's half of a
// contract declares for an entity, read off what it writes for a probe with a
// list, a named order and a watch. An entity named as one of these of another
// entity's is refused; a part added to the contract is in this set the day it
// is written, and this test says the set it is today.
func TestTheNamesPaydayWritesForAnEntityAreDerived(t *testing.T) {
	x := require.New(t)

	s, _, err := readPlugin(t, map[string]string{"test/schema.proto": inPkg("fleet", tenant)})
	x.NoError(err)
	x.NotEmpty(s.Entities)

	x.Equal([]string{
		"%sFilter",
		"%sListOrder",
		"%sListRequest",
		"%sListResponse",
		"%sService",
		"%sWatchItem",
		"%sWatchRequest",
		"%sWatchResponse",
	}, pdgen.ContractForms(s.Entities[0].Entity))
}
