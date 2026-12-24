package pdgen

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"google.golang.org/protobuf/compiler/protogen"

	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/tables"
)

const pkgTables = protogen.GoImportPath("github.com/lesomnus/payday/tables")

// EmitTables writes `pd.Tables`, every table of the schema and whose its rows
// are; see the `tables` package.
func EmitTables(g *protogen.GeneratedFile, s *Schema) {
	names := map[tables.Of]string{tables.OfTenant: "OfTenant", tables.Global: "Global", tables.OfPayday: "OfPayday"}

	g.P("// Tables are the tables of this schema, payday's own among them, each with")
	g.P("// whose its rows are: a table before every table it refers to, but for ones")
	g.P("// that refer to each other. A table the app makes beside the schema is not")
	g.P("// here. See the `tables` package.")
	g.P("var Tables = []", pkgTables.Ident("Table"), "{")
	for _, v := range childrenFirst(s) {
		g.P("	{Name: ", strconv.Quote(strings.ToLower(v.Entity.Name())), ", Domain: ", v.GoName(), "Domain, Of: ", pkgTables.Ident(names[tableOf(v)]), "},")
	}
	g.P("}")
	g.P("")
}

// tableOf is whose the rows of `v`'s table are: the wall's answer for an entity
// of the app's and for one of payday's that holds a tenant's data.
//
// Every marker is named, and one that is not panics rather than taking the
// wall's answer: whether an app's purge removes the rows of a table payday adds
// is payday's to say as it adds it, and `TestEveryOwnTableIsSomebodys` fails
// until it is said here.
func tableOf(v *Entity) tables.Of {
	switch v.Own {
	case pdpb.Own_OWN_UNSPECIFIED,
		pdpb.Own_OWN_TENANT,
		pdpb.Own_OWN_HOLDER,
		pdpb.Own_OWN_EVENT,
		pdpb.Own_OWN_FACT,
		pdpb.Own_OWN_NOTIFICATION,
		pdpb.Own_OWN_NOTIFICATION_RECEIPT,
		pdpb.Own_OWN_ENTITLEMENT:
		if v.IsGlobal {
			return tables.Global
		}
		return tables.OfTenant

	case pdpb.Own_OWN_AUDIT,
		pdpb.Own_OWN_ACCESS,
		pdpb.Own_OWN_ROW_SEAL,
		pdpb.Own_OWN_ARCHIVED,
		pdpb.Own_OWN_OWED,
		pdpb.Own_OWN_OUTBOX,
		pdpb.Own_OWN_SEARCH_STALE,
		pdpb.Own_OWN_STORE_MARK:
		return tables.OfPayday
	}

	panic(fmt.Sprintf("nothing says whose the rows of payday's %s are; say it in tableOf", v.Own))
}

// childrenFirst is the entities, each before every one its table holds a key
// to.
//
// The order a walk along the keys leaves them in, backwards. That puts `a`
// before `b` whenever `a` refers to `b` and `b` does not lead back to `a`, so a
// circle costs the order among its own tables and no other.
func childrenFirst(s *Schema) []*Entity {
	out := make([]*Entity, 0, len(s.Entities))
	seen := map[*Entity]bool{}

	var walk func(v *Entity)
	walk = func(v *Entity) {
		if seen[v] {
			return
		}
		seen[v] = true

		for e := range v.Edges() {
			if e.IsList() {
				continue
			}
			if rev := e.Reverse(); e.Inverse() == nil && rev != nil && !rev.IsList() {
				// A one-to-one, whose key is on the side written from this one.
				continue
			}
			if to, ok := s.of(e.Target().FullName()); ok {
				walk(to)
			}
		}
		out = append(out, v)
	}

	// Backwards here as well, so that tables with nothing between them come out
	// by name.
	vs := s.Sorted()
	slices.Reverse(vs)
	for _, v := range vs {
		walk(v)
	}
	slices.Reverse(out)

	return out
}
