package pdgen

import (
	"slices"
	"strconv"
	"strings"

	"github.com/protobuf-orm/protobuf-orm/graph"
	"google.golang.org/protobuf/compiler/protogen"

	"github.com/lesomnus/payday/pdpb"
)

// What the gate claims of a file a write sets (payday#413).
//
// A field of an entity that is a `payday.Asset` holds a file by digest, and
// the file is the tenant's whose row refers to it. A generated write stores a
// message field as the request wrote it, so the gate -- outermost, before
// anything stores or records the row -- hands what the request says to
// `asset.Store.Claim` with the tenant **of the row**, and sends the write on
// with what the claim answered in its place: the digest found among what that
// tenant's namespace holds, the size the store says and the URL the server
// writes. What is behind the gate never sees a file it did not claim; the
// trail, which bare writes inside the write's transaction, records the
// claimed one.
//
// # Why the gate
//
// It is the layer there because there is a request, which is what a file is
// claimed out of: an app's own work, through a server the gate is not on,
// writes what it already holds -- as a stamp is written (see [stamps]). The
// cost is that such a write is not claimed for, and the guide says that it
// claims there itself (`docs/guide/files.md`). In the Sink, every write would
// be claimed, those included, and the claim would be made below the wall of
// whatever called the Sink, on a tenant found below it too; the request is
// judged at the entrance, which is where the rest of a write's request is.
//
// # Which tenant
//
// The row's, found by generated code reading through the wall along `via`:
// an Add from the row its first hop names, a Patch or an Apply from the row
// it writes, and the tenant itself from its own row. Through the wall, as
// every read of the gate's is, so a row the caller cannot see is NotFound,
// as the read of an edge says it. Only a write that sets a file reads
// anything more, and a first hop named by identifier is not read again: the
// read of the edge has just found it through the wall.
//
// Which schemas this is written for is [readAssets] and [Schema.checkAssets]:
// the path is one a row cannot leave, so the tenant found here is the one the
// row stays in.
//
// # A column that holds files
//
// A message, a list or a map with a `payday.Asset` inside it, at any depth
// (payday#510), is claimed the same way and file by file: a write that sets
// the column is copied, and every file the copy holds is claimed in place
// (`asset.ClaimIn`), its refusal at its place inside the column --
// `picture.variants[1].file.ref.digest`. Which files there are is the value's
// to say, read by reflection as the request is handed over, and not a list
// of paths written here: the descriptor says only that the column can hold
// one, which is what the gate is written for. A column with no file set asks
// the store nothing and reads no tenant, as an asset left unset does.
//
// Such a column is written whole or not at all. A Patch writes a field whole
// already -- a message it sets, a list or a map it sets non-empty -- and an
// Apply is held to it by `asset.Store.ClaimPatch`: an entry inside the
// column, an edit of a list or a map, the column written twice, are refused,
// since what each writes is a file inside a change of a document the gate
// does not read, merged into the row behind it.

// claimable is the files a write of `v` sets that the gate claims, of those
// `msg` -- `AddRequest`, `PatchRequest` -- holds: every one of [Entity.Assets]
// for an Add, and the ones a Patch can change for a Patch, which an Apply can
// change too.
func claimable(v *Entity, msg string) []string {
	vs := []string{}
	for _, name := range v.Assets {
		p, ok := prop(v.Entity, name)
		if !ok {
			continue
		}
		if f, ok := p.(graph.Field); ok && msg != "AddRequest" && f.IsImmutable() {
			// Written once, by the Add, and claimed there.
			continue
		}
		vs = append(vs, name)
	}

	return vs
}

// claims is every file the gate claims, by its field's full name: any at all
// is a gate that does not build without a store.
func (s *Schema) claims() []string {
	vs := []string{}
	for _, v := range s.Sorted() {
		for _, name := range v.Assets {
			vs = append(vs, string(v.FullName())+"."+name)
		}
	}

	return vs
}

