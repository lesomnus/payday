package pdgen_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdgen"
)

// TestRelationsSelectWhatAdmissionOffers: the entities `pd.NewRelations`
// lets a pattern select are the ones `pd.Admission` does -- the app's own,
// its tenant and its holder -- and never payday's recording entities, which
// stay in the name table to be read back.
func TestRelationsSelectWhatAdmissionOffers(t *testing.T) {
	x := require.New(t)
	s, p, err := readPlugin(t, map[string]string{"test/schema.proto": inPkg("fleet", ownAll(t)+tenantedRobot)})
	x.NoError(err)

	g := p.NewGeneratedFile("pd.go", "example.com/app/server/pd")
	g.P("package pd")
	g.P()
	paths := pdgen.Paths{Ent: "example.com/app/internal/ent", Bare: "example.com/app/server/bare"}
	pdgen.EmitAdmission(g, s, paths, "example.com/app")
	pdgen.EmitRelationNames(g, s, paths)
	pdgen.EmitNewRelations(g, s)
	b, err := g.Content()
	x.NoError(err)
	out := string(b)

	listed := func(from, open string) []string {
		at := out[strings.Index(out, from):]
		at = at[strings.Index(at, open)+len(open):]
		at = at[:strings.Index(at, "}")]
		return regexp.MustCompile(`"([^"]+)"`).FindAllString(at, -1)
	}
	relations := listed("func NewRelations(", "[]string{")
	x.Equal(listed("func Admission(", "[]string{"), relations)
	x.Contains(relations, `"fleet.Robot"`)
	x.Contains(relations, `"fleet.Tenant"`)
	x.Contains(relations, `"fleet.Holder"`)
	for _, v := range []string{"Audit", "Outbox", "Archived", "Access", "RowSeal", "Owed"} {
		x.NotContains(relations, `"fleet.`+v+`"`)
		x.Contains(out, `Entity: "fleet.`+v+`"`, "%s is not in the name table", v)
	}
}

