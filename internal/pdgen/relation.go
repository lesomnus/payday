package pdgen

import (
	"strconv"

	"github.com/lesomnus/payday/pdpb"
	"github.com/protobuf-orm/protobuf-orm/graph"
	"google.golang.org/protobuf/compiler/protogen"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const (
	pkgRelation = protogen.GoImportPath("github.com/lesomnus/payday/relation")
	pkgSync     = protogen.GoImportPath("sync")
)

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
	g.P("// field name. NewRelations hands it to `relation.New`.")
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

// relatable is whether `relation.Options.Entities` may select `v`: what
// [EmitAdmission] offers -- the app's entities, its tenant and its holder --
// and of those the ones named by a payday identifier, which is what an item
// carries.
//
// Not payday's recording entities. Their rows are consequences of other
// writes, and an identifier of one is nothing an engine knows: a pattern such
// as `*.*` that reached the trail would empty it for everybody, saying
// nothing. They stay in [EmitRelationNames]'s table all the same, so an
// identifier of one can be read back into a type.
//
// The key is asked of here rather than refused when the Guard is made: an
// entity whose key is no identifier has nothing to put in an item, and the
// pattern that names it alone matches nothing and is refused there.
func relatable(v *Entity) bool {
	switch v.Own {
	case pdpb.Own_OWN_UNSPECIFIED, pdpb.Own_OWN_TENANT, pdpb.Own_OWN_HOLDER:
		return byKey(v)
	}
	return false
}

// EmitNewRelations writes `NewRelations`, which is to `relation.New` what
// `Admission` is to `admission.New`: the one call an app makes, with what only
// generated code knows passed for it -- the name table, the secrets a Checker
// is not handed, and which entities may be selected.
func EmitNewRelations(g *protogen.GeneratedFile, s *Schema) {
	g.P("// NewRelations makes the Guard the walled sink asks about the rows its")
	g.P("// reads answer with; install it with [Sink.WithRelations].")
	g.P("//")
	g.P("// `o.Entities` selects from this app's entities, its tenant and its")
	g.P("// holder. payday's recording entities -- the trail, the outbox, the past")
	g.P("// -- are not among them: a row of one is a consequence of other writes and")
	g.P("// its identifier is nothing an engine knows, so `*.*` passes over them and")
	g.P("// a pattern naming only them is refused.")
	g.P("//")
	g.P("// A List that names none of its rows is narrowed by what the checker, as a")
	g.P("// relation.Lister, says the caller may read, and refused without one --")
	g.P("// the app's own code that lists the holder or the tenant openly, an")
	g.P("// account's memberships say, included. Rows are named to the engine by")
	g.P("// their payday identifiers (Minter); a row without one is not shown.")
	g.P("func NewRelations(checker ", pkgRelation.Ident("Checker"), ", o ", pkgRelation.Ident("Options"), ") (*", pkgRelation.Ident("Guard"), ", error) {")
	g.P("	return ", pkgRelation.Ident("New"), "(checker, o, RelationNames, []string{")
	for _, e := range s.Sorted() {
		if relatable(e) {
			g.P("		", strconv.Quote(string(e.FullName())), ",")
		}
	}
	g.P("	}, resourceSecrets)")
	g.P("}")
	g.P("")
}

// ownsRefs is whether a Sink method of `v` names rows of `v` by reference: a
// Get, a Patch, an Apply, an Erase, or a List one of whose filters is its
// `ref` -- each of which decides those rows by key before any query
// ([emitOwn]).
func ownsRefs(v *Entity) bool {
	r := v.Rpcs()
	return r.HasGet() || r.HasPatch() || r.HasApply() || r.HasErase() || listsByRef(v)
}

// listsByRef is whether a List of `v` can name its rows: one of its filters
// is a `ref`.
func listsByRef(v *Entity) bool {
	if v.List == nil {
		return false
	}
	for _, by := range v.List.By {
		if by.Ref {
			return true
		}
	}
	return false
}

// nameable is whether a reference to `t` can name it by anything but its
// key: a unique field other than the key, or a unique index -- what a
// reference's alias or slug is made of.
func nameable(t graph.Entity) bool {
	key := ""
	if k := t.Key(); k != nil {
		key = k.Name()
	}
	for p := range t.Props() {
		if p.IsUnique() && p.Name() != key {
			return true
		}
	}
	for idx := range t.Indexes() {
		if idx.IsUnique() {
			return true
		}
	}
	return false
}

// refTargets is every entity a reference to `t` can name a row of along the
// way: the targets of the edges a unique index of `t` spans -- a slug's
// tenant -- and theirs.
func refTargets(t graph.Entity, into map[string]graph.Entity) {
	for idx := range t.Indexes() {
		if !idx.IsUnique() {
			continue
		}
		for p := range idx.Props() {
			ed, ok := p.(graph.Edge)
			if !ok {
				continue
			}
			name := string(ed.Target().FullName())
			if _, seen := into[name]; seen {
				continue
			}
			into[name] = ed.Target()
			refTargets(ed.Target(), into)
		}
	}
}

// carriesNames says, of each Sink method of `v` by verb, whether its request
// can name by anything but its key a row of an entity a Guard may select --
// in its own reference's slug, a filter, or an edge a Patch moves -- other
// than the request's own row. Those names are resolved before SQL matches
// them, for every entity whether or not it can be selected itself: a filter
// of an unselectable entity's List over an edge to a selected one would
// otherwise match a refused row's name.
func carriesNames(s *Schema, v *Entity) map[string]bool {
	picks := picked(s)
	resolvable := func(ts map[string]graph.Entity) bool {
		for name, t := range ts {
			if e, ok := s.of(protoreflect.FullName(name)); ok && relatable(e) && picks[name] && nameable(t) {
				return true
			}
		}
		return false
	}
	withEdge := func(into map[string]graph.Entity, t graph.Entity) {
		into[string(t.FullName())] = t
		refTargets(t, into)
	}

	own := map[string]graph.Entity{}
	refTargets(v.Entity, own)
	out := map[string]bool{}
	r := v.Rpcs()
	out["Get"] = r.HasGet() && resolvable(own)
	out["Erase"] = r.HasErase() && resolvable(own)
	out["Apply"] = r.HasApply() && resolvable(own)
	if r.HasPatch() {
		ts := map[string]graph.Entity{}
		refTargets(v.Entity, ts)
		// The edges a Patch request carries: a row's single edges that may
		// be written after it is made. An immutable one is not in it.
		for ed := range v.Edges() {
			if !ed.IsList() && !ed.IsImmutable() {
				withEdge(ts, ed.Target())
			}
		}
		out["Patch"] = resolvable(ts)
	}
	if v.List != nil {
		ts := map[string]graph.Entity{}
		for _, by := range v.List.By {
			switch {
			case by.Ref:
				refTargets(v.Entity, ts)
			case by.Edge != "":
				if t, ok := s.of(protoreflect.FullName(by.Target)); ok {
					withEdge(ts, t.Entity)
				}
			}
		}
		out["List"] = resolvable(ts)
	}
	return out
}

// decideFirst writes the first thing a Get, a Patch, an Apply and an Erase of
// an entity a Guard may ask about do with one installed: open the call's
// decision, resolve every row the request names by anything but its key
// ([emitNamed]) -- its own row too, rewritten to the key so that the server
// behind does not resolve the name again -- and ask about its own key before
// any query the request shapes ([emitOwn]). What is refused is then behind
// the wall for the call, and the call runs as it always does.
//
// `req` is the variable the request is in, and `ref` how its own reference is
// read and written: "Ref" for a request that holds one, "" for an Erase,
// whose request is the reference.
func decideFirst(g *protogen.GeneratedFile, v *Entity, verb, ref string, root protogen.GoImportPath) {
	e := v.GoName()
	by := root.Ident(e + "Service_" + verb + "_FullMethodName")
	if !relatable(v) {
		// Its own rows are not the relations' to decide; the names its
		// request carries of rows that are, are.
		if !v.carries[verb] {
			return
		}
		g.P("	if s.relations != nil {")
		g.P("		ctx = pdDecide(ctx)")
		g.P("		named, err := pdNamed(ctx, s.store, s.relations, ", by, ", \"\", req)")
		g.P("		if err != nil {")
		g.P("			return nil, err")
		g.P("		}")
		g.P("		req = named")
		g.P("	}")
		g.P("")
		return
	}
	g.P("	if s.relations != nil {")
	g.P("		ctx = pdDecide(ctx)")
	top := "ref"
	if ref == "" {
		top = ""
	}
	g.P("		named, err := pdNamed(ctx, s.store, s.relations, ", by, ", ", strconv.Quote(top), ", req)")
	g.P("		if err != nil {")
	g.P("			return nil, err")
	g.P("		}")
	if ref == "" {
		g.P("		refs, err := s.own(ctx, ", by, ", named)")
		g.P("		if err != nil {")
		g.P("			return nil, err")
		g.P("		}")
		g.P("		req = refs[0]")
	} else {
		g.P("		refs, err := s.own(ctx, ", by, ", named.Get", ref, "())")
		g.P("		if err != nil {")
		g.P("			return nil, err")
		g.P("		}")
		g.P("		named.Set", ref, "(refs[0])")
		g.P("		req = named")
	}
	g.P("	}")
	g.P("")
}

// carriedAfter writes what a Get and a List do with what they read, with a
// Guard: ask about the rows a select carried, which no part of the request
// could narrow (`relation.Guard.Carried`). The rows themselves were decided
// before the read.
func carriedAfter(g *protogen.GeneratedFile, in, by string, rows string) {
	g.P(in, "if s.relations != nil {")
	g.P(in, "	if err := s.relations.Carried(ctx, ", by, ", ", rows, "); err != nil {")
	g.P(in, "		return nil, err")
	g.P(in, "	}")
	g.P(in, "}")
}

// emitOwn writes `own`, how a Sink method decides the rows of its own
// entity a request names.
//
// A key is asked about whether or not a row has it, and before anything is
// read: so neither what the call answers nor how long it takes -- not even
// while the engine cannot answer -- tells a refused row from one that is not
// there. A key that is no identifier of the entity's cannot be named to the
// engine, and is kept out without asking (pdExclude).
//
// A name is resolved once, here, through the wall and the call's decision
// (pdKeyOf<Entity>), and costs one Check whether or not it named a row: a
// name nobody has is asked about as the entity's `pdid.None`, and the
// answer is not used. What reaches the server behind is always a key -- the
// row's when the name named one the caller may read, `pdid.None`'s otherwise
// -- so it never resolves the name again (`bare` resolves a slug a second
// time, unscoped, on its way to a write) and cannot land on a row the name
// was moved to in between. A name that named a refused row, a walled row or
// none is the same `pdid.None` to it, and answered alike; pdAnswered gives
// that answer the words the server behind has for a name it did not find.
func emitOwn(g *protogen.GeneratedFile, v *Entity, root protogen.GoImportPath) {
	e := v.GoName()
	name := strconv.Quote(string(v.FullName()))
	ref := root.Ident(e + "Ref")
	g.P("// own answers `refs` with each one that names its row by anything but its")
	g.P("// key rewritten to a key, and keeps out of this call every row they name")
	g.P("// that the relations refuse this caller a read of; see [pdDecide]. Every")
	g.P("// key and every name is asked about in one Check, whether or not a row")
	g.P("// has it.")
	g.P("func (s sink", e, ") own(ctx ", pkgCtx.Ident("Context"), ", by string, refs ...*", ref, ") ([]*", ref, ", error) {")
	g.P("	if !s.relations.Decides(ctx, by, ", name, ") {")
	g.P("		return refs, nil")
	g.P("	}")
	g.P("")
	g.P("	d := pdDecisionOf(ctx)")
	g.P("	none := ", pkgPdid.Ident("None"), "(", e, "Domain).Bytes()")
	g.P("	out := make([]*", ref, ", len(refs))")
	g.P("	keys := [][]byte{}")
	g.P("	named := []int{}")
	g.P("	for i, v := range refs {")
	g.P("		out[i] = v")
	g.P("		if k := v.GetId(); len(k) > 0 {")
	g.P("			keys = append(keys, k)")
	g.P("			continue")
	g.P("		}")
	g.P("		k, ok, err := d.resolve(", strconv.Quote(string(v.FullName())+"Ref"), ", v, func() ([]byte, bool, error) { return pdKeyOf", e, "(ctx, s.store, v) })")
	g.P("		if err != nil {")
	g.P("			return nil, err")
	g.P("		}")
	g.P("		if _, named := s.relations.Identifies(", name, ", k); !ok || !named {")
	g.P("			// Nothing, or a row the engine cannot be told of: either way a")
	g.P("			// name of no row it can answer for, asked about as one.")
	g.P("			k = none")
	g.P("		}")
	g.P("		out[i] = ", root.Ident(e+"Ref_builder"), "{Id: k}.Build()")
	g.P("		keys = append(keys, k)")
	g.P("		named = append(named, i)")
	g.P("	}")
	g.P("")
	g.P("	refused, err := pdExclude(ctx, s.relations, by, ", name, ", keys)")
	g.P("	if err != nil {")
	g.P("		return nil, err")
	g.P("	}")
	g.P("	for _, i := range named {")
	g.P("		if k := out[i].GetId(); refused[string(k)] || string(k) == string(none) {")
	g.P("			out[i] = ", root.Ident(e+"Ref_builder"), "{Id: none}.Build()")
	g.P("			d.unnamed(", name, ")")
	g.P("		}")
	g.P("	}")
	g.P("")
	g.P("	return out, nil")
	g.P("}")
	g.P("")
}

// answeredThrough writes the call through to the server behind at a return
// site of a Patch or an Apply: with a Guard, its answer given the words the
// server behind has for a name it did not find (pdAnswered); without one,
// the call as it always was.
func answeredThrough(g *protogen.GeneratedFile, in string, v *Entity, verb string) {
	e := v.GoName()
	if !relatable(v) {
		g.P(in, "return s.", e, "ServiceServer.", verb, "(ctx, req)")
		return
	}
	g.P(in, "if s.relations != nil {")
	g.P(in, "	out, err := s.", e, "ServiceServer.", verb, "(ctx, req)")
	g.P(in, "	return out, pdAnswered(ctx, ", strconv.Quote(string(v.FullName())), ", \"", e, " not found\", err)")
	g.P(in, "}")
	g.P(in, "return s.", e, "ServiceServer.", verb, "(ctx, req)")
}

// emitNamingWrites writes the Patch, Apply and Erase of an entity the Sink
// writes none of for any other reason, when the request can name a row the
// relations decide ([carriesNames]): the names resolved, and the call
// through. An entity whose requests cannot carry such a name gets none.
func emitNamingWrites(g *protogen.GeneratedFile, v *Entity, root protogen.GoImportPath) {
	if names(v) || forgets(v) {
		return
	}
	e := v.GoName()
	for _, verb := range []string{"Patch", "Apply", "Erase"} {
		if !v.carries[verb] {
			continue
		}
		req, res := root.Ident(e+verb+"Request"), root.Ident(e)
		if verb == "Erase" {
			req, res = root.Ident(e+"Ref"), root.Ident(e+"EraseResponse")
		}
		g.P("// ", verb, " resolves the names its request carries of rows the relations")
		g.P("// decide before the server behind matches them; see [pdNamed].")
		g.P("func (s sink", e, ") ", verb, "(ctx ", pkgCtx.Ident("Context"), ", req *", req, ") (*", res, ", error) {")
		decideFirst(g, v, verb, "", root)
		g.P("	return s.", e, "ServiceServer.", verb, "(ctx, req)")
		g.P("}")
		g.P("")
	}
}

// nameList writes what a List of an entity a Guard cannot select does first
// with one installed, when a filter of it can name a row of one it can: those
// names resolved, before its query is built ([emitNamed]).
func nameList(g *protogen.GeneratedFile, v *Entity, root protogen.GoImportPath) {
	e := v.GoName()
	g.P("	// The names its filters carry of rows the relations decide, resolved")
	g.P("	// before the query matches them; see [pdNamed].")
	g.P("	if s.relations != nil {")
	g.P("		ctx = pdDecide(ctx)")
	g.P("		fs := req.GetFilters()")
	g.P("		out := make([]*", root.Ident(e+"Filter"), ", len(fs))")
	g.P("		for i, f := range fs {")
	g.P("			named, err := pdNamed(ctx, s.store, s.relations, ", root.Ident(e+"Service_List_FullMethodName"), ", \"\", f)")
	g.P("			if err != nil {")
	g.P("				return nil, err")
	g.P("			}")
	g.P("			out[i] = named")
	g.P("		}")
	g.P("		req = ", pkgProto.Ident("CloneOf"), "(req)")
	g.P("		req.SetFilters(out)")
	g.P("	}")
	g.P("")
}

// emitDecideList writes how a List of an entity a Guard may ask about decides
// which of its rows it may match, before its one query is built.
//
// A List whose every filter names its row by `ref` is bounded: those keys are
// asked about at once, as a Get's is ([emitOwn]). Any other -- no filters, or
// a filter that names no row of its own -- is open, and is narrowed by what
// the adapter's `relation.Lister` says the caller may read, asked once for the
// call; with no Lister it is refused, the same way for everyone. Either way
// the decision is a predicate on the query, so a filter, an order, a cursor
// or a page is evaluated only among rows the relations allow, as it is among
// rows the wall allows: a row refused is never matched, and nothing about it
// shows in the answer -- not in a page's length, its `next`, or how long it
// took.
func emitDecideList(g *protogen.GeneratedFile, v *Entity, root protogen.GoImportPath) {
	e := v.GoName()
	l := v.List
	by := root.Ident(e + "Service_List_FullMethodName")
	g.P("// decideList opens the call's decision and makes it, before the List's")
	g.P("// query is built: the keys every filter names by `ref` asked about, or,")
	g.P("// for a List that does not name its rows, what the Lister says the caller")
	g.P("// may read. See [pdDecide].")
	g.P("//")
	g.P("// Before the request is validated, so a malformed one -- a bad `after`, an")
	g.P("// order there is not -- may be answered Unimplemented, ResourceExhausted or")
	g.P("// Unavailable by the relations where it was InvalidArgument. Which says")
	g.P("// nothing about any row: the decision depends on the caller and the keys")
	g.P("// it named, never on what the rows hold.")
	g.P("func (s sink", e, ") decideList(ctx ", pkgCtx.Ident("Context"), ", req *", root.Ident(e+"ListRequest"), ") (", pkgCtx.Ident("Context"), ", *", root.Ident(e+"ListRequest"), ", error) {")
	g.P("	ctx = pdDecide(ctx)")
	if len(l.By) == 0 {
		g.P("	return ctx, req, pdLimit(ctx, s.relations, ", by, ", ", strconv.Quote(string(v.FullName())), ")")
		g.P("}")
		g.P("")
		return
	}
	g.P("	fs := req.GetFilters()")
	g.P("	if len(fs) > ", e, "FilterLimit {")
	g.P("		// Refused by the List, before anything is read.")
	g.P("		return ctx, req, nil")
	g.P("	}")
	g.P("")
	g.P("	open := len(fs) == 0")
	g.P("	out := make([]*", root.Ident(e+"Filter"), ", len(fs))")
	if listsByRef(v) {
		g.P("	refs := []*", root.Ident(e+"Ref"), "{}")
	}
	g.P("	for i, f := range fs {")
	g.P("		named, err := pdNamed(ctx, s.store, s.relations, ", by, ", \"ref\", f)")
	g.P("		if err != nil {")
	g.P("			return ctx, req, err")
	g.P("		}")
	g.P("		out[i] = named")
	if listsByRef(v) {
		g.P("		if named.HasRef() {")
		g.P("			refs = append(refs, named.GetRef())")
		g.P("		} else {")
		g.P("			open = true")
		g.P("		}")
	} else {
		g.P("		open = true")
	}
	g.P("	}")
	if listsByRef(v) {
		g.P("	refs, err := s.own(ctx, ", by, ", refs...)")
		g.P("	if err != nil {")
		g.P("		return ctx, req, err")
		g.P("	}")
		g.P("	for _, f := range out {")
		g.P("		if f.HasRef() {")
		g.P("			f.SetRef(refs[0])")
		g.P("			refs = refs[1:]")
		g.P("		}")
		g.P("	}")
	}
	g.P("")
	g.P("	req = ", pkgProto.Ident("CloneOf"), "(req)")
	g.P("	req.SetFilters(out)")
	g.P("	if open {")
	g.P("		if err := pdLimit(ctx, s.relations, ", by, ", ", strconv.Quote(string(v.FullName())), "); err != nil {")
	g.P("			return ctx, req, err")
	g.P("		}")
	g.P("	}")
	g.P("")
	g.P("	return ctx, req, nil")
	g.P("}")
	g.P("")
}

// emitDecision writes the call's decision -- which rows of each entity the
// relations let this call match -- and the scope that makes it a predicate.
//
// One decision per Sink call, opened on entry, so that a call never inherits
// another's: per entity, the keys it must not match, and, for an open List,
// the only keys it may. The scope ([Sink.WithRelations] meets the wall with
// it) answers `id NOT IN (...)` and `id IN (...)` from it, and always
// `id <> pdid.None`: a name of no row is sent on as that key, and a row
// that holds it -- written around the servers -- must not be the row such
// names land on, whatever the engine answers about it. What is refused is so
// kept out of every query the call
// makes by the same predicate the wall is, and the server behind answers it
// as it answers a row behind the wall -- the wall answering, not a copy of
// its answers.
//
// Written for every entity, as [EmitGrouped] is, so that one added to the
// schema arrives with an answer; for one a Guard can never ask about, that
// answer is nothing.
func emitDecision(g *protogen.GeneratedFile, s *Schema, p Paths) {
	pred := protogen.GoImportPath(string(p.Ent) + "/predicate")
	id := pkgPdid.Ident("Id")
	g.P("// pdDecision is what the relations decided a Sink call may match, before it")
	g.P("// matched anything: per entity, the keys it must not and, when it is set,")
	g.P("// the only keys it may. See [relationsScope].")
	g.P("type pdDecision struct {")
	g.P("	mu     ", pkgSync.Ident("Mutex"))
	g.P("	out    map[string][]", id)
	g.P("	only   map[string][]", id)
	g.P("	names  map[string]pdResolved")
	g.P("	none   map[string]bool")
	g.P("}")
	g.P("")
	g.P("// pdResolved is what a name in a request resolved to in this call, so that")
	g.P("// one named twice is read and asked about once.")
	g.P("type pdResolved struct {")
	g.P("	key []byte")
	g.P("	ok  bool")
	g.P("}")
	g.P("")
	g.P("type pdDecisionKey struct{}")
	g.P("")
	g.P("// pdDecide opens a decision for a Sink call. A new one every call: a call")
	g.P("// that is made inside another decides its own rows, and is not narrowed by")
	g.P("// what the other decided about its.")
	g.P("func pdDecide(ctx ", pkgCtx.Ident("Context"), ") ", pkgCtx.Ident("Context"), " {")
	g.P("	return ", pkgCtx.Ident("WithValue"), "(ctx, pdDecisionKey{}, &pdDecision{out: map[string][]", id, "{}, only: map[string][]", id, "{}, names: map[string]pdResolved{}, none: map[string]bool{}})")
	g.P("}")
	g.P("")
	g.P("// pdDecisionOf is the call's decision, and nil outside a call that has one.")
	g.P("func pdDecisionOf(ctx ", pkgCtx.Ident("Context"), ") *pdDecision {")
	g.P("	d, _ := ctx.Value(pdDecisionKey{}).(*pdDecision)")
	g.P("	return d")
	g.P("}")
	g.P("")
	g.P("// of is what the call decided of `entity`: the keys it must not match, the")
	g.P("// only keys it may, and whether there are only those.")
	g.P("func (d *pdDecision) of(entity string) (out, only []", id, ", limited bool) {")
	g.P("	if d == nil {")
	g.P("		return nil, nil, false")
	g.P("	}")
	g.P("	d.mu.Lock()")
	g.P("	defer d.mu.Unlock()")
	g.P("	only, limited = d.only[entity]")
	g.P("	return d.out[entity], only, limited")
	g.P("}")
	g.P("")
	g.P("// resolve is what `ref`, of the reference type `name`, resolved to in this")
	g.P("// call, resolving it with `f` the first time.")
	g.P("func (d *pdDecision) resolve(name string, ref ", pkgProto.Ident("Message"), ", f func() ([]byte, bool, error)) ([]byte, bool, error) {")
	g.P("	b, err := ", pkgProto.Ident("MarshalOptions"), "{Deterministic: true}.Marshal(ref)")
	g.P("	if err != nil {")
	g.P("		return f()")
	g.P("	}")
	g.P("	k := name + \"\\x00\" + string(b)")
	g.P("	d.mu.Lock()")
	g.P("	v, ok := d.names[k]")
	g.P("	d.mu.Unlock()")
	g.P("	if ok {")
	g.P("		return v.key, v.ok, nil")
	g.P("	}")
	g.P("	key, found, err := f()")
	g.P("	if err != nil {")
	g.P("		return nil, false, err")
	g.P("	}")
	g.P("	d.mu.Lock()")
	g.P("	d.names[k] = pdResolved{key, found}")
	g.P("	d.mu.Unlock()")
	g.P("	return key, found, nil")
	g.P("}")
	g.P("")
	g.P("// unnamed marks that the call sent a name of `entity` on as its pdid.None.")
	g.P("func (d *pdDecision) unnamed(entity string) {")
	g.P("	d.mu.Lock()")
	g.P("	defer d.mu.Unlock()")
	g.P("	d.none[entity] = true")
	g.P("}")
	g.P("")
	g.P("// pdAnswered is `err` with the words the server behind has for a name it")
	g.P("// did not find -- `text` -- when the call sent a name of `entity` on as its")
	g.P("// pdid.None and the server behind answered NotFound. It finds a key it was")
	g.P("// given missing at another point than a name, and says so in other words;")
	g.P("// a name that named a refused row, a walled one or none is then answered as")
	g.P("// a name nobody has always was, and the three alike.")
	g.P("func pdAnswered(ctx ", pkgCtx.Ident("Context"), ", entity string, text string, err error) error {")
	g.P("	d := pdDecisionOf(ctx)")
	g.P("	if d == nil || ", pkgStatus.Ident("Code"), "(err) != ", pkgCodes.Ident("NotFound"), " {")
	g.P("		return err")
	g.P("	}")
	g.P("	d.mu.Lock()")
	g.P("	none := d.none[entity]")
	g.P("	d.mu.Unlock()")
	g.P("	if !none {")
	g.P("		return err")
	g.P("	}")
	g.P("	return ", pkgStatus.Ident("Error"), "(", pkgCodes.Ident("NotFound"), ", text)")
	g.P("}")
	g.P("")
	g.P("// pdExclude asks about the rows of `entity` whose keys are `keys`, in one")
	g.P("// Check, whether or not they are there, and keeps those refused out of")
	g.P("// every query the call makes, answering which they were. A key that is no")
	g.P("// identifier of the entity's cannot be named to the engine and is kept out")
	g.P("// without asking: what cannot be asked about is not shown. The identifier")
	g.P("// of no row (pdid.None) is asked about, so that a name of no row costs what")
	g.P("// any name does, and its answer is not used: the relations scope keeps it")
	g.P("// out of every read whatever the engine says.")
	g.P("func pdExclude(ctx ", pkgCtx.Ident("Context"), ", g *", pkgRelation.Ident("Guard"), ", by string, entity string, keys [][]byte) (map[string]bool, error) {")
	g.P("	refused := map[string]bool{}")
	g.P("	if !g.Decides(ctx, by, entity) {")
	g.P("		return refused, nil")
	g.P("	}")
	g.P("	items := make([]", pkgRelation.Ident("Item"), ", 0, len(keys))")
	g.P("	for _, k := range keys {")
	g.P("		if v, ok := g.Identifies(entity, k); ok {")
	g.P("			items = append(items, ", pkgRelation.Ident("Item"), "{Action: ", pkgRelation.Ident("Read"), ", Entity: entity, Object: v})")
	g.P("		} else {")
	g.P("			refused[string(k)] = true")
	g.P("		}")
	g.P("	}")
	g.P("	if len(items) > 0 {")
	g.P("		allowed, err := g.Check(ctx, by, items)")
	g.P("		if err != nil {")
	g.P("			return nil, err")
	g.P("		}")
	g.P("		for i, v := range items {")
	g.P("			if !allowed[i] && v.Object != ", pkgPdid.Ident("None"), "(v.Object.Domain()) {")
	g.P("				refused[string(v.Object[:])] = true")
	g.P("			}")
	g.P("		}")
	g.P("	}")
	g.P("")
	g.P("	d := pdDecisionOf(ctx)")
	g.P("	d.mu.Lock()")
	g.P("	defer d.mu.Unlock()")
	g.P("	for k := range refused {")
	g.P("		if len(k) == 16 {")
	g.P("			d.out[entity] = append(d.out[entity], ", id, "([]byte(k)))")
	g.P("		}")
	g.P("	}")
	g.P("	return refused, nil")
	g.P("}")
	g.P("")
	g.P("// pdLimit narrows the call to the rows of `entity` the Lister says the")
	g.P("// caller may read, asking it once for the call; see relation.Guard.Readable.")
	g.P("func pdLimit(ctx ", pkgCtx.Ident("Context"), ", g *", pkgRelation.Ident("Guard"), ", by string, entity string) error {")
	g.P("	d := pdDecisionOf(ctx)")
	g.P("	if _, _, limited := d.of(entity); limited {")
	g.P("		return nil")
	g.P("	}")
	g.P("	ids, all, err := g.Readable(ctx, by, entity)")
	g.P("	if err != nil || all {")
	g.P("		return err")
	g.P("	}")
	g.P("	d.mu.Lock()")
	g.P("	defer d.mu.Unlock()")
	g.P("	d.only[entity] = append([]", id, "{}, ids...)")
	g.P("	return nil")
	g.P("}")
	g.P("")
	g.P("// relationsScope makes the call's decision a predicate: every row but those")
	g.P("// it must not match and, when it is narrowed to some, only those -- and")
	g.P("// never the identifier of no row (pdid.None), decided or not. See")
	g.P("// [Sink.WithRelations].")
	g.P("type relationsScope struct{}")
	g.P("")
	g.P("var _ ", p.Bare.Ident("Scope"), " = relationsScope{}")
	g.P("")
	for _, v := range s.Sorted() {
		g.P("func (relationsScope) ", v.GoName(), "Scope(ctx ", pkgCtx.Ident("Context"), ") (", pred.Ident(v.GoName()), ", error) {")
		if !relatable(v) {
			g.P("	return nil, nil")
			g.P("}")
			g.P("")
			continue
		}
		at := p.EntPkg(v)
		g.P("	out, only, limited := pdDecisionOf(ctx).of(", strconv.Quote(string(v.FullName())), ")")
		g.P("	// Never the identifier of no row, whatever was decided: it is what a")
		g.P("	// name of no row is sent on as, so a row that holds it -- written")
		g.P("	// around the servers, or before pdid.Mint refused it -- would be the")
		g.P("	// row every such name landed on.")
		g.P("	ps := []", pred.Ident(v.GoName()), "{", at.Ident("IdNEQ"), "(", pkgPdid.Ident("None"), "(", v.GoName(), "Domain).Uuid())}")
		g.P("	if len(out) > 0 {")
		g.P("		ks := make([]", pkgUuid2.Ident("UUID"), ", len(out))")
		g.P("		for i, v := range out {")
		g.P("			ks[i] = v.Uuid()")
		g.P("		}")
		g.P("		ps = append(ps, ", at.Ident("IdNotIn"), "(ks...))")
		g.P("	}")
		g.P("	if limited {")
		g.P("		// None is IN () -- FALSE -- and matches nothing.")
		g.P("		ks := make([]", pkgUuid2.Ident("UUID"), ", len(only))")
		g.P("		for i, v := range only {")
		g.P("			ks[i] = v.Uuid()")
		g.P("		}")
		g.P("		ps = append(ps, ", at.Ident("IdIn"), "(ks...))")
		g.P("	}")
		g.P("	switch len(ps) {")
		g.P("	case 1:")
		g.P("		return ps[0], nil")
		g.P("	default:")
		g.P("		return ", at.Ident("And"), "(ps...), nil")
		g.P("	}")
		g.P("}")
		g.P("")
	}
}

// picked is which entities `bare` writes a `<Entity>Pick` for, which is what
// [pdKeyOf] reads a reference by: the rule protoc-gen-orm-ent's `needsOf`
// follows, said again here because a name is resolved through it. An entity
// with a Get or an Erase, or whose key a write needs -- its own Patch or
// Apply, or an Add, a Patch or an Apply of another that points a single edge
// at it -- and every entity a unique index of one of those spans by an edge.
// Every reference by name a request can carry is to one of these: the server
// behind could not have read it otherwise.
func picked(s *Schema) map[string]bool {
	key := map[string]bool{}
	for _, e := range s.Sorted() {
		r := e.Rpcs()
		writes := r.HasPatch() || r.HasApply()
		if writes {
			key[string(e.FullName())] = true
		}
		if writes || r.HasAdd() {
			for ed := range e.Edges() {
				if !ed.IsList() {
					key[string(ed.Target().FullName())] = true
				}
			}
		}
	}
	pick := map[string]bool{}
	for _, e := range s.Sorted() {
		r := e.Rpcs()
		if key[string(e.FullName())] || r.HasGet() || r.HasErase() {
			pick[string(e.FullName())] = true
		}
	}
	for grew := true; grew; {
		grew = false
		for _, e := range s.Sorted() {
			if !pick[string(e.FullName())] {
				continue
			}
			for idx := range e.Indexes() {
				if !idx.IsUnique() {
					continue
				}
				for p := range idx.Props() {
					ed, ok := p.(graph.Edge)
					if !ok || pick[string(ed.Target().FullName())] {
						continue
					}
					pick[string(ed.Target().FullName())] = true
					grew = true
				}
			}
		}
	}
	return pick
}

// emitNamed writes how a name in a request is resolved: `pdKeyOf<Entity>`,
// the key a reference names, read through the wall and the call's decision;
// `pdNamers`, which resolves a reference to a row of another entity as the
// caller would read it; and `pdNamed`, which walks a request for them.
//
// Because a name is matched in SQL. A filter `{tenant: {alias: "acme"}}` is a
// condition on the tenant, evaluated whether or not the relations hide it, so
// a row the caller may see answered whether a hidden tenant was called
// "acme"; a slug's tenant, an edge a Patch moves, a self-edge a filter names
// are the same question. Each is resolved once, through the target's own
// narrowing, and asked about in one Check whether or not it named a row --
// one that named none is asked about as the target's `pdid.None` --
// and becomes a reference by key: the row's when the caller may read it, the
// `pdid.None` otherwise, which matches what a reference to nothing always has.
//
// A reference by key is left as it is: an edge is answered as its reference
// already. The one reference a request's own row is named by is left to
// [emitOwn] -- that one by position, the request's top-level `ref`, and not
// every reference of its type: a self-edge named by name is another row.
// A name named twice in one call is resolved once.
func emitNamed(g *protogen.GeneratedFile, s *Schema, p Paths, root protogen.GoImportPath) {
	r := func(name string) protogen.GoIdent { return pkgReflect.Ident(name) }
	picks := picked(s)
	resolvable := []*Entity{}
	for _, v := range s.Sorted() {
		if relatable(v) && picks[string(v.FullName())] {
			resolvable = append(resolvable, v)
		}
	}

	for _, v := range resolvable {
		e := v.GoName()
		g.P("// pdKeyOf", e, " is the key of the ", e, " `ref` names, read through the")
		g.P("// wall and the call's decision, and false when it names none.")
		g.P("func pdKeyOf", e, "(ctx ", pkgCtx.Ident("Context"), ", st ", p.Bare.Ident("Store"), ", ref *", root.Ident(e+"Ref"), ") ([]byte, bool, error) {")
		g.P("	p, err := ", p.Bare.Ident(e+"Pick"), "(ref)")
		g.P("	if err != nil {")
		g.P("		// Not a reference; the server behind says so in its own words.")
		g.P("		return nil, false, nil")
		g.P("	}")
		g.P("	if p, err = ", p.Bare.Ident(e+"Narrow"), "(ctx, st.Scope, p); err != nil {")
		g.P("		return nil, false, err")
		g.P("	}")
		g.P("	k, err := st.Db.", e, ".Query().Where(p).OnlyId(ctx)")
		g.P("	if err != nil {")
		g.P("		if ", p.Ent.Ident("IsNotFound"), "(err) {")
		g.P("			return nil, false, nil")
		g.P("		}")
		g.P("		return nil, false, err")
		g.P("	}")
		g.P("")
		g.P("	return k[:], true, nil")
		g.P("}")
		g.P("")
	}

	g.P("// pdNamers resolves a reference by name to a row of each entity a Guard")
	g.P("// may ask about, by the reference's full name, as the caller would read")
	g.P("// it: the row's key when the caller may read it, the entity's")
	g.P("// pdid.None otherwise -- asked about in one Check either way -- and")
	g.P("// false to leave the reference as it is.")
	g.P("var pdNamers = map[", r("FullName"), "]func(", pkgCtx.Ident("Context"), ", ", p.Bare.Ident("Store"), ", *", pkgRelation.Ident("Guard"), ", string, ", pkgProto.Ident("Message"), ") ([]byte, bool, error){")
	for _, v := range resolvable {
		e := v.GoName()
		name := strconv.Quote(string(v.FullName()))
		g.P("	", strconv.Quote(string(v.FullName())+"Ref"), ": func(ctx ", pkgCtx.Ident("Context"), ", st ", p.Bare.Ident("Store"), ", g *", pkgRelation.Ident("Guard"), ", by string, m ", pkgProto.Ident("Message"), ") ([]byte, bool, error) {")
		g.P("		if !g.Decides(ctx, by, ", name, ") {")
		g.P("			return nil, false, nil")
		g.P("		}")
		g.P("		none := ", pkgPdid.Ident("None"), "(", e, "Domain)")
		g.P("		k, ok, err := pdKeyOf", e, "(ctx, st, m.(*", root.Ident(e+"Ref"), "))")
		g.P("		if err != nil {")
		g.P("			return nil, false, err")
		g.P("		}")
		g.P("		id, named := g.Identifies(", name, ", k)")
		g.P("		if !ok || !named {")
		g.P("			id = none")
		g.P("		}")
		g.P("		allowed, err := g.Check(ctx, by, []", pkgRelation.Ident("Item"), "{{Action: ", pkgRelation.Ident("Read"), ", Entity: ", name, ", Object: id}})")
		g.P("		if err != nil {")
		g.P("			return nil, false, err")
		g.P("		}")
		g.P("		if id == none || !allowed[0] {")
		g.P("			return none.Bytes(), true, nil")
		g.P("		}")
		g.P("		return k, true, nil")
		g.P("	},")
	}
	g.P("}")
	g.P("")
	g.P("// pdNamed is `req`, copied, with every reference in it by name to a row of")
	g.P("// an entity `g` asks about resolved as this caller would read it; see")
	g.P("// pdNamers. The top-level field `top` is the reference the request's own")
	g.P("// row is named by, which its caller decides: it is walked into, and not")
	g.P("// resolved here.")
	g.P("func pdNamed[T ", pkgProto.Ident("Message"), "](ctx ", pkgCtx.Ident("Context"), ", st ", p.Bare.Ident("Store"), ", g *", pkgRelation.Ident("Guard"), ", by string, top ", r("Name"), ", req T) (T, error) {")
	g.P("	d := pdDecisionOf(ctx)")
	g.P("	out := ", pkgProto.Ident("CloneOf"), "(req)")
	g.P("	var walk func(m ", r("Message"), ", depth int) error")
	g.P("	walk = func(m ", r("Message"), ", depth int) error {")
	g.P("		var err error")
	g.P("		m.Range(func(fd ", r("FieldDescriptor"), ", _ ", r("Value"), ") bool {")
	g.P("			if fd.Kind() != ", r("MessageKind"), " || fd.IsMap() || fd.IsList() {")
	g.P("				return true")
	g.P("			}")
	g.P("			c := m.Mutable(fd).Message()")
	g.P("			if err = walk(c, depth+1); err != nil {")
	g.P("				return false")
	g.P("			}")
	g.P("			if depth == 0 && fd.Name() == top {")
	g.P("				return true")
	g.P("			}")
	g.P("			name := fd.Message().FullName()")
	g.P("			resolve, ok := pdNamers[name]")
	g.P("			if !ok {")
	g.P("				return true")
	g.P("			}")
	g.P("			id := c.Descriptor().Fields().ByName(\"id\")")
	g.P("			if id == nil || len(c.Get(id).Bytes()) > 0 {")
	g.P("				return true")
	g.P("			}")
	g.P("			k, rewrite, e := d.resolve(string(name), c.Interface(), func() ([]byte, bool, error) { return resolve(ctx, st, g, by, c.Interface()) })")
	g.P("			if e != nil {")
	g.P("				err = e")
	g.P("				return false")
	g.P("			}")
	g.P("			if rewrite {")
	g.P("				v := c.New()")
	g.P("				v.Set(id, ", r("ValueOfBytes"), "(k))")
	g.P("				m.Set(fd, ", r("ValueOfMessage"), "(v))")
	g.P("			}")
	g.P("			return true")
	g.P("		})")
	g.P("		return err")
	g.P("	}")
	g.P("	if err := walk(out.ProtoReflect(), 0); err != nil {")
	g.P("		return req, err")
	g.P("	}")
	g.P("")
	g.P("	return out, nil")
	g.P("}")
	g.P("")
}
