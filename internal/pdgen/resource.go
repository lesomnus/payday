package pdgen

import (
	"strconv"
	"strings"

	"github.com/protobuf-orm/protobuf-orm/graph"
	"github.com/protobuf-orm/protobuf-orm/ormpb"
	"google.golang.org/protobuf/compiler/protogen"

	"github.com/lesomnus/payday/pdpb"
)

const pkgResource = protogen.GoImportPath("github.com/lesomnus/payday/resource")
const pkgResourceSQL = protogen.GoImportPath("github.com/lesomnus/payday/resource/resourcesql")

// EmitResources connects the shared service to this application's types, read
// predicates and secret declarations. Historical reads use the same Scope as
// ordinary reads, evaluated against the recorded root row.
func EmitResources(g *protogen.GeneratedFile, s *Schema, p Paths, root protogen.GoImportPath) {
	g.P("// Resources serves the common Watch and Search API. project is required so custom read")
	g.P("// layers cannot silently disappear from historical reads. The walled sink's")
	g.P("// Sink.ResourceProjector handles its bare.Scope, its relations and declared")
	g.P("// secrets; compose any additional read rules.")
	g.P("//")
	g.P("// Watch evaluates a filter in the language the binary links, which is CEL when")
	g.P("// something imports github.com/lesomnus/payday/resource/resourcecel: a process,")
	g.P("// never what its sandbox imports too. A binary that links none refuses a filter.")
	g.P("//")
	g.P("// Search is answered when `opts` gives it something to answer with --")
	g.P("// `resource.WithSearch` of what `Search` makes, in an app that declares a")
	g.P("// search -- and is Unimplemented otherwise.")
	g.P("func Resources(w *", pkgWatch.Ident("Watch"), ", project ", pkgResource.Ident("Project"), ", opts ...", pkgResource.Ident("Option"), ") (*", pkgResource.Ident("Server"), ",error){")
	g.P("return ", pkgResource.Ident("NewWith"), "(w,project,[]", pkgProto.Ident("Message"), "{")
	for _, e := range s.Sorted() {
		g.P("&", root.Ident(e.GoName()), "{},")
	}
	g.P("},opts...)\n}")
	g.P("var resourceSecrets = map[", pkgReflect.Ident("FullName"), "][]", pkgReflect.Ident("FieldNumber"), "{")
	for _, e := range s.Sorted() {
		if len(e.SecretNumbers) == 0 {
			continue
		}
		g.P(strconv.Quote(string(e.FullName())), ": {")
		for _, n := range e.SecretNumbers {
			g.P(n, ",")
		}
		g.P("},")
	}
	g.P("}")
	g.P("func publicResource(v ", pkgProto.Ident("Message"), ") ", pkgProto.Ident("Message"), " {return ", pkgResource.Ident("Redact"), "(v,resourceSecrets)}")
	g.P("// ResourceProjector applies current Get authorization and scope to the historical")
	g.P("// root row. Related rows are read as they are now, failing closed if gone.")
	g.P("// Scope must be the one installed on the serving stack, and the guard built from")
	g.P("// the configuration the interceptors are (`config.ServerConfig.Guard`), told the")
	g.P("// public set the authentication interceptor is (`Guard.Public`). Custom")
	g.P("// Get layers must wrap this projector with their historical equivalent before")
	g.P("// serving Resources.")
	g.P("//")
	g.P("// It asks no relationship engine: a `relation.Guard` installed on the sink")
	g.P("// (Sink.WithRelations) is not seen here, and the stream sends what the sink's")
	g.P("// Get would hide. Sink.ResourceProjector is this with the sink's own scope and")
	g.P("// its relations, and is what to serve.")
	g.P("func ResourceProjector(db *", p.Ent.Ident("Client"), ", scope ", p.Bare.Ident("Scope"), ", guard ", pkgResource.Ident("Guard"), ") ", pkgResource.Ident("Project"), " {")
	g.P("return resourceProjector(db,scope,guard,nil)")
	g.P("}")
	g.P("// resourceProjector is ResourceProjector, asking `relations` -- when it is not")
	g.P("// nil -- about each image the guard and the scope let through; see")
	g.P("// Sink.ResourceProjector. One body for both, so that the one an app serves")
	g.P("// and the one it used to cannot come to differ in anything but that.")
	g.P("func resourceProjector(db *", p.Ent.Ident("Client"), ", scope ", p.Bare.Ident("Scope"), ", guard ", pkgResource.Ident("Guard"), ", relations *", pkgRelation.Ident("Guard"), ") ", pkgResource.Ident("Project"), " {")
	g.P("return func(ctx ", pkgCtx.Ident("Context"), ", message ", pkgProto.Ident("Message"), ") (", pkgProto.Ident("Message"), ",error) {")
	g.P("switch v:=message.(type) {")
	for _, e := range s.Sorted() {
		if !e.Rpcs().HasGet() {
			continue
		}
		if e.Own == pdpb.Own_OWN_NOTIFICATION || e.Own == pdpb.Own_OWN_NOTIFICATION_RECEIPT {
			// The public NotificationService applies topic and reader policy.
			// Its storage records are never an alternate subscription surface.
			g.P("case *", root.Ident(e.GoName()), ": return nil,nil")
			continue
		}
		name := e.GoName()
		ep := p.EntPkg(e)
		g.P("case *", root.Ident(name), ":")
		g.P("ctx,err:=guard.Allow(ctx,", root.Ident(name+"Service_Get_FullMethodName"), ");if err!=nil {")
		g.P("switch ", pkgStatus.Ident("Code"), "(err) {case ", pkgCodes.Ident("PermissionDenied"), ",", pkgCodes.Ident("Unauthenticated"), ",", pkgCodes.Ident("Unimplemented"), ":return nil,nil};return nil,err}")
		// A narrowing that refuses is a row not sent, as the guard's refusal
		// is, and not the stream's end. It is what a caller with no frame
		// meets where the guard let it read a type the wall narrows by tenant
		// -- the deployment made the type's Get public -- and there is no
		// tenant to narrow by: the Get answers it Unauthenticated, and ended
		// as an error, every such write would end every such stream Internal.
		g.P("pred,err:=", p.Bare.Ident(name+"Narrow"), "(ctx,scope,nil);if err!=nil{")
		g.P("switch ", pkgStatus.Ident("Code"), "(err) {case ", pkgCodes.Ident("PermissionDenied"), ",", pkgCodes.Ident("Unauthenticated"), ":return nil,nil};return nil,err}")
		g.P("row,err:=", pkgResourceSQL.Ident("Row"), "(db.Dialect(),", ep.Ident("Table"), ",[]", pkgResourceSQL.Ident("Column"), "{")
		for prop := range e.Props() {
			secret := false
			for _, n := range e.SecretNumbers {
				if n == uint32(prop.Number()) {
					secret = true
				}
			}
			if secret {
				continue
			}
			// Protobuf does not preserve SQL NULL versus an empty collection,
			// or unknown JSON properties. Never authorize a SQL predicate using
			// an invented representation of those columns.
			if _, edge := prop.(graph.Edge); !edge && (graph.IsCollection(prop) || prop.Type() == ormpb.Type_TYPE_JSON || prop.Type() == ormpb.Type_TYPE_MESSAGE || (prop.IsNullable() && !prop.Descriptor().HasPresence())) {
				continue
			}
			col := ep.Ident("Field" + pascal(prop.Name()))
			typ := prop.Type()
			key := int32(0)
			if edge, ok := prop.(graph.Edge); ok {
				// An edge whose key this row holds is a column of the row. One whose key
				// the rows it points at hold is read from them by the scope predicate.
				if !holdsKey(edge) {
					continue
				}
				col = ep.Ident(pascal(prop.Name()) + "Column")
				typ = edge.Target().Key().Type()
				key = int32(edge.Target().Key().Number())
			}
			g.P("{Number:", prop.Number(), ",Name:", col, ",Type:", int32(typ), ",Nullable:", prop.IsNullable(), ",Key:", key, "},")
		}
		g.P("},v);if err!=nil{return nil,err}")
		g.P("query:=db.", name, ".Query();if pred!=nil{query.Where(pred)}")
		g.P("ok,err:=query.Modify(func(q *", pkgEntsql.Ident("Selector"), "){q.From(row)}).Exist(ctx)")
		g.P("if err!=nil || !ok {return nil,err}")
		if relatable(e) {
			// After the scope, and so only of an image it let through: the
			// wall's refusal is not about relations, and an image it hides
			// costs no call. Before the filter, which is matched only against
			// what this answers: a filter cannot put a predicate on an image
			// the engine refused.
			g.P("if relations!=nil {if ok,err:=resourceReadable(ctx,relations,", root.Ident(name+"Service_Get_FullMethodName"), ",", strconv.Quote(string(e.FullName())), ",v.GetId());err!=nil || !ok {return nil,err}}")
		}
		g.P("return publicResource(v),nil")
	}
	g.P("default:return nil,nil\n}\n}\n}")
	emitResourceReadable(g)
	emitResourceRecorder(g, s, p, root)
}

