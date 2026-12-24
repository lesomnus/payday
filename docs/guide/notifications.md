# Adding notifications to an app

This guide adds a named announcement Topic, then a Job Topic whose readers are
chosen by application relationships. The app supplies a policy and publishes
when its domain work completes. Payday stores one notification, creates receipts
only when readers mark it, and manages live subscriptions.

The [reference](../notify.md) describes identity, paging, idempotency, and the
wire contract. The snippets below use `app` for your generated Protobuf package
and `pd` for its generated `server/pd` package, as the server guide does.

## 1. Opt in and generate

On the file declaring your app package, choose two unused entity domains, and
how long a notification is kept:

```proto
option (payday.app) = {
  notify: {notification: 40, receipt: 41, keep: {days: 90}}
};
```

These numbers are examples, not reserved notification domains. Each must be
unused in your app, in `7` to `247`, and different from the other. Choose them
once: existing identifiers retain their domains. You do not need a `past`
declaration to use notifications.

`keep` is required. A notification is kept that many days from its
publication, with every receipt of it and its idempotency key, and then erased
by the expirer `pd gen` writes (step 3). An app whose producers retry a
publication for a known time adds `retry_days`, no more than `days`, and `pd
gen` then refuses a `keep` shorter than the retries. One that keeps everything
says so, and why: `keep: {forever: {why: "..."}}`.

