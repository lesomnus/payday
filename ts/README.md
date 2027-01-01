# @lesomnus/payday

The two ways a [payday](https://github.com/lesomnus/payday) app names a row —
the identifier a machine passes around, and the slug a person writes — for
whatever runs outside the server.

`@lesomnus/payday`, `@lesomnus/payday/pdid` and `@lesomnus/payday/slug` are the
bottom layer of the client side, and the only one that takes nothing with it: no
protobuf, no transport, no framework, no dependencies. The package's other
entries -- the store, the queries, the React half, the sandbox, a page's
session, the Vite plugin -- take what they need. The store, the queries and the
hooks are `@protobuf-orm/runtime`'s, which this package carries inside it, with
payday's parts on them; `@lesomnus/payday/orm` is that runtime's own entry, for
generated code and for naming a row (`refOf`) or writing a patch (`patchOf`) from
one. The bottom layer is the same
rules as the Go half of `pdid` and `slug`, and it is shipped rather than
rewritten because rules written twice drift, and the way that drift is noticed
is a row that one side can name and the other cannot find.

The reason to have it at all is that **an identifier can be made here.** A
client that mints its own writes rows that already refer to one another, so
a call that takes several of them needs no language for "the thing I am about
to create" — no placeholder, no second pass, no server-assigned handles to
swap back in.

```sh
npm install @lesomnus/payday
```

npm and pnpm install it. Yarn does not: the package carries
`@protobuf-orm/runtime`, which is not on npm, and Yarn looks for it there instead
of using the copy.

## The identifier

```ts
import { pdid } from "@lesomnus/payday";

// Generated code says this, from what the schema declared.
pdid.register("app.Robot", 7, "robot");

const v = pdid.newId(7);
v.toString(); // "0199c3f4-2a10-8abc-8a03-9f2e1c4d5b6a"
v.domain; //     7
//                                   ^^ it is in there, at byte 9

pdid.parse(somebodysUuid); // throws unless it is a v8 of the standard variant
pdid.of(sixteenBytes); //      the same question, answered rather than thrown
v.expect(2); //                throws: it names a robot, and this is a holder

// For a screen, which draws whatever a row holds: any UUID, and nothing throws.
pdid.text(row.actor); //       "" unless it is sixteen bytes
pdid.bytes(typed); //          undefined unless it is a UUID, hyphens or not
pdid.equal(row.id, me.id); //  false when either is absent, which empty is
```

It is a UUIDv8 carrying a millisecond timestamp, a twelve-bit sequence, one byte
saying what kind of thing it names, and 54 bits of randomness. Two things about
it are worth knowing:

- **Identifiers made inside one millisecond come back in the order they were
  made.** That is the sequence, and it is why the version is written into a
  nibble rather than a byte — the other nibble is the top of the counter.
- **The version and the variant are checked before the domain is read.** A v4
  whose ninth byte happens to be 7 is not a robot; it is a UUID somebody else
  made, and reading a domain out of it would be reading a coin toss as a claim.

## The slug

```ts
import { slug } from "@lesomnus/payday";

const v = slug.parse("@acme/arm-01#robot");
v.tenant; // "acme"
v.alias; //  "arm-01"
v.domain; // 7

slug.parse("@acme/arm-01").expect(7); // takes the domain from where it was read
slug.parse("@acme/admin#holder").expect(7); // throws: it says it is a holder
```

The grammar is `@[TENANT/]ALIAS[#DOMAIN]`, and an alias begins with a lowercase
letter, holds `[a-z0-9]` joined by single hyphens, and is at most 63 characters
— the length of a DNS label. Case and surrounding space are folded on the way
in, so `"  ACME / Arm-01 "` and `"acme/arm-01"` are one slug.

**Why the `@`:** a field that takes "an identifier or a name" can be handed
both, and the two look alike — `abcd1234-2a10-8abc-8a03-9f2e1c4d5b6a` is a
perfectly legal alias — so the mark is the only thing that says which one this
is, and `slug.is()` is how a field asks.

**Why the domain is an assertion rather than a name:** obeying `#robot` would
make a slug carrying the wrong word name a different kind of row, silently;
checking it (`Slug.expect`) turns the same typo into the disagreement that
catches it.

## The local store, and the reads that follow it

The rest of the package is the client side of a payday app: a replica of what
one caller may see, and a read layer over it.

```ts
import { Queries } from "@lesomnus/payday/query";
import { Store, identityOf } from "@lesomnus/payday/store";
import { deleteOtherDisks, openDisk } from "@lesomnus/payday/store/idb";
import { Provider, useQuery, useCall, useRow } from "@lesomnus/payday/react";

import { entities } from "./gen/entities.js"; // generated: one declaration per entity

const at = { name: "acme", identity: await identityOf(credential) };
const store = Store.open(entities, { ...at, disk: await openDisk(entities, at) });
void deleteOtherDisks(at); // everybody else's mirror, on this browser
await store.hydrate();

const app = { store, queries: new Queries(store, transport, entities) };
```

```tsx
function Robots() {
  const { data } = useQuery(RobotService.method.list, { filters: [] });
  const add = useCall(RobotService.method.add);
  ...
}
```

**Nothing declares a dependency, because calling it is the declaration.** The
read goes through the framework, so the framework knows which rows were drawn;
when one of them changes — from another query, from a write, from the `Watch`
the server is streaming — every place drawing it re-renders, at once. A write
lands the same way: the row it answered with goes into the store, and the lists
over that entity are read again, because a create can change what belongs in one
and only the server knows which.

`@lesomnus/payday/page` reads every page of a list once, with no store: `for
await (const v of all(client.list, req))`. It is for an export and the like; a
list on the screen is a query.

`useQuery(method, input, { every: 5000 })` also reads it again on a timer, for a
row somebody else adds, which no `Watch` tells of; and `useList(method, input)`
is a list that grows a page at a time.

A few things it is worth knowing before reaching for it:

- **A store is opened for what a caller may see, not for a person.** What a
  caller may see is the actor *and* the scope, so a narrowed credential is a
  different store. `identityOf` is a digest, so the token itself never reaches a
  database name. A page signed in by a session cookie cannot read its
  credential, and is told the name instead: `GET /session`, which payday's
  `auth/authsession` serves, answers it as `identity` -- one name for every
  sign-in that sees the same things. Every call the query layer makes carries
  it, and `auth/authsession` serves the call only as a session it names.
- **It is in memory, and that is not a shortcut.** Reading has to answer *now* —
  `useSyncExternalStore` takes a function, not a promise. `store/idb` is a
  mirror behind that: memory is the truth and the disk is a copy, so a reload
  draws what it had instead of a spinner for it. It expires after a week by
  default (`openDisk(entities, at, { keep })`), which bounds both how large it
  gets and how old a restored answer may be.
- **A reply says what it was asked.** The store is told the select each reply
  was asked with and writes that: a field asked for takes what arrived, or is
  cleared when nothing did, and a field not asked for stays as it is held. A
  reply to a request with no select, a write's answer and a `Watch` item are
  the row whole. The query layer says it for you; `store.answer` is how an app
  that writes a reply itself says it, and `store.put` means the whole row.
- **Order and membership are the server's answers.** The store holds rows by
  identifier and never sorts or filters a partial copy, which would answer a
  different question confidently.
- **A write can wait for a connection.** `queries.send` keeps a write in the
  mirror before trying it, and sends what is waiting in the order it was made
  once anything answers. A page draws what is waiting with `useWrites`, as
  writes, not as the rows they will make. A refusal is kept as the error a call
  would have thrown, until somebody dismisses it. A write that sets a declared
  secret is refused rather than kept, as is a patch to an entity that has one. A
  write refused for its credential waits for its caller to sign in again rather
  than being refused, one refused by the rate limit waits as long as it was told
  to, and signing out means `store.forget()` in every tab.
- **A write may say why.** `{ reason }` to `call` or `send` goes in
  `payday-reason-bin`, and the server's trail keeps it on every line the write
  leaves. A kept write keeps it too, and says the same on every attempt. One the
  server would refuse — over 1024 bytes, or not text — is refused here first,
  before anything is sent or kept.
- **React is an optional peer dependency.** `store` and `query` know nothing
  about it; `react` is thirty lines of `useSyncExternalStore` over them, and the
  same file for Vue or Svelte is the same length.

## Agreeing with the server

Everything here is written against the Go half and refuses what it refuses, and
for `pdid` and `slug` that is held by [one file of
vectors](https://github.com/lesomnus/payday/blob/main/internal/vectors/vectors.json)
that the tests of both halves read. Three places where that took saying out
loud, because the runtime would otherwise have had an opinion of its own:

- **Whitespace.** `String.prototype.trim` takes off the byte order mark and
  leaves U+0085; Go's `strings.TrimSpace` is the other way round. The set is
  written out by code point so that both halves fold the same names together.
- **Letters outside ASCII.** `"İ".toLowerCase()` is two characters here and Go
  folds it to `i`, so an alias that holds anything outside ASCII is refused on
  both sides before its case is folded.
- **The written forms of a UUID.** All four Go reads — plain, braced,
  `urn:uuid:`-prefixed, and the thirty-two digits with no hyphens — are read
  here, and the hyphens are checked where they belong rather than stripped from
  wherever they are. `urn:uuid:` is read in lower case alone, as Go reads it.

## Development

```sh
npm run check   # types, including the tests
npm test        # vitest
npm run build   # dist, with declarations
```

## Licence

[Apache 2.0](https://github.com/lesomnus/payday/blob/main/LICENSE).

## Inspecting a sandbox

We recommend including `@lesomnus/payday/react/devtools` in sandbox builds.
Mount `<Devtools entities={entities} registry={events} />` under the same
Payday `Provider` as your page. The bottom **payday** handle opens the
server and store views. The corner **Sandbox** menu controls connectivity
and reset. See the [React example](https://github.com/lesomnus/payday/blob/main/docs/guide/client.md#8-the-panel).

The loading screen, overlay and Devtools use open shadow roots via
`react-dom`. App content stays in the page DOM. In DOM tests use
`document.querySelector('[data-payday="overlay"]')?.shadowRoot` to reach
the controls. The other hosts use `loading` and `devtools`.

## Reloading a shared sandbox

With `mode: 'shared'`, the tab running the server offers **Sandbox → Open app
in a new tab**. Keep the first tab open and reload the second while working on
the UI. The second tab reconnects to the running server without loading the
WASM module or opening SQLite. Each tab keeps its own offline switch. Reset
still affects all tabs.

Reloading or closing the server tab ends its dedicated worker. A new leader
restarts the server and reopens the saved generation when the build still
matches. The screen distinguishes that case from initial setup using
`Boot.reopening` at the `starting` step. The database and the module cache
have independent lifetimes.

For large modules, pass `cacheProgress: false` to `start` or in
`SandboxScreen`'s `opts`. After HTTP revalidation returns 304, Payday gives
the cached response directly to the browser's streaming compiler, skipping
the JavaScript byte counter. Network downloads still report progress.
