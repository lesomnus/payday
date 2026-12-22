# schema

payday's own entities: the tenant a deployment is divided by, the holder a
request is from, and the trail of what was written.

**They are sources an app generates from, not a module it imports.** That is why
they are here rather than under `proto/`, which is the buf module holding the
`payday.entity` option — an app *imports* the option and *copies* these.

The reason is that generation is one set of types in one module. An app's
messages, its ent schema and its servers are generated together; an entity that
arrived as somebody else's compiled package would be a second ent client and a
second store, and the edge from a row to its tenant would not compile. `pd gen`
copies these, merges whatever the app added in `proto/ext/payday/*.ext.proto`,
and rewrites `go_package` to the app's module.

Fields **1, 2, 4..7 and 13..15 are payday's** — 3 is the app's, held for the
set edge — and an app adds its own in 8..12 and from 16, all but **100..199**:
those are kept, in every entity here and below, for the fields payday adds
later, and a new one goes there. An overlay at one of them is refused, as is
one that redeclares a number payday owns: protobuf-merge takes the overlay's
word, so `alias` would quietly become whatever it said.

`storemark.proto` is the exception: an overlay adds nothing to it, at any
number, nor an index. It is the one row a database says of itself, and payday
writes it in SQL of its own (`valid.Migrate`).

Each says its domain once and is copied at it, with one exception:
`archived.proto` and `access.proto` say 5 and 6, which apps on payday had spent
on entities of their own before payday took them. An app whose own entity holds
one gives payday's a number of its own, on the file that says its package is
the app's:

```proto
option (payday.app) = {domains: {archived: 240, access: 241}};
```

and `pd gen` writes it over the one `domain:` line of the copy before the
overlay is merged (payday#163). The rest keep theirs in every app.

## `past/`

Two more, which an app has only when it asks for them: an `Event` for each of
its operations and a `Fact` for each field of a resource from a moment on, the
app's past (payday#151). An app declares it once, on the file that says its
package is the app's:

```proto
option (payday.app) = {past: {event: 17, fact: 16}};
```

and `pd gen` copies these two in beside the rest -- the same copy, the same
overlays in `proto/ext/payday/`, the same refusals -- and takes them out when
the declaration goes.

**Their domains are the app's.** Each file says `domain: 0`, which is no domain
at all, and `pd gen` writes the declared number in its place. A table every app
has keeps the number payday gives it; a table an app opts into is numbered by
the app, because payday would otherwise be taking a number from every app that
had already spent it. Every field number they declare is payday's -- their 8..12
included -- and an overlay adds at the ones they leave empty, all but 100..199.

What a row of the Event holds is a message the app declares for each kind of
operation, `option (payday.event)`, and `pd gen` keeps a lock beside the copies
that holds every one of them to what rows of it were written with -- see
`docs/guide/past.md`.

## `notify/`

An app enables notifications with two distinct domains of its own, and how
long it keeps them:

```proto
option (payday.app) = {notify: {notification: 40, receipt: 41, keep: {days: 90}}};
```

`pd gen` copies `notification.proto` and `notification_receipt.proto` into the
app's package, numbers their internal `NotificationRecord` and
`NotificationReceiptRecord`, and takes the copies out when the option goes.
The first file also supplies the public notification values and
`NotificationService`; these are projections and RPCs rather than extra tables.
The receipt record has no RPC: `notify` writes it, and keeps it off the trail
(`trail: {off: ...}`).
Topic authorization and the identity whose receipt is recorded remain app
policy. A past is independent: either feature may be enabled without the other.

The record templates have domain zero until copied. Like the past's templates,
every record field they declare is payday's; an overlay adds its own outside
those numbers and 100..199, and may add indexes. The optional-feature marker is distinct
from its domain, so generation finds a record by its role rather than a fixed
number or the name of the app's package.

## `entitle/`

One table an app has when it asks for it: a tenant's copy of what it is
entitled to, one row for each grant a source of grants issued it (payday#185).
An app declares it on the file that says its package is the app's:

```proto
option (payday.app) = {entitlements: {domain: 43}};
```

and `pd gen` copies `entitlement.proto` into the app's package at that domain,
and takes it out when the declaration goes. Its domain is the app's, as the
past's are, and its fields -- 8..12 and 16..17 among them -- are payday's; an
overlay adds at the numbers it leaves empty, all but 100..199. It has no RPC: the `entitle`
package reads it in the transaction of the write it decides and its follower
writes it, each write on the trail (`trail: {recorded: {}}`). The grants
themselves are the source's, served as `payday.GrantService`
(`proto/payday/grant.proto`), and `docs/guide/entitlements.md` is how an app
uses all of it.

## `search/`

One table an app has when it asks for it: the queue an app keeps for a search
engine's index, a line for each write of a row whose search document is stale,
written in that write's transaction (payday#379). An app declares it on the
file that says its package is the app's:

```proto
option (payday.app) = {search: {queue: 44}};
```

and `pd gen` copies `searchstale.proto` into the app's package at that domain,
and takes it out when the declaration goes. Its domain is the app's, and its
fields -- 8..10 among them -- are payday's. It has no RPC, is not behind the
wall, is erased hard and is kept off the trail: the generated
`pd.SearchRecorder`, `pd.Record` and `pd.RecordErased` write it, and only in a
deployment with an engine. `docs/guide/search.md` § 12 is how an app uses it.
