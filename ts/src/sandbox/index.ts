/**
 * The whole server, in the page.
 *
 * A payday app compiled `GOOS=js GOARCH=wasm` is the same server the process
 * runs -- the same generated services, the same stack, the same wall from the
 * same schema. Two things differ and both are one line in the app's `wasm/`
 * entry point: the database is SQLite in a Worker rather than a file, and calls
 * arrive over a message port rather than HTTP/2.
 *
 * In `tab` mode, the default, a reload is a fresh server: new instance, new
 * database, nothing left over. Somebody working on the front end starts no
 * backend, migrates nothing, and does not have to remember what state they
 * left it in.
 *
 * In `shared` mode the tabs of an origin share one server, which one of them
 * runs and the others reach through it -- so two tabs can be two people using
 * one app -- and its database is kept, in the origin's private file system,
 * so closing every tab and coming back finds what was written. When the tab
 * running it goes, another takes over on the same data, and every tab sees a
 * disconnection. [Sandbox.reset] starts the data again, from any tab, and so
 * does a module built since the data was made: see [Opts.mode].
 *
 * # Why this answers a Transport and not a client
 *
 * Because payday cannot name the app's services. Every payday app has a hand-
 * written `client.ts` that binds its own services onto one `Transport`, and
 * that file is what knows them -- so the sandbox and the real server differ by
 * the argument and by nothing above it:
 *
 *     import { server } from './sandbox-server.js'
 *
 *     const box = await start({ server })
 *     const c = app(box.transport)
 *
 * [Server] is the one thing that names an implementation, so the code that
 * starts one is the same whichever built it. A page may start several, of
 * different names.
 *
 * Code that only ever ran against a fake is code that has never run. This is
 * the same code, with a different transport under it.
 *
 * # What has to be true of the page
 *
 * Five things, and none of them is payday's to fix. `pd sandbox init` writes
 * what it can and `pd doctor` checks all five, because each fails in a way
 * that does not name its cause.
 *
 *   - **`Cross-Origin-Opener-Policy: same-origin` and
 *     `Cross-Origin-Embedder-Policy: require-corp`.** SQLite in a Worker
 *     cancels work with a `SharedArrayBuffer`, which does not exist without
 *     cross-origin isolation. The symptom is "it works on the other dev
 *     server".
 *   - **`@lesomnus/grpc-dgram` is not pre-bundled.** The worker URL it builds
 *     resolves relative to the module, and pre-bundling moves the module into
 *     `.vite/deps/` where there is no worker to resolve to. The symptom is
 *     "the worker itself failed", which does not mention bundling:
 *
 *         optimizeDeps: { exclude: ['@lesomnus/grpc-dgram'] },
 *
 *   - **`wasm_exec.js` is the toolchain's.** It is the JS half of the Go
 *     runtime and is version-coupled to the compiler that built the module, so
 *     a vendored copy pins the wrong one:
 *
 *         cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" ./public/
 *
 *     A page mounted under a path also has to say where it landed, because the
 *     default is the origin's root: see [Opts.wasmExec].
 *
 *   - **The worker is the app's**, and it has to be. See [start].
 *   - **`@lesomnus/grpc-dgram` is 0.1.4 or later.** An older one drops the
 *     details of a refusal, so `reasonOf` finds nothing, and its worker takes
 *     [Sandbox.dev] for [Sandbox.transport]. One before 0.1.3 also says the
 *     module that makes the worker serve has no side effects, so a build drops
 *     it, and the symptom is a page that waits at "starting the server".
 *
 * @module
 */

import type { Transport } from '@connectrpc/connect'
import { createDrpcTransport } from '@lesomnus/grpc-dgram/transport/connect'
import { open, type ServeMessage, type WasmApp, type WasmSock, type WasmWorker } from '@lesomnus/grpc-dgram/wasm'
import type { Assets } from './assets.js'
import { abortable, begin, dirName, KEPT, type AbortSignal, type Boot, type Channel, type Host, type Keep, type Kept, type Locks, type Mode, type Module, type State, type Validator } from './shared.js'

export type { Assets } from './assets.js'
export { withHeaders } from './headers.js'
export type { AbortSignal, Boot, Mode, State } from './shared.js'

// The two globals this module needs from a page, declared rather than by
// putting `DOM` in `lib` -- which would make every browser global compile in a
// package that also runs in a worker and in Node. `store/idb.ts` does the same
// with IndexedDB, and the list is also the documentation of how little is being
// asked for: a way to resolve a relative URL against the document.
interface URL {
	readonly href: string
}

declare const URL: {
	new (url: string | URL, base?: string | URL): URL
}

declare const location: { readonly href: string }

// And what keeping the module between visits needs, for the same reason and
// written the same way. The list is also the documentation of how little is
// being asked for.
interface Res {
	readonly ok: boolean
	readonly status: number
	readonly statusText: string
	readonly headers: { get(name: string): string | null }
	readonly body: { getReader(): { read(): Promise<{ done: boolean; value?: Uint8Array }> } } | null
	clone(): Res
	text(): Promise<string>
}

declare const fetch: (url: string, init?: { method?: string; cache?: string; headers?: Record<string, string>; signal?: AbortSignal }) => Promise<Res>

declare const Response: new (body: unknown, init?: { headers?: Record<string, string> }) => Res

declare const ReadableStream: new (src: {
	start(c: { enqueue(v: Uint8Array): void; close(): void; error(e: unknown): void }): Promise<void>
}) => unknown

// Typed as answering what `open` takes, which is all this asks of it -- and
// which keeps the name `WebAssembly.Module` out of a package compiled without
// a DOM.
declare const WebAssembly: { compileStreaming(src: Res): Promise<WasmApp> }

// The worker the program runs in, made here rather than by `open` so that a
// start abandoned half way can end it: see [boot].
declare const Worker: new (url: URL, opts: { type: 'module' }) => WasmWorker

interface Store {
	match(url: string): Promise<Res | undefined>
	put(url: string, res: Res): Promise<void>
}