A global app adds `global: {}` inside `notify`. Its requests omit tenant IDs,
its private records have no Tenant relationship, and its policy receives
`pdid.Nil` for the tenant argument. Generated servers fix this mode from the
declaration; setting `notify.Options.Global` cannot override it. Authentication
and persistent reader identity are still required. See [the
reference](../notify.md#topics-and-readers) for what each mode requires of a
request.

This is the same `oneof tenancy` choice as an Entity, using the existing
`Entity.Global` and `Entity.Tenanted` types. For explicit tenant scope, use
`tenanted: {field: "tenant_id"}`; omission keeps that shipped declaration.
Do not declare both choices.

Use versions of both the payday Go module and its Buf dependency that include
`App.notify`. For an existing app pinned to older options, run `buf dep update`
to refresh `buf.lock` before generating; `pd gen` preserves an existing pin.

Regenerate, including the client when the app has one:

```sh
go tool pd gen --ts .
```

Run your app's migration command before serving the new schema. The public
service is in your package: callers use `/app.NotificationService/Read`, with
your package in place of `app`.

## 2. Define a named Topic policy

A Topic chooses an interest; it does not name its readers. Here the app allows
authenticated readers in a tenant to read `maintenance` and `allhands`, and
allows one configured identity to publish to them. Another app can use different
rules without changing notification storage or stream handling.

The policy uses these imports:

```go
import (
    "context"
    "fmt"

    "google.golang.org/grpc/codes"
    "google.golang.org/grpc/status"

    "github.com/lesomnus/payday/gate"
    "github.com/lesomnus/payday/notify"
    "github.com/lesomnus/payday/pdid"
)
```

```go
type announcementPolicy struct {
    publisher pdid.Id
}

func (p announcementPolicy) Publisher(ctx context.Context, req notify.PublisherRequest) (string, error) {
    f, err := gate.Actor(ctx)
    if err != nil {
        return "", err
    }
    if f.Tenant != req.Tenant || f.Actor.IsZero() || f.Actor != p.publisher || !announcement(req.Topic) {
        return "", status.Error(codes.PermissionDenied, "cannot publish this announcement")
    }
    return f.Actor.String(), nil
}

func (p announcementPolicy) Reader(ctx context.Context, req notify.ReaderRequest) (pdid.Id, error) {
    f, err := gate.Actor(ctx)
    if err != nil {
        return pdid.Nil, err
    }
    if f.Tenant != req.Tenant || f.Actor.IsZero() {
        return pdid.Nil, status.Error(codes.FailedPrecondition, "a persistent reader is required")
    }
    return f.Actor, nil
}

func (p announcementPolicy) Read(ctx context.Context, req notify.ReadRequest) error {
    if !announcement(req.Topic) {
        return status.Error(codes.PermissionDenied, "cannot read this topic")
    }
    return nil
}

func announcement(topic notify.Topic) bool {
    return topic.Resource.IsZero() && (topic.Name == "maintenance" || topic.Name == "allhands")
}
```

`Publisher` is also told the notification's `Kind`. `Read` is told it only where
one notification is asked for by its identifier; see
[the reference](../notify.md#the-apps-policy-contract).

The runtime checks tenant scope before invoking Topic policy. This example's
additional `f.Tenant` check deliberately permits only a caller's own tenant.
Returning a reader ID is an authorization decision: do not copy an arbitrary
request header into it. To let an owner act as a Robot, establish and validate
that delegation in authentication or in `Reader`, then return the Robot's ID.

Construct `policy := announcementPolicy{publisher: publisherID}` with the app's
configured publishing identity. If your policy permits revoking reader status
while a stream is open, `Reader` must consult that current app state as well as
the authenticated frame. An app policy invalidation reruns these methods; it
does not replace their application-specific checks.

The producer returned by `Publisher` must stay stable across retries and server
replicas. A service principal can return another stable key after authorizing
the call; publication does not require that principal to own a receipt.

Topic names, Kind, idempotency keys, and producer keys must be valid UTF-8
without NUL. Ordinary policy errors are returned as a sanitized
`PermissionDenied`. Return an explicit gRPC status with a client-safe message
when callers need to distinguish an operational failure from access denial.

## 3. Register the service

Use the same stack, driver, and Watch as the rest of the app:

```go
notifications, err := pd.Notifications(stack, drv, w, policy, notify.Options{
    CursorKey: cursorKey,
})
if err != nil {
    return err
}
app.RegisterNotificationServiceServer(grpcServer, notifications)
```

Here `stack` is the app's server stack, `drv` its database driver, `w` its
configured Watch, and `policy` the implementation above.

Put the expirer in the app's spin list beside its other loops. It erases what
is older than `keep`, a batch at a time, each erasure on the trail with the
deployment's trail content, and tells open streams which topics lost a
notification:

```go
s.Spin = append(s.Spin, pd.NotificationExpirer(drv, w, content))
```

`content` is the `audit.Contents` the recorder is given (`c.Audit.Contents()`).
Under `spin.lease` it runs in one process of the deployment; run twice, it takes
nothing twice. An app that keeps notifications forever has no expirer to wire. Load `cursorKey` from
the app's configuration: it is a secret of at least 32 bytes, shared by all
replicas and preserved across restarts. Rotating it invalidates old page cursors.

Keep the normal authentication and method-policy interceptors in front of this
service. For a policy that lists allowed RPCs, add only the notification methods
each caller needs. A caller allowed to read does not thereby gain permission to
publish; the notification policy still makes its own publishing decision.

Restrict Audit RPCs to separately authorized operators in that method policy,
and keep Outbox storage accessible only to deployment components. `NotificationService` Topic and reader checks do not filter audit
or outbox provenance records, which can include publication metadata. Receipts
are not on the trail, so they do not include who read what.

## 4. Publish one announcement

The service's `Add` method publishes. The following is an internal server call
using an authenticated `ctx`, `notifications` from the previous section, and a
known tenant ID:

```go
topic := new(app.NotificationTopic)
topic.SetName("maintenance")

notification, err := notifications.Add(ctx, app.NotificationAddRequest_builder{
    TenantId:       tenant.Bytes(),
    Topic:          topic,
    Kind:           "maintenance.scheduled",
    IdempotencyKey: "maintenance-2026-10-25",
}.Build())
if err != nil {
    return err
}
fmt.Printf("published %x\n", notification.GetId())
```

The key identifies this publication from the server-established producer in this
tenant. Retrying the same request returns the same notification. A different
Topic, Kind, Source, or encoded Payload under that key is `AlreadyExists`.

Add `Payload` when the client needs custom data. Pack a Protobuf message with
`anypb.New` and keep the resulting `Any` when retrying. Payload is independent of
the Topic key and does not create another subscription scope.

A payload is a message the schema says a notification may carry, and it
carries identifiers, not a person's data -- `Add` refuses any other type
(payday#193):

```proto
// What a notification of a Job's completion carries: the Job and the Robot
// that did it, by their identifiers. The page says who they are.
message JobDone {
  option (payday.notification) = {};

  bytes job = 1;
  bytes robot = 2;
  string outcome = 3 [(payday.field) = {personal: false}];  // a code, about no one
}
```

A notification is shown to every reader of its Topic for as long as it is
kept, and neither the access record nor forgetting a person looks inside it. So
"Kim returned the laptop" is published as the holder's and the laptop's
identifiers and the kind `asset.returned`, and the page that shows it says Kim's
name, as Kim is called when it is read. `pd gen` refuses a payload that
declares anybody's data in it, and `pd doctor` asks about every string that
does not say it is about no one. Kind and Topic names are routing keys, and
hold no name or email either.

Validate domain-specific Kind and Payload combinations in the publishing code.
`Publisher` authorizes a Topic; it does not inspect the request body. If external
producers can call `Add`, put that validation in the app's service wrapper before
forwarding to `notifications.Add`.

Publishing does not enumerate readers or create receipts. A tenant with ten
readers and a tenant with ten thousand readers both add one notification. Calling
`Read` also creates no receipt; only `Mark` records a reader's first read time.

## 5. Read and mark from a client

Create the generated client on an authenticated connection:

```go
client := app.NewNotificationServiceClient(conn)
topic := new(app.NotificationTopic)
topic.SetName("maintenance")

page, err := client.Read(ctx, app.NotificationReadRequest_builder{
    TenantId: tenant.Bytes(),
    Topics:   []*app.NotificationTopic{topic},
    Size:     50,
}.Build())
if err != nil {
    return err
}

for _, item := range page.GetItems() {
    fmt.Printf("%s unread=%t\n", item.GetNotification().GetKind(), item.GetReceipt() == nil)
}
```

`Read` returns a notification and this reader's receipt together. `Get` and
`List` return shared notification data, without reader state. To continue a page,
put the response's `next` in a new request's `cursor` and preserve its tenant and
Topic set. Start from an empty cursor when reconciling a changed list.

Mark a displayed notification by its own ID, not its Topic ID:

```go
if len(page.GetItems()) == 0 {
    return nil
}
selected := page.GetItems()[0].GetNotification()
marked, err := client.Mark(ctx, app.NotificationMarkRequest_builder{
    TenantId: tenant.Bytes(),
    Refs: []*app.NotificationRef{app.NotificationRef_builder{Id: selected.GetId()}.Build()},
}.Build())
if err != nil {
    return err
}
fmt.Printf("marked %x\n", marked.GetItems()[0].GetNotificationId())
```

The server chooses the receipt owner and `date_read`. Repeated and concurrent
calls preserve the first read time. Cache reader projections separately from
the shared notification. A delayed response with no receipt must not clear a
receipt already observed for the same tenant, reader, and notification.

`Mark` accepts 1–100 distinct explicit references and returns receipts in that
order. It creates all missing receipts in one transaction or none, preserving
existing receipt IDs and first-read times on retries. An inaccessible reference
rejects the whole batch; a notification arriving during the call is not marked.

### Unread pages and badges

Filter before paging rather than discarding read rows from a client page:

```go
filter := app.NotificationReadFilter_builder{
    Kinds: []string{"job.completed"},
    UnreadOnly: true,
}.Build()
page, err := client.Read(ctx, app.NotificationReadRequest_builder{
    TenantId: tenant.Bytes(),
    Topics: []*app.NotificationTopic{topic},
    Filter: filter,
}.Build())
if err != nil {
    return err
}
counts, err := client.Count(ctx, app.NotificationCountRequest_builder{
    TenantId: tenant.Bytes(),
    Topics: []*app.NotificationTopic{topic},
    Filter: filter,
}.Build())
if err != nil {
    return err
}
fmt.Printf("%d unread notifications for %d resources\n", counts.GetCount(), counts.GetSourceCount())
```

`source_ids` can further narrow the filter. Empty selector lists mean all;
the kind, source, unread and authorized Topic predicates combine with AND.
Counts cover the complete selection, including per-Topic zeros. `source_count`
deduplicates nonempty source IDs across Topics; source-less notifications count
only toward `count`. Read and Count have independent database snapshots, so
reconcile both after invalidation. A conversation's own read-through cursor is
application state, not a notification page cursor.

## 6. Keep two clients current

Open `Listen` before the initial query and wait for its first `ready` response:

```go
stream, err := client.Listen(ctx, app.NotificationListenRequest_builder{
    TenantId: tenant.Bytes(),
    Topics:   []*app.NotificationTopic{topic},
}.Build())
if err != nil {
    return err
}
first, err := stream.Recv()
if err != nil {
    return err
}
if first.GetReady() == nil {
    return status.Error(codes.Internal, "listen did not start with ready")
}
reader := first.GetReady().GetReaderId()
fmt.Printf("reader %x\n", reader)
```

Keep the stream open while the initial `Read` runs. An `invalidated` response is
a reason to query again, not the new notification data. Do not discard a pending
hint because a query is in flight. A concurrent receiver can set a dirty flag
and query again after the current query finishes; a sequential receiver can
consume its queued hints afterward. Coalescing pending hints into one refresh is
safe.

Try the flow with two connections authenticated as the same reader:

1. Both subscribe, observe `ready`, and call `Read`.
2. The first client calls `Mark` for an unread notification.
3. The second client receives an invalidation and calls `Read` again.
4. Both see the same receipt ID and first read time.

Repeat with a third connection authenticated as another reader. Its receipt
remains absent until that reader marks the notification. The first reader's
receipt changes are not sent to the third connection.

After a dropped connection, reconnect, wait for the new `ready`, and query again.
There is no replay cursor on `Listen`. A full subscription backlog terminates the
stream rather than silently dropping invalidations, with `ResourceExhausted` for
`FELL_BEHIND`: listen again at once. A deployment with no broker
(`watch.broker: none`) refuses every `Listen` with `Unimplemented` for
`NO_BROKER`, and a client that reads it stops asking
([refusals](errors.md#5-why-when-the-code-is-not-enough)). A reader identity change
also ends the stream: clear the previous reader's projection before opening the
new subscription.

For a browser client generated by `pd gen --ts`, the service descriptor lives in
`app/payday/notification_pb.js`. This example takes the page's authenticated
Connect transport, tenant ID bytes, render callback, and cancellation signal:

Use a binary transport when clients must preserve unknown Payload types. A JSON
transport needs a type registry or the explicit fallback described in the reference.

```ts
import { createClient, type Transport } from '@connectrpc/connect'
import {
  NotificationService,
  type NotificationReadResponse,
  type NotificationReceipt,
} from '../gen/app/payday/notification_pb.js'

export async function followMaintenance(
  transport: Transport,
  tenantId: Uint8Array,
  render: (page: NotificationReadResponse) => void,
  signal: AbortSignal,
): Promise<void> {
  const client = createClient(NotificationService, transport)
  const topics = [{ key: { case: 'name' as const, value: 'maintenance' } }]
  const known = new Map<string, NotificationReceipt>()
  const key = (id: Uint8Array) => Array.from(id).join(',')
  let reader: string | undefined

  for await (const response of client.listen({ tenantId, topics }, { signal })) {
    if (response.event.case === 'ready') {
      reader = key(response.event.value.readerId)
      known.clear()
    } else if (response.event.case !== 'invalidated') {
      continue
    }
    const page = await client.read({ tenantId, topics, size: 50 }, { signal })
    if (reader === undefined || key(page.readerId) !== reader) {
      throw new Error('notification reader changed; reopen the subscription')
    }
    for (const item of page.items) {
      if (!item.notification) continue
      const id = key(item.notification.id)
      if (item.receipt) known.set(id, item.receipt)
      else item.receipt = known.get(id)
    }
    render(page)
  }
}
```

This reads the first page again for each hint. The stream stays open and queued
hints are consumed after each query. A UI can coalesce them when it needs fewer
queries. If the UI also calls `mark`, put its returned receipt into the same
reader-scoped cache before accepting another query response. Handle a recoverable
stream error by reconnecting and refreshing; on `PermissionDenied`, remove the
old subscription's visible data. The generated client exposes `read`, `mark`,
and `listen`; no generic query-store Watch is needed for this flow.

## 7. Authorize Job Topics from app relationships

For a Job Topic, the app's read rule can use the Robot that processed it, that
Robot's owner, and the Job's issuer. Those are application relationships, not
fields supplied by the notification feature.

For example, define the lookup result explicitly:

```go
type jobReaders struct {
    robot  pdid.Id
    owner  pdid.Id
    issuer pdid.Id
}

type jobPolicy struct {
    announcementPolicy
    db *ent.Client
}

func (p jobPolicy) WithDriver(drv dialect.Driver) (notify.Policy, error) {
    p.db = ent.NewClient(ent.Driver(drv))
    return p, nil
}

func (p jobPolicy) Read(ctx context.Context, req notify.ReadRequest) error {
    if req.Topic.Resource.IsZero() {
        return p.announcementPolicy.Read(ctx, req)
    }
    allowed, err := p.lookup(ctx, req.Tenant, req.Topic.Resource)
    if err != nil {
        return err
    }
    if req.Reader == allowed.robot || req.Reader == allowed.owner || req.Reader == allowed.issuer {
        return nil
    }
    return status.Error(codes.PermissionDenied, "not a reader of this job")
}

func (p jobPolicy) Publisher(ctx context.Context, req notify.PublisherRequest) (string, error) {
    if req.Topic.Resource.IsZero() {
        return p.announcementPolicy.Publisher(ctx, req)
    }
    actor, err := p.Reader(ctx, notify.ReaderRequest{Tenant: req.Tenant})
    if err != nil {
        return "", err
    }
    allowed, err := p.lookup(ctx, req.Tenant, req.Topic.Resource)
    if err != nil {
        return "", err
    }
    if actor != allowed.robot && actor != p.publisher {
        return "", status.Error(codes.PermissionDenied, "cannot publish this job completion")
    }
    return actor.String(), nil
}
```

The `lookup` method is your tenant-scoped domain query. It must establish that
the ID names a Job and load its Robot, that Robot's owner, and its issuer. The
sample app declares `robot_id` and `issuer_id` on
[Job](../../internal/apptest/proto/app/job.proto), and nullable `owner_id` on
[Robot](../../internal/apptest/proto/app/robot.proto). With those fields, the
lookup is:

```go
func (p jobPolicy) lookup(ctx context.Context, tenant, resource pdid.Id) (jobReaders, error) {
    deny := status.Error(codes.PermissionDenied, "cannot read this job")
    if resource.Domain() != pd.JobDomain {
        return jobReaders{}, deny
    }
    job, err := p.db.Job.Query().Where(
        entjob.IdEQ(resource.Uuid()), entjob.TenantIdEQ(tenant.Uuid()),
    ).Only(ctx)
    if ent.IsNotFound(err) {
        return jobReaders{}, deny
    }
    if err != nil {
        return jobReaders{}, status.Error(codes.Unavailable, "cannot load job readers")
    }
    readers := jobReaders{robot: pdid.Id(job.RobotId), issuer: pdid.Id(job.IssuerId)}
    robot, err := p.db.Robot.Query().Where(
        entrobot.IdEQ(job.RobotId), entrobot.TenantIdEQ(tenant.Uuid()),
    ).Only(ctx)
    if err != nil && !ent.IsNotFound(err) {
        return jobReaders{}, status.Error(codes.Unavailable, "cannot load robot ownership")
    }
    if err == nil && robot.OwnerId != nil {
        readers.owner = pdid.Id(*robot.OwnerId)
    }
    return readers, nil
}
```

Here `ent`, `entjob`, and `entrobot` are the app's generated ent client and its
`job` and `robot` predicate packages. Import `dialect` from
`github.com/protobuf-orm/ent/dialect` for `WithDriver`. Construct the policy with
`jobPolicy{announcementPolicy: announcementPolicy{publisher: publisherID}, db: db}`.
The domain check dispatches the Job rule; both queries also narrow by tenant.
Another app supplies its own relationships rather than treating every resource
ID as a Job.

The `WithDriver` method implements `notify.PolicyBinder`. The runtime calls it
automatically at construction and when entering a publication or receipt
transaction. It rebuilds these lookups on that transaction's driver, making a
new Job or changed owner visible before commit. Keep the lookup on `p.db`;
closing over the original client would defeat that rebinding. The pure named
announcement policy needs no `WithDriver` method.

For the sample app, the additional imports are:

```go
import (
    "github.com/protobuf-orm/ent/dialect"

    "github.com/lesomnus/payday/internal/apptest/internal/ent"
    entjob "github.com/lesomnus/payday/internal/apptest/internal/ent/job"
    entrobot "github.com/lesomnus/payday/internal/apptest/internal/ent/robot"
)
```

An app of your own uses the corresponding paths in its own module.

This publishing rule permits the processing Robot and the configured publisher.
Choose the rule that matches who can finish a Job in your app. When the Job
finishes, publish to its resource Topic:

```go
jobTopic := new(app.NotificationTopic)
jobTopic.SetResourceId(jobID.Bytes())

payload, err := anypb.New(app.JobDone_builder{Job: jobID.Bytes(), Robot: robotID.Bytes(), Outcome: "ok"}.Build())
if err != nil {
    return err
}
done, err := notifications.Add(ctx, app.NotificationAddRequest_builder{
    TenantId:       tenant.Bytes(),
    Topic:          jobTopic,
    Kind:           "job.completed",
    SourceId:       jobID.Bytes(),
    Payload:        payload,
    IdempotencyKey: completionKey,
}.Build())
if err != nil {
    return err
}
fmt.Printf("published job completion %x\n", done.GetId())
```

The payload names the Job and the Robot that finished it, `robotID`, by their
identifiers; a reader's page reads them, as that reader may, to say what
happened.

`completionKey` identifies this one domain transition and is reused when retrying
it. If a Job can complete more than once, each completion needs a distinct key.

The `Reader` method above uses the authenticated actor as the receipt owner. If
the app authenticates a Robot or explicitly delegates to one, it returns that
Robot's ID. The owner and issuer can instead read under their own IDs and keep
their own independent read state.

## 8. Publish with a domain transaction and invalidate policy changes

A Job completion and its notification should commit together. Begin the domain
transaction, rebind the app stack to its transaction driver, and construct
the notification server on that driver before calling `Add`. The generated
server provides `WithDriver` for this:

```go
func completeAndNotify(
    ctx context.Context,
    drv dialect.Driver,
    changes *watch.Watch,
    method string,
    notifications *pd.NotificationServer,
    complete func(context.Context, dialect.Driver) error,
    publication *app.NotificationAddRequest,
) error {
    return changes.Transaction(ctx, method, func(ctx context.Context) error {
        txDriver, tx, err := dialect.BeginTx(ctx, drv)
        if err != nil {
            return err
        }
        defer tx.Rollback()

        if err := complete(ctx, txDriver); err != nil {
            return err
        }
        txNotifications, err := notifications.WithDriver(txDriver)
        if err != nil {
            return err
        }
        if _, err := txNotifications.Add(ctx, publication); err != nil {
            return err
        }
        return tx.Commit()
    })
}
```

The `complete` callback is your domain operation, using `txDriver` to rebind its
own app stack. `method` identifies that operation, and `changes` is the app's
shared Watch. Import `github.com/protobuf-orm/ent/dialect` and
`github.com/lesomnus/payday/watch` for this example. `Transaction` holds immediate
change hints until the outer commit also succeeds, including work initiated
outside an RPC. Keep the existing audit and change recorders installed. Passing
the same context to an independently constructed service does not join its
database transaction.

Ownership and membership changes can alter visibility without publishing a new
notification. After committing such a change, invalidate the affected Topic:

```go
if err := notifications.Invalidate(ctx, tenant, []notify.Topic{notify.Resource(jobID)}); err != nil {
    return err
}
```

This makes idle subscriptions recheck their reader identity and access. Check
the error and retry a failed invalidation; the domain change has already committed.
This is app code because the framework cannot discover arbitrary dependencies
inside a policy function.

A subscription that loses access ends with `PermissionDenied`; discard cached
data in that subscription scope. To demonstrate this for Job Topics, change the
owner, invalidate the Job Topic after commit, and confirm that the old owner's
stream ends while the new owner can subscribe and query the retained notification.

Use a shared broker when the app runs more than one replica. A notification
created on one replica and a policy invalidation from another must reach the
replica holding the reader's stream. `Listen` remains a live hint mechanism;
durable state and current policy are consulted again after reconnecting.

## 9. Notifications an account reads as itself

In an app whose holders are memberships of accounts ([accounts](accounts.md)),
a call is served as one membership, in one tenant. An account that is nobody's
member yet -- the one an invitation is addressed to -- reads nothing of any
tenant's. Give it a namespace of its own, which no tenant holds (payday#195):

```proto
option (payday.app) = {
  accounts: {field: {name: "account", number: 9}}
  notify: {notification: 40, receipt: 41, keep: {days: 90}, accounts: {}}
};
```

`pd gen` copies `NotificationAccountService` beside `NotificationService`, its
methods each the account's own, and writes `pd.AccountNotifications`. Give it a
policy of its own -- asked with `pdid.Nil` for the tenant and a frame of the
account -- and register it beside the tenant service:

```go
type accountPolicy struct{}

func (accountPolicy) Publisher(_ context.Context, _ notify.PublisherRequest) (string, error) {
    return "deployment", nil // only the app's own code publishes here
}

func (accountPolicy) Reader(ctx context.Context, _ notify.ReaderRequest) (pdid.Id, error) {
    a, ok := frame.AccountOf(ctx)
    if !ok {
        return pdid.Nil, status.Error(codes.FailedPrecondition, "an account reads these as itself")
    }
    return a, nil
}

func (accountPolicy) Read(_ context.Context, req notify.ReadRequest) error {
    if req.Topic.Resource == req.Reader || req.Topic.Name == "everyone" {
        return nil // what is addressed to it, and what every account reads
    }
    return status.Error(codes.PermissionDenied, "not this account's")
}

accountNotifications, err := pd.AccountNotifications(stack, drv, w, accountPolicy{}, notify.Options{
    CursorKey: cursorKey,
})
if err != nil {
    return err
}
app.RegisterNotificationAccountServiceServer(grpcServer, accountNotifications)
```

Publishing is the app's own code -- there is no RPC to publish into a
namespace no tenant holds. When an invitation is sent, the code that sends it
publishes to the invited account's own Topic:

```go
topic := new(app.NotificationTopic)
topic.SetResourceId(invitee.Bytes())

_, err := accountNotifications.Add(ctx, app.NotificationAddRequest_builder{
    Topic:          topic,
    Kind:           "invitation.received",
    SourceId:       invitation.Bytes(),
    IdempotencyKey: invitation.String(),
}.Build())
```

The account reads it with `NotificationAccountService`'s `Read`, `Count`,
`Mark` and `Listen`, naming no tenant, whatever workspace its page is in:
those calls are framed as the account itself. A page that shows both opens
both streams. Allow the account's methods in your method policy as any
account method is. [The reference](../notify.md#an-accounts-own-notifications)
has the namespace's rules and what it costs.

## 10. Run the examples against the sample app

The sample app's
[notification tests](../../internal/apptest/cmd/notify_test.go) exercise actual
generated RPCs and storage, including the Job/Robot relationships above:

```sh
go test ./notify
go test -C internal/apptest ./cmd -run '^TestNotify' -count=1
```

These cover one publication without eager receipts, independent reader state,
explicit Topic paging and cursors, access through every public path, a business
transaction that commits or rolls back with its notification, and live creation,
receipt, and access-revocation signals. `TestNotifyPolicyReadsTheBusinessTransaction`
also changes a Job's issuer and checks receipt authorization in that same
uncommitted transaction, exercising the policy binder.

Run the same integration cases on PostgreSQL, including two app replicas sharing
the broker:

```sh
./scripts/with-postgres.sh go test -C internal/apptest ./cmd -run '^TestNotify' -count=1
```

`TestNotifyCrossReplicaListen` requires `PDTEST_POSTGRES` and skips without it;
the script supplies a database or uses the one that variable already names.

### Reduce repeated work across live readers

Keep one generated NotificationServer per application namespace and share the
app's configured Watch. Listen supplies an opaque interest for each requested
topic and the authenticated reader. Applications continue using resource IDs
or arbitrary named topics; they do not construct broker subjects or enumerate
Holders. Tenant, topic and receipt authorization remain in your policy.

Generated publishers now put the notification's topic in its change metadata
and outbox row. Each replica interprets a delivered change once for all its
listeners. A custom Store.Change implementation must likewise interpret the
change without using a reader's context: it runs with a separate, bounded
context. Read decisions are still made for each stream.

For a deployment with data, regenerate and migrate it before starting other
servers or drainers built with this version -- `<app> migrate`, a `serve` with
`db.migrate: true`, or the deployment's own [migration files](server.md#migrations); its outbox has
new nullable routing and signal columns. See [routing live changes](../watch-routing.md) for the
adapter contract and the difference between local filtering and transport
routing.

For transport-level routing across replicas, follow the [NATS deployment
tutorial](nats.md), including Job completion, private receipts and reconnects.
