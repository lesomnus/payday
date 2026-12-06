package pdgen

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/protobuf-orm/protobuf-orm/graph"
	"google.golang.org/protobuf/compiler/protogen"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/lesomnus/payday/pdpb"
)

const pkgSearch = protogen.GoImportPath("github.com/lesomnus/payday/search")

// Search is what an entity declared it is found by -- `(payday.entity).search`
// -- resolved against its fields, and nil on [Entity.Search] for one that
// declared nothing, which is nearly every entity of nearly every app.
type Search struct {
	// Fields are the declared fields, in the order declared.
	Fields []SearchField
}

// SearchField is one field a search matches.
type SearchField struct {
	// Name is the field's name, as the declaration and a request say it.
	Name string

	// Number is what a document's line carries: renaming the field leaves it.
	Number int32

	// Map says it is a `map<string, string>`, matched entry by entry under
	// each entry's key.
	Map bool

	// ID says it is the row's key, matched as its hex digits.
	ID bool

	// Personal says the field is declared `personal`, which a search may name
	// and [Warnings] says once.
	Personal bool
}

// readSearch reads what `v` declared it is found by, and refuses what a search
// cannot match or must not hold.
//
// Every refusal says what to do instead, because each shape refused here is
// something a person wants found and has a way to be: a number by a filter
// that compares it, a message by a flat field beside it, an edge by the row it
// points at. The declaration is by name, and what is kept of it is the number
// -- what a document's line carries -- so that a field renamed and named again
// leaves an index right.
//
// Which entities may declare it is the set a relation may select
// ([relatable]): the app's own, its tenant and its holder. payday's records --
// the trail, the outbox, the past -- are consequences of other writes, and a
// person looks for the row one is about rather than for it.
func readSearch(v *Entity) error {
	if !v.Opts.HasSearch() {
		return nil
	}
	declared := v.Opts.GetSearch().GetFields()

	switch {
	case !relatable(v):
		return fmt.Errorf(
			"search: %s is one of payday's own records, which a search does not find; "+
				"declare it on the entity a person looks for -- one of the app's own, its tenant or its holder",
			v.GoName())

	case len(declared) == 0:
		return fmt.Errorf(
			"search: names no field. Name what a row is found by,\n\n" +
				"    search: {fields: [\"alias\"]}\n\n" +
				"or leave `search` out, which is a row no search finds")

	case len(v.Columns) > 1:
		// A document is in one tenant, which an engine narrows a query by.
		// A row behind the walls of several is the trail's shape, and the
		// trail is refused above; an app's own entity in this shape has no
		// one tenant to put on its document.
		return fmt.Errorf(
			"search: %s is behind the wall of each of %d columns, and a document is in one tenant, "+
				"which a search is narrowed by; it cannot be found by a search",
			v.GoName(), len(v.Columns))

	case !v.Rpcs().HasGet() && v.List == nil:
		// What an engine answers is read back through the ordinary read path
		// before anything is shown, and for this entity there is none.
		return fmt.Errorf(
			"search: %s answers neither a List nor a Get, so a row a search found could not be read back "+
				"to be shown; give it a Get (`rpc: {get: {}}`), or leave `search` out",
			v.GoName())
	}

	s := &Search{}
	seen := map[string]bool{}
	for i, name := range declared {
		at := fmt.Sprintf("search: fields[%d]: %q", i, name)
		if seen[name] {
			return fmt.Errorf("%s is named twice; once finds it", at)
		}
		seen[name] = true

		f, err := searchable(v, name)
		if err != nil {
			return fmt.Errorf("%s %w", at, err)
		}
		s.Fields = append(s.Fields, f)
	}

	v.Search = s
	return nil
}

