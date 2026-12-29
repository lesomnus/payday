# The page

payday's client half is one idea: **a read that goes through the framework is a
read the framework knows about.** So when a row changes, every place drawing
that row is told — and nothing anywhere declared that relationship.

```tsx
const { data } = useQuery(RobotService.method.list, { filters: [] })
```

That is the dependency. Not a key, not an invalidation rule, not a tag — calling
it *is* the declaration, because the answer says which rows it carried.

Everything below follows from that. This document is what you write and what you
get; for what the server does with the calls, read
[Permissions and the wall](permissions.md).

---

## 1. What `pd new` writes

`pd gen --ts` writes `gen/`. `pd new` writes the rest once — a Vite project
whose `src/` holds four TypeScript files, and only the last of them is yours:

| | |
| --- | --- |
| `gen/` | messages, service descriptors, `domains.ts`, one declaration per entity in `entities.ts`, which adds what is payday's to the ORM's in `entities.g.ts`, and `events.ts`, the registry of what the app's events hold |
| `src/client.ts` | `createClient` per service — for a script, or a one-off call |
| `src/store.ts` | the store and the queries a page reads through — §2 |
| `src/main.tsx` | the transport, the credential, the file client beside the transport (§9), and the `Provider` around the page — §2 |
| `src/session.tsx` | the same, signed in by a session cookie instead of holding a credential — §2 |
| `src/page.tsx` | yours |

