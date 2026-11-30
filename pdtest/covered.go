package pdtest

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/relation"
)

// Coverage is what [Covered] is given of an app: how to serve it with an
// engine, the engine that refuses, and the RPCs it does not call.
type Coverage struct {
	// Engine is what the first walk asks: one that refuses everything --
	// `NewEngine(t).RefuseAll()`, or the adapter of a real engine that
	// holds no relationships. When it is a [relation.Lister] too, the walk
	// is made again with it as a Checker alone. The other walks are asked of
	// an [Engine] the walk scripts, unless EngineOnly leaves them out.
	Engine relation.Checker

	// Serve serves the app on a database of its own, with a Guard made from
	// `engine` for every entity it may select (`*.*`) installed on the
	// walled sink, as the app installs one. It is called once a walk, so
	// each walk starts from what Serve makes: empty but for what an ordinary
	// caller needs to be one.
	Serve func(t *testing.T, engine relation.Checker) Served

	// Except is every RPC the walk does not call, each with why. By full
	// method (`/app.RobotService/Move`), any RPC: one of the app's own,
	// which generated code cannot see into; one of payday's, such as the
	// resource stream; an operation something before the relations refuses
	// to every caller. By service (`app.AuditService`), only the generated
	// operations of an entity the relations do not decide: any other method
	// of that service -- one added tomorrow -- still needs a line of its own.
	//
	// The walk fails for an RPC served that is neither walked nor excepted,
	// and for an exception that excepts nothing served.
	Except map[string]string

	// EngineOnly makes only the walks asked of Engine -- refusing, and again
	// with no Lister -- and none of those asked of an [Engine] the walk
	// scripts. It is for Engine an adapter of a real engine, which no walk
	// can script: the scripted walks would be the fake's again, and a test of
	// their own already.
	EngineOnly bool
}

// Served is an app [Coverage.Serve] served.
type Served struct {
	// Server is what is walked: every service registered on it, as the app
	// registers them for its callers.
	Server *grpc.Server

	// Guard is the one installed on the walled sink, asked which entities it
	// decides.
	Guard *relation.Guard

	// Caller is `ctx` as an ordinary authenticated caller sends it: the
	// credential the app's interceptors turn into a frame.
	Caller func(ctx context.Context) context.Context

	// Tenant is the caller's tenant. An Add's reference to the tenant entity
	// is set to it: the tenant is the one other row every app has, and an
	// Add of an entity that must name its tenant -- payday's Holder -- is
	// refused for want of one before the relations are asked. No other
	// reference is set; an Add that needs one is refused before it asks, and
	// is excepted.
	Tenant pdid.Id

	// Rows is how many rows the database holds, of every table, the trail's
	// among them: the same before and after a refused call, or it wrote.
	Rows func(ctx context.Context) (int, error)

	// Row, when the app gives it, makes a row of `entity` the caller can
	// see, with the app's own fixtures, and false for an entity it has none
	// for. An entity walked with a row is held to what only a row shows --
	// what a List, a name and a select answer of it; one walked without is
	// held only to what it asks. The test's log says which were which.
	Row func(ctx context.Context, entity string) (Row, bool, error)
}

// Row is a row [Served.Row] made.
type Row struct {
	// Key is its identifier.
	Key pdid.Id

	// Name is a reference of its entity's (`app.RobotRef`) naming it by
	// anything but its key -- an alias, a slug -- or nil when it has none.
	Name proto.Message
}