// Declared as possibly absent because it is: `caches` exists in a secure
// context only. See [Opts.cache].
declare const caches: { open(name: string): Promise<Store> } | undefined

// And what sharing one server between tabs needs, for the same reason and
// written the same way. All are possibly absent because all are: Web Locks and
// the origin's private file system exist in a secure context only, and that is
// what [Opts.mode] falls back on.
interface Dir {
	values(): AsyncIterable<{ readonly kind: string; readonly name: string }>
	getDirectoryHandle(name: string, opts?: { create?: boolean }): Promise<Dir>
	removeEntry(name: string, opts?: { recursive?: boolean }): Promise<void>
}

declare const navigator: { readonly locks?: Locks; readonly storage?: { getDirectory?(): Promise<Dir> } } | undefined
declare const BroadcastChannel: (new (name: string) => Channel) | undefined
declare const localStorage: { getItem(k: string): string | null; setItem(k: string, v: string): void } | undefined
declare const console: { warn(...v: unknown[]): void }
declare function setTimeout(f: () => void, ms: number): unknown

/** Sandbox is the running instance, and the transport that reaches it. */
export interface Sandbox {
	/**
	 * What an app's `client.ts` takes. It is a Connect `Transport` like any
	 * other -- there is no cast and nothing above it knows which one it got.
	 */
	readonly transport: Transport

	/**
	 * The same server by its `dev` door, where `Patch` and `Apply` are open and
	 * nothing else differs: the same rows, credential, gate and policy, and what
	 * the schema closes stays closed.
	 *
	 *     <Devtools entities={entities} dev={withHeaders(box.dev, { authorization })} />
	 *
	 * It is for the developer panel and for a test's setup. An app's own screens
	 * stay on [Sandbox.transport], since a real server has no such door.
	 *
	 * Connected by the first call made on it, from any tab, and cut with
	 * [Sandbox.transport] by whatever cuts that. On a server that has no `dev`
	 * door every call fails `Unavailable`, saying so, and none is sent to the
	 * `app` door instead.
	 */
	readonly dev: Transport

	/**
	 * What a page's `AssetClient` takes to reach the files of this server, in
	 * place of a server's address -- the files' half of [Sandbox.transport]:
	 *
	 *     const files = new AssetClient({ ...box.assets, headers: { authorization } })
	 *
	 * The page has no listener to upload to, so each request the client would
	 * have sent over HTTP goes on the connection the calls take, and the
	 * server hands it to the same `asset.Handler` it serves over HTTP: the same
	 * chain admits it, the same limit holds it, the same store keeps it. So
	 * `upload` and `download` are the code that runs against a server, and a
	 * row written with what `upload` answered reads back a file whose bytes
	 * `download` answers -- in `shared` from any tab, since a follower's go
	 * through the tab running the server as its calls do. See `assets.ts`.
	 *
	 * Like a call, a transfer in flight ends `Unavailable` when the sandbox is
	 * disconnected -- [Sandbox.reachable], a change of the tab running it, a
	 * reset -- and is not sent again. A file's URL is still served by nothing
	 * a browser can open: show it by what `src` answers, which is a `blob:`
	 * URL of the bytes here and the file's own URL against a server.
	 *
	 * The server has to serve it: an app's `wasm/main.go` registers it with
	 * `asset.Handler.RegisterBridge`, which `pd sandbox init` writes. One that
	 * does not refuses each request `unimplemented`, and says so.
	 */
	readonly assets: Assets

	/**
	 * False simulates a disconnected network: new calls fail with Unavailable
	 * and in-flight calls/streams end. True permits new calls to the same
	 * server and database; it does not resume interrupted calls. Defaults true.
	 *
	 * It is the page's to say and nothing else changes it, so it is
	 * independent of [State.connected], which is the sandbox's: a call goes
	 * out only when both hold.
	 *
	 * It is **this tab's**. In `shared` another tab's calls still reach the
	 * server, through the leader's relay even when the leader is the tab that
	 * is "offline": what it cuts is this tab's own calls, as a cable pulled
	 * out of one machine would, and no other tab is told.
	 */
	reachable: boolean

	/**
	 * The wasm instance, in a tab that runs the server: always in `tab` mode,
	 * and in `shared` only while this tab is the leader. A tab using another
	 * tab's server has no instance of its own to take down.
	 */
	readonly sock: WasmSock | undefined

	/** Where this tab stands with the server; see [State]. */
	readonly state: State

	/**
	 * reset starts the data again: the schema and the first rows, as a server
	 * that never ran finds them, and a new [State.generation] -- in every tab,
	 * since in `shared` they share it.
	 *
	 * Any tab may ask. In `shared` the tab running the server stops it and
	 * starts one on a new, empty generation of its own, and every tab sees a
	 * disconnection and then the new generation; a tab that does not run it
	 * asks the one that does. In `tab` mode it is this tab's server started
	 * again, which is what a reload does.
	 *
	 * What it starts again is the server's: its database and its files, in
	 * every tab. The module kept in the Cache API ([Opts.cache]) stays, since
	 * it is the same build. So does anything the page keeps of its own, and
	 * that is the page's to drop on the new [State.generation]: an IndexedDB
	 * mirror of its store is dropped only when the page opened it with the
	 * generation in its identity -- which the template's page does, through
	 * `Backend.store` in its `main.tsx`, the name `store.ts` opens the mirror
	 * under -- see `openDisk` and `deleteOtherDisks`.
	 *
	 * It resolves once this tab is connected to a server of another
	 * generation than the one it was on when it asked. It rejects if this tab
	 * is closed first, and with the cause if a server fails before then --
	 * the new generation's server not starting, or in `shared` any start this
	 * tab is told failed while it waits: the next tab's to take the lock, on a
	 * generation of its own since the one that failed was never up, or a
	 * leader's whose server stopped before it acted on the reset. Asking
	 * again asks again, of whoever is up next, and rejects again if that start
	 * fails too. A leader that goes without failing -- closed, or handing over
	 * to a rebuilt module -- is not a failure: the reset is asked of the next
	 * one.
	 *
	 * In `shared` the tab running the server goes on, after a failure, as it
	 * does for any: [State.error], a wait, and another start.
	 *
	 * One at a time: asked again while it is in progress, it answers the same
	 * promise, and a tab running the server does one per reset however many
	 * tabs ask for it.
	 *
	 * Nothing new crosses between tabs for this: a follower learns of a
	 * failure from the reason a leader's `going` has always carried, so a
	 * follower is told by a leader of an earlier build too -- a tab opened
	 * before a deploy -- and a follower of an earlier build, which does not
	 * know this, waits as it always did for a server of another generation.
	 */
	reset(): Promise<void>

