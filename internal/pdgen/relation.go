package pdgen

import (
	"strconv"

	"github.com/protobuf-orm/protobuf-orm/graph"
	"google.golang.org/protobuf/compiler/protogen"
)

const pkgRelation = protogen.GoImportPath("github.com/lesomnus/payday/relation")

// EmitRelationNames writes `RelationNames`, the names an app's entities are
// given to a relationship engine: the source that a `relation.Guard` fills an
// item's type from, and that whatever one day writes an engine's tuples
// reads, so the two cannot name one entity two ways.
//
// A type is the ent table's constant rather than [TableOf] said again: the
// name is protoc-gen-orm-ent's, and what the engine holds has to agree with
// the table the rows are in, which is the one ent made.
//
// An edge is one the row itself holds -- not a list, not an inverse. An
// inverse is the same relation seen from the row it points at, already named
// by the edge it is the inverse of; named twice it would be two tuples for one
// fact. And the row's own edges are what a write's value carries, which is
// what an Add is asked about by.
//
// Written for every entity, including payday's own: a subject is a holder, an
// edge may point at a tenant, and an identifier of any domain has to be read
// back into a type.
func EmitRelationNames(g *protogen.GeneratedFile, s *Schema, p Paths) {
	g.P("// RelationNames is what each entity is called to a relationship engine: its")
	g.P("// type, which is its table's name; the types it had before a rename, whose")
	g.P("// tuples an engine may still hold; and each edge its row holds, by the edge's")
	g.P("// field name. Hand it to `relation.New`.")
	g.P("var RelationNames = ", pkgRelation.Ident("NewNames"), "(")
	for _, e := range s.Sorted() {
		g.P("	", pkgRelation.Ident("Name"), "{")
		g.P("		Entity: ", strconv.Quote(string(e.FullName())), ",")
		g.P("		Type: ", p.EntPkg(e).Ident("Table"), ",")
		g.P("		Domain: ", e.GoName(), "Domain,")
		if len(e.Formerly) > 0 {
			g.P("		Formerly: []string{")
			for _, f := range e.Formerly {
				g.P("			", strconv.Quote(f.Table), ",")
			}
			g.P("		},")
		}
		var edges []graph.Edge
		for prop := range e.Props() {
			if edge, ok := prop.(graph.Edge); ok && !edge.IsList() && edge.Inverse() == nil {
				edges = append(edges, edge)
			}
		}
		if len(edges) > 0 {
			g.P("		Edges: []", pkgRelation.Ident("Edge"), "{")
			for _, edge := range edges {
				g.P("			{Field: ", strconv.Quote(edge.Name()), ", Entity: ", strconv.Quote(string(edge.Target().FullName())), "},")
			}
			g.P("		},")
		}
		g.P("	},")
	}
	g.P(")")
	g.P("")
}
