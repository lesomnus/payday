package pdgen

import (
	"fmt"
	"strconv"

	"google.golang.org/protobuf/compiler/protogen"
	"google.golang.org/protobuf/proto"

	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/schema"
)

// SearchQueue is what an app declared of its search queue (payday#379): that
// payday's `SearchStale` is among its entities, and the domain it takes.
//
//	option (payday.app) = {search: {queue: 44}};
//
// It is nil for an app that declared none, which is every app until it does --
// an app that declares a search and no queue included.
type SearchQueue struct {
	Domain uint8

	// At is the file that declared it, as the schema names it, for a refusal
	// to point at.
	At string
}

// CheckSearchQueue refuses a number the queue cannot be given: none, one that
// does not fit, one that is payday's, and one `app` gives the past, the
// notifications, payday's Archived and Access or the copy of entitlements --
// `app` being what the app declares of those, wherever it declares them.
//
// The one rule, asked by the two readers [CheckEntitlements] is asked by, for
// its reason: `pd gen` writes the queue at this number before anything is
// compiled, and [Read] holds the compiled schema to it. Whether an entity of
// the app's own holds it, and whether any declares a search for the queue to
// hold lines of, is the whole schema's to say, and [Read] says it.
func CheckSearchQueue(q *pdpb.Search, app *pdpb.App) error {
	if q == nil {
		return nil
	}

	switch n := q.GetQueue(); {
	case n == 0:
		return fmt.Errorf(
			"search: says no `queue:`, and an entity's domain is what every identifier of it carries; "+
				"say one in %d..%d -- `search: {queue: 44}`", AppDomainMin, AppDomainMax)
	case n > 255:
		return fmt.Errorf("search: queue: %d does not fit in the one byte an identifier carries; it must be %d..%d",
			n, AppDomainMin, AppDomainMax)
	case n < AppDomainMin || n > AppDomainMax:
		return fmt.Errorf(
			"search: queue: %d is payday's: it numbers what every app has from 1 up and from 255 down, "+
				"and keeps 1..%d and %d..255 for that. The queue is numbered like the app's own entities, %d..%d",
			n, AppDomainMin-1, AppDomainMax+1, AppDomainMin, AppDomainMax)
	}

	for _, held := range []struct {
		name string
		n    uint32
	}{
		{"past.event", app.GetPast().GetEvent()},
		{"past.fact", app.GetPast().GetFact()},
		{"notify.notification", app.GetNotify().GetNotification()},
		{"notify.receipt", app.GetNotify().GetReceipt()},
		{"domains.archived", app.GetDomains().GetArchived()},
		{"domains.access", app.GetDomains().GetAccess()},
		{"entitlements.domain", app.GetEntitlements().GetDomain()},
	} {
		if held.n == q.GetQueue() {
			return fmt.Errorf(
				"search: queue: %d is what `%s` gives, and a domain is one entity's: an identifier that "+
					"could be either is one that says nothing. Give the queue a number nothing holds",
				q.GetQueue(), held.name)
		}
	}

	return nil
}

// entitlementsProto is what the schema declared of its entitlements, as the
// option says it, for a declaration read after it to be held to.
func entitlementsProto(e *Entitlements) *pdpb.Entitlements {
	if e == nil {
		return nil
	}
	return pdpb.Entitlements_builder{Domain: uint32(e.Domain)}.Build()
}

// readSearchQueue is what the schema's own files declare of the queue, and nil
// when none does: read off the compiled option, for the reason [readPast] is.
// `held` is what the same schema declares of the past, the notifications,
// payday's numbered entities and the entitlements, whose numbers the queue may
// not take.
func readSearchQueue(files []*protogen.File, held *pdpb.App) (*SearchQueue, error) {
	var v *SearchQueue
	for _, f := range files {
		if !f.Generate {
			continue
		}

		a, _ := proto.GetExtension(f.Desc.Options(), pdpb.E_App).(*pdpb.App)
		if !a.HasSearch() {
			continue
		}
		if v != nil {
			return nil, fmt.Errorf(
				"%s and %s both declare a search queue; it is said once, in the file that says the package is the app's",
				v.At, f.Desc.Path())
		}
		if err := CheckSearchQueue(a.GetSearch(), held); err != nil {
			return nil, fmt.Errorf("%s: %w", f.Desc.Path(), err)
		}

		v = &SearchQueue{Domain: uint8(a.GetSearch().GetQueue()), At: f.Desc.Path()}
	}

	return v, nil
}