// emitResourceReadable writes what a resource stream asks a relationship
// engine about one image: a read of its object, by identifier, as the
// entity's Get would be asked about it.
//
// By identifier and nothing else, as every read is (`relation`'s package
// comment): the image is the row as it was written, and handing it over would
// make the engine's answer depend on a value no read is asked with.
//
// An image whose key is no identifier of its entity's cannot be named to the
// engine and is not sent -- what the sink's reads do with such a row. An image
// under the identifier of no row (`pdid.None`) is not asked about here: the
// projector that has a Guard is made by Sink.ResourceProjector, whose scope is
// met with the relations scope (Sink.WithRelations), which keeps None out of
// the query this follows, so such an image never reaches it.
//
// Asked through `relation.Guard.Streamed`, not Check: every subscription asks
// about a change at the same moment, and the stream's checks take slots of
// their own and wait for one, up to the Guard's timeout, rather than take the
// sink's and fail at once.
//
// A Guard that cannot answer is an error, and the stream ends with it. Read as
// "not this one", the event would be skipped, and a subscriber cannot know it
// missed an event that was skipped.
//
// A subscriber with no frame is not asked about: an image of an entity `g`
// decides is not sent to nobody. Relations are of somebody, and the Guard
// answers a read for nobody Unauthenticated -- what the entity's Get answers
// nobody, the read the guard let through because the deployment made it
// public. That is a refusal of the read, and the stream treats it as one, as
// it treats the wall's narrowing for nobody: ended as an error instead, every
// such write would end every stream for nobody `Internal`, which a public
// stream must never do.
func emitResourceReadable(g *protogen.GeneratedFile) {
	g.P("// resourceReadable answers whether the image of `entity` with key `key` may be")
	g.P("// sent, asked of `g` as a read by `by`, the entity's Get. An entity `g` does not")
	g.P("// ask about, and a call its Skip says yes to, cost nothing; one it does is not")
	g.P("// sent to a subscriber with no frame, whom relations are not of.")
	g.P("func resourceReadable(ctx ", pkgCtx.Ident("Context"), ", g *", pkgRelation.Ident("Guard"), ", by string, entity string, key []byte) (bool, error) {")
	g.P("	if !g.Decides(ctx, by, entity) {")
	g.P("		return true, nil")
	g.P("	}")
	g.P("	if _, ok := ", pkgFrame.Ident("From"), "(ctx); !ok {")
	g.P("		return false, nil")
	g.P("	}")
	g.P("	id, ok := g.Identifies(entity, key)")
	g.P("	if !ok {")
	g.P("		return false, nil")
	g.P("	}")
	g.P("	allowed, err := g.Streamed(ctx, by, []", pkgRelation.Ident("Item"), "{{Action: ", pkgRelation.Ident("Read"), ", Entity: entity, Object: id}})")
	g.P("	if err != nil {")
	g.P("		return false, err")
	g.P("	}")
	g.P("	return allowed[0], nil")
	g.P("}")
	g.P("")
}