// Covered asks of an app the one question its own tests can answer: is
// every RPC it serves asked about, and is the answer used? Whether the sink
// behaves rightly is held by payday's own tests of one entity in depth, and
// whether that behaviour is generated for every entity by payday's generator
// test, on the generated text; an app has no copy of either, and relies on
// them because its sink comes from the same generator. This is the part
// that is the app's.
//
// It walks every service registered on the server, by its descriptors -- not
// a list -- and calls each generated operation of an entity the Guard decides
// with a key of that entity's domain that nobody made; a call that names a
// row by key asks the engine before it looks for the row, so what it asks
// and what it answers are there to see with no row behind the key. Every
// walk holds each call to:
//
//   - one Check by the operation's own method (`Query.By`; a Watch's by its
//     entity's Get), under the RPC dispatched (`Query.Method`), whose items
//     are, by action, entity and object: a Get a read; a Patch and an Apply
//     a read and a patch; an Erase a read and an erase; an Add an add of the
//     key, and an AddMany of two items an add of each. Each add carries the
//     edge to the caller's tenant the walk set ([Served.Tenant]); no other
//     edge is held -- one a Patch moves, an Apply's document -- which is
//     payday's own tests'. Any other Check of the call reads, and nothing of
//     the key;
//   - nothing written by a call refused, by the row counts ([Served.Rows]).
//
// The walks:
//
//   - **refusing**, through [Coverage.Engine]: the by-key calls and a Watch
//     opened on the key are the refused read; an Add and an AddMany the
//     refused write -- or, when the tenant they name is an entity the
//     relations decide, the gate's refused read of it; an open List an
//     empty page that asked the Lister, and Unimplemented when the walk is
//     made again with no Lister;
//   - **allowing**, through an engine that allows everything: nothing is
//     PermissionDenied, so the refusals were the relations';
//   - **reads allowed, writes refused**: an Add and an AddMany are the
//     refused write, and every other call answers with the code the allowing
//     walk got, which it must have run first;
//   - **with rows**, when [Served.Row] is given, for each entity it makes a
//     row of, through an engine scripted case by case: a read refused, by key
//     and by the row's name where it has one, is the refused read; a write
//     refused of the row, its read allowed, by key and by name, is the
//     refused write; each of those wrote nothing, by the row counts and, where
//     the entity has a Get, by a Get of the row; a List naming the row by key,
//     its first page, shows it allowed and not refused; an open List's first
//     page, the Lister listing the row alone, is that row and, listing
//     nothing, empty; a Watch opened on the row refused is refused; and a row
//     a Get selecting every edge carries, refused, comes back as its
//     reference, or is left out of a list edge.
//
// An entity walked without a row is held to what it asks and under which
// method; nothing in the walk shows its answer is used. The log lists those,
// and of the ones with a row, those that could be named and were given no
// name, those with no List by key, those with no Get, and every operation of
// a decided entity that was excepted -- what was not proven here.
//
// Not held at all, and the app's to test: the RPCs it excepts, which read and
// write whatever their code does; the resource stream, which reads through
// no Get; paging past the first page; a List's carried rows; and an open
// Watch's read-back of a row refused after it opened.
func Covered(t *testing.T, c Coverage) {
	t.Helper()
	answered := map[string]codes.Code{}
	type run struct {
		name  string
		as    relation.Checker
		walk  func(*walker, *testing.T)
		first bool
	}
	runs := []run{{"refusing", c.Engine, (*walker).refusing, true}}
	if _, ok := c.Engine.(relation.Lister); ok {
		runs = append(runs, run{"refusing, with no Lister", hidden{c.Engine}, (*walker).refusing, false})
	}
	if !c.EngineOnly {
		runs = append(runs,
			run{"allowing", nil, func(w *walker, t *testing.T) { w.allowing(t, answered) }, false},
			run{"reads allowed, writes refused", nil, func(w *walker, t *testing.T) { w.writesRefused(t, answered) }, false},
			run{"with rows", nil, (*walker).withRows, false},
		)
	}
	for _, r := range runs {
		t.Run(r.name, func(t *testing.T) {
			var e *Engine
			if r.as == nil {
				e = NewEngine(t)
				r.as = e
			}
			rec := recorded(r.as)
			s := c.Serve(t, rec.as())
			w := &walker{c: c, s: s, rec: rec, e: e, conn: Serve(t, s.Server)}
			w.classify(t, r.first)
			r.walk(w, t)
		})
	}
}

// refusedWrite is the words [relation.Guard.Refused] answers in, which it does
// not export; TestRefusedWriteIsTheGuards holds the two together.
const refusedWrite = "relations: this caller may not make this write"

// refusedRead is [relation.Guard.Unread]'s words, for an AddMany's item, which
// carries them after `items[i]: ` and so is not [relation.IsUnread].
const refusedRead = "relations: this caller may not read this"

// verbs are the operations payday generates of an entity, and the request
// each takes, after the entity's name.
var verbs = map[string]string{
	"Get":     "GetRequest",
	"Patch":   "PatchRequest",
	"Apply":   "ApplyRequest",
	"Erase":   "Ref",
	"Add":     "AddRequest",
	"AddMany": "AddManyRequest",
	"List":    "ListRequest",
	"Watch":   "WatchRequest",
}

// operation is a generated operation of an entity.
type operation struct {
	method protoreflect.MethodDescriptor
	svc    string
	full   string
	entity string
	verb   string
}

// sibling is the full method of `verb` of the same service.
func (op operation) sibling(verb string) string { return "/" + op.svc + "/" + verb }

// ofEntity is the entity `svc` is the service of, when it is one:
// `<entity>Service` of a message a domain is registered for.
func ofEntity(svc protoreflect.ServiceDescriptor) (string, bool) {
	name, ok := strings.CutSuffix(string(svc.FullName()), "Service")
	if !ok {
		return "", false
	}
	_, ok = pdid.Lookup(name)
	return name, ok
}

// generated is the operation `m` of `svc` is, when it is one payday
// generates of an entity: a method of the entity's own service, named for a
// verb and taking that verb's request of that entity.
func generated(svc protoreflect.ServiceDescriptor, m protoreflect.MethodDescriptor) (operation, bool) {
	name, ok := ofEntity(svc)
	if !ok {
		return operation{}, false
	}
	in, ok := verbs[string(m.Name())]
	if !ok || string(m.Input().FullName()) != name+in || m.IsStreamingClient() || m.IsStreamingServer() != (m.Name() == "Watch") {
		return operation{}, false
	}
	return operation{method: m, svc: string(svc.FullName()), full: "/" + string(svc.FullName()) + "/" + string(m.Name()), entity: name, verb: string(m.Name())}, true
}

// walker is one walk: an app served with one engine.
type walker struct {
	c    Coverage
	s    Served
	rec  *recorder
	e    *Engine // the engine the walk scripts, when it scripts one
	conn *grpc.ClientConn
	ops  []operation

	// keys are the keys the call being made names: the first, and a second
	// for an AddMany's second item.
	keys []pdid.Id
}

