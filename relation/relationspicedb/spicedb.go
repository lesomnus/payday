// Package relationspicedb asks SpiceDB what payday's relations ask: a
// [relation.Checker] and a [relation.Lister] backed by one engine, and a
// [frame.Sets] answered by the same engine for a schema's set at field 3.
//
// It is a module of its own, beside the package it adapts, so that SpiceDB's
// client is in no go.mod but this one -- an app that asks no engine builds
// none of it, as an app that signs with no KMS builds no AWS SDK
// (`trail/trailawskms`). An app installs it in three lines:
//
//	adapter, err := relationspicedb.New(client, relationspicedb.Options{Names: pd.RelationNames})
//	guard, err := pd.NewRelations(adapter, relation.Options{Entities: []string{"app.Robot"}})
//	walled = walled.WithRelations(guard)
//
// `client` is anything with SpiceDB's two calls this asks -- an
// `authzed.Client`, or `v1.NewPermissionsServiceClient(conn)` -- and the
// client's credentials, transport and retries are the app's.
//
// # What is asked
//
// Every name is the default `relation` gives ([relation.Names]): an object's
// type is its entity's table name, its id is [pdid.Id.String], and the
// permission is the action's value. One [Adapter.Check] is one
// CheckBulkPermissions request however many items it carries:
//
//	Read   of a robot     robot:<id>#read
//	Patch  of a robot     robot:<id>#patch, and cell:<new cell>#add_robot when it moves
//	                      and robot:<id>#clear_cell when it takes it out of its cell
//	Erase  of a robot     robot:<id>#erase
//	Add    of a robot     cell:<its cell>#add_robot -- the parent, not the row
//
// each asked of `holder:<actor>`, the caller. An Add is asked of the parent
// the row is put under, because an engine holds no tuples about a row that
// does not exist yet. An entity's parents are the edges the name table says
// its row can hang from, nearest first ([relation.Names.Parents] -- its set,
// then the first edge on its way to its tenant), unless [Options.Parents]
// names one or none; and the parent of a write is the nearest of them its
// item sets -- a robot added with a cell is asked of the cell, one added with
// none of its tenant. A write that sets one -- an Add, or a Patch that
// carries it -- is asked `add_<type>` of the row it names, by one rule, so an
// Add and a move into the same parent can never be answered differently. An
// Add that sets no parent, or whose parent names nothing the caller can see,
// is refused without asking -- a parent that names no row does not fall
// through to the next: "may add" with no parent to ask is a question nobody
// wrote a rule for, and its answer is no. A Patch that sets no parent is
// decided by the row's own `patch`: there is nothing to be moved under.
//
// A write that clears one of its parents -- a Patch that takes a robot out of
// its cell, leaving it under its tenant -- is asked `clear_<field>` of the row
// itself, beside its `patch`, and needs both. Not `add_<type>` of the parent
// it is left under, as an Add with no cell is: the request that clears a cell
// does not name the tenant, a write is asked before the row is read, and the
// caller's tenant is not necessarily the row's. What it does name is the row,
// and the engine holds the row's present relations, so a permission on the
// row can say who may detach it -- `clear_cell = cell->operator +
// tenant->admin`. It is asked whenever the edge is a parent, by the same rule
// that asks `add_<type>`: a schema whose writes never clear a parent needs
// none, and one whose writes do fails them closed until it defines it, as it
// fails any permission it lacks. Clearing an edge that is not a parent asks
// nothing more, as setting one does not.
//
// The generated sink hands a write every edge its request sets, whether or
// not it changed, and nothing tells an adapter the row's previous parent: a
// Patch that only restates its parent is asked `add_<type>` of that parent
// too, and a Patch that moves a robot to another cell is asked nothing of the
// cell it leaves. A schema that must guard leaving a cell for another writes
// it into the row's `patch`, as `clear_<field>` guards leaving it for none.
//
// A represented call -- a person at a device, [frame.Frame.Caller] -- is
// asked for the person and the device, and allowed only when both are; a
// delegated one ([frame.Frame.Delegated]) for the person alone. It is the
// rule `gate.Decide` applies, and the items it doubles stay one request. A
// call with no persistent actor, or one of an entity the name table does not
// have, is refused without asking: there is nobody to ask about.
//
// # What it does not do
//
// It writes no tuples. Which holder may read which robot is the app's to
// write to the engine, as payday's relations ask and do not tell. Nor does
// it write a schema, retry, or cache: a failure is an error, which the Guard
// answers Unavailable, and an answer kept is a revocation not seen.
package relationspicedb

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	v1 "github.com/authzed/authzed-go/proto/authzed/api/v1"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/relation"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
)