// emitSinkResourceProjector writes Sink.ResourceProjector: the resource
// stream's projector made from what the sink was told, rather than from a
// scope the app hands over a second time. It is written with the Sink, which
// a schema with nothing to wrap has none of.
//
// A method beside the function and not a new signature for it: the function
// is in every app's `serve.go`, and changing what it takes breaks each of
// them on upgrade. The function stays, and is what it was.
func emitSinkResourceProjector(g *protogen.GeneratedFile) {
	g.P("// ResourceProjector is the projector of `pd.Resources`, made from this server:")
	g.P("// each image a subscriber would be sent is held to `guard` -- the Get of its")
	g.P("// kind, as the interceptors would hold a call to it; build it from their")
	g.P("// configuration, `config.ServerConfig.Guard`, and tell it the public set")
	g.P("// the authentication interceptor is given -- to the scope installed on")
	g.P("// this server, and, with a relation.Guard installed (WithRelations), to a")
	g.P("// read of its object asked of that Guard by identifier. A refused image is")
	g.P("// not sent, as one the scope hides is not, and so is one whose narrowing")
	g.P("// refuses the caller; an engine that cannot answer ends the subscription")
	g.P("// rather than skip the event. Hand `pd.Resources` the same guard")
	g.P("// (`resource.WithGuard`), so a stream that could be sent nothing is refused")
	g.P("// as it opens.")
	g.P("//")
	g.P("// Made from the walled server the served stack stands on, after")
	g.P("// WithRelations: what it is told after this is not seen. Find it through the")
	g.P("// stack rather than keep a copy beside it, so a Guard given where the stack")
	g.P("// is built is the one asked. The function ResourceProjector is this without")
	g.P("// the relations, and with a scope the caller has to pass again.")
	g.P("//")
	g.P("//	walled, ok := app.Find[pd.Sink](stack)")
	g.P("//	guard := c.Server.Guard(policy)")
	g.P("//	guard.Public = public // what auth.Interceptor is given")
	g.P("//	resources, err := pd.Resources(w, walled.ResourceProjector(guard), resource.WithGuard(guard))")
	g.P("func (s Sink) ResourceProjector(guard ", pkgResource.Ident("Guard"), ") ", pkgResource.Ident("Project"), " {")
	g.P("	return resourceProjector(s.Server.Store.Db, s.Server.Store.Scope, guard, s.relations)")
	g.P("}")
	g.P("")
}