// searchable resolves `name` against `v`'s fields, or says why a search cannot
// match it and what finds it instead.
func searchable(v *Entity, name string) (SearchField, error) {
	p, ok := prop(v.Entity, name)
	if !ok {
		if fd := v.Descriptor().Fields().ByName(protoreflect.Name(name)); fd != nil {
			return SearchField{}, fmt.Errorf(
				"is in the message and is no column of it (the ORM maps it to none), so no row holds it to be found by")
		}
		return SearchField{}, fmt.Errorf("is no field of %s; it has %s", v.GoName(), candidates(v))
	}
	fd := p.Descriptor()
	opts, _ := proto.GetExtension(fd.Options(), pdpb.E_Field).(*pdpb.Field)
	out := SearchField{Name: name, Number: int32(fd.Number()), Personal: opts.GetPersonal()}

	if edge, ok := p.(graph.Edge); ok {
		target := edge.Target().FullName()
		return SearchField{}, fmt.Errorf(
			"is an edge to %s, a row of its own: declare `search` on %s, and it is found by its own fields",
			target, target.Name())
	}
	if opts.GetSecret() {
		// Before anything about its shape: it is refused whatever it is.
		return SearchField{}, fmt.Errorf(
			"is secret -- written and never answered with -- so it has no place in a copy an engine keeps, " +
				"and a search that matched it would say what it holds, a fragment at a time; leave it out")
	}

	switch {
	case fd.Number() == v.Key().Descriptor().Number():
		// The key, which [checkKeys] has held to `bytes id = 1` of a UUID.
		out.ID = true
		return out, nil

	case fd.IsMap():
		if !isLabels(fd) {
			return SearchField{}, fmt.Errorf(
				"is a map of %s to %s, and only a map<string, string> is matched, each entry's value under its key; "+
					"keep what is to be found as text in one",
				kindOf(fd.MapKey()), kindOf(fd.MapValue()))
		}
		out.Map = true
		return out, nil

	case fd.IsList():
		return SearchField{}, fmt.Errorf(
			"is repeated, and a search matches one value a field; keep what is to be found in a string field, " +
				"or in a map<string, string> keyed by what each value is")

	case isTimestamp(fd):
		return SearchField{}, fmt.Errorf(
			"is a time, which is compared rather than read as text; " +
				"a List filters or orders by it, and a search does not")

	case fd.Kind() == protoreflect.MessageKind || fd.Kind() == protoreflect.GroupKind:
		return SearchField{}, fmt.Errorf(
			"is a message (%s), kept whole in one column, which is what a row shows and not what it is found by; "+
				"keep what it is found by in a string field of its own beside it",
			fd.Message().FullName())

	case fd.Kind() == protoreflect.StringKind:
		// A string a oneof holds, or one with presence, is read as any other:
		// unset is empty, and empty makes no line.
		return out, nil

	case fd.Kind() == protoreflect.BytesKind:
		return SearchField{}, fmt.Errorf(
			"is bytes, which is no text a person types; of bytes only the key, `id`, is matched, as its hex digits")
	}

	return SearchField{}, fmt.Errorf(
		"is %s, which is compared rather than read as text: a List filters by it (`list: {by: [{name: %q}]}`), "+
			"and a search matches only strings, a map<string, string> and `id`",
		kindOf(fd), name)
}

// kindOf is how a refusal names what a field holds.
func kindOf(fd protoreflect.FieldDescriptor) string {
	switch fd.Kind() {
	case protoreflect.EnumKind:
		return "an enum (" + string(fd.Enum().FullName()) + ")"
	case protoreflect.MessageKind, protoreflect.GroupKind:
		return string(fd.Message().FullName())
	}
	return fd.Kind().String()
}

// candidates is what `v` could declare, for a refusal of a name it has no
// field of: `id`, then its strings and its maps of strings, in number order.
func candidates(v *Entity) string {
	vs := []string{}
	for p := range v.Props() {
		if _, edge := p.(graph.Edge); edge {
			continue
		}
		fd := p.Descriptor()
		opts, _ := proto.GetExtension(fd.Options(), pdpb.E_Field).(*pdpb.Field)
		if opts.GetSecret() {
			continue
		}
		if fd.Number() == v.Key().Descriptor().Number() || isLabels(fd) || isString(fd) {
			vs = append(vs, strconv.Quote(string(fd.Name())))
		}
	}
	if len(vs) == 0 {
		return "none a search can match"
	}
	return strings.Join(vs, ", ")
}

