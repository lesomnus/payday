package pdgen

import (
	"google.golang.org/protobuf/compiler/protogen"
)

// EmitCost writes how many calls a request of this app counts as: one, but an
// AddMany is one for each of its items, and a search one for each type it
// searches.
//
// An AddMany of a thousand rows is a thousand Adds' worth of work sent as one
// call, and the limit counted it as one -- a thousand calls' worth for the
// price of one. Which RPCs write many rows is the schema's to say, so the
// answer is generated: an RPC an entity asks for is weighed without anybody
// listing it.
//
// A search is a read of each type it searches on the caller's behalf -- the
// List, or the read back, the caller would otherwise have called -- so it is
// one for each, and which types there are is the schema's too. Not what it
// may read in rows: up to `resource.DefaultRowsPerCall` with no engine, which
// is fifty pages of a List. The unit is calls the caller could have made,
// and a cost is all charged at once: one above a deployment's burst is a
// call refused for ever, told to ask for less -- which a caller searching
// every type can, by naming fewer, and one that the search's rows were
// charged for could not. What bounds the rows a search reads is the search's
// own limits, not this.
func EmitCost(g *protogen.GeneratedFile, s *Schema, root protogen.GoImportPath) {
	g.P("// Cost is how many calls a request counts as: an AddMany is one for each of")
	g.P("// its items -- the Add each stands for -- and every other call is one.")
	if len(searched(s)) > 0 {
		g.P("// A search is one for each type it searches -- the read of each a caller")
		g.P("// would otherwise have made -- and not for the rows it reads, which the")
		g.P("// search's own limits bound: a cost is charged at once, and one past a")
		g.P("// deployment's burst is refused for ever.")
	}
	g.P("//")
	g.P("// It is what the limit charges a call; the interceptor is handed it:")
	g.P("//")
	g.P("//	WithUnary(grpcx.LimitUnary(c.Server.Limiter(), gate.ByTenant(), pd.Cost))")
	g.P("//")
	g.P("// An app that weighs RPCs of its own writes a Cost that asks this one for")
	g.P("// the rest.")
	g.P("func Cost(method string, req any) int {")
	many := []*Entity{}
	for _, v := range s.Sorted() {
		if v.Rpcs().HasAddMany() {
			many = append(many, v)
		}
	}
	search := len(searched(s)) > 0
	if len(many) > 0 || search {
		g.P("	switch method {")
		for _, v := range many {
			name := v.GoName()
			g.P("	case ", root.Ident(name+"Service_AddMany_FullMethodName"), ":")
			g.P("		if v, ok := req.(*", root.Ident(name+"AddManyRequest"), "); ok {")
			g.P("			return max(len(v.GetItems()), 1)")
			g.P("		}")
		}
		if search {
			// Named types a search does not find are refused before it
			// reads, and one named twice is read once: no more than there
			// are.
			g.P("	case ", pkgPdpb.Ident("ResourceService_Search_FullMethodName"), ":")
			g.P("		if v, ok := req.(*", pkgPdpb.Ident("SearchRequest"), "); ok {")
			g.P("			n := len(SearchNames.Types())")
			g.P("			if len(v.GetTypes()) > 0 {")
			g.P("				n = min(len(v.GetTypes()), n)")
			g.P("			}")
			g.P("			return max(n, 1)")
			g.P("		}")
		}
		g.P("	}")
		g.P("")
	}
	g.P("	return 1")
	g.P("}")
	g.P("")
	g.P("var _ ", pkgGrpcx.Ident("Cost"), " = Cost")
	g.P("")
}
