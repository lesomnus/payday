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
| may this caller write this row | an [admission](admission.md) policy |
| which rows of a container a caller reads | the set at field 3: a `frame.Sets` given to `pd.Grouped` |
| which rows a `Get`, a `List`, a `Patch`, an `Apply`, an `Erase` or an entity `Watch` may match | a `relation.Checker` (and `relation.Lister`), through `pd.NewRelations` on the walled sink -- [not yet the whole of it](#the-limit-today) |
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

---

## A write: in an admission policy

Admission is handed the row a write changes -- `Previous` and `Value`, its
`Object`, the `Frame` -- inside the write's transaction, after the gate and the
wall. That is the place to ask *may this caller change this one*. The
[approval example](admission.md#three-application-rules) asks an engine
through `relations.Approver`; follow it rather than a copy here.

Two things to choose deliberately:

- **Ask with the engine's strongest consistency** (SpiceDB's `fully_consistent`,
  or the equivalent). A grant removed a moment ago must not admit a write from a
  cache.
- **The row is locked while the engine answers.** Admission runs after the
  SQL, holding the row lock until the transaction ends, so bound the call:
  `admission.Options.Timeout` and the client's own timeout. A refusal is a
  status; an engine that could not answer is `Unavailable`, never an allow.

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

## The limit today

**The sink's reads are narrowed by the engine**, and so is the resource
stream through the projector the sink makes; that is all of it so far.
`pd.NewRelations(checker, relation.Options{…})` makes a `relation.Guard` from
an adapter that implements `relation.Checker` -- and `relation.Lister`, if its
engine can say which objects a caller may read -- and
`walled.WithRelations(guard)` installs it on the walled sink, never on the one
with no wall, which resolves a credential before there is a frame to ask about.

The engine's answer becomes a predicate, met with the wall's, decided before
any query the request shapes. A row it refuses is never matched, so it is
answered exactly as a row behind the wall is -- `NotFound`, an `Erase` that
erased nothing, a page without it -- and no filter, order, cursor or page size
can tell it from a row that is not there. How each call decides:

- **By key** (`Get`, `Patch`, `Apply`, `Erase`, a `List` whose every filter
  names its row by `ref`, a `Watch`): the keys are asked about in one check,
  before anything is read and whether or not they exist.
- **An image on the resource stream**: asked about by its identifier once the
  wall and the scope let it through, through the projector the sink makes
  ([above](#the-resource-stream)). An app that serves the function
  `pd.ResourceProjector` instead asks nothing there.
- **By name** (an alias, a slug): resolved once to a key, inside the server,
  and checked whether or not it names a row -- a name of no row is checked as
  the entity's `pdid.None`, whose answer is not used, so an adapter
  will be asked about it. The request goes on by that key, and a name of a
  hidden row answers what a name nobody has does, at the same cost.
- **Neither** (a `List` with no filters, or one that names no row of its own):
  narrowed by what the `relation.Lister` says the caller may read -- up to
  `relation.Options.Most` keys, or every row. **Without a Lister such a list is
  refused `Unimplemented`.** That includes a list your own code makes of a
  selected entity: give the adapter a Lister, or narrow the list by a set or a
  scope and `Skip` its method.

**Relations need payday identifiers.** A row is named to the engine by its
key, so a row whose key `pd.Minter()` did not make -- a uuid written by other
code -- cannot be asked about, and is not shown to a caller the relations
decide: not by key, not through a filter, not carried by a `select`. A
Lister's list of ids is held to the ones that could have been asked about; a
Lister that answers every row shows it, on the adapter's word.

**Selecting `Holder` or `Tenant` means your account code lists openly.** An
app's own code that lists a selected entity through the sink without naming
its rows -- the test app's `core` account code (`Memberships`) lists the
holders and tenants a caller belongs to this way -- meets the same rule as any
open list: it needs a Lister, or a `Skip` of the methods it runs under.

A row a request names of another entity by name -- a filter's tenant alias, a
slug's tenant -- is resolved as the caller would read it, through that
entity's own narrowing; a name of a row a set or an account's declared reads
hide no longer matches, as it did unscoped, even with a Guard that allows
everything. The rows a `select`
carries are asked about after the read: a refused one is answered as its
reference, or left out of a list edge, as the wall does. An `Add`'s answer is
not asked about: the row did not exist a moment ago. The package comment of
`relation` is the contract, with what each call costs the engine.

What it does not hide, or does not do yet:

- **Writes are not asked** (payday#340). A `Patch` of a row the caller may read
  commits whatever the row becomes. Until then, refuse writes in an admission
  policy, above.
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