	/**
	 * watch is told every new [State], and answers with what stops it.
	 *
	 * It is how a page learns it is connected again -- to `queries.flush()`,
	 * say -- and that the generation changed, which is the page's cue to drop
	 * what it kept about data that no longer exists. It is not called with the
	 * state as it is now; read [Sandbox.state] for that.
	 */
	watch(fn: (s: State) => void): () => void

	/**
	 * close stops this tab's part: in `tab` mode, the server, and in `shared`
	 * this tab's connection -- and the server too, in the leader, which says
	 * so to the other tabs first so that one of them takes over. A reload
	 * does the same thing more thoroughly.
	 */
	close(): void
}

/** Public fields explicitly selected by the server for the loading screen. */
export interface StartupLog {
	readonly message: string
	readonly time?: string
	readonly level?: string
	readonly attrs?: Readonly<Record<string, string | number | boolean>>
}

function isStartupLog(value: unknown): value is StartupLog {
	if (!value || typeof value !== 'object') return false
	const { message, time, level, attrs } = value as Partial<StartupLog>
	return typeof message === 'string' && (time === undefined || typeof time === 'string')
		&& (level === undefined || typeof level === 'string')
		&& (attrs === undefined || (attrs !== null && typeof attrs === 'object' && !Array.isArray(attrs)
			&& Object.values(attrs).every(v => typeof v === 'string' || typeof v === 'number' || typeof v === 'boolean')))
}

/**
 * Server is a sandbox server a page can start: a worker that boots a server,
 * and where its module is. What runs behind the worker -- one module or
 * several, which SQLite, which language -- is its implementation's business.
 *
 * It is a file of the app's own, `sandbox-server.ts`, beside the worker it
 * names, and whatever starts the sandbox imports it:
 *
 *     import type { Server } from '@lesomnus/payday/sandbox'
 *     import worker from './sandbox-worker.ts?worker&url'
 *
 *     export const server: Server = { name: 'fleet', worker, url: '/app.wasm' }
 *
 * What a page wants of a start -- the mode, the progress, a timeout -- is not
 * here: it is said beside it, in [Opts].
 */
export interface Server {
	/** The app's name, unique among the sandboxes of the origin: see [Opts.name]. */
	readonly name: string

	/** The script of a module worker that boots the server: see [Opts.worker]. */
	readonly worker: URL | string

	/**
	 * The main wasm module, which the page fetches, counts and keeps, and hands
	 * the worker compiled. It has to be the same URL in every build, with no
	 * content hash: a rebuilt module is told by asking this URL again.
	 */
	readonly url: URL | string

	/**
	 * For a server written in Go alone: see [Opts.wasmExec]. It is here because
	 * the worker that needs it takes no options of its own, and the code that
	 * starts a server should not have to know it is Go's.
	 */
	readonly wasmExec?: URL | string
}

/**
 * Opts is which server to start and how. `start({ server })` is a whole call.
 *
 * A server that has no [Server] is said with `worker`, and `url`, `wasmExec`
 * and `name` where the defaults are not right. Beside `server`, the first
 * three are refused, and `name` is laid over the server's.
 */
export interface Opts {
	/** The server to start. */
	server?: Server

	/**
	 * The module, as the page serves it: `/app.wasm` unless said.
	 *
	 *     GOOS=js GOARCH=wasm go build -o ts/public/app.wasm ./wasm
	 */
	url?: string

	/**
	 * The worker the program runs in, which is the app's file and cannot be
	 * this package's.
	 *
	 * Two imports must land in the **same realm** and neither package can put
	 * the other there: `sqlite3-wasm-go` installs the global the Go driver
	 * looks for, and `@lesomnus/grpc-dgram` runs the module that looks for it.
	 * Importing the driver from the page installs it where the program cannot
	 * see it, and what you get is the instance exiting with
	 *
	 *     sqlite3-wasm: globalThis["sqlite3-wasm-go"] is not installed
	 *
	 * which names the problem exactly and does not say that the answer is two
	 * lines in a file of the app's own. `pd sandbox init` writes that file:
	 *
	 *     // ts/src/sandbox-worker.ts
	 *     import 'sqlite3-wasm-go'
	 *     import '@lesomnus/grpc-dgram/wasm/worker'
	 *
	 * It has no default because one would resolve
	 * against **this** module's URL, which is inside `node_modules` -- so the
	 * app's worker would not be found and the failure would be about a file
	 * nobody wrote. It is also the app's choice: no SQLite at all, for a
	 * server that keeps its data some other way.
	 *
	 * With Vite, it is what importing the file with `?worker&url` answers: the
	 * URL of the worker built, in `vite build` as on the dev server. Named with
	 * `new URL('./sandbox-worker.ts', import.meta.url)` it runs on the dev
	 * server alone, since `vite build` takes that for an asset and inlines the
	 * file's TypeScript.
	 */
	worker?: URL | string

	/**
	 * Told how much of the module has arrived, so a page can say so.
	 *
	 * A payday app compiled to wasm is tens of megabytes -- the one in this
	 * repository is 72 -- and even from the last visit that is a wait in which
	 * a page saying only "starting" is indistinguishable from one that has
	 * hung. This is what it takes to say which.
	 *
	 * [Load.from] is why it is not just a number. A page that draws the same
	 * bar for both tells somebody their module is downloading again when it is
	 * being read off their own disk, which is the question this option
	 * otherwise invites.
	 */
	onProgress?: (v: Load) => void