// TestTheSinkDecidesBeforeItReadsAndCarriesTheGuardAcross: what is
// generated for a Sink with a Guard -- each method of an entity a Guard may
// select decides its rows before it reads, a List keeps its one query, the
// rows a select carried are asked about after -- and every way a Sink is
// copied, into an entity's server or onto a transaction, takes the Guard with
// it: a field left out is a rule the requests there go around. Asserted on
// the generated text; that a Sink with no Guard answers as main's does is
// held by the app's own suite, which runs without one.
func TestTheSinkDecidesBeforeItReadsAndCarriesTheGuardAcross(t *testing.T) {
	x := require.New(t)
	const listed = `
message Cell {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string alias = 4;
  option (orm.message) = {rpc: {get: {}}};
  option (payday.entity) = {domain: 8, erase: {hard: {}}, trail: {recorded: {}}, list: {order: [{field: {name: "id"}}], size: 2, max: 3}};
}
`
	s, p, err := readPlugin(t, map[string]string{"test/schema.proto": inPkg("fleet", ownAll(t)+tenantedRobot+listed)})
	x.NoError(err)

	g := p.NewGeneratedFile("pd.go", "example.com/app/server/pd")
	g.P("package pd")
	g.P()
	pdgen.EmitSink(g, s, pdgen.Paths{Ent: "example.com/app/internal/ent", Bare: "example.com/app/server/bare"}, "example.com/app")
	b, err := g.Content()
	x.NoError(err)
	out := strings.Join(strings.Fields(string(b)), " ")

	x.Contains(out, "func (s Sink) WithRelations(g *relation.Guard) Sink {")
	x.Contains(out, "joined: true, relations: s.relations}")
	x.Contains(out, "return sinkCell{s.Server.Cell(), s.Server.Store, s.w, s.namer, s.joined, s.relations}")
	x.Contains(out, "s.Server.Store.Scope = bare.Scopes{s.Server.Store.Scope, relationsScope{}}")
	x.Contains(out, "func (relationsScope) RobotScope(")

	// By key: decided before the call, by the row's own key, and nothing
	// asked of the row answered -- only of the rows a select carried.
	for _, verb := range []string{"Get", "Patch"} {
		x.Contains(out, "ctx = pdDecide(ctx) named, err := pdNamed(ctx, s.store, s.relations, app.RobotService_"+verb+"_FullMethodName, \"ref\", req)")
	}
	x.Contains(out, "ctx = pdDecide(ctx) named, err := pdNamed(ctx, s.store, s.relations, app.RobotService_Erase_FullMethodName, \"\", req)")
	x.Contains(out, `edges, _, err := pdEdges(s.relations, "fleet.Robot", named) if err != nil { return nil, err } refs, err := s.own(ctx, app.RobotService_Patch_FullMethodName, pdDeny, pdWrite{action: relation.Patch, edges: edges}, named.GetRef())`)
	x.Contains(out, "refs, err := s.own(ctx, app.RobotService_Erase_FullMethodName, pdDeny, pdWrite{action: relation.Erase}, named)")
	x.Contains(out, "refs, err := s.own(ctx, app.RobotService_Get_FullMethodName, pdDeny, pdWrite{}, named.GetRef())")
	// A refused read of the row a call names is answered by the call, before
	// anything of the row is read -- not left to the server behind.
	x.Contains(out, "if r == pdDeny {")
	x.Contains(out, "return nil, s.relations.Unread()")
	x.Contains(out, "s.relations.Carried(ctx, app.RobotService_Get_FullMethodName, v)")
	x.NotContains(out, "pdDecided")
	x.NotContains(out, "shown(")
	x.NotContains(out, "pdAllowed")
	x.NotContains(out, "app.RobotService_Add_FullMethodName, v)")

	// The List decides before its one query, and is otherwise the one
	// query it was.
	list := out[strings.Index(out, "func (s sinkCell) List("):]
	list = list[:strings.Index(list[1:], "func ")+1]
	x.Contains(list, "if ctx, req, err = s.decideList(ctx, req); err != nil {")
	x.Equal(1, strings.Count(list, ".All(ctx)"), "the List reads more than once")
	x.NotContains(out, "listRelated")
	x.NotContains(out, "cursorShown")
	x.Contains(out, "return ctx, req, pdLimit(ctx, s.relations, app.CellService_List_FullMethodName, \"fleet.Cell\")")

	// And nothing of it for an entity a Guard can never ask about.
	x.NotContains(out, "func (s sinkAudit) own(")
	x.NotContains(out, "func (s sinkAudit) decideList(")
	x.Contains(out, "func (relationsScope) AuditScope(ctx context.Context) (predicate.Audit, error) { return nil, nil }")
}

// TestEveryNameOfASelectableEntityIsResolved: a reference by name is resolved
// before SQL matches it, for every entity a Guard may select -- one with no
// Get to read it through too -- and a self-edge named by name is resolved as
// any other row: only the request's own top-level `ref` is left to `own`.
//
// Asserted on the generated text: apptest has neither shape.
func TestEveryNameOfASelectableEntityIsResolved(t *testing.T) {
	x := require.New(t)
	const part = `
message Part {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string alias = 4 [(orm.field) = {unique: true}];
  Part parent = 8 [(orm.edge) = {nullable: true}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}}};
  option (payday.entity) = {domain: 8, erase: {hard: {}}, list: {order: [{field: {name: "id"}}], by: [{name: "ref"}, {name: "parent"}], size: 2, max: 3}};
}
`
	const badge = `
message Badge {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string alias = 4 [(orm.field) = {unique: true}];
  option (orm.message) = {rpc: {patch: {}}};
  option (payday.entity) = {domain: 9, erase: {hard: {}}};
}
`
	s, p, err := readPlugin(t, map[string]string{"test/schema.proto": inPkg("fleet", tenant+part+badge)})
	x.NoError(err)

	g := p.NewGeneratedFile("pd.go", "example.com/app/server/pd")
	g.P("package pd")
	g.P()
	pdgen.EmitSink(g, s, pdgen.Paths{Ent: "example.com/app/internal/ent", Bare: "example.com/app/server/bare"}, "example.com/app")
	b, err := g.Content()
	x.NoError(err)
	out := strings.Join(strings.Fields(string(b)), " ")

	for _, e := range []string{"Part", "Badge", "Tenant"} {
		x.Contains(out, "func pdKeyOf"+e+"(ctx context.Context, st bare.Store, ref *app."+e+"Ref) ([]byte, bool, error) {")
		x.Contains(out, `"fleet.`+e+`Ref": func(`)
	}
	x.NotContains(out, "bare.Server{Store: st}", "a name is read through a Get, which an entity may not have")

	// The own reference by position, not by type.
	x.Contains(out, "if depth == 0 && fd.Name() == top { return true }")
	x.Contains(out, `named, err := pdNamed(ctx, s.store, s.relations, app.PartService_List_FullMethodName, "ref", f)`)
	x.Contains(out, `named, err := pdNamed(ctx, s.store, s.relations, app.PartService_Patch_FullMethodName, "ref", req)`)
	x.NotContains(out, "name == own")
}

