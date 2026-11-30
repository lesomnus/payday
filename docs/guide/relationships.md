# Ask a relationship engine

Some rules are relationships: a member of this team may read this document, a
document's viewers are its folder's viewers. An app that keeps such rules in an
engine of their own -- SpiceDB, OpenFGA, anything with Zanzibar's two
questions, *may this subject do this to this object* and *which objects may it
do this to* -- asks that engine from the seams payday already has. This page is
where each answer goes, with the code on main today.

payday owns neither the engine nor its client. The app writes the adapter,
the engine's schema and the tuples. What payday supplies is where an answer
lands and the rule it lands under: each seam below **narrows or refuses**, and
nothing an engine says reopens what the wall or the gate closed.

| to decide | ask the engine in |
| --- | --- |
| which rows a `Get`, a `List`, a `Patch`, an `Apply`, an `Erase` or an entity `Watch` may match, and whether this caller may add, patch or erase a row | a `relation.Checker` (and `relation.Lister`), through `pd.NewRelations` on the walled sink -- [install it](#install-relations-reads-and-writes), and see [what it does not cover](#what-relations-do-not-cover) |
| whether a write is allowed by the state of its row -- a released revision, an author approving their own | an [admission](admission.md) policy |
| which rows of a container a caller reads | the set at field 3: a `frame.Sets` given to `pd.Grouped` |
| which changes `ResourceService.Watch` sends | the same `relation.Guard`, through the projector the walled sink makes (`walled.ResourceProjector`) |
| a list with no container, "everything shared with me" | a [computed read resource](schema.md#11-a-computed-read-resource) |
| which methods a role may call | not an engine: `rbac`, read by your `gate.Policy` ([method policies](file-policy.md)) |

---

## Name objects and subjects the way the engine will

An identifier already says what it names, so a row and a caller are written to
the engine from the identifier alone:

```go
// named is "robot:0193…" for a Robot, "holder:0193…" for a Holder.
func named(id pdid.Id) string { return id.Domain().String() + ":" + id.String() }
```

`Domain().String()` is the word the schema gave the entity, which is the
message name in kebab-case when it gave none: `Robot` is `robot`, `SshKey` is
`ssh-key`. Some engines refuse the hyphen -- SpiceDB's type names are letters,
digits and underscores -- and an app on one maps the name in its adapter.
Changing an entity's word changes how its objects are written, and tuples
written under the old one stop matching.

The subject is the caller, `frame.Frame.Actor`, written the same way. A
configured principal with no row has a nil `Actor`; ask nothing about it and
answer with nothing. A represented call -- a person at a station, or through
an agent -- carries the station or agent in `Frame.Caller`, and both parties are
asked unless `Frame.Delegated` says the person's authority is the whole of it
([Work at a shared device](representing.md)). `pd.Grouped` does that for you;
the other seams below are your code, and your code asks both.

**Admission is for rules about a row's state; relations are for who may.**
*May this caller edit this robot* is a relationship, and an adapter answers
it. *A released revision cannot be changed* is about the row, whoever asks,
and an admission policy answers it. A write meets both: the relations first,
before any query, then admission inside the transaction.

---

## Install relations: reads and writes

One adapter answers both, installed once on the walled sink.

### 1. Write the adapter

`relation.Checker` is one method: given a `relation.Query` -- the caller
(`Frame`, a copy with its secrets removed), the outer `Method` and the
generated operation `By`, and the `Items` -- answer `allowed[i]` for
`Items[i]`. An error means *could not say*, and fails the whole call
`Unavailable`; it is never read as a no, nor as a yes.

What each action is asked, and what the item carries:

| `Item.Action` | asked by | `Item.Object` | `Item.Edges` |
| --- | --- | --- | --- |
| `relation.Read` | every read: `Get`, `List`, `Watch`, the resource stream, and beside every write of a row | the row's identifier, whether or not a row has it | none |
| `relation.Patch` | `Patch` and `Apply`, in the same check as the read | the row's identifier | the edges it moves -- a `Patch`'s fields, an `Apply`'s document compiled as the server compiles it; an edge it clears is not among them |
| `relation.Erase` | `Erase`, in the same check as the read | the row's identifier | none |
| `relation.Add` | `Add`, and every item of an `AddMany` in one check | the identifier the caller supplied, or the entity's `pdid.None` when the server will mint one | every edge the request sets |

Each edge is a `relation.Link`: the edge's field name (`cell`), the target's
entity and type, and the target's identifier. An edge the request named by
alias or slug arrives resolved to its key, as the rest of the request is,
when the target's entity is one the Guard asks about. Two values of `Object`
are no row, and an adapter reads both as *not a parent this caller may put
anything under*: the zero identifier, for a name nothing resolved (of an
entity the Guard does not ask about) or a key that is no identifier; and the
target entity's `pdid.None`, for a name of no row the caller can see.

An edge a write clears carries no `Link`: a `Patch` that detaches a robot
from its cell looks, to the adapter, like one that does not move it.

An engine holds no tuples about an object that does not exist yet, so decide
an `Add` by the parent it is put under -- the Cell a Robot is added in -- and
a move by the parent it is moved to. **Decide an `Add` that sets no parent
too.** An optional parent edge left unset is no `Link` at all, and an adapter
that only checks the parents it is given lets everybody add such a row; the
one below refuses it:

```go
// adapter is the app's relation.Checker: each item, asked of the engine for
// every party of the call.
type adapter struct{ e Engine }

func (r adapter) Check(ctx context.Context, q relation.Query) ([]bool, error) {
	parties := []pdid.Id{q.Frame.Actor}
	if q.Frame.Caller != nil && !q.Frame.Delegated {
		parties = append(parties, q.Frame.Caller.Actor)
	}
	out := make([]bool, len(q.Items))
	for i, v := range q.Items {
		out[i] = true
		for _, p := range parties {
			if p.IsZero() {
				out[i] = false
				break
			}
			ok, err := r.allows(ctx, v, named(p))
			if err != nil {
				return nil, err
			}
			out[i] = out[i] && ok
		}
	}
	return out, nil
}

// parents is which edge of a row is the parent it is put under, and the
// relation on that parent that lets a subject put one there.
var parents = map[string]string{"cell": "add_robot"}

func (r adapter) allows(ctx context.Context, v relation.Item, subject string) (bool, error) {
	switch v.Action {
	case relation.Read:
		return r.e.Check(ctx, named(v.Object), "view", subject)
	case relation.Patch, relation.Erase:
		if ok, err := r.e.Check(ctx, named(v.Object), "edit", subject); !ok || err != nil {
			return false, err
		}
		return r.under(ctx, v, subject, false)
	case relation.Add:
		return r.under(ctx, v, subject, true)
	}
	return false, nil // an action it does not know: never yes
}

func (r adapter) under(ctx context.Context, v relation.Item, subject string, required bool) (bool, error) {
	put := false
	for _, l := range v.Edges {
		rel, ok := parents[l.Field]
		if !ok {
			continue
		}
		if l.Object == pdid.Nil || l.Object == pdid.None(l.Object.Domain()) {
			// Named by something nothing resolved, or by a name of no row
			// the caller can see: not a parent it may put anything under.
			return false, nil
		}
		if ok, err := r.e.Check(ctx, named(l.Object), rel, subject); !ok || err != nil {
			return false, err
		}
		put = true
	}
	// A row added under no parent is a case this adapter decides: here, no.
	// `cell` is optional, and falling through to yes would let anybody add
	// one.
	return put || !required, nil
}
```

`internal/apptest/cmd/relationships_guide_test.go` runs it. Ask with the
engine's strongest consistency (SpiceDB's `fully_consistent`, or the
equivalent): a grant removed a moment ago must not allow a write from a
cache. And answer an action you do not know with no: `relation.Action` is an
open type.

If the engine can say which objects of an entity a caller may read --
SpiceDB's `LookupResources`, OpenFGA's `ListObjects` -- implement
`relation.Lister` on the same value; without it a `List` that names none of
its rows is refused `Unimplemented` (below).

### 2. Make the Guard and install it

```go
guard, err := pd.NewRelations(adapter{engine}, relation.Options{
	Entities: []string{"app.Robot", "app.Cell"}, // or "app.*"; never payday's trail
})
// …
walled = walled.WithRelations(guard)
```

`pd.NewRelations` is generated: it hands `relation.New` the app's name table,
its secrets and which entities may be selected. `walled.WithRelations` is the
whole of the installation -- reads and writes alike, carried onto every
transaction the sink is rebound to -- and goes on the walled sink only, never
the one with no wall, which resolves a credential before there is a frame to
ask about. `relation.Options` also holds the timeout and the concurrency limit
the adapter is called under, `Most` for a `Lister`, and `Skip`, by the RPC
gRPC dispatched. A call `Skip` says yes to has the relations off entirely:
its reads and writes are not asked about, the names in its request are not
resolved by them, and neither are the reads made inside it -- the gate's of
an edge's target included.

### What a caller is answered

- **A row it may not read**, named by key or by a name, whatever the engine
  says of the write: `PermissionDenied`, "relations: this caller may not read
  this" -- to a `Get`, a `Patch`, an `Apply` and an `Erase` alike. It is
  decided before the row is looked for, so by key it is the same answer, at
  the same cost, for a row that is there, one behind the wall, one erased and
  one never made: it says what the engine said of the key, and nothing of the
  row. `PermissionDenied` here always means the engine refused. A write needs
  a read: a caller the engine lets write a row and not read it is told it may
  not read it. A `List` never fails for such a row; it answers without it.
- **A key the engine allowed, of no row it can see** -- behind the wall,
  erased, never made: what no Guard answers, `NotFound` (an `Erase` erases
  nothing). `NotFound` by key never tells whether there is a row the caller
  may not read.
- **A key that is no identifier** -- another entity's, a uuid `pd.Minter()`
  did not make, one of the wrong length: never put to the engine, and
  answered exactly as with no Guard, `NotFound` or the request's own
  `InvalidArgument` -- whether or not the engine can answer. A row that holds
  such a key is not shown.
- **A name of no row it can see** -- nobody's, only another tenant's, an
  erased row's, or a row's whose key is no identifier: what a name nobody has
  gets with no Guard, `NotFound`. A name is resolved through the wall first,
  so a name is `PermissionDenied` only when it names a row in the caller's
  own tenant that the engine refuses.
- **A reference that names nothing** -- none, an empty one, a slug with
  nothing in it or with no tenant -- as the row of the call: the request's
  own `InvalidArgument`, as with no Guard, and nothing asked. A slug whose
  tenant is an empty reference, where the Guard decides tenants, and such a
  reference in an edge, answer otherwise; see
  [What a Guard that allows everything changes](#what-a-guard-that-allows-everything-changes).
- **An item of an `AddMany` whose edge points at a row it may not read**: the
  gate's read of the target, refused, named by the item --
  `items[1]: relations: this caller may not read this`.
- **A row it may read and may not write**: `PermissionDenied`, "relations:
  this caller may not make this write", before anything is written -- no
  trail row, nothing published. A caller is told it may not write only a row
  its `Get` would answer. Of a key the wall hides, a row erased, or a key
  nobody has, the same answer from the engine is answered as with no Guard
  at all: an engine says *read: yes* of objects it holds tuples about, so
  `PermissionDenied` there would tell of a row that `Get` never shows. A name
  of the row being written that names no row the caller can see is checked
  as the entity's `pdid.None`, and that row is never answered
  `PermissionDenied`. A name in an *edge* of an `Add` is different: it is
  carried as the target's `pdid.None`, and an adapter that reads None as no
  parent, as it should, refuses the `Add` `PermissionDenied` -- the same for
  a hidden row and for none.
- **An `Add` it may not make**: `PermissionDenied`, and for an `AddMany` the
  item named as the add rule names one -- `items[2]: …` -- with nothing of the
  call written. One check for the whole `AddMany`, and one for each distinct
  name its items carry of a row the Guard decides. An edge named by name is
  asked about twice: once by the gate's read of it, once when the sink
  resolves the name. The names an `Add` carries are resolved in the `Add` of
  every entity, asked about or not, as a `Patch`'s are.
- **An engine that cannot answer**: `Unavailable`, `DeadlineExceeded` when it
  is slow, `ResourceExhausted` when every slot is taken -- and nothing written.

A refusal by the gate comes first: the gate reads an edge's target through the
sink, so a target the caller may not read is `PermissionDenied` -- by key, or
by a name of a row in its tenant -- before the write is asked about, and a
target nobody has is the gate's `NotFound`. An RPC of the app's own that
writes through the generated verbs below it is asked as they are: a `Move`
that ends in a `Patch` asks `Patch` with `Query.Method` the `Move` and
`Query.By` the `Patch`. One that reads through the sink's `Get` is answered
what the `Get` answers: a `Move` of a robot, or into a cell, the caller may
not read is `PermissionDenied`.

---

## A row's state: in an admission policy

Admission is handed the row a write changes -- `Previous` and `Value`, its
`Object`, the `Frame` -- inside the write's transaction, after the gate, the
wall and the relations. That is the place for *may this row change now*: a
released revision, an author approving their own. The
[approval example](admission.md#three-application-rules) asks an engine
through `relations.Approver`; follow it rather than a copy here.

The row is locked while a policy runs: admission runs after the SQL, holding
the row lock until the transaction ends, so a policy that asks an engine
bounds the call -- `admission.Options.Timeout` and the client's own timeout.
That is the reason *who may* is not asked there.

---

## The rows of a container: the set at field 3

A schema that declared field 3 ([permissions §7](permissions.md#7-a-second-axis-if-you-need-one))
narrows every read by a set -- a site, a cell, a folder -- and the app answers
which sets a caller may see. Answer it with the engine's lookup:

```go
// Engine is the app's client for its relationship engine.
type Engine interface {
	Lookup(ctx context.Context, kind, relation, subject string) ([]string, error)
	Check(ctx context.Context, object, relation, subject string) (bool, error)
}

// cellsOf answers with the Cells the actor may view.
func cellsOf(e Engine) pd.Sets {
	return func(ctx context.Context) ([]uuid.UUID, bool, error) {
		actor := frame.Must(ctx).Actor
		if actor.IsZero() {
			return nil, false, nil
		}

		m, _ := ctx.Value(rememberedKey{}).(*remembered)
		if m != nil {
			m.mu.Lock()
			defer m.mu.Unlock()
			if vs, ok := m.by[actor]; ok {
				return vs, false, nil
			}
		}

		ids, err := e.Lookup(ctx, "cell", "view", named(actor))
		if err != nil {
			return nil, false, status.Error(codes.Unavailable, "relationships are unavailable")
		}
		vs := make([]uuid.UUID, 0, len(ids))
		for _, s := range ids {
			id, err := pdid.Parse(s)
			if err != nil {
				return nil, false, status.Error(codes.Internal, "the engine named a cell that is not an identifier")
			}
			vs = append(vs, id.Uuid())
		}
		if m != nil {
			m.by[actor] = vs
		}
		return vs, false, nil
	}
}
```

and install it beside the wall, never instead of it:

```go
sink, err := pd.NewSink(db, /* … */,
	bare.WithScope(bare.Scopes{pd.Wall(), pd.Grouped(cellsOf(engine))}))
```

A Robot in a Cell the engine did not list is `NotFound` to `Get` and absent
from `List`, and so from an entity `Watch`, which reads through both. The lookup
answers containers and the rows follow by their own field 3, one hop: the
engine may derive *who views this cell* however its schema says, but a Robot is
in exactly the Cell its column names. The resource stream's projector, made
by the same sink (below), reads with the same scope, so the stream is narrowed
by it too.

An error is the caller's answer. **Never answer an empty list for an engine that
could not answer**: empty is "no cells", which reads as success.

### Remember the answer for the call

A `bare.Scope` method is asked once per **query**, and one call is several: a
`Get` that selects its Cell asks for the Robot's predicate and the Cell's, an
`Apply` reads, writes and reads back. `pd.Grouped` asks `of` for each. Without
something kept for the call, each is a round trip to the engine.

```go
type remembered struct {
	mu sync.Mutex
	by map[pdid.Id][]uuid.UUID
}

type rememberedKey struct{}

func remember(ctx context.Context) context.Context {
	return context.WithValue(ctx, rememberedKey{}, &remembered{by: map[pdid.Id][]uuid.UUID{}})
}

// A unary interceptor, anywhere before the handler.
func Remember(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
	return next(remember(ctx), req)
}
```

It is keyed by actor, not one answer per call: on a represented call
`frame.NarrowSet` asks `of` once for the person and once for the station, under
the same context, and a single slot would answer the station with the person's
cells. Streams get none. A `Watch` reads for as long as it is open, and an answer
kept that long is a membership nobody can take away; a stream asks the engine
each time it reads.

---

## The resource stream

`ResourceService.Watch` sends a subscriber the changes it may read, and the
`resource.Project` handed to `pd.Resources` decides which: it is called for
each image of each change, for each subscriber, and answers with what to send,
or nil for nothing. It reads through no `Get` of the sink's, so make it from
the sink, which hands it what the sink's reads are held to -- its scope, the
wall and the set among it, and the `relation.Guard` installed on it:

```go
stack, err := app.Build(walled.WithRelations(guard).WithWatch(w), /* layers */)
// …
walled, ok := app.Find[pd.Sink](stack) // the sink the served stack stands on
resources, err := pd.Resources(w, walled.ResourceProjector(c.Server.Guard(policy)))
```

Each image the guard and the scope let through is asked about as a read of its
object, by the entity's `Get` and by identifier, with no row; `Skip` is asked
with the stream's own method, `/payday.ResourceService/Watch`. A refused image
is not sent, as an image the scope hides is not: no error, no gap, nothing to
say it was there. With `resource.RecorderOptions{Previous: true}` an update
carries two images of the object, and both must be readable: the previous is
asked about first, and when it is refused the event is not sent and the value
is not asked about. A filter is matched only against what the projector let through, so
it cannot ask anything of a refused image.

An engine that cannot answer ends the subscription -- `Unavailable`, or
`DeadlineExceeded` when it is slow -- rather than skip the event, which the
subscriber could not know it missed; and so does a check that waited the
timeout for a slot and got none, `ResourceExhausted` (below). The subscriber
subscribes again and reconciles with `List`.

It is one `Check` per image per subscriber, for each image the wall and the
scope let through, and payday has no way to make it fewer: an entity
`relation.Options.Entities` does not select costs nothing, and that is the
lever. Every subscription is handed a change at the same moment, so one write
is as many checks at once as it has subscribers. The stream's checks have
slots of their own -- as many as `relation.Options.Limit`, beside the sink's
-- so a burst on the stream never refuses a `Get` or a write, nor the
reverse. They wait for a slot rather than fail at once, since nobody is
waiting on a subscription's answer the way a caller waits on a `Get`: up to
`relation.Options.Timeout`, and a check that gets none in that time ends its
subscription `ResourceExhausted` ("watch resource authorization is busy;
subscribe again later"). Its timeout
then starts again once it has a slot, so one check takes at most a timeout
waiting and a timeout asking. The pool is one for the deployment, with no
share per tenant: sustained load from one tenant's subscriptions can make
another tenant's checks wait past the timeout and end its stream.

Separately, a subscription whose checks wait is not reading its events, and
one that falls far enough behind is dropped by the broker and ended by the
watch machinery's own answer: `ResourceExhausted`, "fell behind ... reconcile
with List". It learns of it when it reads again, so it first asks about the
events already buffered for it, up to the backlog. A stream keeps no answer between images (a membership kept that long is
one nobody can take away), so an adapter whose engine is slow may keep a
short-lived cache of its own -- as long as the deployment accepts a revoked
grant being seen for that long.

### Or ask the engine yourself

An app with no `relation.Guard` can wrap the projector and ask its engine
about what the projector let through:

```go
func viewable(e Engine, next resource.Project) resource.Project {
	return func(ctx context.Context, m proto.Message) (proto.Message, error) {
		v, err := next(ctx, m)
		if v == nil || err != nil {
			return v, err
		}
		r, ok := v.(*app.Robot)
		if !ok {
			return v, nil
		}
		id, err := pdid.From(r.GetId())
		if err != nil {
			return nil, err
		}

		f := frame.Must(ctx)
		parties := []pdid.Id{f.Actor}
		if f.Caller != nil && !f.Delegated {
			parties = append(parties, f.Caller.Actor)
		}
		for _, p := range parties {
			ok, err := e.Check(ctx, named(id), "view", named(p))
			if err != nil {
				return nil, status.Error(codes.Unavailable, "relationships are unavailable")
			}
			if !ok {
				return nil, nil
			}
		}
		return v, nil
	}
}

project := viewable(engine, walled.ResourceProjector(c.Server.Guard(policy)))
resources, err := pd.Resources(w, project)
```

The generated projector goes first, so the engine is not asked about a row the
wall already hid, and nothing it says brings one back. An error ends the
subscription, and `Unavailable` ends it as `Unavailable`; nil instead would be
"may not view", and an engine that is down would quietly empty every stream
rather than end it.

On its own this narrows only the stream. The same Robot is still answered by
`RobotService/Get` and `List` unless the sink asks too: that is what a
`relation.Guard` on the sink is, above and below.

---

## A list with no container

"Everything shared with me" has no set to narrow by: the engine knows the
objects, and nothing in the rows says which. Declare a
[computed read resource](schema.md#11-a-computed-read-resource) and implement
its `List` by asking the engine which objects the caller may view, then reading
those through the final authorized server, so the wall and the set still apply
to each. Paging and revisions are the provider's, as that section says.

---

## The wall comes first

A tuple naming a row in another tenant opens nothing. The set is met with the
wall, the stream's projector asks only about what the wall let through, and
admission runs after the gate and the wall. Give the engine whatever it likes; a caller
still reads only what its tenant scope reaches.

---

## The tuples are the app's

payday writes none, and a relationship it already knows -- *this Robot is in
this Cell* -- is still the app's to write to the engine if its schema needs it.
The material is the resource events: `pd.ResourceRecorder` captures each write
inside its transaction, with the row's image and, for an erase, the image before
it, and the outbox keeps the event until the broker takes it
([resource events](resources.md#choose-which-changes-to-publish)). A process
that turns those into tuple writes keeps the engine in step. A subscription that
falls behind is ended with `ResourceExhausted`, so that process also needs a way
to reconcile from the rows.

Remove a row's tuples when it is erased, and a tenant's when whatever destroys
it runs. A tuple left behind names a row no read answers with, so it opens
nothing, but it is a relationship nobody can see the reason for.

---

## How a call decides

**The sink's reads and writes are decided by the engine**, and so is the
resource stream through the projector the sink makes.

The engine's answer becomes a predicate, met with the wall's, decided before
any query the request shapes. A row it refuses is never matched: a list
answers without it, as without a row behind the wall, and no filter, order,
cursor or page size can tell of it. A call that names one row -- a `Get`, a
`Patch`, an `Apply`, an `Erase`, a `Watch` opening -- answers a refused read
of it `PermissionDenied`, decided before the row is looked for. How each call
decides:

- **By key** (`Get`, `Patch`, `Apply`, `Erase`, a `List` whose every filter
  names its row by `ref`, a `Watch`): the keys are asked about in one check,
  before anything is read and whether or not they exist. A refused key is
  `PermissionDenied` to a call of one row and left out of a `List`. A
  `Watch` opened on one is refused; a row refused after the `Watch` sent it
  is said as gone, as a row walled off is, and the stream goes on.
- **An image on the resource stream**: asked about by its identifier once the
  wall and the scope let it through, through the projector the sink makes
  ([above](#the-resource-stream)). An app that serves the function
  `pd.ResourceProjector` instead asks nothing there.
- **By name** (an alias, a slug): resolved once to a key through the wall,
  inside the server, and checked whether or not it names a row -- a name of
  no row is checked as the entity's `pdid.None`, whose answer is not used, so
  an adapter will be asked about it. A name of a row the caller may not read
  is refused as its key is; otherwise the request goes on by that key, and a
  name of a row behind the wall answers what a name nobody has does, at the
  same cost.
- **Neither** (a `List` with no filters, or one that names no row of its own):
  narrowed by what the `relation.Lister` says the caller may read -- up to
  `relation.Options.Most` keys, or every row. **Without a Lister such a list is
  refused `Unimplemented`.** That includes a list your own code makes of a
  selected entity: give the adapter a Lister, or narrow the list by a set or a
  scope and `Skip` its method.

**Relations need payday identifiers.** A row is named to the engine by its
key, so a row whose key `pd.Minter()` did not make -- a uuid written by other
code -- cannot be asked about, and is not shown to a caller the relations
decide: not by key -- such a key is left out without asking, and answered
as a key nobody has -- not by its name, not through a filter, not carried by
a `select`. A Lister's list of ids is held to the ones that could have been
asked about; a Lister that answers every row shows it, on the adapter's
word.

**Selecting `Holder` or `Tenant` means your account code lists openly.** An
app's own code that lists a selected entity through the sink without naming
its rows -- the test app's `core` account code (`Memberships`) lists the
holders and tenants a caller belongs to this way -- meets the same rule as any
open list: it needs a Lister, or a `Skip` of the methods it runs under.

A row a request names of another entity by name -- a filter's tenant alias, a
slug's tenant, an edge a write sets -- is resolved inside the sink as the
caller would read it, through that entity's own narrowing: a row it may not
read, or that is not there, becomes a reference to no row, which matches
nothing. A name of a row a set or an account's declared reads hide no longer
matches, as it did unscoped, even with a Guard that allows everything.
Through the stack, the gate reads an edge's target through the sink's `Get`
before that: an edge to a row the caller may not read is then
`PermissionDenied`, in the same words as a refused row named as the call's
own, so a caller is not told which of the rows it named was refused. The
rows a `select` carries are asked about after the read: a refused one is
answered as its reference, or left out of a list edge, as the wall does. The
row an `Add` answers with is not asked a read of: it did not exist a moment
ago. The package comment of `relation` is the contract, with what each call
costs the engine.

### What a Guard that allows everything changes

A Guard whose adapter allows every item, and lists every row, answers every
request as no Guard does, except in these cases. None of them depends on what
rows there are:

- **A row whose key `pd.Minter()` did not make** is never shown -- by key, by
  its name, through a filter, or carried -- where no Guard shows it: it
  cannot be named to an engine.
- **The call's own row named by a slug whose tenant is an empty reference**,
  when the Guard decides `Tenant`: `NotFound`, and an `Erase` that erases
  nothing, where no Guard answers `InvalidArgument`. The tenant is another
  row's reference and resolves to no row; the slug is then a name nobody
  has.
- **An edge in a request whose reference names nothing** -- empty, an empty
  key, an empty slug, a slug with no tenant or with an empty or malformed
  tenant: the sink sends it on as a reference to no row, asking the adapter
  about that, so a sink with no gate in front answers `NotFound`
  (`"Holder: referenced entity not found"`, or `"Robot not found"` from an
  `Add`) where no Guard answers `InvalidArgument`. Through the gate, which
  reads the edge as a `Get` first, only the slug with an empty tenant of the
  case above still answers `NotFound`. It is not sent on as it is, as the
  call's own reference is, because the server behind may read the row being
  written before it reads the edge, and that it then runs no query for it
  could not be shown. This was so before relations refused reads, and is
  pinned in the test app as a known difference.

And, a correction rather than a difference: a name of another row is read
through that entity's narrowing, so one a set or an account's declared reads
keep from the caller no longer matches.

## What relations do not cover

What it does not hide, or does not decide:

- **Writes made around the sink**: through ent, or a `bare` server, directly
  -- as reads made that way are not narrowed. The app's own code that writes
  through the walled stack is asked.
- **That a name names a row the caller may not read**, in its own tenant: such
  a name is `PermissionDenied`, where a name nobody has -- or only another
  tenant has -- is `NotFound`. A unique name is told taken by `AlreadyExists`
  anyway. By key nothing of the kind is told.
- **What the engine says of a key, before the request is validated.** A
  `Get`, `Patch`, `Apply` or `Erase` naming a key the engine refuses is
  `PermissionDenied` where it would be `InvalidArgument`. The same for any
  row the key could name, there or not. What a layer above the sink refuses
  first, such as the gate compiling an `Apply`'s document, it refuses first.
- **A write needs a read.** A caller the engine lets write a row and not read
  it is told it may not read it.
- **A write that clears an edge**: it carries no `Link`, so an adapter cannot
  tell *detached from its parent* from *not moved*.
- **How long a write took**: a key the engine lets the caller read and not
  write, of a row the caller cannot see, costs one primary-key lookup more
  than one it lets it write, though both answer alike.
- **Which of two mistakes an `Add` is answered for**, on a sink with no gate in
  front or for a named edge the gate does not read: an `Add` that names a row
  by a name nobody has and is wrong in another way -- a later field invalid,
  a unique value taken -- may be answered for the other mistake where no Guard
  answered the name not found. A hidden row's name answers the same.
- **A row's state**: that is admission's, above.
- **That something changed behind the wall the relations draw, on the
  resource stream.** A refused image is not sent, but asking about it takes the
  engine's time, and while the engine cannot answer it ends the subscription
  as an allowed one would: a subscriber can tell that an event its tenant and
  scope let through was asked about, though not which, nor anything in it.
  The stream's slots are one pool for the deployment, so a subscriber's
  events can also arrive later while many checks of other subscribers' --
  of any tenant -- are outstanding: how busy the stream is, never what with.
  And sustained load from one tenant can end another tenant's stream
  `ResourceExhausted`, when its checks wait past the timeout for a slot.
- **What a computed read resource sends**: its own service's `Watch`, which
  is the app's to authorize.
- **A name is taken**: `AlreadyExists` on an `Add` or a `Patch` of a unique
  name a hidden row holds.
- **A malformed request while the engine is down or full**: a call decides
  its rows before the request is validated, so with the engine failing or out
  of slots a request main refuses `InvalidArgument` answers `Unavailable` or
  `ResourceExhausted` instead -- the same for every row.
- **A global row's existence by key**, through an edge set by key that the
  gate does not read.
- **What is read elsewhere**: a hidden object's trail and past, the title
  `pd.PastNames` names a row by, and app code reading ent or `bare` directly.

---

## Where to go next

| | |
| --- | --- |
| [permissions.md](permissions.md) | the wall, the gate and field 3, which every answer here is met with |
| [admission.md](admission.md) | the write-side seam, and its relationship example |
| [resources.md](resources.md) | the resource stream, its recorder and the outbox |
| [representing.md](representing.md) | the two parties of a represented call |
| [file-policy.md](file-policy.md) | method roles with `rbac` |