	/**
	 * Told each step of getting to a server this tab can call, from the moment
	 * [start] is called -- so a page can say what the wait is for: the module
	 * being read, the server being started, another tab's server being waited
	 * for, a start that failed and is being tried again. See [Boot].
	 *
	 * Not only before [start] answers. A shared sandbox starts a server again
	 * when the tab running it goes and on a reset, and this is told those
	 * too, ending on `ready` each time -- which is the cue to take a loading
	 * screen down, and the one place a page learns that it is being put up
	 * again.
	 *
	 * It is the bytes' companion and not their replacement: [Opts.onProgress]
	 * is still how many, and is told between `loading` and `compiling`.
	 */
	onBoot?: (v: Boot) => void

	/**
	 * Public startup records posted by this tab's server worker before ready.
	 * Send only messages safe for the user via postMessage({ paydayStartup: record }).
	 * Console output and RPC traffic stay private to their original consumers.
	 */
	onStartupLog?: (record: StartupLog) => void

	/**
	 * Where to keep the module between visits, or `false` not to.
	 *
	 * The browser's own HTTP cache does not do this job, and the reason is the
	 * size: a cache backend drops any single entry over a fraction of the whole
	 * cache, so a module this big is never stored and every reload is the
	 * entire download again. The server is not doing anything wrong when this
	 * happens -- it answers `304` to a conditional request all day, and the
	 * browser never asks one, because it has nothing to ask about.
	 *
	 * The Cache API is subject to the origin's storage quota instead, which is
	 * gigabytes. So the module is kept there and the freshness question is
	 * asked by hand: the stored response's `ETag` goes out as `If-None-Match`
	 * -- or its `Last-Modified` as `If-Modified-Since` -- and a `304` means the
	 * stored one is still the server's answer. Rebuild the module and the
	 * validator changes and it is fetched again. **A stale sandbox is not a
	 * thing this can leave you with.**
	 *
	 * It is a **secure context** feature, so it is there on `https://` and on
	 * `localhost`, and it is not there on `http://192.168.x.x:5173` -- which is
	 * what a container's dev server looks like when it is reached from the host
	 * by address rather than through a forwarded port. Without it this falls
	 * back to fetching every time, which is what it did before, and says so
	 * through [Load.from].
	 */
	cache?: string | false

	/**
	 * Set false to compile a revalidated Cache API response directly. This
	 * skips per-chunk progress on cache hits so the browser can reuse its
	 * compiled code. Network downloads still report progress.
	 */
	cacheProgress?: boolean

	/**
	 * Where `wasm_exec.js` is, when it is not at the root.
	 *
	 * It is the JS half of the Go runtime and the instance loads it by URL, so
	 * somebody has to say where. The default is `/wasm_exec.js`, which is right
	 * for a page served at the origin's root and wrong for one mounted under a
	 * path: a console at `/console/` copies the file to `/console/wasm_exec.js`
	 * along with everything else in `public/`, and the root is a 404.
	 *
	 * What that looks like is worth knowing, because it does not mention
	 * this: [start] rejects at once, with `GET /wasm_exec.js failed` from a
	 * host that answers 404 -- and from a dev server that answers a path it
	 * has no file for with the page, with `Unexpected token '<'`, which is
	 * the worker reading HTML as a script.
	 *
	 * Resolved against the document, like [Opts.worker], so a relative path is
	 * relative to the page and a bundler's base can be handed in as-is:
	 *
	 *     wasmExec: import.meta.env.BASE_URL + 'wasm_exec.js'
	 */
	wasmExec?: string | URL

	/**
	 * How long a server may take to come up, in milliseconds: grpc-dgram's
	 * `readyTimeoutMs`, ten seconds unless said, and 0 for no limit.
	 *
	 * It covers everything from the worker being handed the module to the
	 * program serving -- `wasm_exec.js`, instantiating, the Go runtime, every
	 * `init`, and all of `main` before `Serve`. In the program `pd sandbox
	 * init` writes that is the schema and the **seed**, which go before it,
	 * since a server that answered before its first rows were in would answer
	 * about data that is not there yet. An app with a large seed raises this.
	 * The main module's download and compile are not in it, and whatever else
	 * the worker fetches is.
	 *
	 * Past it [start] rejects with grpc-dgram's `no globalThis.drpcServe
	 * after ... ms`, which says nothing about a seed: a start that fails
	 * that way on a database that is new and not on one that is kept is this.
	 * In `shared` it applies to whichever tab leads, with that tab's value.
	 */
	readyTimeoutMs?: number

	/**
	 * Abandons the start: [start] rejects with the signal's reason, and
	 * whatever it had taken is let go -- the download, the worker and the
	 * program in it, and in `shared` the lock it asked for or held, the
	 * channel and its listeners -- so a later [start] in the same page is as
	 * the first one was.
	 *
	 * Which is what a component that calls [start] in an effect needs: React
	 * runs an effect twice under StrictMode, and the first run's cleanup is
	 * the only chance to stop the first start before the second one is made.
	 * Left running, the first would be a second server in the page -- and in
	 * `shared` one that holds the files' store of the generation the second
	 * one is about to open.
	 *
	 *     useEffect(() => {
	 *         const stop = new AbortController()
	 *         const box = start({ server, signal: stop.signal })
	 *         box.then(setBox, (e) => { if (!stop.signal.aborted) setFailed(e) })
	 *         return () => { stop.abort(); void box.then((b) => b.close(), () => {}) }
	 *     }, [])
	 *
	 * Once [start] has answered it does nothing: the sandbox is the page's
	 * then, and [Sandbox.close] is how to stop it -- which is why the cleanup
	 * above closes a box it was given as well. Aborting does not take back
	 * what is already done: an `onProgress` delivered stays delivered, and a
	 * module put in the Cache API stays there for the next start.
	 */
	signal?: AbortSignal

