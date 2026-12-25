# What a server owes a page

UI code written against `@lesomnus/payday` runs unchanged on any server that
keeps this page, whichever implementation built it: payday in Go, or Paydirt, the
same server in Rust. Most of it is about a **sandbox server**, the app's server
compiled to WebAssembly and run beside the page; sections 5 and 6 are what a real
server owes the page as well. A rule says where it is defined and what holds it:
**P** is one of payday's page-side suites, which run against any server
([section 8](#8-how-it-is-judged)), and **G** is a Go test, which runs against
payday's alone. What payday itself does not do yet is in
[section 9](#9-what-payday-does-not-do-yet).

- [1. What compatible means](#1-what-compatible-means)
- [2. A sandbox server](#2-a-sandbox-server)
- [3. Doors](#3-doors)
- [4. Who is calling, and what is there at first](#4-who-is-calling-and-what-is-there-at-first)
- [5. The wire a page speaks](#5-the-wire-a-page-speaks)
- [6. What the page package relies on](#6-what-the-page-package-relies-on)
- [7. Optional parts](#7-optional-parts)
- [8. How it is judged](#8-how-it-is-judged)
- [9. What payday does not do yet](#9-what-payday-does-not-do-yet)

## 1. What compatible means

A server is compatible when a page cannot tell it from payday's by anything on
this page. The page and the server are generated from one schema: the same proto
packages, services, methods, messages and field numbers. That is given, and not
repeated below.

**Not covered**, since a page cannot see it:

| | |
| --- | --- |
| the storage format | nor the database, its migrations, and what lies inside the directory a sandbox is given |
| the Go API | layers, interceptors, `config` |
| adapters | the search engine, the relationship engine, the broker, key services |
| the CLI | `pd`, and the commands an app's binary has |
| configuration files | |
| the trail's sealing | its checkpoints and its archive with it |

**Covered, though it is close to the edge**, because a page sees the effect:

| | the rule | not promised |
| --- | --- | --- |
| search | folding, the match modes and the order with no engine are [section 5](#search)'s | what an engine finds in the unspecified mode, and in which order |
| file size limits | a file over the limit is refused `TOO_LARGE`, 413. The limit is the app's to set: 64 MiB for an upload and 64 KiB inside a call when it says nothing (`asset.DefaultUploadLimit`, `asset.DefaultEmbeddedLimit`) | |
| violation paths | where payday's server names a field, the path is the same: from the root of the request, in proto field names | that several violations come in one answer; a path where payday's server [has it in words only](guide/errors.md#a-pick-refusal-carries-its-path-in-words) |
| a call wrong in two ways | a caller nobody knows is `Unauthenticated`, then a method the policy refuses is `PermissionDenied`, both before any row is read | which code any other pair of faults gets |
| messages | none. A page shows one and compares none | the wording |

## 2. A sandbox server

A sandbox server is **a worker that boots a server**. How many wasm modules or
further Workers stand behind it, and which SQLite, is its implementation's
business.

### The descriptor

An implementation's `sandbox init` writes one small module that exports a
descriptor, and the page starts what it names: `start({ server })`. Nothing else
in a page's code names an implementation.

| field | |
| --- | --- |
| `name` | the app's name. Unique among the sandboxes of an origin: the lock, the channel and the kept data of a shared sandbox are named by it |
| `worker` | the URL of the worker script |
| `url` | the URL of the main wasm module |
| `wasmExec` | optional, and the Go worker's own: where `wasm_exec.js` is |

### What the page package does

The download and its progress, the module's cache, the generations of data and
the sharing between tabs are the page package's (`ts/src/sandbox`), and are the
same whichever server runs ([one server for every
tab](client.md#one-server-for-every-tab)). A server hears nothing of them but
the messages below. They ask this of the main module's URL:

- **It is one core module** that `WebAssembly.compileStreaming` takes. The page
  compiles it and sets the content type itself. Glue in JavaScript belongs to the
  worker, and has to take a module that is already compiled.
- **It is stable from build to build**, with no content hash in it. A leader finds
  out that it is old by asking the same URL again.
- **It is served with a validator**, an `ETag` or else a `Last-Modified`, and
  answers `HEAD`. Another validator is another build and starts the data afresh,
  so it has to change when any part of the server does, including files the page
  does not fetch, and at no other time. With none, a rebuilt module is never
  noticed.
- **`Content-Length` is optional.** Without it a page has no total to draw.

A server that needs `SharedArrayBuffer`, as payday's SQLite does, needs a page that
is cross-origin isolated. One that does not has to load on such a page all the
same, since the other sandbox beside it may be the one that needs it. Whatever a
worker loads beyond the main module is not in the progress a person sees, and
counts against the ready timeout.

### The worker

The messages are `@lesomnus/grpc-dgram`'s, and payday posts no others to a worker.
Each is a plain object with the key `drpc`. (**P** `sandbox.browser.test.ts`)

| to the worker | field | |
| --- | --- | --- |
| `start` | `app` | the main module, a compiled `WebAssembly.Module` |
| | `readyTimeoutMs` | how long it may take to be ready, in milliseconds: 10 000 unless the page said, and 0 for no limit |
| | `env` | optional: names to values, both strings |
| | `wasmExec`, `entryPoint` | the Go worker's own: where `wasm_exec.js` is, and the global the program publishes |
| | `argv` | optional: a program's arguments. payday never sends it |
| `serve` | `door` | optional: which [door](#3-doors) |
| | `entryPoint`, `readyTimeoutMs` | the Go worker's own. payday never sends them |

`serve` carries one `MessagePort`, transferred with it.

| from the worker | field | |
| --- | --- | --- |
| `ready` | | the server is up |
| `error` | `message` | it will not be |
| `exited` | `message` | it was, and has stopped |

1. The script is a **module worker**, and listens for messages before it waits for
   anything. What arrives before there is a listener is lost.
2. `start` comes **once**. A worker is one server; a reset is another worker.
3. It is answered by **exactly one** `ready` or `error`, within `readyTimeoutMs`.
   The worker keeps the time. The page has no clock of its own, and waits as long
   as nothing is said.
4. `ready` means a call made now is answered: every service is registered, and the
   first rows are in.
5. `error` carries a sentence for a person. It is what `start` rejects with and
   what the loading screen shows.
6. `serve` comes **any number of times**, and may come before `ready`: the worker
   keeps the port until the server is up. **One port is one connection**, whoever
   is behind it; in a shared sandbox the ports are other tabs'.
7. Any failure after `ready` that the server does not outlive, a trap in any of its
   modules included, is said with `exited`. The page takes an uncaught error in the
   worker for a failure only until `ready`, so one that is not said leaves a page
   that waits for ever. The worker says goodbye on its ports first.
8. There is no message to stop. The page terminates the worker, whenever it likes.
9. A field that is not known is ignored, and so is a message with no `drpc`, or
   another one.

Before `ready` a worker may also post `{paydayStartup: record}`, a line of a
startup log for `onStartupLog`: a string, or `{message, time?, level?, attrs?}`.
It is payday's own message and is optional.

### On a port

Each port speaks grpc-dgram's
[wire protocol](https://github.com/lesomnus/grpc-dgram/blob/main/docs/PROTOCOL.md),
in its reliable mode. payday relies on this much of it:

- a message is one envelope, as a `Uint8Array`;
- payloads are **binary protobuf**, so an `Any` needs no registry;
- a **message of 0 bytes is the goodbye**: the connection is over and every call on
  it ends `Unavailable`. No timer would end them;
- a call's headers travel with the call, and each names its own caller;
- a refusal carries its **details** in the frame (`details`, field 17), and they
  reach the page: [section 5](#refusals) is built on them;
- unary calls, server streams and streams in both directions are served, the last
  for [files](#files-in-a-sandbox).

### Where the data is kept

`PAYDAY_SANDBOX_DIR`, in `env`, is the one variable that is part of the contract.
(`ts/src/sandbox/shared.ts`; for a Go server, `config/dbsqlite3wasm`)

- **Absent or empty**: everything is in memory, and the origin's private file system
  is left as it was.
- **Set**: a directory in that file system, `/payday-sandbox/<name>/<generation>`.
  Rows and files are kept under it and nowhere else. The first rows are written only
  when it holds no data.
- **It may still be held** by the last server's worker, which ends a moment after
  the page terminates it. Opening it is tried again for a moment; a Go server tries
  for two seconds.
- **It is never another build's.** The page starts a new, empty directory for a
  module with another validator, for a reset, and over data no server came up on.
  So no server migrates one, or meets half of its first rows. The page removes
  the old ones.

Other names in `env` are between a page and a server that reads them, and code that
relies on one is written for that server. Names starting with `PAYDAY_SANDBOX_` are
the page package's.

**Nothing here carries a version**, neither the messages nor the wire, and
nothing compares the two sides. So a page and its server are built and deployed
together.

## 3. Doors

One server has more than one door: ways in that lead to **the same instance and the
same data**, and differ in what is closed on them. A door is chosen for a
connection, by the `door` of the `serve` that hands its port over.

| `door` | on the page | serves |
| --- | --- | --- |
| none, or `''`: the **`app`** door | `box.transport` | what the real server serves. In particular `Patch` and `Apply` are closed, as they are [unless the deployment opens them](guide/server.md#why-patch-and-apply-are-closed-at-the-transport) |
| `'dev'` | `box.dev` | the same, with that closure taken off and **nothing else** changed: the same credential, gate and policy |

- What is closed answers `Unimplemented` for `METHOD_CLOSED`, on either kind of
  closure. It is asked after the caller and the policy, so a call with no caller is
  `Unauthenticated` first. (`grpcx/closed.go`)
- **A verb the schema closes stays closed on `dev`**
  ([`closed:`](guide/schema.md#closed--when-a-write-is-your-operations-and-no-callers)).
- **A door the server does not have is refused**: nothing is served on the port, and
  it gets the goodbye. It is not served as another door.
- A name is a string, so an app may add a door of its own, for an operator say.
- **`dev` is in a sandbox only.** A real server never has it. It is for the developer
  panel, and an app's own screens stay on `box.transport`: what works there works
  against the real server.

## 4. Who is calling, and what is there at first

**The credential of a sandbox is `authorization: Plain <who>`**, where `<who>` is
`@<tenant>/<holder>` by alias, or a holder's identifier. It is believed: there is
nobody else in the page to lie to. The scheme is matched as written. No header, or
one that names nobody, is `Unauthenticated`, for a call and for a file alike.
(`auth/plain.go`; **P** `sandbox.browser.test.ts`)

**The callers and the first rows are the server's.** They are built into it, and the
page passes nothing for them. A page may assume this of a server that is `ready` on
new data:

- there is **a tenant, and a holder in it who administers it**, so there is somebody
  to sign in as;
- both are found by **alias**. The aliases are the app's, and one app has the same
  ones whichever implementation built its server, since the page signs in with them.
  payday's template writes `acme` and `admin`
  (`internal/pdcli/template-sandbox/wasm/main.go.tmpl`);
- whatever else an app puts there is the app's to say.

A page assumes no identifier: they may be new with each generation. Within a
generation they stay.

## 5. The wire a page speaks

### Headers

The [list with each header's use](guide/client.md#what-a-client-sends-and-may-read)
is the guide's. What a server does with each:

| header | the server |
| --- | --- |
| `authorization` | reads the schemes it takes; in a sandbox, `Plain` |
| `payday-identity` | on **every** call the query layer makes. A session of anybody else is refused `Unauthenticated`; a server with any other credential, a sandbox among them, **ignores it** (**P** `writes.test.ts`, `files.test.ts`) |
| `payday-reason-bin` | a server that keeps reasons keeps it whole, on the trail, and refuses one over 1024 bytes or not UTF-8 `InvalidArgument`. One that keeps none ignores it, as payday's sandbox does (**P** `reason.test.ts`; **G** `access`) |
| `payday-presence`, `-subject`, `-recorded` | a server with no verifier for a presence refuses the call: ignored, it would be served as the wrong person (**G** `representation_test.go`) |
| `cookie` | a session's, on a real server. There is none in a sandbox |
| a name the app chose, for [the tenant](guide/accounts.md#the-tenant-a-call-names) | reads it if the app is one of accounts |

No answer has to carry a `payday-` header.

### Refusals

A refusal is a gRPC status: a code, a message, and details beside it. The code, the
reason and the paths are contract ([refusals](guide/errors.md)).

| detail (`google.rpc`) | read by | |
| --- | --- | --- |
| `BadRequest` | `violations`, `byField`, `messages` | `field` is the path, as `slug.tenant.alias` or `items[2].alias`, and empty for the request as a whole |
| `ErrorInfo` | `reasonOf` | `domain` is `payday`, and `reason` one of those below |
| `RetryInfo` | `retryAfter` | there exactly when waiting is the answer |

(**P** `client.test.ts`, `writes.test.ts`, `files.test.ts`; **G** `pderr`)

A reason keeps its spelling, its meaning and its code (`pderr/reason.go`). What a
page does about each is [the guide's](guide/errors.md#5-why-when-the-code-is-not-enough):

| code | reasons |
| --- | --- |
| `FailedPrecondition` | `PATCH_TEST_FAILED`, `ROW_IN_USE`, `FILE_NOT_UPLOADED`, `NO_DIRECT_UPLOAD`, `NO_TENANT`, `TOO_MANY_READABLE` |
| `ResourceExhausted` | `RATE_LIMITED`, `FELL_BEHIND`, `TOO_LARGE` |
| `InvalidArgument` | `CALL_TOO_COSTLY` |
| `Unauthenticated` | `UNKNOWN_TOKEN`, `CREDENTIAL_EXPIRED`, `CREDENTIAL_CHANGED` |
| `Unimplemented` | `NO_BROKER`, `METHOD_CLOSED` |

A server need not have the feature a reason is about. One that refuses for such a
cause says the reason. Any other refusal of these codes has none.

### Generated services

Which verbs an entity has is the schema's to say. What each answers:

| verb | |
| --- | --- |
| `Add` | the whole row. An `id` in the request is kept; one of another entity's domain is refused `InvalidArgument`; one that is there already, or a unique name that is taken, is `AlreadyExists` (**P** `client.test.ts`, `writes.test.ts`) |
| `AddMany` | every row, in the order asked, or none of them (**G** `addmany_test.go`). More than 1000 is `InvalidArgument` (the generated `<Entity>AddManyMax`) |
| `Get` | the row, or `NotFound` for one that is not there **or not the caller's to see**, which are one answer (**P** `client.test.ts`, `sandbox.browser.test.ts`) |
| `Patch` | the whole row after it, or `NotFound` as `Get` has it. A field that is set is written, one that is not is left, and `<field>_null` clears and wins. On an entity with a version, exactly one of the version and `<version>_force`; a version that is not the row's is `PATCH_TEST_FAILED` (**G** `version_test.go`) |
| `Apply` | the same, for a `patch.Patch` with its tests inside. How far that message is kept is [a limit](limits.md#the-wire) |
| `Erase` | takes the reference itself and answers whether **this call** erased the row: `false` for one gone, never there, or out of sight, and never `NotFound` (**G** `named_test.go`). One another row still names is `ROW_IN_USE` |
| `List` | `items` and `next` |

- **Identifiers** are 16 bytes, a UUIDv8 with the entity's domain in byte 9
  ([identifiers](schema.md#5-identifiers)). A row is named by one, or by
  [its slug](schema.md#6-slugs). What both languages accept is held by one file,
  `internal/vectors/vectors.json`.
- **A version** is a time at the microsecond, stamped by the server, and the same in
  a write's answer as in a read. It [never goes
  back](guide/schema.md#what-a-version-orders-and-what-it-does-not).
- **`select`** says which fields are answered and how deep each edge is filled, at
  most eight levels. A field nobody asked for is left out; an edge that is not
  filled, or whose row the caller may not see, is its key alone
  (**G** `unselected_test.go`, `select_depth_test.go`; **P** `query.test.ts`).
- **A field declared `secret`** is on no answer (**G** `secret_test.go`).

**A page of a List** ([the guide](guide/schema.md#5-list--the-page)):

| | |
| --- | --- |
| `size` | none asked is the schema's default, and more than its cap is the cap, not an error |
| `after`, `next` | **an empty `next` is the only end**. The last row's place, opaque, and good for the order and the direction it was read in; in another it is `InvalidArgument`. It [does not know its filters](limits.md#the-wire) (**P** `client.test.ts`; **G** `list_test.go`, `cursor_test.go`) |
| `filters` | a row matches any filter, and everything in it. One that says nothing is refused, and so are more than the schema allows (**G** `list_test.go`, `filter_refused_test.go`) |
| a map in a filter | every pair is there and equal (**G** `labels_test.go`) |
| `<field>_from`, `<field>_until` | half open: from is in, until is not. A row with no value is in none, and an interval that holds nothing is refused (**G** `range_test.go`) |
| `order`, `reverse` | an order the schema names, or its own when none is; `reverse` turns every column. A number that names no order is `InvalidArgument` (**G** `listorder_test.go`) |

### Live streams

**An entity's `Watch`** ([the guide](guide/schema.md#6-watch--the-page-kept-current)):

- every filter names a row by `ref` and sets nothing else. No filters, or any other
  field, is `InvalidArgument`, and a row that is not there refuses the stream
  `NotFound` (**P** `query.test.ts`; **G** `watch_ref_test.go`);
- the subscription is made **before** the first read, so nothing is lost between them.
  The stream begins with the rows as they are, in one message or more, unless
  `skip_snapshot`;
- an item is **the row as it is now, never a delta**, and may come twice. One with no
  `value` is gone, or no longer the caller's to see, and is said only of a row this
  stream has sent;
- `action` is the full name of the method the writer called, and empty for a row the
  stream began with;
- a write reaches the streams open in the same server once its call has succeeded
  (**P** `client.test.ts`, `sandbox.browser.test.ts`);
- a stream that cannot keep up is **ended**, `FELL_BEHIND`, and never skips
  (**G** `watch_backlog_test.go`). Where nothing is published it is refused
  `NO_BROKER` and is not left open and silent. There is no token to resume from: a
  page opens it again, and begins with what is there.

**`/payday.ResourceService/Watch`** sends each change of every type the caller may
read ([the guide](guide/resources.md), `proto/payday/watch.proto`). Response headers
say it is subscribed. There is no snapshot, an event may come twice with the same
`id`, and a stream that fell behind ends as above. A server with no filter language
refuses a filter `Unimplemented` and does not ignore it; payday's sandbox is one.
(**G** `resource`, `resource_test.go`)

### Search

`/payday.ResourceService/Search` ([the guide](guide/search.md#7-searching-resourceservicesearch),
`proto/payday/resource.proto`). (**G** `search`, `search_test.go`; the suites, **P**
`search.test.ts` and `sandbox.browser.test.ts`, hold only that a row is found by its
name and that `incomplete` is said)

- Text is [folded](guide/search.md#1-folding), NFKC and then lower case, on both
  sides. Of the modes, `EXACT`, `PREFIX` and `CONTAINS` mean the same with an engine
  and without; one letter matches only at a start, and an identifier only a query of
  eight letters or more.
- A row is found only by a caller whose own read would answer it, and is that
  answer.
- With no engine, unspecified is `CONTAINS`, and the order is the whole value, its
  start, then anywhere; then the order of the types; then each type's `List`.
- `limit` is 20 when it is 0, and 100 at most. A `query` is at most 256 bytes and
  1024 folded, and one that is blank is refused, as is a type or a field that
  declares no search.
- A search that did not read everything **says so**: in `more` for rows, and in
  `incomplete` for a type, with the reason. How much it reads before that is the
  server's: payday's stops at 1000 rows of a type and 5000 in all.

### Notifications

The RPCs, their bounds and their refusals are [the reference's](notify.md#rpc-contract).
Two things differ from a generated service: a page carries on from `cursor` and not
`after`, and `Listen` says `ready` first and then only which topics to read again.
(**G** `notify`, `notify_test.go`)

### Files

A file goes up and comes down over HTTP
([the requests and their answers](guide/files.md#3-up-told-read-down)), and is
claimed by the call that writes a row with its digest. What a page's `AssetClient`
holds a server to (`ts/src/asset`; **P** `files.test.ts`):

- the files are at the path the page's client is given, `/files/` unless both say
  otherwise;
- an ask is answered with the `asset`, or with an `upload` to a path of this server
  by `POST`, or to a store's URL by `PUT` or `POST`;
- a row's `ref.url` is a path, written by the server and read from no request;
- a `GET` that accepts `application/json` is answered with where the file is, or with
  the bytes, and the type of the answer tells which;
- a refusal is Connect's JSON, `{"code", "message", "details"}`, as
  `application/json`, with the status [its code
  has](guide/errors.md#what-status-a-code-is-over-http). A detail is `{"type",
  "value"}`: the message's name, and its bytes in base64 with no padding.

### Files in a sandbox

A sandbox has no listener, so each of those requests is one stream of
**`/payday.AssetBridge/Fetch`** on the page's `app` connection. No `.proto` declares
the method: this is its definition, and `asset/bridge.go` and
`ts/src/sandbox/assets.ts` are its two ends. It is a stream in both directions, and
**every message, each way, is a `google.protobuf.BytesValue`**.

| | first message, the head | then |
| --- | --- | --- |
| page to server | `{"method", "path", "headers", "length"}` | the body, and the half-close |
| server to page | `{"status", "headers"}` | the body, and the stream's status |

A head is JSON in UTF-8, alone in its message.

| field | | |
| --- | --- | --- |
| `method` | string, required | as HTTP writes it: `GET`, `POST` |
| `path` | string, required | a path on this server: it begins with one `/` |
| `headers` | object of arrays of strings, optional | `{"content-type": ["application/json"]}`. Names in any case |
| `length` | number, optional | the body's length in bytes, not negative. Absent, the body is read to the half-close. The page sends it with every body |
| `status` | number, required | the final HTTP status. A 1xx is not sent |

- **A body is cut into messages of at most 64 KiB** (65 536 bytes), and an empty one
  has none. Each end takes the pieces as they come, of any size; a file is never one
  message.
- **The server hands the request to what serves files over HTTP**: the same routes,
  limit and answers. The caller is in the head's `authorization`, and the request is
  admitted by the unary chain as `/payday.AssetService/Upload` or `/Download`. The
  stream itself names no caller, so what authenticates streams has to let it pass.
- **A refusal is an answer.** `401`, `404` or `413` is a status in the head with the
  JSON above as the body, and the stream ends `OK`. The answer may come before the
  request's body is all sent: a `length` over the limit is refused with none of it
  read.
- **A body shorter than its `length`** is one that did not arrive, and nothing is kept
  of it. What is past `length` is not read.
- **The stream ends `OK` once an answer was written whole.** One cut short, by a
  failure or because it is less than its own `Content-Length` says, ends
  `Unavailable`. The answer to a `HEAD` says a length and has no body, and is whole.
- **What is not a request ends the stream `InvalidArgument`**, with no head: no first
  message, one over 64 KiB or not JSON, no `method`, a `path` that does not begin with
  one `/`, a negative `length`.
- A page that stops cancels the stream. A server with no files has no such method, and
  answers `Unimplemented`.

(**G** `asset/bridge_test.go`; **P** `sandbox.browser.test.ts`, through `AssetClient`)

### Over HTTP

A real server speaks Connect to a page, and gRPC-Web, on
[the listener for browsers](guide/server.md#9-serving-a-browser). None of this is in a
sandbox. (**G** `web`)

- A call goes to `/<package>.<Service>/<Method>`. A unary one of Connect's is known
  by its `Connect-Protocol-Version` header, and without it is an ordinary request.
- The codes [have their statuses](guide/errors.md#what-status-a-code-is-over-http),
  and one message is at most what the server takes, 4 MiB unsaid.
- A page on an origin the deployment names may send every header above but one the app
  chose, with credentials, and read `ETag`, `Content-Range` and `Accept-Ranges`.
- A session's endpoint answers
  [an identity, 204, 401 or 503](guide/signing-in.md#what-the-endpoint-answers), and
  refuses in plain text.

## 6. What the page package relies on

None of this is said by a schema, and a server that breaks one fails nothing: a
screen is wrong. They are read off `ts/src/query` and `ts/src/store`.

1. **An identifier the page made is kept, and the same `Add` again is
   `AlreadyExists`.** A write whose answer was lost is sent again, and the page then
   reads the row by that identifier for the answer. An `AddMany` is the same, for each
   of its items. (**P** `writes.test.ts`)
2. **A row's version only grows, and no two states of it share one.** The store keeps
   the newer of two answers, and of two with one version, the later to arrive.
3. **An answer that carries a row and was asked with no `select` carries all of it.**
   That is every `Add`, `Patch` and `Apply`, every item of a `Watch`, and every RPC an
   app wrote that answers an entity. A field missing there is cleared on the screen.
4. **An answer to a `select` is what was asked**, the version included: the page adds
   it to every select it sends. A row that comes without it reads as older than any.
5. **A neighbour that is only a reference has its key and nothing else**, but for a
   time, which proves nothing. Anything else in it is taken for the row.
6. **The names are what the page goes by**: `Add`, `AddMany`, `Get`, `Erase` and
   `Watch`; `items`, `next`, `after`, `filters`, `ref`, `select`, `id` and `value`;
   `<Entity>Select`. The generated contract has them, and an RPC an app adds under one
   of the names has to mean the same.
7. **`Erase` may be sent twice**, and the second is an answer and not a refusal.
8. **A write that was answered is seen by the next read.** The page reads its lists
   again at once.
9. **A stream says it is open**, by its headers or its first message, without waiting
   for a change. Until then, the page does not call the query live.
10. **The codes mean this**, for a stream that ended and a read that failed
    ([the rule in full](guide/client.md#when-the-stream-ends); **P** `live.test.ts`):

    | | the page |
    | --- | --- |
    | `Unauthenticated` | waits for another credential |
    | `Unimplemented` | takes it for absent, and does not ask again |
    | `InvalidArgument`, `NotFound`, `PermissionDenied`, `FailedPrecondition` | takes it for final |
    | anything else | asks again, with a growing wait |

11. **A refused write was judged**, and a page never sends it again, unless it is
    `Unavailable`, `Canceled`, `DeadlineExceeded` or `Unauthenticated`, or carries a
    `RetryInfo`. A server that did the work does not answer with one of the first four
    of its own accord. (**P** `writes.test.ts`)
12. **`next` is never one the walk has seen**: `all` and `useList` take that for an
    error. A page with no rows and a `next` is followed.
13. **A `payday-identity` nobody reads is harmless**: it is on every call.

## 7. Optional parts

An app opts into these. **Absent is compatible**: the page finds that out as below and
does without. **Present, a part follows this page.** An app that uses one needs a
server that has it.

| part | a page finds it absent by |
| --- | --- |
| a verb of an entity | no such method in the generated service |
| a verb the schema closes | `Unimplemented`, `METHOD_CLOSED` |
| `Patch` and `Apply` to callers | the same |
| live streams | `Unimplemented`, `NO_BROKER` |
| `ResourceService`, or a filter on its `Watch` | `Unimplemented`, no reason |
| search | `Unimplemented`, no reason; one type that declares none, `InvalidArgument` |
| files | in a sandbox, `Unimplemented` from the bridge; over HTTP no such route, a 404 |
| uploads straight to a store | an ask answered with a path and not a URL |
| notifications, [the past](guide/past.md), [entitlements](guide/entitlements.md) | no such service generated; one that is and is not registered, `Unimplemented` |
| [accounts](guide/accounts.md) | nothing to find: the app's own header and methods |
| sessions, an issuer's sign-in | no such route. Never in a sandbox |

There is nothing to ask what a server can do, nor which version it is.

## 8. How it is judged

By payday's page-side suites, run against the other server. What they need of it, how
they are pointed at it and what each covers is
[`internal/apptest/ts/CONFORMANCE.md`](../internal/apptest/ts/CONFORMANCE.md). They
use payday's test app, so an implementation builds that app from its schema.
**Passing them, unchanged, is the claim** of being compatible.

They hold less than this page says. Until a suite holds a rule, an implementation
answers for it by reading:

- **Connect from TypeScript.** The server suites speak gRPC from Node, so nothing on
  the page's side tries what a page speaks to a real server.
- **What only Go tests hold**: closed methods; cursors, orders, ranges and maps of a
  `List`; the depth of a `select`; the order of versions; `ResourceService/Watch`; all
  of notifications; the limits of a search; Connect's JSON, statuses and CORS; the
  session's codes, an issuer's sign-in, accounts and representing.
- **A worker's own duties** past a plain start: the time limit, `exited`, and a door
  that is not there.

## 9. What payday does not do yet

A row goes when the work lands.

| | today | tracked in |
| --- | --- | --- |
| the descriptor | `start` takes `url`, `worker` and `name` one by one. A page that asks for no cache, no progress and no steps hands the worker the module's URL and not the module | payday#598 |
| doors | payday's sandbox has one door, and it serves `Patch` and `Apply` open. There is no `box.dev`. It waits for a release of the transport | payday#596 |
| details of a refusal in a sandbox | the published transport drops them on the page's side, so `violations`, `reasonOf` and `retryAfter` find nothing there. Files are not affected. Fixed on the transport's main and not released; the browser suite has a case that is expected to fail until it is | lesomnus/grpc-dgram#54 |
| the templates | what `pd sandbox init` writes has no descriptor and no doors. It waits for a release of the page package | payday#596 |