// classify sorts every RPC served into the walked and the excepted, saying --
// in the first walk, so that it is said once -- what is neither, and which
// exception excepts nothing.
func (w *walker) classify(t *testing.T, report bool) {
	t.Helper()
	ctx := t.Context()
	errorf := func(format string, args ...any) {
		t.Helper()
		if report {
			t.Errorf(format, args...)
		}
	}
	used := map[string]int{}
	unproven := []string{}
	for _, svc := range slices.Sorted(maps.Keys(w.s.Server.GetServiceInfo())) {
		d, err := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(svc))
		if err != nil {
			errorf("%s is served and has no descriptor: %v", svc, err)
			continue
		}
		sd := d.(protoreflect.ServiceDescriptor)
		entity, isEntity := ofEntity(sd)
		for i := range sd.Methods().Len() {
			m := sd.Methods().Get(i)
			full := "/" + svc + "/" + string(m.Name())
			op, gen := generated(sd, m)
			decided := gen && w.s.Guard.Decides(ctx, full, op.entity)
			_, named := w.c.Except[full]
			_, whole := w.c.Except[svc]
			switch {
			case named:
				used[full]++
				if decided {
					unproven = append(unproven, full+": "+w.c.Except[full])
				}
			case decided:
				w.ops = append(w.ops, op)
			case gen && whole:
				used[svc]++
			case gen:
				errorf("%s is neither walked nor excepted: a %s of %s, which the relations do not decide; except it, or its service, saying so", full, op.verb, op.entity)
			case isEntity:
				errorf("%s is neither walked nor excepted, and is a method of %s's service that is no operation pdtest knows. "+
					"Either payday now generates it, and pdtest must learn what it asks -- do not except it -- or it is the app's own, "+
					"and is excepted by its full method, saying what decides who may call it and what it reads", full, entity)
			default:
				errorf("%s is neither walked nor excepted: no operation payday generates of an entity; except it by its full method, saying what decides who may call it", full)
			}
		}
	}
	for _, k := range slices.Sorted(maps.Keys(w.c.Except)) {
		switch {
		case strings.TrimSpace(w.c.Except[k]) == "":
			errorf("%s is excepted with no reason", k)
		case used[k] == 0:
			errorf("the exception %s excepts nothing served -- it is gone, or it is a service holding no generated operation "+
				"of an entity the relations do not decide: take it out (%s)", k, w.c.Except[k])
		}
	}
	if report && len(unproven) > 0 {
		t.Logf("not proven here -- operations of entities the relations decide, excepted: %s", strings.Join(unproven, "; "))
	}
	if len(w.ops) == 0 {
		t.Fatal("no operation of an entity the relations decide is served, so the walk proved nothing")
	}
}

// want is one item a call is expected to ask.
type want struct {
	action relation.Action
	entity string
	object pdid.Id
}

func (v want) String() string { return fmt.Sprintf("%s %s %s", v.action, v.entity, v.object) }

// expected is what `op` naming `key` asks, and by which operation: nothing,
// for an open List, which lists.
func expected(op operation, keys []pdid.Id) (string, []want) {
	key := keys[0]
	read := want{relation.Read, op.entity, key}
	switch op.verb {
	case "Get":
		return op.full, []want{read}
	case "Patch", "Apply":
		return op.full, []want{read, {relation.Patch, op.entity, key}}
	case "Erase":
		return op.full, []want{read, {relation.Erase, op.entity, key}}
	case "Add":
		return op.full, []want{{relation.Add, op.entity, key}}
	case "AddMany":
		// Two items, so that one asked about the first alone is seen.
		return op.full, []want{{relation.Add, op.entity, key}, {relation.Add, op.entity, keys[1]}}
	case "Watch":
		// The keys it watches are resolved through its entity's Get.
		return op.sibling("Get"), []want{read}
	}
	return "", nil
}

// askedExactly fails unless every Check of the call was under `op`'s RPC,
// and exactly one was by `by`, of exactly `items` -- compared by action,
// entity and object -- and each item of an Add or an AddMany carries the
// edge to the caller's tenant the walk set ([Served.Tenant]). Any other
// Check -- the gate reading a reference the request sets -- reads, and
// nothing of `key`. Of edges, that one is all that is held: an edge a Patch
// moves, or an Apply's document, is payday's own tests'.
func (w *walker) askedExactly(t *testing.T, op operation, by string, items []want, key pdid.Id) {
	t.Helper()
	got := [][]want{}
	var raw []relation.Item
	for _, q := range w.rec.asked() {
		if q.Method != op.full {
			t.Errorf("asked under %s, by %s, where the RPC dispatched is %s: a Skip of that method would skip the wrong call", q.Method, q.By, op.full)
		}
		vs := []want{}
		for _, v := range q.Items {
			vs = append(vs, want{v.Action, v.Entity, v.Object})
		}
		if q.By == by {
			got = append(got, vs)
			raw = q.Items
			continue
		}
		for _, v := range vs {
			if v.action != relation.Read || v.object == key {
				t.Errorf("%s was asked by %s, which is not %s", v, q.By, by)
			}
		}
	}
	if len(got) != 1 {
		t.Errorf("%s asked %d Checks by %s, and not one: %v", op.verb, len(got), by, got)
		return
	}
	sorted := func(vs []want) []string {
		out := []string{}
		for _, v := range vs {
			out = append(out, v.String())
		}
		slices.Sort(out)
		return out
	}
	if a, b := sorted(items), sorted(got[0]); !slices.Equal(a, b) {
		t.Errorf("%s asked %v, and not %v", op.verb, b, a)
	}
	if field, ok := w.tenantField(op); ok {
		entity, _ := tenantEntity()
		for _, v := range raw {
			if v.Action != relation.Add {
				continue
			}
			if !slices.ContainsFunc(v.Edges, func(l relation.Link) bool {
				return l.Field == string(field) && l.Entity == entity && l.Object == w.s.Tenant
			}) {
				t.Errorf("%s asked about %s without the edge %s to the tenant its request sets: %v", op.verb, v.Object, field, v.Edges)
			}
		}
	}
}