	/**
	 * A server per tab, or one for every tab of the origin. `tab` unless said.
	 *
	 * `tab` is a server and a database of this tab's own: a reload is a fresh
	 * one, and two tabs are two apps that know nothing of each other.
	 *
	 * `shared` is one server for every tab of this origin that names the same
	 * [Opts.name]. One tab runs it -- whichever holds the Web Lock -- and the
	 * others reach it through that tab, so a write in one tab is a row the
	 * others read and a `Watch` in one hears it. It is one server and not one
	 * database under several, because a `Watch` is told of a change by the
	 * server's memory, which no other server shares.
	 *
	 * And its database is **kept**: a file in the origin's private file
	 * system, under `payday-sandbox/<name>/<generation>/`, so a write
	 * survives every tab being closed and the browser too. The server is told
	 * the directory with `PAYDAY_SANDBOX_DIR`, and puts the schema and the
	 * first rows only into a database that is empty. [Sandbox.reset] starts
	 * the data again, from any tab; so does a module served with another
	 * validator than the one that made the data -- a rebuilt server, whose
	 * schema may not be the one the data has, and there is no migration in a
	 * page. A module served with no validator at all is never judged rebuilt,
	 * and then reset is the only way.
	 *
	 * When the tab running it goes -- closed, reloaded, or discarded by the
	 * browser for being in the background, which lets its locks go like a
	 * close does -- another takes over, on the same data, and for every tab
	 * that is a **disconnection**: calls and streams in flight end
	 * `Unavailable` and nothing is sent again by the sandbox, and
	 * [State.generation] stays what it was. A background leader the browser
	 * only throttles keeps the lock and keeps serving: what it slows is
	 * timers, and relaying is messages.
	 * `queries.send` sends again the writes it keeps, by its own rule.
	 *
	 * A tab that arrives after the module was rebuilt asks the origin whether
	 * the one the leader runs is still current, and if it is not the leader
	 * hands over to a tab that loads it afresh -- on a new generation, since
	 * the module's validator is not the one the data was made by. Without
	 * that a reloaded page would talk to the previous build for as long as
	 * any older tab stayed open.
	 *
	 * Sharing needs Web Locks, `BroadcastChannel`, `localStorage` -- where
	 * the generation is kept -- and the origin private file system, which a
	 * page has only in a secure context: `https://` or `localhost`, and not
	 * `http://192.168.x.x:5173`. Without them this runs a server of its own,
	 * in memory, says so once on the console, and [State.role] is `solo`. A
	 * page that keeps a store does not open there all the same: naming the
	 * store takes `crypto.subtle`, which is a secure context's too.
	 *
	 * Only the leader loads the module, so only the leader is told
	 * [Opts.onProgress] -- and a tab that becomes the leader after its start
	 * is told it then, mid-session, as it loads the module again. [Opts.onBoot]
	 * says which of the two a tab is doing.
	 */
	mode?: Mode

	/**
	 * Which sandbox of the origin this is, for `shared`: tabs share a server
	 * only with tabs that name the same one. [Server.name] unless said, and
	 * `payday` where there is no [Opts.server]; the `sandbox.ts` `pd sandbox
	 * init` writes says the app's name.
	 *
	 * Two apps served from one origin, or one app mounted twice, are two
	 * sandboxes and want two names, in two pages or in one -- otherwise the
	 * first of them serves the other's callers. The lock and channel names are
	 * made from it, `payday-sandbox:<name>`, and so are the record of the
	 * generation and the directory of the data.
	 */
	name?: string

	/**
	 * Variables for the server program's environment -- what `os.Getenv`
	 * reads, in a Go one -- in every mode. Nothing is handed over when this is
	 * not given.
	 *
	 * They are the page's configuration of its server: a server that takes
	 * its callers, seed rows or policy at start, as Paydirt -- the same server
	 * in Rust -- does, and a test page that varies them without rebuilding the
	 * module.
	 *
	 * Names starting with `PAYDAY_SANDBOX_` are the sandbox's, and [start]
	 * rejects an `env` that sets one: it decides `PAYDAY_SANDBOX_DIR`, the
	 * directory of a generation's data in `shared`, and a page that set it
	 * would point two generations at one database. Its own value is laid over
	 * the page's.
	 *
	 * In `shared` the server is started by whichever tab leads, with **that**
	 * tab's `env`, and serves every tab: tabs that pass different values get
	 * whichever the leader passed, and get another's when the leader changes.
	 * Pass the same in every tab.
	 *
	 * grpc-dgram's limit applies: argv and env together under about 8 KB, or
	 * the server is not started and [start] rejects.
	 */
	env?: Record<string, string>
}

/** Load is how far the module has got, and where it is coming from. */
export interface Load {
	/** Bytes so far. */
	loaded: number

	/**
	 * How many there are, or 0 when that is not knowable -- which is a state a
	 * bar needs rather than a number to substitute for:
	 *
	 *   - a response with no `content-length`, which is what a chunked one is;
	 *   - one with a `content-length` **and** a `content-encoding`, where the
	 *     header counts compressed bytes and the stream yields decompressed
	 *     ones, so a ratio of the two sails past 100%.
	 */
	total: number

	/**
	 * `cache` when these bytes are the ones kept from the last visit, and the
	 * server has said they are still current.
	 *
	 * Worth saying out loud on the page. Reading 72MB off a disk moves a bar
	 * exactly like downloading it does, and somebody watching that a second
	 * time will conclude the caching is broken.
	 */
	from: 'network' | 'cache'

	/**
	 * Bytes per second so far, or 0 before there is anything to divide by.
	 *
	 * Averaged over the whole transfer rather than sampled, because what a page
	 * does with it is print it: an instantaneous rate over a stream that
	 * arrives in chunks jitters by a factor of ten between two frames, and a
	 * number nobody can read is worse than no number.
	 *
	 * It is here rather than left to the page because every page would work it
	 * out the same way and get the jitter wrong the same way -- and because the
	 * clock has to start at the **first byte**, which is the one thing a
	 * caller cannot see from the outside.
	 */
	rate: number