// claimsIn is whether any file the gate claims is inside a column that holds
// it ([Entity.holds]).
func (s *Schema) claimsIn() bool {
	for _, v := range s.Sorted() {
		for _, name := range v.Assets {
			if v.holds(name) {
				return true
			}
		}
	}

	return false
}

// emitGateBuild writes `GateBuild` and what it is told: the store the gate
// claims files in, which every generated package can be told whether or not
// its schema has a file, so that one `serve.go` serves every app.
//
// A schema that has one refuses to build without it. A gate with nowhere to
// claim a file could only refuse every write that sets one, or store it
// unclaimed; the first is a deployment that starts and fails its first
// upload, and the second is the hole the claim closes.
func emitGateBuild(g *protogen.GeneratedFile, s *Schema, root protogen.GoImportPath) {
	claims := s.claims()

	g.P("// GateOption is what [GateBuild] is told.")
	g.P("type GateOption func(*gateBuilder)")
	g.P("")
	g.P("// GateAssets is the store the gate claims the files a write sets in: the")
	g.P("// server's, which `assets.dir` or `assets.database` makes (`config.AssetsConfig`). A schema with")
	g.P("// a field that is a `payday.Asset` refuses to build without one, and one with")
	g.P("// none is told it to no effect, so that one wiring serves both.")
	g.P("func GateAssets(store *", pkgAsset.Ident("Store"), ") GateOption {")
	g.P("	return func(b *gateBuilder) { b.assets = store }")
	g.P("}")
	g.P("")
	g.P("// GateBuild makes a builder of this layer so that it can be stacked.")
	g.P("func GateBuild(opts ...GateOption) ", root.Ident("Builder"), " {")
	g.P("	b := gateBuilder{}")
	g.P("	for _, o := range opts {")
	g.P("		o(&b)")
	g.P("	}")
	g.P("")
	g.P("	return b")
	g.P("}")
	g.P("")
	g.P("type gateBuilder struct {")
	g.P("	assets *", pkgAsset.Ident("Store"))
	g.P("}")
	g.P("")
	are := map[bool]string{true: "is a file", false: "are files"}[len(claims) == 1]
	if s.claimsIn() {
		are = map[bool]string{true: "is a file, or holds files,", false: "are files, or hold files,"}[len(claims) == 1]
	}
	g.P("func (b gateBuilder) Build(next ", root.Ident("Server"), ") (", root.Ident("Server"), ", error) {")
	if len(claims) > 0 {
		g.P("	if b.assets == nil {")
		g.P("		// Refused here, as the server starts, rather than at the first")
		g.P("		// write of a file: a gate with nowhere to claim one could only")
		g.P("		// refuse it, or store it unclaimed.")
		g.P("		return nil, ", pkgErrors.Ident("New"), "(", strconv.Quote(
			"gate: "+strings.Join(claims, ", ")+" "+are+
				" the gate claims as a write sets it, and it was given no store to claim in: "+
				"name a directory in `assets.dir`, or keep them in the database with `assets.database: true`, or hand the store in with GateAssets"), ")")
		g.P("	}")
		g.P("")
	}
	g.P("	v := NewGate(next)")
	g.P("	v.assets = b.assets")
	g.P("")
	g.P("	// Entered as this app's: see [served].")
	g.P("	return served(v), nil")
	g.P("}")
	g.P("")

	if len(claims) == 0 {
		return
	}

	g.P("// claim is the store's claim of `a` for `tenant`: what a row of that tenant")
	g.P("// keeps of the file a request set. A gate made with [NewGate] and never")
	g.P("// given a store has nowhere to claim it, which [GateBuild] refuses to")
	g.P("// build and this answers as the server's fault.")
	g.P("func (s Gate) claim(ctx ", pkgCtx.Ident("Context"), ", tenant ", pkgPdid.Ident("Id"), ", a *", pkgPdpb.Ident("Asset"), ") (*", pkgPdpb.Ident("Asset"), ", error) {")
	g.P("	if s.assets == nil {")
	g.P("		return nil, ", pkgStatus.Ident("Error"), "(", pkgCodes.Ident("Internal"), ", \"this server keeps no files: its gate was given no store to claim them in\")")
	g.P("	}")
	g.P("")
	g.P("	return s.assets.Claim(ctx, tenant, a)")
	g.P("}")
	g.P("")
	g.P("// claimPatch is [asset.Store.ClaimPatch] on this gate's store, refused as")
	g.P("// [Gate.claim] refuses.")
	g.P("func (s Gate) claimPatch(ctx ", pkgCtx.Ident("Context"), ", doc *", pkgPatchpb.Ident("Patch"), ", plan *", pkgOrmpatch.Ident("Plan"), ", field ", pkgReflect.Ident("FieldNumber"),
		", tenant func(", pkgCtx.Ident("Context"), ") (", pkgPdid.Ident("Id"), ", error)) (*", pkgPatchpb.Ident("Patch"), ", error) {")
	g.P("	if s.assets == nil {")
	g.P("		return nil, ", pkgStatus.Ident("Error"), "(", pkgCodes.Ident("Internal"), ", \"this server keeps no files: its gate was given no store to claim them in\")")
	g.P("	}")
	g.P("")
	g.P("	return s.assets.ClaimPatch(ctx, doc, plan, field, tenant)")
	g.P("}")
	g.P("")
}

