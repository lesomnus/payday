package pdgen

import (
	"google.golang.org/protobuf/compiler/protogen"
)

var pkgIter = protogen.GoImportPath("iter")

// assetColumn is a column that holds a file a row refers to: a field of an
// entity that is a `payday.Asset`.
type assetColumn struct {
	v    *Entity
	name string
}

// assetColumns is every column of the schema that holds a file, claimed or
// stamped: the claimed ones are what a request writes, and a stamped one is
// what an app's own layer writes having claimed it itself -- a file the row
// refers to all the same.
func (s *Schema) assetColumns() []assetColumn {
	var vs []assetColumn
	for _, v := range s.Sorted() {
		for _, name := range v.assets {
			vs = append(vs, assetColumn{v: v, name: name})
		}
	}

	return vs
}

// AssetColumns is every column of the schema that holds a file, as
// `<entity>.<field>` by the entity's full name: what `pd doctor` asks the
// wiring of the files' pass about.
func (s *Schema) AssetColumns() []string {
	vs := []string{}
	for _, c := range s.assetColumns() {
		vs = append(vs, string(c.v.FullName())+"."+c.name)
	}

	return vs
}

// EmitAssets writes what the files' pass reads of the rows (payday#416): the
// table of every column that holds a file, the read of each, `AssetRefs` that
// reads them all, the loop that compares them with the store
// (`AssetSweeping`), and the erasure of a tenant's files now that asks the
// rows first (`AssetErase`).
//
// # Every package has them
//
// A schema with no file has an empty table and the same functions, so one
// `serve.go` serves every app: the loop it builds for a schema with none --
// and no references the app keeps elsewhere -- sweeps the inboxes and
// compares nothing. Comparing against no columns would be every file an app's
// own RPC claimed into a column payday does not know about, moved for nothing
// referring to it.
//
// # The read, column by column
//
// One column of one table at a time, beside the key, by keyset pages: what
// the comparison costs is a column of each row and not the row, so a row's
// other message columns are never decoded for it. Keyset and not OFFSET,
// because a page after a write is read from where the last one ended and
// not from a count the write shifted. Below the wall and with nothing taken
// out of it: every row there is, whoever's, and a row erased by a stamp is a
// row that may come back, holding its file.
//
// Rather than one statement over every table -- a UNION of the columns --
// which would have to be written for each dialect's JSON, while each read
// here is ent's own and decoded by ent the way a Get decodes the row.
func EmitAssets(g *protogen.GeneratedFile, s *Schema, p Paths) {
	cols := s.assetColumns()
	ref := pkgAsset.Ident("Ref")
	seq := pkgIter.Ident("Seq2")

	g.P("// assetPage is how many rows a read of a column of files takes at a time.")
	g.P("const assetPage = 1000")
	g.P("")
	g.P("// assetColumn is a column of this app's that holds a file a row refers to: a")
	g.P("// field of an entity that is a `payday.Asset`, claimed by the gate as a write")
	g.P("// sets it or stamped by the app's own layer. `read` yields what each row of")
	g.P("// it refers to ([asset.RefOf]), or answers false once `yield` has.")
	g.P("type assetColumn struct {")
	g.P("	Table, Column string")
	g.P("")
	g.P("	read func(ctx ", pkgCtx.Ident("Context"), ", db *", p.Ent.Ident("Client"), ", yield func(", ref, ", error) bool) bool")
	g.P("}")
	g.P("")
	g.P("// assetColumns is every column of this app's that holds a file: what the")
	g.P("// files' pass reads to know what the rows refer to ([AssetRefs]).")
	g.P("var assetColumns = []assetColumn{")
	for _, c := range cols {
		entPkg := p.EntPkg(c.v)
		g.P("	{Table: ", entPkg.Ident("Table"), ", Column: ", entPkg.Ident("Field"+pascal(c.name)), ", read: assetRefs", c.v.GoName(), pascal(c.name), "},")
	}
	g.P("}")
	g.P("")

	for _, c := range cols {
		e := c.v.GoName()
		entPkg := p.EntPkg(c.v)
		f := pascal(c.name)

		g.P("// assetRefs", e, f, " yields the file each row of ", c.v.Name, " refers to")
		g.P("// by `", c.name, "`: every row, erased by a stamp or not, and nobody's wall")
		g.P("// around them.")
		g.P("func assetRefs", e, f, "(ctx ", pkgCtx.Ident("Context"), ", db *", p.Ent.Ident("Client"), ", yield func(", ref, ", error) bool) bool {")
		g.P("	var after ", pkgUuid.Ident("UUID"))
		g.P("	for {")
		g.P("		vs, err := db.", e, ".Query().")
		g.P("			Where(", entPkg.Ident("IdGT"), "(after)).")
		g.P("			Order(", entPkg.Ident("ById"), "()).")
		g.P("			Limit(assetPage).")
		g.P("			Select(", entPkg.Ident("FieldId"), ", ", entPkg.Ident("Field"+f), ").")
		g.P("			All(ctx)")
		g.P("		if err != nil {")
		g.P("			yield(", ref, "{}, ", pkgFmt.Ident("Errorf"), "(\"%s.%s: %w\", ", entPkg.Ident("Table"), ", ", entPkg.Ident("Field"+f), ", err))")
		g.P("			return false")
		g.P("		}")
		g.P("		for _, v := range vs {")
		g.P("			if !assetRefOf(v.", f, ", yield) {")
		g.P("				return false")
		g.P("			}")
		g.P("		}")
		g.P("		if len(vs) < assetPage {")
		g.P("			return true")
		g.P("		}")
		g.P("		after = vs[len(vs)-1].Id")
		g.P("	}")
		g.P("}")
		g.P("")
	}

	g.P("// assetRefOf yields what the stored `a` refers to, if anything. A `ref` this")
	g.P("// server did not write is yielded with no tenant, and the comparison keeps")
	g.P("// its digest in every tenant ([asset.Ref]).")
	g.P("func assetRefOf(a *", pkgPdpb.Ident("Asset"), ", yield func(", ref, ", error) bool) bool {")
	g.P("	r, ok, err := ", pkgAsset.Ident("RefOf"), "(a)")
	g.P("	if !ok && err == nil {")
	g.P("		return true")
	g.P("	}")
	g.P("")
	g.P("	return yield(r, nil)")
	g.P("}")
	g.P("")

	g.P("// AssetRefs is every file a row of this app refers to, by the columns that")
	g.P("// are a `payday.Asset` ([assetColumns]): a tenant and a digest for each row")
	g.P("// that holds one, as often as rows hold it. Read on `db` below the wall --")
	g.P("// every tenant's rows, and a row erased by a stamp with them -- a column at a")
	g.P("// time, a page at a time. A read that fails is yielded, and is the end.")
	g.P("//")
	g.P("// What the history of a row (`past`) and the trail hold is not here: a file")
	g.P("// is the rows' while a row holds it, and what a row was is no reason to keep")
	g.P("// what it was.")
	g.P("func AssetRefs(ctx ", pkgCtx.Ident("Context"), ", db *", p.Ent.Ident("Client"), ") ", seq, "[", ref, ", error] {")
	g.P("	return func(yield func(", ref, ", error) bool) {")
	g.P("		for _, c := range assetColumns {")
	g.P("			if !c.read(ctx, db, yield) {")
	g.P("				return")
	g.P("			}")
	g.P("		}")
	g.P("	}")
	g.P("}")
	g.P("")

	g.P("// AssetOption is what [AssetSweeping] and [AssetErase] are told.")
	g.P("type AssetOption func(*assetOptions)")
	g.P("")
	g.P("type assetOptions struct {")
	g.P("	also []func(", pkgCtx.Ident("Context"), ") ", seq, "[", ref, ", error]")
	g.P("}")
	g.P("")
	g.P("// AssetsReferredBy is files referred to from somewhere the schema's columns")
	g.P("// do not say: a digest an app keeps in a column of its own, claimed by an")
	g.P("// RPC of its own. What `refs` yields is held as a row's file is. A sequence")
	g.P("// that fails is a pass that moves nothing.")
	g.P("//")
	g.P("// Said, it makes the loop compare even for a schema with no column that is a")
	g.P("// file: what it yields is then all there is.")
	g.P("func AssetsReferredBy(refs func(", pkgCtx.Ident("Context"), ") ", seq, "[", ref, ", error]) AssetOption {")
	g.P("	return func(o *assetOptions) { o.also = append(o.also, refs) }")
	g.P("}")
	g.P("")
	g.P("// refs is what a pass reads of what the rows refer to, and nil when there is")
	g.P("// nothing to read: no column of the schema's, and nothing the app said.")
	g.P("func (o assetOptions) refs(db *", p.Ent.Ident("Client"), ") func(", pkgCtx.Ident("Context"), ") ", seq, "[", ref, ", error] {")
	g.P("	if len(assetColumns) == 0 && len(o.also) == 0 {")
	g.P("		return nil")
	g.P("	}")
	g.P("")
	g.P("	return func(ctx ", pkgCtx.Ident("Context"), ") ", seq, "[", ref, ", error] {")
	g.P("		return func(yield func(", ref, ", error) bool) {")
	g.P("			for r, err := range AssetRefs(ctx, db) {")
	g.P("				if !yield(r, err) || err != nil {")
	g.P("					return")
	g.P("				}")
	g.P("			}")
	g.P("			for _, also := range o.also {")
	g.P("				for r, err := range also(ctx) {")
	g.P("					if !yield(r, err) || err != nil {")
	g.P("						return")
	g.P("					}")
	g.P("				}")
	g.P("			}")
	g.P("		}")
	g.P("	}")
	g.P("}")
	g.P("")
	g.P("func assetOptionsOf(opts []AssetOption) assetOptions {")
	g.P("	var o assetOptions")
	g.P("	for _, f := range opts {")
	g.P("		f(&o)")
	g.P("	}")
	g.P("")
	g.P("	return o")
	g.P("}")
	g.P("")

	g.P("// AssetSweeping is the loop that keeps the files of `store` to what the rows")
	g.P("// refer to (payday#416), every `every`, as `payday.asset` under the lease:")
	g.P("// each pass reads what the rows refer to ([AssetRefs]), moves what a tenant")
	g.P("// holds and nothing refers to into its inbox once it was last claimed a hold")
	g.P("// ago, links back what a row refers to that it finds there, and sweeps the")
	g.P("// inboxes ([asset.Store.Tidy]). It takes the place of `asset.Sweeping`.")
	g.P("//")
	g.P("// With no column that is a file and nothing said by [AssetsReferredBy], it")
	g.P("// only sweeps the inboxes: what such an app's own RPCs claimed is referred to")
	g.P("// from where this cannot read.")
	g.P("func AssetSweeping(db *", p.Ent.Ident("Client"), ", store *", pkgAsset.Ident("Store"), ", every ", pkgTime.Ident("Duration"), ", opts ...AssetOption) ", pkgSpin.Ident("Spinner"), " {")
	g.P("	return ", pkgAsset.Ident("Tidying"), "(store, every, assetOptionsOf(opts).refs(db))")
	g.P("}")
	g.P("")
	g.P("// AssetTidy is one pass of [AssetSweeping]'s loop, now, and what it did: for")
	g.P("// a test, or a command an operator runs.")
	g.P("func AssetTidy(ctx ", pkgCtx.Ident("Context"), ", db *", p.Ent.Ident("Client"), ", store *", pkgAsset.Ident("Store"), ", opts ...AssetOption) (", pkgAsset.Ident("Tidied"), ", error) {")
	g.P("	var refs ", seq, "[", ref, ", error]")
	g.P("	if read := assetOptionsOf(opts).refs(db); read != nil {")
	g.P("		refs = read(ctx)")
	g.P("	}")
	g.P("")
	g.P("	return store.Tidy(ctx, refs)")
	g.P("}")
	g.P("")

	g.P("// AssetErase erases the files `digests` of `tenant` now, from its namespace")
	g.P("// and its inbox ([asset.Store.Erase]), except those a row still refers to")
	g.P("// -- a row of `tenant`'s, or a `ref` whose tenant cannot be read, or what")
	g.P("// [AssetsReferredBy] says -- which it passes over. It answers which it")
	g.P("// erased and which it kept. What an app that forgets a person calls, after")
	g.P("// erasing or emptying the rows that held the person's files.")
	g.P("//")
	g.P("// It reads every row's file to know ([AssetRefs]), as a pass does. A row")
	g.P("// written while it runs that refers to one of `digests` may be left")
	g.P("// referring to a file it erased: a forgetting is for files nobody is about")
	g.P("// to write again.")
	g.P("func AssetErase(ctx ", pkgCtx.Ident("Context"), ", db *", p.Ent.Ident("Client"), ", store *", pkgAsset.Ident("Store"), ", tenant ", pkgPdid.Ident("Id"),
		", digests []string, opts ...AssetOption) (erased, kept []string, err error) {")
	g.P("	if store == nil {")
	g.P("		return nil, nil, ", pkgErrors.Ident("New"), "(\"this server keeps no files: it was given no store\")")
	g.P("	}")
	g.P("")
	g.P("	held := map[string]bool{}")
	g.P("	if refs := assetOptionsOf(opts).refs(db); refs != nil {")
	g.P("		for r, err := range refs(ctx) {")
	g.P("			if err != nil {")
	g.P("				return nil, nil, err")
	g.P("			}")
	g.P("			if r.Tenant == tenant || r.Tenant.IsZero() {")
	g.P("				held[r.Digest] = true")
	g.P("			}")
	g.P("		}")
	g.P("	}")
	g.P("")
	g.P("	for _, d := range digests {")
	g.P("		if held[d] {")
	g.P("			kept = append(kept, d)")
	g.P("		} else {")
	g.P("			erased = append(erased, d)")
	g.P("		}")
	g.P("	}")
	g.P("	if err := store.Erase(ctx, tenant, erased...); err != nil {")
	g.P("		return nil, nil, err")
	g.P("	}")
	g.P("")
	g.P("	return erased, kept, nil")
	g.P("}")
	g.P("")
}