// TestTheOwnRowReadsWhatTheWallAnsweredNotWhatAnEdgeWasRewrittenTo: the
// call's own row and the references to other rows a request carries share
// what the call knows of a name, and an entity whose reference can be a name
// and that has an edge to itself can name one name both ways in one call. A
// reference to another row by a name nobody has is rewritten to pdid.None;
// read by the own row as "the wall found a row", it refused a name nobody
// has PermissionDenied, as a refused row's (found by the second review of
// payday#348, in a scratch copy of the test app's code). So what the wall
// answered and what an edge is sent on as are two fields, each read by the
// one that means it, and the own row's refusal of a name asks the first.
//
// Asserted on the generated text: apptest has no entity of this shape, and
// every Sink call opens a decision of its own, so no request of its can name
// one name both ways.
func TestTheOwnRowReadsWhatTheWallAnsweredNotWhatAnEdgeWasRewrittenTo(t *testing.T) {
	x := require.New(t)
	const part = `
message Part {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string alias = 4 [(orm.field) = {unique: true}];
  Part parent = 8 [(orm.edge) = {nullable: true}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}}};
  option (payday.entity) = {domain: 8, erase: {hard: {}}, list: {order: [{field: {name: "id"}}], by: [{name: "ref"}, {name: "parent"}], size: 2, max: 3}};
}
`
	s, p, err := readPlugin(t, map[string]string{"test/schema.proto": inPkg("fleet", tenant+part)})
	x.NoError(err)

	g := p.NewGeneratedFile("pd.go", "example.com/app/server/pd")
	g.P("package pd")
	g.P()
	pdgen.EmitSink(g, s, pdgen.Paths{Ent: "example.com/app/internal/ent", Bare: "example.com/app/server/bare"}, "example.com/app")
	b, err := g.Content()
	x.NoError(err)
	out := strings.Join(strings.Fields(string(b)), " ")

	// Two fields, not one: what the wall answered, and what an edge is.
	resolved := out[strings.Index(out, "type pdResolved struct {"):]
	resolved = resolved[:strings.Index(resolved, "}")]
	for _, field := range []string{" picked bool ", " key []byte found bool ", " to []byte "} {
		x.Contains(resolved, field)
	}
	x.NotContains(out, "d.resolve(", "one cache read as both")

	// The own row asks what the wall answered, and refuses a name only of a
	// row the wall let the caller see by it.
	x.Contains(out, `at, err := d.lookup("fleet.PartRef", v, func() ([]byte, bool, error) { return pdKeyOfPart(ctx, s.store, v) })`)
	x.Contains(out, "if _, ok := s.relations.Identifies(\"fleet.Part\", k); !at.found || !ok { // Nothing, or a row the engine cannot be told of: either way a // name of no row it can answer for, asked about as one. k = none } else { seen[string(k)] = true }")
	x.Contains(out, "case seen[string(k)] && refused[string(k)]:")

	// An edge's reference is rewritten through the same lookup, into `to`.
	x.Contains(out, `to, ok, err := pdDecisionOf(ctx).rewritten("fleet.PartRef", ref, func() ([]byte, bool, error) { return pdKeyOfPart(ctx, st, ref) }, func(at pdResolved) ([]byte, error) {`)
	x.Contains(out, "if v.to != nil { return v.to, true, nil }")

	// One that names nothing is neither rewritten nor decided, and is sent
	// on as it is (payday#356).
	x.Contains(out, "if !v.picked { return nil, false, nil } if v.to != nil {")
	x.Contains(out, "return to, ok, nil },")
	x.Contains(out, "v := d.names[at] v.to = to d.names[at] = v")
}