// checkSearchQueue refuses a queue that is not what the schema declared -- one
// with no declaration behind it, one at a number other than the one declared,
// and a declared number another entity holds, as [Schema.checkEntitlements]
// does -- and a queue in a schema where no entity declares a search, which
// would be a table, a recorder and a statement in every write's transaction
// for lines nothing could ever be written of.
func (s *Schema) checkSearchQueue() error {
	features, err := schema.Features()
	if err != nil {
		return err
	}

	for _, v := range s.Entities {
		if features[v.Own] != schema.DirSearch {
			continue
		}

		switch {
		case s.SearchQueue == nil:
			return fmt.Errorf(
				"%s is payday's %s, which is copied into an app that declares a search queue, and this one "+
					"declares none. `pd gen` takes the queue out when the declaration goes; declare it again "+
					"if it is still wanted:\n\n"+
					"    option (payday.app) = {search: {queue: %d}};",
				v.FullName(), v.Own, v.Domain)

		case v.Domain != s.SearchQueue.Domain:
			return fmt.Errorf(
				"%s says domain %d, and %s declares %d for it. The queue is numbered from the declaration "+
					"by `pd gen`, so one that says otherwise was not written by it: run `pd gen`, which writes it again",
				v.FullName(), v.Domain, s.SearchQueue.At, s.SearchQueue.Domain)
		}
	}
	if s.SearchQueue == nil {
		return nil
	}

	for _, v := range s.Entities {
		if features[v.Own] == schema.DirSearch || v.Domain != s.SearchQueue.Domain {
			continue
		}

		return fmt.Errorf(
			"%s declares domain %d, and %s gives it to the search queue; a domain is one entity's, "+
				"so an old identifier would start lying about what it named. Give the queue a number nothing holds",
			v.FullName(), v.Domain, s.SearchQueue.At)
	}

	if len(searched(s)) == 0 {
		return fmt.Errorf(
			"%s declares a search queue, and no entity declares a search, so nothing would ever be queued. "+
				"Say what an entity is found by,\n\n"+
				"    option (payday.entity) = {... search: {fields: [\"alias\", \"name\"]}};\n\n"+
				"or take `search: {queue: %d}` out of `option (payday.app)`: a search with no engine needs no queue",
			s.SearchQueue.At, s.SearchQueue.Domain)
	}

	return nil
}

// queued answers whether the app keeps a search queue: declared, copied, and
// of entities that declare a search -- which [Read] has refused anything short
// of, so this is the declaration, asked where it is the generated code that
// depends on it.
func queued(s *Schema) bool {
	return s.SearchQueue != nil && s.Has(pdpb.Own_OWN_SEARCH_STALE) && len(searched(s)) > 0
}

// searchStaleRows is how many lines one statement writes, or takes out: five
// columns each, well inside the parameters a statement may carry on SQLite
// and on PostgreSQL, and few enough that a tenant restored whole is a handful
// of statements rather than one too large to send.
const searchStaleRows = 1000

