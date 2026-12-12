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
 *     const box = await start({ worker: new URL('./sandbox-worker.ts', import.meta.url) })
 *     const c = app(box.transport)
 *
 * Code that only ever ran against a fake is code that has never run. This is
 * the same code, with a different transport under it.
 *
 * # What has to be true of the page
 *
 * Four things, and none of them is payday's to fix. `pd sandbox init` writes
 * what it can and `pd doctor` checks all four, because each fails in a way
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
 *
 * @module
 */

import type { Transport } from '@connectrpc/connect'
import { createDrpcTransport } from '@lesomnus/grpc-dgram/transport/connect'
import { open, type WasmApp, type WasmSock } from '@lesomnus/grpc-dgram/wasm'
import type { Assets } from './assets.js'
import { begin, dirName, KEPT, type Channel, type Host, type Keep, type Kept, type Locks, type Mode, type Module, type State, type Validator } from './shared.js'

export type { Assets } from './assets.js'
export type { Mode, State } from './shared.js'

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

declare const fetch: (url: string, init?: { method?: string; cache?: string; headers?: Record<string, string> }) => Promise<Res>

declare const Response: new (body: unknown, init?: { headers?: Record<string, string> }) => Res

declare const ReadableStream: new (src: {
	start(c: { enqueue(v: Uint8Array): void; close(): void; error(e: unknown): void }): Promise<void>
}) => unknown

// Typed as answering what `open` takes, which is all this asks of it -- and
// which keeps the name `WebAssembly.Module` out of a package compiled without
// a DOM.
declare const WebAssembly: { compileStreaming(src: Res): Promise<WasmApp> }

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
	 * It resolves once this tab is connected to a server of the new
	 * generation, and rejects if this tab is closed first.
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

/** Opts is where the build landed and which worker runs it. */
export interface Opts {
	/**
	 * The module, as the page serves it.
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
	 * It is required rather than defaulted because a default would resolve
	 * against **this** module's URL, which is inside `node_modules` -- so the
	 * app's worker would not be found and the failure would be about a file
	 * nobody wrote. It is also the app's choice: no SQLite at all, for a
	 * server that keeps its data some other way.
	 */
	worker: URL | string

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
	 * Where `wasm_exec.js` is, when it is not at the root.
	 *
	 * It is the JS half of the Go runtime and the instance loads it by URL, so
	 * somebody has to say where. The default is `/wasm_exec.js`, which is right
	 * for a page served at the origin's root and wrong for one mounted under a
	 * path: a console at `/console/` copies the file to `/console/wasm_exec.js`
	 * along with everything else in `public/`, and the root is a 404.
	 *
	 * What that 404 looks like is worth knowing, because it does not mention
	 * this: the worker fails to import a script and the instance never
	 * publishes its entry point, so [start] rejects on the ready timeout --
	 * ten seconds of nothing, and then a message about a server that did not
	 * come up.
	 *
	 * Resolved against the document, like [Opts.worker], so a relative path is
	 * relative to the page and a bundler's base can be handed in as-is:
	 *
	 *     wasmExec: import.meta.env.BASE_URL + 'wasm_exec.js'
	 */
	wasmExec?: string | URL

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
	 * in memory, says so once on the console, and [State.role] is `solo`.
	 *
	 * Only the leader loads the module, so only the leader is told
	 * [Opts.onProgress].
	 */
	mode?: Mode

	/**
	 * Which sandbox of the origin this is, for `shared`: tabs share a server
	 * only with tabs that name the same one. `payday` unless said.
	 *
	 * Two apps served from one origin, or one app mounted twice, are two
	 * sandboxes and want two names -- otherwise the first tab of one serves
	 * the other's pages. The lock and channel names are made from it:
	 * `payday-sandbox:<name>`.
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
 */
export async function start(opts: Opts): Promise<Sandbox> {
	const mode = opts.mode ?? 'tab'
	const url = opts.url ?? '/app.wasm'

	return begin(
		mode,
		opts.name ?? 'payday',
		{
			load: () => loaded(opts, mode),
			probe: (v) => probe(url, v),
			sharing,
			warn: (m) => console.warn(m),
		},
		opts.env,
	)
}

/** loaded is the module, ready to start a server of as many times as asked. */
async function loaded(opts: Opts, mode: Mode): Promise<Module> {
	// Only `shared` asks for the validator: a leader has to say which build it
	// runs, and decides by it which data it starts on. `tab` keeps the
	// shortcut it always had, where `open` does the fetching when there is no
	// cache and no progress to report.
	const { app, validator } = await load(opts, mode === 'shared')

	return { validator, start: (env) => boot(opts, app, validator, env) }
}

/** boot starts a server of the module in a worker. */
async function boot(opts: Opts, app: WasmApp | string, validator: Validator | undefined, env: Record<string, string> | undefined): Promise<Host> {
	const sock = await open(app, {
		// Against the document rather than this module: what the app passed is
		// its own file, and a bundler rewrites where that lands.
		workerUrl: new URL(opts.worker, location.href),

		// Same, and only when it was said: `open` has a default and passing
		// `undefined` is not the same as not passing it.
		...(opts.wasmExec === undefined ? {} : { wasmExec: new URL(opts.wasmExec, location.href) }),

		// Only what was asked for: `tab` with no [Opts.env] hands the program
		// nothing, and its server keeps everything in memory, as it always did.
		...(env === undefined ? {} : { env }),
	})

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
		serve: (port) => sock.worker?.postMessage({ drpc: 'serve' }, [port]),

		close: () => sock.close(),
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
 * build it is when that was asked for.
 *
 * Nothing here happens for a caller that asked for neither progress nor a
 * cache: a URL handed to `open` is fetched by `open`, which is one fewer thing
 * between the page and the compiler. A caller that needs the validator
 * (`shared`) is the exception, because only the response says what it is.
 */
async function load(opts: Opts, validated: boolean): Promise<{ app: WasmApp | string; validator: Validator | undefined }> {
	const url = opts.url ?? '/app.wasm'
	const store = opts.cache === false ? undefined : await opened(opts.cache ?? 'payday-sandbox')
	if (store === undefined && opts.onProgress === undefined && !validated) return { app: url, validator: undefined }

	const kept = store === undefined ? undefined : await store.match(url).catch(() => undefined)

	const res = await fetch(url, {
		// The browser's own cache is not in play. It will not store an entry
		// this size -- see [Opts.cache] -- so asking it to try buys a copy and
		// no hit, and asking it *not* to keeps the two caches from disagreeing
		// about which answer is current.
		cache: 'no-store',
		headers: asking(kept === undefined ? undefined : validatorOf(kept.headers)),
	})

	// The stored one is still the server's answer. Nothing came over the wire
	// but this line of headers.
	if (res.status === 304 && kept !== undefined) {
		return { app: await compile(kept, opts.onProgress, 'cache', keeper(store, url)), validator: validatorOf(kept.headers) }
	}

	if (!res.ok) {
		const body = await res.text().catch(() => '')
		throw new Error(`sandbox: GET ${url} failed: ${res.status} ${res.statusText}${body === '' ? '' : `\n${body}`}`)
	}

	return { app: await compile(res, opts.onProgress, 'network', keeper(store, url)), validator: validatorOf(res.headers) }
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
