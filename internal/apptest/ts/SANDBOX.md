# The sandbox

`src/sandbox.ts` is the whole app running inside the page: the same server the
process runs, compiled to `GOOS=js GOARCH=wasm`, with SQLite in a Worker instead
of a file and a message port instead of HTTP/2. A reload is a fresh server --
unless the tabs share one, below, and then the database is kept.

It is in `npm run check` like everything else. It was not, for one reason --
`@lesomnus/grpc-dgram` was unpublished, so it was a directory link, and a linked
package brings its own `node_modules`; two copies of `@connectrpc/connect` are
two nominally different `Transport` types, which cost one `as unknown as` at the
one boundary in this file. It is published now, so there is one copy, the second
tsconfig is gone and so is the cast.

What that leaves is the line the whole design is arranged around:

```ts
const transport = createDrpcTransport(sock.dial())   // sandbox
const transport = createConnectTransport({ baseUrl }) // a real server
```

Both are a Connect `Transport` and nothing above this file knows which it got.

## It runs

Loaded in headless Chromium (2026-08). The server is up in **under a second**,
serves real calls, and the wall answers `NotFound` to an identifier it does not
hold -- the same answer it gives over HTTP.

```
crossOriginIsolated: true
SharedArrayBuffer: function
server up in 862ms
tenant: acme / 16 byte id
robot: arm-01
list: 1 item(s)
wall: ConnectError: [not_found] Robot not found
```

It did not run before that, and **three things were wrong**. All three compiled,
linked and started; each is invisible to `GOOS=js GOARCH=wasm go build`, which is
the whole of what CI was doing.

1. **No broker was named.** `config.WatchConfig` refuses a deployment that
   leaves it unsaid, and that refusal happens at `Build` -- which nothing
   reached, because a main that is compiled and never run says nothing.
2. **Nothing seeded.** A tenant cannot be put up from inside one, so a page that
   starts an empty sandbox is refused the first thing anybody tries, correctly,
   with no way round it.
3. **No interceptors.** The stack behind them refuses a request with no frame,
   so the sandbox answered `who is asking?` to everything. This is the sharp
   one: it started, published its entry point, and served nothing.

A fourth was found later, and it was the quiet kind: the watch's interceptor
was not in the chain, so a write in the page published nothing and a `Watch`
sent what was there and then nothing, ever. The chain is in
`../sandbox/serve.go` now, where `serve_test.go` serves it natively, and so is
`payday.ResourceService` -- a `Watch` with no filter, and a search, always the
one with no engine. `sandbox.html` has a box to try the search in, once its
script has run; `npm run test:sandbox` types `arm-01` into it.

## Files

The page uploads and downloads with the `AssetClient` it would use against the
process, given `sb.assets` in place of an address: each request goes over the
sandbox's own connection, as one stream of `payday.AssetBridge/Fetch`, to the
handler the process mounts at `/files/` -- `files.RegisterBridge(srv)` in
`../wasm/main.go`, with `asset.SkipBridge` around the stream interceptors, so
the request is put to the unary chain as `/payday.AssetService/Upload` or
`/Download` and the stream carrying it to nothing. `sandbox.html` and
`npm run test:sandbox` check:

- a file written `embedded` reads back as a `ref`, and its bytes download;
- 3 MiB uploaded, claimed by a robot, read back and downloaded are the same
  bytes, typed by the row, at a URL the server wrote
  (`/files/<tenant>/sha256:<hex>`);
- 64 MiB and a byte is refused `resource_exhausted` -- asked by its size, and
  sent as bytes without asking, `413` before any is read -- as over HTTP;
- a holder the seed does not have is refused `unauthenticated` both ways;
- an upload held half way when `reachable` goes false ends `unavailable`, and
  the next request goes once it is back.

And in `shared`, below: a follower's upload reaches the leader's server --
the leader downloads the same bytes -- a follower is held to the limit, an
upload in flight when the leader closes ends `unavailable`, and a kept sandbox
still has the file after every page is closed and loses it on `reset()`.

