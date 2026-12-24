# Permissions and the wall

payday has one rule about who sees what: **a tenant is a wall, and what is
inside one is not visible from outside.**

Everything else in this document narrows that answer. Nothing widens it. There
is no superuser, no role that means "all", and no identifier compared against a
well-known one — a privilege granted by being a particular row cannot be
revoked, cannot be narrowed, and belongs to whoever finds the row.

This is the part of payday that fails quietly when it is wrong, so it is worth
twenty minutes.

---

## 1. What you get by saying nothing

Declare an entity and say nothing about tenancy:

```proto
message Robot {
  bytes         id     = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant        tenant = 2 [(orm.edge) = {immutable: true}];
  string        alias  = 4;

  // Not about tenancy, and not optional either: every entity has to say what
  // `Erase` does to a row, and carrying this field is how "softly" is said.
  google.protobuf.Timestamp date_erased = 14 [(orm.field) = {erased: {}}];

  option (orm.message)   = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 7};
}
```

That is a walled entity. Every `Get`, `Patch`, `Apply` and `Erase` of a Robot
carries a predicate narrowing it to the tenants the caller may see, and `Add`
refuses a tenant the caller cannot see. Add a `list:` and the `List` it
generates is narrowed by the same predicate, as is the `Watch` a `watch:` builds
on top of it.

You wrote no Go for that, and there is no `wall.go` to keep up to date. An
entity added to the schema tomorrow arrives with its wall already on.

