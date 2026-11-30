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
| which changes `ResourceService.Watch` sends | a `resource.Project` around `pd.ResourceProjector` |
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
in exactly the Cell its column names. Pass the same scope to
`pd.ResourceProjector` (below) so the resource stream is narrowed by it too.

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

## The resource stream: wrap the projector

`ResourceService.Watch` sends a subscriber the changes it may read, and the
`resource.Project` handed to `pd.Resources` decides which: it is called for
each image of each change, for each subscriber, and answers with what to send,
or nil for nothing. The generated `pd.ResourceProjector` holds the image to the
guard, to the scope it is given -- the wall and the set among it -- and to the
declared secrets. Wrap it, and ask the engine about what it let through:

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
				return nil, err
			}
			if !ok {
				return nil, nil
			}
		}
		return v, nil
	}
}

project := viewable(engine, pd.ResourceProjector(db, scope, c.Server.Guard(policy)))
resources, err := pd.Resources(w, project)
```

The generated projector goes first, so the engine is not asked about a row the
wall already hid, and nothing it says brings one back. An error ends the
subscription with `Internal`; nil instead would be "may not view", and an engine
that is down would quietly empty every stream rather than end it. It is a
`Check` per event per subscriber, which is the cost to weigh against a set.

On its own this narrows only the stream. The same Robot is still answered by
`RobotService/Get` and `List`; see the limit below.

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
wall, the projector is wrapped around one that applied the wall, and admission
runs after the gate and the wall. Give the engine whatever it likes; a caller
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

**Hiding one object from `Get`, `List` and an entity `Watch` is possible only
as a predicate.** The sink's reads are narrowed by a `bare.Scope`, so a rule
about single objects has to become a `WHERE`: identifiers from the engine's
lookup (`robot.IdIn(...)`), or a local copy of the relationships joined in SQL.
There is no seam that asks the engine's `Check` about the rows a page has read.
Write such a scope out for every entity rather than embedding `bare.Unscoped`,
for the reason [permissions §7](permissions.md#7-a-second-axis-if-you-need-one)
gives: an entity added later would be read unnarrowed, and nothing would say so.

An object check on the read path is planned in payday#335. Until it lands, this
page is what there is.

---

## Where to go next

| | |
| --- | --- |
| [permissions.md](permissions.md) | the wall, the gate and field 3, which every answer here is met with |
| [admission.md](admission.md) | the write-side seam, and its relationship example |
| [resources.md](resources.md) | the resource stream, its recorder and the outbox |
| [representing.md](representing.md) | the two parties of a represented call |
| [file-policy.md](file-policy.md) | method roles with `rbac` |