## One server, two tabs

`shared.html` starts the sandbox with `mode: 'shared'`, calling as the holder
`?as=` names (`admin` unless said; the seed has `admin` and `op-000` to
`op-199` in `acme`). Open it twice and the two tabs are two people on one
server: one tab runs it -- the one holding the Web Lock -- and the other's
calls are relayed through that tab as drpc frames, over a `BroadcastChannel`.
`npm run test:sandbox` opens it as `admin`, then `op-000`, then somebody the
seed does not have, and checks:

- one leader, and only it fetched the module (a `GET`; the follower asks
  whether the leader's build is still current with a `HEAD`, and nobody steps
  down when it is) and runs a worker -- the follower's tab has none, so it
  never opens the files' store, which is one server's at a time;
- a robot written in one tab is read in the other;
- the follower's write is on the trail as `op-000`, read by `admin` -- the
  relay carries each call's own `authorization`, not the leader's -- and the
  holder that does not exist is refused `unauthenticated` through it;
- closing a follower leaves the leader serving;
- closing the leader ends the follower's `Watch` in flight `unavailable`, the
  follower takes over -- `state` goes disconnected, then connected as the
  leader -- on the same `generation`, and the rows written before are there,
  and the file the follower uploaded downloads with the same bytes from the
  server that is now its own. The test prints whether that server had to wait
  for the last one's hold on the files' store (`takeover, the files' store:`).

## What a shared sandbox keeps

In `shared` the page starts the server with `PAYDAY_SANDBOX_DIR`, a directory
in the origin's private file system, and `wasm/main.go` keeps its database
there (`file:<dir>/sandbox.db?vfs=opfs`) and its files beside it, in flob's
OPFS store under `<dir>/files` (`dbsqlite3wasm.SandboxFiles`):
`sandbox.Prepare` loads the script only into a database that is empty. The
page names a directory per generation of data -- see `docs/client.md`, *What
a shared sandbox keeps*. `npm run test:sandbox` opens `shared.html` in a
context of its own and checks:

- a row, a file written inside a call and one of 3 MiB uploaded, the page
  reloaded -- a new worker, the same generation -- and the rows are there and
  the upload downloads with the same bytes; then every page closed and one
  opened again, and the same again;
