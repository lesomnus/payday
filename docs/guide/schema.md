# Declaring an entity

An entity is a message with two options on it. Everything else payday builds —
the service, the wall, the identifier, the list, the watch, the trail, the
TypeScript — comes out of that declaration and is regenerated whenever it
changes.

This document is what those options say. For who may *see* what comes out, read
[Permissions and the wall](permissions.md).

---

## 1. One entity, whole

```proto
edition = "2023";

package app;

// payday's entities are copied **into** this package on every generation, so
// the tenant is under it and never at `payday/tenant.proto`.
import "app/payday/tenant.proto";
import "google/protobuf/timestamp.proto";
import "orm.proto";
import "payday.proto";

option features.field_presence = IMPLICIT;
option go_package = "github.com/acme/app";

message Robot {
  bytes  id     = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string alias  = 4;
  string name   = 5;
  string desc   = 6;

  google.protobuf.Timestamp date_updated = 13 [(orm.field) = {version: {}}];
  google.protobuf.Timestamp date_erased  = 14 [(orm.field) = {erased: {}}];
  google.protobuf.Timestamp date_created = 15 [(orm.field) = {immutable: true, default: ""}];

  option (orm.message) = {
    rpc: {add: {}, get: {}, patch: {}, erase: {}}
    indexes: [
      {name: "page", refs: [{name: "tenant", number: 2}, {name: "date_created", number: 15}, {name: "id", number: 1}]},
      {name: "slug", refs: [{name: "alias", number: 4}, {name: "tenant", number: 2}], unique: true}
    ]
  };
  option (payday.entity) = {
    domain: 7
    list: {
      order: [{field: {name: "date_created"}}, {field: {name: "id"}}]
      by:    [{name: "ref"}]
      size:  20
      max:   100
    }
    watch: {}
  };
}
```

Two options, and they answer different questions.

