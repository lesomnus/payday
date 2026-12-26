# Another server under these tests

The tests in `src` judge a server from the page's side, and the server need not
be the Go one. This is what one owes them. Paths are from the repository's root;
relative values of the variables are from this directory, where npm runs.

| Variable | Names | Without it |
| --- | --- | --- |
| `PDTEST_TESTSRV` | the executable the server suites start | `internal/apptest/testsrv`, built |
| `PDTEST_SANDBOX_WORKER` | the worker script of a sandbox server | `src/sandbox-worker.ts` |
| `PDTEST_SANDBOX_WASM` | its wasm module | `public/app.wasm`, from `npm run wasm` |

The last two go together. A variable naming a file that is not there, or that
cannot be run or read, stops the run and is named. With any of them set nothing
of Go's is built, so with only the sandbox's two the server suites fail, saying
so.

```sh
npm ci && npm run build                               # in ts/, the page package
npm ci && npx playwright install chromium            # here, and the rest too
PDTEST_TESTSRV=/path/to/server npm test
PDTEST_SANDBOX_WORKER=/path/to/worker.js PDTEST_SANDBOX_WASM=/path/to/app.wasm npm run test:sandbox
```

## The server suites

`client`, `query`, `live`, `reason`, `search`, `files` and `writes`, 133 cases.
**They speak gRPC from Node, and HTTP for the session and the files. Nothing
here exercises Connect from TypeScript**, which is what a page speaks to a real
server: passing says nothing about it.

- **The process.** Started with no arguments, in the repository's root, once per
  test file and several at once, so it listens on ports of its own choosing
  (`internal/apptest/ts/src/testsrv.ts:143`, `internal/apptest/testsrv/main.go:108`).
  Stdout's first two lines are its gRPC address, h2c, and its HTTP address, each
  `host:port`, within 60 seconds
  (`internal/apptest/testsrv/main.go:122`, `internal/apptest/ts/src/testsrv.ts:150`).
  It stops on SIGTERM (`internal/apptest/testsrv/main.go:48`,
  `internal/apptest/ts/src/testsrv.ts:146`) and leaves nothing behind
  (`internal/apptest/testsrv/main.go:53`).
- **The services** of the test app's schema (`internal/apptest/proto`). The
  suites call Tenant, Holder, Robot, Cell, Thing and Audit, and
  `payday.ResourceService/Search`. They call no RPC written by hand.
- **`Patch` and `Apply` open** to callers (`internal/apptest/testsrv/main.go:62`).
- **The first rows**: a tenant `acme` and a holder `admin` in it, and nothing
  else (`internal/apptest/testsrv/main.go:90`). `admin` may add holders to
  `acme` and call as them (`internal/apptest/ts/src/writes.test.ts:190`).
- **The caller** is who the session cookie names and, without one, who
  `authorization: Plain @<tenant>/<holder>` says, believed
  (`internal/apptest/testsrv/main.go:106`), on gRPC and on `/files/` alike.
  Neither is `Unauthenticated`, and so is a cookie sent with a
  `payday-identity` that is not its session's
  (`auth/authsession/authsession.go:489`,
  `internal/apptest/ts/src/files.test.ts:155`).
- **`/session`**, on the HTTP address (`internal/apptest/testsrv/main.go:156`):
  `POST {"Id": "<holder's id>"}` signs that holder in, believed, and answers 204
  with the cookie, which is not `Secure`
  (`internal/apptest/testsrv/main.go:105`, `:143`); `GET` answers 200 with
  `identity`; `DELETE` ends the session, 204
  (`auth/authsession/authsession.go:790`).
- **`/files/`**, on the HTTP address: the files as payday's `asset.Handler`
  serves them, at most 1 MiB each, and more is 413
  (`internal/apptest/testsrv/main.go:74`).
- **`Watch` sends changes**: a broker, for the one process
  (`internal/apptest/testsrv/main.go:68`).
- **No search engine**: `Search` reads each type's `List`, and names the types
  that have none (`internal/apptest/ts/src/search.test.ts:57`).

## The browser suite