- what OPFS holds, read from the page: one generation, and in it `files` and
  `sandbox.db` (SQLite's journal aside); in `files`, the store's `LOCK`,
  `blob`, `data` and `refs`; in `data`, two files, of 19 bytes and 3 MiB; and
  a database smaller than the 3 MiB upload, which holds none of those bytes;
- `reset()` from a follower: both tabs are on a new generation, the row is
  gone, the seed's holders are there to call as, the file is `not_found`, and
  the old generation's directory is gone from OPFS, the files' store in it
  included -- the reset removes it right after it ended the server that
  held the store; `Keep.sweep` would try again for a moment if the browser
  had not let go yet, which this test has not met -- while the new one has
  an empty store;
- the same bytes served under another `ETag` -- the test moves
  `public/app.wasm`'s mtime, which is what Vite's weak `ETag` for a public file
  is made of, and reads the header to be sure -- is a new generation with none
  of what was written.

The first run of it took nothing beyond the variable: the driver's `opfs` VFS
made the directories, and a second worker opened the file the first had
written.

`sandbox.html`, a tab's own sandbox, writes its files and leaves the origin's
private file system empty: the test lists it after the files are written.

## The server's log, in the console

One line per call, in colour, in the browser's console. It is worth writing down
because none of it is automatic and every step of it fails silently.

```
|........| 01:30:07.054 ○ ›» port.............. 8B  app.TenantService/Get
|........| 01:30:07.081 ○ authenticated - auth.method=plain actor.id=01a0…
|........| 01:30:07.092 ○ «‹ OK 39.61ms 8B 58B  app.TenantService/Get
```

### Build the telemetry, before the server

Three calls, and `wasm/main.go` writes them out:

```go
ctx, o, err := (&config.OtelConfig{}).Build(ctx, config.Service{
    Name:  cmd.Name,
    Scope: "github.com/acme/thing",
})
defer o.Shutdown(ctx)
o.Start(ctx)
```

Nothing is configured because there is no file here to configure it with, and
the defaults are what a sandbox wants. `cli/telemetry.go` is the same three on
the process side, reading `otel:`.

Leaving them out is the failure this section exists for. Everything that logs
reads its provider off the context, and `otx.From` answers a context carrying
none with the OpenTelemetry globals -- which discard. The page works, the calls
succeed, and the console stays empty. `grpcx` says so once on stderr now; the
sandbox reaches it through `drpc` instead, so there the only symptom is silence.

### Hand the request logger to the server

`grpcx.ServerOptions` is how a process gets this, and a message port has no
`grpc.ServerOption`, so the sandbox names the same handler itself:

```go
drpc.NewServer(gw, drpc.WithStatsHandler(otxgrpc.NewServerLogger(o)), ...)
```

### The rest is already done, and was not

Two things used to be each app's to discover. Both are fixed upstream, and are
here because the symptoms are memorable:

- **`stderr` is the wrong place on Wasm.** `wasm_exec.js` does send Go's stderr
  to `console.log`, but as text -- so a line a terminal would paint arrives with
  `[36m` printed in the middle of it. `mkot` registers a `console` output that
  translates the escapes into the `%c` and CSS a console reads, and `pretty`
  defaults to it under `GOOS=js`. Naming `OutputPaths: []string{"console"}` is
  the same thing said explicitly.
- **`Outputs` is written in addition to `OutputPaths`.** Supplying a writer and
  naming no path used to mean the default as well, so every line was logged
  twice -- once as escape codes, once legible. The default now applies only when
  neither says anything.

### Where a refusal shows up

A sandbox that refuses to start prints here and then exits before publishing its
entry point, which from the page looks like a module that never loaded. The
version check is the one that does this in practice: move the Go pin without
rerunning `pd gen` and the console holds `this was generated by a different
payday than the one linked in`, which is the answer, in the only place it is
written.

## Serving it

Four things, and the last two are the ones that fail confusingly.

```sh
GOOS=js GOARCH=wasm go build -tags grpcnotrace -o public/app.wasm ../wasm
cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" ./public/
```

**Headers.**

```
Cross-Origin-Opener-Policy: same-origin
Cross-Origin-Embedder-Policy: require-corp
```

SQLite in a Worker cancels work with a `SharedArrayBuffer`, which does not exist
without cross-origin isolation. The symptom is "it works on the other dev
server".

**A worker of your own**, which `sandbox-server.ts` names. Two things have to
be in the same realm and neither package can put them there for the other:
`sqlite3-wasm-go` installs the global the Go driver looks for, and
`@lesomnus/grpc-dgram` runs the module that looks for it. Importing the driver
on the main thread installs it in the wrong realm.

```ts
// sandbox-worker.ts
import 'sqlite3-wasm-go'
import '@lesomnus/grpc-dgram/wasm/worker'
```

```ts
// sandbox-server.ts
import type { Server } from '@lesomnus/payday/sandbox'
import worker from './sandbox-worker.ts?worker&url'

export const server: Server = { name: 'apptest', worker, url: '/app.wasm' }
```

```ts
import { start } from '@lesomnus/payday/sandbox'
import { server } from './sandbox-server.js'

const box = await start({ server })
```

`two.html` starts two of them in one page, of different names, and `npm run
test:sandbox` checks that neither hears of the other's rows or its reset.

Both are on npm, and in this directory's `package.json`.

**And with vite, `optimizeDeps: { exclude: ['@lesomnus/grpc-dgram'] }`.** The
worker is `new URL("./wasm/worker.mjs", import.meta.url)`, and pre-bundling
rewrites the module into `.vite/deps/` where that relative URL does not resolve.

A server that is not this one is started by the same pages, and
[CONFORMANCE.md](CONFORMANCE.md) says what it owes them.