// tenantPath is a read of the tenant of a row: from a row of `from`, along
// `path`. An empty path is the tenant's own row.
type tenantPath struct {
	from *Entity
	path []string
}

// name is the method of the gate that reads it.
func (t tenantPath) name() string {
	n := "tenantOf" + t.from.GoName()
	if len(t.path) > 0 {
		n += "Via"
		for _, step := range t.path {
			n += camel(step)
		}
	}

	return n
}

// tenantPaths is every read [emitTenantOf] writes: of each entity whose
// write the gate claims a file of, the row a Patch or an Apply writes, and
// the read an Add calls ([Schema.addHop]) -- the tenant's own when its first
// hop is the tenant, which a reference that does not carry the identifier
// names.
func (s *Schema) tenantPaths() []tenantPath {
	if s.Tenant == nil {
		return nil
	}

	seen := map[string]bool{}
	vs := []tenantPath{}
	add := func(t tenantPath) {
		if !seen[t.name()] {
			seen[t.name()] = true
			vs = append(vs, t)
		}
	}
	for _, v := range s.Sorted() {
		if len(v.Assets) == 0 {
			continue
		}
		if v.IsTenant {
			if w, ok := s.patched(v); ok && len(w.assets) > 0 {
				add(tenantPath{from: v})
			}
			continue
		}
		if len(v.Via) == 0 {
			continue
		}
		if v.Rpcs().HasAdd() || v.Rpcs().HasAddMany() {
			if h, ok := s.addHop(v); ok {
				add(h.read)
			}
		}
		if w, ok := s.patched(v); ok && len(w.assets) > 0 {
			add(tenantPath{from: v, path: v.Via})
		}
	}

	slices.SortFunc(vs, func(a, b tenantPath) int { return strings.Compare(a.name(), b.name()) })
	return vs
}