// TestANameInAnUnselectableEntitysRequestIsResolved: an entity a Guard can
// never select still has its requests' names of rows one can resolved
// before SQL matches them -- a filter over an edge, an edge a Patch moves --
// and its own rows left undecided; an entity whose requests can carry no
// such name gets nothing.
//
// Asserted on the generated text.
func TestANameInAnUnselectableEntitysRequestIsResolved(t *testing.T) {
	x := require.New(t)
	const part = `
message Part {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string alias = 4 [(orm.field) = {unique: true}];
  option (orm.message) = {rpc: {add: {}, get: {}}};
  option (payday.entity) = {domain: 8, erase: {hard: {}}};
}
`
	// Keyed by something other than `id`, so never selectable.
	const note = `
message Note {
  bytes key = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  Part part = 8 [(orm.edge) = {nullable: true}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}}};
  option (payday.entity) = {domain: 9, erase: {hard: {}}, list: {order: [{field: {name: "key"}}], by: [{name: "part"}], size: 2, max: 3}};
}
`
	const lone = `
message Lone {
  bytes key = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  string word = 8;
  option (orm.message) = {rpc: {get: {}, patch: {}}};
  option (payday.entity) = {domain: 10, erase: {hard: {}}, global: {}};
}
`
	s, p, err := readPlugin(t, map[string]string{"test/schema.proto": inPkg("fleet", tenant+part+note+lone)})
	x.NoError(err)

	g := p.NewGeneratedFile("pd.go", "example.com/app/server/pd")
	g.P("package pd")
	g.P()
	pdgen.EmitSink(g, s, pdgen.Paths{Ent: "example.com/app/internal/ent", Bare: "example.com/app/server/bare"}, "example.com/app")
	b, err := g.Content()
	x.NoError(err)
	out := strings.Join(strings.Fields(string(b)), " ")
	method := func(name string) string {
		at := strings.Index(out, "func (s sink"+name+"(")
		if at < 0 {
			return ""
		}
		v := out[at:]
		return v[:strings.Index(v[1:], "func ")+1]
	}

	x.Contains(method("Note) List"), `named, err := pdNamed(ctx, s.store, s.relations, app.NoteService_List_FullMethodName, "", f)`)
	x.Contains(method("Note) Patch"), `named, err := pdNamed(ctx, s.store, s.relations, app.NoteService_Patch_FullMethodName, "", req)`)
	x.NotContains(out, "func (s sinkNote) own(")
	x.NotContains(out, "func (s sinkNote) decideList(")
	// Its Add resolves the names it carries, and is never asked about.
	adds := method("Note) adds")
	x.Contains(adds, `named, err := pdNamed(ctx, s.store, s.relations, by, "", v)`)
	x.NotContains(adds, "s.relations.Check(", "an entity a Guard can never select is asked about its Add")
	x.Contains(method("Note) Add"), "named, nf, _, err := s.adds(ctx, app.NoteService_Add_FullMethodName, req)")
	x.NotContains(out, "func (s sinkLone) Add(", "a wrapper for an Add that can carry no name")
	x.NotContains(method("Lone) Get"), "pdNamed")
	x.NotContains(out, "func (s sinkLone) Patch(", "a wrapper for a request that can carry no name")
}