**`(orm.message)`** is the *storage* contract, and it is not payday's — it comes
from [protobuf-orm](https://github.com/protobuf-orm/protobuf-orm). It says which
RPCs exist and what the table is indexed by.

Each verb is named on its own -- `add`, `get`, `patch`, `apply`, `erase` -- and
is there when it is named and not disabled. None brings another: `patch` is the
`Patch` that takes a field per property, and `apply`, the `Apply` that takes a
patch document, is a second door onto the same columns that an entity asks for
only when something calls it.

One of those RPCs is worth knowing about before a schema has many rows to
write: `add: {many: {}}` in place of `add: {}` adds an `AddMany` beside the `Add`,
which takes up to a thousand `Add` requests (`many: {max: N}` for another
bound) and writes them in one transaction, a statement for every few hundred
rows. Each item is the row an `Add` of it would be, and payday asks of each
what it asks of an `Add` -- the gate, the names and the tenancy the Sink
gives a row, the Secret layer on what it answers with; see
[permissions](permissions.md#what-the-gate-reads-and-what-it-does-not). None
of payday's own entities has one.

**`(payday.entity)`** is payday's, and it says the things that **fail quietly**
when left to be worked out later: what an identifier names, whether a row is
behind the wall, and what `Erase` does to it.

`Tenant` is payday's entity, in your package — which is why the import carries
your package's name. See
[permissions §10](permissions.md#10-whose-names-these-are).

---

## 2. What you have to say, and what you may leave out

### `domain:` — required

```proto
domain: 7
```

One byte written into every identifier of this entity, saying what kind of thing
it names. Generation refuses an entity without one:

```
app.Robot: no (payday.entity) option: every entity has to say what its identifiers name and whether its rows are behind the tenant wall

    option (payday.entity) = {domain: 53, tenanted: {via: "tenant"}};
```

The number in the suggestion is derived from the entity's own name — `53` is
what `app.Robot` hashes to — so it is a number nothing is likely to be using
rather than the next free one. Two schemas that take the hint at once are caught
by the duplicate check below, which is the point: a suggestion that pretended to
allocate would be one people trusted.

Treat the number the way you treat a field number: **chosen once, and never
given to something else.** An identifier outlives the row it named — that is
most of what carrying the domain buys — so reusing a number makes an old
identifier lie about what it used to be.

- `1`–`6` and `248`–`255` are payday's, for the tables every app has and the
  ones it adds later. Yours are `7`–`247`, and an entity of yours outside them
  is refused.
- `0` is refused: it is what an identifier nothing registered reads as.
- Two entities sharing one is refused.
- payday's past, when you declare one, takes two of yours: the numbers you give
  it ([§7](#your-past-paydays-event-and-fact)).
- payday's Archived and Access are `5` and `6`. An entity of yours that held one
  of those before payday took it keeps it, and you give payday's a number of
  yours instead ([§7](#when-yours-hold-5-or-6-paydays-archived-and-access)).

`pd entity add` writes one past the highest number the schema holds, rather than
the lowest that is free, so it does not hand back the number of an entity you
deleted while anything above it survives.

### `formerly:` — when you rename an entity

```proto
option (payday.entity) = {
  domain: 24
  formerly: [{message: "TenantDomain"}]
  ...
};
```

An entity's name is written down where nothing moves it: its table is named
after it, the trail's archive labels each chunk with its word, and a
configuration file names it by that word (`audit.by.<kind>`). Renamed with
nothing said, a migration makes the new table empty while the rows stay in the
old one, and the archive's chunks of the old word are of no kind -- kept or
destroyed by whatever pass is about everything else, and not read with the
kind's rows when they are checked against the trail.

So a rename says what the entity was called: the message's name then, in this
package, and the word it was written as when that was not the name in
kebab-case (`{message: "SshKey", name: "key"}`). `pd gen` writes
`pd.TableRenames`, which your `Migrate` hands `rename.Tables` before anything
else -- the table moves with its rows, its indexes and the foreign keys named
after it -- and registers each old name with `pdid.Formerly`, so that the old
word and the old full name read back as this domain, and in the page's
`ts/gen/domains.ts` with `pdid.formerly`, so that `@acme/x#<old word>` is read
there as well. `pd doctor` says so when nothing moves the table.

- Keep the domain number. It is what identifiers, the trail and the archive
  hold, and it is the one thing a rename must not change.
- Only ever add to the list: a deployment may migrate from any build before.
- A name in it is never given to another entity, now or later: generation
  refuses one that another entity is called, is written as, is stored in, or
  was.
- What a client sent is not reached: the service is the new name's, and the
  old one answers Unimplemented. What the trail kept of a write -- its
  `action`, the message a patch names -- stays as it was written.
- A configuration file that names the kind by a word it had
  (`audit.by.<old word>`) goes on configuring it. One that names it under two
  of its words -- the old and the new, or two old ones -- is refused where the
  process comes up: each key is the whole of the kind's settings, and which
  one held would be chance. Say it once, under the word it has now.

### Erasure — required, one way or the other

Every entity has to say what `Erase` does to a row:

| carries `erased:` field | says `erase: {hard: {}}` | |
| --- | --- | --- |
| yes | no | **soft** — the row is stamped and stays |
| no | yes | **hard** — the row goes |
| no | no | **refused** |
| yes | yes | **refused** — the ORM runs soft and the schema says destroy |

It is a refusal rather than a default because payday cannot add a field to your
schema: the only way to say "soft" is to carry one, so silence cannot mean it.
And a guess would not be one risk but two unlike ones. Assume soft where hard
was meant and rows somebody wanted gone are still sitting there, which is
noticed by looking at them; assume hard where soft was meant and they are gone,
which is noticed by somebody asking for one back. So an entity that says neither
is refused, with both ways out written into the refusal:

```
app.Robot: erase: nothing says what `Erase` does to a row, and with no field marked `erased:` it destroys one

    google.protobuf.Timestamp date_erased = 14 [(orm.field) = {erased: {}}];

or, if losing the row is what this entity is for:

    option (payday.entity) = {... erase: {hard: {}}};
```

The number it offers is 14, which is where payday's own entities put it; an
entity that has already spent 14 is offered the first free number from 16 up,
never 15, because 13 to 15 are payday's on every entity it ships.

`erase:` is an entity option and goes beside `domain:`, not in `(orm.message)`
with `rpc:` and `indexes:`:

```proto
  option (payday.entity) = {
    domain: 8
    erase: {hard: {}}
  };
```

Putting it in the other block is refused by protobuf itself rather than by
payday. What comes back — from `buf`, under the file and line of the option you
wrote — names the block it looked in and the field it did not find there, and
nothing at all about the block where that field does live:

```
message app.Robot: option (orm.message): field erase not found
```

It reads like "there is no such option". It means "not on this one".

Soft is what you want almost always. The row is stamped and stays, so it cannot
be read or changed, its alias comes free for a new row (the unique index becomes
partial, `WHERE date_erased IS NULL`), and there is still a row for the trail to
record.

Hard is a real answer for a table of things that arrive faster than anyone reads
them. What it costs is that there is nothing left to read after the write —
which the trail pays for too, and what it pays is
[in the permissions guide](permissions.md#9-erasure).

**A file the row refers to** (a `payday.Asset` field) follows the row. Erased
softly, the row still refers to it, so it stays: the stamp is an erasure that
can be undone, and a row brought back finds its file. Erased hard, nothing
refers to it any more, and it stays all the same: payday removes no file
nothing refers to, and `pd.AssetErase` is how an app erases one now. See
[files](files.md#9-when-a-file-goes).

> **Do not answer this by going to the database instead.** A `DELETE` run
> outside the app skips the trail, the version and the `Watch`: nothing is
> published, so no stream ever says the row went, and every client holding it
> holds it forever. A declared hard erase is safer than the database.

### Tenancy — leave it out

Saying nothing means `tenanted: {via: "tenant"}`: behind the wall, by the edge
of that name. Write something only for the two cases that are not that —
`tenant: {}` for the entity that **is** the tenant, `global: {}` for rows that
are not behind it.

Silence means the walled answer because the two ways of being wrong are not
alike: a wall assumed where there is none empties a screen and somebody says so,
and a wall missing where there should be one breaks nothing and is first noticed
by a caller reading another tenant's rows. The whole of that argument is
[tenancy.md §2](../tenancy.md#2-the-default-is-the-loud-one); what an entity
that declares nothing gets for it is
[permissions §1](permissions.md#1-what-you-get-by-saying-nothing).

#### `global: {writes: {}}` — when any caller may write it

A `global` entity's rows are in no tenant, so every caller reads them, and the
wall has nothing to narrow a write by. So its generated writes -- `Add`,
`AddMany`, `Patch`, `Apply` and `Erase` -- are refused to every caller with
`PermissionDenied`, until the schema opens them:

```proto
option (payday.entity) = {
  domain: 13
  global: {writes: {}}
};
```

That opens every write the entity's `rpc` has, to a caller of any tenant. A verb
no caller should make is [closed](#closed--when-a-write-is-your-operations-and-no-callers)
beside it, or left out of `rpc` where your own code does not use it either. Which callers is then your policy's to
say. A policy only refuses: one that allows a method the schema has not opened
opens nothing. `pd gen` refuses `writes` on an entity with no generated write.

Left closed, it is still written by your own code: see
[who writes a global entity](permissions.md#who-writes-a-global-entity).

#### `closed:` — when a write is your operation's and no caller's

A revision a release makes, a ledger line, a placement: the row is written by an
operation of yours, through its generated `Add`, and no caller is to send one.
On an entity of any tenancy, name the verbs:

```proto
option (payday.entity) = {
  domain: 12
  closed: {
    add: {why: "a release makes one"}
    erase: {}
  }
};
```

Each is refused with `Unimplemented` to every caller, the refusal ending with
`why` where you wrote one, and has no command. `add` is `AddMany` too. Leaving the
verb out of `rpc` instead would take the generated method from your operation as
well. Where the refusal is made, and what still writes the row, is
[a verb only your own operations call](server.md#a-verb-only-your-own-operations-call).

A `global: {}` entity's writes are closed already, by the gate. Named here as well,
they are refused in your words, and on a stack with no gate where you put the
layer on it.

#### `stamp:` — when the path is long and the table is hot

A `via` of more than one step is a subquery in the wall, on **every read**:

```go
joint.HasRobotWith(robot.TenantIDIn(vs...))   // via "robot.tenant"
robot.TenantIDIn(vs...)                       // a direct edge
```

`stamp:` names a `bytes` column on the row, and payday writes what the path
reaches into it. The wall then reads the column, so an entity two hops from its
tenant gets the predicate a direct edge gets — and `list: {by: [{name: ...}]}`
becomes possible, which a path of two has nothing to name.

```proto
bytes tenant_id = 9 [(orm.field) = {type: TYPE_UUID}];

option (orm.message) = {
  rpc: {add: {}, get: {}, patch: {}, erase: {}}
  indexes: [{name: "wall", refs: [{name: "tenant_id"}, {name: "date_created"}]}]
};
option (payday.entity) = {
  domain: 11
  tenanted: {via: "robot.tenant", stamp: "tenant_id"}
};
```

**The index is not optional and generation refuses without one.** What a stamp
replaces is `HasRobotWith(robot.TenantIDIn(...))` — a semi-join over two indexed
columns — and `tenant_id IN (...)` on an unindexed column is not faster than
that, it is a scan of the table the wall is read from most. The stamp has to be
the index's **first** column: a composite index answers a predicate on its first
column and not on its third.

**A stamp over a one-hop `via` is refused too.** One hop is already a column —
the wall reads the foreign key rather than walking it — so the stamp would be a
second copy of the same identifier with nothing to keep it in step with.

**It is not a field of the request.** A caller that could write it could put a
row behind a wall its edge does not agree with, and the row would then be
readable by a tenant that does not hold it. Whatever a caller puts there is
overwritten, on every path in — the stamp is on the Sink, which is what both
stacks are built on, so the server a deployment does its own work through cannot
write one either.

**It is not a cache.** Generation refuses a stamped `via` whose steps are not
all immutable and not nullable, so the value is decided when the row is written
and nothing can move it. That is why nothing refreshes it: there is no way for
the question to arise.

#### `agrees:` — when a second edge also reaches a tenant

A row can hold two edges that each arrive at a tenant. payday says nothing about
the second, because it cannot know which disagreements are mistakes: its own
trail holds two tenants on purpose.

`agrees:` is how an app says it wants one path checked against `via`:

```proto
tenanted: {via: "lead.tenant", agrees: ["follow.tenant"]}
```

The comparison happens on the Sink, before the write, and each path is read from
**below** the wall — a row in another tenant has to arrive as a disagreement and
not as "there is no such row".

Which is also why it is worth declaring. The generated gate reads every edge of
an `Add` through the wall, and every edge a `Patch` moves — see
[permissions §3](permissions.md#3-where-it-is-enforced-and-why-in-two-places) —
so an ordinary caller cannot point either path at a row it cannot see. What the
gate does not do is compare the two, and the caller that leaves uncaught is the
one who can see **both** tenants: an operator whose scope covers several holds
one edge in each, so "may I see what this edge names" is answered yes twice and
the row is written with a foot in two walls. A declared disagreement names the
edge and the path it did not agree with:

```
follow: it is in another tenant than lead.tenant
```

Being on the Sink rather than in a layer is what makes that hold where no layer
runs at all: the deployment doing its own work through the server with no wall
and no gate is refused the same row.

Paths here are immutable too, for the same reason, so the comparison happens
once and stays true.

### `search:` — what a row is found by

```proto
search: {fields: ["id", "alias", "name", "labels", "serial"]}
```

Leave it out and no search finds the entity, and nothing is generated for it.
Say it and a person can find a row by a fragment of any field named here: a
string -- the header's `alias`, `name` and `desc`, or one of yours -- a
`map<string, string>` such as `labels`, each entry's value under its key, and
`id`, as its hex digits. A secret, a number, a time, an enum, bytes other than
the key, a message, a list and an edge are refused, each with what finds it
instead. A field named here is matched for **everybody who may read the row**.
[The search guide](search.md#4-what-an-entity-is-found-by) has the whole of it,
and what is generated from it.

---

## 3. The field numbers

payday reads some numbers by name across every entity, so that something holding
a row it has no type for can still read the parts every row has.

| | |
| --- | --- |
| **1** | the key |
| **2** | the tenant |
| **3** | **yours** — a set smaller than a tenant, if this app has one |
| **4** | `alias` — the name a person writes |
| **5** | `name` |
| **6** | `desc` |
| **7** | `labels`, `map<string, string>` |
| **8–12** | yours |
| **13** | `date_updated`, the version |
| **14** | `date_erased` |
| **15** | `date_created` |
| **16+** | yours |

An entity that does not want one of 4–7 or 13–15 **leaves the number empty**
rather than spending it on something else. `pd gen` and `pd doctor` refuse
fields in these slots unless they have the listed name and protobuf shape,
including singular strings, string-to-string labels and singular timestamps.
Declaring `alias`, `name` or `desc` somewhere else is also refused: a reader
that finds one by its name finds it at one number in every entity.

In **payday's own entities** the numbers payday's schema declares are payday's
too, and so is **100–199** of each, whether or not anything is there: it is
where a field payday adds later goes, so that it lands on none your overlay
took. An overlay's own fields are at any other; see
[adding to payday's entities](#7-adding-to-paydays-entities).

A field that holds a moment is `date_` and its event in the past tense --
`date_created`, `date_erased`, a grant's `date_expired` -- so that its name
does not turn wrong once the moment has passed.

A field or an edge may be named as Go names its own things -- `type`,
`range`, `len`, `x` -- and a constructor whose parameter it is calls it
`type_`.
An enum a field holds may be declared inside the entity's message, where Go
names it `<Entity>_<Enum>`.

What `header.Of` reads a row by is the **name**, not the number — which is why a
`name` that is not a string is refused as well. A reflective read of one finds
nothing, a page falls back to the alias or to the identifier, and nothing
anywhere says why.

Nothing is required. An entity nobody names simply has no `alias`, and then it
gets no naming, no folding and no slug — there is no switch to turn off.

**3 is left open for you and payday will never spend it.** Put an edge there and
you get a second axis every read is narrowed by; see
[permissions §7](permissions.md#7-a-second-axis-if-you-need-one).

### A field can be a message

Not everything belongs in its own table. A profile, an address, a set of
preferences — a value that has no key, no lifecycle of its own, and is written
and read with whoever holds it:

```proto
message Holder {
  Profile profile = 9;
}

message Profile {
  string display_name = 1;
  int32  how_many     = 2;
}
```

That works, and it is stored as the canonical protobuf JSON — a `jsonb` column
on PostgreSQL, `json` on MySQL, and on SQLite a text column holding the same
bytes. There is nothing to declare beyond the field.

Three things follow from it, and the first is the one that decides whether you
want this at all.

**It cannot be filtered or indexed.** It is one value to the database. There is
no `HolderByDisplayName`, no filter for it on `List`, and no index that would
make one fast. So a claim that has to be **looked up** does not go in here — it
goes flat beside it, where it can be unique:

```proto
string  idp_subject = 8 [(orm.field) = {unique: true, nullable: true}];
Profile profile     = 9;
```

The rule: searched for, flat; shown, in the message.

**It is replaced whole.** A patch that sets it assigns the whole message, so a
field the new one does not carry is gone rather than kept. There is nothing for
a patch to merge *into*: the column holds a document, not a set of columns. That
is usually what you want from something like a profile — it is what one source
said at one moment — but it is worth being sure.

**Renaming a field of it is a migration nothing performs.** protojson writes
field *names*, so `display_name` → `full_name` compiles, leaves the wire
unchanged, and stops finding the old value. `buf breaking` does say so — the
`FILE` category payday and the `pd new` template both configure includes
`FIELD_SAME_NAME` — but saying so is all anything does. No migration is
generated for a column whose type did not change. Its fields' names are what
the column keeps, so renaming one in a store that has rows is
`rename.Members`, which you hand the old and new JSON names and call in your
`Migrate`. Use `rename.PreviewMembers` with the same list to check how many
rows would change and how often both names occur together
([the server guide](server.md#migrations) shows where to call them).

If you do need to reach inside from SQL, ent's `sqljson` predicates work on the
column — and the path is protojson's spelling, so `Path("displayName")` and
`Path("howMany")` find the row while `Path("how_many")` finds nothing.

**A file is `payday.Asset`**, a message like any other here, which the gate
claims as a write sets it: the request's digest is held to what the tenant of
the row's namespace holds, and the row keeps the size and the URL the server
writes ([files](files.md#4-a-file-on-an-entity)). It is a field of the entity
itself, or inside a message the field holds, a list or a map's values, at any
depth -- each one claimed as a write sets the whole field, and a write inside
such a field refused ([files](files.md#a-file-inside-a-field)) -- and the
entity is behind the wall by a path that cannot change ([section 8](#8-what-generation-refuses)):
the file is kept in the namespace of the row's tenant, so a row has one
tenant, for good. A file stays until it is erased
([files](files.md#9-when-a-file-goes)).

```proto
import "payday/asset.proto";

payday.Asset manual = 34 [(orm.field) = {nullable: true}];
```

**A picture a person edits is `payday.EditableImage`**, from
`payday/image.proto`: the original, the crop chosen of it and the sizes made
of that, in one field written whole
([files](files.md#an-image-with-its-original-and-its-sizes)). It is a message
of payday's, imported as `payday/asset.proto` is, and not one to declare again
in the app.

### A field about a person

A name, an address, a phone number — a value that is somebody's, on a row that
may or may not be about them — is declared personal:

```proto
string email = 8 [(payday.field) = {personal: true}];
```

It is answered with like any other field: a screen shows it, a mail goes to it,
and whoever may read the row reads it. What it changes is the **trail**, which
records that the field was set and never what to, at every content level, in
the patch and in the row (#92). The row is where a person is corrected and
erased, and the trail is the copy nothing rewrites, so their values have one
home.

It is also what the trail's keyed digest leaves out, for the same reason, and
what the row's **seal** covers instead (payday#115): a MAC of the row, kept
beside it in the database alone for as long as the row is, and blanked when the
person is forgotten. So a personal field changed past the servers is found by a
check of the rows, as any other field is. Declaring a field personal does not
take it out of what a check sees; it decides what the trail keeps, what the
access record reads, and that the kind is sealed.

What it is for is a value that identifies or describes somebody — what they are
called, how they are reached, what another system calls them, a picture, what
is written about them. Not what they may do or where they stand: a role, a
suspension, a date they leave are what a trail is kept to say **with** their
values, since who made somebody an administrator is the record.

Declare every field that identifies or describes a person, including one that
only sometimes does: an entity that holds people and teams in one table declares the shared
`name`, and a team renamed is on the trail as `name` having been set. There is
no declaration that depends on the row. payday's own `Holder` declares its
`alias`, `name`, `desc` and `labels`.

It is not `secret`. A secret is never answered with, to anybody; a personal
field is read like any other. Generation refuses the two on one field, and
refuses `personal` on an edge or on the key — those are identifiers, which is
what the trail is made of.

The Secret layer is what keeps a secret from being answered with, and the
gate puts it directly beneath itself: every stack built with `pd.GateBuild()`
has it, and nothing in your list of layers names it. It keeps a secret from
whatever leaves it: the generated verbs' answers and the answer of every
[RPC of your own](#an-rpc-of-your-own), each message a stream sends, wherever
the entity is in it — itself, an edge another row was read with, or a field of
a message of yours, in a list, a map's values or a `oneof`'s case, at any
depth. It does not look into a `google.protobuf.Any`, or `bytes` that hold a
message: what is in one of those is answered as it was made. A request is not
an answer, so what a caller may send is unchanged.

A handler of an RPC of your own is in a layer of yours, beneath the gate and
so beneath the Secret layer: it reads the row as stored, secret and all, as a
layer that verifies a secret has to, and what it answers is cleared on the way
past. The stack with no gate the deployment does its own work through
(`Ungated`) reads it as stored too. The trail is written beneath every layer
and clears a secret itself (see [the trail](permissions.md#8-the-audit-trail)).
A stack with no gate that is to clear a secret all the same stacks
`pd.SecretBuild()`. To hand a secret
over once — a key, at the moment it is made — answer it in a field of the
answer's own, not in the entity's secret field.

It goes on the entity's own column. A message one column holds — a profile, a
contact — is withheld or kept as the column it is in, so its own fields cannot
say anything, and generation refuses a `(payday.field)` there rather than
reading nothing off it: declare the column that holds the message.

#### Saying a field is about no one

`personal: false` says a field was looked at and is about no one in
particular:

```proto
string role = 9 [(payday.field) = {personal: false}];
```

The trail keeps it as it keeps any field nobody declared. What the declaration
changes is that `pd doctor` stops asking, and it asks about a field in two
places:

- **Free text on an entity that holds people.** An entity with a personal field
  holds people, so each of its strings, bytes and documents — and lists and maps
  of them — says which it is. The one nobody declared is the one that copies a
  person onto the trail.
- **A name about somebody, on any entity:** `email`, `phone`, `address`,
  `birthday`, `first_name` and the like, as whole words of the name. An entity
  that holds people and declares nothing at all is not reached by the first, and
  this is what reaches it.

It is advice and not a refusal. Generation does what it always did, and which a
field is stays the schema's to say.

payday's own `Tenant` says it of its `alias`, `name`, `desc` and `labels`: a
tenant is an organisation, and what it is called and said to be is its own.
An overlay may not declare a field of payday's, so a tenant whose overlay adds
a personal field -- why one was closed, in somebody's words -- would otherwise
be asked about four fields its app cannot answer for. It also means an app
writes nobody into them: one that would name a tenant after a person -- the
one somebody is given when they sign up -- leaves the name empty and says it
where it is read.

### A column that names an event

In an app that keeps a past, a row an operation writes often names the
operation's event -- a time row, a stock movement. Say so on the column:

```proto
bytes event_id = 11 [
  (orm.field) = {type: TYPE_UUID},
  (payday.field) = {event: true}
];
```

What it changes is the past's **expiry**: an event goes once no row that stays
names it, and the columns that can are the ones that say so -- the past's own,
which payday's Event and Fact mark, and yours. A column that does not say it is
not asked, whatever it is called, and the event it names goes with its window
while the row goes on naming it -- so `pd doctor` asks about one named for an
event, `event_id` or `…_event_id`, that says nothing. `pd gen` lists every one
in the store the `past` package expires through; see
[Letting it go](past.md#12-letting-it-go).

It goes on a `bytes` column of `TYPE_UUID` of an entity, one identifier to a
row, in an app that declares a past -- generation refuses it on any other type,
on a list, an edge or the key, and in an app with no past -- and of payday's
Event only its `cause_id` says it, which the expiry follows up a chain of
operations. It makes the column no edge: nothing checks that the event is
there, and nothing is deleted with it. Give the column an index that begins with
it, or every expiry reads the whole table for each event it asks about.

---

## 4. `alias` — the name a person writes

```proto
string alias = 4;
```

Declaring it turns on rather a lot. Every write of it is folded and checked on
the way in, so `"  Arm-01 "` and `"arm-01"` are one row and `"Not A Name"` is
refused with the field it was in. An `Apply`'s document is held to the same
alias rather than rewritten: one that writes `"  Arm-01 "` is refused, saying
it is kept as `"arm-01"`, and is sent in that form -- so what is stored is the
same whichever of the two wrote it. The row becomes reachable by
**slug** — `@acme/arm-01` — wherever a reference is taken, and the generated
`RobotRefBySlug` is what carries it.

A slug may say what kind of thing it names, and the domain is checked rather
than believed:

```
@acme/arm-01          the domain comes from context
@acme/arm-01#robot    the same, said out loud
@acme/arm-01#joint    refused: InvalidArgument
```

Uniqueness is yours to declare, and it decides the shape of the reference. A
unique index on `(alias, tenant)` makes the slug tenant-scoped, which is the
ordinary case. `unique: true` on the field itself makes it global, which is what
`Tenant` does — and then the reference is a bare string with no tenant beside
it.

Any other unique index is a way to name a row too, `<E>RefBy<Index>`, unless
it says `hidden: true`: then the database keeps it unique and nothing names a
row by it. Give each a name, and do not start two with the same field -- see
[what the reference makes of an index](../schema.md#6-slugs).

---

## 5. `list:` — the page

```proto
list: {
  order: [{field: {name: "date_created"}}, {field: {name: "id"}}]
  by:    [{name: "ref"}, {name: "listed"}]
  size:  20
  max:   100
}
```

Saying nothing is no `List` RPC at all.

**`order` has to end in the key.** A cursor cannot tell apart two rows equal in
every column of the order, so the page after the first of them repeats the
second or skips it — and rows written by one request are stamped a moment apart
at best. Generation refuses an order that does not:

```
app.Robot: list: order ends in "date_created" and has to end in the key, "id".
a cursor cannot tell apart two rows equal in every column of the order, so the page after the first of them repeats the second or skips it -- and rows written by one request are stamped a moment apart at best
```

**`max` is required.** A page with no cap is an answer with no cap, and the
request that finds that out is the one that reads the whole table. `size` is
what a request that asks for nothing gets, 50 when you do not say, and it may
not exceed `max`. So `list: {max: 10}` alone is refused, by the size nobody
wrote: say a `size` too whenever `max` is under 50.

```
app.Robot: list: `max` is 10 and `size` is 50, so what a request gets by asking for nothing is more than it may have
```

**`filters` is how many filters one request may carry**, 32 when you do not
say. A request with more is refused, not cut short.

**`by` is what a caller may filter on.** `"ref"` means naming a row outright;
anything else is a field, compared for equality. A field that equality is not a
sensible question about is refused rather than generated.

**A `map<string, string>` is filtered by pairs.** Labels, annotations, anything
Kubernetes-shaped: the filter carries a map, and every pair in it has to be
present and equal — `{team: core, tier: gold}` is rows carrying both.

```proto
by: [{name: "ref"}, {name: "tenant"}, {name: "labels"}]
```

Three things it is worth knowing the answer to before asking:

- **A missing key is not an empty value.** `{team: ""}` is rows that say the
  team is empty, and not rows that have never heard of `team`. Reading a map by
  index gives the same answer for both, which is a filter that widens instead of
  narrowing; the generated predicate asks whether the key is there.
- **An empty map constrains nothing**, the way an absent scalar does. A filter
  that names nothing else is then a filter that names nothing, which was already
  refused.
- **A key is the caller's string**, written into the statement quoted for the
  database, so a quote or a backslash in it is part of the key. A few spellings
  are still read as JSON path syntax rather than as a key: an index such as
  `[0]` on every engine, a name in double quotes (`"team"` is `team`) on SQLite
  and MySQL, and `*` on MySQL.

No selector grammar — `k in (...)`, `!k`. That is a language, and a language in
a generator is where an `Rpc` somebody wrote is the better answer.

**`range` is what a caller may bound.** A time or an integer, field by field,
beside `by`:

```proto
list: {
  by:    [{name: "ref"}, {name: "tenant"}]
  range: [{name: "date_created"}, {name: "date_due"}]
}
```

Each gives the filter two fields, `<field>_from` and `<field>_until`, asked as
the half-open interval `[from, until)`: `from` is in it and `until` is not, so
intervals laid end to end neither overlap nor leave a gap. Either alone bounds
one side; neither constrains nothing. It combines as the rest of a filter
does — `{actor: A, date_created_from: …, date_created_until: …}` is "A, in this
interval", and two filters are either one.

- **A bound is a bound when it is said.** The fields have presence, so an
  integer's `0` and the Unix epoch are bounds like any other value and never
  "not said".
- **`from` not before `until` is refused**, `InvalidArgument`, equal included:
  `[from, until)` then holds no value, so the request can match no row, and an
  empty page would read as "there are none".
- **A row whose field is NULL is in no interval**, of either side or both.
- **A time is compared with what the column keeps.** Precision is not a
  contract: a bound finer than the database stores is compared with the value
  it stored, so keep bounds coarser than a microsecond.
- **A Watch refuses a filter that bounds a range**, alone or beside its `ref`:
  a watch is about the rows it names, and an interval names none.

Generation refuses what it cannot bound, each with a sentence that says why: a
string or bytes (its order is the database's collation, so the same interval
would answer differently between deployments), a bool or an enum (asking for
one of its values is equality, which is `by`), a message, a map, a repeated
field, an edge, a field that does not exist, the same field twice, and a field
whose `_from` or `_until` would be the name of another field of the filter.
Of a payday entity's `list` an overlay says only the page, and only of
[`Holder` and `Tenant`](#the-page-of-paydays-holder-and-tenant); its ranges are
payday's to declare.

**The numbers are kept.** A filter field is numbered by what it is about and
not by where it is written. A `by` of the entity's field or edge numbered `n`
is `n`, and `ref`, which names the row, is the key's number, 1. A range's two
are `1000 + 2n`, `<field>_from`, and `1001 + 2n`, `<field>_until`; so a filter
field numbered 1000 or above bounds a range, and one below does not. Adding,
removing or reordering a `by` entry or a `range` entry moves no other filter
field's number, and a client generated before the change asks what it asked.
What it asked by an entry that is gone, the server does not know: a filter that
says only that is refused, and one that says more is read without it. So
regenerate the clients before you take an entry out.

What has no number of its own is refused: the key in `by`, whose number is
`ref`'s, and which `ref` asks for; a `by` field numbered 1000 or above; the
same entry twice; and a range's field whose two numbers would fall where
protobuf allows none (19000–19999, or past the largest) — bound a field
numbered below 9000.

**No index is required**, and `pd doctor` says when a range's field is in no
index of the entity. Behind the wall the database has already narrowed to one
tenant's rows when the bound is asked, and which index would serve it depends
on that shape — so the generator does not judge it, and you do: an index that
holds the field after what the wall narrows by, or nothing, for a table that
stays small.

**Declare an index that covers the order.** Generation *warns* rather than
refuses — it is not wrong, only slow — but the read it names would scan the one
table that never stops growing and sort what it found. Covered means some index
**begins** with the order: one on `(a, b, c)` serves an order of `(a)` and
`(a, b)`, and neither `(b)` nor `(b, a)`.

**Behind the wall, the index begins with the tenant.** Every read of a tenanted
entity is narrowed to the tenants its caller may see, so the index a page walks
is `(tenant, <the order>)` -- the edge `tenant`, or the column a `stamp:` or a
single `field:` names. One that begins with the order instead serves the tenant
that owns most of the rows and makes every other one read past them: a
workspace of two hundred rows in a deployment of a million read its newest page
in 82 ms that way and in 0.09 ms with the tenant first (lesomnus/rove#122). The
warning asks for it so. A trail-shaped entity narrowed by the OR of several
columns is not asked about, since no one index serves that read.

An index's columns are in the order its refs are, an edge's among the fields':
`refs: [tenant, date_created, id]` is `(tenant_id, date_created, id)`.
protoc-gen-orm-ent once wrote every edge after every field, which turned
`(tenant, date_created)` into `(date_created, tenant_id)`; an index generated
before it kept its order comes out different, and the migration moves it.

`with:` names edges to load alongside, so a page can render without a second
round trip per row.

**A list takes a `select`**, the entity's own, as `Get` does (field 6 of every
list request): which fields of each row, and which edges filled and how deep.
Each row is read as a `Get` of it with that select would read it -- each edge
through what the caller may see of the entity it reaches, a `secret:` field
not answered with -- and a select replaces `with:` for that request. A list
reads its rows in one query and each edge the select names in one more, at any
depth, however many rows the page holds; the columns the order walks are read
whether or not the select names them, since the cursor is made of them. A list
with no select answers as it does without one.

**A select goes eight levels deep at most**, on a `Get` and a `List` alike: the
entity's own fields are the first level, and each edge it fills is one more.
A deeper one is refused before anything is read, `InvalidArgument`:

```
select: 9 levels deep, and a select goes 8 at most
```

It is a bound a request is held to, a constant of payday's
(`internal/pdgen.SelectDepth`), and no setting changes it. A `Watch` takes no
select, and no write answers through one.

**A list reads the other way round, and in the orders it names.** Every List
request has `reverse`, which turns every column of the order round at once --
oldest first where it is newest first -- and needs declaring nowhere: an index
walks from either end, so the one the order walks serves both ways. `orders`
declares other orders a request may name, each by a name and each ending in the
key, as `order` does:

```proto
list: {
  order:  [{field: {name: "date_created"}, desc: true}, {field: {name: "id"}, desc: true}]
  orders: [
    {name: "occurred", order: [{field: {name: "date_occurred"}}, {field: {name: "id"}}]},
    {name: "alias_desc", order: [{field: {name: "alias"}, desc: true}, {field: {name: "id"}}]}
  ]
  max: 100
}
```

The request then has `order`, an enum of them -- `STOCK_MOVEMENT_LIST_ORDER_OCCURRED`,
and `…_UNSPECIFIED` for `order` itself -- and any of them can be read `reverse`.
Each value's number is made of the order's name, so it looks like nothing you
would write -- `occurred` is `1904830394` -- and it is that name's in every schema: adding,
removing or reordering an order moves no other's. **Renaming one makes another
order**: a client generated before the rename asks for a number the server does
not know and is refused, `InvalidArgument`, as it is for one you took out.
Generation refuses two names that make one number.
A request names an order and never makes one up: an order is a walk of an
index, and which indexes there are is the schema's to know. **Declare the index
each one walks**: some index has to begin with its columns, in its directions or
in all of them the other way, or reading a page scans the table and sorts it. An
order of mixed directions, `alias` backwards and `id` forwards, wants an index
of those directions; an ordinary `(alias, id)` serves `(alias, id)` both ways
round and not that. The warning above asks about each named order as it does
about `order`.

**An order is over columns a cursor can carry.** A cursor is the last row's
value of every column of the order, handed to the caller and back, and the
next page is the rows past it. So generation refuses, in `order` and in every
named order:

- **a column that may be null** -- a null compares as neither greater nor less,
  so a row whose column is empty is skipped by the page after it, or never
  reached, and the databases do not agree on where nulls sort either. A default
  does not help: a nullable column with one is still one a write may clear.
  Order by a column that is `default`ed rather than `nullable`, or keep a
  nullable one out of the order and read the rows it would sort some other way;
- **a `secret:` field** -- it is never answered with, and a cursor is an
  answer: the last row's value would go out in every page's `next`;
- **a list, a map, a JSON column or bytes**, which have no order a cursor can
  name.

What is left -- a number, a string, a bool, an enum, a time, an identifier -- a
cursor reads back as the type the column is, so it names the row exactly; read
as a JSON number, an int64 past 2^53 came back as a neighbour and the next page
answered the same row again. A `personal:` field may be an order: the cursor
carries a value the page it came with already answered with, to the same caller.

A cursor is of the order it was read in and the way: carried on in another, or
the other way round, it is refused, since it names a place in a sequence it is
not in.

---

## 6. `watch:` — the page, kept current

```proto
watch: {}
```

A watch is the rows its filters name, read again for every write that touches
one of them, for as long as a stream is open, and it begins with what the list
it declared answers for those filters. So it needs three things, and each is a
refusal rather than a surprise later:

| | why |
| --- | --- |
| a `list:` | there is nothing to order by, filter on, or cap |
| `"ref"` among `by:` | otherwise a watch has no way to name the rows it is about |
| a version field | see below |

The version is the one worth reading twice:

```
app.Robot: watch: needs a version field, and this entity has none.

    google.protobuf.Timestamp date_updated = 13 [(orm.field) = {version: {}}];

A watch sends state, so a client replaces what it holds -- and two answers about one row can arrive out of order. Without something to compare, a stale one overwrites a fresh one and nothing anywhere fails
```

A version field is stamped on every write and refused to a patch document. That
is what makes it a version rather than a field somebody can set. It is stamped at
the microsecond, as every time the store writes is, on SQLite as on PostgreSQL,
so the version an `Add` answers is the one a read gives; a second write of one
row within one microsecond is stamped a microsecond past the first. A time is compared as it is
sent, so look a row up by its key or by the time the store answered, not by a
time you handed in with digits below the microsecond. Only a time can be a
version: `pd gen` refuses one on any other type (`currently, only the time
type supports versioning`), so a counter is not one. And a time orders two
states of a row only so far -- see
[what a version orders](#what-a-version-orders-and-what-it-does-not).

**A caller has to say which rows, and names them to say so.** A watch is a set
of rows, resolved from the filters when the stream opens and compared identifier
against identifier from then on — so **every** filter has to carry a `ref`, and
nothing beside it. Three refusals at the call, all `InvalidArgument`. Filters
that are empty:

```
filters: a watch says which rows it is about; one that says nothing is the whole table, for as long as it is open
```

and a filter that says something other than which row — an equality on a field,
which the same entity's `List` would have taken:

```
filters[0]: a watch says which rows it is about by naming them
```

The first is the one shape with no cap at all. The second is the `"ref"` rule of
the table above, seen from the calling side: a list may be filtered by other
things, and a watch may not be filtered by nothing. What a watch subscribes to
is rows rather than a predicate — an equality on a field names a set that moves,
and a row that came to match it after the stream opened would be one nothing had
ever told the stream about. Resolving the references at the open is also what
makes a name that names nothing an answer rather than a stream quietly watching
none, and what keeps a row renamed mid-stream the row that was asked for. What the
stream begins with is read by those same identifiers, so it is of the rows the
stream then follows, also where a name moved while the stream was being opened.

And a filter that names its row and says something beside it — an edge, a map,
a range bound, whatever else the entity's filter has:

```
filters[0]: a watch takes a ref and nothing beside it, and this filter also sets tenant, which only a List applies
```

The `List` reads every field a filter sets as one more condition: `{ref: X,
tenant: T}` is X *if* it is in T. A watch that went on the `ref` and dropped the
rest would be the same filter meaning something else, so it is refused rather
than half-read (payday#494). It is not a permission: the watch reads X through
the `Get` either way. "Sets" is presence, not value — a bound of `0`, a `""` or
a `false` given on purpose is set, and a map or a list is set when it holds
something — and the field named is the lowest-numbered one set.

**A watch says a row is gone by naming it with no value.** The item carries the
identifier, an absent value, and the RPC that did it. There are no tombstones,
and there is deliberately no way to tell "erased" apart from "no longer yours":
a stream that distinguished them would be telling a caller about rows that
stopped being theirs, which is the thing the wall is for. It is only ever said
about a row this stream has already carried — one that never matched is not
news — and only when a write touches the row. A row that leaves a caller's
sight because what they may see changed, with no write to it, is not said: the
caller goes on holding it for as long as the stream is open.

**An open stream can have missed a change** where the deployment has no outbox: a
server that stops before it announces a write, or a write nothing announces,
leaves the others' streams open and behind. One that cannot keep up is ended
rather than let skip. What each deployment's streams are promised is in [watch
routing](../watch-routing.md#what-an-open-stream-is-promised).

### What a version orders, and what it does not

**A row's version never goes back.** A write stamps the later of its clock and
a microsecond past the version the row holds, and reads that version under the
write's own lock -- `FOR NO KEY UPDATE` on PostgreSQL; on SQLite a transaction
that has read cannot write over a commit it did not see. So of two states of a
row, the later one has the later version, whatever the writers' clocks say and in
whichever order they read them:

- **Writes that check nothing, racing.** A `Patch` with `date_updated_force`,
  an `Apply` whose document tests nothing, a soft `Erase`: the one executed
  last stamps past the one before it, even when it read its clock first.
- **Clocks that disagree.** A replica whose clock is behind stamps a
  microsecond past the version the row holds, checked or not, until its clock
  passes it.
- **Two writes in one microsecond** leave two versions, a microsecond apart.

So a version the row held is never the one it holds again, and a write naming
one it held before is refused (`FailedPrecondition`), however many states ago
it was read. A version is a time and also a token: it is never earlier than the
clock of the write that stamped it, and later than it by as much as that clock
is behind the last writer's.

What a version does not order is two states of a row written **beneath the
servers** -- an `UPDATE` of a migration, a row put back by hand -- since those
stamp what they say. A version is stamped at the microsecond, so a writer
beneath the servers that wants its state ordered after the row's stamps a time
past it.

Two things order by it: the search index, whose document of a row is the one
of the latest version it was given ([search](search.md#versions-1)), and a
client that keeps the newer of two answers about a row by comparing versions.

**Write with the check** wherever two writers can meet a row -- a `Patch` with
`date_updated`, an `Apply` whose document tests `date_updated`. Of two checked
writes of one state, one is applied and the other is `FailedPrecondition`;
`date_updated_force` gives that up, and the later write's state is kept.

It costs a write of a versioned row one read of the version, made inside the
write's transaction, and makes a soft `Erase` of a versioned entity one
transaction; an `Erase` stamps its mark with the same time as the version.

`FOR NO KEY UPDATE` is the lock the write's `UPDATE` takes anyway, taken one
statement earlier. Two writers of a row still go one at a time. A transaction
that has added a row referring to this one -- a robot to its tenant, a booking
to what it books -- holds `FOR KEY SHARE` on it until it ends, for the foreign
key, and that does not hold the write up. Two such transactions that each then
write the row both commit, one after the other. A write that changes a column
a foreign key could name, one under a unique index that is not partial (a
tenant's `alias`), is given `FOR UPDATE` by PostgreSQL for its `UPDATE`, read
or no read, and waits for those transactions as any `UPDATE` of it does. So
does a write whose recorders or admission ask for the row as it was
(`SnapshotOptions.Previous`, as an `Erase` of an entity holding personal data
does): that row is read `FOR UPDATE`.

The test app holds it with a clock handed in (`bare.WithClock`):
`TestAVersionNeverGoesBackByAWriteThatChecksNothing`,
`TestACheckedWriteFromAClockBehindStepsPastTheVersion`,
`TestAVersionNeverComesBackToOneAReaderHolds` and
`TestIndexFollowsAWriteFromAClockBehind`; two checked writes of one state,
`TestAPatchWhoseVersionMovedIsRefused`; two transactions each adding a robot
to a tenant and then writing the tenant, on PostgreSQL,
`TestTwoTransactionsAddingToATenantBothWriteIt`. The race itself is held by
the generator's own tests, on PostgreSQL.

---

## 7. Adding to payday's entities

payday's entities are copied into your schema on every generation, so editing
them lasts until the next `pd gen`. What lasts is an **overlay**:

```proto
// proto/ext/payday/holder.ext.proto
message Holder {
  string idp_subject = 8 [(orm.field) = {nullable: true}];
  bytes  badge       = 16;

  // Unique within a tenant, which `unique: true` on the field cannot say: one
  // person in two tenants is two holders with the same subject.
  option (orm.message) = {
    indexes: [
      {name: "idp", refs: [{name: "idp_subject", number: 8}, {name: "tenant", number: 2}], unique: true}
    ]
  };
}
```

`pd gen` merges it before anything else runs. What the overlay imports is
unioned into the file it is merged into, so a field here may be a message the
app declared elsewhere — see [a field can be a message](#a-field-can-be-a-message)
for what that costs.

You may add at any number payday neither uses nor keeps: `8`–`12` and from `16`,
all but `100`–`199`, which are where the fields payday adds later go. A field
at one of those is refused, and so is one that changes a field of payday's:

```
an overlay may add to one of payday's entities and may not change it.
payday keeps 1, 2, 4..7 and 13..15; 3 is the app's set edge, and an app's own go in 8..12 and from 16.
Of its optional records, payday keeps every number they declare, and an app's own go at any other.
Of all of them it keeps 100..199 as well, for the fields it adds later.
Of its options, an overlay may add an index to (orm.message), and of Holder and Tenant switch a verb
off that payday does not call, `rpc: {<verb>: {disabled: true}}`, or an Apply on, `rpc: {apply: {}}`,
and say their page, `(payday.entity) = {list: {size: <n>, max: <n>}}`, and what they are found by,
`search: {fields: [...]}`; nothing else.

  app.Holder: 4 is payday's "alias" (string) and was redeclared as "handle" (string)
```

The check is there because the merge takes the overlay's word and says nothing
about it. `int64 alias = 4` is a perfectly good message, so the app still
**compiles** and what breaks does so at run time; the whole of that argument is
[the generation contract §2](../schema.md#2-overlays-adding-never-overriding).

A field of payday's is all of what is said of it, not only its name and its
type: whether it is a list, its JSON name, and every option beside it. The
merge takes the overlay's field whole, so an option payday's says and the
overlay's does not is gone. `string alias = 4;` on Holder drops
`(payday.field) = {personal: true}`, and what a person is called goes onto the
trail as a value; `string desc = 6;` on an Event drops
`(orm.field) = {disabled: true}`, and makes a column of the sentence an event
is said in. Each is refused, by the option it says otherwise:

```
  app.Holder: 4 is payday's "alias" (string) and was redeclared with other options at (payday.field): payday's says [(payday.field) = {personal:true}], and this []
```

Redeclaring one exactly as payday declares it, option for option, changes
nothing and is not refused -- and is nothing an overlay needs to do.

An overlay may add an **index**, as above. payday's entity declares
`(orm.message)` too, and the two are merged: the overlay's indexes are appended
to payday's. Nothing else in either option is the overlay's -- but for the
verbs, the page and the search of `Holder` and `Tenant`, below. `(payday.entity)`
is payday's declaration, so an overlay that adds anything else to it is refused.
`(payday.entity) = {tenanted: {via: "tenant"}}` on Holder is refused even though
it restates the default, because saying nothing **is** Holder's declaration.
Anything in `(orm.message)` other than an index is refused the same way.

A value the overlay says where payday's says another is refused the same way,
and not merged away: `(payday.entity) = {domain: 99}` on Holder is

```
  app.Holder: (payday.entity) domain is not payday's; an overlay may say the page of payday's Holder and Tenant (`list: {size: <n>, max: <n>}`) and what they are found by (`search: {fields: [...]}`), and may not add anything else to payday's declaration
```

Saying one of payday's values again, as payday says it, changes nothing and
passes.

### Switching a verb of payday's `Holder` and `Tenant`

They are the two of payday's an app serves as its own, its people and its
customers, and an app that never erases a tenant through a server should not
have `TenantService/Erase` in every client and refuse it at every port. So an
overlay of either may switch a verb:

- **Off**, `rpc: {erase: {disabled: true}}`, for one payday's entity has and
  payday's own code does not call. Of both, that is `patch` and `erase`. `add`
  and `get` are payday's: `init` puts up the first tenant and its first holder
  through `Add`, the gate reads the tenant a row is put into through `Get`, and
  signing in reads the holder a credential names. Switching one of those off is
  refused, naming the entity, the verb and what calls it:

  ```
    app.Tenant: (orm.message) rpc.get.disabled: payday calls this Tenant's Get -- the gate reads, through it, the tenant a row is put into or an edge is moved onto, and a page made by `pd new` reads its tenant -- so it is not an overlay's to switch off
  ```

- **On**, `rpc: {apply: {}}`: payday's declare no `Apply`, and an app that
  writes one of them with a patch document asks for it. Every layer payday
  writes for an `Apply` is written for it, as for an app's own entity.

Nothing else is switched on -- not an `AddMany`, which payday's own never have,
and no verb of any other entity of payday's: the trail, the access record, the
past, the outbox and the rest are written by payday as a consequence of
something else, and declare what payday calls of them.

```proto
message Tenant {
  option (orm.message) = {
    rpc: {erase: {disabled: true}}
  };
}
```

The merged entity is what every generator reads, so a verb switched off is gone
from the contract, the server, the clients and the command tree.

### The page of payday's `Holder` and `Tenant`

Each answers a list twenty rows at a time to a request that does not say, and a
hundred at most however many it asks for. How many of its people or its
customers a page holds is the app's to know, as it is of its own entities, so an
overlay of either may say the page in `(payday.entity)`, `size` and `max`, each
or both:

```proto
message Holder {
  option (payday.entity) = {
    list: {size: 50, max: 500}
  };
}
```

What it says is the page, in the server, and so at the command line -- `holder
list` with no `-n` answers fifty, and `-n 1000` five hundred -- and in the page
client, which ask it. What it leaves unsaid is payday's: `list: {max: 500}` is a
page of twenty and a cap of five hundred. The page is held to what your own
entities' is, in the same words: a `max` of none is refused, and so is a `size`
above the `max`, which `list: {max: 10}` is, since payday's size is twenty. A
request asking for more than the `max` gets the `max`, as from any entity.

The rest of the list -- its order, what a filter may be about, how many filters
one request may carry -- is what the wall and payday's own reads are written
against, and stays payday's; so is the page of every other entity of payday's.

What the gate asks of your own entities it asks of what an overlay adds to
these. A field the overlay stamps (`(payday.field) = {stamped: true}`) is refused
to an `Add` request, and an edge the overlay adds is read through the wall at
`Add` and again by a `Patch` that moves it. Holder's gate is the one payday
writes out by hand, and these are written into it, not into a second gate
beside it.

Nor may a field it adds to the trail's two entities, `Audit` and `Access`, be
named or JSON-named `sealed`. That is the member a row of the archive keeps what
it said in once it is sealed (`trail.SealedMember`), and no field of payday's,
so protobuf's own refusal of two fields with one JSON name does not see it: a
row with such a field would read as sealed already, and be sealed by nothing.

### What payday's `Holder` and `Tenant` are found by

payday declares no `search:` on its own entities. An overlay of either says
one, held to what an entity of yours is:

```proto
message Tenant {
  option (payday.entity) = {
    search: {fields: ["alias", "name", "desc", "labels"]}
  };
}
```

A holder's name, description and labels are `personal`, so naming one of them
is the warning of [§8](#8-what-generation-refuses). No other entity of payday's
may declare one: the trail, the outbox and the rest are records of other
writes, and what a person looks for is the row one is about.

One thing an overlay may not say is what the file **is**. A file-level
`features.` option — `features.field_presence = IMPLICIT` copied down from the
entity file — is refused, because the merge would put it on every field of every
message in the contract, including the ones the generator wrote.

### When yours hold 5 or 6: payday's Archived and Access

payday's `Archived` -- the database's account of the trail's archive -- is
domain 5 and its `Access`, the access record, is 6, in every app that says
nothing. They took those numbers after apps on payday had spent them, so an app
whose own entity already holds one is refused:

```
app.Robot declares domain 5, which payday gives its Archived where an app gives it no other. A domain is one entity's, so an old identifier would start lying about what it named. An app whose own entity holds one of payday's numbers keeps it, and gives payday's entity a number of its own instead, on the file that says the package is the app's:

    option (payday.app) = {domains: {archived: 21}};
```

Keep yours: its number is in every identifier you have issued. Give payday's a
number of yours, on the file that says the package is yours -- beside your past,
if you declare one, in the same option:

```proto
// proto/app/app.proto
option (payday.app) = {
  past: {event: 17, fact: 16}
  domains: {archived: 240, access: 241}
};
```

Either may be said alone, and the other stays where payday puts it. `pd gen`
writes the copy at your number on every run, and everything generated from it
follows -- the constant (`pd.ArchivedDomain`), the identifiers the manifest and
the access record mint, how the archive tells the access record's rows from the
trail's. What does not move is the kind's **name**: the access record is filed
in the archive, and configured, as `access` (`audit.by.access`), whatever its
number.

The numbers are held as the past's are: anything in `7`–`247` your schema does
not hold, the two different, neither one your past takes. One of payday's --
`5` itself included, which is what saying nothing is for -- or one number for
both is refused before anything is compiled, and one another entity holds when
the schema is read. Choose them once: a domain is in every identifier of the
rows it names, and an app that numbered Archived and later takes the line out
has rows minted under a number nothing registers any more.

Only these two move. payday's Tenant, Holder, Audit, Outbox, StoreMark, Owed and
RowSeal keep 1, 2, 3, 4, 253, 254 and 255, and an entity of yours at one of those moves
instead. A `domains:` that names one of them -- `owed:`, `row_seal:` -- is
refused as one that keeps its number, and one that names the past's is pointed
at `past:`.

### Your past: payday's Event and Fact

payday ships two entities an app has only by asking: an **Event** for each of
its operations -- what was done, to what, by whom, when and why -- and a
**Fact** for each field of a resource from a moment on (payday#151). Ask on the
file that says the package is yours, with the two domains they take:

```proto
// proto/app/app.proto
option (payday.app) = {past: {event: 17, fact: 16}};
```

`pd gen` writes them into `proto/app/payday/event.proto` and `fact.proto` on
every run, beside payday's other entities and like them, and takes them out on
the first run after the line goes. The numbers are yours because the tables are:
anything in `7`–`247` your schema does not hold, the two different. A number of
payday's, or one number for both, is refused before anything is compiled, and
one another entity declares when the schema is read.

Add to them the way you add to the rest, with an overlay at
`proto/ext/payday/event.ext.proto` or `fact.ext.proto`: a field at any number
the template leaves empty, and an index. Every number the template declares is
payday's -- an Event's 8..12 are its kind, its actor, when, why and what about,
and its 6 is `desc`, the sentence it is said in, which is answered and kept in
no column ([what an event holds](#what-an-event-holds)) -- so what is free is
what it leaves empty but for 100..199: 17 and from 20 on an Event, 11, 18 and
from 22 on a Fact, and on both the header's numbers the template leaves empty, which hold the
header's fields here as everywhere, and 3, the set edge. An app moving its own
events into payday's table keeps what they had, under names of its own:

```proto
// proto/ext/payday/event.ext.proto
message Event {
  // The sentence each was written with, which `Sentences.Legacy` says.
  string said = 17 [(payday.field) = {personal: false}];
  string payload = 20;
}
```

Not in `desc`, which no row holds. A table that kept its sentences in a column
of that name renames it, with `rename.Columns` in its `Migrate` before the
migration. The migration drops no column, so it would leave that one where it
is -- and a string column ent made takes no row without a value, so every event
written after would be refused.

Two things are refused readably rather than left to buf, because buf would name
neither in words that point here:

- **A message of yours called `Event` or `Fact`**, in any of your packages. In
  yours it is a name defined twice; in another it is two Go types of one name in
  the one Go package everything is generated into. An app with events of its
  own takes them out, and adds what they have that payday's do not with an
  overlay.
- **A file of yours called `event.proto` or `fact.proto`.** Generated Go is named
  after the file and not its directory, so it and payday's copy would both be
  `event.pb.go`.

Neither applies to an app that declares no past: a calendar's `Event` is its
own.

#### What an event holds

An event keeps no sentence. Its `value` holds a message you declare for what
its kind of operation holds, marked as one with the kinds it holds -- and the
sentence it is said in is made when it is read, and answered in its `desc`,
which is the message's and in no column: `(orm.field) = {disabled: true}`, so
no Add writes one and no Select asks for one
([Saying what happened](past.md#9-saying-what-happened)):

```proto
message RobotMoved {
  option (payday.event) = {kinds: "robot.move"};

  bytes robot = 1;
  bytes from = 2;
  bytes to = 3;
}

message RobotParked {
  option (payday.event) = {kinds: ["robot.park", "robot.unpark"]};

  bytes robot = 1;
  bytes bay = 2; // where it is parked; an unpark holds none
}
```

A kind is what its rows are written under, and the message's full name when the
option names none. A kind is one message's, and a message holds as many as the
operations whose events hold much the same, each using what of it it needs; an
event of a message of several says which it is. Across the messages of the
kinds you name in one domain -- `robot` of `robot.park` -- a field of one name
has one number and one type. A message may be declared anywhere in your files,
inside another message too, and holds scalars, enums, messages of your own,
lists, maps and protobuf's own types -- but no `(payday.field)`, in it or in
anything it holds, since an event names people by identifier only; no entity,
and no message of a generated contract, since a row would keep a row whole or a
slug; and no `Any`. An entity cannot be one, and an app with no past cannot
have one. Since nothing in one is declared, a field of one named for something
about a person -- `email`, `phone_number` -- is one `pd doctor` asks about by
its name.

A row keeps the message as its canonical JSON and reads it back by name for as
long as the tenant keeps its history, so a kind is never dropped or moved to
another message, a message is never deleted and a field of one never removed
or changed -- and `pd gen` holds the app to that with a lock,
`proto/app/payday/past.lock`, which it only ever adds to. That is [Keeping a
past](past.md).

Rows of the two are written and read by the `past` package, through the
`pd.Past` `pd gen` writes beside them -- an event in its operation's
transaction, a fact as the canonical JSON of each field it holds, a personal
value withheld -- and never by hand through their generated servers, whose
`Audit` layer refuses a write the package did not make:
[Recording an operation](past.md#6-recording-an-operation). They leave by the
tenant's window, and an event stays while a row that stays names it: the
past's own mark their columns, and a row of yours that names the operation that
wrote it marks its column too ([a column that names an
event](#a-column-that-names-an-event)).

### An RPC of your own

The CRUD of an entity is generated and the general writes are closed, so an
operation that means something is an RPC you declare.

**First ask whether it is one.** An operation that is what a generated verb
already means -- `Add` that also writes the rows the row is useless without --
is not a new verb, and declaring one makes *do it properly* a second name
beside *do it*. That is a layer and no schema change at all: see
[completing a generated verb](server.md#completing-a-generated-verb). What
belongs here is an act the generated four do not name -- retiring a widget,
verifying a secret, spending a link. It goes in an overlay too,
in `proto/ext/app/`, named after the **generated contract** it joins. That
contract is named from the file the entity is in rather than from the entity, so
`proto/app/widget.proto` produces `app/widget_svc.g.proto` and is overlaid by
`proto/ext/app/widget_svc.ext.proto` — a file declaring several entities has one
contract and one overlay for all of them:

```proto
// proto/ext/app/widget_svc.ext.proto
edition = "2023";

package app;

import "app/widget.proto";

option go_package = "github.com/acme/app";

service WidgetService {
  rpc Retire(WidgetRetireRequest) returns (Widget);
}

message WidgetRetireRequest {
  WidgetRef ref    = 1;
  string    reason = 2;
}
```

It is an overlay rather than a file of its own because of the second line of
that request: `WidgetRef` does not exist until the contract is generated, and an
RPC that names a row the way every other RPC names one has to be merged into the
place those names live. Redeclaring `service WidgetService` adds to it; the
generated methods stay.

The service keeps the name of the entity — `WidgetService` for `Widget` — and
what you write joins whatever `pd gen` put there.

The same overlay can add a field to a generated request, by declaring the
message again with only what is new in it:

```proto
// proto/ext/app/widget_svc.ext.proto
message WidgetAddRequest {
  string reason = 100;
}
```

The new field goes at a number and under a name the generated message does
not have. An `Add` request numbers its fields as the entity does, so a number
well above the entity's own keeps a field the entity gains later from landing
on yours, which `pd gen` would then refuse. A field the
generator wrote is not said again, not even to put one option on it: the merge
would take your line whole -- its type, its presence and its options -- and
keep nothing the generator said of that field, and nothing would say so. So
`pd gen` refuses it, a field in a `oneof` and a nested message's included, and
of the `List` and `Watch` requests payday writes as much as the generator's
`Add`:

```
widget_svc.ext.proto: message WidgetAddRequest says field 9 again, which the contract's message already has.

    the contract's: int64 hours = 9 [features.field_presence = IMPLICIT];
    the overlay's:  int64 hours = 9 [deprecated = true];
```

A request that is to be different -- another type, a field that means
something else -- is a request of yours under an RPC of yours, as above.

An RPC may be called anything a method may, another entity's name included: a
`WidgetService/Part` in an app with a `Part` is the service's, through every
layer payday generates, and the gate's rule for it is the rule for any RPC of
your own. A layer of yours that has a method of that name says the RPC itself;
see [writing a layer](server.md#3-writing-a-layer). What `pd gen` refuses, by
name, is an RPC called what a type around the service holds as a field: the
service's own Go name (`WidgetServiceServer`), the layer it is in (`Gate`,
`Audit`, `Intercept`, `Secret`, where that layer has something to say of the
entity), and of the ORM's server `Store`, `UnimplementedWidgetServiceServer`,
`Db`, `Rec`, `Scope`, `Mint` and `Now`. `WidgetRef` needs no import:
the overlay is merged **into** the file that declares it, so importing that file
would be importing itself.

A type declared in another contract needs an explicit import in the overlay,
for example `import "app/part_svc.g.proto";` for a `NumberMove` message in the
part contract. The same rule applies to types contributed by that contract's
overlay and to nested messages and enums. Do not edit the generated file.
When compilation cannot resolve a type, `pd gen` looks through the generated
contracts and names the declaring file, the import statement and the source
overlay to edit. It preserves the compiler's original position and error.
If that import would create a cycle among contracts, the diagnostic says so:
move shared payload declarations to a separate `.proto` file imported by both,
or arrange the overlays so their dependencies run in one direction. Unknown
or ambiguous names remain compiler errors without a guessed import.

For fields the server supplies during creation, use `stamped` and put the
application layer behind the generated gate; see
[filling server-owned fields](server.md#fill-server-owned-fields-on-add).

Implementing it is [a layer](server.md#3-writing-a-layer), which is also what
puts it on the trail: an RPC nothing listed is audited for the same reason an
`Add` is.

An act of several writes that hold or fall together is one RPC too. payday
serves no batch -- no call that carries other calls -- because one is
authorized as itself: the policy, a narrowed credential, what the deployment
closed and the limit all look at the method gRPC dispatched, and each would
have to be asked again of every call inside it. An RPC that names the act is
asked as that act, and its layer writes the rows in one transaction, as
[completing a generated verb](server.md#completing-a-generated-verb) does:
`dialect.BeginTx`, the stack rebound onto it with `enttx.Rebind`, and every
write through that.

In an app whose holders are memberships of accounts, an RPC of your own is also
where an account's own call is declared -- one it makes outside every tenant,
before it is anybody's member:

```proto
rpc Accept(InvitationAcceptRequest) returns (Invitation) {
  option (payday.method) = {account: {}};
}
```

`option (payday.app) = {accounts: ...}` names the holder field that says which
account a membership is of; [one sign-in, many tenants](accounts.md) has both.

---

## 8. What generation refuses

Everything here fails quietly if it is left to be noticed later, which is the
only test for whether it belongs on this list.

| | |
| --- | --- |
| no `(payday.entity)` | identifiers that say nothing about what they name |
| `domain: 0`, or `> 255` | zero is what an unregistered identifier reads as |
| an entity of yours in `1`–`6` or `248`–`255` -- but for `5` or `6` where you give payday's another | a number payday gives a table later, held by every identifier of yours |
| two entities, one domain | an old identifier starts lying about what it was |
| a `formerly:` name that is what it is called now, said twice, or that another entity is called, is written as, is stored in, or was | an earlier build's table, chunk or setting read as another kind's |
| erasure unsaid, or said twice | a row destroyed where one was meant to stay |
| `alias`, `name` or `desc` of another type | a generic read that finds nothing and says nothing |
| `alias`, `name` or `desc` at another number | a header number spent on something else, and a header that is another one in each entity |
| `tenanted:` with no tenant in the schema | a wall made of nothing |
| a `via:` that does not reach the tenant | a predicate narrowing to the wrong rows |
| `via:` and `field:` together | an edge says the tenant is still there; a column says only what its identifier was |
| `stamp:` over one hop, or off the front of every index | a wall that scans the table it is read from most |
| `stamp:` through a mutable or nullable step | a column that goes on saying where the row used to belong |
| `personal` beside `secret`, on an edge, or on the key | one thing said twice, or a declaration on what the trail names a row by |
| `(payday.field)` on a field of a message that is not an entity, or one the ORM maps to no column | a declaration nothing reads, kept as if it were |
| a `payday.Asset` field `secret`, or one that holds a `payday.Asset` -- in a message, a list or a map's values -- `secret` | a file promised to no reader that whoever knows its digest downloads |
| a `payday.Asset` field, or one that holds one, `stamped` or not, on an entity behind no wall, one that names its tenant by a column, or one whose path to the tenant has a nullable or mutable step | a file claimed for a tenant the row no longer belongs to, or for none |
| `agrees:` through a mutable step | an agreement true only until somebody repoints it |
| `list:` with no `max` | an answer with no cap |
| `list:` order not ending in the key | a cursor that repeats or skips a row |
| `list:` order over a nullable, `secret:`, list, map, JSON or bytes column | a cursor that skips a row, or carries what is never answered with |
| `list: by:` over the key, a field numbered 1000 or above, or one said twice | a filter field with another's number, which a client generated before would ask by |
| two `list: orders:` whose names make one number | an order asked for and another answered |
| `list: range:` over a string, bytes, a bool, an enum, a message, a map, a repeated field or an edge; a field that is not there or is said twice; one whose `_from` or `_until` is another filter field's name, or whose numbers protobuf does not allow | an interval each deployment answers differently, or a filter field that means two things |
| `closed:` naming no verb, or one the entity's `rpc` does not have | a write believed closed that is not |
| `watch:` with no `list:` | nothing to order, filter or cap |
| `watch:` with no `ref` in `by:` | no way to name the rows it is about |
| `watch:` with no version field | a late answer overwriting a fresh one |
| an overlay changing payday's field | a column that is no longer what its readers expect |
| an overlay's field in 100–199 | an upgrade to a payday that added a field there, refused on the day it is made |
| an overlay adding to payday's options, beyond an index, and the page and the search of `Holder` and `Tenant` | an entity declared differently from the one payday's layers were written for |
| a `search:` that names no field, a field twice, a field the entity does not have or the ORM maps to no column, a `secret` field, an edge, a list, a message, a time, a number, a bool, an enum, bytes other than the key, or a map that is not `map<string, string>`; one on an entity of payday's but `Holder` and `Tenant`, on one in several tenants' walls, or on one with neither a `List` nor a `Get` | a copy of what is never answered with, text made of what is compared, or a row found and never read back -- see [search](search.md#4-what-an-entity-is-found-by) |
| an overlay setting a file-level `features.` option | the whole contract silently changed by one line |
| a service overlay saying again a field of a generated message, by its number or its name | a request whose field is no longer what the generator, its layers and its clients were written for |
| a field of `Audit` or `Access` named or JSON-named `sealed` | a row of the archive that reads as sealed and is sealed by nothing |
| a past numbered in payday's ranges, the same for both, or with a number another entity holds | identifiers that say the wrong kind of row, or nothing |
| a past declared in two files | two answers to the number its copies are written with |
| a message `Event` or `Fact`, or a file `event.proto` or `fact.proto`, of an app that declares a past | a name defined twice, or two files written as one |
| a copy of the past with no declaration, or at another number | a table numbered by nothing the schema says |
| an entity at payday's Archived's or Access's number, with nothing giving payday's another; or one given a number in payday's ranges, one for both, the past's, or one another entity holds | identifiers that say the wrong kind of row, or nothing |
| payday's domains given in two files, or given to one of its entities that keeps its number | two answers to the number its copies are written with, or a number nothing writes |
| a copy of Archived or Access at a number other than the one given, or than payday's where none is | a table numbered by nothing the schema says |
| an event message holding a `(payday.field)`, an entity, a contract's message or an `Any`, anywhere in it | a person, a row or a slug kept for as long as history is, or a message nothing declared |
| an entity that is an event message, two of one kind, a kind said empty or twice, or one in an app that declares no past | a row that says it holds either, or an event with no table |
| a field of one name at two numbers, or of two types, across the event messages of one domain's kinds | one name read as two fields by whatever reads the domain's events |
| an event message, a field, a kind or an enum value that the past's lock holds, gone or changed -- a kind moved to another message among them | every row written before it, no longer read or read as something else |
| `event: true` on anything but a `bytes` column of `TYPE_UUID` -- a list, an edge, the key -- in an app with no past, or on payday's Event beside its cause | an event the expiry keeps by a column it cannot ask, or takes while the schema said a row named it |
| a meter whose key is not one or is another's, with no unit, or said in two files | two answers to what a reading is filed under, or a number nobody can price |
| a meter of no entity, of a `global` one, or of one whose rows name two tenants | somebody's bill made of everybody's rows |
| a meter naming a field by its name or its number alone, the two disagreeing, a value its enum does not have, or a condition on a float, bytes, an identifier, a time's value, a list or an edge's value; a sum of anything but an integer | a bill that counts another column, or nothing, or sums what is not exact -- see [meters](meters.md#1-declare-what-is-measured) |
| entitlements with no domain, one of payday's, or one the past, the notifications, `domains:` or an entity holds; or a name the copy takes -- `Entitlement`, `EntitlementValue`, `EntitlementService`, `entitlement.proto` -- in the app's own schema | an identifier that could be two kinds of row, or two of one name in one Go package -- see [entitlements](entitlements.md#1-opt-in) |
| a search queue with no domain, one of payday's, or one the past, the notifications, `domains:`, the entitlements or an entity holds; a queue in an app where no entity declares a search; or a name the queue takes -- `SearchStale`, `SearchStaleKind`, `SearchStaleService`, `searchstale.proto` -- in the app's own schema | an identifier that could be two kinds of row, a table nothing is ever written to, or two of one name in one Go package -- see [search](search.md#12-the-queue-an-engines-index-is-kept-from) |
| accounts naming a holder field by its name or its number alone, the two disagreeing, or a field that is no account's identifier -- not `bytes` of `TYPE_UUID`, an edge, the key, `personal` or `secret`; accounts said in two files; `(payday.method) = {account: {}}` in an app with no accounts, or a `(payday.method)` that says nothing | a call resolved to a membership by another column, or by none -- see [accounts](accounts.md#1-say-which-holder-field-names-the-account) |
| an entity named after a member of the generated `Store` or `Server` -- `Db`, `Rec`, `Scope`, `Mint`, `Now`, `Store`, `WithDriver` -- or a `store.proto` with an entity in it; refused by protoc-gen-orm-ent, in its words | a `server/bare` that does not compile, or that buf wrote without its store or without those servers |
| an entity named after what ent writes beside it -- `Tx`, `Dialect`, `Predicate`, `Migrate`, `Privacy`, `Runtime`, `Intercept`, `Internal`, `Enttest`, `Ent`, `Entql`, `Querier`, `Hooks`, `Interceptors`, `Ql`, `Sql`, `Main` -- or after what protoc-gen-orm-go's store has -- `Next`, `Client`, `Builder`, `Box` beside `BoxServer`; a field named `filter`, an edge named `added` or `removed`, or a field `name` beside `old_name`; each refused by its generator, in its words, whatever the features | ent code or a store that does not compile, or that stops compiling the day a feature is turned on |
| a list edge -- declare the single side alone, and read the list by the other entity's List filtered by its edge; or a member named `<edge>_inverse` beside an edge to its own kind with no inverse | a server that does not compile, or one name for two things |
| two unique indexes that begin with one field, or one that begins with a unique field; an index named `key` or as another member of the reference; a unique index that is not hidden and has no name; a unique edge | a reference with two members of one number, or one name for two members, or a member with no name |
| an entity not named as protoc-gen-go names its message -- `message spool`, which is `Spool`; `O2m`, which is `O2M` -- or declared inside another message and named by an edge; refused by the graph, in its words | code written by a name Go does not define, in files the app cannot edit |
| two `go_package` | two Go packages is two ent schemas, and the wall is an edge |
| two proto packages with `option (payday.app)` in neither, or in both | no one answer to which package payday's own entities are copied into -- see [more than one proto package](packages.md#2-one-app-two-packages) |
| generated code from a different payday | a wall written by one version, read by another |
| the database not matching the schema | a server up on a table that is not there |

And one **warning**: a `list:` whose order, or one of its named orders, no
index covers -- behind the wall, an index that begins with the tenant. `pd gen`
prints it; it used to be dropped with the rest of what the plugins said of a
generation that succeeded, which is how an app could go on generating dozens of
them without a word.

And another: a meter of an entity no index serves by tenant, since a pass reads
one tenant's rows at a time and each is then a scan of the whole table.

And a third: a `search:` that names a `personal` field. It is allowed -- a
person is most often looked for by what they are called -- and said once,
because with a search engine its index holds the value too.

---

## 9. `pd entity add`

```sh
$ pd entity add --tenanted --watch Robot .
```

It is not for saving typing. It is for the two things that go wrong on the
fourth entity: a domain that collides with one you already used, and tenancy
written out when it should have been left silent.

```
Options:
       --tenanted        its rows belong to a tenant, and the wall narrows every read
       --tenant          refused: payday ships the tenant, and an app does not declare a second
       --global          not behind the wall, and said on purpose
       --watch           also a List and a Watch, with the version field a Watch needs
       --file string     the .proto to write into; one named after the entity by default
```

`--tenanted` writes **no** tenancy line, because that is the declaration: what
gets written out is the answer that leaks when it is wrong. `--watch` writes the
version field, `ref` among the filters and an index over the order -- the tenant
first, for a tenanted one -- so the watch generates and nothing warns.

What comes back is a draft to finish rather than a finished entity: it ends in a
`TODO` for this entity's own fields. What it does not leave for you is anything
generation would refuse — the erased field is written on every path, because
saying what `Erase` does is owed by every entity and not only by one that is
watched.

It skips the two numbers an app's past is declared at, which no file holds
until the next generation writes the copies, and refuses `Event` and `Fact` in
an app that declares one. It skips the numbers an app gives payday's Archived
and Access as well, and does not count them as the highest of the app's own:
an app that put them at 240 has not used everything below it.

`pd entity list` prints what is declared and which domain each holds.

---

## 10. After a change

```sh
$ pd gen .                 # everything the schema says
$ pd gen --check .         # write nothing, and fail if anything is not in step — this is CI
```

Two things do not follow automatically and will refuse to be forgotten:

**A migration.** Generation rewrites the ent schema; it does not touch your
database. A server whose database does not match refuses to start rather than
serving on a table that is not there.

**A regeneration after upgrading payday.** Generated code carries the version it
came from, and a binary linking a different payday is refused — an app that
upgraded and did not regenerate otherwise compiles, links and serves, on a wall
the older payday wrote.

---

## 11. A computed read resource

When a value is projected from existing application state, declare a
`(payday.resource)` instead of an entity. Payday generates its read contracts
and server interfaces; the application supplies the read model. For example,
`proto/app/robot_status.proto` can contain:

```proto
edition = "2023";
package app;
import "payday.proto";
option go_package = "github.com/acme/app";

message RobotStatus {
  bytes id = 1;
  string state = 2;
  option (payday.resource) = {
    name: "robot-status"
    filter: ".app.RobotStatusFilter"
    metadata: ".app.RobotStatusSnapshot"
    watch: true
  };
}
message RobotStatusSnapshot { string revision = 1; }
```

The message must be top-level and have a singular `bytes id = 1`. Its id is
opaque: a projection can retain the source entity's identifier without
allocating another domain or keeping a mapping table. Do not add
`(orm.message)` or `(payday.entity)` to the resource; generation refuses that
combination. There is no Ent schema, migration, SQL wall, trail or generated
write implementation for it.

`filter` names an application message and is required. If it needs an entity's
generated `Ref`, declare it in the message-only overlay
`proto/ext/app/robot_status_svc.ext.proto`:

```proto
edition = "2023";
package app;
import "app/robot_svc.g.proto";
option go_package = "github.com/acme/app";

message RobotStatusFilter { RobotRef robot = 1; }
```

The service is generated by `pd gen`; no RPC declaration belongs in this
overlay. Payday resolves the filter after merging, when `RobotRef` exists.
`metadata` is optional and names another application message. `watch` defaults
to false, and `name` defaults to the message name in kebab-case.

The generated service has `Get` and `List`, plus `Watch` when requested:

- `Get` takes `RobotStatusGetRequest{ref: RobotStatusRef{id}}` and returns one
  `RobotStatus`.
- `List` takes `filters`, `size`, `after` and `reverse`; its response carries
  `items`, `next` and the declared `metadata`.
- `Watch` takes `filters` and `revision`; each response replaces the complete
  previous collection, including with empty `items`. Collection metadata is
  separate, so it survives an empty snapshot. This is different from an
  entity's incremental watch.

The provider defines filter validation, pagination and collection revisions.
A revision is neither an authorization grant nor a promise of replay. Every
read, including every later watch snapshot, must check current access through
the application's authorized source service. Resources do not join the
persisted entity store or acquire automatic database authorization. Clients
consume the generated resource RPCs directly; entity store helpers and
`pd entity` commands continue to describe persisted entities.

Implement the generated `RobotStatusServiceServer` and bind it after the
ordinary application stack, so its source reads use the final authorized
server. Compose and register them together:

```go
combined := app.ComposeServer(finalServer, app.StaticResourceServer{
    RobotStatusServer: statusProvider,
})
app.RegisterServerWithResources(grpcServer, combined)
```

`StaticResourceServer` returns gRPC `Unimplemented` for an omitted provider.
An application may implement `ResourceServer` itself instead. For a schema
containing only read resources, `ComposeServer` takes only that resource
provider. `app.ReadResources` maps protobuf message names to resource names;
it does not register identifier domains.

---

## Where to go next

| | |
| --- | --- |
| [permissions.md](permissions.md) | who may see what comes out of this |
| [server.md](server.md) | the stack that serves it |
| [client.md](client.md) | what a page does with what this generates |
| [testing.md](testing.md) | asserting that a declaration means what you thought |
| [meters.md](meters.md) | what each tenant holds, declared beside the entities and measured for a bill |
| [entitlements.md](entitlements.md) | what each tenant is entitled to, copied from a billing service and read in the write's transaction |
| [accounts.md](accounts.md) | holders that are memberships of accounts, and the methods an account calls as itself |
| [schema.md](../schema.md) | why payday owns these entities, and what it costs |
| [runtime.md](../runtime.md) | what `List` and `Watch` generate, and what is refused |