// emitTenantOf writes, for each of [Schema.tenantPaths], the gate's read of
// the tenant of a row named by `ref`: the row read through the wall, and
// each step of the path after it, by the identifier the row before holds.
//
// Through the wall, every step, as the gate's every read is -- with what the
// app's layers ask of a read, the relations among it. A row the caller cannot
// see is NotFound, as the read of an edge answers it. Its tenant is the
// caller's to see if the row is: the path is one that stays in one tenant.
//
// The last step is not read: the row before it holds the tenant's identifier,
// which is the answer.
func emitTenantOf(g *protogen.GeneratedFile, s *Schema, root protogen.GoImportPath) {
	for _, t := range s.tenantPaths() {
		from := t.from.GoName()
		g.P("// ", t.name(), " is the tenant of the ", from, " `ref` names,")
		if len(t.path) > 0 {
			g.P("// reached by `", strings.Join(t.path, "."), "` and read through the wall: what a")
		} else {
			g.P("// its own, read through the wall: what a")
		}
		g.P("// file the row refers to is claimed for.")
		g.P("func (s Gate) ", t.name(), "(ctx ", pkgCtx.Ident("Context"), ", ref *", root.Ident(from+"Ref"), ") (", pkgPdid.Ident("Id"), ", error) {")

		at, ref := t.from, "ref"
		for i := 0; ; i++ {
			v := "v" + strconv.Itoa(i)
			name := at.GoName()
			g.P("	", v, ", err := s.Next().", name, "().Get(ctx, ", root.Ident(name+"GetRequest_builder"), "{Ref: ", ref, "}.Build())")
			g.P("	if err != nil {")
			g.P("		if ", pkgStatus.Ident("Code"), "(err) == ", pkgCodes.Ident("NotFound"), " {")
			g.P("			return ", pkgPdid.Ident("Nil"), ", ", pkgGate.Ident("ErrNotFound"), "(", strconv.Quote(name), ")")
			g.P("		}")
			g.P("")
			g.P("		return ", pkgPdid.Ident("Nil"), ", err")
			g.P("	}")

			if i == len(t.path) {
				// The tenant's own row.
				g.P("")
				g.P("	return ", pkgPdid.Ident("From"), "(", v, ".", at.get("", "id"), "())")
				break
			}
			step := t.path[i]
			e, ok := edge(at.Entity, step)
			if !ok {
				break
			}
			to, ok := s.of(e.Target().FullName())
			if !ok {
				break
			}
			id := v + "." + at.get("", step) + "()." + to.get("", "id") + "()"
			if i == len(t.path)-1 {
				g.P("")
				g.P("	return ", pkgPdid.Ident("From"), "(", id, ")")
				break
			}

			g.P("")
			// Named through the generated file, so that its import is written.
			at, ref = to, g.QualifiedGoIdent(root.Ident(to.GoName()+"Ref_builder"))+"{Id: "+id+"}.Build()"
		}
		g.P("}")
		g.P("")
	}
}

// addHop is the first hop an Add of `v` names, what it names, and the read of
// the tenant the Add calls from the row it names, which [emitAddClaims] writes
// the call to and [Schema.tenantPaths] the method from: one answer for both,
// so that a call is never written to a method that is not. One step from the
// tenant the read is the tenant's own, an empty path. False where there is no
// tenant to find: no tenant in the app, or none along `v`.
func (s *Schema) addHop(v *Entity) (addHop, bool) {
	if s.Tenant == nil || len(v.Via) == 0 {
		return addHop{}, false
	}
	at := v.Via[0]
	e, ok := edge(v.Entity, at)
	if !ok {
		return addHop{}, false
	}
	to, ok := s.of(e.Target().FullName())
	if !ok {
		return addHop{}, false
	}

	return addHop{at: at, to: to, read: tenantPath{from: to, path: v.Via[1:]}}, true
}

// addHop is [Schema.addHop]'s answer.
type addHop struct {
	at   string
	to   *Entity
	read tenantPath
}