	/**
	 * Whether this module is being kept for the next visit.
	 *
	 * False means the next reload does all of this again, and there is one
	 * ordinary reason for it: [Opts.cache] needs a secure context, so a dev
	 * server reached at `http://192.168.x.x:5173` -- a container's, from the
	 * host, by address rather than through a forwarded port -- has nowhere to
	 * keep anything.
	 *
	 * Which is worth a line on the page. Nothing about a download that repeats
	 * says the address it was asked for is the reason.
	 */
	keeping: boolean
}

/**
 * start compiles the app into the page and answers with a transport for it.
 *
 * It resolves once the instance has published its entry point, so a call made
 * on the transport it answers with reaches a server that is up. In `shared`
 * that is whichever server this tab reached, its own or another tab's; and if
 * this tab was the one to start it and it did not come up, `start` rejects
 * with the reason, as `tab` does.
 *
 * Up is answering, and a page need not make a call of its own to find out.
 * The program publishes its entry point only once every service is
 * registered and its seed is in -- that is what `Serve` being the last line
 * of `main` means -- and the port this tab's first call goes out on is bound
 * by the program in the same turn as it is handed over, so nothing posted on
 * it is lost. A follower's first call goes to the leader on the same channel
 * as the request for its connection, after it, and a channel keeps one tab's
 * messages in order. What can still happen to that call is what can happen
 * to any: the tab running the server goes in between, and it ends
 * `Unavailable` at once -- a disconnection, which [Sandbox.state] and
 * [Opts.onBoot] say -- rather than waiting on nobody.
 */
export async function start(opts: Opts): Promise<Sandbox> {
	const at = settle(opts)

	return begin(
		opts.mode ?? 'tab',
		at.name,
		{
			load: (how) => loaded(at, how?.compiling, how?.signal),
			probe: (v) => probe(at.url, v),
			sharing,
			warn: (m) => console.warn(m),
		},
		opts.env,
		{
			...(opts.signal === undefined ? {} : { signal: opts.signal }),
			...(opts.onBoot === undefined ? {} : { onBoot: opts.onBoot }),
		},
	)
}

/** Settled is [Opts] with the server's own said and nothing left to default. */
type Settled = Opts & Required<Pick<Opts, 'name' | 'url' | 'worker'>>

/**
 * settle is the one place that knows a server can be said in two ways.
 *
 * What it refuses, the types allow or a page written in JavaScript does not
 * ask them. A name left out most of all: two servers with none would be one
 * server, and nothing would say so.
 */
function settle(opts: Opts): Settled {
	const { server, ...rest } = opts
	if (server === undefined) {
		if (rest.worker === undefined) throw new Error('payday sandbox: start needs `server`, or the `worker` to run one in')
		return { ...rest, name: rest.name ?? 'payday', url: rest.url ?? '/app.wasm', worker: rest.worker }
	}

	const twice = (['url', 'worker', 'wasmExec'] as const).filter((k) => rest[k] !== undefined)
	if (twice.length > 0) throw new Error(`payday sandbox: ${twice.join(', ')} given beside \`server\`, which says it: start({ server: { ...server, ... } }) is another one`)

	const lacks = (['name', 'worker', 'url'] as const).filter((k) => !server[k])
	if (lacks.length > 0) throw new Error(`payday sandbox: the server given says no ${lacks.join(', ')}`)

	return {
		...rest,
		name: rest.name ?? server.name,
		url: String(server.url),
		worker: server.worker,
		...(server.wasmExec === undefined ? {} : { wasmExec: server.wasmExec }),
	}
}

/** loaded is the module, ready to start a server of as many times as asked. */
async function loaded(opts: Settled, compiling: (() => void) | undefined, signal: AbortSignal | undefined): Promise<Module> {
	const { app, validator } = await load(opts, compiling, signal)

	return { validator, start: (env, signal) => boot(opts, app, validator, env, signal) }
}

/** boot starts a server of the module in a worker. */
async function boot(opts: Settled, app: WasmApp, validator: Validator | undefined, env: Record<string, string> | undefined, signal: AbortSignal | undefined): Promise<Host> {
	if (signal?.aborted) throw signal.reason

	// Made here rather than left to `open`, which would make the same one
	// from the same URL, because ending it is the only way to stop a server
	// half way up: `open` has no signal, and a worker it made is one only its
	// sock can end -- a sock nobody has until the server is up, or until the
	// ready timeout. An abandoned start would leave a program running its
	// init and seed beside the next start's, and in `shared` holding the
	// files' store of the generation the next leader opens. Given one, `open`
	// leaves ending it to whoever gave it, which is [Host.close] here.
	//
	// Against the document rather than this module: what the app passed is
	// its own file, and a bundler rewrites where that lands.
	const worker = new Worker(new URL(opts.worker, location.href), { type: 'module' })

	const report = (event: unknown) => {
		const line = (event as { data?: { paydayStartup?: unknown } }).data?.paydayStartup
		if (typeof line === 'string') opts.onStartupLog?.({ message: line })
		else if (isStartupLog(line)) opts.onStartupLog?.(line)
	}
	if (opts.onStartupLog) worker.addEventListener('message', report)

	let sock: WasmSock
	try {
		sock = await abortable(open(app, {
			worker,

			// Only when it was said: `open` has a default and passing
			// `undefined` is not the same as not passing it.
			...(opts.wasmExec === undefined ? {} : { wasmExec: new URL(opts.wasmExec, location.href) }),
			...(opts.readyTimeoutMs === undefined ? {} : { readyTimeoutMs: opts.readyTimeoutMs }),

			// Only what was asked for: `tab` with no [Opts.env] hands the program
			// nothing, and its server keeps everything in memory, as it always did.
			...(env === undefined ? {} : { env }),
		}), signal)
	} catch (e) {
		// Failed or abandoned, the worker is this function's to end. Abandoned,
		// `open` never settles -- a terminated worker says nothing -- and is
		// left to be collected.
		worker.terminate()
		throw e
	} finally {
		worker.removeEventListener('message', report)
	}

	return {
		validator,
		exited: sock.exited,
		sock,

		// No cast. `createDrpcTransport` answers a Connect `Transport` and an
		// app's `client.ts` takes one, which is the whole reason the sandbox and
		// a real server differ by this line and nothing above it.
		//
		// It used to need `as unknown as`, and that was a **linking** artifact
		// rather than a disagreement about types: a linked package brings its
		// own `node_modules`, and two copies of `@connectrpc/connect` are two
		// nominally different `Transport`s. Published, with the peer dependency
		// it declares, there is one copy.
		dial: () => createDrpcTransport(sock.dial()),

		// The message grpc-dgram's worker answers by serving the port it came
		// with as a peer of its own -- what `sock.dial()` posts, with the end
		// another tab's frames are relayed into instead of one this tab dials.
		serve: (port, door) => sock.worker?.postMessage({ drpc: 'serve', ...(door === undefined ? {} : { door }) } satisfies ServeMessage, [port]),

		close: () => {
			sock.close()
			worker.terminate()
		},
	}
}