Silence means the walled answer because the two ways of being wrong are not
alike: a wall assumed where there is none empties the screen and somebody says
so within minutes, while a wall missing where there should be one breaks nothing
and is first noticed by a caller reading another tenant's data. The whole of
that argument is [tenancy.md §2](../tenancy.md#2-the-default-is-the-loud-one).
What it costs you here is one line: entities outside the wall all say
`global: {}`, and grepping for it finds every one of them.

The default also cannot be silently wrong:

| the `tenant` edge | |
| --- | --- |
| points at a real Tenant | the predicate is right |
| points elsewhere | generation refuses |
| is not there | generation refuses, saying the path was assumed |

---

## 2. The four things an entity can say

```proto
option (payday.entity) = {
  domain: 7
  // and one of:
  //   (nothing)                     behind the wall by its `tenant` edge
  //   tenanted: {via: "robot.tenant"}   behind it, reached through another row
  //   tenanted: {field: "tenant_id"}    behind it, by a column
  //   tenant: {}                    it *is* the tenant
  //   global: {}                    not behind it at all, and written by no caller
  //   global: {writes: {}}          not behind it, and written by callers too
};
```

| | what it means | when |
| --- | --- | --- |
| *silence* | `tenanted: {via: "tenant"}` | the ordinary entity |
| `tenanted: {via: …}` | walk edges to reach the tenant | a child row — `Joint` reaching its tenant through `Robot` |
| `tenanted: {field: …}` | a **column**, not an edge | the row has to outlive the tenant it names; see §8 |
| `tenant: {}` | this entity is the wall | the `Tenant` payday ships, and nothing else |
| `global: {}` | outside the wall: read from every tenant, its generated writes refused to every caller | shared reference data with no owner |
| `global: {writes: {}}` | the same, with those writes served to a caller of any tenant | a table your policy says who writes |

`tenanted: {field: …}` may name several columns, and then they are **OR**ed: the
row is behind the wall of *any* tenant it names. That exists for exactly one
reason, and the trail is it. An audit row names three tenants and every one of
them is a party to the record — the tenant whose row changed, the tenant whose
operator changed it, and, when a write was about two of them, the counterpart
(§8). It is not a way to share a row between two tenants; payday does not model
that, because there is then no owner and no answer to who may erase it.

---

## 3. Where it is enforced, and why in two places

| | enforced by |
| --- | --- |
| `Get`, `List`, `Watch` | a **predicate** — a `WHERE` on the query |
| `Patch`, `Apply`, `Erase` | a **predicate** — choosing the target *is* the `WHERE`, and so is resolving a name it is chosen by |
| **`Add`** | a **layer** — an `INSERT` has no `WHERE` |

This split is the single most important thing to understand about the wall,
because reasoning about `Add` as if it were narrowed is how a hole gets left.

Reads and writes-to-existing-rows are queries, so the wall goes **in the query**,
generated onto the innermost server:

```go
sink, err := pd.NewSink(db, bare.WithScope(pd.Wall()))
```

Put in front instead it would be an override of four methods per entity, plus
four more for every entity added later — and the one nobody wrote is the one
that leaks.

**Narrowing is not refusing.** A row outside the wall is a row the query did not
match, so the answer is `NotFound`. That it exists is itself something not to
say.

`Add` has nothing to narrow: the row does not exist yet. So the generated `Gate`
layer reads, *through the wall*, before letting the insert through:

```go
func (s gateRobot) admit(ctx context.Context, req *RobotAddRequest) (*RobotAddRequest, error) {
	if ref := req.GetTenant(); ref != nil {
		if _, err := s.Gate.Next().Tenant().Get(ctx, /* … */); err != nil {
			// NotFound, for the same reason as above
		}
	}

	if ref := req.GetSite(); ref != nil {
		// … and the same read, when the app declared a set at field 3; see §7
	}

	return req, nil
}
```

Without it, the identifier in `tenant` becomes a foreign key with nothing
consulted: the row is invisible to whoever planted it and visible to whoever
holds that tenant. That is the shape of the bug, not a mitigation of it.

It is a **rule** and not an `Add` the gate overrides, and that is the half
that matters to an entity with an `AddMany`. The gate puts it on the server
behind with `bare.RobotWithAddRule`, so an `Add` is asked it and an `AddMany`
asks it of every item -- refused `items[2]: …` for the third, with nothing of
the call written. Overriding `Add` would have said it of one RPC and left the
other to write the same rows past it.

### What the gate reads, and what it does not

| what a write names | read by the gate |
| --- | --- |
| the **first hop** of the row's path to its tenant | **yes**, through the wall |
| field 3, the set (§7) | **yes**, for the same reason one level down |
| any other edge to a walled entity | **yes**, every one the request sets, at `Add` and at every item of an `AddMany`, whatever entity holds the edge -- one that is global, or names its tenant with a column, as well |
| an edge to a global entity, or to one the schema does not describe | **no** |
| any edge a `Patch` or an `Apply` moves | **yes**, the same read again, of every entity with the RPC, whether or not it has an `Add` |
| the rows a call's own reference is named through -- a slug's tenant, the parent a unique index names | **no**: the server behind resolves the name within the wall, in the call's own query, for every verb |

The first hop is the `tenant` edge for the ordinary entity, and for one that
reaches its tenant through another row it is that row. Reading it through the
wall answers the whole path at once, however long the path is: a hop the caller
may not see comes back `NotFound`, and the question was only ever "may this
caller see the thing it says this row belongs to". Field 3 joins it because
payday reads field 3 as an isolation boundary too, so an `Add` into a set the
caller cannot see is the same bug one level down.

Every other edge is read as well, for a reason of its own: **an edge is a
read.** A `Select` walks it, so a row pointing at something in another tenant is
a way through the wall one hop later -- the caller writes a row it may see,
pointing at one it may not, and reads the far end back through its own. So the
gate asks of each edge the request sets the question it asks of the first hop,
"may this caller see it", and an edge left empty is not asked about. A `Patch`
asks it again of every edge it moves; an immutable edge cannot be moved, so it
is asked once, at `Add`. An `Apply` is asked it too, of the document compiled
the way the server behind compiles it: a document names the row an edge points
at by its key, which goes into the column as it is, so without the question it
is the same move with the read taken off. That is a read per edge per write,
which is what keeping the wall whole costs. And it is asked whatever entity
holds the edge: of an entity that is not behind the wall -- a global one, one
whose tenant is a column -- which has no first hop to read and still has edges
a `Select` walks; and of every entity that has a `Patch` or an `Apply`, an
`Add` or none: a row the app makes itself and a caller only changes has edges
that move all the same.

A call's **own** reference is not read by the gate, though it may name its row
by name, and **a name is a path**: a robot's slug names it through its tenant,
an index over a parent names a row through that parent, and finding the row
walks each step. What has to hold of a name is that it is followed inside what
the caller may see, and that is the wall's to hold, in the query, as it holds
the row: the server behind resolves a reference by name within its scope
(`bare.<Entity>PickWithin`), every row the name goes through narrowed by that
row's own wall -- a step given by name itself, a tenant by its alias, too --
for a `Get`, an `Erase`, a `Patch` and an `Apply` alike, and a `List` filter
and a `Watch` match the name and the wall in one query. A name through a row
the caller cannot see -- another tenant's, or one that is not there -- is a
name of no row, answered what a name nobody has is answered, in the same words
and at the same point: `NotFound`, `"Robot not found"`, an `Erase` that erased
nothing, or the fault the server finds first. So a stack with a walled sink and
no gate in front answers it the same. The relations, where an app installs
them, decide the rows of the entity a call is about; a step is not one, and
they are not asked about it on its account.

A reference by key names nothing it goes through, and is narrowed with the
rest of the call. A name made of fields alone, such as an alias unique over the
whole table, or a name through rows that are all global -- a unique index over
an edge onto a global entity and a field -- goes through nothing behind the
wall: it is unique over the whole table, and that a name unique over the whole
table is taken is told anyway (see [What the wall tells anyway](#what-the-wall-tells-anyway-a-key-or-a-name-that-is-taken)).

Each read of an edge is a call of that row's `Get` through every layer of yours
behind the gate, with the write as the RPC gRPC dispatched, for a row nobody is
shown: a layer's `Get` answers the gate's question and does nothing else
([server guide](server.md#a-read-in-a-layer-answers-a-question)).

It is the gate that reads the edges a write sets, and that is the limit of it.
A stack with a walled sink and no gate in front reads none of them; what the
gate reads is the gate's to promise, and what such a stack writes is the
wall's all the same. And an RPC of your own that takes a reference is yours to
answer: one that reads the row by its `Get`, through the wall, before it does
anything else with it answers as that `Get` does.

Inside one transaction begun with `dialect.BeginTx` it is a read per edge per
**row**: the second write naming a row asks what the
first was told, and the answer is the one it got. A layer's that writes several
rows is such a transaction
([server guide](server.md#completing-a-generated-verb)), and so is an RPC of
your own that does.
It is the same read, remembered for the caller who asked it and only for a
row named by identifier, until something writes that row: a `Patch`, an
`Apply` or an `Erase` of it forgets what the transaction was told about it, so
a row erased, or moved to a set the caller cannot see, is asked about again.
[`seen`](../../seen) says what is forgotten and why remembering cannot reach
past the wall.

What the gate does **not** do is compare. "May I see it" is answered yes twice
by a caller whose scope covers two tenants, so an operator can write a row with
a foot in each, and the deployment writing through the server with no wall is
not asked at all. A row with a **second** path to a tenant that must reach the
same one says so with `agrees:`, which is written up in
[the schema guide](schema.md#agrees--when-a-second-edge-also-reaches-a-tenant).

### Who writes a global entity

A row in no tenant is one every caller may see, so the wall does not narrow a
write of it: without another rule, a holder of any tenant could change or erase
what every other reads. The gate is that rule. It refuses each generated
write of a `global` entity -- `Add`, `AddMany`, `Patch`, `Apply`, `Erase` -- with
`PermissionDenied`, whoever asks:

> `/app.FleetService/Erase`: this entity is global, its rows in no tenant, and
> its writes are not open to callers

Reads are not affected. There are two ways to write one.

**Your own code writes it.** The gate is outermost, so what is not in front of
the gate, or is behind it, is not refused: `Ungated`, the ent client, a
migration, a seed, and a layer of yours, which calls the server beneath it. So
an RPC of your own that decides who may write a fleet does it in a layer
(`s.Next().Fleet().Add(...)`). A service of its own that holds `Walled` is in
front of the gate, and is refused; give it `Ungated` for that write.

**The schema opens it**, with `global: {writes: {}}`, and then it is served to a
caller of any tenant whom your `gate.Policy` does not refuse. With no policy
that is everybody.

**A policy alone opens nothing.** It is asked, and may refuse, and an entity
whose writes the schema has not opened is refused whatever it answers. So what
callers may write is in the schema, where grepping for `writes:` finds it, and a
policy that admits everything does not open it by accident.

payday's own global tables are not touched by this. The outbox, the trail's
archive and the store's mark have no generated write, and the record of a
notification, in an app that says `notify: {global: {}}`, is written by
`NotificationService` and by nothing else.

### What the wall tells anyway: a key or a name that is taken

The wall narrows what a call **matches**. A row outside it is not matched by a
`Get`, a `List`, a `Patch`, an `Apply` or an `Erase`, and that is all `NotFound`
ever means. An insert matches nothing; it meets the table's constraints, and a
constraint does not stop at the wall:

| a caller in one tenant sends | and a row of **another** tenant holds it | answer |
| --- | --- | --- |
| an `Add` (or an item of an `AddMany`) carrying an identifier | that identifier, erased softly or not | `AlreadyExists` |
| a `Get` of that identifier | | `NotFound` |
| an `Add` setting a name unique **within its tenant** (the slug's index, with the tenant in it) | that name | written: another tenant's names are not in its way |

A field declared unique over the whole table (`unique: true` on the field
itself) is the first row again, for a value: the constraint is the table's.

**Inside one tenant a name is told taken, whoever holds it.** A row of the
caller's own tenant that something narrower hides from it -- a set (§7), a
scope of the app's own, a relationship engine -- still holds its name in the
index the caller's rows are in, so an `Add` with that name is `AlreadyExists`.
The index is the tenant's namespace, declared so by the tenant in it, and a
name in a namespace is taken whoever may read the row that holds it; what that
says is that the name is taken, and nothing of the row. Another tenant's names
are not in it, which is the last row of the table.

**This is intended, and it is not a hole in the wall.** It has been reported as
one more than once, so here is why it stays.

- **A caller may choose a row's identifier, and payday has no reason to forbid
  it.** A client mints the identifier before it sends, so that a write which
  arrives twice is the same write: the second is `AlreadyExists`, and the client
  reads the row it made ([the page](client.md) does exactly this). An import
  keeps the identifiers of the system it came from. Whether an app's callers may
  choose identifiers is the app's protocol.
- **`AlreadyExists` is the truth, and the caller needs it.** The retry above
  depends on being told. Any other answer is a false one about a row the caller
  is adding -- `NotFound` and `PermissionDenied` describe a row it asked for,
  and it asked for none -- and an answer that differed by whether the caller
  may read the row in the way would take a read after the collision to give,
  and would still tell, by what it is not.
- **It tells very little.** The caller has to hold the identifier already: one
  carries about 66 random bits, so this confirms an identifier and never finds
  one. What is confirmed is that some row holds it -- not whose, not in which
  tenant, nothing in it. Knowing an identifier grants nothing: every read and
  write of it is narrowed as before, which is the third row of the table.
- **An identifier is not a secret**, and nothing in payday treats it as one: it
  is in a URL, a log line, the trail, the edge of another row. Hiding that one
  is taken would protect a secret that is not kept anywhere else.
- **Hiding it here would not hide it.** The fact is in the constraint, not in
  the message: an insert that fails where another succeeds says so by failing,
  whatever code it is given, and by how long it took.
- **A field unique over the whole table is a namespace every tenant shares**,
  and a shared namespace says when a name in it is taken -- that is what the
  app declared. A value that must not be told taken across tenants is declared
  unique *within* a tenant, by an index that has the tenant in it
  ([the schema guide](schema.md)), and then the last row of the table is all
  another tenant ever sees of it.
- **An app that wants otherwise says so in its own layer**, where it knows why:
  a layer in front of `Add` that refuses a caller's `id` for an entity, so its
  identifiers are the server's alone; or one that answers a taken key its own
  way ([writing a layer](server.md)). payday leaves the seam and takes no
  position, because either choice is wrong for somebody else's app.

The same is said of names inside one tenant where a relationship engine hides
rows ([relationships](relationships.md#what-relations-do-not-cover): "a unique
name is told taken by `AlreadyExists` anyway"). `TestAKeyTakenBehindTheWallIsToldTaken`
holds the table; no walled entity of the test app has a field unique over the
whole table, so that sentence is the constraint's and no test's.

---

## 4. Who is asking

Two steps, kept apart because they change for different reasons.

```
credential ──[ auth.Handler ]──> Identity ──[ auth.Resolver ]──> frame.Frame
              reads the request   a claim     asks the database   who it is served as
```

**`auth.Handler`** reads whatever the transport carries and says who the caller
*claims* to be. Three come with payday:

| | where the name comes from |
| --- | --- |
| `auth.Plain` | a header, believed as-is — **development and tests only** |
| `auth.MTls` | the certificate the connection was made with |
| `auth.Bearer` | a token, exchanged for a name via a `TokenStore` you supply |

`auth.Seq(a, b)` takes the first claim any of them finds. A handler that finds
*nothing* is passed over; one that finds something **wrong**, or that cannot
tell, stops the search — so `Seq(Bearer(store), MTls())` means "the token if
there is one, otherwise the certificate", and never "the token, and if anything
goes wrong, the certificate".

**`auth.Resolver`** is **yours to write.** Looking up "who is `@acme/admin`" is
a query against your own generated servers, whose types payday cannot name. It
answers with the frame the request is served as — and what it answers comes from
the database, never from the caller.

```go
srv := grpc.NewServer(auth.Interceptor(pd.App, handler, resolver, auth.PublicDefault)...)
```

`PublicDefault` is health and reflection: served to anybody, because neither says
anything about what is inside.

**The public set goes to the guard too.** A method the set names is decided by
the interceptor as gRPC dispatched it, and two methods read under other names
inside the one call: `ResourceService.Watch`, each row it sends a read of its
type's `Get`, and `ResourceService.Search`, each type a read of its `List`. No
interceptor sees those reads, so `resource.Guard` asks the set of them, and a
caller with no credential is read for only by a method the set names. A
deployment that serves `ResourceService/Watch` to anybody has said so of the
stream and not of every type in it; to send a type to nobody, name its `Get`
too. Hand both the **one value**: `cmd/serve.go` keeps it in `Server.Public`,
which `Build` sets to `PublicDefault` and which the interceptor and
`guard.Public` are both given -- two copies would come to disagree, and the
stream would be the one that answered nobody more. A guard told nothing reads
nothing for nobody: such a stream is refused as it opens, `Unauthenticated`
([the resource API](resources.md#wire-the-server)).

A public method is served to a caller who carried nothing as nobody, to one
whose credential is good as who it names, and to one whose credential is **no
good** — a token nothing holds, a session that expired — as nobody too, rather
than refused. The last is what lets a browser whose session idled out ask how to
sign in again, with the dead cookie still in it. Only "cannot tell" is an answer
there: a store that is down is `Unavailable` wherever the call was going.

A `TokenStore` your app writes answers `Lookup` in three ways. A token that is
no good -- unknown, expired, revoked -- is an error that wraps neither
`auth.ErrNoCredential` nor `auth.ErrUnavailable`, and the caller is
`Unauthenticated`. A store that could not answer -- unreachable, timed out --
wraps `auth.ErrUnavailable`, and the caller is told to come back. A caller who
went away while the store was asked needs nothing of the store: with the call's
context ended, whatever `Lookup` returns -- the context's error, which is what a
read it interrupted returns on PostgreSQL, the `interrupted` SQLite says, or
`auth.ErrUnavailable` -- the call ends `Canceled` or `DeadlineExceeded`. The
context decides it, so a store need not tell an interrupted read from a failed
one. A resolver's error is the same: with the context ended it is the
context's, logged as a resolver's failure is when a deadline passed, and not at
all when the caller hung up.

**What a caller is told is a sentence somebody chose**, one for each cause, and
never what a store, an issuer or a token library said: their words name an
address, a user, an audience, the time a token ran out, and a caller who is
refused is one nobody has authenticated.

| what happened | the caller is told |
| --- | --- |
| no credential, or one naming nobody who is here | `Unauthenticated`: *who is asking?* |
| a token the store does not know, or no longer honours | `Unauthenticated`, `UNKNOWN_TOKEN`: *no such token* |
| a credential whose expiry has passed | `Unauthenticated`: *this credential has expired* |
| any other credential that is no good, a signed token that does not verify among them | `Unauthenticated`: *this credential is not good here* |
| `auth.ErrUnavailable` | `Unavailable`: *cannot say just now whether this credential is good; try again* |
| a resolver that failed | `Internal`: *could not say who is calling* |

The error itself is on the log, once: at `ERROR` for the last two, and at `WARN`
as `a credential was refused` for a refusal that says more than its sentence. A
handler of yours that has a better sentence wraps an `auth.Refusal`, which is a
constant, and what it wraps beside it is for the log:

```go
const errRetired = auth.Refusal("this kind of key is retired; make another")

return auth.Identity{}, fmt.Errorf("%w: %w", errRetired, err)
```

A gRPC status that refuses the caller -- `PermissionDenied`, say -- is an answer
to them already, and passes in its own words from a handler, a resolver and a
presence. One that says a server failed keeps its code and loses its words. So
do not return a status another server refused *you* with.

---

## 5. What a caller may see

`gate.Policy` is the seam for everything payday does not decide.

```go
type Policy interface {
	May(ctx context.Context, c Call) error              // may this call happen at all
	Where(ctx context.Context, c Call) (frame.Tenants, error)  // which tenants may it see
}
```

An error is a "no" when its code is `PermissionDenied`, `Unauthenticated`,
`NotFound`, `FailedPrecondition`, `InvalidArgument` or `Unimplemented`; any
other, one with no status among them, is a policy that could not answer
(`gate.IsRefusal`). The call ends with it either way. The difference is where one
call reads many types for a caller: [the resource stream](resources.md) and a
search of every type leave out what was refused, and end or fail for a policy
that could not answer.

It is asked **once per call**, by `gate.Interceptor`, and the answer lands on
`Frame.Scope` where everything behind reads it. Asking from inside the wall
would ask several times per request — a `Get` reads a row and then an edge, an
`Apply` reads, writes and reads back.

```go
chain = chain.With(gate.Interceptor(s.Policy))   // behind auth, whose frame it reads the actor from
```

`Server.Policy` is where an app sets it, and `cmd/serve.go` hands the same value
to `c.Server.Guard` as well: the interceptor covers the calls gRPC dispatches
and the guard covers the rows `ResourceService.Watch` sends, each a read of its
resource's `Get` that gRPC never dispatched. A policy in only the first place
lets a subscriber watch what it may not `Get`; see
[the resource API](resources.md#wire-the-server).

**A nil policy is not a missing piece.** Without one:

```go
return frame.Only(f.Tenant), nil   // everybody sees their own tenant, and nobody sees more
```

### Cross-tenant access — the headquarters admin

An operator who may see several tenants is a `Where` that answers with several.
An operator who may see all of them answers `frame.Everything`. Both are the
deployment saying so, in code it wrote, rather than a row somebody found.

**A file's namespace is not a row**, and `Where` does not widen it on its own: a
file's URL names a tenant and a digest, and the handler serves a caller its own
tenant's (`asset.OwnTenant`), so an operator who reads the rows of several
tenants sees none of the pictures on the others'. One option holds the tenant in
that URL to this same answer instead -- `asset.WithTenantRule(asset.InScope)`,
so a caller reaches the files of the tenants whose rows it may read; a tenant
refused there is answered as one that is not
there, as a row outside the wall is. See
[files](files.md#which-tenants-files-a-caller-reaches).

"Headquarters, but acting as customer X right now" comes free: issue the session
a `frame.Grant` narrowed to X (§6), and the wall does the rest. The audit trail
still records the concrete tenant, which is what an admin scope of `*` would
have thrown away.

### A call an account makes as itself

In an app whose holders are memberships of accounts, a few methods are called by
the account outside every tenant: the schema marks them, `(payday.method) =
{account: {}}`. Such a call is in no tenant, so it is the one caller the wall
has nothing to narrow by -- and it **sees nothing**, global rows too, until the
layer serving its method declares what it reads. It reaches no method but the
ones marked, whatever a policy says, and a policy's `Where` is not asked about
it. [One sign-in, many tenants](accounts.md) is the whole of it.

### What the deployment does for itself

Some work has to go around the wall — putting the first tenant in, before there
is anyone to be inside one — and payday answers it with a **server instance
built without the wall**, a thing somebody can be handed and have taken away,
rather than with a privilege anybody holds; what each instance is for, and what
the ungated one still keeps, is
[the server guide](server.md#2-the-two-servers-and-why-there-are-two).

---

## 6. What a credential allows

A caller's authority is one question; what the credential in their hand allows
of it is another. `frame.Grant` is the second.

```go
frame.Whole()                                  // narrows nothing
frame.Whole().In(tenantA)                      // this tenant only
frame.Whole().To("/app.RobotService/Get")      // this method only
frame.Whole().To("/app.RobotService/*")        // every method of that service
frame.Whole().In(tenantA).Within(siteX)        // and this site only — see §7
```

Three axes, each narrowed or not. It is deliberately **not** a map of one to the
other — "write here, read there" — because a permission set that varies per
resource is a policy, and a policy is not something a credential should carry
around.

A method is written the way gRPC knows it, and any of its three parts may be
`*`. **A whole part or nothing**: `/app.*/Get` is a pattern and `*Get*` is a
method name that happens to contain asterisks, because a permission check
nobody can evaluate by reading it is one nobody reviews.

Two rules hold everywhere:

- **It only ever narrows.** A token saying "every tenant", held by somebody who
  may see one, still sees one. The credential is met with what the policy
  decided, and the meet is the answer.
- **The zero value allows nothing.** A store that answers with a `Grant` it
  forgot to fill in hands out a credential that can do nothing — noticed
  immediately. The other way round it hands out one that can do everything —
  noticed by nobody.

Only `Bearer` can carry one, because only a token has anywhere to put it. A
header and a certificate name somebody and stop, so `Plain` and `MTls` answer
`frame.Whole()` and say so.

**payday does not mint credentials.** Who may have one, and on what evidence,
is a decision about an organisation rather than about a server — a password
policy, a provider, a second factor, how long a session lasts. Something else
issues them and `auth` reads them.

For an external identity provider that is [`auth/authoidc`](../../auth/authoidc):
it verifies the token against the issuer's key set and hands the claims to your
`Resolver`. For credentials a deployment issues itself, it is `auth.Bearer` over
a `TokenStore` your app writes, and for a browser it is a session cookie — see
[putting a login in front of an app](signing-in.md).

### A token that reaches some of your rows

The grant's three axes are the whole of what payday applies of a credential:
which tenants, which sets (§7), which methods. A token that should reach *these
two cameras* — a hosting service's access token for two repositories, say — is
narrowed by something only your app knows, so payday carries it and you apply
it. That is the token's **scope**: a string your app has the identity store keep
when the token is minted, answered back by `Introspect` as it was given
(`TokenIntrospectResponse.scope`), and read by your handler off the frame it
already has:

```go
f := frame.Must(ctx)
f.TokenScope() // "" for a token that carries none, and for any other credential
```

The shape of its use:

1. **Your app keeps a row** saying what the token reaches — a list of cameras, a
   person's own, made where the token is.
2. **The token carries the row's identifier** as its scope. The store neither
   reads it nor compares it; it keeps it, bounds its length, and answers it.
3. **Your scope or your handler narrows by it**: a `bare.Scope` beside
   `pd.Wall()` and `pd.Grouped` that reads the row and narrows each entity it
   lists, or a handler that checks the one it was asked for. The scope reads
   it off the frame, as above, and not off anything a layer of yours put into
   the context: a search with an engine asks it whether it narrows a type
   before any layer has run ([search](search.md#what-more-tells)). A path that
   does not go through the walled reads — a raw query, a ticket signed for
   later — has to check it too, because nothing payday generates will.

It is the **token's, not the person's**: two tokens of one person carry two.
Whatever you keep by `frame.Actor` — what a person may see, worked out once
and kept for a few seconds — must keep nothing of it, and an answer that
depends on it is not one to keep by actor either. payday keeps none: the
interceptor puts it on the frame each call is served with, over whatever your
resolver answered, so a resolver that keeps frames by actor hands no token
another's.

It is beside the grant and not a fourth axis because payday cannot apply it: an
axis is a promise that payday narrowed the call, and this is one only your code
can keep. A header, a certificate and a session carry none; only a
`TokenStore` fills `Identity.Scope`.

### Which credential a call came with

A handler that has to name the credential itself — to end the key a task was
given once the task is done, to show a person which of their sessions this is
— reads it off the frame too:

```go
f.CredentialId() // nil when the store did not say, and for a header or a certificate
```

It is the identifier of the row the store keeps the credential as: the key or
the delegation an identity store answers in `TokenIntrospectResponse.credential_id`
(`Identity.CredentialId` in process), and for a session `authsession`'s own
(`Session.CredentialId`, which `Mint` fills). payday reads nothing of it and
compares it with nothing; what the bytes mean, and what a call naming them is
answered, is the store's. It is not a secret — it names a row and opens
nothing — so a store answers an identifier of its own and never the token.

In a represented call it is the credential the **caller** presented, the
device's or the agent's: that is what admitted the call, and the person is
there by `f.Presence`. Like the scope it is the credential's and not the
person's, put on each call's frame over whatever your resolver answered, so
whatever you keep by `frame.Actor` keeps none of it.

---

## 7. A second axis, if you need one

Field 3 of every entity is left open **for you**: a set smaller than a tenant —
a site, a cell, a region. payday fixes the number and the shape and will never
spend it.

```proto
message Robot {
  bytes         id     = 1 [/* … */];
  Tenant        tenant = 2 [(orm.edge) = {immutable: true}];
  Site          site   = 3 [(orm.edge) = {nullable: true}];   // ← yours
  string        alias  = 4;
}
```

`Site` is an ordinary entity of your app (`pd entity add --tenanted Site`).
Declaring the edge is the whole declaration — the number is what payday reads,
not the name.

Then a second predicate is generated, one per entity, **including the ones in no
set**:

```go
bare.WithScope(bare.Scopes{pd.Wall(), pd.Grouped(of)})
```

`of` answers which sites this caller may see — a membership table, so it is
yours. It may be `nil`.

It is generated rather than left to you for one reason: written by hand you
would embed `bare.Unscoped` and write only the entities you have something to
say about, and then **an entity added later is not narrowed and nothing says
so.** A second axis with a hole in it is worse than none, because the first one
looks like it is doing the work.

Three things to know:

- **One hop.** A row is in the set its own field 3 names. There is no walk along
  edges the way `via:` has — the tenant is reachable from everything by
  construction and a set is not. Child rows that belong to a set carry their own
  field 3.
- **Both axes apply.** `pd.Grouped` goes *beside* the wall, never instead of it.
  Two tenants may name a site each, so narrowing only by the site is how a
  credential reaches into the other tenant.
- **A nullable field 3 means rows in no set**, and those are invisible to a
  read narrowed to one. That is fail-closed and right — a row nobody put in a
  site is not in every site — but if you add field 3 to a schema that already
  has rows, nobody with a site-scoped credential sees them until you backfill.

The credential narrows here too. `Grant.Within(site)` is what a key hung off a
site needs: such a key is issued where the work is, outlives whoever issued it,
and must not be usable anywhere else — which the tenant axis cannot say, since
every site of a tenant is inside that tenant.

`pd.Grouped` reaches `of` through `frame.NarrowSet`, which meets the two. Do not
call `of` yourself and skip it: `of` answers about the *actor*, and an app that
answers that correctly and never thinks about the credential hands out
site-scoped keys that reach every site, with nothing anywhere saying so.

---

## 8. The audit trail

Every write that changed something writes a trail row, **inside the transaction
that changed it**, so the trail and the data hold or fall together — a write the
recorder could not account for is undone with it. Nothing writes one by hand.
The RPCs exist because the trail is an entity like any other and a test is
plainer for having them, and the layer in front answers every one of them that
writes with `Unimplemented`:

```
the trail is written by what happened, not by anybody asking
```

That layer is on both stacks, the ungated one included. A trail somebody can
edit is evidence of nothing.

What it records: who acted, which tenant held them, what changed, which tenant
held *that*, the RPC the caller asked for, the numbers of the fields the write
set, and the document it was compiled from. How much of the row that is, is
`audit.content`, for the whole trail or per kind: `patch` is the default and
what was just said, `fields` keeps the numbers alone, and `value` adds the whole
row as the write left it
([what a row holds](../runtime.md#what-a-row-holds-is-the-other-setting-92)).

It is filed under the **object's** tenant, not the actor's. A headquarters
operator changing a customer's row leaves a record the customer can read, and
the actor's tenant is a second column so headquarters can read it too — neither
needs a scope wide enough to see the other. A write with two sides — a row
moving from one tenant to another, filed under where it ended up — names the
other party through `audit.Concerning`, and the wall counts that column as well.
It is set server-side and is never a field of a request: a caller who could name
it could grant a stranger a read.

All three are **columns and not edges**, which is the one place in payday's own
schema that is true. A trail row has to outlive the tenant it names, and an edge
is a foreign key: it would mean either that a tenant can never be erased, or
that erasing one erases the record of what was done in it.

**A hard erase is the one exception to the filing.** The row is gone before the
recorder runs, so there is no object tenant left to read: the record goes under
the *actor's* tenant, which is the last thing known about it, and `value` is
empty at every level. A soft erase keeps its row, so its record is filed like
every other write, and at the level `value` it holds the whole of that row with
the erase stamp on — everything of the moment before, plus what the erase wrote:
the stamp, and the version column beside it for an entity that carries one,
since an erase is a write like any other.

A field declared `personal` or `secret` is on the trail as a value at **no**
level: what it was set to is taken out of the document and out of the row, and
that it was set is still there, by its number. The recorder does it itself. The
layer that clears a `secret` on the way out to a caller is in front of the sink
and the recorder is behind it, so nothing else would — and the trail is the one
table no correction and no erase reaches.

Reads go through `AuditService.List`, filtered by object, actor, object tenant,
actor tenant, or counterpart tenant, and by what a line says about itself: the
RPC that did it (`action`), the kind of thing it was about (`domain`), the
request it belonged to (`trace_id`), and the credential that made a
represented call (`caller_id`). Each is an equality; the fields of one filter
are ANDed and the filters of one request ORed, so

```json
{"filters": [{"actorId": "<holder>", "action": "/app.PostService/Publish"}]}
```

is what that holder published. A field a filter sets is a condition even at
its zero -- `"domain": 0` is the lines about no object, an empty `traceId` the
lines nobody traced -- and a field it leaves out asks nothing. A direct call's
line has no `caller_id`, and a filter on one never matches it: ask for direct
calls by `actorId`. An empty `callerId` is refused, as an empty identifier is
in every filter.

The four are conditions on what the wall leaves, and no index was added for
them: a caller's read is narrowed first by the indexes on the tenant columns,
and the four filter that. A read **with no wall** -- the ungated server, a
scope over every tenant -- by `action`, `trace_id` or `caller_id` alone has
nothing to narrow it first, and reads the trail until it has a page: the whole
table when nothing matches. An app that asks such a question of a whole
deployment adds the index in its `audit.ext.proto`
([adding to payday's entities](schema.md#7-adding-to-paydays-entities)).
`reason`, `caller_tenant_id` and `presence` are not filters: a sentence
compared whole is missed by one letter, and lines that belong together are an
entity of the app's, with a key.

And by period: `dateCreatedFrom` and `dateCreatedUntil` are the interval
`[from, until)` of when a line was written (payday#491), either side alone or
both, ANDed with the rest of the filter --

```json
{"filters": [{"actorId": "<holder>", "dateCreatedFrom": "2026-12-01T00:00:00Z", "dateCreatedUntil": "2027-01-01T00:00:00Z"}]}
```

is what that holder did in December. `date_created` is the second column of
each index the wall reads by, so the interval costs no index of its own. A
`from` not before its `until` is refused; see
[a list's ranges](schema.md#5-list--the-page).

With [relations](relationships.md) installed, who may read the trail is a
role's question and not the engine's. The trail is not narrowed by them: a
holder the engine refuses a row reads that row's trail as any holder of its
tenant does, and with no `gate.Policy` that is every holder. Restrict
`AuditService` -- and the past's and the access record's reads beside it -- to
an auditing role in your `gate.Policy`;
[the records about a row](relationships.md#the-records-about-a-row) shows how.

### What the trail is not

**It records writes.** A read leaves nothing here. Who *saw* somebody's data is
the [access record](../runtime.md#the-access-record-111), a table of its own
beside the trail, `Access`, which `pd new` wires: a row for each call that
carried a field declared `personal`, with who called, from where, whose data and
how it ended. The trail is not widened to hold reads: `object_id` is the thing
that changed, `patch` is the delta and `value` is the state, and a `List` has
none of the three. Reads also outnumber writes by orders of magnitude, and
mixing them turns "what happened to this row" into a scan of the one table that
never stops growing.

A read of a row that holds nobody's data is on neither. A deployment that has to
say who *looked at* one keeps a stream of its own, and every system that does
keeps it separate: Kubernetes' audit is a log with a level per rule, and its
recommended policy records reads as metadata only, never the response;
CloudTrail splits management events from data events and bills them apart.

What makes such a stream an audit record is not where it is stored but three
properties:

| | |
| --- | --- |
| it is not gated by a level somebody turns off | **payday's**, and it is why `authenticated` is `Info` |
| it is not dropped under backpressure | **yours** — a synchronous processor and an exporter that blocks |
| its subject cannot delete it | **yours** — where the pipeline lands |

The second is a configuration and not a limitation of logs. OTel's default
processor batches and may drop; a simple one exports each record and waits.
`otel:` is the OpenTelemetry Collector's own configuration language inlined, and
payday adds only what your file did not name — so a deployment that describes a
synchronous pipeline gets that, unmodified.

payday's part is the one you cannot configure your way to: an `authenticated`
line for **every call it serves**, at a level a deployment keeps — who, from
which credential type, in which tenant. It says that a call was made and not
what it answered; the delivery guarantee is yours to choose.

---

## 9. Erasure

Every entity has to say what `Erase` does to a row: a field marked `erased:` for
soft, `erase: {hard: {}}` for hard, and silence is refused. The table and why it
is a refusal are in
[the schema guide](schema.md#erasure--required-one-way-or-the-other). What the
choice costs *here* is the trail.

Soft keeps the row, so the erasure is filed under the tenant that held it, and at
the content level `value` it keeps that row as the erase left it. Hard leaves
nothing to read, so the record goes under the actor's tenant with an empty
`value` (§8).

Either way the trail outlives what it names: what the writes before the erase
said is still readable there, at the level the deployment keeps and less every
field declared `personal` or `secret`. An obligation to destroy the rest is
answered by a retention policy rather than by the erase.

---

## 10. Whose names these are

`Tenant`, `Holder`, `Audit` and `Outbox` are payday's entities and they land in
**your** proto package: `pd gen` copies the files in and rewrites their
`package` line, so a caller of your app says `/app.TenantService/Get` beside
`/app.RobotService/Get` and never has to learn the name of the framework to say
who they are. Only the transports keep the `payday.` name, because a transport
describes no domain and has nothing per app in it to rename. What the rewrite
covers, which names survive it, and what two apps sharing a proto package are
claiming about their schemas, is
[the generation contract](../schema.md#3-whose-names-these-are).

---

## 11. What payday does not do

- **No superuser.** Nothing anywhere compares an identifier against a well-known
  one and answers "everything".
- **No roles or per-object rules of its own.** payday supplies the wall and the
  seams; the rules are yours, and each kind has its place. "Admins may erase
  Robots" is a method role: `rbac` answers a holder's grants and your
  `gate.Policy` checks the method against them
  ([method policies](file-policy.md)). "A released revision cannot change" is
  about the row a write changes: [admission](admission.md). "This team may read
  this document" is about one object, which `gate.Policy` cannot say --
  `gate.Call` names the method and the caller, and no object -- so it goes to a
  set, a scope or an engine: [Ask a relationship engine](relationships.md).
- **No credential minting.** Something else issues them; `auth` reads them.
- **No IdP.** payday reads credentials and enforces them. OIDC, SAML, LDAP,
  magic links — all of that produces the credential `auth` then reads.

---

## 12. Putting it together

```go
// The innermost servers: one behind the wall, one not.
walled,  err := pd.NewSink(db, bare.WithMinter(pd.Minter()),
	bare.WithRecorder(bare.Recorders{pd.Recorder(content), pd.WatchRecorder(w)}), // content: c.Audit.Contents()
	bare.WithScope(bare.Scopes{pd.Wall(), pd.Grouped(sitesOf)}))
ungated, err := pd.NewSink(db, bare.WithMinter(pd.Minter()), /* … */)

// The stack a caller reaches. Gate is outermost, so nothing behind it asks again.
stacked, err := app.Build(walled.WithWatch(w), pd.AuditBuild(), pd.GateBuild())

// And what the deployment works through: no wall, no gate.
own, err := app.Build(ungated.WithWatch(w), pd.AuditBuild())

// Who is calling comes first: everything after it reads the frame.
h := auth.Seq(auth.Bearer(sessions), auth.MTls())
chain := grpcx.Serving(ctx).
	WithUnary(auth.InterceptorUnary(pd.App, h, resolver, auth.PublicDefault)).
	WithStream(auth.InterceptorStream(pd.App, h, resolver, auth.PublicDefault)).
	With(gate.Interceptor(policy))

g := grpc.NewServer(chain.ServerOptions()...)
app.RegisterServer(g, stacked)
```

Read top to bottom, that is the whole of it: who is asking (`auth`), what they
may see (`gate.Policy`), what their credential allows of it (`frame.Grant`), and
the predicate that carries the answer into every query (`pd.Wall`).

---

## 13. Checklist

Before a deployment is reachable by anyone:

- [ ] `auth.Plain` is not wired, or is wired only where everyone who can reach it
      is already trusted to tell the truth. It believes whatever it is told.
- [ ] Every entity that is **not** behind the wall says `global: {}`. Grep for
      it and read the list. One that says `global: {writes: {}}` is written by a
      caller of any tenant whom your policy does not refuse.
- [ ] The server a caller reaches was built with `bare.WithScope(pd.Wall())`,
      and the ungated one is not the one being served.
- [ ] `gate.Interceptor` is installed **behind** `auth.Interceptor` — it reads
      the actor.
- [ ] If you inject a policy, it went to **both** `gate.Interceptor` and
      `c.Server.Guard`. The second is the rows a watch sends, which are not
      the method gRPC dispatched.
- [ ] If you change what is public, you changed `Server.Public`, which both
      `auth.Interceptor` and the guard are given -- not a copy of it in one
      place.
- [ ] Credentials your issuer mints have a `Grant` you meant. The zero value
      allows nothing; `frame.Whole()` narrows nothing.
- [ ] If you declared field 3, `pd.Grouped` is in the `bare.Scopes` beside the
      wall.
- [ ] An entity whose second edge must land in the same tenant as its first says
      `agrees:`. The gate does not ask that question and cannot.
- [ ] If the trail has to show that nobody edited the rows past the servers,
      `audit.digest.key` is set -- `audit.digest.since` says when, if there were
      writes before it -- and something runs the check on a schedule
      ([showing that the archive is what it was](operator.md#6-showing-that-the-archive-is-what-it-was)).

---

## Where to go next

| | |
| --- | --- |
| [schema.md](schema.md) | declaring the entity all of this is generated from |
| [server.md](server.md) | the stack each of these rules sits in |
| [client.md](client.md) | reads, writes and the store a page sees this through |
| [signing-in.md](signing-in.md) | putting a login in front of it |
| [relationships.md](relationships.md) | asking an external relationship engine about objects |
| [tenancy.md](../tenancy.md) | the model behind the wall, and deploying per tenant |
| [schema.md](../schema.md) | what the schema owns, field 3, identifiers, slugs |
| [runtime.md](../runtime.md) | every package, and how each rule is enforced |

For verified device/person or agent/person calls, both parties are checked,
unless the verifier marks the caller as acting by a delegation it held the call
to; then only the person is. See [Work at a shared device](representing.md) for
verification, delegated agents and direct-only RPCs.

For refusals that depend on the write request and previous row, use
[Admission](admission.md) after the gate and wall. It can also consult both
parties of a represented call.