// Client is what this asks SpiceDB through: the two calls of its
// PermissionsService it uses, which `authzed.Client` and the generated
// `v1.PermissionsServiceClient` both have. Two and not the whole service, so
// that a test can fake it and nothing here can write.
type Client interface {
	CheckBulkPermissions(ctx context.Context, in *v1.CheckBulkPermissionsRequest, opts ...grpc.CallOption) (*v1.CheckBulkPermissionsResponse, error)
	LookupResources(ctx context.Context, in *v1.LookupResourcesRequest, opts ...grpc.CallOption) (grpc.ServerStreamingClient[v1.LookupResourcesResponse], error)
}

// Consistency is how fresh the engine's data must be for a request that only
// reads. A request with any write in it is always [FullyConsistent].
type Consistency int

const (
	// FullyConsistent reads the engine's newest data, bypassing its caches: a
	// tuple deleted a moment ago is not seen by the next request. It is the
	// default, and it is the slow one -- SpiceDB says it "dramatically" impacts
	// latency -- because the fast ones let a revoked permission through for as
	// long as a cache holds it, which is a choice an app makes knowing that,
	// not one it inherits.
	FullyConsistent Consistency = iota

	// MinimizeLatency reads whatever the engine has nearest, cached or not. A
	// tuple deleted is still seen for as long as the engine's caches hold it.
	MinimizeLatency

	// AtLeastAsFresh reads data at least as new as the ZedToken
	// [Options.Token] answers -- the one the app got back from the write of
	// the tuples it needs seen. With no token to give, the request is
	// [FullyConsistent].
	AtLeastAsFresh
)

// Options is how an app's names become the engine's. Only Names is required;
// everything else overrides a default.
type Options struct {
	// Names is the app's name table, `pd.RelationNames`.
	Names relation.Names

	// Entities are the entities whose names New holds to SpiceDB's rules, as
	// patterns of the grammar `relation.Options.Entities` takes -- give it the
	// same ones the Guard is given. Nil is every entity in the table, which
	// is right unless one the relations do not decide has a name SpiceDB
	// cannot take (a two-letter one); then name the ones they decide, and an
	// item of any other is an error rather than a request. A pattern that
	// matches nothing is refused. The types a caller can be
	// ([relation.Names.Subjects]) are held to the rules whatever this says:
	// a subject is on every request.
	Entities []string

	// Prefix is put before every type, with a slash: `myapp` asks about
	// `myapp/robot`. One engine can then hold several apps' tuples. Empty is
	// none.
	Prefix string

	// Types overrides an entity's type, by the entity's full name. The prefix
	// is put before it too.
	Types map[string]string

	// Permissions overrides the permission an action is asked as. The one of
	// [relation.Add] is the stem of the parent's permission: `create` asks
	// `cell:…#create_robot`. An action of the app's own is asked of the object
	// once it is given a permission here; one with none is refused.
	//
	// It does not rename the stem of `clear_<field>`, which a write that
	// clears a parent is asked of its row: that is no action's -- the write
	// is a Patch, asked `patch` beside it -- and a key here for it would be
	// an Action payday never asks. A schema in other names writes
	// `clear_<field>` as it is.
	Permissions map[relation.Action]string

	// Parents overrides which edge of an entity is the parent a write that
	// sets it is asked about, by the entity's full name and the edge's field:
	// `app.Robot: tenant`. An entity not here has the parents the name table
	// says ([relation.Names.Parents]), nearest first; one here has that one
	// edge alone, and one here with "" has none.
	//
	// The parent is the only edge whose target a write is asked about, and
	// the only edge whose clearing is asked about, so naming another, or
	// none, says the table's are not containers to this app. With
	// `app.Robot: tenant`, moving a robot from one cell to another, or out of
	// any, is decided by `robot#patch` alone, and a robot is added under its
	// tenant whatever cell it names; with `app.Robot: ""`, every Add of a
	// robot is refused -- there is nothing to ask it of -- and a move is the
	// row's `patch`.
	Parents map[string]string

	// Subject overrides who a party of a call is to the engine: called once
	// for the person and, on a represented call that is not delegated, once
	// for the device, each as a frame of its own, as `gate.Decide` builds
	// them. ok=false is nobody, and refuses the call. Nil is the actor, typed
	// from Names. The type it answers is the engine's as it stands: the
	// prefix is not put before it.
	//
	// What it answers is held to SpiceDB's rules on every call, before
	// anything is sent: an empty type or id, or one the engine would refuse,
	// fails the call rather than go out as a malformed request.
	Subject func(f *frame.Frame) (typ string, id string, ok bool)

	// Reads is the consistency of a request that only reads; see
	// [Consistency]. Writes are always fully consistent.
	Reads Consistency

	// Token answers the ZedToken an [AtLeastAsFresh] read is held to, and
	// ok=false for none, which reads fully consistent. A Guard calls an
	// adapter with the frame and none of the request's context values -- it
	// withholds them, transport credentials among them -- so the token is
	// found from the frame, or from the app's own state: the newest token its
	// tuple writes got back, say, by tenant. ([Adapter.Sets] has a Token of
	// its own, called with the request's context.)
	Token func(ctx context.Context) (token string, ok bool)
}

