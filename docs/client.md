# The browser

Two things a payday app does that most gRPC frameworks stop short of: it serves
a browser, and it compiles into one.

[The page guide](guide/client.md) is how to use the client. This is the
architecture — the transports, the sandbox, and the layering of the store.

- [1. Two transports, and why](#1-two-transports-and-why)
- [2. The whole app in a page](#2-the-whole-app-in-a-page)
- [3. The client is a replica](#3-the-client-is-a-replica)
- [4. A window on both halves](#4-a-window-on-both-halves)
- [5. What is forced and what is not](#5-what-is-forced-and-what-is-not)

## 1. Two transports, and why

gRPC is not a protocol a browser speaks. Not a missing library — a thing the
platform does not expose. So payday serves both:

- **real gRPC over a socket**, for machines
- **Connect and gRPC-Web**, for pages — [`payday/web`](../web)

They are the same `*grpc.Server`. `web.New` transcodes; it is not a second
stack. Same handlers, same interceptors, same wall, and no second door for a
rule to be missing from.

### The reversal

This document originally chose drpc-over-WebSocket for production, on the
grounds that Connect would make the sandbox and production use different client
libraries. **That premise was wrong.** `grpc-dgram`'s TypeScript port *is* a
Connect transport, so either way the client library is Connect-ES and only the
transport swaps.

With the premise gone, three things were left on the scale:

| | drpc over WebSocket | Connect / gRPC-Web |
| --- | --- | --- |
| sandbox vs production | byte-identical wire | different wires |
| credentials | **per connection** (handshake cookie) | **per call** |
| infrastructure in front of the browser | knows nothing about it | it is just a POST |

The second is decisive. A credential carried on the handshake means a token that
expires mid-connection changes **nothing** — the connection goes on being
trusted — so expiry has to be built as a separate mechanism that cuts the stream.
Per-call credentials do not have that problem at all.

The third is real too. What is actually in front of a browser is a CDN, a WAF, a
reverse proxy — things that understand HTTP and not gRPC framing. Connect is one
POST with `Content-Type: application/json`, so devtools read it, a HAR captures
it, and **a request the page sent can be replayed from a shell**.

What is lost is the first row: the sandbox no longer runs the same wire as
production. Everything above the transport is identical, so what escapes is a
defect in the wire itself.

## 2. The whole app in a page

The sandbox is the entire server — gate, wall, trail, ent, SQLite — compiled
`GOOS=js GOARCH=wasm` and running in the browser. The page talks to it over a
message port instead of a socket.

```
page ── Connect transport ── message port ── worker
                                              ├ the app, as wasm
                                              └ SQLite, as wasm
```

What it is for:

- **A demo that needs no backend.** A link, and the app runs.
- **Tests of the real stack** with no database to start.
- **Proof that the runtime assumes nothing.** No file system, no listener, no
  network. CI builds `GOOS=js GOARCH=wasm go build ./...` for exactly this, and
  the sandbox test says the thing it builds actually runs.

### What it costs, measured

payday's own sandbox, built from `internal/apptest` — twelve entities, 114
messages, Go 1.26. Each row below is a build of its own, and what it was built
from is written down because that is what the numbers move with.

| | raw | brotli |
| --- | ---: | ---: |
| the Go runtime alone | 1.8 MB | 0.5 MB |
| \+ the generated messages | 22.5 MB | 3.8 MB |
| \+ the generated servers | 38.4 MB | 6.4 MB |
| the whole thing | 67.8 MB | **10.7 MB** |

The second row reads as "the generated messages cost 21 MB", and that is the
wrong conclusion. Taking it apart:

| | adds | at |
| --- | ---: | ---: |
| a `main` that prints | — | 1.8 MB |
| `proto.Marshal` of a `Timestamp` | +5.8 MB | 7.5 MB |
| `import _ "google.golang.org/grpc"` | **+11.6 MB** | 19.2 MB |
| every message and service this app generates | +3.3 MB | 22.5 MB |

**The generated code is 3.3 MB of it.** It comes from 617 KB of `*.pb.go`: 114
messages over twelve entities — each one's requests, its ref and its select, and
a filter for the five that declare a list — plus the stubs that serve them. That
is a fivefold expansion into wasm, which is what Go costs anywhere.

**gRPC is 11.6 MB, and a blank import pays all of it.** Not `grpc.NewServer()`
— the import. grpc-go's packages register codecs, resolvers and balancers into
global tables from `init()`, so nothing in it is dead and the linker keeps the
lot. The generated `*_grpc.pb.go` imports it for `ServiceRegistrar` and
`ServiceDesc`, so **the sandbox carries a gRPC server it never serves from**:
calls arrive over a message port.

Nothing short of generating a second set of stubs recovers it, and a second set
of stubs is a second implementation — see below. So it is a cost this takes
knowingly, and it compresses like the code it is.

**What a page cannot use is not linked, and a test says so.** The same rule cuts
the other way: an import is linked whether anything calls it or not, so an engine
only a process uses is imported only by what only the process imports — the
database driver, the migration engine, and CEL, the language a Watch filter is
written in. CEL was 10 MB on its own when the generated code brought it in
through `payday/resource` (payday#163); it is `resource/resourcecel` now, which an
app's `cli` imports and its sandbox does not. `TestTheSandboxCarriesNoEngine`
lists this app's sandbox under `GOOS=js` and fails on any of them. In your app
`pd sandbox build` does: it lists the sandbox the same way before it compiles, and
does not build one that imports Atlas, your `internal/ent/migrate`, or payday's
SQLite or PostgreSQL driver for a process, saying which imports lead there. What
else yours is not to carry it is told, each an import path in the patterns of `go
list`:

```sh
$ go tool pd sandbox build --deny 'cel.dev/...' --deny github.com/acme/app/billing .
```

**A method called by index costs every method, and no list of packages shows
it.** A program that can reach `reflect.Type.Method`, or `MethodByName` with a
name the compiler cannot see, is one in which the linker has to assume that any
exported method of any type converted to an interface may be called by name, so
it keeps all of them, in every package. The page works and is larger. The call
was in ent, which a sandbox has to link: the generated client's `runtime.go`
makes the schema's fields at init, for their defaults and value scanners, and
every field it made listed its type's methods that way. It was 24 MB of this
sandbox's 63 (payday 1b4425d, Go 1.27; 39 MB without it), and every app has paid
it since payday's `Audit` took a column default, which put the schema in every
app's `runtime.go` (payday#87). protobuf-orm/ent's loader lists them now, for
codegen alone (protobuf-orm/ent#20), and `TestTheSandboxLetsTheLinkerPruneMethods`
links this app's sandbox with the linker's dump and fails on any function in it
that calls a method by index (payday#170).

**The Go runtime is 1.8 MB — 2.6%.** Which is the whole answer to making it
smaller by using a smaller Go.

The vite config `pd sandbox init` writes compresses on `vite build`, so a demo
link is about 11 MB rather than 68. `npm run dev` reads the file off disk and
compresses nothing, because there is nothing to save.

The build loop is not the problem either. On a 2022 laptop, changing one line:

| | |
| --- | --- |
| nothing (cached) | 1.6 s |
| `wasm/main.go` | 1.3–1.8 s |
| something in payday's runtime | 2.5 s |

### Why not TinyGo

It is the obvious idea and the tables above are why it is not taken. TinyGo's
size advantage is a smaller runtime, no reflection metadata, and harder dead
code elimination. Here the runtime is 1.8 MB of 67.8, and the other 66 MB is
grpc-go, the protobuf runtime, ent and generated code — all of which lean on
exactly the reflection TinyGo does without, and the largest single piece of
which is a dependency's `init()` tables rather than anything payday wrote.

Past that, it would not compile: `google.golang.org/protobuf` under
`API_OPAQUE` depends on `protoimpl`'s unsafe field offsets, `grpc` needs `net`
and `crypto/tls`, and `database/sql` reflects to scan a row.

The design argument is the stronger one. **The sandbox is worth having because
it is the same server.** A build needing a different protobuf runtime, a
different SQL layer and no gRPC would be a second implementation, and the
first thing a second implementation does is disagree with the first — which is
the thing this exists to make impossible.

The third reason a sandbox is worth having — proof that the runtime assumes
nothing — earns its minute. The first time the sandbox was ever loaded in a
page, three things were wrong — no broker named, nothing seeded, no interceptors
— and every one of them compiled, linked and started. **A `main` that is built
and never run says nothing at all.**

### Getting one

```sh
$ go tool pd sandbox init .
```

It writes `wasm/main.go` — the second entry point — with the sandbox's tables
beside it in `wasm/schema`, and the page's half:
`ts/src/sandbox-server.ts`, `ts/src/sandbox-worker.ts`, `ts/src/sandbox.ts`,
`ts/src/sandbox-page.tsx`, a `ts/vite.config.ts` carrying the two settings the
page needs plus the compression a demo build wants, and a `ts/.gitignore` for
what the build below writes. Then it prints
what is left to type, the build among it, which is not run for you because it
fetches a module and writes tens of megabytes. The build is a command of its
own, run again after every change to the Go:

```sh
$ go tool pd sandbox build .
```

It copies the toolchain's `wasm_exec.js` into `ts/public/` and compiles
`wasm/` for `js/wasm` to `ts/public/app.wasm`, with `-tags grpcnotrace`, using
the `go` the app's directory resolves; the compiler's output is its own, and a
build that fails, or [is refused](#what-it-costs-measured), is a non-zero exit. It is the second half of an install step,
after the page's packages ([a tool that starts the
page](guide/client.md#a-tool-that-starts-the-page)).

**The tables are a script**, `wasm/schema/schema.sql`, and not ent's `Create`,
which would link the migration engine into the page: 9 MB of Atlas in a fresh app.
The script is written from the app's schema by the test beside it, once before
the first build and again after every change to the schema:

```sh
$ PDTEST_UPDATE=1 go test ./wasm/schema
```

`go test ./...` fails while the script is not the schema ent would create.
A sandbox built before it is written says so as it starts.

**`pd new` does not write it, and that is a decision.** `wasm/main.go` imports
`github.com/lesomnus/grpc-dgram`, which becomes a *direct* requirement of your
app — a module payday itself does not depend on. An app that is only a server
should not acquire one by scaffolding. (`pd new` writing `ts/` to everybody is
not the same imposition: an unused directory costs nothing, and an unused
module requirement is in `go.mod`, in the sums, and in every audit of what the
app depends on.)

So there is one path to a sandbox whenever you want one, which also means it
cannot rot: an app that started without a page and grew one runs exactly what a
new app would have run.

`ts/vite.config.ts` already exists, so it is replaced only when it is still
byte-for-byte what `pd new` wrote. Otherwise the two settings are printed for
you to add — payday does not edit a file a person wrote. `ts/src/main.tsx` is
held to the same rule, and what differs is one line: how the page reaches the
app, which with a sandbox is `ts/src/sandbox-page.tsx` when the page is served
with `VITE_PAYDAY_SANDBOX` set — payday's screen and overlay, a transport that
calls as whoever signed in, the file client's `box.assets`, the store named
for the generation, and the developer panel writing over `box.dev` — and the
server otherwise. It is a dynamic `import()` on a value Vite writes into the build, so a build for a real server drops it, and
none of the sandbox is in it: CI builds the page both ways and looks. See [the
guide](guide/client.md#what-the-sandbox-needs-checked) for the variable.

`pd doctor` checks five things about a sandbox, and says nothing to an app that
has none:

- **cross-origin isolation** in `ts/vite.config.ts`, without which there is no
  `SharedArrayBuffer` and SQLite cannot run in a Worker
- **`@lesomnus/grpc-dgram` kept out of pre-bundling**, because the worker URL it
  builds resolves into `.vite/deps/`, where there is nothing
- **both worker imports in one file**, which is what puts them in one realm
- **`ts/public/wasm_exec.js` byte-equal to the toolchain's**, since it is the JS
  half of the Go runtime and is version-coupled to the compiler that built the
  module
- **`@lesomnus/grpc-dgram` at 0.1.4 or later**, which the page package asks for: an
  older worker serves `box.dev` by the `app` door, so the panel's edits are refused,
  and a refusal in the sandbox arrives without its details

Each of the five fails in a way that does not name its cause, which is why they
are checked and not merely written down.

A page mounted under a path -- a console at `/console/`, say -- has a sixth,
which is not checkable because only the page knows its base. `wasm_exec.js` is
loaded by URL and the default is the origin's root, so the copy that went to
`/console/wasm_exec.js` with everything else in `public/` is not where the
instance looks. The [`sandbox-server.ts`](#what-the-page-needs-from-the-app) that
`pd sandbox init` writes says where, by Vite's `BASE_URL`, and one of your own has
to. Leaving it out fails the start at once, in the worker, and in a way that does
not say "base": a host that answers the root's 404 is reported as `GET
/wasm_exec.js failed`, with the line to copy it, and a dev server that answers
an unknown path with the page is reported as `Unexpected token '<'`, which is
the worker reading HTML as JavaScript.

### What the page needs from the app

`@lesomnus/payday/sandbox` is the part that does not vary:

```ts
import { start } from '@lesomnus/payday/sandbox'

import { server } from './sandbox-server.js'

const box = await start({ server })
const c = app(box.transport)          // the same `app()` the real server gets
```

**`server` is the one thing that names an implementation.** A sandbox server is a
worker that boots a server, and what is behind the worker is its implementation's
business, so the module that describes one is small, and the code that starts it
is the same for any:

```ts
// sandbox-server.ts
import type { Server } from '@lesomnus/payday/sandbox'
import worker from './sandbox-worker.ts?worker&url'

export const server: Server = {
	name: 'fleet',
	worker,
	url: import.meta.env.BASE_URL + 'app.wasm',
	wasmExec: import.meta.env.BASE_URL + 'wasm_exec.js',
}
```

| | |
| --- | --- |
| `name` | the app's, which keeps its shared data, lock and channel from another sandbox's of the origin |
| `worker` | the script of a module worker that boots the server |
| `url` | the main wasm module, which the page fetches and hands the worker compiled |
| `wasmExec` | for a server in Go alone: where `wasm_exec.js` is, when not at the origin's root |

`wasmExec` is there because Go's worker has no other way to be told, and the page
that starts a server should not have to know it is Go's. The mode, the callbacks
and `readyTimeoutMs` are the page's wishes and stay beside `server`. `name` may be
given there too, to run one server twice.

The file is an implementation's to write, and `pd sandbox init` writes the one
above for the app. What the worker has to do is in [conformance.md](conformance.md).

**The worker is imported with `?worker&url`**, which Vite answers with the URL of
the worker built, its imports bundled, in `vite build` as on the dev server.
`new URL('./sandbox-worker.ts', import.meta.url)` runs on the dev server alone:
to `vite build` it is an asset, so the file's own TypeScript is inlined as a
`data:` URL and the worker fails at once.

It answers with a `Transport` and not a client, because payday cannot name your
services — `client.ts` is what knows them, and it takes a `Transport` like any
other. That is the whole reason a sandbox is worth having: the code that runs
against it is the code that runs against the server.

**Wrap `box.transport` rather than dialing `box.sock` again** if you need to add
a header. A second transport is a second connection nobody asked for, and if
`@lesomnus/grpc-dgram` ever resolves to two copies — payday's TypeScript linked
by path, say — the socket and the transport come from different ones. That is
not a type error. It is a refusal arriving with no status, so `NotFound` reads
as `Unknown` and nothing else in the run looks wrong.

**`box.dev` is the same server with `Patch` and `Apply` open**, for the developer
panel. `box.transport` closes them, as the real server does, so a screen that works in
the sandbox is not one that fails deployed. See [the
guide](guide/client.md#the-two-doors-of-a-sandbox), and
[conformance.md](conformance.md#3-doors) for what any server owes it.

### Two servers on one page

A UI of two apps starts both, each with its own `name`, worker and module, and
they share nothing: a lock, a channel, a generation, a directory and a worker
each.

```ts
import { server as fleet } from './fleet/sandbox-server.js'
import { server as billing } from './billing/sandbox-server.js'

const [a, b] = await Promise.all([start({ server: fleet }), start({ server: billing })])
```

The second app's module goes beside the first's, from the second's checkout:

```sh
$ go tool pd sandbox build -o ../fleet/ts/public/billing .
```

which writes `app.wasm` and that Go's `wasm_exec.js` there, for `url:
'/billing/app.wasm'` and `wasmExec: '/billing/wasm_exec.js'`. In React each app
has a `<Provider>` over its own subtree, and one component reads one of them. What
is left to do by hand is in [limits.md](limits.md#the-browser).

### Saying how far along it is, and not fetching it twice

The module is 68 MB raw and about 11 MB compressed, so a cold load is seconds
in which the page has nothing to show, and a reload should not repeat it.

```ts
const box = await start({
	server,
	onProgress: (v) => setGot(v),        // { loaded, total, from, keeping }
	onBoot: (v) => setStep(v),           // { step, error?, at? }
})
```

payday fetches the module itself and compiles it from the stream as it arrives,
so watching costs only the counter. What reaches the worker is always a compiled
`WebAssembly.Module`, which is structured-cloned by sharing the compiled code
rather than copying 68 MB, and never a URL, which a worker would resolve against
its own script.

**The browser's own HTTP cache does not keep a module this size.** A cache
backend drops any single entry over a fraction of the whole cache, so it is
never stored, and every reload is the entire download again. Nothing looks
wrong while this happens: the dev server sends `Cache-Control: no-cache` with an
`ETag` and answers `304` to a conditional request all day, and the browser never
sends one, because it has nothing to ask about.

So the module is kept in the **Cache API**, which is subject to the origin's
storage quota — gigabytes — and the freshness question is asked by hand: the
stored response's `ETag` goes out as `If-None-Match`, and `304` means the stored
one is still the server's answer. Rebuild the module and the validator changes
and it is fetched again, so a stale sandbox is not something this can leave you
with. `cache: false` turns it off; `cache: 'some-name'` picks the store.

| | what the page transfers |
| --- | ---: |
| first visit | 68 MB |
| every visit after | 300 B — the `304` |

**`keeping: false` is the one to put on the screen.** The Cache API is a secure
context feature, so it is there on `https://` and on `localhost` and it is *not*
there on `http://192.168.x.x:5173` — which is what a container's dev server
looks like reached from the host by address rather than through a forwarded
port. Nothing about a download that repeats says the address it was asked for is
the reason, so the page should: payday falls back to fetching every time and
says so rather than failing.

The other two fields are about the bar itself. `total` is **0 when the length is
not knowable**, which is a state a bar has to have rather than a number to
substitute for: a chunked response declares no length, and one that declares a
length *and* a `content-encoding` counts compressed bytes in the header against
decompressed ones in the stream. And `from` is `cache` when the bytes are the
ones kept from last time — worth saying, because reading 68 MB off a disk fills
a bar exactly like downloading it does, and somebody watching that on a reload
concludes the caching is broken.

**A full bar is not the end, and an empty `total` never fills one.** The last
call is `(total, total)` only when `total` is known; a `.br` served by a static
host — what the template's `vite build` writes — has `total` 0 for the whole
download, and a count alone never says it finished. Either way the wait is not
over: the compiler finishes, a worker starts, and the program runs its init and
seeds an empty database. So the end of the bytes is said, with the rest of the
wait, by `onBoot`:

| `step` | what the page is waiting for |
| --- | --- |
| `loading` | the module: `onProgress` is told the bytes until the next step |
| `compiling` | every byte is in; the compiler is finishing — most of the wait when the bytes come off the disk |
| `starting` | the server: a worker, the Go runtime, `init`, the schema and the seed |
| `waiting` | `shared`: another tab's server, or the lock to start one; where every tab starts |
| `retrying` | a server failed; `error` says why, `at` when this tab tries again, if it knows |
| `ready` | connected: a call made now is answered |

Each step is told once, in order, from the moment `start` is called — so it is
what a loading screen draws before there is a `Sandbox` to read `state` off —
and not only then: in `shared` a tab that takes over in the middle of a session
says `loading` and is told `onProgress` again, since it loads the module afresh,
and every tab ends on `ready`. A failure that nothing will try again is not a
step: `start`, or the `reset()` that met it, rejects with it.

`starting` is held to a limit, grpc-dgram's ready timeout: ten seconds unless
`readyTimeoutMs` says otherwise, and 0 for none. **It includes the seed.** The
program `pd sandbox init` writes makes the schema and the first rows before it
serves, so a server that answers has its rows, and the clock runs from the
worker being handed the module to that point. An app whose seed is large raises
it; the symptom of one that has not is a first visit that fails with `no
globalThis.drpcServe after 10000 ms` and a reload — on a kept database, which is
not seeded again — that does not.

**`ready` is a server that answers**, and a page need not make a call of its own
to find out. The program publishes its entry point only once every service is
registered and the seed is in — `Serve` is the last line of `main` — and the
port a tab's first call goes out on is bound by the program in the turn it is
handed over, so nothing posted on it is lost. A follower's first call goes to
the leader on the same channel as its request for the connection, after it, in
order. What can still happen to that call is what can happen to any call: the
tab running the server goes in between, and the call ends `Unavailable` at once.
`sandbox.browser.test.ts` makes a call the moment `start` answers, in a tab of
its own, as a leader and as a follower.

**A start can be abandoned.** `signal` rejects a pending `start` with the
signal's reason and takes back what it took — the download, the worker and the
program in it, and in `shared` the locks and the channel — so a `start` after it
in the same page is a first one. It is what a component that starts the sandbox
in an effect needs, since React runs an effect twice under StrictMode: a first
start left running would be a second server in the page, and in `shared` one
holding the files' store the second is about to open. Once `start` has
answered, the signal does nothing; `close()` stops a sandbox that started.

### A screen and an overlay payday draws

Every app that ran in the sandbox was drawing the same wait and the same
controls — a loading screen, a start deadline and its retry, a reset button —
and guessing at the parts the runtime did not say yet, such as estimating
"starting" from a byte count. `@lesomnus/payday/react/sandbox` is that, drawn
once over what is above: `onBoot` and `onProgress` for the wait, `state` and
`watch` for where a tab stands, `reset` and `reachable` for the controls. [The
guide](guide/client.md#a-loading-screen-and-an-overlay-ready-made) is how to
mount it. Three things about it are decisions:

**Hooks under components, labels over both.** The logic — the start under
StrictMode, one reset at a time, the state through `watch` — is hooks that draw
nothing, and the two components draw them in shadow roots of their own, as
Devtools does, where the page's CSS does not reach.
An app with its own design system takes the hooks; one with its own
translations hands each component its `labels`. Neither forks the part that is
not about looks.

**"Only in the sandbox" is a `Sandbox`, not a flag.** The overlay takes the
sandbox and renders nothing without one, and the runtime has no mode to ask —
an app called `start` or it did not. A build for a real server keeps the import
behind its own switch, as a dynamic `import()`, and carries none of it.

**What it says is what the runtime can say.** Storage is read off `state.role`:
`solo` is a server of the tab's own, in memory; `leader` and `follower` are the
shared server, which keeps its database in the origin's private file system.
`solo` does not say whether `tab` was asked for or `shared` was and could not be
had — the runtime says that once, on the console — so the overlay says what is
true either way: in memory, until a reload. The reset's confirmation states the
scope `reset()` has: the server's database and files, in every tab sharing it,
and not the cached module or what the page keeps itself. And the offline switch
is labelled as this tab's, because `reachable` is.

What a page does on a new generation is not decided inside it: the overlay
tells `onGeneration`, and the app chooses — the template starts the page
again at its root, from `follow` in `sandbox.ts`, which watches the sandbox
itself rather than the overlay.

### What the sandbox is not

It is not the local store. They get confused because both put data in the
browser, and they are different things:

| | Sandbox | Local store |
| --- | --- | --- |
| what runs | the whole server | a cache in front of a real one |
| the database | SQLite, in a worker | a memory replica, mirrored to IndexedDB |
| when it is used | demos, tests | always |
| is there a server | no | yes, and it is the truth |

An app uses the store every day and the sandbox when it wants to run without a
backend.

### One server for every tab

`start({ mode: 'shared' })` gives every tab of an origin that names the same
sandbox (`name`: the server's, or the app's in what `pd sandbox init` writes, and
`payday` when neither says) one server, so two tabs can be two people
using one app: a row one writes is a row the other reads, and a `Watch` in one
hears it. `tab`, the default, is a server per tab and is what the sandbox always
was.

It is one server rather than one database under several because a `Watch` is
told of a change by the server's memory, which no second server shares. So one
tab runs it — whichever holds the Web Lock `payday-sandbox:<name>`, which
every tab asks for and keeps asking for — and the others reach it through
that tab, over a `BroadcastChannel` of the same name. The lock is the only
thing that decides who runs it, so there are never two; a tab loads the module
only once it holds the lock.

What crosses between tabs is **drpc frames**, not Connect calls. The tab that
runs the server moves bytes; every other tab has the same `createDrpcTransport`
over a connection it is the client end of. The alternative, relaying calls,
would have the leader decode and re-encode every method of the app and build a
protocol of its own for streams, cancellation and error details, all of which
drpc already is. A call's headers go with the call, so each tab calls as
whoever it says it is.

When the tab running the server goes — closed, reloaded, or discarded by the
browser for being in the background, which is the same thing to a lock — the
next tab in line takes it, says so before it has loaded anything, and starts a
server. A background leader the browser only throttles keeps the lock and keeps
serving: what is slowed is its timers, and a relay is messages. For every tab that is a **disconnection**:
calls and streams in flight end `Unavailable`, and the sandbox sends nothing
again. `queries.send` sends again the writes it keeps, by its own rule. The new
server opens the database the last one kept, so `state.generation` stays what
it was: a change of leader loses nothing. `state` and `watch` say all of this;
`reachable` keeps its meaning, and a call goes out only when it and
`state.connected` both hold. `reachable` is **this tab's**: it cuts this tab's
own calls and tells no other tab, and a leader that is "offline" still relays
the others'.

A tab that arrives asks the origin, with a `HEAD` and the leader's `ETag`,
whether the module the leader runs is still the one it serves. If it was
rebuilt, the leader checks for itself and hands over, and whoever takes the
lock loads the new one; otherwise a reloaded page would talk to the previous
build for as long as an older tab stayed open.

Sharing takes Web Locks, `BroadcastChannel`, `localStorage` and the origin
private file system, and Web Locks and the file system are a secure context's,
so a page at `http://192.168.x.x:5173` cannot share: it runs a
server of its own, in memory, says so once on the console, and `state.role` is
`solo`. That is the sandbox alone: the page `pd new` writes does not open there,
since the name of its local store is a digest, and `crypto.subtle` is a secure
context's too. Use `localhost` or `https://`.

### What a shared sandbox keeps

In `shared` the database outlives the server (payday#437), and so do the files
its rows refer to. Both are in the origin's private file system (OPFS), in the
generation's directory:

```
payday-sandbox/<name>/<generation>/sandbox.db     the database (and SQLite's -journal beside it)
payday-sandbox/<name>/<generation>/files/         the files: flob's OPFS store
payday-sandbox/<name>/<generation>/files/LOCK       held by the server that has the store open
payday-sandbox/<name>/<generation>/files/data/…     one file of bytes per blob
payday-sandbox/<name>/<generation>/files/blob/…     which data file holds a digest
payday-sandbox/<name>/<generation>/files/refs/…     which namespace (`asset-<tenant>`) has it
```

The store's own layout is flob's (`opfs.md` in flob); payday names only the
directory, `files`, which is its own so that the store's names and SQLite's
never meet.

**payday tells the server one thing about its data**, as it starts it: the
environment variable `PAYDAY_SANDBOX_DIR`, the directory of the generation —
`/payday-sandbox/payday/3f9c0a1e5b2d4c87`. Absent or empty, the server keeps
everything in memory, which is `tab` mode and every sandbox before this. Set,
it opens `file:<dir>/sandbox.db?vfs=opfs`, puts the schema and the first
rows only into a database with no table in it, and keeps its files under
`<dir>/files`. Every
server honours it — one that is not Go, Paydirt, reads the same variable. It is
not the whole of what a server owes the page: the worker's messages, the wire on
a port, the files' bridge, the credential and the first rows are the rest, in
[conformance.md](conformance.md). For this part
`config/dbsqlite3wasm` has the three things a Go server needs, `SandboxDsn`,
`SandboxFiles` and `Empty`. The page owns the generations and everything above them; the server
owns what is inside the directory it is given.

**The page's own values go beside it.** `start({ env })` hands the server
variables of the page's choosing, in either mode — what a server that takes its
callers, seed rows or policy at start needs, Paydirt among them, and what a test
page varies without rebuilding the module. They are the page's configuration of
its server, so in `shared` the server starts with the `env` of whichever tab
leads, and a tab that passed other values gets the leader's: pass the same in
every tab. Names starting with `PAYDAY_SANDBOX_` are the sandbox's and `start`
rejects them, since a page that set the directory would point two generations
at one database; the sandbox's value is laid over the page's in any case.

**The `opfs` VFS, not `opfs-sahpool`.** The tab that runs the server changes,
and the worker the last one started can still be alive when the next opens
the file: `opfs` lets two workers open one file in turn, and `opfs-sahpool`
holds its handles for as long as its worker lives, so the second is refused
at once. `opfs` needs cross-origin isolation, which a sandbox has anyway.

**A generation is a directory**, so a new one is an empty database by
construction, and nothing is cleared in place. The leader decides which one
before it starts the server, from a record it keeps in `localStorage` under
`payday-sandbox:<name>` — only the lock holder writes it:

```json
{"generation": "3f9c0a1e5b2d4c87", "validator": {"etag": "W/\"…\""}, "up": true}
```

The same module, on data a server came up on, is the same generation. A new
one is started for:

- **a module with another validator** than the one that made the data — its
  `ETag`, or its `Last-Modified` where it has none. A rebuilt server may have
  another schema, the page links no migration, and an old database opened by
  it would surface as SQL errors. The validator and not a hash of the schema,
  because a page has nothing to ask a server before it is up: a program that
  exits on the way up reaches the page only as "exited". A module served with
  neither is never judged rebuilt; `reset()` is then the only way.
- **data no server came up on**: `up` is written once the server is up, so a
  tab closed while its server was seeding leaves `false`, and the next leader
  does not open a database with half a seed in it.
- **`reset()`**, from any tab. A follower asks the leader over the channel
  (`reset`, naming the generation it wants gone, so a reset already done is
  not done twice); the leader says it is going, stops the server and starts
  one on a new generation, and every tab sees a disconnection and then the new
  generation. It resolves once the calling tab is connected to it. In `tab`
  mode it is the tab's own server started again.

  It rejects, with the cause, if a server fails before then: the new
  generation's server not starting, or any start the asking tab is told failed
  while it waits — the next tab's to take the lock, on a generation of its own
  since the one that failed was never up, or a leader's whose server stopped
  before it acted on the reset. The leader goes on as for any server that
  fails, with `state.error`, a wait and another start. `reset()` again asks
  again, of whoever is up next, and rejects again if that start fails too; a
  leader that goes without failing — closed, or handing over to a rebuilt
  module — is not a failure, and the reset is asked of the next one. One is in
  flight per tab at a time, and a leader does one per reset however many tabs
  asked. Nothing new crosses between tabs for it: a follower learns of the
  failure from the reason a leader's `going` has always carried, so a leader
  of an earlier build — a tab opened before a deploy — tells it too, and a
  follower of an earlier build waits, as it always did, for a server of
  another generation.

  What a reset starts again is the server's: the database and the files, in
  every tab. The module kept in the Cache API stays, being the same build; so
  does whatever the page keeps of its own, an IndexedDB mirror of its store
  among them — see below.

As it starts, the leader removes every other generation's directory under the
name's, the files' store in it included. Best effort: one a worker still holds
a file in refuses. The files' store holds its `LOCK` for as long as its server
runs, and a reset removes the old directory the moment it has terminated that
server's worker, which the browser lets go of a few milliseconds later; so a
directory that refuses is tried again for up to two seconds, and one still held
after that is removed the next time. (In the browser test the directory has
been free by the time the sweep reached it.)

**Files are kept beside the database**, in the generation's directory, when the
database is kept — flob's OPFS store under `files/` — and in memory beside a
database in memory. A reset removes the directory, so a row and its bytes are
kept, reset and removed together, and a kept row never outlives its file. They
were in the database (`assets.database`, flob's tables beside the app's) until
flob had a store for that directory, and that did the same job at a price:
every upload a chunk a statement and every download a chunk a query, through
the page's one connection to a SQLite in another worker, while the page's
calls waited behind it. `assets.database` is still a configuration a server
takes, and a sandbox's `wasm/main.go` written before keeps its files there
until it changes (see `migrating.md`).

The store is **one server's at a time**: the server that opens it holds an
access handle on its `LOCK`, which the browser makes exclusive across every
worker and tab of the origin, and a second opener is refused. A follower runs
no server and never opens it. A new leader can find it still held for a few
milliseconds by the worker of the leader before, which the browser releases
a moment after the worker ends; `SandboxFiles` tries again for up to two
seconds, and after that the server exits with the reason —
`still held by another server` — in the console, and the page sees the start
fail as it sees any server that exits on the way up.

`state.generation` changing is the page's cue that what it kept is about data
that is gone. The `sandbox.ts` `pd sandbox init` writes starts the page again
at its root, which is the simplest thing that is correct — and the root rather
than the same URL, which can name a row the new generation does not have. A
reload drops what the page held in memory and nothing in IndexedDB, so the
`main.tsx` the sandbox runs opens the store with the generation in its identity
— `${identity}@${box.state.generation}` — and `deleteOtherDisks` takes the old
generation's mirror away: the page does not draw rows a reset removed while its
queries are on their way.

### Files, with no listener

A page uploads and downloads under the sandbox with the `AssetClient` it uses
against a server, given `box.assets` in place of the server's address — an
address that is no server's, `payday-sandbox:`, and a `fetch` that carries each
request over `box.transport` to the server in the page. There, the Go program
hands it to the same `asset.Handler` the process serves at `assets.path`
(`files.RegisterBridge(srv)` in `wasm/main.go`), so it is admitted by the
page's own chain as `/payday.AssetService/Upload` or `/Download`, held to the
same limit and kept in the same store, and the answer goes back as the handler
wrote it.

The carrier is one internal method, `payday.AssetBridge/Fetch`: a stream each
way of `google.protobuf.BytesValue`, the first message the HTTP head as JSON —
method, path, headers, length up; status and headers down — and the rest the
body, 64 KiB a message. Three ways were weighed, and this is the one that needed
nothing new under it:

- **A stream on the existing connection** (this). A follower's goes through the
  leader as its calls do, as drpc frames, with nothing added to the relay; a
  disconnection, a change of leader and a reset end it `Unavailable`, as they
  end a call, because it *is* a call to the transport; the flow control that
  paces a `Watch` paces a file, so 2 MiB of one is in flight at most. The
  request inside is a request, so it carries its own headers, as over HTTP —
  the stream is let past the stream interceptors (`asset.SkipBridge`), and the
  request is put to the unary chain by the handler, once.
- **A function the Go program exposes to its worker**, with message passing.
  It would need a second protocol between the page and the worker — framing,
  cancellation, back-pressure, errors — and, in `shared`, a second relay
  between tabs beside the one drpc frames already take: everything the stream
  has, written again.
- **A Service Worker answering `/files/*`.** It would make a plain URL work,
  `<img src>` among them, and it is the most machinery of the three: a
  registration with a scope, a lifecycle across reloads and builds, a page the
  worker does not control until the next load, and a way from the Service
  Worker to whichever tab runs the server. And a URL that opened a file
  without the page's headers would be a door the chain does not see.

Not a `.proto`: the method is declared in `asset/bridge.go` and `assets.ts` and
nowhere else, since a message of its own would be a type in payday's schema,
pushed to the registry and generated into every client, for two halves that
are both payday's. And not on a real server: `RegisterBridge` is compiled only
for `GOOS=js`.

What a file costs the page, for one of 20 MB. Up: the client hashes it a 4 MiB
slice at a time, then the bridge reads it a 64 KiB slice at a time as the
window opens, so beyond the page's own `File` it holds a slice and the 2 MiB in
flight; in the program, each message is copied out of the page and read by the
store as it arrives, and the store holds the file — memory or the database,
the store's own. In `shared` a follower's frames cross a `BroadcastChannel`,
which hands each to every tab of the origin, so each tab sees the 2 MiB in
flight pass, and the leader relays them. Down: the store's bytes are copied
into messages of 64 KiB and out to the page, the client collects the chunks —
20 MB — and makes one `Blob` of them, which the browser may copy once more
before the chunks are let go: about twice the file at the peak, as
`res.blob()` of an HTTP response can be. Nothing waits on the page's thread
longer than a chunk.

What it does not do is serve a URL: under the sandbox a row's `url` names
nothing a browser opens in a page, so a file is shown by a `blob:` URL of what
`download` answered. That works against a server too, where an `<img src>` of
the URL also works for a download admitted without a header
([files](guide/files.md#10-from-a-page)).

### Two imports that must share a realm

The worker imports the SQLite wasm module and the transport worker in that
order, in the same file. Splitting them puts them in different realms and the
`SharedArrayBuffer` handoff stops working — and the page needs COOP/COEP headers
for `crossOriginIsolated` to be true at all.

## 3. The client is a replica

The design's centre of gravity: **the calling code does not know whether an
answer is local or remote.**

The store, the query layer and the hooks are the ORM's, `@protobuf-orm/runtime`,
which `@lesomnus/payday` carries inside it. What is payday's on top is what a call
says of its caller, the `Watch` that keeps a query current, what a refusal means,
a device's queue, and the panel. An app imports payday's entries and not the
runtime: two copies of it would be two React contexts.

`payday/query` sits where the call goes, so it knows what was drawn from what.
When a row changes, everything that drew it re-renders. There are no
declarations — what a render asked for *is* its dependency.

### Why memory is the truth and the disk is the mirror

Reactivity needs a **synchronous read**: `useSyncExternalStore` takes a function
that answers *now*. IndexedDB cannot do that, so a store on top of it grows a
memory copy — and the moment there is a copy, that copy is the store and the
database is persistence.

So it is memory first, mirrored to IndexedDB, and never the other way round.

### Rows are not enough

A refresh that restores only rows still draws a spinner where a list was one
second ago, because **a list is an order and a membership** and neither of those
lives on any row. So the query layer mirrors its own answers under the same
identity (`Store.blob`), and restoration is **synchronous** — a reopened page
draws the list on its first frame.

The mirror is stamped with a digest of each entity's name, key, version field and
edges, and of its fields' numbers, names and types. A mismatch throws the whole
mirror away rather than reinterpreting it: an old shape read back as the current
one is a screen that is wrong with nothing having failed. A change inside a
message a row keeps whole, or to the values of an enum, is not in the digest, so a
mirror written before one is kept.

### A reply says what it was asked

A row in the store is the sum of the replies that carried it, and a reply
carries what its request asked: a `Get` or a `List` with a `select` answers the
fields it names, and one with none answers every field, each edge as its
reference. So the store is told what each reply was asked, and writes that: a
field asked for takes what arrived, and is cleared when nothing did; a field
not asked for stays as it is held, whatever the message reads there.

The second half is not a nicety. A scalar of an entity has implicit presence, so
a name nobody selected reads as an empty string, and a list that selects only
aliases would otherwise blank the names another page is showing. The first half
is what makes an edge or a moment the server cleared go away: it is absent from
the reply, and absence is an answer only where the field was asked for.

The query layer says it for every reply it takes in -- the select the request was
sent with, and an edge's own select for the neighbour it fills, as deep as it
goes. A `Watch` item and a write's answer were asked for nothing in particular,
and are the row whole. An app writing a reply itself says the same with
`store.answer`; `store.put` is a reply to a request with no select.

### Writes go the other way for the same reason

A write's **answer is the row**, so it goes into the store and everything drawing
that row is immediately correct — with no round trip and no invalidation rule.

What an answer cannot say is that a *set* changed, so the lists of whatever
entity the write touched are re-read — and only the ones currently drawn, since
an idle query re-reads when it wakes. Judging membership locally instead would
mean evaluating the server's filter and the server's order over a partial copy:
a new row that belongs on page 3 of a list this side holds two pages of either
appears where it should not or vanishes where it should be. The re-read is a
round trip and it is the true answer.

`Erase` is the one write whose answer names no row — it says whether this call
was the one that erased, never what it erased — so its subject is read out of
the **request**.

A write with nobody to answer it can wait instead of failing: `Queries.send`
keeps it in the mirror and sends it once anything answers. It is the one thing
in the mirror that is not a copy of the server, so the usual rule is turned
round for it:

- **The disk is the truth for writes, not memory.** A row is state, and two
  tabs writing the same row are harmless. A write is an effect, and two tabs
  sending what each hydrated would send it twice. So the page holding the Web
  Lock re-reads the queue from the mirror before sending, and drops each write
  from the mirror before sending the next.
- **Writes are kept outside the stamp and the expiry.** A schema change or a
  week's age throws away copies. A write is the only record that it was made, so
  it is kept in wire form, which protobuf can read across a schema change.
- **Replaying them causes one re-read, not one per write.** The lists are read
  again once, after the queue stops, over every entity the writes touched.
- **A request is the one thing kept here that could hold a secret.** No row
  does, since the server never answers with one. So `send` refuses a request
  that sets a field declared `(payday.field).secret`, and `pd gen --ts` writes
  those fields into the declarations so that it can tell. A patch document to
  such an entity is refused whatever it names: it says what it writes in the
  server's terms -- a field by number or name, a oneof's member, a whole
  message -- and a reading of it here that missed one shape would keep a secret
  on disk.
- **It is sent as the caller its store is for, or not at all.** The transport
  carries whoever it carries at the time, and a credential every tab shares --
  a cookie -- is whoever signed in last. So every call the query layer makes
  names its store, and `auth/authsession` serves it only as a session that
  store is named by. Refused, a write waits: `Unauthenticated` is about the
  credential and not the write, and a session that idled out while the page was
  offline is the same caller, and the same store, once they sign in again. A
  forgotten store keeps nothing more and sends nothing, and signing out has to
  reach every tab.

That is this side's own writes. Somebody else's arrive over the sibling `Watch`,
which a query holds open for as long as it is drawn, opening it again when it
ends ([the rule](guide/client.md#when-the-stream-ends)) — and only when every
filter it named is a `ref` and nothing beside it, because a watch is about the
rows it names, and the server refuses one that says nothing or anything else. So
any other list is a snapshot that revalidates, and a page that wants other
people's writes live says which rows it is about.

### And an expiry

`DiskOpts.keep`, seven days by default. Without one, the answer to every
question the app ever asked stays on disk, and a restored answer is drawn as if
true for one round trip — so *how stale may this be* needs an answer.

It is measured from **when this side last wrote it**, not from the server's
`dateUpdated`. Measuring the other way discards rows that have not changed since
2020 first — that is, the rows that never change.

An expiry is applied when a mirror is read, which is by its own caller, so it
bounds only the mirrors somebody comes back to. The rest are other callers' --
a person who left the browser to somebody else -- and `deleteOtherDisks` takes
those away once the next caller's store is open. That is also why a store is
named by what its caller sees rather than by their session: named by the
session, every sign-in would be a mirror nobody comes back to.

## 4. A window on both halves

Two of the three things above have no reader. A sandbox's calls travel a
message port to a Worker, so a network tab shows nothing; and the store is
payday's own state, which no page can read from outside itself. Debugging a
page therefore meant trusting what it drew, or writing a CLI call against the
same database and hoping the two questions were the same one.

`@lesomnus/payday/react/devtools` is the reader. [The guide](guide/client.md#8-the-panel)
is how to mount it; what follows is why it is here rather than in each app.

### Why payday ships it and an app does not

Because there is nothing in it that an app knows. The entity picker is the
generated declarations, the filters are built from the `List` request's own
descriptor, and the rows are rendered from the field descriptors — so the same
view is the same view for every payday app, and an app-side one would be a
page per entity or a generic one re-deriving what `entities.ts` already says.
The store half cannot be written outside payday at all.

### It goes through the wire, not around it

It holds a `Transport` and calls `List` and `Get` like anything else, and writes a
cell with `Patch`, over a sandbox's `dev` door when it is given one. It does
not read the database, and the sandbox is exactly where that would have been
easy — the engine is right there in the page.

That restraint is what makes it worth trusting: the panel sees what a caller
sees, including the wall. A row that is not there and a row this caller may not
see are the same answer, which is the correct answer and an inconvenient one.

`ungated` is the exception, and it is structural rather than a flag. An app
passes a second transport reaching the ungated stack, and only a deployment
that *has* one can — which is a sandbox, where the wall protects the page from
itself. A served deployment has no ungated port to reach, so there is nothing
to pass and no switch to offer. The guard is that there is nothing to turn on
rather than a check on whether you may.

### The store tab is a different question

Not the same rows a moment earlier: what this browser holds, which the server
was not asked about. That difference is the whole of what a stale-list bug is,
and reading the two side by side is what the tab is for. See §3 — the mirror is
a mirror, and the question is always whether it still is.

## 5. What is forced and what is not

**Forced: the store.** Not React. The reactive layer is a separate entry point
whose whole job is `useSyncExternalStore` over `Queries.subscribe` — the read
binding itself is twenty-odd lines — and any framework with a
subscribe-and-snapshot primitive can have the same file. `react` is an optional
peer dependency: importing that entry is what makes it required, and nothing
else in the package reaches for it.

**The template's defaults are Vite and React**, and they are defaults. The
boundary is one file.

**Two things are genuine requirements**, whatever you build the page with:

- something that bundles ES modules and understands `import.meta.url`, because
  the worker is loaded that way
- COOP/COEP headers if you want the sandbox, for `crossOriginIsolated`

**No client is generated per service.** protobuf-es v2 emits the service
descriptor beside the messages and Connect's `createClient` takes one directly,
so `client.ts` is a line a person wrote per service and there is nothing
generated per service to drift away from it. What payday's own plugin adds to
that pass is for the whole app rather than for any one service: the entity
declarations the store reads, and the domain table — the same table the Go half
has, from the same declaration, because a second copy written by hand is exactly
the drift `pdid` exists to prevent.

## See also

- [guide/client.md](guide/client.md) — how to use the store and the query layer
- [guide/errors.md](guide/errors.md) — a refusal, from the server to a form field
- [runtime.md](runtime.md) — the server half
