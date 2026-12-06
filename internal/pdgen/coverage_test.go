package pdgen_test

import (
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/protobuf-orm/protobuf-orm/graph"
	"github.com/protobuf-orm/protobuf-orm/ormpb"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdgen"
	"github.com/lesomnus/payday/pdpb"
)

// decides is which entities the relations may decide, stated once: what
// admission offers -- the app's own entities, its tenant and its holder -- of
// those named by a payday identifier, a uuid `id`, which is what an item
// carries. Not payday's recording entities, whose rows are consequences of
// other writes, nor notify's records. An entity keyed otherwise is refused
// when the schema is read, so the key is asked here only to say the rule.
//
// Everything the generator writes about the relations is compared with this,
// so that an entity cannot fall out of them without this changing too.
func decides(v *pdgen.Entity) bool {
	switch v.Own {
	case pdpb.Own_OWN_UNSPECIFIED, pdpb.Own_OWN_TENANT, pdpb.Own_OWN_HOLDER:
	default:
		return false
	}
	k := v.Key()
	return k != nil && k.Name() == "id" && k.Type() == ormpb.Type_TYPE_UUID
}

// covered is a schema of every shape the relations meet: payday's own, a
// listed and watched entity with every write, one whose list names its rows
// by an edge too, one with a write and no Get, and one listed with no filter
// at all. Note and Lone were keyed by something other than an identifier,
// which is refused now; they stay, keyed as every entity is.
const covered = `
message Gauge {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string alias = 4;
  google.protobuf.Timestamp date_updated = 13 [(orm.field) = {version: {}}];
  option (orm.message) = {rpc: {add: {many: {}}, get: {}, patch: {}, apply: {}, erase: {}}};
  option (payday.entity) = {domain: 13, tenanted: {via: "tenant"}, erase: {hard: {}}, list: {order: [{field: {name: "id"}}], by: [{name: "ref"}], size: 2, max: 3}, watch: {}};
}
message Part {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string alias = 4 [(orm.field) = {unique: true}];
  Part parent = 8 [(orm.edge) = {nullable: true}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}}};
  option (payday.entity) = {domain: 8, erase: {hard: {}}, list: {order: [{field: {name: "id"}}], by: [{name: "ref"}, {name: "parent"}], size: 2, max: 3}};
}
message Badge {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string alias = 4 [(orm.field) = {unique: true}];
  option (orm.message) = {rpc: {patch: {}}};
  option (payday.entity) = {domain: 9, erase: {hard: {}}};
}
message Cell {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string alias = 4;
  option (orm.message) = {rpc: {get: {}}};
  option (payday.entity) = {domain: 12, erase: {hard: {}}, trail: {recorded: {}}, list: {order: [{field: {name: "id"}}], size: 2, max: 3}};
}
message Note {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  Part part = 8 [(orm.edge) = {nullable: true}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}}};
  option (payday.entity) = {domain: 10, erase: {hard: {}}, list: {order: [{field: {name: "id"}}], by: [{name: "part"}], size: 2, max: 3}};
}
message Lone {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  string word = 8;
  option (orm.message) = {rpc: {get: {}, patch: {}}};
  option (payday.entity) = {domain: 11, erase: {hard: {}}, global: {}};
}
`