// Adapter is a [relation.Checker] and a [relation.Lister] answered by
// SpiceDB. It may be called concurrently.
type Adapter struct {
	client  Client
	names   relation.Names
	byType  map[string]string // default type -> entity
	named   map[string]named  // entity -> its names in the engine
	perms   map[relation.Action]string
	subject func(*frame.Frame) (string, string, bool)
	reads   Consistency
	token   func(context.Context) (string, bool)
	prefix  string
	types   map[string]string

	// subjects are the entities a caller can be ([relation.Names.Subjects]),
	// whose types New held to the engine's rules.
	subjects map[string]bool
}

// named is one entity as the engine is told it.
type named struct {
	typ string

	// parents are what a write that sets one is asked of, nearest first --
	// the table's ([relation.Names.Parents]) or [Options.Parents]' -- and
	// add the permission asked of the one it sets: `add_robot`, on a cell or
	// on a tenant alike.
	parents []parent
	add     string
}

// parent is one edge a row can hang from: the edge's field, the type of the
// row it points at as the engine is told it, and the permission a write that
// clears it is asked of the row itself: `clear_cell`.
type parent struct {
	field string
	typ   string
	clear string
}

// New resolves the options against the name table, and refuses every name
// SpiceDB would refuse -- a type, a permission, an `add_<type>`, a
// `clear_<field>` -- now rather than on the first request that carries it.
func New(client Client, o Options) (*Adapter, error) {
	if client == nil {
		return nil, errors.New("relationspicedb: no client")
	}
	if len(o.Names.Entities()) == 0 {
		return nil, errors.New("relationspicedb: no names; give it pd.RelationNames")
	}
	switch o.Reads {
	case FullyConsistent, MinimizeLatency:
	case AtLeastAsFresh:
		if o.Token == nil {
			return nil, errors.New("relationspicedb: reads at least as fresh as a token need Token")
		}
	default:
		return nil, fmt.Errorf("relationspicedb: no consistency %d", o.Reads)
	}
	if o.Prefix != "" && !strings.HasSuffix(o.Prefix, "/") {
		o.Prefix += "/"
	}

	a := &Adapter{
		client:  client,
		names:   o.Names,
		byType:  map[string]string{},
		named:   map[string]named{},
		perms:   map[relation.Action]string{relation.Read: "read", relation.Add: "add", relation.Patch: "patch", relation.Erase: "erase"},
		subject: o.Subject,
		reads:   o.Reads,
		token:   o.Token,
		prefix:  o.Prefix,
		types:   map[string]string{},

		subjects: map[string]bool{},
	}
	for k, v := range o.Types {
		if _, ok := o.Names.Type(k); !ok {
			return nil, fmt.Errorf("relationspicedb: a type for %s, which is not in the name table", k)
		}
		a.types[k] = v
	}
	for k, v := range o.Permissions {
		if err := permission(v); err != nil {
			return nil, fmt.Errorf("relationspicedb: the permission of %q: %w", k, err)
		}
		a.perms[k] = v
	}
	for _, e := range o.Names.Entities() {
		t, _ := o.Names.Type(e)
		a.byType[t] = e
	}

	selected, err := selectEntities(o.Entities, o.Names.Entities())
	if err != nil {
		return nil, err
	}
	for k := range o.Parents {
		if !slices.Contains(selected, k) {
			return nil, fmt.Errorf("relationspicedb: a parent for %s, which is not among the entities", k)
		}
	}
	// typed is which entity each type this can put on the wire is, from the
	// entities, their parents and the subjects alike. Two entities told to
	// the engine as one type: a yes about a row of one would be a yes about
	// the row of the other that shares its id, and an `add_<type>` one rule
	// for both.
	typed := map[string]string{}
	claim := func(e, t string) error {
		if other, ok := typed[t]; ok && other != e {
			return fmt.Errorf("relationspicedb: %s and %s are both %q", other, e, t)
		}
		typed[t] = e
		return nil
	}
	for _, e := range selected {
		t := a.typeOf(e)
		if err := objectType(t); err != nil {
			return nil, fmt.Errorf("relationspicedb: the type of %s: %w", e, err)
		}
		if err := claim(e, t); err != nil {
			return nil, err
		}
		a.named[e] = named{typ: t}
	}
	for _, e := range selected {
		fields := o.Names.Parents(e)
		if field, given := o.Parents[e]; given {
			fields = nil
			if field != "" {
				fields = []string{field}
			}
		}
		if len(fields) == 0 {
			continue
		}
		n := a.named[e]
		for _, field := range fields {
			target := ""
			for _, v := range o.Names.Edges(e) {
				if v.Field == field {
					target = v.Entity
				}
			}
			if target == "" {
				return nil, fmt.Errorf("relationspicedb: %s has no edge %q to be its parent", e, field)
			}
			pt := a.typeOf(target)
			if err := objectType(pt); err != nil {
				return nil, fmt.Errorf("relationspicedb: the type of %s, a parent of %s: %w", target, e, err)
			}
			if err := claim(target, pt); err != nil {
				return nil, err
			}
			// Held to the rules for every parent, whether or not a write can
			// clear it: whether it can is the schema's, which the name table
			// does not say, and a field the engine cannot take as a
			// permission would otherwise be found by the first write that
			// clears it.
			detach := "clear_" + field
			if err := permission(detach); err != nil {
				return nil, fmt.Errorf("relationspicedb: the permission a write of %s that clears its %s is asked of the row: %w", e, field, err)
			}
			n.parents = append(n.parents, parent{field: field, typ: pt, clear: detach})
		}
		n.add = a.perms[relation.Add] + "_" + a.bare(e)
		if err := permission(n.add); err != nil {
			return nil, fmt.Errorf("relationspicedb: the permission a write of %s is asked of its parent: %w", e, err)
		}
		a.named[e] = n
	}

	// Every type a caller can be, whatever the relations decide: a subject
	// is on every request, and one the engine cannot take would fail them
	// all, from the first, rather than this.
	for _, e := range o.Names.Subjects() {
		if err := objectType(a.typeOf(e)); err != nil {
			return nil, fmt.Errorf("relationspicedb: the type of %s, which a caller can be: %w", e, err)
		}
		if err := claim(e, a.typeOf(e)); err != nil {
			return nil, err
		}
		a.subjects[e] = true
	}
	return a, nil
}