// checkSearchPersonal is the warning that a search declares a personal field.
//
// Not a refusal: a person is most often looked for by what they are called.
// What it changes is where the value is kept. With an engine, a document of
// the row is in its index, and that index is then a store of personal data,
// to be erased from as the row is -- which the person who declared the field
// should hear once, at the moment they did.
func checkSearchPersonal(v *Entity) []string {
	if v.Search == nil {
		return nil
	}
	names := []string{}
	for _, f := range v.Search.Fields {
		if f.Personal {
			names = append(names, f.Name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	verb := "is"
	if len(names) > 1 {
		verb = "are"
	}
	return []string{fmt.Sprintf(
		"%s: search: %s %s personal, and a search engine's index holds what a search matches: "+
			"with an engine, that index is a store of personal data, erased from as the row is",
		v.FullName(), strings.Join(names, ", "), verb)}
}

// searched is the entities that declared a search, in the order the rest of
// the generated package lists entities.
func searched(s *Schema) []*Entity {
	vs := []*Entity{}
	for _, v := range s.Sorted() {
		if v.Search != nil {
			vs = append(vs, v)
		}
	}
	return vs
}

// EmitSearch writes what a search is made of for each entity that declared one
// (`(payday.entity).search`): the table of them, `SearchNames`, and the
// document of a row, `Search<E>Doc` and the untyped `SearchDoc`.
//
// # Nothing for an app that declares nothing
//
// Not an empty table: nothing at all, and no import of `search`. What an app
// generated before the declaration existed is what it generates now, byte for
// byte, until one of its entities says it is found -- and an entity that did
// not is in neither the table nor the switch, so no document of it can be
// made by anything generated here.
//
// # The lines by number, the rest by type
//
// What a line holds is read by `search.Name.Lines`, off the message by field
// number, rather than written out here a field at a time: it is one definition
// of a line, tried in `search` against every shape, and a number is what a
// line carries anyway. What is particular to an entity is written here, where
// the entity is known: its key, the version it is at, and the tenant it is in,
// which is the one part that may have to read.
//
// # The tenant, as the trail finds it
//
// A document is in the tenant the trail files the row's writes under
// ([emitSubject]): the row itself for the tenant, none for a `global` entity,
// the edge's for one that holds its tenant directly, and for one that reaches
// it through another row, that row's -- read, as the trail reads it, by
// `left` and asked of `subject`. That read is why the functions take the
// server: one statement for each step past the first, a document. An entity
// that stamps what its path reaches (`tenanted: {stamp: ...}`) has it on the
// row, and is read off it with none: the stamp is that tenant by construction,
// since every edge on the path is immutable.
//
// A row whose first step is absent -- a nullable edge, set to nothing -- is in
// no tenant, and its document says so, `pdid.Nil`, which a query reaches only
// where it says every tenant. The trail files such a write under the actor's
// tenant instead; a document has no actor, and inventing one would put a row
// in a tenant whose wall does not narrow to it.
//
// # The version
//
// The row's version field -- `date_updated`, which every write stamps -- is
// what the `search` contract names for it. An entity with none gets the zero
// time: what orders two writes of such a row is left to whatever writes
// documents to an engine, and nothing here invents an order for it.
func EmitSearch(g *protogen.GeneratedFile, s *Schema, p Paths, root protogen.GoImportPath) {
	vs := searched(s)
	if len(vs) == 0 {
		return
	}

	for _, v := range vs {
		emitSearchName(g, s, v, p, root)
	}

	g.P("// SearchNames is what a search finds: each entity that declares")
	g.P("// `(payday.entity).search`, by the type an engine knows it as -- the one")
	g.P("// RelationNames gives it -- with the fields it is found by and the methods")
	g.P("// a row of it is read back with. An entity that declares none is not in it.")
	g.P("var SearchNames = ", pkgSearch.Ident("NewNames"), "(")
	for _, v := range vs {
		g.P("	", searchVar(v), ",")
	}
	g.P(")")
	g.P("")

	for _, v := range vs {
		emitSearchDoc(g, v, p, root)
	}

	g.P("// SearchDoc is the document of `m`, a row of an entity that declares")
	g.P("// `(payday.entity).search`, held untyped: Search<E>Doc of whichever it is.")
	g.P("// A message of an entity that declares none, or no message, is an error and")
	g.P("// no document: a row of a type SearchNames does not list is a program put")
	g.P("// together wrong, said rather than skipped.")
	g.P("//")
	g.P("// The document is made from whatever message it is given. A `personal`")
	g.P("// field it holds is in the document, and a field a read did not select or")
	g.P("// an app's own layer cleared is not: which message that is -- the row as")
	g.P("// stored, or as some caller is answered with it -- is its caller's to")
	g.P("// decide, not this function's.")
	g.P("func SearchDoc(ctx ", pkgCtx.Ident("Context"), ", s ", p.Bare.Ident("Server"), ", m ", pkgProto.Ident("Message"), ") (", pkgSearch.Ident("Doc"), ", error) {")
	g.P("	switch v := m.(type) {")
	for _, v := range vs {
		g.P("	case *", root.Ident(v.GoName()), ":")
		g.P("		return Search", v.GoName(), "Doc(ctx, s, v)")
	}
	g.P("	case nil:")
	g.P("		return ", pkgSearch.Ident("Doc"), "{}, ", pkgFmt.Ident("Errorf"), "(\"search: no message to make a document of\")")
	g.P("	}")
	g.P("")
	g.P("	return ", pkgSearch.Ident("Doc"), "{}, ", pkgFmt.Ident("Errorf"), "(\"search: %s declares no search, and has no document\", m.ProtoReflect().Descriptor().FullName())")
	g.P("}")
	g.P("")

	emitSearchServe(g, vs, p, root)
}

// emitSearchServe writes `Search`: what `ResourceService.Search` answers
// with, made from the stack an app serves.
//
// # The served stack, and nothing beside it
//
// Every row a search answers is read through `stack` -- the value the app
// registers for its entities -- by the same List or Get a caller reaches,
// with every layer the app put on it. Not the sink beneath, and not a second
// stack made for search: either would be a read path that a rule added to
// the served one is missing from, and a search would be where a caller reads
// what its List hides.
//
// The sink is found through the stack for one thing, the relations installed
// on it: the engine is asked only about the rows they let the caller read,
// which is the Guard's own `Readable` -- the one a List with no filter is
// narrowed by.
//
// # Each row as its Get answers it
//
// A List is asked with a select of every field. With none, a List loads the
// row an edge names whole where a Get answers the edge as its reference, and
// a row a search answers is the row a Get of it answers the same caller --
// the shape a caller who reads one hit back, or a Watch event, has already.
// A select of every field is exactly a Get's: every column, and each edge as
// its reference.
//
// # A function per type, written out
//
// The search itself is payday's (`resource`), which cannot name an app's
// types; what is particular to each type is how it is read, and that is
// written here, where the type is known: a page of its List, its List
// filtered by reference to some of its rows, its Get, and whether a caller's
// reads of it are narrowed by more than an engine's query can say. A type
// with no List has none of the first two, and one whose List takes no `ref`
// filter has no second.
//
// # Narrowed, by the scope on the sink
//
// An engine is asked about a type only when everything that narrows the
// caller's reads of it is in the query -- the tenants and the readable rows --
// and a type narrowed by anything else is read by its List
// (`resource.SearchType.Narrowed`). What else narrows a read is the scope
// installed on the walled sink, the one its reads and `ResourceProjector`
// are narrowed by, and it is taken apart here, per type and per call, in the
// context the policy gave the type's read, before any layer of the app's:
// payday's wall says the tenants, which are in the query (the tenant a
// document carries is the one the wall's predicate reaches, through the same
// rows for a type that reaches it through others);
// the relations' scope says the readable rows, which are too; a `bare.Scopes`
// is each of its own; and every other scope -- a set's (`pd.Grouped`), an
// app's own -- is asked for the type, and a predicate that is not nil is a
// narrowed read. A scope that wraps the wall where it cannot be seen is asked
// as any other and answers the wall's predicate, so it narrows: closed, and
// visible to its author as a type never asked of the engine. A set narrows only
// a caller `frame.NarrowSet` does not answer "every set", and the type goes to
// the engine for the rest; a document could carry its set and a query a set
// condition, by fields on `search.Doc` and `search.Kind`, and does not yet.
//
// What a layer adds to a context on the way down is the app's, and nothing up
// here sees it: a scope that narrows only on a layer's word answers "nothing"
// here and hides at the sink, under the layer, and its rows are candidates as
// a layer's are -- the guide's documented limit, and why a scope decides from
// the caller's frame. Carrying a witness of what the sink was asked back up
// through the context, with a probing read of each type through the whole
// stack, was rejected: a read per type per search, and a relationship
// engine's Lister asked twice, for a scope written against what a scope is.
func emitSearchServe(g *protogen.GeneratedFile, vs []*Entity, p Paths, root protogen.GoImportPath) {
	g.P("// Search is what ResourceService.Search answers with: the types SearchNames")
	g.P("// lists, each read through `stack` -- the stack this app serves, every layer")
	g.P("// on it -- as the caller, by its List, or its Get where it has none. Each")
	g.P("// type is held to `guard` first, the method it is read by, as the resource")
	g.P("// stream holds a subscriber; build it from the configuration the")
	g.P("// interceptors are built from, `config.ServerConfig.Guard`, told the")
	g.P("// public set the authentication interceptor is given (`Guard.Public`).")
	g.P("//")
	g.P("// With `engine` nil a search reads each type's List and matches what it")
	g.P("// answers. With one, the engine is asked for candidates, narrowed to the")
	g.P("// tenants and the rows the caller may read, and each is read back here.")
	g.P("//")
	g.P("// `stack` must stand on a Sink: the relations installed on it")
	g.P("// (WithRelations) are what an engine's query is narrowed by.")
	g.P("//")
	g.P("//	guard := c.Server.Guard(policy)")
	g.P("//	guard.Public = public // what auth.Interceptor is given")
	g.P("//	searching, err := pd.Search(stack, guard, nil)")
	g.P("//	resources, err := pd.Resources(w, walled.ResourceProjector(guard), resource.WithGuard(guard), resource.WithSearch(searching))")
	g.P("func Search(stack ", root.Ident("Server"), ", guard ", pkgResource.Ident("Guard"), ", engine ", pkgSearch.Ident("Engine"), ") (", pkgResource.Ident("Searching"), ", error) {")
	g.P("	walled, ok := ", root.Ident("Find"), "[Sink](stack)")
	g.P("	if !ok {")
	g.P("		return ", pkgResource.Ident("Searching"), "{}, ", pkgErrors.Ident("New"), "(\"search: the stack stands on no pd.Sink that can be found, and the relations installed on it are what a search is narrowed by: every layer must have a Next (embed app.Overlay), and the stack must stand on a pd.Sink value\")")
	g.P("	}")
	g.P("	scope := walled.Server.Store.Scope")
	g.P("	x := ", pkgResource.Ident("Searching"), "{Names: SearchNames, Guard: guard, Engine: engine, Types: map[string]", pkgResource.Ident("SearchType"), "{")
	for _, v := range vs {
		e := v.GoName()
		g.P("		", searchVar(v), ".Type: {")
		if v.IsGlobal {
			g.P("			Global: true,")
		}
		if v.List != nil {
			g.P("			List: func(ctx ", pkgCtx.Ident("Context"), ", after string) ([]", pkgProto.Ident("Message"), ", string, error) {")
			g.P("				res, err := stack.", e, "().List(ctx, ", root.Ident(e+"ListRequest_builder"), "{Size: ", e, "PageLimit, After: after, Select: ", root.Ident(e+"Select_builder"), "{All: ", pkgProto.Ident("Bool"), "(true)}.Build()}.Build())")
			g.P("				if err != nil {")
			g.P("					return nil, \"\", err")
			g.P("				}")
			g.P("				rows := make([]", pkgProto.Ident("Message"), ", len(res.GetItems()))")
			g.P("				for i, v := range res.GetItems() {")
			g.P("					rows[i] = v")
			g.P("				}")
			g.P("				return rows, res.GetNext(), nil")
			g.P("			},")
			if listsByRef(v) {
				g.P("			ListRefs: func(ctx ", pkgCtx.Ident("Context"), ", ids []", pkgPdid.Ident("Id"), ") ([]", pkgProto.Ident("Message"), ", error) {")
				g.P("				fs := make([]*", root.Ident(e+"Filter"), ", len(ids))")
				g.P("				for i, id := range ids {")
				g.P("					fs[i] = ", root.Ident(e+"Filter_builder"), "{Ref: ", root.Ident(e+"Ref_builder"), "{Id: id.Bytes()}.Build()}.Build()")
				g.P("				}")
				g.P("				rows := []", pkgProto.Ident("Message"), "{}")
				g.P("				for v, err := range ", pkgPage.Ident("All"), "(ctx, stack.", e, "().List, ", root.Ident(e+"ListRequest_builder"), "{Filters: fs, Size: ", e, "PageLimit, Select: ", root.Ident(e+"Select_builder"), "{All: ", pkgProto.Ident("Bool"), "(true)}.Build()}.Build()) {")
				g.P("					if err != nil {")
				g.P("						return nil, err")
				g.P("					}")
				g.P("					rows = append(rows, v)")
				g.P("				}")
				g.P("				return rows, nil")
				g.P("			},")
			}
		}
		g.P("			Narrowed: func(ctx ", pkgCtx.Ident("Context"), ") (bool, error) {")
		g.P("				return searchNarrows(scope, func(s ", p.Bare.Ident("Scope"), ") (bool, error) {")
		g.P("					p, err := s.", e, "Scope(ctx)")
		g.P("					return p != nil, err")
		g.P("				})")
		g.P("			},")
		if v.Rpcs().HasGet() {
			g.P("			Get: func(ctx ", pkgCtx.Ident("Context"), ", id ", pkgPdid.Ident("Id"), ") (", pkgProto.Ident("Message"), ", error) {")
			g.P("				v, err := stack.", e, "().Get(ctx, ", root.Ident(e+"GetRequest_builder"), "{Ref: ", root.Ident(e+"Ref_builder"), "{Id: id.Bytes()}.Build()}.Build())")
			g.P("				if err != nil {")
			g.P("					return nil, err")
			g.P("				}")
			g.P("				return v, nil")
			g.P("			},")
		}
		g.P("		},")
	}
	g.P("	}}")
	g.P("	if walled.relations != nil {")
	g.P("		x.Readable = walled.relations.Readable")
	g.P("	}")
	g.P("	return x, nil")
	g.P("}")
	g.P("")

	g.P("// searchNarrows answers whether `s`, the scope installed on the sink, narrows")
	g.P("// a read of one type by more than an engine's query says: `ask` asks a scope")
	g.P("// for that type, in the context the policy gave the read, before any layer")
	g.P("// of the app's -- so a scope decides from the caller's frame, and one that")
	g.P("// narrows only on a layer's word answers nothing here. The wall says the")
	g.P("// tenants and the relations' scope the readable rows, both in the query; a")
	g.P("// bare.Scopes is each of its own; any other scope is asked, and narrows")
	g.P("// where it answers a predicate. A set's scope narrows a caller held to some")
	g.P("// sets: a document does not carry its set, and a query has no set")
	g.P("// condition, yet.")
	g.P("func searchNarrows(s ", p.Bare.Ident("Scope"), ", ask func(", p.Bare.Ident("Scope"), ") (bool, error)) (bool, error) {")
	g.P("	switch v := s.(type) {")
	g.P("	case nil, wall, relationsScope:")
	g.P("		return false, nil")
	g.P("	case ", p.Bare.Ident("Scopes"), ":")
	g.P("		for _, s := range v {")
	g.P("			narrows, err := searchNarrows(s, ask)")
	g.P("			if err != nil || narrows {")
	g.P("				return narrows, err")
	g.P("			}")
	g.P("		}")
	g.P("		return false, nil")
	g.P("	}")
	g.P("	return ask(s)")
	g.P("}")
	g.P("")
}

const pkgPage = protogen.GoImportPath("github.com/lesomnus/payday/page")

// searchVar is the name of the variable holding `v`'s entry of the table.
func searchVar(v *Entity) string { return "search" + v.GoName() + "Name" }

// emitSearchName writes `v`'s entry of `SearchNames`, as a variable of its own
// so that `Search<E>Doc` reads the entry without looking it up.
func emitSearchName(g *protogen.GeneratedFile, s *Schema, v *Entity, p Paths, root protogen.GoImportPath) {
	g.P("// ", searchVar(v), " is ", v.GoName(), "'s entry of SearchNames.")
	g.P("var ", searchVar(v), " = ", pkgSearch.Ident("Name"), "{")
	g.P("	Type:   ", p.EntPkg(v).Ident("Table"), ",")
	g.P("	Entity: ", strconv.Quote(string(v.FullName())), ",")
	g.P("	Domain: ", v.GoName(), "Domain,")
	g.P("	Tenant: ", strconv.Quote(searchTenant(s, v)), ",")
	g.P("	Fields: []", pkgSearch.Ident("Field"), "{")
	for _, f := range v.Search.Fields {
		var more string
		if f.Map {
			more += ", Map: true"
		}
		if f.ID {
			more += ", ID: true"
		}
		g.P("		{Number: ", f.Number, ", Name: ", strconv.Quote(f.Name), more, "},")
	}
	g.P("	},")
	if v.List != nil {
		g.P("	List: ", root.Ident(v.GoName()+"Service_List_FullMethodName"), ",")
		if listsByRef(v) {
			g.P("	ListByRef: true,")
		}
		g.P("	ListFilters: ", v.GoName(), "FilterLimit,")
	}
	if v.Rpcs().HasGet() {
		g.P("	Get: ", root.Ident(v.GoName()+"Service_Get_FullMethodName"), ",")
	}
	g.P("}")
	g.P("")
}

// searchTenant is how the tenant of a document of `v` is found, as
// `search.Name.Tenant` says it -- the way [emitSearchDoc] reads it -- by
// numbers and domains, so that a field or an entity renamed leaves it as it is
// and a path that reaches the tenant another way does not:
//
//   - `self`: the row is a tenant.
//   - `none`: `global`, in no tenant.
//   - `stamp N via P`: the column at N holds what the path P reaches.
//   - `column N`: the column at N holds the tenant.
//   - `via P`: the path P of edges reaches it, each step `N>D`, the edge's
//     number and the domain of the entity it reaches.
func searchTenant(s *Schema, v *Entity) string {
	number := func(e graph.Entity, name string) int {
		for f := range e.Props() {
			if f.Name() == name {
				return int(f.Number())
			}
		}
		return 0
	}
	path := func() string {
		steps := []string{}
		var at graph.Entity = v.Entity
		for _, name := range v.Via {
			e, ok := edge(at, name)
			if !ok {
				return "?"
			}
			d := 0
			for _, w := range s.Entities {
				if w.FullName() == e.Target().FullName() {
					d = int(w.Domain)
				}
			}
			steps = append(steps, fmt.Sprintf("%d>%d", e.Number(), d))
			at = e.Target()
		}
		return strings.Join(steps, ".")
	}

	switch {
	case v.IsTenant:
		return "self"
	case v.IsGlobal:
		return "none"
	case v.Stamp != "":
		return fmt.Sprintf("stamp %d via %s", number(v.Entity, v.Stamp), path())
	case len(v.Columns) == 1:
		return fmt.Sprintf("column %d", number(v.Entity, v.Columns[0]))
	}
	return "via " + path()
}

// emitSearchDoc writes `Search<E>Doc`; see [EmitSearch] for what it reads and
// why.
func emitSearchDoc(g *protogen.GeneratedFile, v *Entity, p Paths, root protogen.GoImportPath) {
	name := v.GoName()
	fail := func(what string) {
		g.P("	if err != nil {")
		g.P("		return ", pkgSearch.Ident("Doc"), "{}, ", pkgFmt.Ident("Errorf"), "(\"search: ", what, " of a ", name, ": %w\", err)")
		g.P("	}")
	}

	g.P("// Search", name, "Doc is the document of `v`, a row of ", name, ": a line for each")
	g.P("// value of a field it declares it is found by, in the tenant it is in.")
	switch {
	case v.IsTenant:
		g.P("// A tenant is in itself.")
	case v.IsGlobal:
		g.P("// It is in no tenant, `pdid.Nil`, being `global`.")
	case v.Stamp != "":
		g.P("// Its tenant is read off its `", v.Stamp, "`, which is what `", strings.Join(v.Via, "."), "` reaches.")
	case len(v.Columns) == 1:
		g.P("// Its tenant is its `", v.Columns[0], "`.")
	case len(v.Via) == 1:
		g.P("// Its tenant is its `", v.Via[0], "`'s, and none when it names none.")
	default:
		g.P("// Its tenant is the one its `", v.Via[0], "` is in, which is read through `s`, a")
		g.P("// statement for each step of `", strings.Join(v.Via, "."), "` past the first; none when")
		g.P("// it names no `", v.Via[0], "`.")
	}
	g.P("//")
	g.P("// The document is made from whatever message it is given; see SearchDoc.")
	g.P("func Search", name, "Doc(ctx ", pkgCtx.Ident("Context"), ", s ", p.Bare.Ident("Server"), ", v *", root.Ident(name), ") (", pkgSearch.Ident("Doc"), ", error) {")
	g.P("	id, err := ", pkgPdid.Ident("From"), "(v.GetId())")
	fail("the key")
	g.P("	lines, err := ", searchVar(v), ".Lines(v)")
	g.P("	if err != nil {")
	g.P("		return ", pkgSearch.Ident("Doc"), "{}, err")
	g.P("	}")
	g.P("")

	switch {
	case v.IsTenant:
		g.P("	tenant := id")
	case v.IsGlobal:
		g.P("	tenant := ", pkgPdid.Ident("Nil"))
	case v.Stamp != "":
		g.P("	tenant := ", pkgPdid.Ident("Nil"))
		g.P("	if b := v.", v.get("", v.Stamp), "(); len(b) > 0 {")
		g.P("		tenant, err = ", pkgPdid.Ident("From"), "(b)")
		fail("the tenant")
		g.P("	}")
	case len(v.Columns) == 1:
		g.P("	tenant := ", pkgPdid.Ident("Nil"))
		g.P("	if b := v.", v.get("", v.Columns[0]), "(); len(b) > 0 {")
		g.P("		tenant, err = ", pkgPdid.Ident("From"), "(b)")
		fail("the tenant")
		g.P("	}")
	case len(v.Via) == 1:
		g.P("	tenant := ", pkgPdid.Ident("Nil"))
		g.P("	if v.", v.has("", v.Via[0]), "() {")
		g.P("		tenant, err = ", pkgPdid.Ident("From"), "(v.", v.get("", v.Via[0]), "().GetId())")
		fail("the tenant")
		g.P("	}")
	default:
		g.P("	tenant := ", pkgPdid.Ident("Nil"))
		g.P("	if v.", v.has("", v.Via[0]), "() {")
		g.P("		up, err := ", pkgPdid.Ident("From"), "(v.", v.get("", v.Via[0]), "().GetId())")
		fail("the " + v.Via[0])
		g.P("		parent, err := left(ctx, s, up, nil)")
		fail("the " + v.Via[0])
		g.P("		k, _, err := subject(ctx, s, up, parent, false)")
		fail("the tenant")
		g.P("		tenant = ", pkgPdid.Ident("Id"), "(k)")
		g.P("	}")
	}
	g.P("")

	g.P("	d := ", pkgSearch.Ident("Doc"), "{Type: ", searchVar(v), ".Type, ID: id, Tenant: tenant, Lines: lines}")
	if v.HasVersionField() {
		version := v.GetVersionField().Name()
		g.P("	if v.", v.has("", version), "() {")
		g.P("		d.Version = v.", v.get("", version), "().AsTime()")
		g.P("	}")
	} else {
		g.P("	// No version field: the zero time, and no order invented for two writes")
		g.P("	// of this row. Whatever writes documents to an engine decides one.")
	}
	g.P("	return d, nil")
	g.P("}")
	g.P("")
}
