# Operations across resources

`payday.ResourceService` serves `Watch`: the committed changes to every resource
type on one stream, filtered by an expression. It serves `Search` too, which
finds stored rows of every type that declares a search by a fragment of what
they are found by, each read back as its caller's own `List` or `Get` would
answer it; [the search guide](search.md#7-searching-resourceservicesearch) is
all of it. `TokenService` remains separate because it concerns credentials.

There is no batch. Several writes that hold or fall together are an act of the
application's own, and so an RPC it declares and serves in one transaction:
see [an RPC of your own](schema.md#an-rpc-of-your-own).

## Subscribe with CEL

```go
client := pdpb.NewResourceServiceClient(conn)
stream, err := client.Watch(ctx, pdpb.WatchRequest_builder{Filter: `
  has(event.value) && type(event.value) == app.Manifest &&
  event.kind == payday.CHANGE_KIND_CREATED &&
  event.value.artifact_type == "application/vnd.dev.sigstore.bundle.v0.3+json"
`}.Build())
if err != nil { return err }
if _, err := stream.Header(); err != nil { return err }
// The subscription is now installed. List may be used to obtain initial state.
for {
    event, err := stream.Recv()
    if err != nil { return err }
    // Consume the event once for each event.GetId(): with the outbox on each
    // arrives twice (below).
    _ = event
}
```

An empty filter accepts every authorized event. `event.method` names the RPC the
caller asked for: `/app.RobotService/Add`, or an RPC of the application's own that
wrote the row among others. A write nobody called over the wire names the
generated write that made it. `event.call_method` names the outermost operation.
While a unary RPC is served that is the RPC, whatever a transaction inside it is
named; for a write made outside a call, such as a worker's, it is what the custom
transaction was named (`w.Transaction`, below), and otherwise the same as
`method`.

`value` is the mutation's postimage, absent on deletion. Updates omit `previous`
by default. Applications can enable update preimages with
`resource.RecorderOptions{Previous: true}`. Deletions always carry `previous`: it
is their only payload for filtering and historical authorization. Creations never
carry it. When both images are present they identify the same resource. Use
`event.kind` to distinguish creation from an update without a preimage. The
`Any` payload supplies the resource type; CEL unwraps it, so use `type(event.value)
== app.Robot` and guard presence before reading dynamic fields. Relationships in
images contain keys, without expanded related resources.

`id` identifies the event, not the resource. `date_created` is assigned while
recording the change in its write transaction. It is neither the commit time nor
the delivery time, and does not establish a total order across transactions.
Repeated mutations remain separate. A call that writes several rows commits before
publication, but its events are independently authorized and filtered; atomic
receipt is not promised.

This is a live stream with no initial snapshot, replay cursor or exactly-once
contract. Reconcile state with List after reconnecting; the outbox does not
recover a disconnected subscriber's history. What an open stream is promised, with
and without the outbox, is in
[watch routing](../watch-routing.md#what-an-open-stream-is-promised). Existing
resource-specific Watch RPCs retain their current-state behavior.

### With the outbox on, every event arrives twice

With `watch.outbox: true` a change is published as its call ends and again when
the queue is drained: **two events with one `id`**, the same timestamp and the
same payload, in normal operation and not only after a failure. After a failure
there may be more. So a consumer **must deduplicate by `event.id`**: one that
counts events, or applies each as it arrives, is wrong without it.

**Order is not promised**, with the outbox or without: two calls that wrote one
row may be announced the other way round, and the second copy of an old event may
arrive after a newer one. A consumer that keeps the latest state of a row compares
the row's version field, and drops an event whose image is older than what it
holds ([what a version orders](schema.md#what-a-version-orders-and-what-it-does-not)).

Filtering uses the `pwr/cel` adapter to read the authorized `Any` payload without
unpacking the whole resource a second time. Historical authorization and projection
still run first, and CEL sees the same public image that is sent to the client.
The default wire reader preserves protobuf duplicate-field semantics; no unique-field
input assumption is required. Message equality and well-known-type conversions
may use a full native decode. This reduces selective filter work, not the database
or projection cost, and does not change the resource-specific Watch implementation.

## Wire the server

The generated application template registers the service, and its process links
the language a filter is written in:

```go
// cli/filter.go
import _ "github.com/lesomnus/payday/resource/resourcecel"
```

Import it where a database driver is imported: in what only the process imports,
never in `cmd` or anything else an app's sandbox imports, since whatever the
sandbox imports is linked into the page -- CEL was 10 MB of payday's own. Without
the import, `ResourceService` still serves a `Watch` with no filter,
and refuses a filter with `Unimplemented` rather than ignoring it. To hold a
sandbox to it, list what the page links: `GOOS=js GOARCH=wasm go list -tags
grpcnotrace -deps ./wasm` names no `cel.dev/` package
(`internal/apptest/cli/sandbox_test.go` is payday's own).

The sandbox serves the service as well, assembled by the same
`Server.Resources` the process registers, so a page watches what is written in
it: a `Watch` with no filter is sent each write the page makes, which takes the
watch's unary interceptor in the page's chain, as in the process's. One with a
filter is refused there, since the page links no language. See
[the search guide](search.md#the-sandbox) for the lines a sandbox written
before has to add.

For an application with custom wiring, make the projector from the walled sink
the served stack stands on, found through the stack rather than kept beside
it -- so the sink is the one the stack's reads use, with whatever was
installed on it:

```go
// stack, err := app.Build(walled.WithRelations(guard).WithWatch(w), …)
walled, ok := app.Find[pd.Sink](stack)
if !ok { return errors.New("no layer of the stack leads to the walled sink") }
guard := c.Server.Guard(policy)
guard.Public = public // the value auth.Interceptor is given
resources, err := pd.Resources(w, walled.ResourceProjector(guard), resource.WithGuard(guard))
if err != nil { return err }
pdpb.RegisterResourceServiceServer(grpcServer, resources)
```

An app that declares a search hands `pd.Resources` what `pd.Search` makes of
the same stack -- `resource.WithSearch(searching)`; see
[wiring it](search.md#wiring-it). One that does not answers `Search`
`Unimplemented`.

The sink hands the projector its own database, the `bare.Scope` installed on it
-- the wall, and any grouped or custom scope beside it -- and the
`relation.Guard` it was given ([relationships](relationships.md#the-resource-stream)),
so nothing is written out a second time and nothing can be left out. Pass the
same `gate.Policy` the interceptor is given.

A row the stream sends
is a read made on the subscriber's behalf, and gRPC dispatched the stream rather
than that read, so none of the interceptors has seen it. The guard
(`resource.Guard`, built from the same `ServerConfig` as the interceptors, and
told the same public set) holds it to what they would, for the resource's
`Get`, in their order: who is calling -- a subscriber with no credential only
where the public set names the `Get`, and an agent acting by a delegation
([representing](representing.md#let-a-delegation-be-an-agents-whole-authority))
only where its verifier said the delegation covers the `Get` -- then the
subscription credential's grant, the methods the deployment closed, that it is
no download, and the current application method policy, which asks both
parties of a represented call that is not delegated. The projector then
evaluates that scope against a derived SQL row containing the recorded image,
and, with a relation Guard on the sink, asks it a read of the image's object by
identifier. It does not depend on the current root row existing. Related-resource predicates
use current related rows; removing a required parent denies access. Every included image must be readable. Default updates are authorized against
the postimage only. With update preimages enabled, both sides must be readable,
including a move between tenants. The stream never exposes an unreadable preimage.

Who is calling is asked of the `Get` and not taken from the stream, because
what authentication decided of `ResourceService/Watch` says nothing of a type:
serving the stream to anybody says so of the stream, and a delegation that
covers the stream says so of the stream. So:

| subscriber | what it is sent |
| --- | --- |
| a holder, or a represented call that is not delegated | each row its policy and the wall let its `Get` read, as before |
| a delegated agent | the rows of each type whose `Get` its delegation covers, as they are read for the person |
| no credential at all | the rows of each type whose `Get` the public set names -- and of those, none behind the wall, since nobody is in no tenant |

**A stream that could be sent nothing is refused as it opens**, with the code
each of its rows would have been refused with, rather than left open and
silent: a subscriber with no credential where the guard was told no public set
(`Unauthenticated`), and a delegated one whose verifier said nothing of what
its delegation covers (`PermissionDenied`, as the gate refuses every method
such a delegation is used for). The server learns that of the guard it is handed with
`resource.WithGuard` -- the same value the projector is made with -- and one
handed none refuses a stream for nobody. A subscriber some type may be read
for opens, and a type it may not read is not sent, as a type the policy refuses
it is not ([which errors refuse](permissions.md#5-what-a-caller-may-see)), nor
one whose `Get` is a [download](server.md#the-access-record). A row whose narrowing refuses its subscriber -- a type behind the
wall, for nobody -- is not sent either, and does not end the stream.

A projector that cannot answer ends the subscription rather than skipping the
event, which the subscriber could not know it missed. What it cannot answer
*now* -- an engine that is down, one that is slow, a relationship engine's
checks that waited their timeout for a slot and got none
([relationships](relationships.md#the-resource-stream)) -- ends it
`Unavailable`, or `DeadlineExceeded` where it was the deadline, and the
subscriber subscribes again and reconciles with `List`; any other failure is
`Internal`. Either way the message is payday's, never the projector's.

The projector answers for the entities the schema declares, and an image of
any other type is not sent. A
[computed read resource](schema.md#11-a-computed-read-resource)'s `Watch` is
its own service's, not this stream, and asks no projector or relation Guard of
payday's: its provider reads through the app's authorized servers, and what it
sends is held to the app's own rules.

A custom Get layer that adds read rules or field projections must supply their
historical equivalent by wrapping the projector. `Resources` requires this
projector explicitly. It cannot infer business rules from an arbitrary server
wrapper. Declared secret fields are removed recursively before storage and before
CEL evaluation. Secret SQL columns are absent from the derived row: predicates
that require them fail closed and need an application-specific historical policy.
Collection and JSON columns, and nullable scalars without protobuf presence,
are also omitted from SQL authorization: protobuf cannot preserve their SQL NULL
or unmodeled JSON distinctions. Scopes using those columns require a custom
historical projector. This does not remove these public fields from events or
from CEL. CEL sees exactly the public event delivered to the subscriber.

## Choose which changes to publish

Install one combined recorder in place of a WatchRecorder/OutboxRecorder pair,
leaving audit recording independent:

```go
selectEvent := func(ctx context.Context, event *pdpb.WatchEvent) (bool, error) {
    return event.GetMethod() != "/app.RobotService/Touch", nil
}
rec := bare.Recorders{
    pd.Recorder(content), // what the trail keeps: c.Audit.Contents()
    pd.ResourceRecorder(w, c.Watch.Outbox, selectEvent, resource.RecorderOptions{}),
}
```

To include exact update preimages, pass `resource.RecorderOptions{Previous: true}`.
This is an application/server setting, not a subscription request: subscribers
cannot turn additional database work on. Guard `has(event.previous)` in CEL when
using the optional field.

The ORM's optional `bare.SnapshotRecorder` interface declares `Snapshots(method)`
requirements independently for each generated write method (`Change.By`). Plain
Recorders, including audit-only and key-only notification recorders, keep their
own SQL path. `bare.Recorders` unions requests and captures each image once.
An unrelated recorder requesting preimages does not expose them in Watch unless
the resource recorder explicitly enables them too.

For a resource without relationships, the additional work is:

| Recorder | Add | Patch / Apply | Erase |
| --- | --- | --- | --- |
| Plain | None | None | None; existing key lookup remains |
| The trail (`pd.Recorder`) | None: the INSERT answers with the row; one read where the dialect has no `RETURNING` (MySQL) | Reuse existing read-back | None; existing key lookup remains |
| Default ResourceRecorder | Same as the trail | Reuse existing read-back; no preimage read or explicit lock | Replace key lookup with locked preimage read |
| ResourceRecorder with Previous | Same as default | One preimage read with a row lock | Same as default |

The trail's row is the one capture hands over, so it is not read a second time:
asking for it is what removed the read the trail made of every row it wrote.
An Add's is read by its own INSERT through ent's `sql/returning`, which `pd gen`
turns on.

Requested images also cost protobuf conversion/copying and relationship-key
queries. Preimage row locks last until transaction completion, including an outer
transaction an RPC of the application's own began; SQLite instead relies on its
write serialization/conflict behavior. The root-row lock is not an atomic snapshot
of all related tables.
The selector below runs after capture, so rejecting publication does not avoid
capture costs. No subscribers being connected does not disable capture either.

A nil selector selects changes to every resource with a generated Get API,
regardless of its resource-specific `watch` option. Selection happens once inside
the write transaction and controls both paths. A selector error rolls back the
write. There is no client-controlled suppression flag. The combined recorder
constructs and redacts the event once; the outbox stores that exact envelope.

Install `w.Interceptor()` for ordinary unary RPCs; generated handlers commit
before returning success. Custom transactions, including retries whose
errors are caught by a handler, must isolate their notifications:

```go
err := w.Transaction(ctx, "/jobs/Import", func(ctx context.Context) error {
    // Begin a transaction, rebind the generated stack to its driver, and pass
    // this context to every write. Roll back on any error.
    // Return nil only after Commit succeeds.
    return runAndCommit(ctx)
})
```

A failed attempt is discarded. A successful attempt joins its enclosing unary
collection, or publishes immediately when called without an interceptor. An
application issuing SQL directly must construct the mutation images and arrange
transactional outbox storage itself; an ORM recorder cannot observe SQL that
bypasses it. Do not call Broker.Publish from inside an uncommitted transaction.

## Bounds and failures

Filters are compiled once per subscription and must return bool. The default
bounds are 16 KiB of expression text (`resource.MaxExpression`, refused before
any language reads it), parser depth 64 and 100,000 evaluation cost units per
event (`resourcecel.MaxDepth`, `resourcecel.MaxCost`). Invalid expressions and
dynamic-field evaluation failures return `InvalidArgument`, and so does an event
the filter costs more than the budget to evaluate on: write a cheaper one. What
filters took on payloads up to 256 KiB is
[measured](../benchmarks/2026-10-15-watch-pwr/README.md). A subscriber that falls behind, or whose broker lost its connection, is ended
`ResourceExhausted` for `FELL_BEHIND`: subscribe again at once and reconcile.
Behind is 4096 changes waiting, or 32 MiB of them, on every broker
([how far behind](../watch-routing.md#how-far-behind-a-subscriber-may-be)).
Evaluation errors do not include resource values. A filter sent to a server that
links no filter language returns `Unimplemented`, and so does a deployment with
no broker (`watch.broker: none`), for `NO_BROKER`, which is what tells the two
apart ([refusals](errors.md#5-why-when-the-code-is-not-enough)). Resource
envelopes are limited to 4 MiB.

The PostgreSQL broker fragments large public payloads into notifications below
8,000 bytes, sends each publication in a transaction, and reassembles with bounded
memory and a 30-second timeout. It establishes LISTEN before startup returns.
Incomplete or malformed transmissions end subscriptions rather than silently
skipping an event. Publications and queued payload bytes are bounded at 32 MiB.

The outbox drainer uses `watch.ConfirmedBroker` when implemented. The provided
PostgreSQL broker acknowledges notification-transaction commit, allowing failed
sends to be retried without deleting rows. This is broker acceptance, not subscriber
receipt. A custom broker that does not implement that interface keeps its
Publish behavior, and implements it to acknowledge asynchronous sends.

Go contracts live in `pdpb`. TypeScript contracts are exported from
`@lesomnus/payday/pdpb`.