// TestNoGeneratedPathOfADecidedEntityGetsRoundTheRelations answers one of the
// three questions the relations are held to: is the sink's behaviour
// generated for every entity? Walking the schema the generator is given --
// not a list of names -- for every entity the relations decide, each piece of
// the template is emitted: every operation decides before the server behind,
// by its own method and with the write it makes, after resolving its names;
// a List decides its keys and narrows an open one by the Lister; the
// relations scope keeps out the refused keys and all but what the Lister
// listed; a Get and a List ask about what they carried; `own` asks a name's
// key; a Watch resolves and reads back through the sink's own Get and List;
// the resource projector asks; and the entities decided are the ones
// [decides] says. The operations are the generator's own table of them
// (`graph.RpcMap`) and payday's List and Watch, so a verb added upstream is
// one this fails for until it is held here.
//
// On the text, which shows that a piece is there and not that it is right:
// text that holds the expected call beside a wrong argument passes. Whether
// the sink behaves rightly is held by payday's tests of one entity in depth
// (internal/apptest/cmd/relation_*_test.go); whether every RPC of an app is
// asked, by the app's walk (pdtest.Covered).
func TestNoGeneratedPathOfADecidedEntityGetsRoundTheRelations(t *testing.T) {
	x := require.New(t)
	s, p, err := readPlugin(t, map[string]string{"test/schema.proto": inPkg("fleet", ownAll(t)+tenantedRobot+covered)})
	x.NoError(err)

	g := p.NewGeneratedFile("pd.go", "example.com/app/server/pd")
	g.P("package pd")
	g.P()
	paths := pdgen.Paths{Ent: "example.com/app/internal/ent", Bare: "example.com/app/server/bare"}
	pdgen.EmitWall(g, s, paths)
	pdgen.EmitSink(g, s, paths, "example.com/app")
	pdgen.EmitResources(g, s, paths, "example.com/app")
	pdgen.EmitRelationNames(g, s, paths)
	pdgen.EmitNewRelations(g, s)
	b, err := g.Content()
	x.NoError(err)
	out := strings.Join(strings.Fields(string(b)), " ")

	// from is the text from `start` to the first `end` after it, or "".
	from := func(start, end string) string {
		at := strings.Index(out, start)
		if at < 0 {
			return ""
		}
		v := out[at:]
		if n := strings.Index(v[len(start):], end); n >= 0 {
			v = v[:len(start)+n]
		}
		return v
	}
	method := func(e, name string) string { return from("func (s sink"+e+") "+name+"(", " func ") }
	// first says whether `a` is in `body`, and before `b`.
	first := func(body, a, b string) bool {
		i, j := strings.Index(body, a), strings.Index(body, b)
		return i >= 0 && j >= 0 && i < j
	}

	selectable := regexp.MustCompile(`"([^"]+)"`).FindAllStringSubmatch(from("func NewRelations(", "}"), -1)
	eligible := map[string]bool{}
	for _, v := range selectable {
		eligible[v[1]] = true
	}

	verbs := []string{}
	rt := reflect.TypeFor[graph.RpcMap]()
	for i := range rt.NumMethod() {
		if v, ok := strings.CutPrefix(rt.Method(i).Name, "Has"); ok {
			verbs = append(verbs, v)
		}
	}
	x.NotEmpty(verbs)

	decided, walked := 0, 0
	for _, v := range s.Sorted() {
		e, full := v.GoName(), string(v.FullName())
		t.Run(full, func(t *testing.T) {
			x := require.New(t)
			ok := decides(v)
			x.Equal(ok, eligible[full], "NewRelations offers %s otherwise than the rule says", full)

			// The relations scope has a method for every entity the wall has
			// one for, and it narrows exactly the decided ones.
			x.Contains(out, "func (wall) "+e+"Scope(")
			scope := from("func (relationsScope) "+e+"Scope(", " func ")
			x.NotEmpty(scope, "the wall has a %sScope and the relations scope does not", e)
			x.Equal(ok, strings.Contains(scope, `pdDecisionOf(ctx).of("`+full+`")`), "the relations scope of %s", full)
			if ok {
				// Both halves of what a call decided: the keys it must not
				// match, and, for an open List, the only ones it may.
				x.True(first(scope, "for i, v := range out {", ".IdNotIn(ks...))"), "the relations scope of %s does not keep the refused keys out:\n%s", full, scope)
				x.True(first(scope, "for i, v := range only {", ".IdIn(ks...))"), "the relations scope of %s does not keep to what the Lister listed:\n%s", full, scope)
			}

			// The projector asks in the branch of every decided entity it has
			// one for, and in no other.
			branch := from("case *app."+e+":", " case *")
			if end := strings.Index(branch, " default:"); end >= 0 {
				branch = branch[:end]
			}
			if ok && v.Rpcs().HasGet() {
				x.NotEmpty(branch, "the projector has no branch of %s, which has a Get", full)
			}
			if v.Rpcs().HasGet() && branch != "" {
				ask := `resourceReadable(ctx, relations, app.` + e + `Service_Get_FullMethodName, "` + full + `", v.GetId())`
				x.Equal(ok, strings.Contains(branch, ask), "the projector's branch of %s", full)
				if ok {
					x.True(first(branch, ".Exist(ctx)", ask) && first(branch, ask, "return publicResource(v), nil"), "the projector asks of %s outside the scope and the answer", full)
				}
			}

			if !ok {
				x.Empty(method(e, "own"), "%s, which the relations do not decide, decides its rows", full)
				x.Empty(method(e, "decideList"))
				x.NotContains(method(e, "adds"), "s.relations.Check(")
				return
			}
			decided++

			rpcs := reflect.ValueOf(v.Rpcs())
			present := []string{}
			for _, verb := range verbs {
				if rpcs.MethodByName("Has" + verb).Call(nil)[0].Bool() {
					present = append(present, verb)
				}
			}
			if v.List != nil {
				present = append(present, "List")
			}
			if v.Watch {
				present = append(present, "Watch")
			}

			by := func(verb string) string { return "app." + e + "Service_" + verb + "_FullMethodName" }
			behind := func(verb string) string { return "s." + e + "ServiceServer." + verb + "(ctx, req)" }
			for _, verb := range present {
				walked++
				body := method(e, verb)
				x.NotEmpty(body, "the sink writes no %s of %s: the server behind answers it, asking nothing", verb, full)
				if verb == "Get" && strings.Contains(body, "pdStepOf(") {
					// The one read that goes round them, by design: the
					// gate's of a row a write's name goes through, which is
					// the scope's question alone (`pdStep`). Exactly that
					// request, answered by the server behind and nothing
					// else; every other Get is held to what follows.
					step := "if pdStepOf(ctx, req) { return " + behind(verb) + " } "
					x.Equal(1, strings.Count(body, "pdStepOf("), "the Get of %s:\n%s", full, body)
					x.Contains(body, step, "the Get of %s answers the gate's read of a step otherwise than from the server behind:\n%s", full, body)
					body = strings.Replace(body, step, "", 1)
				}
				switch verb {
				case "Get", "Patch", "Apply", "Erase":
					// Asked by its own method, with the write it makes beside
					// the read: a Get none, a Patch and an Apply a patch --
					// with what it clears, of an entity that has an edge to
					// clear -- an Erase an erase.
					write := map[string]string{"Get": "pdWrite{}, ", "Patch": "pdWrite{action: relation.Patch, edges: edges", "Apply": "pdWrite{action: relation.Patch, edges: edges", "Erase": "pdWrite{action: relation.Erase}, "}[verb]
					asked := "s.own(ctx, " + by(verb) + ", pdDeny, " + write
					x.True(first(body, asked, behind(verb)), "%s of %s reaches the server behind without asking, by its own method, the write it makes:\n%s", verb, full, body)
					// The names its request carries, resolved by the same
					// method before it asks.
					x.True(first(body, "named, err := pdNamed(ctx, s.store, s.relations, "+by(verb)+", ", asked), "%s of %s does not resolve the names its request carries before it asks", verb, full)
					if verb == "Get" {
						// What a select carried, asked after the read.
						x.True(first(body, behind(verb), "s.relations.Carried(ctx, "+by(verb)+", v)"), "the Get of %s does not ask about the rows a select carried:\n%s", full, body)
					}
				case "Add", "AddMany":
					asked := "s.adds(ctx, " + by(verb) + ", "
					x.True(first(body, asked, behind(verb)), "%s of %s reaches the server behind without asking:\n%s", verb, full, body)
					x.Contains(method(e, "adds"), "allowed, err := s.relations.Check(ctx, by, items)")
				case "List":
					x.True(first(body, "s.decideList(ctx, req)", ".All(ctx)"), "the List of %s reads without deciding:\n%s", full, body)
					x.True(first(body, ".All(ctx)", "s.relations.Carried(ctx, "+by("List")+", rows...)"), "the List of %s does not ask about the rows a select or its `with` carried:\n%s", full, body)
					decide := method(e, "decideList")
					x.Contains(decide, "pdLimit(ctx, s.relations, "+by("List")+", \""+full+"\")", "an open List of %s is not narrowed", full)
					if slices.ContainsFunc(v.List.By, func(b pdgen.By) bool { return b.Ref }) {
						// A List naming its rows by ref decides those keys, and
						// sends on what it decided.
						x.True(first(decide, "refs, err := s.own(ctx, "+by("List")+", pdLeave, pdWrite{}, refs...)", "f.SetRef(refs[0])"), "a List of %s naming its rows does not decide them:\n%s", full, decide)
					}
				case "Watch":
					x.Contains(body, "s.watch"+e+"Keys(ctx, fs)")
					for name, read := range map[string]string{"watch" + e + "Keys": "s.Get(ctx, ", "watchRead": "s.Get(ctx, ", "watchNow": "s.List(ctx, "} {
						m := method(e, name)
						x.Contains(m, read, "the Watch of %s does not read through the sink's own decided %s", full, name)
						x.NotContains(m, "ServiceServer.", "the Watch of %s reads the server behind", full)
					}
				default:
					t.Errorf("the generator writes a %s of %s, and this does not know what it asks: hold it to the relations here", verb, full)
				}
			}

			// What each by-key operation asks through: the decision, asked
			// of the Guard before any query.
			own := method(e, "own")
			if own != "" {
				x.True(first(own, `if !s.relations.Decides(ctx, by, "`+full+`") {`, "pdExclude(ctx, s.relations, by, "), "own of %s", full)
				x.Contains(own, "return nil, s.relations.Unread()")
				// A name is looked up, and its key asked about with the
				// keys, in the one Check.
				x.True(first(own, "at, err := d.lookup(", "keys = append(keys, k) named = append(named, i)"), "own of %s does not resolve a name", full)
				x.True(first(own, "keys = append(keys, k) named = append(named, i)", `refused, denied, err := pdExclude(ctx, s.relations, by, "`+full+`", w, keys)`), "own of %s does not ask about the key a name resolved to:\n%s", full, own)
			}
		})
	}
	// Written once for every entity: what the call decided is kept, and
	// read by the scope.
	exclude := from("func pdExclude(", " func ")
	x.True(first(exclude, "allowed, err := g.Check(ctx, by, items)", "refused[string(v.Object[:])] = true"), "pdExclude does not refuse what the Guard refused:\n%s", exclude)
	x.Contains(exclude, "for k := range refused { d.out[entity] = append(d.out[entity], pdid.Id([]byte(k))) }", "pdExclude does not keep the refused keys for the scope")
	limit := from("func pdLimit(", " func ")
	x.True(first(limit, "ids, all, err := g.Readable(ctx, by, entity)", "d.only[entity] = append([]pdid.Id{}, ids...)"), "pdLimit does not keep what the Lister listed for the scope:\n%s", limit)
	x.Contains(from("func (d *pdDecision) of(", " func "), "return d.out[entity], only, limited")

	x.NotZero(decided, "no entity is decided, so this proved nothing")
	x.NotZero(walked)
}