// TestAHiddenIndexNamesNoRow: a hidden unique index is kept unique by the
// database and is no member of the entity's reference
// (protoc-gen-orm-service#10), so a reference to a Bin names a row by its key
// alone, and a request that holds one carries no name to resolve -- nor one of
// the tenant the index spans. Slip's Patch and List are then what they are of
// an entity whose requests carry no name: no wrapper for the Patch, and no
// resolution in the List. The same index visible is a name, and both resolve
// it, which is what says the test reads the right text.
func TestAHiddenIndexNamesNoRow(t *testing.T) {
	for _, hidden := range []bool{true, false} {
		t.Run(map[bool]string{true: "hidden", false: "visible"}[hidden], func(t *testing.T) {
			x := require.New(t)
			bin := strings.ReplaceAll(`
message Bin {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string serial = 8;
  option (orm.message) = {
    rpc: {add: {}, get: {}}
    indexes: [{name: "serial", refs: [{name: "tenant", number: 2}, {name: "serial", number: 8}], unique: true, hidden: HIDDEN}]
  };
  option (payday.entity) = {domain: 8, erase: {hard: {}}};
}
`, "HIDDEN", map[bool]string{true: "true", false: "false"}[hidden])
			// Keyed by something other than `id`, so never selectable.
			const slip = `
message Slip {
  bytes key = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Bin bin = 8 [(orm.edge) = {nullable: true}];
  option (orm.message) = {rpc: {get: {}, patch: {}}};
  option (payday.entity) = {domain: 9, erase: {hard: {}}, global: {}, list: {order: [{field: {name: "key"}}], by: [{name: "bin"}], size: 2, max: 3}};
}
`
			s, p, err := readPlugin(t, map[string]string{"test/schema.proto": inPkg("fleet", tenant+bin+slip)})
			x.NoError(err)

			g := p.NewGeneratedFile("pd.go", "example.com/app/server/pd")
			g.P("package pd")
			g.P()
			pdgen.EmitSink(g, s, pdgen.Paths{Ent: "example.com/app/internal/ent", Bare: "example.com/app/server/bare"}, "example.com/app")
			b, err := g.Content()
			x.NoError(err)
			out := strings.Join(strings.Fields(string(b)), " ")
			method := func(name string) string {
				at := strings.Index(out, "func (s sink"+name+"(")
				if at < 0 {
					return ""
				}
				v := out[at:]
				return v[:strings.Index(v[1:], "func ")+1]
			}

			if hidden {
				x.NotContains(out, "func (s sinkSlip) Patch(", "a wrapper for a request that can carry no name")
				x.NotContains(method("Slip) List"), "pdNamed")
				return
			}
			x.Contains(method("Slip) Patch"), `named, err := pdNamed(ctx, s.store, s.relations, app.SlipService_Patch_FullMethodName, "", req)`)
			x.Contains(method("Slip) List"), `named, err := pdNamed(ctx, s.store, s.relations, app.SlipService_List_FullMethodName, "", f)`)
		})
	}
}

// TestTheStreamsProjectorIsTheSinksAndTheFunctionIsWhatItWas: the walled
// sink makes the resource stream's projector from its own database, scope
// and relations, and the function an app's `serve.go` already calls keeps its
// signature and asks no relations -- the same body, given none. An image of an
// entity a Guard may select is asked about after the scope let it through,
// before it is answered; one of an entity a Guard can never select, payday's
// trail, is not.
//
// Asserted on the generated text; what the projector does is held by the
// app's own suite (internal/apptest/cmd/relation_resource_test.go).
func TestTheStreamsProjectorIsTheSinksAndTheFunctionIsWhatItWas(t *testing.T) {
	x := require.New(t)
	s, p, err := readPlugin(t, map[string]string{"test/schema.proto": inPkg("fleet", ownAll(t)+tenantedRobot)})
	x.NoError(err)

	g := p.NewGeneratedFile("pd.go", "example.com/app/server/pd")
	g.P("package pd")
	g.P()
	paths := pdgen.Paths{Ent: "example.com/app/internal/ent", Bare: "example.com/app/server/bare"}
	pdgen.EmitSink(g, s, paths, "example.com/app")
	pdgen.EmitResources(g, s, paths, "example.com/app")
	b, err := g.Content()
	x.NoError(err)
	out := strings.Join(strings.Fields(string(b)), " ")
	body := func(from string) string {
		at := strings.Index(out, from)
		x.GreaterOrEqual(at, 0, "%s is not written", from)
		v := out[at:]
		if end := strings.Index(v, " case *"); end >= 0 {
			v = v[:end]
		}
		return v
	}

	x.Contains(out, "func (s Sink) ResourceProjector(guard resource.Guard) resource.Project { return resourceProjector(s.Server.Store.Db, s.Server.Store.Scope, guard, s.relations) }")
	x.Contains(out, "func ResourceProjector(db *ent.Client, scope bare.Scope, guard resource.Guard) resource.Project { return resourceProjector(db, scope, guard, nil) }")

	robot := body("case *app.Robot:")
	scoped := strings.Index(robot, ".Exist(ctx)")
	asked := strings.Index(robot, `if relations != nil { if ok, err := resourceReadable(ctx, relations, app.RobotService_Get_FullMethodName, "fleet.Robot", v.GetId()); err != nil || !ok { return nil, err } }`)
	x.Greater(asked, scoped, "asked before the scope, or not at all")
	x.Less(asked, strings.Index(robot, "return publicResource(v), nil"))
	x.NotContains(body("case *app.Audit:"), "resourceReadable")
}