// emitAddClaims writes, in an Add's `admit` of `v`, the claim of every file
// the request sets, after every read of an edge it makes. The tenant is
// found from the first hop the request names: by its identifier when it is
// the tenant named so, which the read of the edge has just found through the
// wall, and otherwise by [emitTenantOf]'s read.
func emitAddClaims(g *protogen.GeneratedFile, s *Schema, root protogen.GoImportPath, v *Entity) {
	fields := claimable(v, "AddRequest")
	if len(fields) == 0 {
		return
	}
	h, ok := s.addHop(v)
	if !ok {
		return
	}
	hop, to := h.at, h.to

	emitClaims(g, root, v, "AddRequest", fields, func(in string) {
		g.P(in, "var t ", pkgPdid.Ident("Id"))
		g.P(in, "var err error")
		g.P(in, "switch ref := req.", v.get("AddRequest", hop), "(); {")
		if to.IsTenant {
			g.P(in, "case ref.", to.has("Ref", "id"), "():")
			g.P(in, "	// The tenant itself, by the identifier the read of the edge has")
			g.P(in, "	// just found through the wall.")
			g.P(in, "	t, err = ", pkgPdid.Ident("From"), "(ref.", to.get("Ref", "id"), "())")
		}
		g.P(in, "case ref != nil:")
		g.P(in, "	t, err = s.Gate.", h.read.name(), "(ctx, ref)")
		g.P(in, "default:")
		g.P(in, "	err = ", pkgPderr.Ident("Invalidf"), "(", strconv.Quote(hop), ", ",
			strconv.Quote("names no "+to.GoName()+", which the tenant a file is kept in is found through"), ")")
		g.P(in, "}")
	})
}

// emitPatchClaims writes, in a Patch of `v`, the claim of every file the
// request sets: a value that is not cleared by its `_null`. The tenant is
// read from the row the Patch writes.
func emitPatchClaims(g *protogen.GeneratedFile, s *Schema, root protogen.GoImportPath, v *Entity, fields []string) {
	if len(fields) == 0 {
		return
	}

	emitClaims(g, root, v, "PatchRequest", fields, func(in string) {
		g.P(in, "t, err := s.Gate.", rowTenant(v).name(), "(ctx, req.", v.get("PatchRequest", "ref"), "())")
	})
}

// rowTenant is the read of the tenant of a row of `v` from the row itself.
func rowTenant(v *Entity) tenantPath {
	if v.IsTenant {
		return tenantPath{from: v}
	}

	return tenantPath{from: v, path: v.Via}
}

// emitClaims writes the claim of each of `fields` that a request of `v`'s
// `msg` sets, with the tenant `lookup` writes the finding of -- into `t` and
// `err` -- once, at the first, and the request sent on as a copy with what
// each claim answered in place of what it said: the caller's message is
// theirs, and an AddMany's item is still the AddMany's.
func emitClaims(g *protogen.GeneratedFile, root protogen.GoImportPath, v *Entity, msg string, fields []string, lookup func(in string)) {
	g.P("	{")
	g.P("		var (")
	g.P("			tenant ", pkgPdid.Ident("Id"))
	g.P("			out    *", root.Ident(v.GoName()+msg))
	g.P("		)")
	for _, name := range fields {
		cleared := ""
		if msg == "PatchRequest" && v.hasField(msg, name+"_null") {
			// Cleared, which wins over a value sent beside it: there is no
			// file to claim.
			cleared = " && !req." + v.get(msg, name+"_null") + "()"
		}
		if v.holds(name) {
			// Every file inside the column, claimed in a copy and in place;
			// one with none set asks for no tenant.
			g.P("		if fd := req.ProtoReflect().Descriptor().Fields().ByName(", strconv.Quote(name), "); ",
				pkgAsset.Ident("Holds"), "(req.ProtoReflect(), fd)", cleared, " {")
		} else {
			g.P("		if a := req.", v.get(msg, name), "(); a != nil", cleared, " {")
		}
		g.P("			if tenant.IsZero() {")
		lookup("				")
		g.P("				if err != nil {")
		g.P("					return nil, err")
		g.P("				}")
		g.P("				tenant = t")
		g.P("			}")
		if v.holds(name) {
			g.P("			if out == nil {")
			g.P("				out = ", pkgProto.Ident("CloneOf"), "(req)")
			g.P("			}")
			g.P("			if err := ", pkgAsset.Ident("ClaimIn"), "(out.ProtoReflect(), fd, func(a *", pkgPdpb.Ident("Asset"), ") (*", pkgPdpb.Ident("Asset"), ", error) {")
			g.P("				return s.Gate.claim(ctx, tenant, a)")
			g.P("			}); err != nil {")
			g.P("				return nil, err")
			g.P("			}")
			g.P("		}")
			continue
		}
		g.P("			c, err := s.Gate.claim(ctx, tenant, a)")
		g.P("			if err != nil {")
		g.P("				return nil, ", pkgAsset.Ident("At"), "(", strconv.Quote(name), ", err)")
		g.P("			}")
		g.P("			if out == nil {")
		g.P("				out = ", pkgProto.Ident("CloneOf"), "(req)")
		g.P("			}")
		g.P("			out.", v.set(msg, name), "(c)")
		g.P("		}")
	}
	g.P("		if out != nil {")
	g.P("			req = out")
	g.P("		}")
	g.P("	}")
	g.P("")
}