// tenantField is the field of `op`'s Add request -- an AddMany's item's --
// that refers to the tenant entity, which the walk sets to the caller's
// tenant.
func (w *walker) tenantField(op operation) (protoreflect.Name, bool) {
	if (op.verb != "Add" && op.verb != "AddMany") || w.s.Tenant.IsZero() {
		return "", false
	}
	entity, ok := tenantEntity()
	if !ok {
		return "", false
	}
	in := op.method.Input()
	if op.verb == "AddMany" {
		in = in.Fields().ByName("items").Message()
	}
	for i := range in.Fields().Len() {
		fd := in.Fields().Get(i)
		if fd.Kind() == protoreflect.MessageKind && !fd.IsList() && string(fd.Message().FullName()) == entity+"Ref" {
			return fd.Name(), true
		}
	}
	return "", false
}

// each calls every walked operation in a subtest of its own, with a key
// nobody made, and hands `check` its answer; it fails a call refused that
// wrote.
func (w *walker) each(t *testing.T, check func(t *testing.T, op operation, key pdid.Id, res proto.Message, err error)) {
	t.Helper()
	ctx := t.Context()
	for _, op := range w.ops {
		t.Run(strings.TrimPrefix(op.full, "/"), func(t *testing.T) {
			d, _ := pdid.Lookup(op.entity)
			w.keys = []pdid.Id{pdid.New(d), pdid.New(d)}
			key := w.keys[0]
			req, err := w.request(op, w.keys, nil)
			if err != nil {
				t.Fatal(err)
			}
			before := w.count(t)
			w.rec.reset()
			res, err := call(w.s.Caller(ctx), w.conn, op, req)
			check(t, op, key, res, err)
			if after := w.count(t); before != after && status.Code(err) != codes.OK {
				t.Errorf("a refused %s wrote: %d rows before, %d after", op.verb, before, after)
			}
		})
	}
}