`index.html`, `style.css`, `vite.config.ts` and `tsconfig.json` come with them,
and are a Vite project like any other. `npm run build` writes `ts/dist`, which
the app serves ([the page itself](server.md#the-page-itself)).

`client.ts` is short and stays short, because nothing is generated per service:
protobuf-es emits the descriptor beside the messages and Connect's
`createClient` takes a descriptor. Adding an entity is one line there.

**A page does not read through `client.ts`.** It reads through the store, which
is what makes a row it drew redraw when the row changes.

---

## 2. Opening the store

```ts
export async function open(transport: Transport, identity: string): Promise<App> {
	const at = { name: 'widget', identity }

	const store = Store.open(entities, { ...at, disk: await openDisk(entities, at) })
	void deleteOtherDisks(at)
	await store.hydrate()

	return { store, queries: new Queries(store, transport, entities) }
}
```

Two things in that are worth reading twice.

**The identity names what the caller may see, not the person.** What a caller
may see is the actor *and* the scope together, so the same person holding a
narrowed credential is a different store. Keyed on the person, the narrowed
session would draw the wide session's rows: nothing leaks either way, and the
screen is wrong.

It is passed in already made, because the two pages `pd new` writes come by it
differently. `main.tsx` holds its credential and digests it with `identityOf`.
`session.tsx` is signed in by a session cookie it cannot read — that is what
HttpOnly is for — so it asks the server instead: `GET /session` answers
`{ identity, id, tenantId }`, and `identity` is a digest of what the session
lets its caller see — who, in which tenant, narrowed how — made where the
session can be read. So a person's next sign-in is the same store as their
last, and a narrower one is another. The other two are who the session names,
which is what the page's first question about the person is asked with. See
[Putting a login in front of an app](signing-in.md#a-page-signed-in-by-cookie).

**Every call says which store it is for.** The query layer sends the identity
on every call it makes, in `payday-identity` (`IDENTITY_HEADER` in
`@lesomnus/payday/query`), and `auth/authsession` serves a call only as a
session that identity names; under any other it is `Unauthenticated`. A cookie
is every tab's, so this is what keeps a tab left holding one person's store
from reading the next person's rows into it, or sending what it kept as them.
`web.Cors` allows the header for a page on another origin.

**The disk is optional.** Delete it and everything still works — the store is
a store either way and lives as long as the tab does. What the mirror buys is
that a reload draws the page it had rather than a spinner for it. Once this
caller's mirror is open, every other caller's is deleted, and not waited on
([§5](#5-persistence)).

`open` is `pd new`'s `src/store.ts`.

`src/main.tsx` is what calls it. Both of the things above have to be settled
before React starts — which transport, and whose store — because rendering over
a store that has not hydrated is a spinner for something the tab already had:

```tsx
<Provider app={await open(transport, credential)}>
	<Page />
</Provider>
```

`@lesomnus/payday/react` is thirty lines over `Queries`. Vue or Svelte is the
same file, the same length — the reactive layer needs a **synchronous read**
and a subscription, and that is all of it.

---

## 3. Reading

```tsx
const { state, data, error, live } = useQuery(ThingService.method.list, { filters: [] })

if (data === undefined) return <p>{state === 'error' ? String(error) : '...'}</p>

return (
	<>
		{state === 'error' && <p>{String(error)}</p>}
		<Table rows={data.items} />
	</>
)
```

`state` is `'pending' | 'ok' | 'error'`, and `data` is the answer with **every
row in it read from the store** rather than from what arrived. That last part is
what makes one row shown in six places six views of one thing. `live` says
whether other people's writes are reaching it, and is
[below](#when-the-stream-ends).

Two components asking the same question share one call, one entry and one
stream. The key is the method and the request, so a request object rebuilt on
every render is still one query.

**A read that fails leaves `data` as it was.** A query is read again, after a
write for one, and when that read fails `state` is `'error'` and `error` says
why, while `data` is still the last answer, until a read succeeds. So ask for
`data` first and draw the failure beside it: a page that returns on
`state === 'error'` blanks a list it still holds. (A watched query whose server
is only away for a moment stays `'ok'`, with `live` false.)

### The watch comes with a filter

A query whose filters **each name a row by `ref`** opens the sibling `Watch`
behind it, for as long as anybody is asking. So a row somebody else changed arrives without
anything here polling, and without you writing a line:

```tsx
useQuery(ThingService.method.list, {
	filters: [{ ref: { key: { case: 'id', value: id } } }],
})
```

**A filterless list is not watched.** A watch says which rows it is about, and
one that says nothing is the whole table for as long as the stream is open, so
the server refuses it:

```
filters: a watch says which rows it is about; one that says nothing is the whole table, for as long as it is open
```

Opening it anyway would spend a call on a refusal nobody ever reads, so the
client does not open it. `{ filters: [] }` is the first page plus a re-read after every write **this**
client makes, which is what a page that shows only what it is itself changing
needs. A page that wants *other people's* writes live says which rows it is
about.

**Nor is a list over anything but rows.** A `Watch` is about the rows its
filters name, resolved when it opens, so a filter that names a tenant, an edge
or a field, which the `List` takes, is refused by the `Watch`:

```
filters[0]: a watch says which rows it is about by naming them
```

and so is one that names its row by `ref` and sets anything beside it — a
tenant, an edge, a map, a range bound — since the `List` reads that as one more
condition and the `Watch` would have read the `ref` alone (payday#494):

```
filters[0]: a watch takes a ref and nothing beside it, and this filter also sets tenant, which only a List applies
```

The client does not open either, for the reason above. It reads a filter as the
server does, by presence: `0`, `""` or `false` given on purpose is set, a field
left `undefined` is not, and a map is set when it holds something — whether the
request is an init object or a message `create` made. Such a list is current
by the re-reads after this client's own writes; a page that wants other
people's writes live lists the rows it is about by `ref`
([what a watch takes](schema.md#6-watch--the-page-kept-current)).

| | |
| --- | --- |
| `{ watch: false }` | no stream, for a filtered query that does not want one |
| `{ watch: true }` | insists on one, for a service whose `Watch` takes the whole table |
| `{ every: 5000 }` | reads it again on a timer: [below](#reading-it-again-on-a-timer) |

A watch says a row is gone by naming it with nothing attached: the item carries
the identifier and no value. There are no tombstones, and a row that left the
filter and a row that was erased are the same thing to a client watching a
filter. What the stream says of a row is in the schema guide, under
[`watch:`](schema.md#6-watch--the-page-kept-current). Whether it can miss a
change while it is open is the deployment's to say: without an outbox it can, and
the page holds the old row until something reads it again
([what an open stream is promised](../watch-routing.md#what-an-open-stream-is-promised)).

### When the stream ends

Streams end: a deploy, a broker restarting, a proxy that closes what is idle. A
watched query then asks again for as long as anybody is drawing it, by running
the query again: the list is read and the `Watch` is opened, with its snapshot,
so whatever changed while it was closed is on the screen too. The answer it had
stays there meanwhile.

How soon is the rule of [`watch --retry`](commands.md#watch-and-what-an-ending-means): a quarter of a
second, then twice as long each time and at most eight seconds, less a random
part of up to half of it so that every page does not come back at once. It
starts over once a stream delivers something or stays open for five seconds.

| the stream ended with | |
| --- | --- |
| nothing, or any code not below | it is asked for again |
| a refusal that [says how long to wait](errors.md#5-why-when-the-code-is-not-enough) | again, that much later |
| `FELL_BEHIND` | again at once; when it happens a second time in a row, by the waits above |
| `Unauthenticated` | again once, since the transport may have a newer credential by now, and then when another call through the same `Queries` is answered |
| `InvalidArgument`, `NotFound`, `PermissionDenied`, `FailedPrecondition` | not again, until the query is drawn anew or `queries.forget()` is called: the same words get the same refusal |
| `Unimplemented`, which is a deployment with no broker | not again, until the query is drawn anew |

A read of a watched query that fails is asked again by the same rule, the first
one included; `state` is `error` until it is answered, unless the query was live
and the server is only away, when `state` stays as it was. A browser that says it
is offline is not asked on a timer: the query waits for `online`, or for another
call to be answered.

**Nothing tells the client that somebody signed in.** The credential is the
transport's, or the browser's cookie. A page that signs in again for the same
store and makes no call through `queries` afterwards says so with
`queries.forget()`, which reads everything again; one that opens a new store, as
`pd new`'s `session.tsx` does, has nothing to do.

`live` is what to draw from:

| `live` | |
| --- | --- |
| `true` | the stream is open, and the server has answered on it |
| `false` | it should be, and is not: `data` is as of when it was last read |
| `undefined` | nothing is wrong. The query is not watched — a filterless list, one over anything but rows, `{ watch: false }`, no broker — or its first stream has not answered yet |

```tsx
{live === false && <p>Not up to date. Reconnecting…</p>}
```

So compare with `false`; `!live` is also true of a list that was never watched.

### Reading it again on a timer

A list that is not watched does not hear of a row somebody else added, and
neither does a watched one: a row that did not exist when the stream opened is
none of the rows it is about. Where a page has to show one, it polls:

```tsx
useQuery(ThingService.method.list, { filters: [] }, { every: 5000 })
```

That is a read 5 seconds after the last answer, whatever the read was made for,
so a slow server is asked one at a time. A read that fails leaves `data` as it
was with `error` beside it, and the next is made as usual, later where the
refusal says how long to wait. Nothing is read while the page is hidden, and
once when it is shown again: at once, or, where a refusal said how long to wait
and that is not over, when the next read was due anyway.

Components drawing one query share its reads: the shortest interval among them
is the one, and it goes when the component that asked for it does. Outside
React it is what a subscriber says: `queries.subscribe(entry.key, cb, { every })`.

It is polling, a call per interval for each query and each page open, and what
it shows is up to an interval old.

### Reading a row somebody else fetched

```tsx
import { Tenant } from '../gen/entities.js'
import type { Tenant as TenantMsg } from '../gen/app/payday/tenant_pb.js'

const tenant = useRow<TenantMsg>(Tenant.typeName, thing.tenant?.id)
```

Two imports for one name, because they are two different things: the entity
declaration in `gen/entities.ts` is a *value* carrying `typeName`, and the
message is a *type* in the `_pb` file. Importing either one alone does not
compile.

A list that did not ask for the tenant answers with its identifier and nothing
else. This reads the row a `Get` elsewhere on the page already put in the store
— one copy, two components, nothing joining them up.

What one query did not ask for, it leaves alone. A list that selects only
`alias` writes the alias of each row and nothing else of it, so the name another
component is drawing stays; a field a query did ask for and was answered without
— an edge the server cleared, a moment that is null — is cleared.

`undefined` means nothing has it, which is the cue to go and ask.

A page with no component to draw in reads the same from the store.
`store.get(Robot.typeName, id)` is the message, and `store.row(Robot.typeName, id)`
is the row as it is held: every field under its own name, `bytes` as hex, and an
edge as the key of the row it names, so `row.tenant` is what
`store.row(Tenant.typeName, row.tenant)` takes.

### Naming a row, and writing a patch

`@lesomnus/payday/orm` has what follows from a declaration and a row, so that a
page does not write a reference or a version by hand:

```ts
import { patchOf, refOf } from '@lesomnus/payday/orm'

refOf(Robot, robot) // { key: { case: 'id', value: robot.id } }, a RobotRef
patchOf(Robot, RobotPatchRequestSchema, robot, { alias: 'arm-02' }, { clear: ['cell'] })
```

`patchOf` names the row, sets the fields it is given, clears the ones in `clear`,
and requires the version `robot` was read at; a row read without one is refused
here. `keyOf`, `refsOf`, `picks`, `versioned` and `uuid` are beside them, and
`Patch` itself is one of the [general writes](server.md#4-the-interceptors) a server closes to
callers unless it says otherwise.

### A list that grows

`useQuery` over a `List` is one page of it. `useList` is as many as were asked
for, in one list:

```tsx
const { items, pending, error, more, retry } =
	useList(ThingService.method.list, { filters: [], size: 50 })

return (
	<>
		<Table rows={items} />
		{error !== undefined && <p>{String(error)} {retry && <button onClick={retry}>Again</button>}</p>}
		{pending && <p>…</p>}
		{more && <button onClick={more}>More</button>}
	</>
)
```

`more` is there when there is a page to ask for, and `retry` when one failed; it
reads what failed and nothing else, and `items` keeps the rows of the others
either way. Each page is a query as `useQuery` makes one, with the same store
under it and the same re-read after a write. A write can move where a page ends,
and the pages after it are then found again from there, with their old rows on
the screen until they are. A row on two pages is drawn once.

Another request is another list, and starts from its first page. There is no
"back" and no page number. Many pages are many queries, and each is read again
after every write to that entity, so a list somebody scrolls for long wants a
filter.

### All of a list, once

An export, a sum, a check over every row: something that
needs the whole of a list and draws none of it. `all` follows the cursors:

```ts
import { all } from '@lesomnus/payday/page'

const client = createClient(ThingService, transport)
for await (const thing of all(client.list, { filters: [] }, { signal, max: 10_000 })) {
	write(thing)
}
```

It has the contract of [the Go one](paging.md): a page is asked for when the
one before is used up, an empty page with a `next` is followed, and a cursor
that comes back is an error. `max` throws at one row more, since a list cut
short reads as a whole one. The other options are Connect's, for each call.

**A page that draws a list wants `useQuery` or `useList`, not this.** What `all` reads goes
into no store, so nothing redraws when a row of it changes, and it takes a
client's method, so a page with no store can use it.

### An identifier on the screen

A row carries its identifier as sixteen bytes. `pdid.text(bytes)` writes any of
them, `pdid.bytes(string)` reads what somebody typed or a URL held, and
`pdid.equal(a, b)` compares two, all from `@lesomnus/payday/pdid`. None of them
throws. `pdid.from` and `pdid.parse` do, for a UUID this app does not mint, and
a table meets those: the actor of a trail line can be the zero identifier. What
is absent is written as `''`, and equals nothing, another absent one included.

---

## 4. Writing

```tsx
const add = useCall(ThingService.method.add)

add.call({ tenant: { key: { case: 'id', value: tenantId } }, alias })
	.then(() => setAlias(''))
	.catch(() => {})
```

What happens next is not written down anywhere:

- **The answer is a row**, so it goes into the store and every place showing
  that row is right at once — with no round trip.
- **The lists over that entity are read again**, because a create can change
  what belongs in one and only the server knows which. Only the lists that are
  being drawn; an idle query re-reads when something draws it again.
- **An `Erase` answers `{ erased: bool }`** — whether this call was the one that
  erased — and never says *what* it erased, so the subject is read from the
  *request*. The row it named leaves every answer drawing it, a `Get` included, as
  soon as the `Erase` is answered. Named by an alias or a slug, it is the one row
  held here under that name. When there is none, or more than one, or the answer is
  `erased: false`, nothing here can say which row it was: no row is taken away, and
  every query being drawn that has a row of that entity is read again, a `Get`
  included.

### A run of writes

The lists are re-read rather than judged here because judging means evaluating
the server's filter and the server's order over a partial copy, which goes
confidently wrong at a page boundary. [client.md §3](../client.md#3-the-client-is-a-replica)
works that through.

For a run of writes that ends in one read you own:

```ts
await add.call(a, { revalidate: false })
await add.call(b, { revalidate: false })
await add.call(c)
```

The last call is then the only read, and it is yours: with `revalidate: false`
nothing else will make one. The answers still land in the store — that is not
the part being turned off.

### Saying why

A write may say why it is made, and the trail keeps what it said on every line
the write leaves (`Audit.reason`; see
[the server guide](server.md#why-a-write-was-made)). Say it in `reason`, to
`call` or to `send` (from `@lesomnus/payday` 0.1.9):

```ts
await queries.call(RobotService.method.erase, { key: { case: 'id', value: id } }, { reason: 'decommissioned after the flood' })
await queries.send(RobotService.method.add, { id, tenant, alias }, { reason: '10월 정기 점검' })
await add.call(req, { reason }) // useCall takes the same options
```

It goes in the `payday-reason-bin` header (`REASON_HEADER`), a `-bin` key, so
its value is base64 on the wire and any text, in any language, is what arrives;
`web.Cors` allows it for a page on another origin. Only the write says it: the
lists read again after it, and the `Get` that asks whether a resent `Add`
already landed, say nothing.

- **Trimmed, or nothing.** Surrounding space is not kept, and a reason that is
  only space is no reason: no header, and nothing kept with the write.
- **Kept whole, or refused before anything happens.** The server refuses a
  reason longer than 1024 bytes of UTF-8 (`MAX_REASON`) or one that is not
  text, and keeps none of a write that said one. So does the page, first:
  `call` rejects with a `ConnectError` of `invalid_argument` and sends nothing,
  and `send` rejects the same way and keeps nothing. Not text, in a page, is a
  string with half of a character in it, a lone surrogate, which an encoder
  would otherwise send as `�`.
- **A kept write says it on every attempt.** `send` keeps the reason with the
  write, beside who it was made as, so it is what the server is told however
  many times the write is sent, after a reload and by a later deploy of the
  page. `Write.reason` is what a waiting or a refused write said, for a page to
  show beside it.

A call the query layer does not make -- a download, which is the call that
*has* to say what it is for -- goes through a Connect client on the same
transport, with the header written out:

```ts
import { createClient, encodeBinaryHeader } from '@connectrpc/connect'
import { IDENTITY_HEADER, REASON_HEADER } from '@lesomnus/payday/query'

const exports = createClient(ExportService, queries.raw)
await exports.download(req, {
	headers: { [IDENTITY_HEADER]: store.identity, [REASON_HEADER]: encodeBinaryHeader('the auditor asked for October') },
})
```

A page signed in by cookie sends `IDENTITY_HEADER` beside it, as the query
layer does on every call. The answer does not go into the store, which learns
of a write as it learns of anybody's: its watch, or the next read. A reason the
server cannot keep refuses the call with `invalid_argument` here too, and
nothing is written.

### Without a connection

`call` fails when there is nobody to answer. A write that has to survive that,
such as a count taken in a basement, goes through `send`:

```ts
const id = pdid.newId(RobotDomain).bytes
await queries.send(RobotService.method.add, { id, tenant, alias })
```

It resolves once the write is **kept**, in the store's mirror, before anything
is sent. After that it is tried, and what happens depends on the answer:

- **Answered:** it lands the way a call does.
- **Nobody answered** (no network, or no server behind the proxy): it waits,
  and every write made after it waits behind it, so they arrive in the order
  they were made.
- **Told to wait** (the rate limit's refusal, which says how long): it waits, and
  so does everything behind it, and the queue is sent again when the wait is
  over. A queue sent all at once, when the network is back, is what meets a rate
  limit. The wait is kept with the queue, so it holds in every tab on the store
  and across a reload, and not for another store's queue.
- **Refused:** it stays, with the error a `call` would have thrown, details
  included, so `pderr` reads it as it reads any other refusal.

What is waiting is sent again whenever anything answers, because a read that
came back means the connection came back. For other moments, such as the
browser's `online` event, call `queries.flush()`.

```tsx
function Waiting() {
	const { queries } = useApp()
	const writes = useWrites()

	return writes.map((w) => (
		<li key={w.id}>
			{w.name} — {w.state === 'refused' ? w.error?.rawMessage : 'waiting'}
			{w.state === 'refused' && <button onClick={() => queries.dismiss(w.id)}>dismiss</button>}
		</li>
	))
}
```

A waiting write is drawn **as a write**, not as the row it will make. Guessing
that row is the optimistic update [§6](#6-what-is-not-here) says this does not
have, for the same reason.

Six things are worth knowing before relying on it:

- **A write may arrive twice.** An answer can be lost on the way back, and the
  write is then sent again, so queue writes that mean the same thing twice. An
  `Add` with an identifier minted here is the case payday knows: the second one
  is refused `AlreadyExists`, and the queue reads the row by that identifier
  instead. An `AddMany` whose every item carries one is that many of them, read
  back a row at a time; one with an item that does not is a refusal that
  stands. An `Erase` is the same write by nature. A `Patch` that names the
  version it read is refused the second time, which is correct about the row
  and misleading about the write.
- **Whether the server takes that identifier is your app's call.** `pd.Minter()`
  keeps an identifier of the right domain. A minter of your own may refuse it,
  and the queued `Add` is then a refused write. Or it may replace it, and then a
  lost answer's second `Add` makes a second row. Keeping what the page mints in
  step with what your minter accepts is your app's job too
  ([the generation contract §5](../schema.md#5-identifiers)).
- **It is sent as the caller its store is for.** The transport carries whoever
  it carries when the write goes, and with a cookie that is whoever signed in
  last, in any tab. The write says whose store it is from, as every call does,
  and `auth/authsession` refuses it under any other session. Refused
  `Unauthenticated` — somebody else's session, or one that idled out while the
  page was offline — it **waits**, and goes once its caller signs in again: the
  same person with the same grant is the same store. Signing out is what lets
  the writes go: `store.forget()`, in **every** page holding the store, which
  `pd new`'s `session.tsx` says over a `BroadcastChannel`, and then
  `store.close()` ([§5](#5-persistence)). A forgotten store keeps nothing more
  and sends nothing. Read `queries.writes()` before signing out if losing them
  matters.
- **A secret is not kept.** A write that sets a field declared
  `(payday.field).secret` is refused by `send` before anything is stored, because
  waiting would keep the secret on disk in the clear -- and so is an `AddMany`
  one of whose items does, and any `Apply` to an entity that declares one: a
  patch says what it writes in terms only the server reads. Send it with
  `call`. A secret in an RPC of your own, such as a password, is not visible
  here, so keep those out of `send` yourself.
- **One tab sends.** Two tabs on one store both hold its queue. The one sending
  takes a Web Lock and re-reads the queue from the mirror first, so a write is
  sent once, and a wait one tab was told of is every tab's. A tab that tried
  during the wait sends the queue when it is over, also when the tab that was
  told has closed.
- **A service no entity answers** has to be named:
  `new Queries(store, transport, entities, { services: [ReportService] })`.
  Otherwise a write to it kept by an earlier page waits until this page sends
  through that service itself.

---

## 5. Persistence

```ts
disk: await openDisk(entities, at, { keep: 7 * 24 * 60 * 60 * 1000 })
```

**Memory is the truth and the disk is a mirror.** The query layer mirrors its
own answers there too, under the same identity and beside the rows, so a
reopened page draws the list it had on the first frame instead of a spinner for
it. Why it is that way round, why rows alone would not be enough, and why the
expiry clock runs from this side's write are
[client.md §3](../client.md#3-the-client-is-a-replica).

`keep` is a week by default, counted from when this side last wrote the row, and
`Infinity` turns expiry off.

**Everybody else's mirror goes.** A mirror is swept only when its own caller
hydrates it, so one whose caller has left the browser to somebody else would
keep their rows, answers and unsent writes for as long as the browser keeps the
database. `deleteOtherDisks(at)` deletes every mirror of the app but `at`'s: a
page asks for it once the caller's own is open, and does not wait on it. Where
the store is named by its credential (`identityOf`), a new credential of the same
person is another caller, and the writes they had not sent go too --

```ts
const store = Store.open(entities, { ...at, disk: await openDisk(entities, at) })
void deleteOtherDisks(at)
await store.hydrate()
```

**Signing out forgets, then closes.** `store.forget()` drops the caller's rows,
answers and waiting writes at once, and the mirror's copy of them once the
writes queued for it ahead of the forget have gone. `store.close()` closes the
mirror only after that, so neither has to be awaited for the mirror to be left
empty -- and a row written after `close()` stays in memory. Each answers a
promise: `forget()` for when the mirror is cleared, and `close()` for when it
is closed. `close()` rejects when the forget before it did not reach the disk,
and closes the mirror all the same; so a page that would tell the person awaits
it, as `pd new`'s `session.tsx` does:

```ts
void store.forget()
await store.close() // rejects if the mirror still holds what was forgotten
```

A mirror another page deleted counts as forgotten. One another page moved to a
later version does not, since it is still on the disk. A row that did not
reach the mirror is `flushed()`'s to say, and not `close()`'s.

A page lets go of its mirror when another page deletes it or moves it to
a later version, so neither waits on a tab somebody left open. Of a tab that
holds on all the same, the sweep leaves the mirror for next time, and
`openDisk` fails saying another page holds it, rather than waiting for as long
as that tab is open.

The schema stamp is a digest of each entity's key, version and edges, and of its
fields' numbers, names and types, so nobody has to remember to bump a version:
change the schema and the mirror is discarded.

The databases are `payday/<name>:<identity>`, and `payday-queue/<name>:<identity>`
for a `DeviceQueue`, each half escaped as `encodeURIComponent` does it.

---

## 6. What is not here

**No client-side query language.** The filters are the ones the schema declared
in `list.by` and `list.range`, checked at generation. A filter the server
cannot answer is not something to find out in a browser.

A list is watched only when every filter names its row by `ref` and sets
nothing beside it, since that is what a generated `Watch` takes; any other list
is current by the re-reads a write of this client's makes. What a filter sets
is read by each field's presence, so one `create` made and an init object are
read alike: a bound of `0n` is a bound.

**No optimistic update API.** The answer to a write *is* the row, so the store
has the truth about as fast as an optimistic guess would have had a guess —
without a rollback path to get wrong.

**No cache keys, no invalidation rules, no tags.** A read declares itself by
being made.

**No entity-specific generated code.** `gen/entities.ts` is declarations only —
the normalizing, reconciling and watch-applying is one runtime that reads those
with the protobuf descriptors. What the ORM's schema says of an entity — its key,
version, edges and contract — is written by `protoc-gen-orm-ts` in
`gen/entities.g.ts`; `entities.ts` adds the domain, the alias and the secrets,
and is the one a page imports.

---

## 7. The other transports

The same page runs against three things and cannot tell which:

| | |
| --- | --- |
| a server | Connect / gRPC-Web over HTTP — `web.New` serves it |
| the sandbox | the whole app compiled to wasm, in the page, over `grpc-dgram` |
| a test | a fake `Transport` — which is how payday's own React binding is tested |

The transport is the only line that differs. Nothing above `store.ts` knows
which one it got, and that is what makes the sandbox worth having rather than a
demo that drifts.

Use the sandbox instance's `reachable` switch to test a disconnected page:

```ts
box.reachable = false
// Calls through box.transport now fail with Connect Code.Unavailable.
// Pending unary calls and existing streams also end with Unavailable.
box.reachable = true
// New calls reach the same running server and its existing database.
```

The transport object stays the same, so clients already created from it see the
switch too. An interrupted stream must be opened again after reconnection, which
a watched query does by itself and a stream the page opened does not;
setting `reachable` does not replay calls. For a shop-floor workflow, turn it
off, capture records into the application's offline queue, then turn it on and
exercise the normal queue retry path. For a live screen, watch `live` turn
`false` and, [a wait later](#when-the-stream-ends), `true` again. An in-flight
write has the same uncertain outcome as a real disconnect: the server may have
committed before its answer was lost.

Caller cancellation still reports cancellation and ordinary server refusals
keep their codes. `box.close()` stops the server permanently; reachability
cannot reopen a closed instance. The switch applies to `box.transport` and
`box.dev`, not to a separate connection an application opens directly from `box.sock`, and to
this tab alone: with the tabs sharing a server, the others keep calling.

A server of the tab's own that stops on its own — a panic, a `log.Fatal` after
it was up — is `state.connected: false` with the reason in `state.error`, told
to `watch`, and its calls fail `Unavailable`. Nothing starts it again but
`box.reset()`.

### Calling it as somebody

`box.transport` is handed over built, so it has no `interceptors` option for
the header that says who is calling. `withHeaders` puts one on every call,
unary and stream (`@lesomnus/payday` from 0.2.0):

```ts
import { withHeaders } from '@lesomnus/payday/sandbox'

const c = app(withHeaders(box.transport, { authorization: `Plain ${who}` }))
```

It dials nothing, so a page that changes who it calls as wraps `box.transport`
again. It takes any Connect transport, not only the sandbox's.

### The two doors of a sandbox

A sandbox's server is reached by two doors, which lead to the same rows, credential,
gate and policy:

| | |
| --- | --- |
| `box.transport` | what your real server serves. `Patch` and `Apply` are closed, [as they are there](server.md#why-patch-and-apply-are-closed-at-the-transport) |
| `box.dev` | the same with those two open. A verb [the schema closes](server.md#a-verb-only-your-own-operations-call) stays closed |

```ts
const setup = app(withHeaders(box.dev, { authorization: `Plain ${who}` }))
await setup.robot.patch({ ref, alias: 'arm-02', dateUpdated })
```

`dev` is for [the panel](#8-the-panel) and for putting rows in a state you want to
look at. No real server has it, so a screen that calls it works in the sandbox and
nowhere else. It connects at its first call, in any tab, and `reachable`, a reset and
a change of the tab running the server cut it with the other.

The doors are made in `wasm/main.go`, and `pd sandbox init` writes both. On a
server with no `dev` door a call on `box.dev` fails `Unavailable` and says there is
none.

### Two people at once: one server for every tab

A sandbox is a server per tab, so two tabs are two apps that know nothing of
each other, and a reload starts from the seed again. To try the app as two
people — a row one writes appearing in the other's list — and to find what you
wrote still there tomorrow, share one:

```ts
const box = await start({ server, mode: 'shared' })
```

In an app `pd sandbox init` wrote, that is `VITE_PAYDAY_SANDBOX=shared` in
`ts/.env.development.local`, read in `src/sandbox.ts`; `tab` there is a server
per tab again, and taking the line out is the page against a real server
([below](#what-the-sandbox-needs-checked)). The module is the same build
either way, so switching is a restart of `npm run dev` and not a rebuild. Each tab says who it is calling as the way it always did, by
wrapping `box.transport`, and the server answers each as itself.

The database is kept in the browser — the origin's private file system — so
closing every tab and coming back finds what was written. One tab runs the
server and the others reach it through that tab. When that tab closes or
reloads — or the browser discards it for being in the background — another
takes over on the same data, and to the page that is a disconnection: calls and
streams in flight end `Unavailable`, and nothing is resent by the sandbox.
`box.state` says where the tab stands, and `box.watch` is told each change:

```ts
box.watch((s) => {
	// s.role: 'leader' | 'follower' | 'solo'; s.connected; s.generation; s.error
	if (s.generation !== seen) { seen = s.generation; dropWhatWasKept() }
	if (s.connected) void queries.flush()
})
```

To start the data again — the seed and nothing else — call `reset()` from any
tab:

```ts
await box.reset()   // every tab: a disconnection, then a new generation
```

It rejects, with why, in the tab that asked when a server fails before it is
done — the new generation's not starting, or the next start after it — and
calling it again asks again. What it starts again
is the server's database and files. The module kept in the Cache API stays, and
so does the page's IndexedDB mirror unless it is opened with the generation in
its identity.

`generation` changing means the data is not the data any more: a reset, or a
module rebuilt since the data was made, which starts afresh on its own because
there is no migration in a page. A change of leader does not change it. A page
that kept anything about the data locally drops it; the `sandbox.ts`
`pd sandbox init` writes starts the page again at its root. `box.sock` is there only in the tab
running the server. Sharing needs a secure context (`localhost` or `https://`);
a page reached at `http://192.168.x.x:5173` runs a server of its own, in
memory, and says so once on the console -- and the page `pd new` writes does not
open there, since naming its local store takes `crypto.subtle`, which such a
page does not have. See
[client.md §2](../client.md#what-a-shared-sandbox-keeps) for what is kept,
where, and how a server is told.

The sandbox is not written by `pd new` — it makes `grpc-dgram` a direct
requirement of your app, which a backend-only one should not acquire by
scaffolding. Ask for it when you want it:

```sh
$ go tool pd sandbox init .
```

Then, served with `VITE_PAYDAY_SANDBOX` set, the page `pd new` wrote runs on
it behind payday's loading screen and overlay
([below](#a-loading-screen-and-an-overlay-ready-made)), and a reload is a fresh
server: new instance, new database, nothing left over, and no backend to start
— unless the tabs share one, above. See [client.md §2](../client.md#2-the-whole-app-in-a-page)
for what it needs from the page, and run `pd doctor` — the five ways it goes
wrong all fail without naming their cause.

### Do these two things while you are there

The module is tens of megabytes — payday's own is 68 — and both of these are
about that one fact. The page `pd sandbox init` writes has payday draw both
([below](#a-loading-screen-and-an-overlay-ready-made)); a page that starts the
sandbox itself passes them:

```ts
import { server } from './sandbox-server.js'

const box = await start({
	server,
	onProgress: (v) => setGot(v),   // { loaded, total, from, keeping }
	onBoot: (v) => setStep(v),      // loading, compiling, starting, waiting, retrying, ready
})
```

`sandbox-server.ts` says which server that is: its name, its worker and its
module ([client.md](../client.md#what-the-page-needs-from-the-app)). A page of two
apps has two ([there](../client.md#two-servers-on-one-page)).

**Keep it, which is on by default.** The browser's own HTTP cache will not hold
an entry this size — a cache backend drops any single one over a fraction of the
whole cache — so without this every reload downloads the module again, and
nothing says so: the dev server answers `304` to a conditional request all day
and the browser never sends one. payday keeps it in the Cache API instead and
revalidates by hand, so a rebuild is still picked up. `cache: false` turns it
off, and there is no good reason to.

**Draw the progress.** A page that says only "starting" for eight seconds is
indistinguishable from a page that has hung, and this is the whole of a first
visit. Three of the four fields are worth putting on the screen:

- `loaded` / `total`, with `total: 0` meaning the length is not knowable, which
  is a state a bar needs rather than a number to substitute for;
- `from`, because reading 68 MB off a disk fills a bar exactly like downloading
  it does, and somebody watching that on a reload concludes the caching is
  broken;
- `keeping: false`, which means the next reload does all of it again. It has one
  ordinary cause and the page is the only thing that can say it: the Cache API
  needs a secure context, so a container's dev server reached from the host at
  `http://172.17.0.2:5173` — by address rather than through a forwarded port —
  has nowhere to keep anything.

**Draw what comes after the bytes.** The bar is full, or never fills — `total`
is 0 for the `.br` a static host serves — and the server still has to start:
the compiler finishes, a worker starts, the program seeds an empty database.
`onBoot` says each step, from the moment `start` is called, so the page can say
`compiling`, `starting`, or in `shared` `waiting` for another tab's server, and
show `retrying` with its `error` rather than a spinner. `ready` means a call
made now is answered; there is no need to make one to find out. In `shared` the
same steps come again mid-session, when the tab running the server goes and
this one takes over — which is also when `onProgress` is told again.

**Raise `readyTimeoutMs` for a large seed.** Starting is held to ten seconds,
and the seed is in them: the program seeds before it serves. A first visit that
fails with `no globalThis.drpcServe after 10000 ms` while a reload on the kept
database starts fine is this.

**Pass a `signal` from an effect.** React runs an effect twice under
StrictMode; aborting the first run's start rejects it with the reason and takes
its worker and, in `shared`, its locks with it, so the second run's start is a
first one. Once `start` has answered it is `close()` that stops it — see
[client.md §2](../client.md#saying-how-far-along-it-is-and-not-fetching-it-twice).

`internal/apptest/ts/src/devtools-page.tsx` in this repository draws the bytes,
in about forty lines. Or let payday draw all of it, below.

### A loading screen and an overlay, ready-made

`@lesomnus/payday/react/sandbox` draws what the two sections above describe:
a screen for the wait before there is a server, and a corner of the running
app with the sandbox's controls in it. It is in three layers, so an app with
its own design takes the part it wants:

| | |
| --- | --- |
| `useSandboxStart(opts)` | calls `start` and answers the phase: `{ boot, load, startupLog, retried, sandbox, error, retry }` |
| `useSandboxState(box)` | `box.state`, kept current through `watch` |
| `useSandboxReset(box)` | `{ reset, pending, error }`: one reset at a time, and a failure kept rather than thrown |
| `<SandboxScreen opts children>` | the wait, drawn with the first hook; then `children(box, phase)` |
| `<SandboxOverlay sandbox boot? corner? onGeneration?>` | the toggle and its panel |

The loading screen, overlay and [Devtools](#8-the-panel) use open shadow
roots by default. They need matching versions of `react` and `react-dom`.
The loading screen and the overlay follow the viewer's light or dark theme;
Devtools is always dark. The app returned by `SandboxScreen` stays in the page
DOM and keeps its own styles. React context crosses the boundary, so the panel
can use the same Provider.

Page selectors cannot style internal elements, including their `className`.
Use the existing `style` prop for inline adjustments. Ancestor layout and
inherited CSS custom properties can still affect a shadow tree.

For DOM tests, find the host by its `data-payday` value (`loading`, `overlay`
or `devtools`) and query its `shadowRoot`. While a control has focus,
`document.activeElement` is the host and `host.shadowRoot.activeElement` is
the control. Playwright role locators work directly.

Wire it outside everything else, because nothing else can exist before the
transport does, and behind the app's own switch, so that a build for a real
server imports none of it. In an app `pd new` and `pd sandbox init` wrote it is
wired already: `ts/src/sandbox-page.tsx` renders the screen and the overlay, and
`main.tsx` reaches the app through it on one line:

```tsx
// main.tsx: how the page reaches the app -- `direct` is the server at VITE_ADDR
const backend: Promise<Backend> = import.meta.env.VITE_PAYDAY_SANDBOX ? import('./sandbox-page.js').then((m) => m.sandboxed()) : Promise.resolve(direct)
```

`sandboxed()` starts the sandbox behind `SandboxScreen`, in a React root of its
own beside the page's, and answers the four things a page on it has that a
page against a server does not: `box.transport`, calling as whoever signed in;
`box.assets` for the file client; the store's name with the generation in
it; and [the panel](#8-the-panel), writing over `box.dev`, which `main.tsx` draws
inside its `Provider`. The screen covers the window until there is a server, so
the page renders as it does against one. `main.tsx` is replaced only when it is still what
`pd new` wrote; otherwise `pd sandbox init` prints the line. Write
`import.meta.env.VITE_PAYDAY_SANDBOX` and not `import.meta.env['…']`: Vite
replaces the property and not the index, and a branch on an index is one the
build cannot drop — a page for a real server would carry the 90 kB chunk.

A page of its own wires the same components the same way:

```tsx
import { server } from './sandbox-server.js'

if (import.meta.env.VITE_PAYDAY_SANDBOX) {
	const { SandboxOverlay, SandboxScreen } = await import('@lesomnus/payday/react/sandbox')
	const opts = { server }

	root.render(
		<SandboxScreen opts={opts}>
			{(box, phase) => (
				<>
					<App transport={box.transport} />
					<SandboxOverlay sandbox={box} boot={phase.boot} />
				</>
			)}
		</SandboxScreen>,
	)
} else {
	root.render(<App transport={createConnectTransport({ baseUrl: ADDR })} />)
}
```

**We recommend mounting [Devtools](#8-the-panel) in sandbox builds**, as the page
`pd sandbox init` wires does. In a page of your own, put it
inside the app’s Payday `Provider`, alongside the page. If the sandbox screen
and overlay use a separate React root, keep Devtools in the root that owns
the store. Open the **payday** handle at the bottom to compare the current
caller’s RPC results with the client cache. The **Sandbox** toggle in the
corner controls connectivity and reset.

**The screen** says which step the start is at: the module being read — and
whether it is downloading or coming from the last visit, with a bar when the
length is known and a count when it is not — compiling, starting the server,
which on a first visit includes the seed, waiting for another tab's server, a
retry with its reason, and a start that failed, with its cause and a Retry
button that starts again in the same page. A tab that waits for another tab's
server draws no download, because it does none. `keeping: false` gets its line,
about the secure context. Once `start` answers it renders `children`, and a
later step — another tab taking over, a reset — leaves the app where it is: that
is the overlay's to say.

**The options are read once per attempt**, on mount and on each Retry, and not
compared: they are a new object every render, and a start is a server and a
seed. To start with other options, call `retry()` from the hook, or remount
with a `key`. Under StrictMode the first start is abandoned with `signal` and
never becomes a second server; unmounting the screen closes the sandbox it
started. `onBoot`, `onProgress`, `onStartupLog` and `signal` given in `opts` are
told too, beside the hook's own.

**The overlay** renders nothing at all for `sandbox={undefined}`; there is no
sandbox flag to check, and a page against a real server has no sandbox to
hand it. Open, it says where the data is — this tab's memory when
`state.role` is `solo`, the browser's storage shared by the origin's tabs when
it is `leader` or `follower` — whether the tab is connected and who runs the
server, a server that stopped (`state.error`), and a start in the middle of the
session when given `boot`. Its toggle sits in the top right unless `corner`
says otherwise: the bottom edge is Devtools' handle and sheet, and the right
edge its bytes view only when that is open.

- **Simulate offline** is `box.reachable`, and it is labelled as **this tab
  only**, because it is: the other tabs keep calling, through this one if it
  runs the server.
- **Reset sandbox** asks first, and says what is erased: the server's database
  and files, for every tab of the origin that shares the sandbox — or this
  tab's own, for `solo`. The cached module stays, and so does anything the page
  keeps itself, such as an IndexedDB mirror. Cancel changes nothing. While the
  reset is in flight the button does nothing more; a failure shows its cause and
  a Try again.

What a page does with **a new generation** is its own: `onGeneration` is told
it, from a reset in any tab or a rebuilt module, and not the generation the page
started on, and `box.watch` is told it whether or not the overlay is mounted.
The template's is `follow` in `sandbox.ts`, and it is the one place that acts
on it: the page starts again **at its root**, `import.meta.env.BASE_URL`.
Not `location.reload()`, which drops every cache and keeps the URL — and a URL
can name a row, a detail page at `/things/<id>`, that the new generation does
not have. A page arriving cold at such a URL meets what it meets against a
server for a deleted row, `NotFound`, and says so.

Every string is in `labels`, one prop per component, typed, with a function
where a value goes into it; `defaultScreenLabels` and `defaultOverlayLabels` are
the English:

```tsx
<SandboxOverlay sandbox={box} labels={{ reset: t('sandbox.reset'), confirmBody: (shared) => t(shared ? 'sandbox.all' : 'sandbox.one') }} />
```

The overlay and the dialog are fixed-positioned, so they take no space from the
app and opening one moves nothing; an ancestor with a `transform` makes
`fixed` relative to it, so mount them outside one. Keyboard: the toggle is a
button, Escape in the panel closes it and returns to the toggle, Escape in the
dialog is its Cancel and returns to the Reset button, and the
dialog keeps focus until it is answered. `internal/apptest/ts/src/ui-page.tsx`
in this repository is a page wired this way.

### What the sandbox needs, checked

Everything a sandbox asks of the browser, the server of the page and the app,
in one list to go down; each item links to where it is explained.

**Which one.** `VITE_PAYDAY_SANDBOX`, read when the page is built or served,
is one variable for both questions:

| | the page reaches | the data |
| --- | --- | --- |
| unset, or empty | the server at `VITE_ADDR`, as `pd new` wrote it | the server's |
| `shared` | one server in the page for every tab of the origin | kept in the browser until a reset or a rebuilt module |
| `tab`, or any other value | a server of each tab's own | in memory: every reload and every tab starts from the seed |

- [ ] `shared` for working on the UI again and again and for a demo: a reload
  finds the rows it left and their ids, so a detail page is a URL that still
  opens after one, and the seed ran once.
- [ ] `tab` for a test that must start from nothing each time, and for two tabs
  that must not see each other.
- [ ] The line is in `ts/.env.development.local`, which `npm run dev` reads and
  `vite build` does not, so a build for a real server is one. In `.env.local`
  it is in every build too.
- [ ] A demo is a static build on the sandbox: `VITE_PAYDAY_SANDBOX=shared npm
  run build`, and `dist/` served with the headers below — `npm run preview`
  sends them. The worker is a build of its own there, so the template names it
  with `?worker&url` in `sandbox-server.ts`, and `@lesomnus/grpc-dgram` is 0.1.4
  or later, which keeps its worker module in that build.
- [ ] `start()` in `sandbox.ts`, for a page or a script that starts the sandbox
  itself, reads only the mode: anything but `shared` is a server per tab.

**What the browser must have for `shared`**, all of them, checked as the
sandbox starts ([one server for every tab](../client.md#one-server-for-every-tab)):

- [ ] Web Locks (`navigator.locks`) — which tab runs the server;
- [ ] `BroadcastChannel` — how the other tabs reach it;
- [ ] `localStorage` — which generation the data is;
- [ ] the origin private file system (`navigator.storage.getDirectory()`) — the
  database, through SQLite's `opfs` VFS and its synchronous access handles,
  and the files, through flob's store;
- [ ] a secure context, without which there are no Web Locks and no origin
  private file system: `localhost` or `https://`, and not
  `http://192.168.x.x:5173`.

Without any of them the tab runs a server of its own, in memory, as `tab` does:
`state.role` is `solo`, the overlay says the data is in this tab's memory, and
the console says once: ``payday sandbox: `shared` needs Web Locks,
BroadcastChannel, localStorage and the origin private file system, and this
page has not all of them (an insecure context?) -- running a server of its own,
in memory``. The sandbox starts, and nothing is kept.

**A page with a local store needs the secure context in either mode.** The store
is named by a digest of who is signed in (`identityOf`), which takes
`crypto.subtle`; at `http://192.168.x.x:5173` there is none, and the page `pd
new` writes does not open.

**What the server of the page must send**, in either mode:

- [ ] `Cross-Origin-Opener-Policy: same-origin` and
  `Cross-Origin-Embedder-Policy: require-corp` on the page, which make it
  cross-origin isolated: SQLite in a Worker needs a `SharedArrayBuffer`, and
  there is none without. The `vite.config.ts` `pd sandbox init` writes sends
  both from the dev server, and `vite preview` takes the same; an app that
  serves the build says [`web.PageIsolated()`](server.md#the-page-itself), and
  any other host has to send them itself.
- [ ] `pd doctor` reads `ts/vite.config.ts` for them — it looks for the
  `Cross-Origin-Embedder-Policy` header there — and for `@lesomnus/grpc-dgram`
  kept out of pre-bundling, or for [the plugin](#the-vite-settings-as-a-plugin)
  that sets both; it does not ask a host what it sends. Its other
  three checks are the worker's two imports in one file, `ts/public/wasm_exec.js`
  being the toolchain's, and `@lesomnus/grpc-dgram` at 0.1.4 or later
  ([getting one](../client.md#getting-one)).

**When the data is kept, and when it starts again** (`shared`;
[what a shared sandbox keeps](../client.md#what-a-shared-sandbox-keeps)):

- [ ] A reload, a closed tab, every tab closed and opened tomorrow: the same
  generation, the same rows and ids.
- [ ] A module the origin answers with another `ETag` — or `Last-Modified`
  where it sends no `ETag` — than the one that made the data is a new
  generation, empty, then seeded. Vite's `ETag` for `public/app.wasm` is its
  size and modification time, so **every build that writes the file starts
  again**, whatever it changed: there is no migration in a page. A module
  served with neither is never judged rebuilt.
- [ ] Data no server came up on — a tab closed while its server was still
  seeding — is not opened again: the next start is a new generation.
- [ ] A change of the tab that runs the server is a disconnection and keeps the
  generation.

**What a reset erases, and what it leaves** — from any tab, or the overlay's
*Reset sandbox*:

- [ ] erased: the server's database and its files, in every tab that shares
  the sandbox (in `tab`, this tab's own); every tab sees a disconnection and a
  new generation, and the template's page starts again at its root;
- [ ] left: the module kept in the Cache API, the page's IndexedDB — the
  template's store mirror is named for the generation, so the next one is a
  new mirror and the old is swept when it opens — and anything else the page
  keeps, its signed-in credential among it.

**The seed and the time it has:**

- [ ] The template's `wasm/main.go` seeds an empty database before it serves —
  the tenant `acme` and its `admin`, the rows `init` writes — through the
  server, so the ids are new in every generation. In `tab` that is every start;
  in `shared` once a generation.
- [ ] Starting is held to grpc-dgram's ready timeout, ten seconds unless
  `readyTimeoutMs` says otherwise (in `opts`, in `sandbox.ts`), and 0 for none,
  and **the seed is in it**. A first visit that fails with `no
  globalThis.drpcServe after 10000 ms` while a reload on a kept database starts
  is a seed that needs more
  ([how far along it is](../client.md#saying-how-far-along-it-is-and-not-fetching-it-twice)).

### The Vite settings, as a plugin

What `vite.config.ts` needs for a sandbox is a plugin too, in
`@lesomnus/payday` from 0.2.0, for an app that would rather not carry the
settings itself:

```ts
import react from '@vitejs/plugin-react'
import { payday } from '@lesomnus/payday/vite'
import { defineConfig } from 'vite'

export default defineConfig({ plugins: [react(), payday()] })
```

It sends the two cross-origin headers from the dev server and from `vite
preview`, keeps `@lesomnus/grpc-dgram` out of pre-bundling, listens
[where `PORT` says](#a-tool-that-starts-the-page), and writes a `.br` beside
every `.wasm` a build leaves. `payday({ brotli: false })` writes none, and
`payday({ brotli: { quality: 11 } })` is smaller and takes minutes. In place of
the file `pd sandbox init` writes, it stands for `brotli()`, `port()`, `walk()`
and everything below `plugins`.

`base`, `build`, `resolve` and the dev proxy stay yours, beside it. So do a
header you set to another value, and a `server.port`: that one wins over `PORT`,
since `--port` reaches a plugin as the same thing, so leave it out where a tool
starts the page. It is for a page with a sandbox: a page without one needs no
isolation, and pays for it with every image of another origin that does not
allow being embedded.

### A tool that starts the page

More and more of the tools somebody works on a page with start the project
themselves: a design canvas, a coding agent's preview, a cloud workspace. Each
does the same three things. It copies the repository's tracked files somewhere;
it runs **an install step**, once, with minutes to spare; and it starts **the
dev server as a foreground command with no terminal**, telling it its port in
`PORT`, and expects one process to be listening there within a minute. Whoever
configures it -- often an agent reading the app's `CLAUDE.md` -- needs those two
commands to exist and to be said. With a sandbox, the page needs no backend
for either, and an app gives:

```sh
# the install step, from the app's root: the page's packages, then what the page runs
cd ts && npm ci && cd .. && go tool pd sandbox build .

# the start, in ts/: the page on the sandbox
VITE_PAYDAY_SANDBOX=shared npm run dev
```

`npm ci` installs what `ts/package-lock.json` holds, so the lock is one of the
tracked files. `pd sandbox build` puts `app.wasm` and the toolchain's
`wasm_exec.js` in `ts/public/`: tens of megabytes built from the tracked Go,
ignored by the `ts/.gitignore` `pd sandbox init` writes and built here rather
than committed, so the machine it runs on has Go. It fails with the compiler's words and a non-zero exit, which is
what an install step is read by.

**The variable is part of the start.** Without it the page reaches the server at
`VITE_ADDR`, and there is none. `ts/.env.development.local`, where a person
keeps the line, is a file of one machine and not a tracked one, so the tool's
copy does not have it. Set in the environment it does the same, and wins over
the file. A `main.tsx` that is not as `pd new` wrote it has to read the variable
itself ([the line](#a-loading-screen-and-an-overlay-ready-made)). Which value, and what each keeps over a reload, is
[the table above](#what-the-sandbox-needs-checked): `shared` is one server for
every frame and tab of the origin, and a reload finds the rows it left; `tab`
is a server of each frame's own, from the seed at every reload.

**The port is `PORT`**, where it is set, in the `vite.config.ts` that `pd new`
and `pd sandbox init` write, and strictly: a port in use is a start that fails
rather than one that moves to the next, and a value that is not a port is
refused naming the variable. With no `PORT` it is Vite's, 5173 or the next free
one; a `--port` on the command line wins over both. A `vite.config.ts` with no
`port()` in it, nor [the plugin](#the-vite-settings-as-a-plugin), does not read
`PORT`: take the function, its import and the `...port()` in `server` from the
one `pd new` writes into a scratch directory.

**A state worth showing is one a URL reaches.** A frame is opened at a URL and
reloaded at will, so a screen that is only reached by clicking through is one
the tool cannot show again. A URL that names a row by its id needs `shared`:
in `tab` the ids are new at every reload.

### The registry a Connect transport is handed

A transport that speaks Connect's JSON -- `createConnectTransport`, which is
what `pd new` writes in both `main.tsx` and `session.tsx` -- is handed the
registry of the app's event messages:

```ts
import { events } from '../gen/events.js'

const transport = createConnectTransport({
	baseUrl: ADDR,
	jsonOptions: { registry: events },
})
```

An event keeps its value as an `Any`, and JSON names the message an `Any` holds
by its type, `{"@type": "type.googleapis.com/app.RobotMoved", …}`. protobuf-es
reads that only with the type registered, so without the registry a List of
events fails -- the whole page of it, on the first row that holds a value --
and until the first such row is written, nothing says the line is missing.
`pd gen --ts` writes `gen/events.ts` for every app, empty for one with no past,
so that the line is there from the day a page is made.

In an app that keeps a past, `pd doctor` names each file of `ts/src` whose
transport speaks JSON and is handed none. The same registry is what
`anyUnpack(ev.value, events)` reads a value with; see
[Keeping a past](past.md#5-reading-an-event-back). And it is the panel's
`registry`, which writes one out; see [§8](#8-the-panel).

### What a client sends, and may read

The query layer and the generated clients send what they need. This is the list
for a client written by hand, over HTTP or gRPC. Header names are read in any
case; a value is read as written.

| sent | when | |
| --- | --- | --- |
| `Authorization: Bearer <token>` | the app takes tokens: its own (`auth.Bearer`) or an issuer's (`auth/authoidc`) | the scheme is matched as written: `bearer <token>` is a call with no credential. [An SSO access token](access-tokens.md), [a token another server issued](signing-in.md#accepting-a-token-another-server-issued) |
| `Authorization: Plain @<tenant>/<holder>`, or `Plain <holder id>` | the app still believes its callers, as `pd new` writes it | matched as written too. [Not for production](server.md#authplain-is-not-for-production) |
| `Cookie` | a page signed in by a session | the browser's to send; a page on another origin asks with `credentials: 'include'`. [Signing in](signing-in.md#a-page-on-another-origin) |
| `payday-identity` | the call is made for one person's store | the store's identity; a session of anybody else is refused `Unauthenticated`, and any other credential does not read it. [A call made for a store](signing-in.md#a-call-made-for-a-store) |
| `payday-reason-bin` | always, of a method the app counts as a download; any other call may | why the call is made, UTF-8 in base64, 1024 bytes at most; one that cannot be kept refuses the call. [Saying why](#saying-why), [the access record](server.md#the-access-record) |
| `payday-presence` | a device or an agent calls for a person | the reference its verifier knows; one an app has no verifier for is refused. [Representing](representing.md#verify-a-presence) |
| `payday-subject` | always with `payday-presence` | the person's identifier |
| `payday-recorded` | with `payday-presence`, for a write made earlier | when it was made, RFC 3339 |
| a header the app names | an account in several tenants calls | the tenant, by alias or identifier. [The tenant a call names](accounts.md#the-tenant-a-call-names) |
| `Connect-Protocol-Version: 1` | always, of a unary Connect call by `POST`; a `GET` says `connect=v1` in its query | it is what makes the request a call. Without it the request goes to the app's own routes: a 404, or the page where the app serves one at `/`. Streams, gRPC and gRPC-Web say it in their `Content-Type`. [Serving a browser](server.md#9-serving-a-browser) |
| `Connect-Timeout-Ms`, or `grpc-timeout` | a call has a deadline | the protocol's own |
| `Content-Type`, `Accept`, `Range`, `If-None-Match` | a file goes up or down | what is sent, whether the answer is the file or where it is, which part, and which copy is held. [Files](files.md#3-up-told-read-down) |

No answer carries a `payday-*` header. What one may carry, beside the code and
message of [a refusal](errors.md#3-reading-it-on-the-page):

| read | from | |
| --- | --- | --- |
| `ETag`, `Content-Range`, `Accept-Ranges` | a file's request | the digest, the part, and that parts may be asked for. [Files](files.md#3-up-told-read-down) |
| `Set-Cookie` | signing in and out, and a call with a session the server has forgotten | the browser's to keep. [A cookie the server has forgotten](signing-in.md#a-cookie-the-server-has-forgotten) |

`web.Cors` lets a page on another origin send every name here but the one the
app chooses, whose preflight it does not answer for, and read the three of a
file's answer.

## 8. The panel

A window on the rows the server answers with and on what the store believes,
in the page, without a network tab — which a sandbox does not have, since its
calls travel a message port to a Worker.

We recommend including the panel whenever you build a sandbox. The page `pd
sandbox init` wires has it, in `ts/src/sandbox-page.tsx`, and a build for a real
server has none of it. In a page of your own, use the same build flag that starts
the sandbox, so that the ordinary build can drop the panel; `box` here is the
started sandbox, and `who` who the page calls as:

```tsx
import { Provider } from '@lesomnus/payday/react'
import { Devtools } from '@lesomnus/payday/react/devtools'
import { withHeaders } from '@lesomnus/payday/sandbox'
import { entities } from '../gen/entities.js'
import { events } from '../gen/events.js'

<Provider app={app}>
	<Page />
	{import.meta.env.VITE_PAYDAY_SANDBOX && (
		<Devtools entities={entities} registry={events} dev={withHeaders(box.dev, { authorization: `Plain ${who}` })} />
	)}
</Provider>
```

Use the same generated `entities` array as `Store.open`. Open the **payday**
handle at the bottom center, select an entity, then use **list** or **get**
to see the server response for the current caller. **store** shows rows held
in this page’s Payday store. A direct RPC or an independent offline queue may
never populate that store. The panel does not inspect SQLite tables.

[client.md §4](../client.md#4-a-window-on-both-halves) is why it is payday's
rather than each app's, and why it asks the server rather than the database
it is sitting on top of.

`internal/apptest/ts/src/devtools-page.tsx` in this repository is a whole page
around it — the transport, the editor, and the progress a first load needs —
and it is what payday's own sandbox is looked at through.

Pass the same [event registry](#the-registry-a-connect-transport-is-handed)
you give the Connect transport.

The panel writes a row out as protobuf JSON -- the `get` tab's document, and a
cell holding a message -- and an event keeps its value as an `Any`, which
protobuf JSON can write only with the type it holds registered. Without it, the
`get` tab says so rather than showing an event that holds a value, and a table
shows the type the value names and how big it is. Hand it over even where the
transport needs none: a sandbox's speaks binary, which reads an `Any` as bytes,
so the panel is the first thing that writes one out. An app with no past has
`events`, empty, and loses nothing by passing it. `registry` came with
`@lesomnus/payday` 0.1.4.

### What is in it

| | |
| --- | --- |
| `list` | rows as the wire answered, paged by being scrolled, columns you can turn off, and a search over what is on the screen |
| `get` | one row as protobuf JSON — read-only, or an editor; see below |
| `store` | what this browser holds for that entity, which the server was not asked about |

In a sandbox, hand it the `dev` door to edit over. An edit is a `Patch`, which
`box.transport` refuses as your server does:

```tsx
<Devtools entities={entities} registry={events} dev={withHeaders(box.dev, { authorization })} />
```

What it reads still comes over the page's own transport.

Two switches at the bottom. `utc` writes timestamps in UTC rather than in the
zone you are in — the column holds UTC either way, and the default is yours
because the request log beside this is a wall clock. `past the wall` appears
only if you hand it somewhere to go:

```tsx
<Devtools entities={entities} ungated={ungatedTransport} />
```

That is a second transport reaching the **ungated** stack, which a sandbox has
and a deployment does not — there, the wall protects the page from itself. It
answers the one question the walled path cannot: a row that is not there and a
row you may not see are the same answer through the wall and different through
this. An app that was never given one cannot offer the switch, which is the
whole of the guard.

### An editor over the document

`<Devtools>` shows a row the `Get` tab answered with as protobuf JSON. Hand it
Monaco and that becomes an editor, with completion over the fields the message
actually has, a hover saying what each is, and a red line under a typo — all of
it from the descriptor, which is already a JSON Schema in every respect but the
spelling:

```ts
import * as monaco from 'monaco-editor'

<Devtools entities={entities} monaco={{ editor: monaco.editor, Uri: monaco.Uri, json: monaco.json.jsonDefaults }} />
```

payday does not depend on it and cannot: fifteen megabytes into every app that
mounts the panel, and web-worker URLs that only your bundler can write. Set
`MonacoEnvironment` yourself — without the JSON worker there is no language
service, and the editor still edits, which is the confusing half of getting it
wrong. `devtools-page.tsx` shows where it goes.

Without it the panel is whole: the same document, coloured, read-only.

**Fetch it rather than import it.** Monaco is four megabytes and the first
thing anybody does in the panel is read a list, which needs none of it. At the
top of the module it is in the entry chunk, so nothing renders until all of it
has arrived; asked for after the page is up, the table is on the screen and
interactive while the editor is still coming. The panel takes `monaco` whenever
it turns up — a `Get` opened before it lands is the read-only document above,
and becomes editable when it does.

```ts
const [edit, setEdit] = useState<MonacoLike>()
useEffect(() => {
	void editor().then(setEdit)   // the dynamic import, and MonacoEnvironment inside it
}, [])

<Devtools entities={entities} {...(edit === undefined ? {} : { monaco: edit })} />
```

Measured on this repository's own page: the entry chunk is 484 kB where it was
4,354 kB, and 146 kB gzipped where it was 1,133. `devtools-page.tsx` is the
whole of it, including where `MonacoEnvironment` has to go — beside the import
that will ask for a worker, which is the only ordering that guarantees it is set
first.

Saving sends a `Patch` of the fields that **changed** and that the document
actually carries. Deleting a line is not how a value is cleared — the `_null`
companions on the request are, and they exist because absent and empty are
different things that a document cannot tell apart.

**diff** halves the region: the document is typed into on the left, and the
right is an inline diff of it against what was read, read-only. That way round
rather than Monaco's own side-by-side — where the editable half is the right
one — because typing belongs where reading starts and a diff is something to
glance at. It is also why the right is a second editor: one diff editor cannot
be half editable and half not.

The diff waits 300ms for typing to stop. Recomputing it per keystroke costs
nothing anybody sees and makes the right-hand side flicker through every
half-typed word.

`jsonSchemaOf` is exported from `@lesomnus/payday/react/jsonschema` if you want
the same thing for a form of your own.

Monaco installs its theme in the shadow root. Payday also copies the
editor and codicon rules it can read from the document's stylesheets.
If the browser blocks access to a cross-origin stylesheet, pass Monaco's
base CSS as a string in `monaco.cssText`.

---

## 9. Files

A file goes up and comes down over HTTP and never inside a call, so the page has
one more client beside its transport: `AssetClient` from
`@lesomnus/payday/asset`, in `@lesomnus/payday` 0.1.8. The `main.tsx` and
`session.tsx` `pd new` writes make it next to their transport, from the same
address and the same credential, since a transport says neither back, and hand
it to `Page` as `files`; a page made before them adds these lines:

```ts
// main.tsx, holding a token, which no <img> carries (blobSrc: from 0.1.12):
const files = new AssetClient({ baseUrl: ADDR, headers: { authorization: `Plain ${who}` }, blobSrc: true })

// session.tsx, signed in by a cookie: the same `fetch`, and the store's identity,
// which the query layer says on every call and the transport does not.
const files = new AssetClient({ baseUrl: ADDR, fetch: send, headers: { [IDENTITY_HEADER]: identity } })

const manual = await files.upload(file)                 // hashed, asked about, sent where the server says
await robots.patch({ ref, manual })                      // the row claims it
const src = URL.createObjectURL(await files.download(row.manual))
```

A row's file is shown by a `blob:` URL of what `download` answers, typed by the
row's `media_type`; or, against a server, by `files.url(asset)` in an
`<img src>` where the download is admitted without a header -- by a session
cookie, or by a public `asset.MethodDownload` the app's
file rule admits -- since an image request
carries no `Authorization` and no identity header. Under the sandbox only the
first works. On a server whose store signs
URLs -- S3 -- both go straight to the bucket, by a URL the server hands out,
and the page's credential and identity header never go there: the bucket's
CORS allows the page's origin (see [files](files.md#2-turning-it-on)). A
refusal is a `ConnectError`
like a call's, and `pderr` reads it the same. Left without the identity
header, a cookie page's upload made for one person's store under the next
person's cookie goes into the wrong tenant; with it, it is refused as the call
is. Under the sandbox (from 0.1.11) the client is given `box.assets` in place of the
address -- `new AssetClient({ ...box.assets, headers })` -- and uploads and
downloads there as here, through the page's own server.
[Files](files.md#10-from-a-page) has all of it.

From 0.1.12, `files.src(asset)` is the URL to show a file
by, one call under both: the file's own URL against a server, with nothing
fetched, and a `blob:` URL of the bytes under the sandbox, or on a client made
with `blobSrc: true`, for a page whose download needs a header -- as
`main.tsx`'s, holding a token. A call's `{ blob }` decides for that call. It answers `{ url, digest, revoke() }`, and the caller revokes what it
was answered; `useAssetSrc(files, asset)` from `@lesomnus/payday/react` does
that for a component.

---

## Where to go next

| | |
| --- | --- |
| [schema.md](schema.md) | declaring the entity all of this is generated from |
| [permissions.md](permissions.md) | what the server does with these calls |
| [errors.md](errors.md) | putting a refusal under the right form field |
| [files.md](files.md) | the files a row refers to, uploaded and shown |
| [client.md](../client.md) | why the store is in memory, and why Connect over drpc |

For a shared station or agent that represents a person, use the separate device
queue and person cache in [Work at a shared device](representing.md).