func emitResourceRecorder(g *protogen.GeneratedFile, s *Schema, p Paths, root protogen.GoImportPath) {
	g.P("// ResourceRecorder selects and constructs one envelope for both publication paths.")
	g.P("// Install it in place of WatchRecorder + OutboxRecorder. Audit stays separate.")
	g.P("func ResourceRecorder(w *", pkgWatch.Ident("Watch"), ", outbox bool, selectEvent ", pkgResource.Ident("Select"), ", options ", pkgResource.Ident("RecorderOptions"), ") ", p.Bare.Ident("Recorder"), " {return resourceRecorder{w,outbox,selectEvent,options}}")
	g.P("type resourceRecorder struct{w *", pkgWatch.Ident("Watch"), "; outbox bool; selectEvent ", pkgResource.Ident("Select"), "; options ", pkgResource.Ident("RecorderOptions"), "}")
	g.P("// Snapshots requests only images this publisher uses; ordinary audit recorders")
	g.P("// need none. Deletes retain their only image for historical authorization.")
	g.P("func(r resourceRecorder) Snapshots(method string) ", p.Bare.Ident("SnapshotOptions"), " {")
	g.P("if options:=routingSnapshots(method);options.Value||options.Previous{return options}")
	g.P("switch resourceChangeKind(method) {")
	g.P("case ", pkgPdpb.Ident("ChangeKind_CHANGE_KIND_CREATED"), ":return ", p.Bare.Ident("SnapshotOptions"), "{Value:true}")
	g.P("case ", pkgPdpb.Ident("ChangeKind_CHANGE_KIND_UPDATED"), ":return ", p.Bare.Ident("SnapshotOptions"), "{Value:true,Previous:r.options.Previous}")
	g.P("case ", pkgPdpb.Ident("ChangeKind_CHANGE_KIND_DELETED"), ":return ", p.Bare.Ident("SnapshotOptions"), "{Previous:true}")
	g.P("default:return ", p.Bare.Ident("SnapshotOptions"), "{} } }")
	g.P("func resourceChangeKind(method string) ", pkgPdpb.Ident("ChangeKind"), " {switch method {")
	for _, e := range s.Sorted() {
		if !e.Rpcs().HasGet() {
			continue
		}
		for _, op := range []struct {
			name, kind string
			enabled    bool
		}{
			{"Add", "CREATED", e.Rpcs().HasAdd()},
			// A row each, and each of them made: see `bare.Change.By`.
			{"AddMany", "CREATED", e.Rpcs().HasAddMany()},
			{"Patch", "UPDATED", e.Rpcs().HasPatch()},
			{"Apply", "UPDATED", e.Rpcs().HasApply()},
			{"Erase", "DELETED", e.Rpcs().HasErase()},
		} {
			if op.enabled {
				g.P("case ", root.Ident(e.GoName()+"Service_"+op.name+"_FullMethodName"), ":return ", pkgPdpb.Ident("ChangeKind_CHANGE_KIND_"+op.kind))
			}
		}
	}
	g.P("default:return ", pkgPdpb.Ident("ChangeKind_CHANGE_KIND_UNSPECIFIED"), "} }")
	g.P("func(r resourceRecorder) Record(ctx ", pkgCtx.Ident("Context"), ",s ", p.Bare.Ident("Server"), ",c ", p.Bare.Ident("Change"), ") error {")
	g.P("kind:=resourceChangeKind(c.By);previous:=c.Previous;if kind==", pkgPdpb.Ident("ChangeKind_CHANGE_KIND_UPDATED"), " && !r.options.Previous {previous=nil}")
	g.P("image:=c.Value;if image==nil {image=c.Previous};if image==nil{return nil}")
	g.P("switch image.ProtoReflect().Descriptor().FullName(){")
	var supported []string
	for _, e := range s.Sorted() {
		if e.Rpcs().HasGet() {
			supported = append(supported, strconv.Quote(string(e.FullName())))
		}
	}
	g.P("case ", strings.Join(supported, ","), ":\ndefault:return nil\n}")
	g.P("k,err:=", pkgPdid.Ident("From"), "(keyBytes(c.Key));if err!=nil{return err}")
	g.P("id:=", pkgPdid.Ident("New"), "(OutboxDomain);at:=moment(", pkgTime.Ident("Now"), "())")
	g.P("event,err:=", pkgResource.Ident("Event"), "(id[:],at,c.Method,", pkgWatch.Ident("CallMethod"), "(ctx,c.Method),kind,publicResource(previous),publicResource(c.Value));if err!=nil{return err}")
	g.P("if r.selectEvent!=nil {ok,err:=r.selectEvent(ctx,", pkgProto.Ident("Clone"), "(event).(*", pkgPdpb.Ident("WatchEvent"), "));if err!=nil || !ok{return err}}")
	g.P("doc:=[]byte{};if v:=hidden(k,c.Patch);v!=nil{doc,err=", pkgProto.Ident("Marshal"), "(v);if err!=nil{return err}}")
	g.P("routes,signal,err:=changeRouting(c);if err!=nil{return err}")
	g.P("if r.outbox {")
	g.P("routing,err:=", pkgJSON.Ident("Marshal"), "(routes);if err!=nil{return err}")
	g.P("data,err:=", pkgProto.Ident("Marshal"), "(event);if err!=nil{return err}")
	g.P("var actor,tenant ", pkgPdid.Ident("Id"), ";if f,ok:=", pkgFrame.Ident("From"), "(ctx);ok{actor=f.Actor;tenant=f.Tenant}")
	g.P("if err:=s.Db.Outbox.Create().SetId(id.Uuid()).SetDateCreated(at).SetActorId(actor.Uuid()).SetTenantId(tenant.Uuid()).SetMethod(c.Method).SetBy(c.By).SetObjectId(k.Uuid()).SetPatch(doc).SetEvent(data).SetRoutes(routing).SetSignal(append([]byte{},signal...)).Exec(ctx);err!=nil{return err}")
	g.P("}")
	g.P("if r.w!=nil{r.w.Note(ctx,", pkgWatch.Ident("Change"), "{Method:c.Method,By:c.By,Key:k,Patch:doc,Resource:event,Routes:routes,Signal:signal})};return nil\n}")
}
