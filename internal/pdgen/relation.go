package pdgen

import (
	"slices"
	"strconv"

	"github.com/lesomnus/payday/pdpb"
	"github.com/protobuf-orm/protobuf-orm/graph"
	"google.golang.org/protobuf/compiler/protogen"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const (
	pkgRelation = protogen.GoImportPath("github.com/lesomnus/payday/relation")
	pkgSync     = protogen.GoImportPath("sync")
	pkgStrings  = protogen.GoImportPath("strings")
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
// An edge is one whose key the row itself holds ([holdsKey]). The other side
// of the relation is the same fact seen from the row it points at, already
// named by the edge that holds it; named twice it would be two tuples for one
// fact. And the row's own edges are what a write's item carries
// (`relation.Item.Edges`), which is what an Add is asked about by.
//
// Written for every entity, including payday's own: a subject is a holder, an
// edge may point at a tenant, and an identifier of any domain has to be read
// back into a type.
//
// Each says which of its edges its row can hang from ([holding]), and the holder says
// a caller is one of its rows: what an adapter asks an Add of, and the type it
// names a subject by.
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
			if edge, ok := prop.(graph.Edge); ok && holdsKey(edge) {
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
		if vs := holding(e, edges); len(vs) > 0 {
			g.P("		Parents: []string{")
			for _, v := range vs {
				g.P("			", strconv.Quote(v), ",")
			}
			g.P("		},")
		}
		if e.Own == pdpb.Own_OWN_HOLDER {
			// A frame's actor. A call an account makes as itself is framed as
			// the account, which is the identity provider's and no entity of
			// the app's, so there is nothing more to mark.
			g.P("		Subject: true,")
		}
		g.P("	},")
	}
	g.P(")")
	g.P("")
}

// holding is the fields of the edges to the rows `e` can hang from, nearest
// first: its set, the edge at field 3, when it declared one, then the first
// edge on its way to its tenant ([Entity.Via]) -- the tenant itself for
// most, the robot for a joint that reaches its tenant through one. Both,
// because a set may be optional, and a row with none hangs from its tenant.
// `Via` is one declared path, so its first edge is never a guess. Empty for
// the shapes with no such edge: the tenant, a global entity, one that names
// its tenant by a column. Only an edge its row holds ([EmitRelationNames]'s
// `edges`) is an answer, since it is the one a write's item carries, and
// each is said once: a set that is also the way to the tenant is one parent.
func holding(e *Entity, edges []graph.Edge) []string {
	var out []string
	add := func(v string) {
		if v == "" || slices.Contains(out, v) {
			return
		}
		for _, edge := range edges {
			if edge.Name() == v {
				out = append(out, v)
				return
			}
		}
	}
	add(e.Set)
	if len(e.Via) > 0 {
		add(e.Via[0])
	}
	return out
}

// holdsKey is whether the row of the entity `edge` is declared on holds the
// edge's key -- a column of that row naming the row it points at -- rather
// than the rows it points at holding one naming this. It is the one answer to
// that in this package: the name table's edges ([EmitRelationNames]), what a
// meter may say `set:` of ([condition]), and the edge columns a resource image
// is matched by ([EmitResources]) all ask it.
//
// The rule is protobuf-orm's, stated on `graph.Edge.OnDelete` and applied by
// its unexported `checkOnDelete`: an edge that is not a list holds the key,
// unless it is the To side of a one-to-one -- no Inverse, and a Reverse that
// is not a list -- for then the key is on the other side, the edge written
// `from` this one. Said again here because the library does not export it;
// the day it does, this is that and nothing more.
//
// The three used to ask `!IsList() && Inverse() == nil` each, which reads an
// Inverse as "the other side holds it". Two kinds of edge that are not lists
// have an Inverse and hold the key all the same: the side of a one-to-one
// written `from` the other, and the single side of a many-to-one declared
// `from` its list (Arm.site from Site.arms). And the To side of a one-to-one
// has none and holds no key. So of a one-to-one it picked exactly the wrong
// side -- the name table hung a row from the side that holds no key and lost
// a set declared on the side that does, a meter refused `set:` of the side
// whose row has the column and asked it of the row that has none, a resource
// image was matched by a column of the wrong table -- and of a many-to-one
// declared from its list it lost the edge from all three.
//
// No app has a one-to-one today, and none can: `pd gen`'s ent step refuses
// every one, since protoc-gen-orm-ent writes a key field on both sides and
// ent refuses it on the side that holds no key. So internal/apptest has none,
// and relation_names_test.go is where the shape is tried until upstream
// changes that. internal/apptest declares no edge `from` another either.
func holdsKey(edge graph.Edge) bool {
	if edge.IsList() {
		return false
	}
	if edge.Inverse() == nil {
		if rev := edge.Reverse(); rev != nil && !rev.IsList() {
			return false
		}
	}
	return true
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
	g.P("// reads match and its writes make; install it with [Sink.WithRelations].")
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

// naming is whether an index is a member of its entity's reference, a way a
// request names a row: a unique index that is not hidden. A hidden one the
// database keeps unique and the reference has no member for
// (protoc-gen-orm-service#10), so a reference holds no name by it to resolve,
// and no row of an entity it spans by an edge. A disabled one is not among
// the entity's indexes at all.
func naming(idx graph.Index) bool { return idx.IsUnique() && !idx.IsHidden() }

// nameable is whether a reference to `t` can name it by anything but its
// key: a unique field other than the key, or a unique index it has a member
// for -- what a reference's alias or slug is made of.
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
		if naming(idx) {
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
		if !naming(idx) {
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
// in its own reference's slug, a filter, an edge a Patch moves or an Add
// sets -- other than the request's own row. Those names are resolved before
// SQL matches them, for every entity whether or not it can be selected
// itself: a filter of an unselectable entity's List over an edge to a
// selected one would otherwise match a refused row's name, and the server
// behind an Add resolves a name again, with no regard for what the relations
// hide.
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
	if adds(v) {
		// Every single edge an Add request may set, immutable ones too: they
		// are set when the row is made.
		ts := map[string]graph.Entity{}
		for ed := range v.Edges() {
			if !ed.IsList() {
				withEdge(ts, ed.Target())
			}
		}
		out["Add"] = resolvable(ts)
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
// any query the request shapes ([emitOwn]). A read of its row refused is
// PermissionDenied there, before the row is looked for (pdDeny); allowed, the
// call runs as it always does.
//
// A write asks, in that same Check, whether it may be made: a Patch and an
// Apply as `relation.Patch`, with the edges they move, and an Erase as
// `relation.Erase`. Not a second Check: a call that named a refused row would
// then cost what one that named an allowed row does only when the engine
// answered the first the same way, and one more round trip for every write
// besides. See pdExclude for which answer wins.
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
	name := strconv.Quote(string(v.FullName()))
	w := "pdWrite{}"
	switch verb {
	case "Patch":
		// The edges it moves, as named after the names in it were resolved:
		// what reaches the server behind is what is asked about. And the
		// ones it clears, for an entity whose row holds an edge that can be
		// cleared; for any other there are none to carry.
		cleared, carry := "_", ""
		if clearable(v) {
			cleared, carry = "cleared", ", cleared: cleared"
		}
		g.P("		edges, ", cleared, ", err := pdEdges(s.relations, ", name, ", named)")
		g.P("		if err != nil {")
		g.P("			return nil, err")
		g.P("		}")
		w = "pdWrite{action: " + g.QualifiedGoIdent(pkgRelation.Ident("Patch")) + ", edges: edges" + carry + "}"
	case "Apply":
		// The edges its document moves, compiled as the gate and the server
		// behind compile it; one that does not compile moves none, and is
		// refused by whichever of them reads it first. And the ones it
		// clears, as a Patch's.
		g.P("		var edges []", pkgRelation.Ident("Link"))
		cleared, carry := "_", ""
		if clearable(v) {
			g.P("		var cleared []string")
			cleared, carry = "cleared", ", cleared: cleared"
		}
		g.P("		if plan, err := ", pkgOrmpatch.Ident("Compile"), "(sink", e, "Entity, named.GetPatch()); err == nil {")
		g.P("			edges, ", cleared, " = pdApplied(s.relations, ", name, ", plan)")
		g.P("		}")
		w = "pdWrite{action: " + g.QualifiedGoIdent(pkgRelation.Ident("Patch")) + ", edges: edges" + carry + "}"
	case "Erase":
		w = "pdWrite{action: " + g.QualifiedGoIdent(pkgRelation.Ident("Erase")) + "}"
	}
	if ref == "" {
		g.P("		refs, err := s.own(ctx, ", by, ", pdDeny, ", w, ", named)")
		g.P("		if err != nil {")
		g.P("			return nil, err")
		g.P("		}")
		g.P("		req = refs[0]")
	} else {
		g.P("		refs, err := s.own(ctx, ", by, ", pdDeny, ", w, ", named.Get", ref, "())")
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
// while the engine cannot answer -- tells, of a key the engine refuses, a row
// that is there from one that is not. A key that is no identifier of the
// entity's cannot be named to the engine; it is left out of the call without
// asking, as it always was, and the server behind answers it as it answers a
// key nobody has, or a malformed one (pdExclude).
//
// What a refused key is answered is the caller's to say (pdRefusal): a Get,
// a Patch, an Apply and an Erase name one row, and a refused read of it is
// PermissionDenied (relation.Guard.Unread), decided here, before the row is
// looked for; a List leaves the row out of the call, because a list does not
// fail for a row it would not show. Answering PermissionDenied of a key is
// safe for the reason above: it was decided before the row was looked for,
// so it is the same of a row present, walled, erased or never made. It is
// answered only of what the engine refused: a key it was asked about, or the
// row a name resolved to through the wall. Not of a key that is no
// identifier, which the engine was never asked about -- answering that
// PermissionDenied told a client with a malformed request that it may not
// read something, and made a Guard that allows everything answer a whole
// class of requests otherwise than no Guard. The rejected alternative to all
// of it, which this replaced, kept a refused row out and let the server
// behind answer NotFound, so that it was an absent row to every request --
// at the price of a refusal told as a fact that is not true to a caller who
// already holds the identifier.
//
// A name is resolved once, here, through the wall and the call's decision
// (pdKeyOf<Entity>), and costs one Check whether or not it named a row: a
// name nobody has is asked about as the entity's `pdid.None`, and the
// answer is not used. A name the wall let the caller see a row by, whose read
// the engine refuses, is refused as its key would be: that a name names a row
// in the caller's own tenant is what this tells, the wall having answered
// first. A name of no row the wall lets the caller see, or of a row whose key
// is no identifier, is sent on as `pdid.None`, so the server behind never
// resolves the name again (`bare` resolves a slug a second time, unscoped, on
// its way to a write) and cannot land on a row the name was moved to in
// between; pdAnswered gives that answer the words the server behind has for
// a name it did not find. Asking about None for it is kept, though its answer
// no longer evens out two answers that are now allowed to differ: it is what
// makes a name cost the same whatever it names, which a later change may take
// back on its own reasoning.
//
// Whether the wall let the caller see a row by a name is read from what the
// call's decision remembers the wall answered (pdDecision.lookup), and never
// from what a reference by that name to another row was rewritten to: the
// two are kept apart, because the second is pdid.None for a name nobody has,
// and read as the first it refused that name as a refused row's.
//
// A reference that names nothing at all -- no key and no whole name, so that
// `<Entity>Pick` refuses it -- is sent on as it is, unasked, and the server
// behind refuses it by validation in its own words, as with no Guard. That
// Pick builds a predicate and reads nothing, and the server behind reads the
// reference by the same Pick before anything else, so it resolves no name
// and runs no query for it either. Sent on as pdid.None, as it was, a Get of
// it was NotFound and an Erase of it succeeded, erasing nothing.
func emitOwn(g *protogen.GeneratedFile, v *Entity, root protogen.GoImportPath) {
	e := v.GoName()
	name := strconv.Quote(string(v.FullName()))
	ref := root.Ident(e + "Ref")
	g.P("// own answers `refs` with each one that names its row by anything but its")
	g.P("// key rewritten to a key, and decides each row they name before anything")
	g.P("// of it is read: refused a read, it is PermissionDenied when `r` is pdDeny")
	g.P("// -- a call that names one row -- and kept out of this call when it is")
	g.P("// pdLeave, a List's; see [pdDecide]. Every identifier and every name is")
	g.P("// asked about in one Check, whether or not a row has it -- and, for a")
	g.P("// write, `w` asked about each beside its read, in the same Check; see")
	g.P("// [pdExclude]. A key that is no identifier is left out unasked, and a")
	g.P("// reference that names nothing is sent on as it is, for the server behind")
	g.P("// to refuse.")
	g.P("//")
	g.P("// A name that names no row the wall lets this caller see is not refused:")
	g.P("// it is sent on as pdid.None and answered as a name nobody has. One the")
	g.P("// wall lets it see and the relations do not is refused as its key is, so")
	g.P("// what a refusal of a name tells is that the name names a row in the")
	g.P("// caller's own tenant -- never which row.")
	g.P("//")
	g.P("// A write the engine refuses of a row it lets the caller read is")
	g.P("// PermissionDenied only when the caller can see the row -- when its Get")
	g.P("// would answer it. An engine says read-yes of an object it holds tuples")
	g.P("// about, and holds them from when the row was made: so read-yes,")
	g.P("// write-no of a key the wall hides is, more often than not, a row of")
	g.P("// another tenant's, or one erased, and saying PermissionDenied of it")
	g.P("// would tell the caller what a Get of it never does. Such a key is kept")
	g.P("// out of the call instead, and the server behind answers as for a row")
	g.P("// behind the wall. Whether the caller can see it is one query, through")
	g.P("// the scope and the call's decision, as a name is resolved; a key a name")
	g.P("// was resolved to here was found that way already.")
	g.P("func (s sink", e, ") own(ctx ", pkgCtx.Ident("Context"), ", by string, r pdRefusal, w pdWrite, refs ...*", ref, ") ([]*", ref, ", error) {")
	g.P("	if !s.relations.Decides(ctx, by, ", name, ") {")
	g.P("		return refs, nil")
	g.P("	}")
	g.P("")
	g.P("	d := pdDecisionOf(ctx)")
	g.P("	none := ", pkgPdid.Ident("None"), "(", e, "Domain).Bytes()")
	g.P("	out := make([]*", ref, ", len(refs))")
	g.P("	keys := [][]byte{}")
	g.P("	named := []int{}")
	g.P("	// seen[k] is whether k is the key of a row the wall let this caller see")
	g.P("	// by a name of refs, whatever the relations say of it.")
	g.P("	seen := map[string]bool{}")
	g.P("	for _, v := range refs {")
	g.P("		if k := v.GetId(); len(k) > 0 {")
	g.P("			keys = append(keys, k)")
	g.P("		}")
	g.P("	}")
	g.P("	for i, v := range refs {")
	g.P("		out[i] = v")
	g.P("		if len(v.GetId()) > 0 {")
	g.P("			continue")
	g.P("		}")
	g.P("		at, err := d.lookup(", strconv.Quote(string(v.FullName())+"Ref"), ", v, func() ([]byte, bool, error) { return pdKeyOf", e, "(ctx, s.store, v) })")
	g.P("		if err != nil {")
	g.P("			return nil, err")
	g.P("		}")
	g.P("		if !at.picked {")
	g.P("			// It names nothing: sent on as it is, and refused by the server")
	g.P("			// behind as with no Guard, by the same Pick, before any query.")
	g.P("			continue")
	g.P("		}")
	g.P("		k := at.key")
	g.P("		if _, ok := s.relations.Identifies(", name, ", k); !at.found || !ok {")
	g.P("			// Nothing, or a row the engine cannot be told of: either way a")
	g.P("			// name of no row it can answer for, asked about as one.")
	g.P("			k = none")
	g.P("		} else {")
	g.P("			seen[string(k)] = true")
	g.P("		}")
	g.P("		out[i] = ", root.Ident(e+"Ref_builder"), "{Id: k}.Build()")
	g.P("		keys = append(keys, k)")
	g.P("		named = append(named, i)")
	g.P("	}")
	g.P("")
	g.P("	refused, denied, err := pdExclude(ctx, s.relations, by, ", name, ", w, keys)")
	g.P("	if err != nil {")
	g.P("		return nil, err")
	g.P("	}")
	g.P("	if r == pdDeny {")
	g.P("		for i, v := range refs {")
	g.P("			k := out[i].GetId()")
	g.P("			switch {")
	g.P("			case len(v.GetId()) > 0 && refused[string(k)]:")
	g.P("				// By key, the engine's verdict alone: the row was not looked")
	g.P("				// for, so this is the answer whether or not it is there.")
	g.P("			case seen[string(k)] && refused[string(k)]:")
	g.P("				// By a name the wall let this caller see a row by.")
	g.P("			default:")
	g.P("				continue")
	g.P("			}")
	g.P("			return nil, s.relations.Unread()")
	g.P("		}")
	g.P("	}")
	if rp := v.Rpcs(); rp.HasPatch() || rp.HasApply() || rp.HasErase() {
		g.P("	for _, k := range keys {")
		g.P("		if !denied[string(k)] {")
		g.P("			continue")
		g.P("		}")
		g.P("		if !seen[string(k)] {")
		g.P("			_, visible, err := pdKeyOf", e, "(ctx, s.store, ", root.Ident(e+"Ref_builder"), "{Id: k}.Build())")
		g.P("			if err != nil && !", pkgErrors.Ident("Is"), "(err, pdUnpicked) {")
		g.P("				return nil, err")
		g.P("			}")
		g.P("			if !visible {")
		g.P("				// Behind the wall, erased, or not there: what the server")
		g.P("				// behind answers of such a row, and kept out of the call")
		g.P("				// so that a row that comes into sight meanwhile is not")
		g.P("				// written either.")
		g.P("				d.exclude(", name, ", k)")
		g.P("				continue")
		g.P("			}")
		g.P("		}")
		g.P("		v, _ := s.relations.Identifies(", name, ", k)")
		g.P("		return nil, s.relations.Refused(ctx, by, ", pkgRelation.Ident("Item"), "{Action: w.action, Entity: ", name, ", Object: v})")
		g.P("	}")
	} else {
		g.P("	_ = denied // a read asks no write")
	}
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
		g.P("	refs, err := s.own(ctx, ", by, ", pdLeave, pdWrite{}, refs...)")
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
// kept out of every query the call makes by the same predicate the wall is: a
// List answers without it as it answers without a row behind the wall -- the
// wall answering, not a copy of its answers. A call that names one row of its
// own answers PermissionDenied of it before any query (pdDeny); the predicate
// is what keeps a refused row out of every other read a call makes.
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
	g.P("")
	g.P("	// missing is, for an Add or an AddMany, the entity of the edge of each")
	g.P("	// item a name was sent on as pdid.None for, if any; see pdAddAnswered.")
	g.P("	missing []string")
	g.P("}")
	g.P("")
	g.P("// pdResolved is what the call knows of a name in a request, kept so that")
	g.P("// one named twice is read, and asked about, once. Two things, kept apart:")
	g.P("// what the wall answered of the name -- read by the call's own row and by")
	g.P("// a reference to another alike -- and what a reference by it to a row of")
	g.P("// another entity is sent on as, which is pdid.None for a name nobody has")
	g.P("// as for a refused row's. Read as one, that None was a row found: a name")
	g.P("// nobody has, named as the call's own row and as an edge to its own")
	g.P("// entity, was refused PermissionDenied as a refused row's would be.")
	g.P("type pdResolved struct {")
	g.P("	// picked is whether the reference names anything at all: a key or a")
	g.P("	// whole name. One that does not is looked up by nothing.")
	g.P("	picked bool")
	g.P("")
	g.P("	// key is the key of the row the wall let this caller see by the name,")
	g.P("	// and found whether there was one.")
	g.P("	key   []byte")
	g.P("	found bool")
	g.P("")
	g.P("	// to is what a reference by the name to a row of another is sent on as,")
	g.P("	// once that is decided (pdNamers); nil until then.")
	g.P("	to []byte")
	g.P("}")
	g.P("")
	g.P("// pdUnpicked is what pdKeyOf<Entity> answers of a reference that names")
	g.P("// nothing, which its <Entity>Pick refuses without reading anything.")
	g.P("var pdUnpicked = ", pkgErrors.Ident("New"), "(\"a reference that names nothing\")")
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
	g.P("// slot is where what the call knows of `ref`, of the reference type `name`,")
	g.P("// is kept, and false for one that cannot be kept.")
	g.P("func (d *pdDecision) slot(name string, ref ", pkgProto.Ident("Message"), ") (string, bool) {")
	g.P("	b, err := ", pkgProto.Ident("MarshalOptions"), "{Deterministic: true}.Marshal(ref)")
	g.P("	if err != nil {")
	g.P("		return \"\", false")
	g.P("	}")
	g.P("	return name + \"\\x00\" + string(b), true")
	g.P("}")
	g.P("")
	g.P("// lookup is what the wall answered of `ref`, of the reference type `name`,")
	g.P("// asking it with `f` -- pdKeyOf<Entity> -- the first time in the call.")
	g.P("func (d *pdDecision) lookup(name string, ref ", pkgProto.Ident("Message"), ", f func() ([]byte, bool, error)) (pdResolved, error) {")
	g.P("	at, kept := d.slot(name, ref)")
	g.P("	if kept {")
	g.P("		d.mu.Lock()")
	g.P("		v, ok := d.names[at]")
	g.P("		d.mu.Unlock()")
	g.P("		if ok {")
	g.P("			return v, nil")
	g.P("		}")
	g.P("	}")
	g.P("	key, found, err := f()")
	g.P("	v := pdResolved{picked: true, key: key, found: found}")
	g.P("	switch {")
	g.P("	case ", pkgErrors.Ident("Is"), "(err, pdUnpicked):")
	g.P("		v = pdResolved{}")
	g.P("	case err != nil:")
	g.P("		return pdResolved{}, err")
	g.P("	}")
	g.P("	if kept {")
	g.P("		d.mu.Lock()")
	g.P("		d.names[at] = v")
	g.P("		d.mu.Unlock()")
	g.P("	}")
	g.P("	return v, nil")
	g.P("}")
	g.P("")
	g.P("// rewritten is what a reference `ref` to a row of another, of the reference")
	g.P("// type `name`, is sent on as: decided by `decide` from what the wall")
	g.P("// answered of it (lookup, with `f`), once in the call. It leaves what the")
	g.P("// wall answered as it was.")
	g.P("//")
	g.P("// False for a reference that names nothing -- one <Entity>Pick refuses --")
	g.P("// which is not rewritten and not decided: it is sent on as it is, as the")
	g.P("// call's own reference is (see own), and the server behind refuses it in")
	g.P("// its own words, by that same Pick or by the check of a key ahead of it,")
	g.P("// which refuses what Pick's does, before it runs a statement for it.")
	g.P("// Rewritten to pdid.None, as it was, the engine was asked about None for")
	g.P("// a request that is malformed, and the server behind answered it as a")
	g.P("// key of no row, NotFound, where with no Guard it is InvalidArgument.")
	g.P("func (d *pdDecision) rewritten(name string, ref ", pkgProto.Ident("Message"), ", f func() ([]byte, bool, error), decide func(pdResolved) ([]byte, error)) ([]byte, bool, error) {")
	g.P("	v, err := d.lookup(name, ref, f)")
	g.P("	if err != nil {")
	g.P("		return nil, false, err")
	g.P("	}")
	g.P("	if !v.picked {")
	g.P("		return nil, false, nil")
	g.P("	}")
	g.P("	if v.to != nil {")
	g.P("		return v.to, true, nil")
	g.P("	}")
	g.P("	to, err := decide(v)")
	g.P("	if err != nil {")
	g.P("		return nil, false, err")
	g.P("	}")
	g.P("	if at, kept := d.slot(name, ref); kept {")
	g.P("		d.mu.Lock()")
	g.P("		v := d.names[at]")
	g.P("		v.to = to")
	g.P("		d.names[at] = v")
	g.P("		d.mu.Unlock()")
	g.P("	}")
	g.P("	return to, true, nil")
	g.P("}")
	g.P("")
	g.P("// unfound is what an Add's items sent names on as pdid.None for.")
	g.P("func (d *pdDecision) unfound(vs []string) {")
	g.P("	d.mu.Lock()")
	g.P("	defer d.mu.Unlock()")
	g.P("	d.missing = vs")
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
	g.P("// a name that named a walled row or none is then answered as a name nobody")
	g.P("// has always was, and the two alike. A name of a row the relations refuse")
	g.P("// never reaches here: it was answered PermissionDenied before the call.")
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
	g.P("// pdRefusal is what a Sink call answers of a row it names that the")
	g.P("// relations refuse this caller a read of.")
	g.P("type pdRefusal int")
	g.P("")
	g.P("const (")
	g.P("	// pdDeny is PermissionDenied, before the row is looked for: a Get, a")
	g.P("	// Patch, an Apply and an Erase, each of which names one row.")
	g.P("	pdDeny pdRefusal = iota")
	g.P("")
	g.P("	// pdLeave keeps the row out of every query the call makes, as the wall")
	g.P("	// keeps one: a List, which does not fail for a row it would not show.")
	g.P("	pdLeave")
	g.P(")")
	g.P("")
	g.P("// pdWrite is what a write asks the relations beside the read of the row it")
	g.P("// names: the action, the edges its request sets and the fields of the ones")
	g.P("// it clears. The zero pdWrite is a read, which asks nothing more.")
	g.P("type pdWrite struct {")
	g.P("	action  ", pkgRelation.Ident("Action"))
	g.P("	edges   []", pkgRelation.Ident("Link"))
	g.P("	cleared []string")
	g.P("}")
	g.P("")
	g.P("// exclude keeps the row of `entity` whose key is `k` out of every query")
	g.P("// the call makes from here on.")
	g.P("func (d *pdDecision) exclude(entity string, k []byte) {")
	g.P("	d.mu.Lock()")
	g.P("	defer d.mu.Unlock()")
	g.P("	d.out[entity] = append(d.out[entity], ", id, "(k))")
	g.P("}")
	g.P("")
	g.P("// pdExclude asks about the rows of `entity` whose keys are `keys`, in one")
	g.P("// Check, whether or not they are there, and keeps those refused out of")
	g.P("// every query the call makes, answering which they were. A key that is no")
	g.P("// identifier of the entity's cannot be named to the engine: it is kept out")
	g.P("// without asking, and is not among those answered refused -- what cannot")
	g.P("// be asked about is not shown, and the server behind answers it as a key")
	g.P("// nobody has, or a malformed one, as it does with no Guard. The identifier")
	g.P("// of no row (pdid.None) is asked about, so that a name of no row costs what")
	g.P("// any name does; the relations scope keeps it out of every read whatever")
	g.P("// the engine says, and its verdict is answered in `refused` as any key's")
	g.P("// is, for a caller that named it by key. A caller that sent a name on as")
	g.P("// None does not use it.")
	g.P("//")
	g.P("// A write asks `w` about each key beside its read, in the same Check, and")
	g.P("// answers in `denied` the keys whose read was allowed and write refused.")
	g.P("// A read refused wins: the write's answer is not used, and the call is")
	g.P("// answered as for any refused read -- a write needs a read. pdid.None is")
	g.P("// never denied, whatever the engine says of it: no row has it, and a")
	g.P("// write is refused only of a row the caller can see. What a denied key is")
	g.P("// answered is its caller's to say, by whether the caller can see the row.")
	g.P("func pdExclude(ctx ", pkgCtx.Ident("Context"), ", g *", pkgRelation.Ident("Guard"), ", by string, entity string, w pdWrite, keys [][]byte) (refused, denied map[string]bool, err error) {")
	g.P("	refused, denied = map[string]bool{}, map[string]bool{}")
	g.P("	if !g.Decides(ctx, by, entity) {")
	g.P("		return refused, denied, nil")
	g.P("	}")
	g.P("	items := make([]", pkgRelation.Ident("Item"), ", 0, 2*len(keys))")
	g.P("	// writes[i] is where the write of the read items[i] is.")
	g.P("	writes := map[int]int{}")
	g.P("	// unasked are the keys that are no identifier of the entity's: left out")
	g.P("	// of the call, and not answered as refused -- the engine said nothing.")
	g.P("	unasked := [][]byte{}")
	g.P("	for _, k := range keys {")
	g.P("		v, ok := g.Identifies(entity, k)")
	g.P("		if !ok {")
	g.P("			unasked = append(unasked, k)")
	g.P("			continue")
	g.P("		}")
	g.P("		items = append(items, ", pkgRelation.Ident("Item"), "{Action: ", pkgRelation.Ident("Read"), ", Entity: entity, Object: v})")
	g.P("		if w.action != \"\" {")
	g.P("			writes[len(items)-1] = len(items)")
	g.P("			items = append(items, ", pkgRelation.Ident("Item"), "{Action: w.action, Entity: entity, Object: v, Edges: w.edges, Cleared: w.cleared})")
	g.P("		}")
	g.P("	}")
	g.P("	if len(items) > 0 {")
	g.P("		allowed, err := g.Check(ctx, by, items)")
	g.P("		if err != nil {")
	g.P("			return nil, nil, err")
	g.P("		}")
	g.P("		for i, v := range items {")
	g.P("			if v.Action != ", pkgRelation.Ident("Read"), " {")
	g.P("				continue")
	g.P("			}")
	g.P("			if !allowed[i] {")
	g.P("				refused[string(v.Object[:])] = true")
	g.P("				continue")
	g.P("			}")
	g.P("			if v.Object == ", pkgPdid.Ident("None"), "(v.Object.Domain()) {")
	g.P("				continue")
	g.P("			}")
	g.P("			if j, ok := writes[i]; ok && !allowed[j] {")
	g.P("				denied[string(v.Object[:])] = true")
	g.P("			}")
	g.P("		}")
	g.P("	}")
	g.P("")
	g.P("	d := pdDecisionOf(ctx)")
	g.P("	d.mu.Lock()")
	g.P("	defer d.mu.Unlock()")
	g.P("	for k := range refused {")
	g.P("		d.out[entity] = append(d.out[entity], ", id, "([]byte(k)))")
	g.P("	}")
	g.P("	for _, k := range unasked {")
	g.P("		// One of another length is no key a row has; the server behind")
	g.P("		// refuses it in its own words.")
	g.P("		if len(k) == 16 {")
	g.P("			d.out[entity] = append(d.out[entity], ", id, "(k))")
	g.P("		}")
	g.P("	}")
	g.P("	return refused, denied, nil")
	g.P("}")
	g.P("")
	emitWriteEdges(g, p)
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
				if !naming(idx) {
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
//
// A reference with no key and no whole name -- one the target's
// `<Entity>Pick` refuses: empty, an empty key, a slug with nothing in it, with
// no tenant or with a tenant that itself names nothing -- names no row, and is
// left as it is, unasked, wherever in the request it is, as the own row's is
// ([emitOwn]). That is safe because of where the server behind reads it,
// which is never by a query of its own: an edge an Add or a Patch sets
// through `<Entity>GetKey`, which refuses a key that is no key as Pick's own
// key case does and reads everything else by Pick before it queries; an edge
// a List filter names by Pick alone, into a predicate; a slug's tenant by the
// slug's Pick, which composes the tenant's. So the server behind refuses it,
// InvalidArgument in its own words and field path, before it runs a statement
// for it, and resolves no name from it -- the property sending on a name
// would break. And what it reads before it is what it reads with no Guard,
// or less: a Patch reads its edges before it begins its transaction or reads
// its own row, an Add after beginning its transaction and before anything
// else but the edges ahead of it in the request, and an admission policy or a
// recorder only after the write. The one read with a Guard that has none
// beside it is this sink's own of the call's row by a name, before the server
// behind is called -- the row the call's decision is about, read through the
// wall and decided before anything of it is answered.
//
// Sent on as the target's `pdid.None`, as it was until payday#356, the engine
// was asked about None and the server behind answered the request as one
// that named a row nobody has -- NotFound, or a List's empty page, where no
// Guard answers InvalidArgument -- which said nothing of any row but was
// wrong about the request. It was kept so because the server behind might
// have read the row being written before the edge, so that it refused the
// edge with no statement could not be shown; it reads a Patch's edges first,
// and the one row anything reads before them is the call's own, by this
// sink, which the call's decision covers.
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
		g.P("// wall and the call's decision, and false when it names none. A name is")
		g.P("// resolved by the rule the server behind resolves it by (`", e, "PickWithin`).")
		g.P("func pdKeyOf", e, "(ctx ", pkgCtx.Ident("Context"), ", st ", p.Bare.Ident("Store"), ", ref *", root.Ident(e+"Ref"), ") ([]byte, bool, error) {")
		g.P("	p, err := ", p.Bare.Ident(e+"Pick"), "(ref)")
		g.P("	if err != nil {")
		g.P("		// Not a reference: it names nothing, and Pick read nothing to say")
		g.P("		// so. The server behind says so in its own words.")
		g.P("		return nil, false, pdUnpicked")
		g.P("	}")
		g.P("	// Resolved as the server behind resolves it: the row and every row the")
		g.P("	// name goes through, each narrowed by its own scope.")
		g.P("	if p, err = ", p.Bare.Ident(e+"PickWithin"), "(ctx, st.Scope, ref); err != nil {")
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
	g.P("// false to leave the reference as it is: one of an entity the call does")
	g.P("// not decide, or one that names nothing, which is asked nothing.")
	g.P("var pdNamers = map[", r("FullName"), "]func(", pkgCtx.Ident("Context"), ", ", p.Bare.Ident("Store"), ", *", pkgRelation.Ident("Guard"), ", string, ", pkgProto.Ident("Message"), ") ([]byte, bool, error){")
	for _, v := range resolvable {
		e := v.GoName()
		name := strconv.Quote(string(v.FullName()))
		g.P("	", strconv.Quote(string(v.FullName())+"Ref"), ": func(ctx ", pkgCtx.Ident("Context"), ", st ", p.Bare.Ident("Store"), ", g *", pkgRelation.Ident("Guard"), ", by string, m ", pkgProto.Ident("Message"), ") ([]byte, bool, error) {")
		g.P("		if !g.Decides(ctx, by, ", name, ") {")
		g.P("			return nil, false, nil")
		g.P("		}")
		g.P("		ref := m.(*", root.Ident(e+"Ref"), ")")
		g.P("		to, ok, err := pdDecisionOf(ctx).rewritten(", strconv.Quote(string(v.FullName())+"Ref"), ", ref, func() ([]byte, bool, error) { return pdKeyOf", e, "(ctx, st, ref) }, func(at pdResolved) ([]byte, error) {")
		g.P("			none := ", pkgPdid.Ident("None"), "(", e, "Domain)")
		g.P("			id, named := g.Identifies(", name, ", at.key)")
		g.P("			if !at.found || !named {")
		g.P("				// Nothing, or a row the engine cannot be told of.")
		g.P("				id = none")
		g.P("			}")
		g.P("			allowed, err := g.Check(ctx, by, []", pkgRelation.Ident("Item"), "{{Action: ", pkgRelation.Ident("Read"), ", Entity: ", name, ", Object: id}})")
		g.P("			if err != nil {")
		g.P("				return nil, err")
		g.P("			}")
		g.P("			if id == none || !allowed[0] {")
		g.P("				return none.Bytes(), nil")
		g.P("			}")
		g.P("			return at.key, nil")
		g.P("		})")
		g.P("		if err != nil {")
		g.P("			return nil, false, err")
		g.P("		}")
		g.P("		return to, ok, nil")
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
	g.P("			k, rewrite, e := resolve(ctx, st, g, by, c.Interface())")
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

// clearable is whether a write of `v` can clear an edge its row holds -- one
// whose key it holds ([holdsKey], the rule [EmitRelationNames] names edges
// by), nullable and not immutable, which is the edge a Patch has an
// `<edge>_null` for and an Apply's document may remove -- and so
// whether its Patch and its Apply carry what they clear
// (`relation.Item.Cleared`). One with none has nothing to carry, and its
// Patch and its Apply say nothing of it: a `cleared` that is always nil would
// be a field a reader looks for a way to fill.
func clearable(v *Entity) bool {
	for prop := range v.Props() {
		if edge, ok := prop.(graph.Edge); ok && holdsKey(edge) && edge.IsNullable() && !edge.IsImmutable() {
			return true
		}
	}
	return false
}

// emitWriteEdges writes what a write's item is given its edges by: the
// edges a request sets, read off the request (pdEdges); the ones a document
// moves, read off the plan it compiles to (pdApplied); and the answer for an
// Add that named, by a name, a row that is not there to it (pdUnfound).
//
// Off the request by reflection, against the name table, rather than written
// out per entity: an edge's field in a request is the edge's own field name
// -- `cell`, a `CellRef` -- because that is how protoc-gen-orm-service writes
// every request, and [EmitRelationNames] already says which edges an
// entity's row holds. A second list per entity would be one that drifts.
func emitWriteEdges(g *protogen.GeneratedFile, p Paths) {
	r := func(name string) protogen.GoIdent { return pkgReflect.Ident(name) }
	link := pkgRelation.Ident("Link")

	g.P("// pdEdges is the edges `m`, a request to write a row of `entity`, sets:")
	g.P("// each edge the row holds whose field the request has set, to the key it")
	g.P("// names. A target named by anything but a key -- a name of a row of an")
	g.P("// entity the relations do not ask about, which nothing resolved, or a")
	g.P("// reference that names nothing, which the server behind refuses -- or by")
	g.P("// a key that is no identifier of its entity's, is the zero identifier.")
	g.P("//")
	g.P("// `cleared` is the fields of the edges the row holds that a Patch clears,")
	g.P("// by `<edge>_null`, in the order of the entity's edges. An Add has no such")
	g.P("// field, and its caller does not carry what this answers for it. Read off")
	g.P("// the companion as the server behind reads it (ormpatch.FromPatchRequest):")
	g.P("// set, it wins outright, so an edge both set and cleared is cleared and not")
	g.P("// set -- asked as what is written, not as what the request also said.")
	g.P("//")
	g.P("// It reads an edge's field by the edge's name, where the server behind")
	g.P("// reads it by the number protoc-gen-orm-service gave it. The two agree")
	g.P("// for every request that generator writes; a request where they did not")
	g.P("// would set an edge this could not see, and the write would be asked")
	g.P("// about without it. So a reference the request sets to a row of an")
	g.P("// entity in the name table, in a field that is none of the edges, is an")
	g.P("// error -- the call fails, rather than ask about less than it writes.")
	g.P("//")
	g.P("// That check covers the request's own singular fields, which is where")
	g.P("// every request protoc-gen-orm-service writes holds an edge's reference.")
	g.P("// It does not look into repeated or map fields, nor below the top level:")
	g.P("// no request holds an edge there today, and FromPatchRequest refuses a")
	g.P("// repeated edge in a Patch.")
	g.P("//")
	g.P("// A Patch calls it before it knows whether its entity is asked about or")
	g.P("// its method skipped. That is harmless: it reads only the request -- no")
	g.P("// engine, no database -- and the one thing it refuses is a request no")
	g.P("// generated server can be sent, the same with or without the relations.")
	g.P("func pdEdges(g *", pkgRelation.Ident("Guard"), ", entity string, m ", pkgProto.Ident("Message"), ") (out []", link, ", cleared []string, err error) {")
	g.P("	v := m.ProtoReflect()")
	g.P("	fs := v.Descriptor().Fields()")
	g.P("	edges := RelationNames.Edges(entity)")
	g.P("	read := map[", r("Name"), "]bool{\"ref\": true}")
	g.P("	for _, e := range edges {")
	g.P("		read[", r("Name"), "(e.Field)] = true")
	g.P("		// A Patch that sets an edge and its clear both clears it: the edge")
	g.P("		// points at nothing, which is no Link, and is carried as cleared.")
	g.P("		if null := fs.ByName(", r("Name"), "(e.Field + \"_null\")); null != nil && null.Kind() == ", r("BoolKind"), " && !null.IsList() && v.Get(null).Bool() {")
	g.P("			cleared = append(cleared, e.Field)")
	g.P("			continue")
	g.P("		}")
	g.P("		fd := fs.ByName(", r("Name"), "(e.Field))")
	g.P("		if fd == nil || fd.Kind() != ", r("MessageKind"), " || fd.IsList() || fd.IsMap() || !v.Has(fd) {")
	g.P("			continue")
	g.P("		}")
	g.P("		l := ", link, "{Field: e.Field, Entity: e.Entity}")
	g.P("		ref := v.Get(fd).Message()")
	g.P("		if id := ref.Descriptor().Fields().ByName(\"id\"); id != nil && id.Kind() == ", r("BytesKind"), " {")
	g.P("			l.Object, _ = g.Identifies(e.Entity, ref.Get(id).Bytes())")
	g.P("		}")
	g.P("		out = append(out, l)")
	g.P("	}")
	g.P("	v.Range(func(fd ", r("FieldDescriptor"), ", _ ", r("Value"), ") bool {")
	g.P("		if read[fd.Name()] || fd.Kind() != ", r("MessageKind"), " || fd.IsList() || fd.IsMap() {")
	g.P("			return true")
	g.P("		}")
	g.P("		target := ", pkgStrings.Ident("TrimSuffix"), "(string(fd.Message().FullName()), \"Ref\")")
	g.P("		if _, ok := RelationNames.Type(target); ok && target != string(fd.Message().FullName()) {")
	g.P("			err = ", pkgStatus.Ident("Errorf"), "(", pkgCodes.Ident("Internal"), ", \"relations: %s sets %s, which is none of the edges of %s\", v.Descriptor().FullName(), fd.Name(), entity)")
	g.P("		}")
	g.P("		return err == nil")
	g.P("	})")
	g.P("	return out, cleared, err")
	g.P("}")
	g.P("")
	g.P("// pdApplied is the edges `plan`, a document compiled against `entity`,")
	g.P("// points somewhere: the key each lands in its column, however the")
	g.P("// document spelled it. An edge it clears points at nothing and sets none;")
	g.P("// its field is in `cleared`, in the order of the entity's edges. A plan")
	g.P("// writes a column once, folded in document order, so an edge the document")
	g.P("// sets and then clears is cleared, as it is written.")
	g.P("func pdApplied(g *", pkgRelation.Ident("Guard"), ", entity string, plan *", pkgOrmpatch.Ident("Plan"), ") (out []", link, ", cleared []string) {")
	g.P("	for _, e := range RelationNames.Edges(entity) {")
	g.P("		for _, w := range plan.Writes {")
	g.P("			if w.Prop.Name() != e.Field {")
	g.P("				continue")
	g.P("			}")
	g.P("			switch k := w.Op.(type) {")
	g.P("			case ", pkgOrmpatch.Ident("SetEdge"), ":")
	g.P("				l := ", link, "{Field: e.Field, Entity: e.Entity}")
	g.P("				if b, ok := k.Key.Interface().([]byte); ok {")
	g.P("					l.Object, _ = g.Identifies(e.Entity, b)")
	g.P("				}")
	g.P("				out = append(out, l)")
	g.P("			case ", pkgOrmpatch.Ident("ClearEdge"), ":")
	g.P("				cleared = append(cleared, e.Field)")
	g.P("			}")
	g.P("		}")
	g.P("	}")
	g.P("	return out, cleared")
	g.P("}")
	g.P("")
	g.P("// pdSupplied is the key an Add request `m` supplies for its row, and nil")
	g.P("// when it leaves the key to the server.")
	g.P("func pdSupplied(m ", pkgProto.Ident("Message"), ") []byte {")
	g.P("	v := m.ProtoReflect()")
	g.P("	if fd := v.Descriptor().Fields().ByName(\"id\"); fd != nil && fd.Kind() == ", r("BytesKind"), " && !fd.IsList() {")
	g.P("		return v.Get(fd).Bytes()")
	g.P("	}")
	g.P("	return nil")
	g.P("}")
	g.P("")
	g.P("// pdUnfound is the entity of the first edge `named` -- the Add request")
	g.P("// `req` with the names in it resolved -- sent on as its target's")
	g.P("// pdid.None where `req` named it by a name, and \"\" when there is none. A")
	g.P("// name of a row the caller may not read and of none are both sent on so,")
	g.P("// and the server behind meets either as it meets a key of no row -- the")
	g.P("// same for both, so the two answer alike. Not always as the name would")
	g.P("// have answered with no Guard; see pdAddAnswered.")
	g.P("func pdUnfound(entity string, req, named ", pkgProto.Ident("Message"), ") string {")
	g.P("	was, now := req.ProtoReflect(), named.ProtoReflect()")
	g.P("	fs := was.Descriptor().Fields()")
	g.P("	for _, e := range RelationNames.Edges(entity) {")
	g.P("		fd := fs.ByName(", r("Name"), "(e.Field))")
	g.P("		if fd == nil || fd.Kind() != ", r("MessageKind"), " || fd.IsList() || fd.IsMap() || !was.Has(fd) {")
	g.P("			continue")
	g.P("		}")
	g.P("		id := fd.Message().Fields().ByName(\"id\")")
	g.P("		if id == nil || len(was.Get(fd).Message().Get(id).Bytes()) > 0 {")
	g.P("			continue")
	g.P("		}")
	g.P("		k, err := ", pkgPdid.Ident("From"), "(now.Get(fd).Message().Get(id).Bytes())")
	g.P("		if err == nil && k == ", pkgPdid.Ident("None"), "(k.Domain()) {")
	g.P("			return e.Entity")
	g.P("		}")
	g.P("	}")
	g.P("	return \"\"")
	g.P("}")
	g.P("")
	g.P("// pdAddAnswered is `err`, an Add's or an AddMany's answer, in the words the")
	g.P("// server behind has for a name it did not find, when it is the")
	g.P("// database's refusal of a key of no row and an item sent a name on as")
	g.P("// pdid.None, as the call's decision holds (see pdUnfound). With no Guard")
	g.P("// the name was resolved by the server behind and found missing before")
	g.P("// anything was written; sent on as a key it is found missing by the")
	g.P("// database, in other words, which would tell a name that named a row the")
	g.P("// caller may not read from one that named nothing. `many` is an")
	g.P("// AddMany's answer, which names the item.")
	g.P("//")
	g.P("// That is not the only answer that differs from no Guard's. With none,")
	g.P("// the server behind resolves a name inside its own create, before the")
	g.P("// fields after it are validated and before any constraint is met; sent")
	g.P("// on as a key it is not found until the INSERT. So a request that names")
	g.P("// a row by a name nobody has and is wrong in another way answers that")
	g.P("// other way: a later field's validation (`issuer_id: got 0 bytes, want")
	g.P("// 16` where no Guard said `Tenant not found`), or a unique constraint")
	g.P("// met before the foreign key (`already exists` where it said `Robot not")
	g.P("// found`). A name of a hidden row and one of no row still answer alike,")
	g.P("// so nothing is told; and through the stack the gate reads every edge a")
	g.P("// request can name and answers first, so it shows only on a sink with")
	g.P("// no gate in front, or for a named edge the gate does not read. Making")
	g.P("// the order match would mean doing the server behind's create here.")
	g.P("func pdAddAnswered(ctx ", pkgCtx.Ident("Context"), ", many bool, err error) error {")
	g.P("	if ", pkgStatus.Ident("Code"), "(err) != ", pkgCodes.Ident("NotFound"), " || !", pkgStrings.Ident("HasSuffix"), "(", pkgStatus.Ident("Convert"), "(err).Message(), \": referenced entity not found\") {")
	g.P("		return err")
	g.P("	}")
	g.P("	v := pdDecisionOf(ctx)")
	g.P("	if v == nil {")
	g.P("		return err")
	g.P("	}")
	g.P("	v.mu.Lock()")
	g.P("	unfound := v.missing")
	g.P("	v.mu.Unlock()")
	g.P("	for i, t := range unfound {")
	g.P("		if t == \"\" {")
	g.P("			continue")
	g.P("		}")
	g.P("		out := ", pkgStatus.Ident("Error"), "(", pkgCodes.Ident("NotFound"), ", string(", r("FullName"), "(t).Name())+\" not found\")")
	g.P("		if many {")
	g.P("			return ", p.Bare.Ident("ItemError"), "(i, out)")
	g.P("		}")
	g.P("		return out")
	g.P("	}")
	g.P("	return err")
	g.P("}")
	g.P("")
}

// emitAdds writes `adds`, how an Add and an AddMany of an entity a Guard may
// ask about are asked: one item a row, `{Add, entity, the identifier}` with
// the edges the row is put under, every row of the call in one Check, before
// anything is written.
//
// An engine has no tuples about an object that does not exist yet, so an
// adapter decides an Add by the parent it is put under, and the item carries
// the edges. The names a request carries of rows the relations decide are
// resolved first, as a Patch's are ([emitNamed]), and the request goes on by
// those keys: the parent asked about is then the parent written, and not
// whatever row the name named by the time the server behind resolved it
// again.
func emitAdds(g *protogen.GeneratedFile, v *Entity, root protogen.GoImportPath) {
	e := v.GoName()
	name := strconv.Quote(string(v.FullName()))
	req := root.Ident(e + "AddRequest")
	if relatable(v) {
		g.P("// adds asks the relations, in one Check, whether this caller may add each")
		g.P("// row `reqs` would write, and answers them with the names they carry of")
		g.P("// rows the relations decide resolved to keys -- so that the parent asked")
		g.P("// about is the parent written. The first refused is PermissionDenied, at")
		g.P("// its index; a failure is no item's, at -1. The names are resolved")
		g.P("// whether or not this entity is asked about: a Patch's are.")
		g.P("//")
		g.P("// An item's object is the identifier the request supplies, or this")
		g.P("// entity's pdid.None when the server will mint one -- and when what it")
		g.P("// supplies is no identifier of this entity's, which the minter refuses.")
	} else {
		g.P("// adds answers `reqs` with the names they carry of rows the relations")
		g.P("// decide resolved to keys, as a Patch's are, so that the server behind")
		g.P("// does not resolve them again with no regard for what the relations hide;")
		g.P("// an error is at the index of the item it is about, or -1. This entity is")
		g.P("// never asked about itself.")
	}
	g.P("//")
	g.P("// `unfound[i]` is the entity of the edge of item i a name was sent on as")
	g.P("// pdid.None for, if any; see pdAddAnswered.")
	g.P("func (s sink", e, ") adds(ctx ", pkgCtx.Ident("Context"), ", by string, reqs ...*", req, ") (out []*", req, ", unfound []string, at int, err error) {")
	g.P("	out, unfound = make([]*", req, ", len(reqs)), make([]string, len(reqs))")
	g.P("	for i, v := range reqs {")
	g.P("		named, err := pdNamed(ctx, s.store, s.relations, by, \"\", v)")
	g.P("		if err != nil {")
	g.P("			return nil, nil, -1, err")
	g.P("		}")
	g.P("		out[i], unfound[i] = named, pdUnfound(", name, ", v, named)")
	g.P("	}")
	if !relatable(v) {
		g.P("	return out, unfound, -1, nil")
		g.P("}")
		g.P("")
		return
	}
	g.P("	if !s.relations.Decides(ctx, by, ", name, ") {")
	g.P("		return out, unfound, -1, nil")
	g.P("	}")
	g.P("")
	g.P("	items := make([]", pkgRelation.Ident("Item"), ", len(out))")
	g.P("	for i, v := range out {")
	g.P("		id := ", pkgPdid.Ident("None"), "(", e, "Domain)")
	g.P("		if k, ok := s.relations.Identifies(", name, ", pdSupplied(v)); ok {")
	g.P("			id = k")
	g.P("		}")
	g.P("		// An Add clears nothing: what it does not set it leaves unset.")
	g.P("		edges, _, err := pdEdges(s.relations, ", name, ", v)")
	g.P("		if err != nil {")
	g.P("			return nil, nil, -1, err")
	g.P("		}")
	g.P("		items[i] = ", pkgRelation.Ident("Item"), "{Action: ", pkgRelation.Ident("Add"), ", Entity: ", name, ", Object: id, Edges: edges}")
	g.P("	}")
	g.P("	allowed, err := s.relations.Check(ctx, by, items)")
	g.P("	if err != nil {")
	g.P("		return nil, nil, -1, err")
	g.P("	}")
	g.P("	for i, ok := range allowed {")
	g.P("		if !ok {")
	g.P("			return nil, nil, i, s.relations.Refused(ctx, by, items[i])")
	g.P("		}")
	g.P("	}")
	g.P("")
	g.P("	return out, unfound, -1, nil")
	g.P("}")
	g.P("")
}

// addsFirst writes the first thing an Add or an AddMany of an entity a Guard
// may ask about does with one installed: ask [emitAdds]' question, and go on
// with the request it answers.
//
// An AddMany of more items than it may carry is not asked about: the server
// behind refuses it, the same for every caller, and a Check of that many
// items would be the engine's time spent on a call that writes nothing.
func addsFirst(g *protogen.GeneratedFile, p Paths, v *Entity, verb string, root protogen.GoImportPath) {
	if !asksAdds(v) {
		return
	}
	e := v.GoName()
	by := root.Ident(e + "Service_" + verb + "_FullMethodName")
	if verb == "Add" {
		g.P("	if s.relations != nil {")
		g.P("		ctx = pdDecide(ctx)")
		g.P("		named, nf, _, err := s.adds(ctx, ", by, ", req)")
		g.P("		if err != nil {")
		g.P("			return nil, err")
		g.P("		}")
		g.P("		req = named[0]")
		g.P("		pdDecisionOf(ctx).unfound(nf)")
		g.P("	}")
		g.P("")
		return
	}
	g.P("	if s.relations != nil && len(req.GetItems()) <= ", p.Bare.Ident(e+"AddManyMax"), " {")
	g.P("		ctx = pdDecide(ctx)")
	g.P("		named, nf, at, err := s.adds(ctx, ", by, ", req.GetItems()...)")
	g.P("		if err != nil {")
	g.P("			if at >= 0 {")
	g.P("				// Named as the add rule names an item it refuses.")
	g.P("				err = ", p.Bare.Ident("ItemError"), "(at, err)")
	g.P("			}")
	g.P("			return nil, err")
	g.P("		}")
	g.P("		req = ", pkgProto.Ident("CloneOf"), "(req)")
	g.P("		req.SetItems(named)")
	g.P("		pdDecisionOf(ctx).unfound(nf)")
	g.P("	}")
	g.P("")
}

// addsAnswered writes, at a return site of an Add or an AddMany that
// [addsFirst] began, the answer given the words of a name not found
// ([pdAddAnswered]); `res` and `err` are the server behind's answer.
func addsAnswered(g *protogen.GeneratedFile, in string, v *Entity, verb string) {
	if !asksAdds(v) {
		return
	}
	g.P(in, "if s.relations != nil {")
	g.P(in, "	err = pdAddAnswered(ctx, ", strconv.FormatBool(verb == "AddMany"), ", err)")
	g.P(in, "}")
}

// asksAdds is whether the Add and the AddMany of `v` do anything with a
// Guard installed: ask about the rows they add, for an entity a Guard may
// select, or resolve the names their requests can carry of rows of one that
// may be, for any other ([carriesNames]). An entity that can do neither gets
// nothing.
func asksAdds(v *Entity) bool {
	return adds(v) && (relatable(v) || v.carries["Add"])
}

// emitRelationAdds writes the Add and the AddMany of an entity a Guard may
// ask about whose Sink has none of its own ([emitAlias] writes those that
// do, and asks there): the relations asked, and the call through.
func emitRelationAdds(g *protogen.GeneratedFile, p Paths, v *Entity, root protogen.GoImportPath) {
	if !asksAdds(v) {
		return
	}
	emitAdds(g, v, root)
	if names(v) {
		return
	}
	e := v.GoName()
	what, many := "asks the relations whether this caller may add the row", "asks the relations, in one Check, whether this caller may add\n// every row"
	if !relatable(v) {
		what = "resolves the names its request carries of rows the relations\n// decide"
		many = "resolves the names its items carry of rows the relations\n// decide"
	}
	if v.Rpcs().HasAdd() {
		g.P("// Add ", what, "; see [sink", e, ".adds].")
		g.P("func (s sink", e, ") Add(ctx ", pkgCtx.Ident("Context"), ", req *", root.Ident(e+"AddRequest"), ") (*", root.Ident(e), ", error) {")
		addsFirst(g, p, v, "Add", root)
		g.P("	res, err := s.", e, "ServiceServer.Add(ctx, req)")
		addsAnswered(g, "	", v, "Add")
		g.P("	return res, err")
		g.P("}")
		g.P("")
	}
	if v.Rpcs().HasAddMany() {
		g.P("// AddMany ", many, "; see [sink", e, ".adds].")
		g.P("func (s sink", e, ") AddMany(ctx ", pkgCtx.Ident("Context"), ", req *", root.Ident(e+"AddManyRequest"), ") (*", root.Ident(e+"AddManyResponse"), ", error) {")
		addsFirst(g, p, v, "AddMany", root)
		g.P("	res, err := s.", e, "ServiceServer.AddMany(ctx, req)")
		addsAnswered(g, "	", v, "AddMany")
		g.P("	return res, err")
		g.P("}")
		g.P("")
	}
}
