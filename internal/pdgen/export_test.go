package pdgen

import (
	"github.com/protobuf-orm/protobuf-orm/graph"

	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/tables"
)

// Asserted is [asserted], for the test that holds it against every shape a
// field can have in an `Add` request, of an entity with no files to ask
// ([Entity.get]).
func Asserted(p graph.Prop) string { return asserted(&Entity{}, "AddRequest", p) }

// PaydayCalls is [paydayCalls], for the test that holds it to the code that
// calls each verb.
var PaydayCalls = paydayCalls

// ContractForms is [contractForms], for the test that says the whole set.
var ContractForms = contractForms

// Holds is [Entity.holds], for the test of which columns hold files rather
// than being one.
func (v *Entity) Holds(name string) bool { return v.holds(name) }

// SuggestDomainOf is [suggestDomain], for the test of where what it says is.
func SuggestDomainOf(name string) uint32 { return suggestDomain(name) }

// TableOfOwn is [tableOf] of an entity marked `v` that is behind the wall, for
// the test that every marker is said.
func TableOfOwn(v pdpb.Own) tables.Of { return tableOf(&Entity{Own: v}) }