func (w *walker) count(t *testing.T) int {
	t.Helper()
	n, err := w.s.Rows(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// tenantEntity is the full name of the tenant entity.
func tenantEntity() (string, bool) {
	d, ok := pdid.TenantDomain()
	if !ok {
		return "", false
	}
	return entityOfDomain(d)
}

// stops is the caller's tenant when `op` is an Add that sets a reference to
// it and the relations decide the tenant: the gate reads it before the Add
// is asked, and refused, the call stops there.
func (w *walker) stops(t *testing.T, op operation) (pdid.Id, bool) {
	if _, ok := w.tenantField(op); !ok {
		return pdid.Id{}, false
	}
	entity, _ := tenantEntity()
	if !w.s.Guard.Decides(t.Context(), op.full, entity) {
		return pdid.Id{}, false
	}
	return w.s.Tenant, true
}

func (w *walker) refusing(t *testing.T) {
	_, lists := w.rec.c.(relation.Lister)
	w.each(t, func(t *testing.T, op operation, key pdid.Id, res proto.Message, err error) {
		by, items := expected(op, w.keys)
		switch op.verb {
		case "Get", "Patch", "Apply", "Erase", "Watch":
			if !relation.IsUnread(err) {
				t.Errorf("a key the engine refuses is answered %v, and not the refused read", err)
			}
			w.askedExactly(t, op, by, items, key)
		case "Add", "AddMany":
			prefix := ""
			if op.verb == "AddMany" {
				prefix = "items[0]: "
			}
			if tenant, ok := w.stops(t, op); ok {
				if v := status.Convert(err); v.Code() != codes.PermissionDenied || v.Message() != prefix+refusedRead {
					t.Errorf("an %s naming a tenant the engine refuses is answered %v, and not the gate's refused read of it", op.verb, err)
				}
				read := false
				for _, q := range w.rec.asked() {
					read = read || slices.ContainsFunc(q.Items, func(v relation.Item) bool { return v.Action == relation.Read && v.Object == tenant })
				}
				if !read {
					t.Errorf("the tenant an %s names was not asked about", op.verb)
				}
				return
			}
			if v := status.Convert(err); v.Code() != codes.PermissionDenied || v.Message() != prefix+refusedWrite {
				t.Errorf("an %s the engine refuses is answered %v, and not the refused write", op.verb, err)
			}
			w.askedExactly(t, op, by, items, key)
		case "List":
			w.listed(t, op, lists, res, err)
		}
	})
}

// listed holds an open List refused everything: an empty page that asked the
// Lister of its entity, or Unimplemented with none.
func (w *walker) listed(t *testing.T, op operation, lists bool, res proto.Message, err error) {
	t.Helper()
	if !lists {
		if status.Code(err) != codes.Unimplemented {
			t.Errorf("an open List with no Lister is answered %v, and not Unimplemented", err)
		}
		return
	}
	if err != nil {
		t.Errorf("an open List is answered %v, and not an empty page", err)
		return
	}
	if ids := idsOf(res); len(ids) != 0 {
		t.Errorf("an open List the engine lists nothing of answers %v", ids)
	}
	w.listedBy(t, op)
}

// listedBy fails unless the Lister was asked of `op`'s entity, under `op`.
func (w *walker) listedBy(t *testing.T, op operation) {
	t.Helper()
	for _, v := range w.rec.listed() {
		if v.Entity == op.entity && v.By == op.full && v.Method == op.full {
			return
		}
	}
	t.Errorf("an open List of %s did not ask the Lister, by %s", op.entity, op.full)
}

func (w *walker) allowing(t *testing.T, answered map[string]codes.Code) {
	var mu sync.Mutex
	w.each(t, func(t *testing.T, op operation, key pdid.Id, _ proto.Message, err error) {
		mu.Lock()
		answered[op.full] = status.Code(err)
		mu.Unlock()
		if status.Code(err) == codes.PermissionDenied {
			t.Errorf("an engine that allows everything was answered %v: the refusal is not only the relations'", err)
		}
		if by, items := expected(op, w.keys); by != "" {
			w.askedExactly(t, op, by, items, key)
		} else {
			w.listedBy(t, op)
		}
	})
}

func (w *walker) writesRefused(t *testing.T, answered map[string]codes.Code) {
	w.e.RefuseAction(relation.Add).RefuseAction(relation.Patch).RefuseAction(relation.Erase)
	w.each(t, func(t *testing.T, op operation, key pdid.Id, _ proto.Message, err error) {
		by, items := expected(op, w.keys)
		switch op.verb {
		case "Add", "AddMany":
			prefix := ""
			if op.verb == "AddMany" {
				prefix = "items[0]: "
			}
			if v := status.Convert(err); v.Code() != codes.PermissionDenied || v.Message() != prefix+refusedWrite {
				t.Errorf("an %s the engine refuses, its reads allowed, is answered %v, and not the refused write", op.verb, err)
			}
		default:
			want, ok := answered[op.full]
			if !ok {
				t.Fatalf("the allowing walk did not run %s first, so there is nothing to hold this answer (%v) to: run the walks together", op.full, err)
			}
			if status.Code(err) != want {
				t.Errorf("answered %v, where everything allowed answered %v: a write refused of a row the caller cannot see is told", err, want)
			}
		}
		if by != "" {
			w.askedExactly(t, op, by, items, key)
		} else {
			w.listedBy(t, op)
		}
	})
}

// withRows walks each entity the app can make a row of, with the engine
// scripted case by case.
func (w *walker) withRows(t *testing.T) {
	if w.s.Row == nil {
		t.Log("the app makes no rows (Served.Row): no entity was held to what only a row shows")
		return
	}
	ctx := t.Context()
	by := map[string]map[string]operation{}
	for _, op := range w.ops {
		if by[op.entity] == nil {
			by[op.entity] = map[string]operation{}
		}
		by[op.entity][op.verb] = op
	}
	with, without, carried := []string{}, []string{}, []string{}
	unnamed, unbounded, unseen := []string{}, []string{}, []string{}
	for _, entity := range slices.Sorted(maps.Keys(by)) {
		row, ok, err := w.s.Row(ctx, entity)
		if err != nil {
			t.Fatalf("a row of %s: %v", entity, err)
		}
		if !ok {
			without = append(without, entity)
			continue
		}
		with = append(with, entity)
		ops := by[entity]
		if row.Name == nil && nameable(ops) {
			unnamed = append(unnamed, entity)
		}
		if !bounded(ops) {
			unbounded = append(unbounded, entity)
		}
		if _, ok := ops["Get"]; !ok {
			unseen = append(unseen, entity)
		}
		t.Run(entity, func(t *testing.T) {
			if w.row(t, ops, entity, row) {
				carried = append(carried, entity)
			}
		})
	}
	t.Logf("walked with a row: %v", with)
	t.Logf("walked without a row -- held to what they ask and under which method; nothing in the walk shows the answer is used: %v", without)
	t.Logf("with a row, held to a carried row refused (a Get's, through a single or a list edge): %v", carried)
	t.Logf("with a row that can be named, and given no name -- no call by name was made: %v", unnamed)
	t.Logf("with a row, no List naming it by key -- no bounded List was held: %v", unbounded)
	t.Logf("with a row, no Get -- that a refused call changed nothing is seen by the row counts alone: %v", unseen)
}

// row holds the operations `ops` of `entity` to what they answer of `r`,
// and says whether a row its Get carried was held too.
func (w *walker) row(t *testing.T, ops map[string]operation, entity string, r Row) (carried bool) {
	ctx := w.s.Caller(t.Context())
	e := w.e
	has := func(verb string) bool { _, ok := ops[verb]; return ok }
	do := func(verb string, name proto.Message, edit func(protoreflect.Message)) (proto.Message, error) {
		t.Helper()
		op := ops[verb]
		req, err := w.request(op, []pdid.Id{r.Key}, name)
		if err != nil {
			t.Fatal(err)
		}
		if edit != nil {
			edit(req.ProtoReflect())
		}
		w.rec.reset()
		return call(ctx, w.conn, op, req)
	}

	// What it is with everything allowed, to hold every refusal to.
	e.Allow().Heal()
	var was []byte
	if has("Get") {
		v, err := do("Get", nil, nil)
		if err != nil {
			t.Fatalf("the row of %s the app made is not one the caller can read: %v", entity, err)
		}
		was = marshal(t, v)
	}
	// refused makes a call that is to be refused, and fails it if it
	// wrote: anything, by the row counts, and this row, by its Get.
	refused := func(what string, call func() error) error {
		t.Helper()
		before := w.count(t)
		err := call()
		if after := w.count(t); after != before {
			t.Errorf("%s wrote: %d rows before, %d after", what, before, after)
		}
		if was == nil {
			return err
		}
		e.Allow()
		v, gerr := do("Get", nil, nil)
		if gerr != nil || string(marshal(t, v)) != string(was) {
			t.Errorf("%s changed the row: %v", what, gerr)
		}
		return err
	}

	// A read refused, by key and by its name.
	for _, verb := range []string{"Get", "Patch", "Apply", "Erase", "Watch"} {
		if !has(verb) {
			continue
		}
		err := refused("a "+verb+" refused", func() error {
			e.Allow().Refuse(r.Key)
			return errOf(do(verb, nil, nil))
		})
		if !relation.IsUnread(err) {
			t.Errorf("a %s of a row the engine refuses a read of is answered %v, and not the refused read", verb, err)
		}
		if r.Name != nil && verb != "Watch" {
			err := refused("a "+verb+" by name refused", func() error {
				e.Allow().Refuse(r.Key)
				return errOf(do(verb, r.Name, nil))
			})
			if !relation.IsUnread(err) {
				t.Errorf("a %s of the row by its name, refused, is answered %v, and not the refused read", verb, err)
			}
		}
	}
	if r.Name != nil && has("Get") {
		e.Allow()
		v, err := do("Get", r.Name, nil)
		if err != nil || !slices.Contains(idsOf(v), r.Key) {
			t.Errorf("a Get of the row by its name, allowed, is answered %v, %v", idsOf(v), err)
		}
	}

	// Its read allowed and its write refused, by key and by its name.
	for _, verb := range []string{"Patch", "Apply", "Erase"} {
		if !has(verb) {
			continue
		}
		names := []proto.Message{nil}
		if r.Name != nil {
			names = append(names, r.Name)
		}
		for _, name := range names {
			by := "by key"
			if name != nil {
				by = "by its name"
			}
			err := refused("a "+verb+" "+by+" whose write was refused", func() error {
				e.Allow().RefuseAction(relation.Patch).RefuseAction(relation.Erase)
				return errOf(do(verb, name, nil))
			})
			if v := status.Convert(err); v.Code() != codes.PermissionDenied || v.Message() != refusedWrite {
				t.Errorf("a %s %s of a row the caller may read and not write is answered %v, and not the refused write", verb, by, err)
			}
		}
	}

	if has("List") {
		op := ops["List"]
		// A List naming the row by key.
		if f := op.method.Input().Fields().ByName("filters"); f != nil && f.Message().Fields().ByName("ref") != nil {
			bounded := func(m protoreflect.Message) {
				filter := dynamicpb.NewMessage(f.Message())
				rd := f.Message().Fields().ByName("ref")
				filter.Set(rd, protoreflect.ValueOfMessage(refOf(rd.Message(), r.Key)))
				m.Mutable(f).List().Append(protoreflect.ValueOfMessage(filter))
			}
			e.Allow().Refuse(r.Key)
			if v, err := do("List", nil, bounded); err != nil || slices.Contains(idsOf(v), r.Key) {
				t.Errorf("a List naming a row the engine refuses answers %v, %v: it is in it", idsOf(v), err)
			}
			e.Allow()
			if v, err := do("List", nil, bounded); err != nil || !slices.Contains(idsOf(v), r.Key) {
				t.Errorf("a List naming a row the engine allows answers %v, %v: it is not in it", idsOf(v), err)
			}
		}
		// An open one: what the Lister lists, and nothing else.
		e.Allow().ListWith(func(relation.Listing) ([]pdid.Id, bool) { return nil, false })
		if v, err := do("List", nil, nil); err != nil || len(idsOf(v)) != 0 {
			t.Errorf("an open List the Lister lists nothing of answers %v, %v", idsOf(v), err)
		}
		e.ListWith(func(q relation.Listing) ([]pdid.Id, bool) {
			if q.Entity != entity {
				return nil, true
			}
			return []pdid.Id{r.Key}, false
		})
		if v, err := do("List", nil, nil); err != nil || !slices.Equal(idsOf(v), []pdid.Id{r.Key}) {
			t.Errorf("an open List the Lister lists the row of answers %v, %v, and not the row alone", idsOf(v), err)
		}
		e.ListWith(nil)
	}

	// A row its Get carries through an edge, refused: answered as its
	// reference, or left out of a list edge.
	if has("Get") {
		read := func() protoreflect.Message {
			t.Helper()
			v, err := do("Get", nil, selectAll)
			if err != nil {
				t.Fatalf("a Get selecting every edge: %v", err)
			}
			return v.ProtoReflect()
		}
		e.Allow()
		carried = w.carried(t, entity, read(), read)
	}
	e.Allow()
	return carried
}

// nameable is whether a reference of the entity `ops` are of can name a row
// by anything but its key: a field of its reference beside `id`.
func nameable(ops map[string]operation) bool {
	for _, op := range ops {
		var ref protoreflect.MessageDescriptor
		switch op.verb {
		case "Erase":
			ref = op.method.Input()
		case "Get", "Patch", "Apply":
			if fd := op.method.Input().Fields().ByName("ref"); fd != nil && fd.Message() != nil {
				ref = fd.Message()
			}
		}
		if ref == nil {
			continue
		}
		return ref.Fields().Len() > 1
	}
	return false
}

// bounded is whether `ops` have a List that can name its rows by key.
func bounded(ops map[string]operation) bool {
	op, ok := ops["List"]
	if !ok {
		return false
	}
	f := op.method.Input().Fields().ByName("filters")
	return f != nil && f.Message().Fields().ByName("ref") != nil
}

// carried refuses each row `v` carries of an entity the relations decide, one
// at a time, and holds what `again` reads to it; it says whether there was
// one.
func (w *walker) carried(t *testing.T, entity string, v protoreflect.Message, again func() protoreflect.Message) bool {
	t.Helper()
	found := false
	fs := v.Descriptor().Fields()
	for i := range fs.Len() {
		fd := fs.Get(i)
		if fd.Kind() != protoreflect.MessageKind || fd.IsMap() || !v.Has(fd) {
			continue
		}
		target := string(fd.Message().FullName())
		if !w.s.Guard.Decides(t.Context(), "/"+entity+"Service/Get", target) {
			continue
		}
		if fd.IsList() {
			l := v.Get(fd).List()
			if l.Len() == 0 {
				continue
			}
			k, ok := keyOf(l.Get(0).Message())
			if !ok {
				continue
			}
			found = true
			w.e.Allow().Refuse(k)
			if slices.Contains(idsOf(again(), fd.Name()), k) {
				t.Errorf("%s carries a row of %s the engine refuses in its %s", entity, target, fd.Name())
			}
			continue
		}
		c := v.Get(fd).Message()
		k, ok := keyOf(c)
		if !ok || !holdsMore(c) {
			continue
		}
		found = true
		w.e.Allow().Refuse(k)
		if got := again().Get(fd).Message(); holdsMore(got) {
			t.Errorf("%s carries a row of %s the engine refuses in its %s, and not its reference", entity, target, fd.Name())
		}
	}
	return found
}

// request is a request of `op` naming the row `key` -- or `name`, a
// reference naming it otherwise, when it is given -- built from its
// descriptor by the field names payday's generated requests have: `ref`,
// `id`, `items`, `filters`. An Add's reference to the tenant entity is the
// caller's tenant.
func (w *walker) request(op operation, keys []pdid.Id, name proto.Message) (proto.Message, error) {
	in := op.method.Input()
	key := keys[0]
	field := func(m protoreflect.Message, n protoreflect.Name) (protoreflect.FieldDescriptor, error) {
		fd := m.Descriptor().Fields().ByName(n)
		if fd == nil {
			return nil, fmt.Errorf("%s has no `%s`", m.Descriptor().FullName(), n)
		}
		return fd, nil
	}
	ref := func(md protoreflect.MessageDescriptor) (protoreflect.Message, error) {
		if md.Fields().ByName("id") == nil {
			return nil, fmt.Errorf("%s has no `id` to name a row by", md.FullName())
		}
		if name == nil {
			return refOf(md, key), nil
		}
		m := dynamicpb.NewMessage(md)
		b, err := proto.Marshal(name)
		if err != nil {
			return nil, err
		}
		return m, proto.Unmarshal(b, m)
	}
	added := func(m protoreflect.Message, key pdid.Id) {
		m.Set(m.Descriptor().Fields().ByName("id"), protoreflect.ValueOfBytes(key.Bytes()))
		tenant, ok := tenantEntity()
		if !ok || w.s.Tenant.IsZero() {
			return
		}
		fs := m.Descriptor().Fields()
		for i := range fs.Len() {
			if fd := fs.Get(i); fd.Kind() == protoreflect.MessageKind && !fd.IsList() && string(fd.Message().FullName()) == tenant+"Ref" {
				m.Set(fd, protoreflect.ValueOfMessage(refOf(fd.Message(), w.s.Tenant)))
			}
		}
	}

	req := dynamicpb.NewMessage(in)
	switch op.verb {
	case "Erase":
		m, err := ref(in)
		if err != nil {
			return nil, err
		}
		return m.Interface(), nil
	case "Add":
		added(req, key)
	case "Get", "Patch", "Apply":
		fd, err := field(req, "ref")
		if err != nil {
			return nil, err
		}
		v, err := ref(fd.Message())
		if err != nil {
			return nil, err
		}
		req.Set(fd, protoreflect.ValueOfMessage(v))
	case "AddMany":
		fd, err := field(req, "items")
		if err != nil {
			return nil, err
		}
		for _, k := range keys {
			v := dynamicpb.NewMessage(fd.Message())
			added(v, k)
			req.Mutable(fd).List().Append(protoreflect.ValueOfMessage(v))
		}
	case "Watch":
		fd, err := field(req, "filters")
		if err != nil {
			return nil, err
		}
		f := dynamicpb.NewMessage(fd.Message())
		rd, err := field(f, "ref")
		if err != nil {
			return nil, err
		}
		v, err := ref(rd.Message())
		if err != nil {
			return nil, err
		}
		f.Set(rd, protoreflect.ValueOfMessage(v))
		req.Mutable(fd).List().Append(protoreflect.ValueOfMessage(f))
	}
	return req, nil
}

// refOf is a reference of type `md` by the key `key`.
func refOf(md protoreflect.MessageDescriptor, key pdid.Id) protoreflect.Message {
	m := dynamicpb.NewMessage(md)
	m.Set(md.Fields().ByName("id"), protoreflect.ValueOfBytes(key.Bytes()))
	return m
}

// selectAll asks, of a Get's request, for every column and every edge two
// deep: the select's `all`, and each edge's select's.
func selectAll(req protoreflect.Message) {
	fd := req.Descriptor().Fields().ByName("select")
	if fd == nil || fd.Kind() != protoreflect.MessageKind {
		return
	}
	var fill func(m protoreflect.Message, depth int)
	fill = func(m protoreflect.Message, depth int) {
		fs := m.Descriptor().Fields()
		for i := range fs.Len() {
			f := fs.Get(i)
			switch {
			case f.Name() == "all" && f.Kind() == protoreflect.BoolKind:
				m.Set(f, protoreflect.ValueOfBool(true))
			case depth > 0 && f.Kind() == protoreflect.MessageKind && !f.IsList() && !f.IsMap() && strings.HasSuffix(string(f.Message().Name()), "Select"):
				fill(m.Mutable(f).Message(), depth-1)
			}
		}
	}
	fill(req.Mutable(fd).Message(), 2)
}

// keyOf is the identifier a row holds in `id`.
func keyOf(m protoreflect.Message) (pdid.Id, bool) {
	fd := m.Descriptor().Fields().ByName("id")
	if fd == nil || fd.Kind() != protoreflect.BytesKind {
		return pdid.Id{}, false
	}
	k, err := pdid.From(m.Get(fd).Bytes())
	return k, err == nil
}

// holdsMore is whether `m` holds more than its key: a row carried, and not
// the reference an edge is answered as.
func holdsMore(m protoreflect.Message) bool {
	more := false
	m.Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		more = fd.Name() != "id"
		return !more
	})
	return more
}

