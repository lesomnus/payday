# Routing live changes

A broker transports hints after commit. A hint tells a reader to reconcile
current state; it is neither a read grant nor a durable replay cursor.
`ResourceService.Watch` also carries immutable mutation envelopes, so adapters
must preserve each mutation even when several change the same row.

`watch.Broker` still supports Publish and Subscribe. An adapter can additionally
implement `watch.ScopedBroker.Open(ctx, interest)`. Open must install the actual
subscription before returning. The caller closes it on every exit. Transport
loss and backlog overflow close affected channels; a reconnect creates new
subscriptions rather than silently continuing streams with a gap.

## What an open stream is promised

Every stream of changes -- an entity's `Watch`, `ResourceService/Watch`,
`NotificationService/Listen` -- is promised one of two things, and which is the
deployment's configuration. In both, a change is published only once its
transaction committed, and a subscriber that falls behind, or whose replica lost
its broker, is ended (`FELL_BEHIND`) and never skipped.

**With no outbox, an open stream can miss a change** and stay open, with nothing
to say it did:

- the process that wrote it stops between the commit and the publication. Its
  own subscribers go with it; those of the other replicas stay open;
- the publication fails, or the writing replica's queue to the broker is full.
  The subscribers of that replica are cut, and those of the others are not;
- the write was made outside a unary call and not in a `Watch.Transaction`, so
  nothing announced it ([what announces a
  write](guide/server.md#what-announces-a-write));
- two processes, and `watch.broker: memory`: neither hears the other's writes.

**With `watch.outbox: true` and a broker every replica shares** (`postgres`,
`nats`), every recorded change is published, at least once: it is a row of the
transaction that made it, and the row is deleted only once the broker has taken
it. That needs one process of the deployment to run the drain (`spin.lease` is
not `none` in every one). It is a promise that the change is published, and it is
one with these edges:

- **Normally twice.** The write is published as its call ends and again from the
  queue, with the same event id; after a failure, more often. A consumer of
  events deduplicates by id ([with the outbox
  on](guide/resources.md#with-the-outbox-on-every-event-arrives-twice)).
- **In no promised order.** Calls are announced as they end and not as they
  committed, and the queue is in the order of the writing processes' clocks. A
  consumer compares the row's version. An entity `Watch` reads the row again as
  it sends it, so neither of these reaches its client.
- **Not what is not queued**: SQL that goes around the generated servers; a
  change the application's selector refused, which no path carries, with the
  outbox or without; and the hint that somebody read a notification, which is
  [published once](notify.md) and queued nowhere.
- **To who is listening.** A stream that ended has no replay; its client opens
  another and reads what is there now.

The outbox with `memory` is durable, and what it drains still reaches one process
only, the one draining. With `none` it is refused at startup, since nothing would drain it.

## How far behind a subscriber may be

A subscriber may have 4096 changes waiting (`watch.Backlog`), holding 32 MiB at
most (`watch.BacklogBytes`), and is cut at the next one. Changes are counted, not
publications, so the number is the same on every broker: a call is one
publication on `memory` and `postgres` and one for each row on NATS. It is four
of the largest calls a generated `AddMany` takes, or two with the outbox on. A
subscriber with nothing waiting is handed a publication of any size. Every
change of a waiting publication counts, those outside the subscriber's interest
too, because all of it is held.

The drain publishes 2000 changes a second (`watch.DrainRate`), and 16 MiB of
them, so a long queue does not cut the subscribers it is published to. It is
also the most a deployment with the outbox on can go on writing without its
queue growing. A queue whose
oldest row has waited five minutes past `watch.drain_every` (`watch.Late`) is a
warning in the log, `outbox: queued changes are not being published`, from every
process that has the drain, whether or not it holds the lease.

## What can be routed

| Stream | Safe interest | Checks after delivery |
| --- | --- | --- |
| Generated entity Watch | Generated service and resolved immutable IDs | Current row access and projection |
| Notification Listen | Namespace, tenant, topic kind/value, shared audience or reader | Current tenant access, reader identity and topic policy |
| ResourceService Watch | Broad subscription | Per-reader public projection followed by CEL |
| Hand-written `watch.Stream` on a prefix | The service, where the prefix is exactly one service's; otherwise a broad subscription | The prefix, then whatever `send` checks |

A stream an application opens itself with `watch.Stream` names the RPCs it is
about by a prefix. A prefix that is exactly one service's, `/pkg.Service/` as
`watch.ServiceOf` answers for a method of it, is that service's interest. Any
other prefix -- one several services share, a service's name without its
closing `/`, the empty prefix -- subscribes to every service, and `watch.Next`
holds each change to the prefix as it arrives: narrowing to a service no write
names would drop every change the stream is about, with no error to say so.

Interest dimensions intersect; values inside a dimension are alternatives.
A named topic remains arbitrary application text, including characters a broker
would treat as separators or wildcards. `watch.RouteKey` hashes an unambiguous
tuple into an opaque route; topic names are never raw broker subjects.

The caller's tenant (`Event.Tenant`) is not the changed row's tenant. It must not
be used to narrow entity watches: cross-tenant writes, ownership changes and
deletes would otherwise disappear. Arbitrary CEL likewise cannot be assumed to
have a safe native broker equivalent.

`Change.Routes == nil` means the publisher did not describe application routing.
Such changes must reach scoped listeners. An explicitly empty slice says the
metadata is complete and there are no application routes. Custom publishers can
leave metadata unknown until they implement it. Missing service or key metadata
also falls back to broader delivery. These hints never replace authorization.

## Work shared on a replica

`watch.Fanout` bounds each local listener independently
([how far](#how-far-behind-a-subscriber-may-be)) and gives all copies of
one event a shared memo. `Event.Shared` is for context-independent enrichment,
not policy decisions, projections or a reader's receipt state. Distinct
publications always get distinct memos, including updates to the same row.

Notification Listen interprets each event once per service instance. Generated
notification changes carry their write-time tenant/topic hint, so interpreting
one requires no row lookup. A custom store's Change resolver runs once per
local event, under a separate five-second context; cancellation by one reader
does not cancel another reader's interpretation. Implement Change without using
a caller's identity. Permissions still run separately for each affected stream.
Receipts carry a hint naming their reader; only that reader's route is interested.

Memory supports scoped local delivery. A Watch using an older broadcast-only
broker shares one upstream subscription while any local listener remains.
PostgreSQL retains LISTEN/NOTIFY broadcast between replicas; local scoping saves
work, but does not reduce PostgreSQL's network fanout.

## Transaction and outbox

Generated notification recorders request row images inside the writing
transaction and produce both the hint and routes there. Outbox rows retain the
same metadata. A later drain does not have to fetch a notification that may
already have expired. Resource mutations retain their own event ID, public
images; no adapter may coalesce them by row ID.

Applications upgrading a database with data must regenerate with this payday
and migrate it before starting other servers or drainers built with it: the
app's own `Migrate` runs in `<app> migrate` and in a `serve` with
`db.migrate: true`, and a deployment
with migration files applies them ([migrations](guide/server.md#migrations)). The
outbox adds nullable `routes` and `signal` columns. Rows without metadata use
broad delivery. No broker or outbox acknowledgement means a client consumed the
event: reconnecting Notification clients still reconcile with Read, and entity
Watch clients obtain a new snapshot.

## NATS transport

The optional [NATS adapter tutorial](guide/nats.md) covers deployment, policy
invalidation and reconnect flows. Ordinary Core NATS pub/sub sends a copy to
every interested replica; a shared queue group would incorrectly distribute
clients' notifications between replicas. Native patterns combine generated
service, key and opaque application route. Unknown dimensions have explicit
fallback patterns. The first local listener installs each pattern and the last
releases it. Overlapping patterns suppress copies by transport publication ID,
never by resource ID; outbox retries remain separate publications.

The implementation follows [Core NATS publish/subscribe](https://docs.nats.io/learn/core-nats/)
and its at-most-once live semantics. It adds no durable consumer claim. What
routing saves between three replicas, and what it was not shown to save, is
[measured](benchmarks/2026-11-22-watch-nats/README.md).
