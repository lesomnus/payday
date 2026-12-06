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
| which rows `ResourceService.Search` finds | the same `relation.Guard`: with a search engine, its `relation.Lister` narrows what the engine is asked before it is; either way each row is read back through the stack -- [the search](#search) |
| a list with no container, "everything shared with me" | a [computed read resource](schema.md#11-a-computed-read-resource) |
| which methods a role may call | not an engine: `rbac`, read by your `gate.Policy` ([method policies](file-policy.md)) |

On SpiceDB, start with [the reference adapter](#spicedb-the-reference-adapter):
payday ships it, and the rest of this page is what it plugs into.

---

## SpiceDB: the reference adapter

`github.com/lesomnus/payday/relation/relationspicedb` is a `relation.Checker`
and a `relation.Lister` answered by SpiceDB, and a `frame.Sets` for the set at
field 3. It is a Go module of its own, so SpiceDB's client is in your
`go.mod` only if you ask for it:

```sh
go get github.com/lesomnus/payday/relation/relationspicedb
```

### Install it

```go
adapter, err := relationspicedb.New(client, relationspicedb.Options{Names: pd.RelationNames})
guard, err := pd.NewRelations(adapter, relation.Options{Entities: []string{"app.Robot"}})
walled = walled.WithRelations(guard)
```

`client` is anything with SpiceDB's `CheckBulkPermissions` and
`LookupResources` -- an `authzed.Client`, or
`v1.NewPermissionsServiceClient(conn)` -- connected and authenticated as you
connect it; the adapter adds no credentials, retries or caches of its own.
`relationspicedb.New` refuses, at start, every name SpiceDB would refuse --
a type, a permission, an `add_<type>`, a `clear_<field>`, the type of a
caller -- rather than leave it to the first request.

An `Add` is asked of the parent the row is put under, since a row that does
not exist yet has no tuples to ask about. `pd.RelationNames` says which rows
an entity can hang from, nearest first: its set at field 3 when it has one,
then the first edge on its way to its tenant -- a robot's cell and then its
tenant, a cell's tenant, a joint's robot when a joint reaches its tenant
through one (`robot:<robot>#add_joint`). **The parent of a write is the
nearest of these its request sets**: a robot added in a cell is asked
`cell:<cell>#add_robot`, and one added in no cell -- the set is optional --
`tenant:<tenant>#add_robot`. A type that can hang from two kinds of parent
needs its `add_<type>` on both, as `robot` does in the schema below. A cell
named by nothing the caller can see is that robot's parent all the same, and
refuses the `Add`: it does not fall through to the tenant, or naming a cell
that does not exist would add a robot under its tenant.

`Parents` names one edge instead, or none:

```go
adapter, err := relationspicedb.New(client, relationspicedb.Options{
	Names:   pd.RelationNames,
	Parents: map[string]string{"app.Cell": ""},
})
```

That refuses every `Add` of a cell without asking: with no parent there is
nothing to ask, and the answer to a question nobody wrote a rule for is no.
**The parent is the only edge whose target a write is asked about**, and the
only one whose clearing is, so naming another, or none, says the table's are
not containers to your app: with `"app.Robot": "tenant"`, moving a robot from
one cell to another, or out of any, is decided by `robot#patch` alone, and
with `"app.Robot": ""` every `Add` of a robot is refused while a move is its
`patch`. An entity with no parent at
all -- a global one, the tenant itself, or one that names its tenant by a
column -- has none unless `Parents` names one.

### What it asks

Every name is `relation`'s default: an object's type is its entity's table
name, its id is the identifier, a permission is the action's value, and the
subject is the caller, `holder:<actor>`. One `Check` is one
`CheckBulkPermissions` request, however many items it carries:

| the item | is asked |
| --- | --- |
| `Read` of a robot | `robot:<robot>#read` |
| `Patch` of a robot | `robot:<robot>#patch` |
| `Patch` that carries its cell -- a move, or the cell it already has | `robot:<robot>#patch` and `cell:<that cell>#add_robot` |
| `Patch` that carries its tenant and no cell | `robot:<robot>#patch` and `tenant:<tenant>#add_robot` |
| `Patch` or `Apply` that clears its cell -- takes it out, under its tenant | `robot:<robot>#patch` and `robot:<robot>#clear_cell` -- the row, not a parent |
| `Erase` of a robot | `robot:<robot>#erase` |
| `Add` of a robot in a cell | `cell:<its cell>#add_robot` -- the parent, never the row |
| `Add` of a robot in no cell | `tenant:<its tenant>#add_robot` |
| `Add` or `Patch` whose nearest parent is named by nothing the caller can see | nothing: refused |
| `Add` that sets no parent, or of an entity with none | nothing: refused |
| `Patch` that sets no parent and clears none | its own `patch` alone: there is nothing to be moved under |
| `Patch` that clears an edge that is no parent | its own `patch` alone, as one that sets such an edge |
| an action it was given no permission for | nothing: refused |
| `Read` of an entity's `pdid.None`, what a name of no row is asked as | asked, so that it costs what a refused row costs, and answered no |

An `Add` and a move into the same parent are one rule, so they are never
answered differently. A `Patch` is handed every edge its request sets, changed
or not, and nothing says which parent the row had before: one that restates
its cell is asked `add_robot` of it, as a move is.

**A write that clears a parent is asked of the row**: a `Patch` with
`cell_null`, or an `Apply` whose document removes `cell`, takes the robot out
of its cell and leaves it under its tenant, and is asked
`robot:<robot>#clear_cell` beside its `patch`. Not `tenant#add_robot`, as an
`Add` in no cell is: the request that clears a cell does not name the tenant,
a write is asked before the row is read, and the caller's tenant is not
necessarily the robot's. What the request does name is the robot, and the
engine knows what the robot is in -- so the schema says, on the robot, who may
detach it. It is asked by the same rule as `add_<type>`, whenever the edge is
a parent: a schema whose writes never clear a parent needs no `clear_<field>`,
and one whose writes do fails them `Unavailable` until it defines it. A
`Patch` that sets and clears an edge in one request clears it, as the server
writes it, and is asked as a clear.

A move from one cell to another asks nothing of the cell it leaves: nothing
says which that was. A schema that must guard leaving a cell for another puts
it in the robot's own `patch`, as `clear_cell` guards leaving it for none.

Edges other than the parents are not asked about. A represented call
(`Frame.Caller`) is asked for the person and for the device, in the same
request, and allowed only when both are; a delegated one (`Frame.Delegated`)
for the person alone -- the rule `gate.Decide` applies. A call with no
persistent actor, or one of an entity `pd.RelationNames` does not have, is
refused without asking.

**The schema needs a definition for each type a caller can be**, even an
empty one -- `holder` below -- since every request names one, and a call
whose caller's type the engine's schema lacks fails `Unavailable` rather than
answer. A caller is a row of your holder entity. A call an account makes as
itself is the account, whose identifier is the identity provider's: it is
typed by that identifier's domain as any row is -- asked as that entity's
type when the domain is one in `pd.RelationNames`, and refused without
asking when it is none.

A read or write the relations refuse is `PermissionDenied`; a list simply does
not show the row.

### A schema in the default names

For the robots in cells in tenants this page uses -- the cell is the set at
field 3, the tenant the cell's parent and the cell the robot's:

```zed
definition holder {}

definition tenant {
	relation member: holder
	relation admin: holder

	permission read = member + admin
	permission patch = admin
	permission erase = admin
	permission add_cell = admin
	permission add_robot = admin
}

definition cell {
	relation tenant: tenant
	relation operator: holder
	relation viewer: holder

	permission read = viewer + operator + tenant->admin
	permission patch = operator + tenant->admin
	permission erase = tenant->admin
	permission add_robot = operator + tenant->admin
}

definition robot {
	relation tenant: tenant
	relation cell: cell
	relation owner: holder

	permission read = owner + cell->read
	permission patch = owner + cell->patch
	permission erase = owner + cell->erase
	permission clear_cell = cell->operator + tenant->admin
}
```

Each row is `read`, `patch` and `erase`; each parent is `add_<child type>`
besides, one per kind of child, so that who may add a robot to a cell and who
may add a tool to it are two rules; and a row that can be taken out of a
parent is `clear_<field>`, here `clear_cell`: whoever operates the cell the
robot is in *at that moment*, or administers its tenant, may take it out.
Owning the robot is not enough on its own -- but an owner who operates
another cell may move the robot there (its `patch`, and that cell's
`add_robot`) and then take it out, since by then they operate the cell it is
in. That is the rule as written: leaving a cell for another is decided by
the robot's `patch`, above. A schema that must stop the two steps makes
`patch` on the robot, or `add_robot` on a cell, as strong as it needs to be.
The relation from a row to its parent is named by the edge's field (`cell`,
not `cell_id`), and `tenant` is there for that rule, with its tuple written
as `cell` is.

What makes a holder able to read a robot is two tuples, written by you: where
the robot is, and who views the cell.

```text
robot:<robot>#cell@cell:<cell>
cell:<cell>#viewer@holder:<holder>
```

Write every id exactly as `pdid.Id.String()` renders it -- lower case,
dashed. SpiceDB keeps an id as the string it was given, so a tuple under any
other spelling of the same identifier is another object to it: one this
adapter neither asks about nor lists.

The adapter's tests write this schema, from this page, into a real SpiceDB.

### Override a name

Each default can be replaced: a prefix before every type, for one engine that
holds several apps' tuples; a type per entity; a permission per action -- the
one of `relation.Add` is the stem of `add_<type>` -- and who a caller is to the
engine, for an app whose subjects are not its actors.

```go
adapter, err := relationspicedb.New(client, relationspicedb.Options{
	Names:       pd.RelationNames,
	Prefix:      "myapp", // myapp/robot, myapp/holder
	Types:       map[string]string{"app.Robot": "droid"},
	Permissions: map[relation.Action]string{relation.Read: "view", relation.Add: "create"},
	Parents:     map[string]string{"app.Robot": "cell"},
	Subject: func(f *frame.Frame) (string, string, bool) {
		return "myapp/account", f.Account.String(), !f.Account.IsZero()
	},
})
```

That asks `myapp/droid:<robot>#view` and `myapp/cell:<cell>#create_droid`.
`Subject` is called once for each party of a call; answering `false` is
nobody, and refuses the call. What it answers is an engine object, so the id
is an identifier, not a name: SpiceDB takes letters, digits and `/ _ | - = +`
in one -- no `@`, so not an email address -- and never `*`, which is every
subject of the type. One it refuses fails the call `Unavailable`, before
anything is sent.

`relationspicedb.Options.Entities` takes the patterns you give the Guard. Left
out, every entity in `pd.RelationNames` is held to SpiceDB's rules at start,
so an entity the relations do not decide whose name SpiceDB cannot take -- a
two-letter one -- would stop the app starting; name the ones they decide.

### Consistency, and what it costs

**Every request is fully consistent by default**: a tuple deleted is not seen
by the very next request. That is SpiceDB's `fully_consistent`, which reads
past its caches -- in SpiceDB's own words it "dramatically" impacts latency --
so the default is the slowest answer the engine has, on every read and every
write.

Reads can be made faster; writes cannot. A request with any write in it is
fully consistent whatever the options say.

```go
adapter, err := relationspicedb.New(client, relationspicedb.Options{
	Names: pd.RelationNames,
	Reads: relationspicedb.AtLeastAsFresh,
	Token: func(ctx context.Context) (string, bool) {
		return tokens.Newest(frame.Must(ctx).Tenant) // what your tuple writes got back
	},
})
```

- `relationspicedb.MinimizeLatency` reads whatever the engine has nearest: a
  revoked permission still reads for as long as its caches keep the old
  answer.
- `relationspicedb.AtLeastAsFresh` reads data at least as new as the ZedToken
  `Token` answers -- the one SpiceDB gave back when you wrote the tuples that
  must be seen. With no token it reads fully consistent. The Guard calls the
  adapter with the frame and **none of the request's context values**, so the
  token is found from the frame or from your own state, not from a value an
  interceptor put in the request's context. (`Sets`, below, has a `Token` of
  its own, which is called with the request's context, values and all.)

### The set at field 3

The hand-written `cellsOf` [below](#the-rows-of-a-container-the-set-at-field-3),
written once, and installed where `cellsOf` is, beside `pd.Wall()`:

```go
cells, err := adapter.Sets("app.Cell", relationspicedb.SetsOptions{})
grouped := pd.Grouped(cells)
```

It asks `LookupResources` for `cell`, `read` and the caller, and keeps the
answer for the call when the call has a place for it: install
`relationspicedb.Remembered` as a unary interceptor. It fails `Unavailable`
when the engine does, and `ResourceExhausted` past `relation.DefaultMost`
sets -- that bound, whatever `relation.Options.Most` is, since no Guard
stands in front of it to say another.

**It is fully consistent** whatever the adapter's `Reads` are. A set narrows
every query of the sink it is on -- the row a `Patch`, an `Apply` or an
`Erase` matches, the cell the gate reads for an `Add` -- and is not told
which it is serving, so a membership it reads from a cache narrows writes
from that cache too. `SetsOptions.Reads` relaxes it, knowing that.

### A list that names no rows

The adapter is a `relation.Lister`: an open `List` is narrowed to what
`LookupResources` answers. The Guard tells it the bound it holds a list to,
`relation.Options.Most`, and it reads one more than that and stops, so a
caller who may read more is refused `ResourceExhausted` rather than shown a
list cut short. On a represented call either party able to read more than
that refuses the list, even when what both may read is fewer.

### Running it

- **The engine down** closes the reads and writes of every entity the Guard
  decides, `Unavailable`, and an engine too slow for `relation.Options.Timeout`
  closes them `DeadlineExceeded`. Every other entity, and every call `Skip`
  says yes to, is untouched. A type or a permission the engine's schema
  lacks closes the call the same way: one such item fails all of it, rather
  than answer no and hide the mistake.
- **Renaming a message renames its type.** `(payday.entity).formerly` moves
  your table; the tuples under the old type are yours to move, and the old
  names are in `pd.RelationNames` (`Names.Formerly`).
- **It writes no tuples**, and no schema. Keeping the engine's tuples in step
  with your rows is [yours](#the-tuples-are-the-apps).

To try it against a real SpiceDB, `./scripts/with-spicedb.sh` starts SpiceDB's
in-memory testing server and runs the adapter's tests against it, and then
payday's test app with the adapter installed.

Test your own schema the same way: serve your app as its `cmd` does, with the
adapter installed on a client of the engine `PDTEST_SPICEDB` names, write the
schema and each case's tuples through SpiceDB's client, and call through a real
connection ([testing](testing.md#4-through-a-real-connection)). `spicedb
serve-testing` keeps a datastore for each bearer token, so a test that
presents its own sees no other's tuples. Skip without `PDTEST_SPICEDB`, and
make a skip fail the CI job that provides one: a skipped engine test is a pass
that asked nothing. And hold the schema to `pd.RelationNames` in a test that
needs no engine -- every type a table, every relation to a row an edge, every
`add_<type>` on a parent the table names, every `clear_<field>` on a row whose
parents name it -- so that renaming a message or an edge fails it rather than
detach the schema. payday's test app does all of
this (`internal/apptest/cmd/spicedb_test.go`). And run the walk's refusing
passes with the adapter against your schema
([testing](testing.md#with-your-adapter-and-a-real-engine)): every generated
path is then asked in your names, and a type or permission the schema lacks
fails it.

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

On SpiceDB, [use the one payday ships](#spicedb-the-reference-adapter). The
one below is the interface, for any other engine.

`relation.Checker` is one method: given a `relation.Query` -- the caller
(`Frame`, a copy with its secrets removed), the outer `Method` and the
generated operation `By`, and the `Items` -- answer `allowed[i]` for
`Items[i]`. An error means *could not say*, and fails the whole call
`Unavailable`; it is never read as a no, nor as a yes.

What each action is asked, and what the item carries:

| `Item.Action` | asked by | `Item.Object` | `Item.Edges` |
| --- | --- | --- | --- |
| `relation.Read` | every read: `Get`, `List`, `Watch`, the resource stream, and beside every write of a row | the row's identifier, whether or not a row has it | none |
| `relation.Patch` | `Patch` and `Apply`, in the same check as the read | the row's identifier | the edges it moves -- a `Patch`'s fields, an `Apply`'s document compiled as the server compiles it; an edge it clears is not among them, and its field is in `Item.Cleared` |
| `relation.Erase` | `Erase`, in the same check as the read | the row's identifier | none |
| `relation.Add` | `Add`, and every item of an `AddMany` in one check | the identifier the caller supplied, or the entity's `pdid.None` when the server will mint one | every edge the request sets |

Each edge is a `relation.Link`: the edge's field name (`cell`), the target's
entity and type, and the target's identifier. An edge the request named by
alias or slug arrives resolved to its key, as the rest of the request is,
when the target's entity is one the Guard asks about. Two values of `Object`
are no row, and an adapter reads both as *not a parent this caller may put
anything under*: the zero identifier, for a name nothing resolved (of an
entity the Guard does not ask about), a key that is no identifier, or a
reference that names nothing, which the server then refuses; and the target
entity's `pdid.None`, for a name of no row the caller can see.

An edge a write clears carries no `Link` -- it points at nothing -- and its
field is in `Item.Cleared`, in the order of the entity's edges: a `Patch`
with `cell_null`, or an `Apply` whose document removes `cell`, carries
`Cleared: ["cell"]`. An edge set and cleared in one `Patch` is cleared, as the
server writes it. Nothing says which row the edge pointed at before -- a
write is asked before the row is read -- so decide a clear by the row
itself: the engine holds the row's present relations. An `Add`, a read and an
`Erase` clear nothing.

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
- **A reference that names nothing** -- none, an empty one, an empty key, a
  slug with nothing in it, with no tenant, or with a tenant that names
  nothing -- wherever it is in the request: as the row of the call, as an
  edge an `Add`, an `AddMany` or a `Patch` sets, in a `List` filter, or as a
  slug's tenant. It is not resolved, not rewritten, and nobody is asked about
  it as a row to read: it is sent on as it is, and the server behind refuses
  it with the request's own `InvalidArgument`, in the words and field path
  no Guard gives, before it runs any statement for it. A *write* that sets
  such an edge is still asked of the adapter, in the write's own check, with
  the edge as a `Link` to the zero identifier, and the decision comes before
  validation: through the gate, the gate's read of the edge answers first,
  `InvalidArgument`; on a sink with no gate in front, an adapter that decides
  the write by that edge -- as the SpiceDB one refuses a parent it cannot
  name -- answers `PermissionDenied`, "relations: this caller may not make
  this write", before the server behind validates the request. Neither tells
  anything of any row.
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
it cannot ask anything of a refused image. A subscriber with no credential --
a stream the deployment serves to anybody, of a type whose `Get` it made
public too ([the resource API](resources.md#wire-the-server)) -- is sent no
image of an entity the relations decide, and the engine is not asked: they
are of somebody, and the entity's `Get` answers nobody `Unauthenticated`.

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

### Search

`ResourceService.Search` reads every row it answers through the served stack
-- each type's `List`, or its `Get` -- as the caller, so the relations on the
walled sink decide what it shows as they decide what those show; `pd.Search`
finds them through the stack, as the projector is found. With no search
engine there is nothing more to it: each `List` is narrowed as an open
`List` is, by the `relation.Lister`, and a type whose `List` cannot be
narrowed -- no `Lister`, or more than `relation.Options.Most` rows -- is said
in the answer, or answered with the error when the request named the type.
**With a search engine the `Lister` is needed**: the rows the caller may read
are put in the engine's query, so that a row the relations refuse is never a
candidate, rather than one found and then dropped -- which a page's length and
`more` would tell of (payday#338). Each candidate is read back by one `List`
filtered by reference to it, one `Check` a type. `Skip` is asked with
`/payday.ResourceService/Search`, the method gRPC dispatched: do not skip it,
since a search reads every type under it. See
[the search guide](search.md#the-path-a-search-takes).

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
  `pd.ResourceProjector` instead asks nothing there; `pd doctor` says so of
  an app that builds a Guard (`pd.NewRelations`) and refers to the function,
  in any file some build of the app could include. It reads the syntax, and
  does not see what only the types would show: a Guard built otherwise, or
  the function reached through another package that re-exports it.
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
- **A request with two faults may be answered for the other one.** An `Add`
  that names a row by a name nobody has and is wrong in another way -- a
  later field invalid, a unique value taken, an edge that names nothing --
  may be answered for that other way where no Guard answered the name not
  found, on a sink with no gate in front or for a named edge the gate does
  not read; see [What relations do not cover](#what-relations-do-not-cover).

And, a correction rather than a difference: a name of another row is read
through that entity's narrowing, so one a set or an account's declared reads
keep from the caller no longer matches.

A request whose only fault is a reference that names nothing, wherever it is,
is not among them: the reference is sent on as it is, not asked about as a
row to read, and the server behind refuses it `InvalidArgument` in its own
words, running the statements it runs with no Guard -- it reads such a
reference through the same predicate builder the sink tried it with, before
any statement of its own, so it never resolves a name from it. A write that
sets such an edge still carries it to the adapter as a `Link` to the zero
identifier, which one that allows everything allows.

## What relations do not cover

What it does not hide, or does not decide:

- **Writes made around the sink**: through ent, or a `bare` server, directly
  -- as reads made that way are not narrowed. The app's own code that writes
  through the walled stack is asked.
- **That a name names a row the caller may not read**, in its own tenant: such
  a name is `PermissionDenied`, where a name nobody has -- or only another
  tenant has -- is `NotFound`. A unique name is told taken by `AlreadyExists`
  anyway. By key nothing of the kind is told. And the gate's read of a row a
  write's own name goes through -- a slug's tenant -- asks the relations
  nothing: that is the wall's question
  ([permissions](permissions.md#what-the-gate-reads-and-what-it-does-not)), and
  the name itself is decided here, in the sink, as with no gate in front.
- **What the engine says of a key, before the request is validated.** A
  `Get`, `Patch`, `Apply` or `Erase` naming a key the engine refuses is
  `PermissionDenied` where it would be `InvalidArgument`. The same for any
  row the key could name, there or not. What a layer above the sink refuses
  first, such as the gate compiling an `Apply`'s document, it refuses first.
- **A write needs a read.** A caller the engine lets write a row and not read
  it is told it may not read it.
- **Where a row moved from**: a write that moves an edge carries its new
  target, and one that clears an edge the edge's field (`Item.Cleared`), but
  neither the row the edge pointed at before. A rule about leaving a parent
  is asked of the row itself.
- **How long a write took**: a key the engine lets the caller read and not
  write, of a row the caller cannot see, costs one primary-key lookup more
  than one it lets it write, though both answer alike.
- **Which of two mistakes an `Add` is answered for**, on a sink with no gate in
  front or for a named edge the gate does not read: an `Add` that names a row
  by a name nobody has and is wrong in another way -- a later field invalid,
  a unique value taken, an edge that names nothing -- may be answered for the
  other mistake where no Guard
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
- **What is recorded about a row**: its trail, its past and its access record
  are read by RPCs of their own, which no relation decides --
  [below](#the-records-about-a-row).
- **What is read elsewhere**: the title `pd.PastNames` names a row by, and app
  code reading ent or `bare` directly.

Three things hold what is covered, and answer three questions. Whether the
sink behaves rightly is held by payday's own tests of one entity in depth;
whether that behaviour is generated for every entity, by payday's generator
test, on the generated text, which shows a piece is there and not that it is
right; and whether every RPC of an app is asked about and its answer used, by
`pdtest.Covered`, the walk an app runs on its own server. An app relies on
the first two because its sink comes from the same generator. The walk holds
each generated operation of an entity the relations decide to the Check it
asks and what it answers, through engines that refuse everything, allow
everything, and allow reads and refuse writes; and, for each entity the app
hands it a row of, to the plain cases of that row -- a read or a write refused
by key and by name, a List naming it, an open List's first page, a Get's
carried rows. An entity walked without a row is held only to what it asks.
It fails for any other RPC nobody wrote a reason beside, and does not hold
the RPCs an app wrote itself, which read and write whatever their code does,
nor the resource stream: those are the app's to test. `pdtest.Engine` is the
engine for that walk and for the app's own rules. See
[Testing, relationships](testing.md#9-relationships) for exactly what each
part proves.

### The records about a row

A Guard hides a row. It does not hide what was recorded about the row, which
payday keeps in three stores of its own and serves through RPCs of their own:

| | read by | what a caller reads of a row the engine refuses it |
| --- | --- | --- |
| the trail | `AuditService.Get`, `List` by `object_id` | each write of it: who made it, the RPC, the patch -- an `Add`'s sets every field it wrote -- and, at `audit.content: value`, the row as the write left it. No `personal` or `secret` value; `fields` still names them as set |
| the past | `EventService.Get`, `List` by `subject_id`; `FactService.Get`, `List` by `subject_id` | the events about it, each with its message, and its facts: each field and its value from a moment on |
| the access record | `AccessService.Get`, `List` by tenant | each call that carried its personal data: who, the RPC, when, and how it ended -- a read the engine refused included |

Each is behind the wall, so a caller of another tenant reads none of it.
Inside the tenant nothing else stands in the way: **with no `gate.Policy`, the
gate asks no question of the method, so every holder of the tenant may call all
eight** -- and one the engine refuses a robot reads the robot's trail, events,
facts and access rows exactly as with no Guard.

The trail is not narrowed by the relations, and that is the decision rather
than a gap. A row of it is a write as it was made, for whoever answers for what
happened in a tenant -- an auditor -- and not for everybody who may read the row
today: it holds the patch and the row the write left, more than a reader of the
row is shown. Its rows are keyed by identifiers of their own that no engine
holds a tuple about, which is why no pattern of `relation.Options.Entities`
selects them, `*.*` included; narrowing a read of them by the object each is
about would make the trail's shape a product API, and its rows, which nothing
rewrites, the history a product corrects. The generated `EventService` and
`FactService` read the past as plainly, with no relation asked, and
`AccessService` the access record, so all three are treated as the trail is.

An app that installs relations does two things about it.

**Restrict the record reads to a role**, in its `gate.Policy`. That is the one
seam that reaches payday's own services: their `.proto` files are copied into
the app by `pd gen`, so it cannot annotate them, and a Guard selects none of
them. `May` is asked of every RPC gRPC dispatches, by the name gRPC knows it
by, before anything is read:

```go
// recordReads are the RPCs that read what was recorded about rows: the
// trail, the past and the access record. A pattern per service rather than
// its Get and List, so a method the service gains later is restricted
// before anybody thinks of it -- the direction this has to fail in.
var recordReads = []string{
	"/app.AuditService/*",
	"/app.EventService/*",
	"/app.FactService/*",
	"/app.AccessService/*",
}

func (p auditing) May(ctx context.Context, c gate.Call) error {
	if !slices.ContainsFunc(recordReads, func(m string) bool { return frame.Covers(m, c.Action) }) {
		return nil
	}
	if c.Actor.IsZero() || c.Tenant.IsZero() {
		// A principal with no row is no name a binding can hold.
		return status.Errorf(codes.PermissionDenied, "%s: the records are an auditor's to read", c.Action)
	}

	// By identifier and not by alias: an alias can be renamed onto
	// somebody, and a binding would follow it.
	gs, err := p.roles.Grants(ctx, "@"+c.Tenant.String()+"/"+c.Actor.String())
	if err != nil {
		// Never read as no grants: that is a refusal nobody can tell from
		// a real one.
		return status.Error(codes.Unavailable, "roles are unavailable")
	}
	if !rbac.Allows(gs, c.Action) {
		return status.Errorf(codes.PermissionDenied, "%s: the records are an auditor's to read", c.Action)
	}
	return nil
}

// Where is the answer with no policy: the caller's own tenant. A policy
// answers both questions, and this one changes only the first.
func (auditing) Where(_ context.Context, c gate.Call) (frame.Tenants, error) {
	if c.Tenant.IsZero() {
		return frame.Only(), nil
	}
	return frame.Only(c.Tenant), nil
}
```

`auditing` is `struct{ roles rbac.Source }`, set as the server's `Policy` --
which the test app's `serve.go` hands to `gate.Interceptor` and to
`c.Server.Guard` both -- and its roles are [`rbac`](file-policy.md)'s, a file
or a store of your own, binding the role to holders by identifier:

```yaml
roles:
  '@<tenant id>/auditor':
    methods: ['/app.AuditService/*', '/app.EventService/*', '/app.FactService/*', '/app.AccessService/*']
bindings:
  - role: '@<tenant id>/auditor'
    holder: '@<tenant id>/<holder id>'
```

A holder without the role is refused each of the eight `PermissionDenied`, in
the policy's words; one with it reads the records of a robot the engine refuses
it, which is what an auditor is for. The policy decides the RPC gRPC
dispatched, so an RPC of your own that reads the trail inside it is decided by
its own name, and is yours to restrict as well.

**Answer a resource's history from the past**, through an RPC of your own that
reads the resource through the walled sink first. The past is the history
people read in the product ([Keeping a past](past.md)), and the `Get` is the
relations' question: decided before the row is looked for, `PermissionDenied`
to a caller refused it, and then nothing of the past is read.

```go
func robotHistory(ctx context.Context, sink pd.Sink, s past.Store, ref *app.RobotRef) ([]past.Line, error) {
	v, err := sink.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: ref}.Build())
	if err != nil {
		// PermissionDenied, refused by the relations; NotFound, behind the
		// wall or never there.
		return nil, err
	}
	return past.Timeline(ctx, s, pdid.Id(v.GetId()), past.Known{})
}
```

The `Get` is the whole of it. The past's reads are narrowed by the wall and by
nothing else, so the same handler without it answers a robot's history to a
caller who may not read the robot. Where such an RPC is declared is
[an RPC of your own](schema.md#an-rpc-of-your-own), and its answer is yours to
shape from the lines.

`internal/apptest/cmd/relation_records_test.go` runs all of it: the eight RPCs
answered to a holder the engine refuses the robot, the same app with
`auditing` installed, and `robotHistory` called for a holder the engine allows
and for one it refuses -- with the store asked for no read the second time --
and without its `Get`.

---

## Where to go next

| | |
| --- | --- |
| [permissions.md](permissions.md) | the wall, the gate and field 3, which every answer here is met with |
| [admission.md](admission.md) | the write-side seam, and its relationship example |
| [resources.md](resources.md) | the resource stream, its recorder and the outbox |
| [representing.md](representing.md) | the two parties of a represented call |
| [file-policy.md](file-policy.md) | method roles with `rbac` |