// emitApplyClaims writes, in an Apply of `v`, the claim of every file the
// document writes, and the request sent on with the document that writes the
// claimed files in their place ([asset.Store.ClaimPatch]). A column that holds
// files is the same call: ClaimPatch reads which kind of column it is from
// the descriptor, and refuses a write inside one.
func emitApplyClaims(g *protogen.GeneratedFile, v *Entity, fields []string) {
	if len(fields) == 0 {
		return
	}

	g.P("	{")
	g.P("		var tenant ", pkgPdid.Ident("Id"))
	g.P("		of := func(ctx ", pkgCtx.Ident("Context"), ") (", pkgPdid.Ident("Id"), ", error) {")
	g.P("			if tenant.IsZero() {")
	g.P("				t, err := s.Gate.", rowTenant(v).name(), "(ctx, req.", v.get("ApplyRequest", "ref"), "())")
	g.P("				if err != nil {")
	g.P("					return ", pkgPdid.Ident("Nil"), ", err")
	g.P("				}")
	g.P("				tenant = t")
	g.P("			}")
	g.P("")
	g.P("			return tenant, nil")
	g.P("		}")
	g.P("")
	g.P("		doc := req.GetPatch()")
	for _, name := range fields {
		p, _ := prop(v.Entity, name)
		n := p.Descriptor().Number()
		g.P("		if plan.WritesTo(", n, ") {")
		g.P("			if doc, err = s.Gate.claimPatch(ctx, doc, plan, ", n, ", of); err != nil {")
		g.P("				return nil, err")
		g.P("			}")
		g.P("		}")
	}
	g.P("		if doc != req.GetPatch() {")
	g.P("			req = ", pkgProto.Ident("CloneOf"), "(req)")
	g.P("			req.SetPatch(doc)")
	g.P("		}")
	g.P("	}")
	g.P("")
}

// emitTenantRefusal writes, in the tenant's `admit`, the refusal of an Add
// that sets a file: there is no tenant yet whose namespace it could have been
// uploaded to, and its identifier is the server's to give. It is attached by
// a Patch once the tenant is there.
//
// Before the refusal of every Add of a tenant, which is about who may put
// one up: this is about the request, and is said whoever sends it.
func emitTenantRefusal(g *protogen.GeneratedFile, s *Schema) {
	t := s.Own(pdpb.Own_OWN_TENANT)
	if t == nil {
		return
	}
	for _, name := range t.Assets {
		p, ok := prop(t.Entity, name)
		if !ok {
			continue
		}
		g.P("	if ", asserted(t, "AddRequest", p), " {")
		g.P("		return nil, ", pkgPderr.Ident("Invalidf"), "(", strconv.Quote(name), ", ",
			strconv.Quote("a tenant is put up with no file: there is no tenant yet for it to have been uploaded to. Attach it with a Patch once the tenant is there"), ")")
		g.P("	}")
		g.P("")
	}
}

// hasField is whether this entity's message `suffix` has a field `name`.
func (v *Entity) hasField(suffix string, name string) bool {
	if v.accessors == nil {
		return false
	}

	return v.accessors.field(v.contract(suffix), name) != nil
}