// selectEntities is which of `names` the patterns select, as the Guard
// selects them: frame.Covers over `/<pattern>/*`, which is what
// `relation.New` applies through payday's own selection. Nil patterns are all.
func selectEntities(patterns []string, names []string) ([]string, error) {
	if patterns == nil {
		return names, nil
	}
	if len(patterns) == 0 {
		return nil, errors.New("relationspicedb: entities is empty; leave it nil for every entity")
	}
	out := []string{}
	for _, p := range patterns {
		matched := false
		for _, n := range names {
			if frame.Covers("/"+p+"/*", "/"+n+"/*") {
				matched = true
				if !slices.Contains(out, n) {
					out = append(out, n)
				}
			}
		}
		if !matched {
			return nil, fmt.Errorf("relationspicedb: entity pattern %q matches nothing in the name table", p)
		}
	}
	return out, nil
}

// bare is the entity's type without the prefix, which is what an
// `add_<type>` permission names: a permission cannot hold the prefix's slash.
func (a *Adapter) bare(entity string) string {
	if t, ok := a.types[entity]; ok {
		return t
	}
	t, _ := a.names.Type(entity)
	return t
}

// typeOf is the entity's type as the engine is told it.
func (a *Adapter) typeOf(entity string) string { return a.prefix + a.bare(entity) }