`src/sandbox.browser.test.ts`, in Chromium. Vite serves the pages, the worker
script from where it lies and a copy of the module at `/app.wasm`. The pages
start `src/sandbox-server.ts`, which names both, and one of them starts it twice
under two names (`internal/apptest/ts/two.html`).

The messages below are `@lesomnus/grpc-dgram`'s, which versions neither them nor
the wire (its `docs/PROTOCOL.md`); the lines named are 0.1.4's `dist`.

- **The worker** is a module worker (`ts/src/sandbox/index.ts:801`) and listens
  before it waits for anything. What it imports, Vite has to resolve from where
  the script lies.
- **`{drpc: 'start', app, readyTimeoutMs, env?}`** comes once: `app` is the
  compiled `WebAssembly.Module`, `env` the variables. `wasmExec` is for the Go
  worker, and comes only where the page gave one
  (`wasm/worker.mjs:17`, `ts/src/sandbox/index.ts:812`).
- **It answers one of** `{drpc: 'ready'}`, once a call would be served and the
  first rows are in, or `{drpc: 'error', message}`, which it also says when
  `readyTimeoutMs` has passed: the page has no clock of its own. If the server
  stops later, `{drpc: 'exited', message}` (`wasm/worker.mjs:32`, `wasm.mjs:147`).
- **`{drpc: 'serve', door?}` with a `MessagePort`** is one connection, any number of
  times and before `ready` as well (`wasm/worker.mjs:52`,
  `ts/src/sandbox/index.ts:853`). Each message on the port is one drpc envelope
  in a `Uint8Array`; an empty one is the goodbye
  (`ts/src/sandbox/shared.ts:470`).
- **`PAYDAY_SANDBOX_DIR`** (`ts/src/sandbox/shared.ts:394`): absent, everything is
  in memory and the origin's private file system is left as it was. Set, it is a
  directory there: the rows and the files are kept under it and nowhere else,
  the first rows are written only when it holds none, and a directory the last
  worker still holds is tried again for a moment
  (`config/dbsqlite3wasm/sandbox.go`).
- **The file bridge**, `/payday.AssetBridge/Fetch`: a stream of `BytesValue` each
  way, one HTTP request a stream, put to the files' handler (`asset/bridge.go:30`,
  `ts/src/sandbox/assets.ts:115`). At most 64 MiB a file, and more is 413
  (`internal/apptest/ts/sandbox.html:218`).
- **The services** of the same schema with `ResourceService`, its `Watch`es and
  its `Search`, under the same rules (`internal/apptest/sandbox/serve.go:89`).
- **Two doors** ([section 3 of the contract](../../../docs/conformance.md#3-doors)).
  With no `door`, `Patch` and `Apply` are refused `Unimplemented` for
  `METHOD_CLOSED`, and on `dev` they are served, over the same rows. On both,
  a call with no caller is `Unauthenticated` first, and a Stint's `Add`, which
  the schema closes, is refused `METHOD_CLOSED`. A port for any other name gets
  the goodbye, and nothing before it
  (`internal/apptest/sandbox/serve_test.go`, `TestThePageHasTwoDoors`).
- **A refusal carries its details** in the frame: the field and the reason are
  read off one with `pderr`.
- **The caller** is who `authorization: Plain @acme/<holder>` says
  (`internal/apptest/ts/shared.html:41`), and a holder that is not there is
  `Unauthenticated`. The pages pass no `env`, so nothing tells the server who
  its callers are.
- **The first rows**: `acme`, and in it the holders `admin` and `op-000` to
  `op-199` and no robot, with the **same ids every time** they are written
  (`internal/apptest/ts/src/sandbox.browser.test.ts:1309`, `:1348`).
  `internal/apptest/sandbox/sandbox.sql` is them, with the Go server's tables.

With another server the suite does not ask what only the stock one can answer;
`stock` in `src/sandbox.browser.test.ts` marks each: its log in the console, the
start without a `wasm_exec.js`, the wording of a failed start, and what lies
inside `PAYDAY_SANDBOX_DIR`.