/**
 * sharing is what `shared` needs from the page, or nothing where it has not
 * all of it.
 */
function sharing(): { locks: Locks; channel(name: string): Channel; keep: Keep } | undefined {
	const locks = typeof navigator === 'undefined' ? undefined : navigator.locks
	const storage = typeof navigator === 'undefined' ? undefined : navigator.storage
	if (locks === undefined || typeof BroadcastChannel === 'undefined') return undefined
	if (storage?.getDirectory === undefined || typeof localStorage === 'undefined') return undefined

	const Ch = BroadcastChannel
	const root = () => storage.getDirectory!()
	return { locks, channel: (name) => new Ch(name), keep: kept(localStorage, root) }
}

/**
 * kept is where the leader keeps [Kept]: `localStorage`, under the lock's own
 * name, because it is a few bytes that only the holder of that lock writes and
 * every leader reads before anything else -- synchronously, which is the
 * point. A file beside the data would be the same bytes behind a promise.
 */
function kept(store: NonNullable<typeof localStorage>, root: () => Promise<Dir>): Keep {
	const key = (name: string) => `${KEPT}:${name}`

	return {
		read(name) {
			const raw = store.getItem(key(name))
			if (raw === null) return undefined

			const v = JSON.parse(raw) as Partial<Kept> | null
			if (typeof v?.generation !== 'string' || typeof v.up !== 'boolean') return undefined

			return { generation: v.generation, up: v.up, ...(v.validator === undefined ? {} : { validator: v.validator }) }
		},
		write(name, v) {
			store.setItem(key(name), JSON.stringify(v))
		},
		async sweep(name, keep) {
			let dir: Dir
			try {
				dir = await (await (await root()).getDirectoryHandle(KEPT)).getDirectoryHandle(dirName(name))
			} catch {
				// Nothing kept yet, which is nothing to remove.
				return
			}

			const gone: string[] = []
			for await (const v of dir.values()) if (v.name !== keep) gone.push(v.name)

			// Each on its own: one a dying worker still holds is no reason to
			// keep the rest.
			await Promise.all(gone.map((v) => remove(dir, v)))
		},
	}
}

/**
 * remove takes a generation's directory and everything in it, trying again
 * for a moment while something in it is held, and gives up in silence after
 * that: the next leader's sweep tries again.
 *
 * Held is what a reset can meet. The server keeps its files in a store that
 * holds a file of the directory open for as long as it runs -- its lock, which
 * is what makes it one server's at a time -- and a reset sweeps the moment it
 * has terminated the last server's worker, which Chromium lets go of a few
 * milliseconds later (flob measured about five). Tried once and refused, the
 * directory a reset leaves behind would be the one it was asked to remove,
 * there until the next tab takes over. The browser test has not met it: the
 * sweep's own awaits have so far outlasted the release, and it passes with
 * this tried once. This is for the run where they do not.
 */
async function remove(dir: Dir, name: string): Promise<void> {
	const start = Date.now()
	for (let wait = 5; ; wait = Math.min(wait * 2, 200)) {
		try {
			await dir.removeEntry(name, { recursive: true })
			return
		} catch (e) {
			// Gone already is what was asked for.
			if ((e as { name?: unknown } | null)?.name === 'NotFoundError') return
			if (Date.now() - start >= SWEEP_WITHIN) return
		}
		await new Promise<void>((r) => setTimeout(r, wait))
	}
}

/**
 * SWEEP_WITHIN is how long [remove] keeps trying, in milliseconds: well past
 * what a terminated worker takes to let go, and short, since a leader waits
 * for its sweep before it starts its server.
 */
const SWEEP_WITHIN = 2000

/**
 * probe asks whether the module the origin serves is still the build `v`
 * names, without the body: a `HEAD` with the same conditional [load] asks.
 *
 * A `304` is "still it". A `200` is compared rather than believed, because a
 * server is free to ignore a conditional on a `HEAD` and answer in full, and
 * one that does would otherwise read as a new build every time. Anything this
 * cannot read is "still it": a tab steps down on evidence, never on a failed
 * request.
 */
async function probe(url: string, v: Validator): Promise<boolean> {
	const res = await fetch(url, { method: 'HEAD', cache: 'no-store', headers: asking(v) }).catch(() => undefined)
	if (res === undefined || res.status === 304 || !res.ok) return false

	const now = validatorOf(res.headers)
	if (now === undefined) return false

	return v.etag !== undefined ? now.etag !== v.etag : now.lastModified !== v.lastModified
}

/**
 * load answers with the module, from wherever it is, and the validator of the
 * build it is.
 *
 * Compiled here whatever the page asked for, and never left to the worker by
 * its URL: a worker resolves one against its own script and not the document,
 * and a server that is not grpc-dgram's Go one need only take a module.
 */