// objectType is nil when SpiceDB takes `t` as an object type. The client's
// own validation is the rule, rather than a copy of its pattern here: the
// rule is SpiceDB's and moves with its client.
func objectType(t string) error {
	return (&v1.ObjectReference{ObjectType: t, ObjectId: "x"}).Validate()
}

// permission is nil when SpiceDB takes `p` as a permission to check.
func permission(p string) error {
	if p == "" {
		return errors.New("empty")
	}
	return (&v1.CheckBulkPermissionsRequestItem{
		Resource:   &v1.ObjectReference{ObjectType: "xxx", ObjectId: "x"},
		Permission: p,
		Subject:    &v1.SubjectReference{Object: &v1.ObjectReference{ObjectType: "xxx", ObjectId: "x"}},
	}).Validate()
}

// party is one subject a call is asked for.
type party = *v1.SubjectReference

// parties is who a call is asked for: the person, and the device too on a
// represented call that is not delegated -- `gate.Decide`'s rule. None when
// either is nobody to the engine: an engine cannot be asked about nobody,
// and what it is not asked it has not allowed. An error is a subject the
// engine could not take.
func (a *Adapter) parties(f *frame.Frame) ([]party, error) {
	if f == nil {
		return nil, nil
	}
	frames := []*frame.Frame{f}
	if f.Caller != nil && !f.Delegated {
		frames = append(frames, f.Caller.Frame(f.Grant))
	}
	out := []party{}
	for _, v := range frames {
		p, ok, err := a.party(v)
		if err != nil || !ok {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// party is who one frame is to the engine: ok=false for nobody, and an error
// for somebody the engine would refuse to be told about.
func (a *Adapter) party(f *frame.Frame) (party, bool, error) {
	if a.subject != nil {
		t, id, ok := a.subject(f)
		if !ok {
			return nil, false, nil
		}
		// The app's answer, which New never saw: held to the engine's rules
		// here -- an empty type or id among what they refuse -- so that a
		// mistake in it is this call failing and not a malformed request on
		// the wire.
		ref := &v1.ObjectReference{ObjectType: t, ObjectId: id}
		if err := ref.Validate(); err != nil {
			return nil, false, fmt.Errorf("relationspicedb: the subject: %w", err)
		}
		if id == "*" {
			// The grammar admits it, for a relationship to every subject of
			// a type; as the subject of a question it is everybody, which no
			// caller is. SpiceDB refuses it, and something in front of it
			// might not.
			return nil, false, errors.New("relationspicedb: the subject is the wildcard, which is nobody's")
		}
		return &v1.SubjectReference{Object: ref}, true, nil
	}
	if f.Actor.IsZero() {
		return nil, false, nil
	}
	t, ok := a.names.TypeOf(f.Actor)
	if !ok {
		return nil, false, nil
	}
	e := a.byType[t]
	typ := a.typeOf(e)
	if !a.subjects[e] {
		// An actor of an entity the table does not say a caller can be --
		// an account's identifier that happens to share a domain -- whose
		// type New did not hold to the rules.
		if err := objectType(typ); err != nil {
			return nil, false, fmt.Errorf("relationspicedb: the type of %s, the caller: %w", e, err)
		}
	}
	return &v1.SubjectReference{Object: &v1.ObjectReference{ObjectType: typ, ObjectId: f.Actor.String()}}, true, nil
}

// asked is one question an item becomes, before it is put to each party.
type asked struct {
	object *v1.ObjectReference
	perm   string
	none   bool // of an entity's None: asked, and answered no whatever comes
}

// Check answers each item with one CheckBulkPermissions request, of every
// question each item is for every party of the call. See the package
// comment for what an item becomes.
func (a *Adapter) Check(ctx context.Context, q relation.Query) ([]bool, error) {
	out := make([]bool, len(q.Items))
	for _, v := range q.Items {
		if _, ok := a.named[v.Entity]; !ok {
			// The Guard asks about an entity New did not check the names of:
			// the two were given different entities. A request would carry a
			// name nobody held to the engine's rules, and a no would hide the
			// mistake, so it fails, as a misconfiguration should -- first,
			// whoever is asking, so that it is not hidden behind a caller
			// who is nobody either.
			return nil, fmt.Errorf("relationspicedb: %s is not among the entities this adapter was made for", v.Entity)
		}
	}
	ps, err := a.parties(q.Frame)
	if err != nil {
		return nil, err
	}
	if len(ps) == 0 {
		return out, nil
	}

	// questions[i] are the questions items[i] needs a yes to every one of;
	// nil is refused without asking.
	questions := make([][]asked, len(q.Items))
	write := false
	for i, v := range q.Items {
		if v.Action != relation.Read {
			write = true
		}
		questions[i] = a.questions(a.named[v.Entity], v)
	}

	items := []*v1.CheckBulkPermissionsRequestItem{}
	for _, qs := range questions {
		for _, k := range qs {
			for _, p := range ps {
				items = append(items, &v1.CheckBulkPermissionsRequestItem{Resource: k.object, Permission: k.perm, Subject: p})
			}
		}
	}
	if len(items) == 0 {
		return out, nil
	}

	res, err := a.client.CheckBulkPermissions(ctx, &v1.CheckBulkPermissionsRequest{
		Consistency: a.consistency(ctx, write),
		Items:       items,
	})
	if err != nil {
		return nil, err
	}
	pairs := res.GetPairs()
	if len(pairs) != len(items) {
		// SpiceDB answers its items in order, one pair each; anything else is
		// an answer this cannot line up with what it asked, and a pair read
		// against the wrong item is somebody else's yes.
		return nil, fmt.Errorf("relationspicedb: %d answers to %d checks", len(pairs), len(items))
	}
	answers := make([]bool, len(items))
	for j, v := range pairs {
		// Each answer says what it answers, and is believed only when it is
		// the item at its place: SpiceDB echoes every one, and an answer that
		// does not -- a proxy's, another server's -- would otherwise be
		// attached to whichever item its position fell on.
		if r := v.GetRequest(); r == nil || !proto.Equal(r, items[j]) {
			return nil, fmt.Errorf("relationspicedb: answer %d is not to the check at its place", j)
		}
		switch r := v.GetResponse().(type) {
		case *v1.CheckBulkPermissionsPair_Item:
			switch r.Item.GetPermissionship() {
			case v1.CheckPermissionResponse_PERMISSIONSHIP_HAS_PERMISSION:
				answers[j] = true
			case v1.CheckPermissionResponse_PERMISSIONSHIP_NO_PERMISSION,
				// A caveat this sent no context for: not a yes.
				v1.CheckPermissionResponse_PERMISSIONSHIP_CONDITIONAL_PERMISSION:
			default:
				return nil, fmt.Errorf("relationspicedb: check %d answered %s", j, r.Item.GetPermissionship())
			}
		case *v1.CheckBulkPermissionsPair_Error:
			// A type or a permission the engine's schema does not have. One
			// item of it failed alone and the rest answered, but answered as
			// a no it would close a misconfiguration quietly, and the item
			// next to it may be the one the app meant to ask.
			return nil, fmt.Errorf("relationspicedb: check %d failed: %s", j, r.Error.GetMessage())
		default:
			return nil, fmt.Errorf("relationspicedb: check %d has no answer", j)
		}
	}

	j := 0
	for i, qs := range questions {
		if qs == nil {
			continue
		}
		yes := true
		for _, k := range qs {
			for range ps {
				yes = yes && answers[j]
				j++
			}
			if k.none {
				yes = false
			}
		}
		out[i] = yes
	}
	return out, nil
}

// questions is what an item is asked as, or nil to refuse it without asking.
func (a *Adapter) questions(n named, v relation.Item) []asked {
	// set is whether the item sets a parent at all, and k the question of
	// the nearest it sets; ok=false is a parent that names no row.
	parent := func() (k asked, set bool, ok bool) {
		for _, p := range n.parents {
			for _, l := range v.Edges {
				if l.Field != p.field {
					continue
				}
				if l.Object.IsZero() || l.Object == pdid.None(l.Object.Domain()) {
					// Named by something nothing resolved, or by a name of no
					// row the caller can see: not a parent it may put
					// anything under -- and still the parent this write named,
					// so the next one out is not asked in its place.
					return asked{}, true, false
				}
				return asked{object: &v1.ObjectReference{ObjectType: p.typ, ObjectId: l.Object.String()}, perm: n.add}, true, true
			}
		}
		return asked{}, false, false
	}

	switch v.Action {
	case relation.Add:
		// The parent, and nothing else: the row does not exist, and an
		// engine has no tuples about it.
		k, _, ok := parent()
		if !ok {
			return nil
		}
		return []asked{k}
	}

	perm, ok := a.perms[v.Action]
	if !ok {
		// relation.Action is open, and an action this was told nothing about
		// is never yes.
		return nil
	}
	self := asked{
		object: &v1.ObjectReference{ObjectType: n.typ, ObjectId: v.Object.String()},
		perm:   perm,
		// Asked rather than refused here: a name of no row is asked as None,
		// and a name of a row the engine refuses is asked as the row, so one
		// that cost nothing would tell the two apart by the time they took.
		// The Guard does not use this answer, and no engine's is taken for
		// it.
		none: v.Object == pdid.None(v.Object.Domain()),
	}
	qs := []asked{self}
	if v.Action == relation.Patch {
		// A row moved is put under its new parent, which is an Add's
		// question of that parent, asked by the same function an Add's is:
		// two rules here would be two answers for one cell.
		k, set, ok := parent()
		switch {
		case set && !ok:
			return nil
		case set:
			qs = append(qs, k)
		}
		// A row taken out of a parent is asked of itself: the parent it is
		// left under is in no request that clears one, and the parent it
		// leaves is known only to the engine, by the row's own relations.
		// Asking `add_<type>` of the next parent out, as an Add with none
		// set is, would need the row read first -- and the caller's tenant
		// is not necessarily the row's.
		for _, p := range n.parents {
			if slices.Contains(v.Cleared, p.field) {
				qs = append(qs, asked{object: self.object, perm: p.clear, none: self.none})
			}
		}
	}
	return qs
}

// consistency is what a request is asked at: fully consistent with a write
// in it, and otherwise what the options say.
func (a *Adapter) consistency(ctx context.Context, write bool) *v1.Consistency {
	if write {
		return consistency(ctx, FullyConsistent, nil)
	}
	return consistency(ctx, a.reads, a.token)
}

// consistency is `c`, with `token` for [AtLeastAsFresh].
func consistency(ctx context.Context, c Consistency, token func(context.Context) (string, bool)) *v1.Consistency {
	full := &v1.Consistency{Requirement: &v1.Consistency_FullyConsistent{FullyConsistent: true}}
	switch c {
	case MinimizeLatency:
		return &v1.Consistency{Requirement: &v1.Consistency_MinimizeLatency{MinimizeLatency: true}}
	case AtLeastAsFresh:
		if t, ok := token(ctx); ok && t != "" {
			return &v1.Consistency{Requirement: &v1.Consistency_AtLeastAsFresh{AtLeastAsFresh: &v1.ZedToken{Token: t}}}
		}
	}
	return full
}

// Readable answers the objects of the entity the caller may read, by
// LookupResources: for each party of the call, and the ones every party may
// read. It reads at most the Guard's bound ([relation.Listing.Most]) and one
// more, and answers what came: more than the bound is the Guard's to refuse,
// never a list cut short. It never answers all.
//
// An id the engine answers that is no identifier of the entity's names no
// row, and is left out; so is the entity's `pdid.None`, which [Adapter.Check]
// never says yes to either.
func (a *Adapter) Readable(ctx context.Context, q relation.Listing) ([]pdid.Id, bool, error) {
	n, ok := a.named[q.Entity]
	if !ok {
		return nil, false, fmt.Errorf("relationspicedb: %s is not among the entities this adapter was made for", q.Entity)
	}
	ps, err := a.parties(q.Frame)
	if err != nil {
		return nil, false, err
	}
	if len(ps) == 0 {
		return nil, false, nil
	}
	most := q.Most
	if most <= 0 {
		most = relation.DefaultMost
	}
	var out []pdid.Id
	for i, p := range ps {
		ids, over, err := a.lookup(ctx, q.Entity, n.typ, p, most, a.consistency(ctx, false))
		if err != nil {
			return nil, false, err
		}
		if over {
			// More than the bound for one party: what both may read cannot
			// be worked out without reading past it, so the list is refused
			// as too long, which depends only on what the caller's parties
			// may read.
			return ids, false, nil
		}
		if i == 0 {
			out = ids
			continue
		}
		out = slices.DeleteFunc(out, func(v pdid.Id) bool { return !slices.Contains(ids, v) })
	}
	return out, false, nil
}

// lookup is the ids of `entity` the subject may read, up to `most` and one
// more; over is whether it stopped there.
func (a *Adapter) lookup(ctx context.Context, entity, typ string, p party, most int, c *v1.Consistency) (ids []pdid.Id, over bool, err error) {
	// Cancelled on the way out, which is what ends a stream this stopped
	// reading: nothing is left running behind it.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// No optional_limit: SpiceDB says a lookup with a limit may answer one
	// resource twice, so Most+1 answers could be Most rows or fewer, and a
	// short list would read as whole. It streams until this has Most+1
	// distinct rows or the engine has no more.
	stream, err := a.client.LookupResources(ctx, &v1.LookupResourcesRequest{
		Consistency:        c,
		ResourceObjectType: typ,
		Permission:         a.perms[relation.Read],
		Subject:            p,
	})
	if err != nil {
		return nil, false, err
	}
	want, _ := a.names.Type(entity)
	seen := map[pdid.Id]bool{}
	for {
		v, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return ids, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		if v.GetPermissionship() != v1.LookupPermissionship_LOOKUP_PERMISSIONSHIP_HAS_PERMISSION {
			// Conditional on a caveat this sent no context for: not a yes.
			continue
		}
		s := v.GetResourceObjectId()
		id, err := pdid.Parse(s)
		if err != nil || id.String() != s {
			// Not an identifier, or one in a spelling Check never asks:
			// pdid.Parse reads upper case and undashed hex as the same id,
			// and SpiceDB keeps an object id as the string it was given, so
			// a tuple under another spelling is another object to it -- one
			// a Check of this row's id, which asks `id.String()`, refuses.
			// Listed, it would show a row Check hides.
			continue
		}
		if t, ok := a.names.TypeOf(id); !ok || t != want || seen[id] || id == pdid.None(id.Domain()) {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
		if len(ids) > most {
			return ids, true, nil
		}
	}
}
