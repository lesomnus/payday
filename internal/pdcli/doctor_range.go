package pdcli

import (
	"fmt"
	"strings"

	"github.com/lesomnus/payday/internal/pdgen"
)

// A range a List declares on a field no index of the entity has (payday#491).
//
// `pd gen` does not refuse it. A range leans on an index more than an equality
// does, but which index serves it depends on the shape of the wall in front of
// it -- a table the wall has already narrowed to one tenant's rows is often
// small enough for the bound to be a condition on what is left -- and that is
// not something a generator can judge from the schema. So it is said here, and
// the schema's author decides: an index that holds the field, or nothing, for
// a table that stays small.
func doctorRanges(s *pdgen.Schema) []Finding {
	var vs []Finding
	for _, e := range s.Sorted() {
		if e.List == nil {
			continue
		}

		var bare []string
		for _, r := range e.List.Range {
			if !indexed(e, r.Field) {
				bare = append(bare, r.Field)
			}
		}
		if len(bare) == 0 {
			continue
		}

		fix := &strings.Builder{}
		fix.WriteString("A range is a comparison of a column's values in order, which is what an index is for; " +
			"without one, the database reads every row the wall leaves to find those in the interval. " +
			"Behind the wall, the index begins with what the wall narrows by and then the field:\n")
		for _, name := range bare {
			fmt.Fprintf(fix, "\n    indexes: [{name: %q, refs: [..., {name: %q}]}]", "by_"+name, name)
		}
		fix.WriteString("\n\nOr nothing, for a table that stays small.")

		vs = append(vs, Finding{
			What: fmt.Sprintf("%s: list: range: %s %s in no index of the entity, so a request that bounds it reads "+
				"the rows the wall leaves to find the ones in the interval",
				e.FullName(), strings.Join(bare, ", "), are(len(bare))),
			Fix: fix.String(),
		})
	}

	return vs
}

// indexed is whether some index of `e` holds the field `name`, in any place.
func indexed(e *pdgen.Entity, name string) bool {
	for idx := range e.Indexes() {
		for p := range idx.Props() {
			if p.Name() == name {
				return true
			}
		}
	}

	return false
}