// TestAWriteIsAskedWithTheEdgesItSets: an Add of an entity a Guard may select
// asks, before the server behind, with the edges its request sets -- one
// with an alias of its own in its alias's Add, one without in an Add of its
// own, an AddMany in one Check for every item -- and an Apply asks with the
// edges its document moves, compiled against the entity, which an entity
// with no alias of its own is now given to compile against.
//
// Asserted on the generated text: apptest has no selectable entity that
// applies without an alias. What a write asks is held by the app's own
// suite (internal/apptest/cmd/relation_write_test.go).
func TestAWriteIsAskedWithTheEdgesItSets(t *testing.T) {
	x := require.New(t)
	const part = `
message Part {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  Part parent = 8 [(orm.edge) = {nullable: true}];
  option (orm.message) = {rpc: {add: {many: {}}, get: {}, apply: {}}};
  option (payday.entity) = {domain: 8, erase: {hard: {}}};
}
`
	s, p, err := readPlugin(t, map[string]string{"test/schema.proto": inPkg("fleet", tenant+part)})
	x.NoError(err)

	g := p.NewGeneratedFile("pd.go", "example.com/app/server/pd")
	g.P("package pd")
	g.P()
	pdgen.EmitSink(g, s, pdgen.Paths{Ent: "example.com/app/internal/ent", Bare: "example.com/app/server/bare"}, "example.com/app")
	b, err := g.Content()
	x.NoError(err)
	out := strings.Join(strings.Fields(string(b)), " ")
	method := func(name string) string {
		at := strings.Index(out, "func (s sink"+name+"(")
		x.GreaterOrEqual(at, 0, "%s is not written", name)
		v := out[at:]
		return v[:strings.Index(v[1:], "func ")+1]
	}

	add := method("Part) Add")
	asked := strings.Index(add, "named, nf, _, err := s.adds(ctx, app.PartService_Add_FullMethodName, req)")
	x.GreaterOrEqual(asked, 0)
	x.Less(asked, strings.Index(add, "res, err := s.PartServiceServer.Add(ctx, req)"))
	x.Contains(add, "if s.relations != nil { err = pdAddAnswered(ctx, false, err) }")
	many := method("Part) AddMany")
	x.Contains(many, "if s.relations != nil && len(req.GetItems()) <= bare.PartAddManyMax {")
	x.Contains(many, "named, nf, at, err := s.adds(ctx, app.PartService_AddMany_FullMethodName, req.GetItems()...)")
	x.Contains(many, "err = bare.ItemError(at, err)")
	x.Contains(method("Part) adds"), `items[i] = relation.Item{Action: relation.Add, Entity: "fleet.Part", Object: id, Edges: edges}`)

	apply := method("Part) Apply")
	x.Contains(apply, `if plan, err := ormpatch.Compile(sinkPartEntity, named.GetPatch()); err == nil { edges, cleared = pdApplied(s.relations, "fleet.Part", plan) }`)
	x.Contains(apply, "refs, err := s.own(ctx, app.PartService_Apply_FullMethodName, pdDeny, pdWrite{action: relation.Patch, edges: edges, cleared: cleared}, named.GetRef())")
	x.Contains(out, `var sinkPartEntity = ormpatch.MustEntityOf((*app.Part)(nil).ProtoReflect().Descriptor().ParentFile(), "Part")`)
}

