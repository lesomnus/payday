package pdgen

import (
	"google.golang.org/protobuf/compiler/protogen"
)

// emitSearchRows writes `SearchRows`, the rows of each entity that declares a
// search as they are now, for what keeps an engine's index (payday#379):
// `search.Rows`, beside the queue it reads the lines of, and only in an app
// that keeps one.
//
// # Through bare, with no wall
//
// The rows are read off the ent client the way the bare servers read them --
// a query and `Proto` -- with no scope: the loop that reads them has no caller,
// a line is about a row of any tenant, and narrowing the read to somebody
// would leave stale exactly the documents of the rows they could not see. Not
// through the served stack either, whose layers decide what a caller is
// answered: a document is never shown, and every candidate an engine answers
// is read back through the caller's own reads, which is where those layers
// have their say. The document is `Search<E>Doc` of the row as stored, so it
// holds every field the entity declares it is found by, a `personal` one
// included; no search may declare a `secret` one.
//
// # Erased
//
// A row erased softly is answered with when it was, and no document: no List
// or Get answers it, so neither may the index. A row erased hard is not
// answered at all, which is what an identifier with no row is.
//
// # Every row
//
// `All` is every row of a type, of every tenant and of none, a page at a time
// in the order of their keys -- what a reindex fills a new index from -- and
// `Count` how many of them are not erased, which a status shows beside the
// documents an index holds.
//
// # A tenant's rows
//
// Read by the tenant's own wall predicate, the one [EmitWall] writes for the
// entity, so "the rows of a tenant" here is what a reader inside it is
// narrowed to -- the meters read a tenant's rows so too -- a page at a time in
// the order of their keys. An entity in no tenant (`global`) has none.
func emitSearchRows(g *protogen.GeneratedFile, s *Schema, p Paths, root protogen.GoImportPath) {
	vs := searched(s)
	ctx, id := pkgCtx.Ident("Context"), pkgPdid.Ident("Id")
	db := "*" + g.QualifiedGoIdent(p.Ent.Ident("Client"))
	row := pkgSearch.Ident("Row")

	g.P("// SearchRows is the rows of each entity that declares a search as they are")
	g.P("// now, read on `db` with no wall, for what keeps an engine's index: the")
	g.P("// document of each made by Search<E>Doc of the row as stored, a `personal`")
	g.P("// field included. See `search.Rows` and `search.Indexer`.")
	g.P("func SearchRows(db ", db, ") ", pkgSearch.Ident("Rows"), " { return searchRows{db: db} }")
	g.P("")
	g.P("type searchRows struct{ db ", db, " }")
	g.P("")
	g.P("func (searchRows) Types() []string { return SearchNames.Types() }")
	g.P("")

	g.P("func (r searchRows) Read(ctx ", ctx, ", typ string, ids []", id, ") ([]", row, ", error) {")
	g.P("	s, err := ", p.Bare.Ident("NewServer"), "(r.db)")
	g.P("	if err != nil {")
	g.P("		return nil, err")
	g.P("	}")
	g.P("	keys := make([]", pkgUuid.Ident("UUID"), ", len(ids))")
	g.P("	for i, v := range ids {")
	g.P("		keys[i] = v.Uuid()")
	g.P("	}")
	g.P("")
	g.P("	switch typ {")
	for _, v := range vs {
		ep := p.EntPkg(v)
		g.P("	case ", searchVar(v), ".Type:")
		g.P("		vs, err := r.db.", v.GoName(), ".Query().Where(", ep.Ident("IdIn"), "(keys...)).All(ctx)")
		g.P("		if err != nil {")
		g.P("			return nil, err")
		g.P("		}")
		g.P("		return search", v.GoName(), "Rows(ctx, s, vs)")
	}
	g.P("	}")
	g.P("")
	g.P("	return nil, ", pkgFmt.Ident("Errorf"), "(\"search: %q is no type a search finds\", typ)")
	g.P("}")
	g.P("")

	g.P("func (r searchRows) Tenant(ctx ", ctx, ", typ string, tenant ", id, ", after ", id, ", n int) ([]", row, ", error) {")
	g.P("	if n <= 0 {")
	g.P("		return nil, nil")
	g.P("	}")
	g.P("	s, err := ", p.Bare.Ident("NewServer"), "(r.db)")
	g.P("	if err != nil {")
	g.P("		return nil, err")
	g.P("	}")
	g.P("	vs := []", pkgUuid.Ident("UUID"), "{tenant.Uuid()}")
	g.P("")
	g.P("	switch typ {")
	for _, v := range vs {
		ep := p.EntPkg(v)
		g.P("	case ", searchVar(v), ".Type:")
		if v.IsGlobal {
			g.P("		// In no tenant.")
			g.P("		return nil, nil")
			continue
		}
		g.P("		q := r.db.", v.GoName(), ".Query().Where(", predicateOf(g, v, s, p), ")")
		g.P("		if !after.IsZero() {")
		g.P("			q.Where(", ep.Ident("IdGT"), "(after.Uuid()))")
		g.P("		}")
		g.P("		rows, err := q.Order(", p.Ent.Ident("Asc"), "(", ep.Ident("FieldId"), ")).Limit(n).All(ctx)")
		g.P("		if err != nil {")
		g.P("			return nil, err")
		g.P("		}")
		g.P("		return search", v.GoName(), "Rows(ctx, s, rows)")
	}
	g.P("	}")
	g.P("")
	g.P("	return nil, ", pkgFmt.Ident("Errorf"), "(\"search: %q is no type a search finds\", typ)")
	g.P("}")
	g.P("")

	g.P("func (r searchRows) All(ctx ", ctx, ", typ string, after ", id, ", n int) ([]", row, ", error) {")
	g.P("	if n <= 0 {")
	g.P("		return nil, nil")
	g.P("	}")
	g.P("	s, err := ", p.Bare.Ident("NewServer"), "(r.db)")
	g.P("	if err != nil {")
	g.P("		return nil, err")
	g.P("	}")
	g.P("")
	g.P("	switch typ {")
	for _, v := range vs {
		ep := p.EntPkg(v)
		g.P("	case ", searchVar(v), ".Type:")
		g.P("		q := r.db.", v.GoName(), ".Query()")
		g.P("		if !after.IsZero() {")
		g.P("			q.Where(", ep.Ident("IdGT"), "(after.Uuid()))")
		g.P("		}")
		g.P("		rows, err := q.Order(", p.Ent.Ident("Asc"), "(", ep.Ident("FieldId"), ")).Limit(n).All(ctx)")
		g.P("		if err != nil {")
		g.P("			return nil, err")
		g.P("		}")
		g.P("		return search", v.GoName(), "Rows(ctx, s, rows)")
	}
	g.P("	}")
	g.P("")
	g.P("	return nil, ", pkgFmt.Ident("Errorf"), "(\"search: %q is no type a search finds\", typ)")
	g.P("}")
	g.P("")

	g.P("func (r searchRows) Count(ctx ", ctx, ", typ string) (int, error) {")
	g.P("	switch typ {")
	for _, v := range vs {
		ep := p.EntPkg(v)
		g.P("	case ", searchVar(v), ".Type:")
		erased := ""
		for f := range v.Fields() {
			if f.IsErased() {
				erased = f.Name()
			}
		}
		if erased == "" {
			g.P("		return r.db.", v.GoName(), ".Query().Count(ctx)")
			continue
		}
		g.P("		return r.db.", v.GoName(), ".Query().Where(", ep.Ident(pascal(erased)+"IsNil"), "()).Count(ctx)")
	}
	g.P("	}")
	g.P("")
	g.P("	return 0, ", pkgFmt.Ident("Errorf"), "(\"search: %q is no type a search finds\", typ)")
	g.P("}")
	g.P("")

	for _, v := range vs {
		e := v.GoName()
		erased := ""
		for f := range v.Fields() {
			if f.IsErased() {
				erased = f.Name()
			}
		}

		g.P("// search", e, "Rows is each of `vs` as SearchRows answers it.")
		g.P("func search", e, "Rows(ctx ", ctx, ", s ", p.Bare.Ident("Server"), ", vs []*", p.Ent.Ident(e), ") ([]", row, ", error) {")
		g.P("	out := make([]", row, ", 0, len(vs))")
		g.P("	for _, v := range vs {")
		g.P("		m := v.Proto()")
		if erased != "" {
			g.P("		if m.", v.has("", erased), "() {")
			g.P("			r := ", row, "{Doc: ", pkgSearch.Ident("Doc"), "{Type: ", searchVar(v), ".Type, ID: ", id, "(v.Id)}, Erased: m.", v.get("", erased), "().AsTime()}")
			if v.HasVersionField() {
				version := v.GetVersionField().Name()
				g.P("			if m.", v.has("", version), "() {")
				g.P("				r.Doc.Version = m.", v.get("", version), "().AsTime()")
				g.P("			}")
			}
			g.P("			out = append(out, r)")
			g.P("			continue")
			g.P("		}")
		}
		g.P("		d, err := Search", e, "Doc(ctx, s, m)")
		g.P("		if err != nil {")
		g.P("			return nil, err")
		g.P("		}")
		g.P("		out = append(out, ", row, "{Doc: d})")
		g.P("	}")
		g.P("")
		g.P("	return out, nil")
		g.P("}")
		g.P("")
	}
}