async function load(opts: Settled, compiling: (() => void) | undefined, signal: AbortSignal | undefined): Promise<{ app: WasmApp; validator: Validator | undefined }> {
	const { url } = opts
	const store = opts.cache === false ? undefined : await opened(opts.cache ?? 'payday-sandbox')
	const kept = store === undefined ? undefined : await store.match(url).catch(() => undefined)

	const res = await fetch(url, {
		// The browser's own cache is not in play. It will not store an entry
		// this size -- see [Opts.cache] -- so asking it to try buys a copy and
		// no hit, and asking it *not* to keeps the two caches from disagreeing
		// about which answer is current.
		cache: 'no-store',
		headers: asking(kept === undefined ? undefined : validatorOf(kept.headers)),

		// A start abandoned is a download stopped, and the compile reading it
		// fails with it.
		...(signal === undefined ? {} : { signal }),
	})

	// The stored one is still the server's answer. Nothing came over the wire
	// but this line of headers.
	if (res.status === 304 && kept !== undefined) {
		if (opts.cacheProgress === false) {
			compiling?.()
			return { app: await WebAssembly.compileStreaming(kept), validator: validatorOf(kept.headers) }
		}
		return { app: await compile(kept, opts.onProgress, compiling, 'cache', keeper(store, url)), validator: validatorOf(kept.headers) }
	}

	if (!res.ok) {
		const body = await res.text().catch(() => '')
		throw new Error(`sandbox: GET ${url} failed: ${res.status} ${res.statusText}${body === '' ? '' : `\n${body}`}`)
	}

	return { app: await compile(res, opts.onProgress, compiling, 'network', keeper(store, url)), validator: validatorOf(res.headers) }
}

/** keeper is how a fetched module is put away, if there is anywhere to put it. */
function keeper(store: Store | undefined, url: string): ((v: Res) => Promise<void>) | undefined {
	return store === undefined ? undefined : (v) => store.put(url, v)
}

/** opened is the cache, or nothing where there is no such thing. */
async function opened(name: string): Promise<Store | undefined> {
	// Absent outside a secure context, and `caches.open` can still refuse --
	// a browser told to allow no site data has the name and not the storage.
	// Neither is an error here: it is the difference between a fast reload and
	// a slow one.
	if (typeof caches === 'undefined') return undefined

	return caches.open(name).catch(() => undefined)
}

/**
 * validatorOf is what names the build a response carries, if anything does.
 *
 * `ETag` first because it is exact; `Last-Modified` is the fallback for a
 * server that does not send one, and it is only good to the second -- which is
 * a rebuild landing inside the same second reading as unchanged. A dev server
 * sends an `ETag`, so this is the path that is almost never taken.
 */
function validatorOf(headers: Res['headers']): Validator | undefined {
	const etag = headers.get('etag')
	if (etag !== null) return { etag }

	const lastModified = headers.get('last-modified')

	return lastModified === null ? undefined : { lastModified }
}

/** asking is the conditional request for the build `v` names, if any. */
function asking(v: Validator | undefined): Record<string, string> {
	if (v?.etag !== undefined) return { 'if-none-match': v.etag }
	if (v?.lastModified !== undefined) return { 'if-modified-since': v.lastModified }

	return {}
}

/**
 * compile turns a response into the module, counting the bytes on the way past
 * and handing a copy to `keep` if there is one.
 *
 * It compiles from the stream rather than from bytes it collected first, which
 * is the point of doing it by hand at all: `compileStreaming` compiles what has
 * arrived while the rest is still arriving, so watching costs only the counter.
 *
 * What comes back is a compiled module rather than the bytes, and that matters
 * on the way to the worker: `open` posts this, and a `WebAssembly.Module` is
 * structured-cloned by sharing the compiled code where a 72MB `ArrayBuffer` is
 * copied.
 */
async function compile(
	res: Res,
	onProgress: ((v: Load) => void) | undefined,
	compiling: (() => void) | undefined,
	from: Load['from'],
	keep: ((v: Res) => Promise<void>) | undefined,
): Promise<WasmApp> {
	const body = res.body
	if (body === null) throw new Error('sandbox: the module arrived with no body')

	// See [Load.total]. An encoded response counts compressed bytes in the
	// header and decompressed ones in the stream, so its header is not a total.
	const total = res.headers.get('content-encoding') === null ? Number(res.headers.get('content-length') ?? 0) : 0

	let seen = 0

	// The first byte and not the request: the wait before it is a round trip
	// and a revalidation, and counting that as transfer time reports a rate
	// that starts at nothing and climbs for the whole download.
	let began = 0

	const counting = new ReadableStream({
		async start(c) {
			const r = body.getReader()
			try {
				for (;;) {
					const { done, value } = await r.read()
					if (done) break
					if (value === undefined) continue

					if (began === 0) began = Date.now()

					seen += value.byteLength
					const ms = Date.now() - began
					onProgress?.({
						loaded: seen,
						total,
						from,
						keeping: keep !== undefined,
						rate: ms === 0 ? 0 : (seen * 1000) / ms,
					})
					c.enqueue(value)
				}

				// The last byte is in, whether or not anybody knew how many
				// there would be: what is left is the compiler's. Said here
				// because only this loop sees the end -- nothing in a [Load]
				// would, when [Load.total] is 0.
				compiling?.()
				c.close()
			} catch (e) {
				c.error(e)
			}
		},
	})

	// Only the three a later visit needs: what it is, and the two ways to ask
	// whether it still is. Carrying the rest would be carrying a `date` and a
	// `content-encoding` that describe a transfer that already happened.
	const over = new Response(counting, { headers: carried(res) })

	// Cloned **before** either side reads, and not awaited: storing is for the
	// next visit and this one should not wait on a disk write. A failure here
	// is a slow reload rather than a broken page -- the quota is the usual
	// reason, and there is nothing to do about it from here.
	//
	// Not for a `304`, which is already what is in the store: writing it back
	// would be reading a copy out to write the same copy in.
	if (keep !== undefined && from === 'network') void keep(over.clone()).catch(() => undefined)

	return WebAssembly.compileStreaming(over)
}

/** carried is the headers a stored response has to keep. */
function carried(res: Res): Record<string, string> {
	const out: Record<string, string> = {
		// Restated rather than copied: `compileStreaming` insists on it, and a
		// response read back out of the cache has to satisfy it too.
		'content-type': 'application/wasm',
	}

	for (const name of ['etag', 'last-modified', 'content-length']) {
		const v = res.headers.get(name)
		if (v !== null) out[name] = v
	}

	return out
}