// TestAWriteCarriesTheEdgesItClears: a Patch and an Apply of an entity whose
// row holds an edge that can be cleared carry the fields of the edges they
// clear beside the ones they set -- a Patch's off its `<edge>_null`, which
// wins over the edge set beside it, as the server behind reads it; an
// Apply's off the plan its document compiles to -- and an entity with no such
// edge carries nothing of it. An Add discards what pdEdges says it clears.
//
// Asserted on the generated text; what reaches an adapter is held by the
// app's own suite (internal/apptest/cmd/relation_write_test.go).
func TestAWriteCarriesTheEdgesItClears(t *testing.T) {
	x := require.New(t)
	const part = `
message Part {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  Part parent = 8 [(orm.edge) = {nullable: true}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, apply: {}}};
  option (payday.entity) = {domain: 8, erase: {hard: {}}};
}
`
	// Its one edge is immutable, and its own nullable column is no edge.
	const badge = `
message Badge {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string note = 8 [(orm.field) = {nullable: true}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, apply: {}}};
  option (payday.entity) = {domain: 9, erase: {hard: {}}};
}
`
	s, p, err := readPlugin(t, map[string]string{"test/schema.proto": inPkg("fleet", tenant+part+badge)})
	x.NoError(err)

	g := p.NewGeneratedFile("pd.go", "example.com/app/server/pd")
	g.P("package pd")
	g.P()
	pdgen.EmitSink(g, s, pdgen.Paths{Ent: "example.com/app/internal/ent", Bare: "example.com/app/server/bare"}, "example.com/app")
	b, err := g.Content()
	x.NoError(err)
	out := strings.Join(strings.Fields(string(b)), " ")
	method := func(name string) string {
		at := strings.Index(out, "func (s sink"+name+"(")
		x.GreaterOrEqual(at, 0, "%s is not written", name)
		v := out[at:]
		return v[:strings.Index(v[1:], "func ")+1]
	}
	function := func(name string) string {
		at := strings.Index(out, "func "+name+"(")
		x.GreaterOrEqual(at, 0, "%s is not written", name)
		v := out[at:]
		return v[:strings.Index(v[1:], "func ")+1]
	}

	x.Contains(method("Part) Patch"), `edges, cleared, err := pdEdges(s.relations, "fleet.Part", named)`)
	x.Contains(method("Part) Patch"), "pdWrite{action: relation.Patch, edges: edges, cleared: cleared}")
	x.Contains(method("Part) Apply"), `var edges []relation.Link var cleared []string if plan, err := ormpatch.Compile(sinkPartEntity, named.GetPatch()); err == nil { edges, cleared = pdApplied(s.relations, "fleet.Part", plan) }`)
	x.Contains(method("Part) Apply"), "pdWrite{action: relation.Patch, edges: edges, cleared: cleared}")
	x.Contains(out, "action relation.Action edges []relation.Link cleared []string }")
	x.Contains(out, "relation.Item{Action: w.action, Entity: entity, Object: v, Edges: w.edges, Cleared: w.cleared}")

	// Nothing of it for the entity that has nothing to clear.
	for _, verb := range []string{"Patch", "Apply"} {
		x.NotContains(method("Badge) "+verb), "cleared", "%s of an entity with no edge to clear", verb)
	}
	x.Contains(method("Badge) Patch"), `edges, _, err := pdEdges(s.relations, "fleet.Badge", named)`)
	x.Contains(method("Badge) Apply"), `edges, _ = pdApplied(s.relations, "fleet.Badge", plan)`)
	// And an Add clears nothing.
	x.Contains(method("Part) adds"), `edges, _, err := pdEdges(s.relations, "fleet.Part", v)`)
	x.Contains(method("Part) adds"), `relation.Item{Action: relation.Add, Entity: "fleet.Part", Object: id, Edges: edges}`)

	// The clear is read before the edge, and wins over it.
	edges := function("pdEdges")
	null := strings.Index(edges, `if null := fs.ByName(protoreflect.Name(e.Field + "_null")); null != nil && null.Kind() == protoreflect.BoolKind && !null.IsList() && v.Get(null).Bool() { cleared = append(cleared, e.Field) continue }`)
	x.GreaterOrEqual(null, 0)
	x.Less(null, strings.Index(edges, "out = append(out, l)"))
	x.Contains(edges, "return out, cleared, err")
	applied := function("pdApplied")
	x.Contains(applied, "case ormpatch.SetEdge:")
	x.Contains(applied, "case ormpatch.ClearEdge: cleared = append(cleared, e.Field)")
	x.Contains(applied, "return out, cleared")
}