// EmitSearchQueue writes an app's search queue (payday#379): `SearchRecorder`,
// which puts a line on it in the transaction of each write of a searched
// entity; `SearchTenantErased` and `SearchTenantRestored`, a line about a
// whole tenant; and `SearchQueue`, what takes them and keeps the line a
// server built with no engine says so on (`search.Unkept`). [emitRecord] adds
// the lines of `Record` and `RecordErased`. Nothing at all for an app that keeps
// no queue, so what it generated before is what it generates now.
//
// # Only with an engine
//
// Every function that writes a line is handed the trail's `audit.Contents`
// and writes one only when its `Search` says the deployment has an engine. A
// queue nothing drains grows by a line for every write, for as long as the
// deployment runs, and a deployment with no engine is most of them -- every
// sandbox and dev server. One value says it for every path, the servers'
// writes and those beneath them alike, because the paths disagreeing is an
// index that silently misses whatever came the other way.
//
// # Which row, by its type
//
// A line names the row by the type its document is of -- `search.Name.Type`,
// its table -- and its key, and holds nothing else of it: the document is made
// again from the row as it is when the line is taken. A write of an entity
// that declares no search is no line, and neither is a write of the queue
// itself, which no server makes and so no recorder hears.
func EmitSearchQueue(g *protogen.GeneratedFile, s *Schema, p Paths, root protogen.GoImportPath) {
	if !queued(s) {
		return
	}

	v := s.Own(pdpb.Own_OWN_SEARCH_STALE)
	e := v.GoName()
	ep := p.EntPkg(v)
	vs := searched(s)
	ctx, id, contents := pkgCtx.Ident("Context"), pkgPdid.Ident("Id"), pkgAudit.Ident("Contents")
	db := "*" + g.QualifiedGoIdent(p.Ent.Ident("Client"))
	kind := func(name string) protogen.GoIdent { return root.Ident(e + "Kind_SEARCH_STALE_KIND_" + name) }

	g.P("// SearchRecorder puts a line on the search queue for each write and erase of")
	g.P("// an entity that declares a search, in the write's own transaction")
	g.P("// (payday#379): a committed write is always heard of by what keeps the")
	g.P("// engine's index, and a rolled-back one leaves nothing. It holds which row,")
	g.P("// and nothing of what the row holds; and it notes the row into the call")
	g.P("// (`search.Note`), for `search.Fresh` to index before the call answers.")
	g.P("//")
	g.P("// It writes a line only when `content.Search` says the deployment has an")
	g.P("// engine to drain them, and is a recorder that does nothing otherwise --")
	g.P("// one that stays in the stack whatever the deployment, so that turning an")
	g.P("// engine on is a setting rather than a line of wiring:")
	g.P("//")
	g.P("//	rec := bare.Recorders{pd.Recorder(content), ..., pd.SearchRecorder(content)}")
	g.P("func SearchRecorder(content ", contents, ") ", p.Bare.Ident("Recorder"), " {")
	g.P("	return searchRecorder{on: content.Search}")
	g.P("}")
	g.P("")
	g.P("type searchRecorder struct{ on bool }")
	g.P("")
	g.P("func (r searchRecorder) Record(ctx ", ctx, ", s ", p.Bare.Ident("Server"), ", c ", p.Bare.Ident("Change"), ") error {")
	g.P("	if !r.on {")
	g.P("		return nil")
	g.P("	}")
	g.P("")
	g.P("	var t string")
	g.P("	switch c.Entity {")
	for _, w := range vs {
		g.P("	case ", strconv.Quote(string(w.FullName())), ":")
		g.P("		t = ", searchVar(w), ".Type")
	}
	g.P("	default:")
	g.P("		return nil")
	g.P("	}")
	g.P("")
	// Every entity a search is declared on is keyed by a uuid -- a relation
	// may select it, which asks that -- so another key is a server put
	// together against another schema, said rather than passed over: a write
	// that leaves no line is a document that stays stale, quietly.
	g.P("	k, ok := c.Key.(", pkgUuid.Ident("UUID"), ")")
	g.P("	if !ok {")
	g.P("		return ", pkgFmt.Ident("Errorf"), "(\"search: a write of %s by a key of %T, which is no row's\", c.Entity, c.Key)")
	g.P("	}")
	g.P("")
	g.P("	if err := searchStale(ctx, s.Db, ", kind("ROW"), ", t, []", id, "{", id, "(k)}); err != nil {")
	g.P("		return err")
	g.P("	}")
	g.P("	", pkgSearch.Ident("Note"), "(ctx, t, ", id, "(k))")
	g.P("")
	g.P("	return nil")
	g.P("}")
	g.P("")

	g.P("// searchType is the type of the document of a row of domain `d`, and false")
	g.P("// for a domain no entity that declares a search has.")
	g.P("func searchType(d ", pkgPdid.Ident("Domain"), ") (string, bool) {")
	g.P("	switch d {")
	for _, w := range vs {
		g.P("	case ", w.GoName(), "Domain:")
		g.P("		return ", searchVar(w), ".Type, true")
	}
	g.P("	}")
	g.P("")
	g.P("	return \"\", false")
	g.P("}")
	g.P("")

	g.P("// searchRecorded puts a line on the search queue for each of `ids` that is a")
	g.P("// row of an entity that declares a search, on `db`, when `content.Search`")
	g.P("// says the deployment has an engine: what Record and RecordErased add to")
	g.P("// the trail's line, in the same transaction. A row that is gone is a line")
	g.P("// like any other; what takes it finds the row gone. Each is noted into the")
	g.P("// call `ctx` is of, as the recorder notes its rows, and into nothing outside")
	g.P("// one: an RPC of the app's own that writes beneath the servers has what it")
	g.P("// wrote indexed before it answers, as any other.")
	g.P("func searchRecorded(ctx ", ctx, ", db ", db, ", content ", contents, ", ids []", id, ") error {")
	g.P("	if !content.Search {")
	g.P("		return nil")
	g.P("	}")
	g.P("")
	g.P("	byType := map[string][]", id, "{}")
	g.P("	for _, v := range ids {")
	g.P("		if t, ok := searchType(v.Domain()); ok {")
	g.P("			byType[t] = append(byType[t], v)")
	g.P("		}")
	g.P("	}")
	g.P("	for _, t := range ", pkgSlices.Ident("Sorted"), "(", pkgMaps.Ident("Keys"), "(byType)) {")
	g.P("		if err := searchStale(ctx, db, ", kind("ROW"), ", t, byType[t]); err != nil {")
	g.P("			return err")
	g.P("		}")
	g.P("		", pkgSearch.Ident("Note"), "(ctx, t, byType[t]...)")
	g.P("	}")
	g.P("")
	g.P("	return nil")
	g.P("}")
	g.P("")

	g.P("// searchStale writes a line of `kind` for each of `ids`, of type `t`, on")
	g.P("// `db`: a statement for each ", searchStaleRows, " of them.")
	g.P("func searchStale(ctx ", ctx, ", db ", db, ", kind ", root.Ident(e+"Kind"), ", t string, ids []", id, ") error {")
	g.P("	now := moment(", pkgTime.Ident("Now"), "())")
	g.P("	for part := range ", pkgSlices.Ident("Chunk"), "(ids, ", searchStaleRows, ") {")
	g.P("		rows := make([]*", p.Ent.Ident(e+"Create"), ", len(part))")
	g.P("		for i, v := range part {")
	g.P("			rows[i] = db.", e, ".Create().")
	g.P("				SetId(", pkgPdid.Ident("New"), "(", e, "Domain).Uuid()).")
	g.P("				SetKind(int32(kind)).")
	g.P("				SetObjectType(t).")
	g.P("				SetObjectId(v.Uuid()).")
	g.P("				SetDateCreated(now)")
	g.P("		}")
	g.P("		if err := db.", e, ".CreateBulk(rows...).Exec(ctx); err != nil {")
	g.P("			return ", pkgFmt.Ident("Errorf"), "(\"search: queue %d lines: %w\", len(rows), err)")
	g.P("		}")
	g.P("	}")
	g.P("")
	g.P("	return nil")
	g.P("}")
	g.P("")

	tenant := func(name, verb, what string) {
		g.P("// Search", name, " puts one line on the search queue, on `db`, saying that every")
		g.P("// document of `tenant` is to be ", verb, " -- when `content.Search` says the")
		g.P("// deployment has an engine, and nothing otherwise. ", what)
		g.P("//")
		g.P("// Called in the transaction that does it, beneath the servers, as Record")
		g.P("// and RecordErased are: one line, however many rows the tenant has, and")
		g.P("// none if the transaction is rolled back.")
		g.P("func Search", name, "(ctx ", ctx, ", db ", db, ", content ", contents, ", tenant ", id, ") error {")
		g.P("	if !content.Search {")
		g.P("		return nil")
		g.P("	}")
		if s.Tenant != nil {
			g.P("	if tenant.Domain() != ", s.Tenant.GoName(), "Domain {")
			g.P("		return ", pkgFmt.Ident("Errorf"), "(\"search: %s is no tenant\", tenant)")
			g.P("	}")
		}
		g.P("")
		g.P("	return searchStale(ctx, db, ", kind(map[string]string{"TenantErased": "TENANT_ERASED", "TenantRestored": "TENANT_RESTORED"}[name]), ", \"\", []", id, "{tenant})")
		g.P("}")
		g.P("")
	}
	tenant("TenantErased", "removed",
		"For an app that takes a tenant out of the\n// deployment whole, its rows with it: what the rows' lines would say, one\n// line for all of them.")
	tenant("TenantRestored", "made again from its rows",
		"For an app that puts a\n// tenant back whole -- from its export -- whose rows no line was written of.")

	g.P("// SearchQueue is the search queue as what keeps an engine's index takes it,")
	g.P("// on `db`, with no wall: what takes it has no caller, and a line is about a")
	g.P("// row of any tenant. See `search.Queue`.")
	g.P("func SearchQueue(db ", db, ") ", pkgSearch.Ident("Queue"), " { return searchQueue{db: db} }")
	g.P("")
	g.P("type searchQueue struct{ db ", db, " }")
	g.P("")
	g.P("// searchUnkept is the key of the line saying the deployment runs with no")
	g.P("// engine: the least of the queue's domain, so the database keeps it to one")
	g.P("// row however many servers write it at once.")
	g.P("var searchUnkept = ", pkgPdid.Ident("None"), "(", e, "Domain).Uuid()")
	g.P("")
	g.P("// Now is the database's clock, as microseconds since the epoch, which each")
	g.P("// dialect answers as an integer whatever its time zone and however its")
	g.P("// driver hands back a time: PostgreSQL its `clock_timestamp()` -- the")
	g.P("// moment, not its transaction's start -- to the microsecond; SQLite what")
	g.P("// `'now'` says, to the millisecond, which is the clock of the machine the")
	g.P("// file is on and so of every process that opens it; MySQL `NOW(6)`.")
	g.P("func (q searchQueue) Now(ctx ", ctx, ") (", pkgTime.Ident("Time"), ", error) {")
	g.P("	var query string")
	g.P("	switch d := q.db.Dialect(); d {")
	g.P("	case ", pkgDialect.Ident("Postgres"), ":")
	g.P("		query = \"SELECT CAST(FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000000) AS BIGINT)\"")
	g.P("	case ", pkgDialect.Ident("SQLite"), ":")
	g.P("		query = \"SELECT CAST(ROUND((julianday('now') - 2440587.5) * 86400000) AS INTEGER) * 1000\"")
	g.P("	case ", pkgDialect.Ident("MySql"), ":")
	g.P("		query = \"SELECT CAST(UNIX_TIMESTAMP(NOW(6)) * 1000000 AS SIGNED)\"")
	g.P("	default:")
	g.P("		return ", pkgTime.Ident("Time"), "{}, ", pkgFmt.Ident("Errorf"), "(\"search: the queue reads no clock of a %s database\", d)")
	g.P("	}")
	g.P("")
	g.P("	var rows ", pkgEntSql.Ident("Rows"))
	g.P("	if err := q.db.Driver().Query(ctx, query, []any{}, &rows); err != nil {")
	g.P("		return ", pkgTime.Ident("Time"), "{}, ", pkgFmt.Ident("Errorf"), "(\"search: the database's clock: %w\", err)")
	g.P("	}")
	g.P("	defer rows.Close()")
	g.P("	if !rows.Next() {")
	g.P("		return ", pkgTime.Ident("Time"), "{}, ", pkgFmt.Ident("Errorf"), "(\"search: the database's clock: no row: %w\", rows.Err())")
	g.P("	}")
	g.P("	var us int64")
	g.P("	if err := rows.Scan(&us); err != nil {")
	g.P("		return ", pkgTime.Ident("Time"), "{}, ", pkgFmt.Ident("Errorf"), "(\"search: the database's clock: %w\", err)")
	g.P("	}")
	g.P("")
	g.P("	return ", pkgTime.Ident("UnixMicro"), "(us).UTC(), rows.Err()")
	g.P("}")
	g.P("")
	g.P("// Due is two reads of the index on `date_due` and the key: the lines never")
	g.P("// looked at, which have no `date_due` and are read in the order of their")
	g.P("// keys; and the lines put off whose time has come, read in the order it")
	g.P("// came, so that a read stops after `n` of them however many are due --")
	g.P("// after an erase of many rows, each one's second write comes due within the")
	g.P("// same minutes. Of each, the share `search.DueSplit` gives it, answered by")
	g.P("// key.")
	g.P("func (q searchQueue) Due(ctx ", ctx, ", now ", pkgTime.Ident("Time"), ", n int) ([]", pkgSearch.Ident("Stale"), ", error) {")
	g.P("	if n <= 0 {")
	g.P("		return nil, nil")
	g.P("	}")
	g.P("")
	g.P("	fresh, err := q.db.", e, ".Query().")
	g.P("		Where(", ep.Ident("DateDueIsNil"), "(), ", ep.Ident("IdNEQ"), "(searchUnkept)).")
	g.P("		Order(", p.Ent.Ident("Asc"), "(", ep.Ident("FieldId"), ")).Limit(n).All(ctx)")
	g.P("	if err != nil {")
	g.P("		return nil, err")
	g.P("	}")
	g.P("	again, err := q.db.", e, ".Query().")
	g.P("		Where(", ep.Ident("DateDueLTE"), "(moment(now)), ", ep.Ident("IdNEQ"), "(searchUnkept)).")
	g.P("		Order(", p.Ent.Ident("Asc"), "(", ep.Ident("FieldDateDue"), "), ", p.Ent.Ident("Asc"), "(", ep.Ident("FieldId"), ")).Limit(n).All(ctx)")
	g.P("	if err != nil {")
	g.P("		return nil, err")
	g.P("	}")
	g.P("")
	g.P("	f, a := ", pkgSearch.Ident("DueSplit"), "(len(fresh), len(again), n)")
	g.P("	out := make([]", pkgSearch.Ident("Stale"), ", 0, f+a)")
	g.P("	for _, v := range ", pkgSlices.Ident("Concat"), "(fresh[:f], again[:a]) {")
	g.P("		out = append(out, searchStaleOf(v))")
	g.P("	}")
	g.P("	", pkgSlices.Ident("SortFunc"), "(out, func(a, b ", pkgSearch.Ident("Stale"), ") int { return a.Id.Uuid().Compare(b.Id.Uuid()) })")
	g.P("")
	g.P("	return out, nil")
	g.P("}")
	g.P("")
	g.P("// OfKind reads the table for one kind, which has no index of its own: it is")
	g.P("// asked only of lines about a whole tenant, when one is done.")
	g.P("func (q searchQueue) OfKind(ctx ", ctx, ", k ", pkgSearch.Ident("StaleKind"), ") ([]", pkgSearch.Ident("Stale"), ", error) {")
	g.P("	var kind ", root.Ident(e+"Kind"))
	g.P("	switch k {")
	for _, k := range []struct{ proto, rt string }{{"ROW", "StaleRow"}, {"TENANT_ERASED", "StaleTenantErased"}, {"TENANT_RESTORED", "StaleTenantRestored"}} {
		g.P("	case ", pkgSearch.Ident(k.rt), ":")
		g.P("		kind = ", kind(k.proto))
	}
	g.P("	default:")
	g.P("		return nil, nil")
	g.P("	}")
	g.P("")
	g.P("	vs, err := q.db.", e, ".Query().")
	g.P("		Where(", ep.Ident("KindEQ"), "(int32(kind)), ", ep.Ident("IdNEQ"), "(searchUnkept)).")
	g.P("		Order(", p.Ent.Ident("Asc"), "(", ep.Ident("FieldId"), ")).All(ctx)")
	g.P("	if err != nil {")
	g.P("		return nil, err")
	g.P("	}")
	g.P("")
	g.P("	out := make([]", pkgSearch.Ident("Stale"), ", len(vs))")
	g.P("	for i, v := range vs {")
	g.P("		out[i] = searchStaleOf(v)")
	g.P("	}")
	g.P("")
	g.P("	return out, nil")
	g.P("}")
	g.P("")
	g.P("// PutOff is a statement for each ", searchStaleRows, " lines, and two where a line")
	g.P("// that failed may have counted waits for a fill below none, which it counts")
	g.P("// up from none.")
	g.P("func (q searchQueue) PutOff(ctx ", ctx, ", ids []", id, ", until ", pkgTime.Ident("Time"), ", why ", pkgSearch.Ident("PutOffFor"), ") error {")
	g.P("	for part := range ", pkgSlices.Ident("Chunk"), "(ids, ", searchStaleRows, ") {")
	g.P("		keys := make([]", pkgUuid.Ident("UUID"), ", 0, len(part))")
	g.P("		for _, v := range part {")
	g.P("			if k := v.Uuid(); k != searchUnkept {")
	g.P("				keys = append(keys, k)")
	g.P("			}")
	g.P("		}")
	g.P("		if len(keys) == 0 {")
	g.P("			continue")
	g.P("		}")
	g.P("		u := q.db.", e, ".Update().Where(", ep.Ident("IdIn"), "(keys...)).SetDateDue(moment(until))")
	g.P("		switch why {")
	g.P("		case ", pkgSearch.Ident("PutOffSecond"), ":")
	g.P("			u.SetFailed(0)")
	g.P("		case ", pkgSearch.Ident("PutOffFailed"), ":")
	g.P("			if _, err := q.db.", e, ".Update().Where(", ep.Ident("IdIn"), "(keys...), ", ep.Ident("FailedLT"), "(0)).SetFailed(0).Save(ctx); err != nil {")
	g.P("				return err")
	g.P("			}")
	g.P("			u.AddFailed(1)")
	g.P("		case ", pkgSearch.Ident("PutOffFill"), ":")
	g.P("			u.AddFailed(-1)")
	g.P("		case ", pkgSearch.Ident("PutOffHeld"), ":")
	g.P("		default:")
	g.P("			return ", pkgFmt.Ident("Errorf"), "(\"search: put off for %d, which this build does not know\", why)")
	g.P("		}")
	g.P("		if _, err := u.Save(ctx); err != nil {")
	g.P("			return err")
	g.P("		}")
	g.P("	}")
	g.P("")
	g.P("	return nil")
	g.P("}")
	g.P("")
	g.P("func (q searchQueue) Remove(ctx ", ctx, ", ids []", id, ") (int, error) {")
	g.P("	n := 0")
	g.P("	for part := range ", pkgSlices.Ident("Chunk"), "(ids, ", searchStaleRows, ") {")
	g.P("		keys := make([]", pkgUuid.Ident("UUID"), ", len(part))")
	g.P("		for i, v := range part {")
	g.P("			keys[i] = v.Uuid()")
	g.P("		}")
	g.P("		m, err := q.db.", e, ".Delete().Where(", ep.Ident("IdIn"), "(keys...)).Exec(ctx)")
	g.P("		n += m")
	g.P("		if err != nil {")
	g.P("			return n, err")
	g.P("		}")
	g.P("	}")
	g.P("")
	g.P("	return n, nil")
	g.P("}")
	g.P("")
	g.P("// Count is a statement for each of what it counts, each on the index on")
	g.P("// `date_due` and the key but for the lines put off for failing, which are")
	g.P("// read among the lines put off and not yet due.")
	g.P("func (q searchQueue) Count(ctx ", ctx, ", now ", pkgTime.Ident("Time"), ") (", pkgSearch.Ident("QueueCount"), ", error) {")
	g.P("	now = moment(now)")
	g.P("	var out ", pkgSearch.Ident("QueueCount"))
	g.P("	due := q.db.", e, ".Query().Where(")
	g.P("		", ep.Ident("IdNEQ"), "(searchUnkept),")
	g.P("		", ep.Ident("Or"), "(", ep.Ident("DateDueIsNil"), "(), ", ep.Ident("DateDueLTE"), "(now)),")
	g.P("	)")
	g.P("	n, err := due.Clone().Count(ctx)")
	g.P("	if err != nil {")
	g.P("		return out, err")
	g.P("	}")
	g.P("	if out.Due = n; n > 0 {")
	g.P("		v, err := due.Order(", p.Ent.Ident("Asc"), "(", ep.Ident("FieldId"), ")).First(ctx)")
	g.P("		if err != nil && !", p.Ent.Ident("IsNotFound"), "(err) {")
	g.P("			return out, err")
	g.P("		}")
	g.P("		if v != nil {")
	g.P("			out.Oldest = searchStaleOf(v)")
	g.P("		}")
	g.P("	}")
	g.P("")
	g.P("	failed := q.db.", e, ".Query().Where(", ep.Ident("IdNEQ"), "(searchUnkept), ", ep.Ident("DateDueGT"), "(now), ", ep.Ident("FailedGT"), "(0))")
	g.P("	if out.PutOff, err = failed.Clone().Count(ctx); err != nil {")
	g.P("		return out, err")
	g.P("	}")
	g.P("	if out.PutOff > 0 {")
	g.P("		v, err := failed.Clone().Order(", p.Ent.Ident("Asc"), "(", ep.Ident("FieldId"), ")).First(ctx)")
	g.P("		if err != nil && !", p.Ent.Ident("IsNotFound"), "(err) {")
	g.P("			return out, err")
	g.P("		}")
	g.P("		if v != nil {")
	g.P("			out.PutOffOldest = searchStaleOf(v)")
	g.P("		}")
	g.P("		most, err := failed.Order(", p.Ent.Ident("Desc"), "(", ep.Ident("FieldFailed"), ")).First(ctx)")
	g.P("		if err != nil && !", p.Ent.Ident("IsNotFound"), "(err) {")
	g.P("			return out, err")
	g.P("		}")
	g.P("		if most != nil {")
	g.P("			out.PutOffMost = int(most.Failed)")
	g.P("		}")
	g.P("	}")
	g.P("")
	g.P("	if out.Waiting, err = q.db.", e, ".Query().Where(", ep.Ident("IdNEQ"), "(searchUnkept), ", ep.Ident("DateDueGT"), "(now), ", ep.Ident("FailedEQ"), "(0)).Count(ctx); err != nil {")
	g.P("		return out, err")
	g.P("	}")
	g.P("	if out.WaitingOnFill, err = q.db.", e, ".Query().Where(", ep.Ident("IdNEQ"), "(searchUnkept), ", ep.Ident("DateDueGT"), "(now), ", ep.Ident("FailedLT"), "(0)).Count(ctx); err != nil {")
	g.P("		return out, err")
	g.P("	}")
	g.P("	if out.Unkept, _, err = q.Marked(ctx); err != nil {")
	g.P("		return out, err")
	g.P("	}")
	g.P("")
	g.P("	return out, nil")
	g.P("}")
	g.P("")
	g.P("// Mark reads the database's clock, moves the line's time forward to it, and")
	g.P("// writes the line only when there was none to move: two statements a minute")
	g.P("// for each server with no engine, on a line that is nearly always there.")
	g.P("// Two that find none at once both write it; the key keeps it to one, and")
	g.P("// the one that lost moves its time.")
	g.P("func (q searchQueue) Mark(ctx ", ctx, ") error {")
	g.P("	at, err := q.Now(ctx)")
	g.P("	if err != nil {")
	g.P("		return err")
	g.P("	}")
	g.P("	forward := func() (bool, error) {")
	g.P("		n, err := q.db.", e, ".Update().")
	g.P("			Where(", ep.Ident("IdEQ"), "(searchUnkept), ", ep.Ident("Or"), "(", ep.Ident("DateDueIsNil"), "(), ", ep.Ident("DateDueLT"), "(at))).")
	g.P("			SetDateDue(at).Save(ctx)")
	g.P("		if err != nil {")
	g.P("			return false, err")
	g.P("		}")
	g.P("		if n > 0 {")
	g.P("			return true, nil")
	g.P("		}")
	g.P("		return q.db.", e, ".Query().Where(", ep.Ident("IdEQ"), "(searchUnkept)).Exist(ctx)")
	g.P("	}")
	g.P("	if there, err := forward(); err != nil || there {")
	g.P("		return err")
	g.P("	}")
	g.P("")
	g.P("	err = q.db.", e, ".Create().")
	g.P("		SetId(searchUnkept).")
	g.P("		SetKind(int32(", kind("EVERYTHING"), ")).")
	g.P("		SetObjectType(\"\").")
	g.P("		SetObjectId(", pkgPdid.Ident("Nil"), ".Uuid()).")
	g.P("		SetDateCreated(at).")
	g.P("		SetDateDue(at).")
	g.P("		Exec(ctx)")
	g.P("	if err == nil {")
	g.P("		return nil")
	g.P("	}")
	g.P("	if !", p.Ent.Ident("IsConstraintError"), "(err) {")
	g.P("		return err")
	g.P("	}")
	g.P("")
	g.P("	// Another process wrote it first.")
	g.P("	_, err = forward()")
	g.P("	return err")
	g.P("}")
	g.P("")
	g.P("func (q searchQueue) Marked(ctx ", ctx, ") (", pkgTime.Ident("Time"), ", bool, error) {")
	g.P("	v, err := q.db.", e, ".Get(ctx, searchUnkept)")
	g.P("	switch {")
	g.P("	case ", p.Ent.Ident("IsNotFound"), "(err):")
	g.P("		return ", pkgTime.Ident("Time"), "{}, false, nil")
	g.P("	case err != nil:")
	g.P("		return ", pkgTime.Ident("Time"), "{}, false, err")
	g.P("	case v.DateDue == nil:")
	g.P("		// Written by nothing this build has: as old as it is.")
	g.P("		return v.DateCreated, true, nil")
	g.P("	}")
	g.P("")
	g.P("	return *v.DateDue, true, nil")
	g.P("}")
	g.P("")
	g.P("// Unmark is one statement, so that the line kept between the read and the")
	g.P("// delete stays: a time no later than the one read, and not equal to it,")
	g.P("// since what a database hands back is not always what it was handed.")
	g.P("func (q searchQueue) Unmark(ctx ", ctx, ", at ", pkgTime.Ident("Time"), ") (bool, error) {")
	g.P("	n, err := q.db.", e, ".Delete().")
	g.P("		Where(", ep.Ident("IdEQ"), "(searchUnkept), ", ep.Ident("Or"), "(", ep.Ident("DateDueIsNil"), "(), ", ep.Ident("DateDueLTE"), "(moment(at)))).")
	g.P("		Exec(ctx)")
	g.P("")
	g.P("	return n > 0, err")
	g.P("}")
	g.P("")
	g.P("// searchStaleOf is a line as the `search` package says it.")
	g.P("func searchStaleOf(v *", p.Ent.Ident(e), ") ", pkgSearch.Ident("Stale"), " {")
	g.P("	out := ", pkgSearch.Ident("Stale"), "{")
	g.P("		Id:     ", id, "(v.Id),")
	g.P("		Kind:   searchStaleKind(", root.Ident(e+"Kind"), "(v.Kind)),")
	g.P("		Type:   v.ObjectType,")
	g.P("		Object: ", id, "(v.ObjectId),")
	g.P("		At:     v.DateCreated,")
	g.P("		Failed: int(v.Failed),")
	g.P("	}")
	g.P("	if v.DateDue != nil {")
	g.P("		out.Due = *v.DateDue")
	g.P("	}")
	g.P("")
	g.P("	return out")
	g.P("}")
	g.P("")
	g.P("// searchStaleKind is a line's kind as the `search` package says it: none,")
	g.P("// for one this build does not know.")
	g.P("func searchStaleKind(v ", root.Ident(e+"Kind"), ") ", pkgSearch.Ident("StaleKind"), " {")
	g.P("	switch v {")
	for _, k := range []struct{ proto, rt string }{{"ROW", "StaleRow"}, {"TENANT_ERASED", "StaleTenantErased"}, {"TENANT_RESTORED", "StaleTenantRestored"}, {"EVERYTHING", "StaleEverything"}} {
		g.P("	case ", kind(k.proto), ":")
		g.P("		return ", pkgSearch.Ident(k.rt))
	}
	g.P("	}")
	g.P("")
	g.P("	return 0")
	g.P("}")
	g.P("")

	emitSearchRows(g, s, p, root)
	emitSearcher(g, p, root)
}