// idsOf is the keys of the rows `res` holds in `field` -- `items` unless
// said -- or `res`'s own key when it is a row and no field was said.
func idsOf(res any, field ...protoreflect.Name) []pdid.Id {
	var m protoreflect.Message
	switch v := res.(type) {
	case protoreflect.Message:
		m = v
	case proto.Message:
		if v == nil {
			return nil
		}
		m = v.ProtoReflect()
	default:
		return nil
	}
	if !m.IsValid() {
		return nil
	}
	name := protoreflect.Name("items")
	if len(field) > 0 {
		name = field[0]
	}
	fd := m.Descriptor().Fields().ByName(name)
	if fd == nil || !fd.IsList() || fd.Kind() != protoreflect.MessageKind {
		if k, ok := keyOf(m); ok && len(field) == 0 {
			return []pdid.Id{k}
		}
		return nil
	}
	out := []pdid.Id{}
	l := m.Get(fd).List()
	for i := range l.Len() {
		if k, ok := keyOf(l.Get(i).Message()); ok {
			out = append(out, k)
		}
	}
	return out
}

func marshal(t *testing.T, m proto.Message) []byte {
	t.Helper()
	b, err := proto.MarshalOptions{Deterministic: true}.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func errOf(_ proto.Message, err error) error { return err }

// entityOfDomain is the full name of the message registered for `d`.
func entityOfDomain(d pdid.Domain) (string, bool) {
	found := ""
	protoregistry.GlobalTypes.RangeMessages(func(mt protoreflect.MessageType) bool {
		name := string(mt.Descriptor().FullName())
		if v, ok := pdid.Lookup(name); ok && v == d {
			found = name
			return false
		}
		return true
	})
	return found, found != ""
}

// watchWait is how long a Watch opened on a refused key is given to be
// refused: the refusal is decided before anything is subscribed to, so one
// still open past this was opened.
const watchWait = 2 * time.Second

// call makes `op` with `req` over `conn`: a Watch is opened, and answers
// what its first message is answered.
func call(ctx context.Context, conn *grpc.ClientConn, op operation, req proto.Message) (proto.Message, error) {
	res := dynamicpb.NewMessage(op.method.Output())
	if op.verb != "Watch" {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return res, conn.Invoke(ctx, op.full, req, res)
	}
	ctx, cancel := context.WithTimeout(ctx, watchWait)
	defer cancel()
	stream, err := conn.NewStream(ctx, &grpc.StreamDesc{ServerStreams: true}, op.full)
	if err != nil {
		return nil, err
	}
	if err := stream.SendMsg(req); err != nil {
		return nil, err
	}
	if err := stream.CloseSend(); err != nil {
		return nil, err
	}
	err = stream.RecvMsg(res)
	if status.Code(err) == codes.DeadlineExceeded && ctx.Err() != nil {
		return nil, status.Errorf(codes.DeadlineExceeded, "the Watch opened without being refused, and sent nothing in %s", watchWait)
	}
	return res, err
}

// recorder keeps what an engine was asked, as the Guard handed it, whatever
// the engine is: the walk is run with an app's adapter as well as with an
// [Engine].
type recorder struct {
	c relation.Checker

	mu       sync.Mutex
	queries  []relation.Query
	listings []relation.Listing
}

// listing is a recorder of an engine that is a Lister too; a recorder alone
// is not one, so a Guard made from it refuses an open List as the engine
// would.
type listing struct{ *recorder }

// recorded is `c`, recorded.
func recorded(c relation.Checker) *recorder { return &recorder{c: c} }

// as is what the Guard is made from: the recorder, a Lister when its engine
// is.
func (r *recorder) as() relation.Checker {
	if _, ok := r.c.(relation.Lister); ok {
		return listing{r}
	}
	return r
}

func (r *recorder) Check(ctx context.Context, q relation.Query) ([]bool, error) {
	r.mu.Lock()
	r.queries = append(r.queries, q)
	r.mu.Unlock()
	return r.c.Check(ctx, q)
}

func (l listing) Readable(ctx context.Context, q relation.Listing) ([]pdid.Id, bool, error) {
	l.mu.Lock()
	l.listings = append(l.listings, q)
	l.mu.Unlock()
	return l.c.(relation.Lister).Readable(ctx, q)
}

func (r *recorder) asked() []relation.Query {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.queries)
}

func (r *recorder) listed() []relation.Listing {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.listings)
}

func (r *recorder) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.queries, r.listings = nil, nil
}
