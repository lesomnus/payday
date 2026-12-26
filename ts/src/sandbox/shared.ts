/**
 * One server for every tab of an origin, and what each tab sees of it.
 *
 * `tab` is a server per tab: the tab that asked for it loads the module, starts
 * it, and talks to it over a port. `shared` is one server per origin and
 * sandbox name, run by whichever tab holds a Web Lock, and the other tabs talk
 * to it through that tab.
 *
 * # What crosses between tabs
 *
 * drpc frames, not Connect calls. The tab running the server moves bytes and
 * knows nothing of the app's methods; every other tab has the same
 * `createDrpcTransport` over a connection it is the client end of, and the
 * same [SandboxLink] above that, as a tab running its own server has. A call's
 * headers go with the call, so a tab calling as one person and another calling
 * as somebody else are two callers to the server, as they would be over HTTP.
 *
 * Relaying calls instead was the alternative and it is the expensive one: the
 * leader would have to know each method to decode and re-encode it, and
 * streams, cancellation and error details would each need a protocol of their
 * own -- all of which drpc already is.
 *
 * # Who runs the server
 *
 * The holder of the lock `payday-sandbox:<name>`, which every tab requests and
 * keeps requesting for its whole life. The lock is the only thing that decides,
 * so there are never two servers for one name; nothing on the channel is
 * trusted to say who leads. A tab loads the module only once it holds the lock.
 *
 * A change of leader is a **disconnection**: calls and streams in flight end
 * `Unavailable`, and this layer sends nothing again -- see [SandboxLink.detach].
 * A tab the browser discards is no different from one that was closed: its
 * locks go with it, and the next tab takes the one that decides. One it only
 * throttles keeps the lock and keeps relaying, since what is slowed is timers
 * and a relay is messages.
 *
 * # What is kept
 *
 * In `shared` the database outlives the server: it is a file in the origin's
 * private file system (OPFS), under `payday-sandbox/<name>/<generation>/`,
 * and the directory is handed to the server as `PAYDAY_SANDBOX_DIR` -- the one
 * thing this layer tells a server, whichever language it is in, laid over
 * whatever the page itself hands it ([Opts.env]). A generation is a directory,
 * so a new one is an empty database by construction, and nothing is ever
 * cleared in place.
 *
 * The leader decides the generation, before the server starts, from what it
 * keeps for the name ([Kept]): the generation, the validator of the module
 * that made it, and whether a server ever came up on it. The same module on
 * data a server came up on is the same generation, so a change of leader is a
 * disconnection and nothing more. A module with another validator is a new
 * one -- the page links no migration, and an old database under a new schema
 * would surface as SQL errors -- and so is data no server came up on, which is
 * a tab closed in the middle of seeding. [Sandbox.reset] is a new one on
 * purpose. Every other generation's directory is removed as a leader starts.
 *
 * The validator and not a hash of the schema, because the page has nothing to
 * ask the server before it is up: a program that exits on the way up reaches
 * the page only as "exited". A rebuilt module is a different server, whatever
 * it changed.
 *
 * Everything this needs from a page is handed in ([Deps]), so that several
 * "tabs" can run in one process against a fake lock manager and channel and a
 * real drpc server. `index.ts` hands in the page's.
 *
 * @module
 */

import type { Transport } from '@connectrpc/connect'
import { Conn } from '@lesomnus/grpc-dgram'
import { createDrpcTransport } from '@lesomnus/grpc-dgram/transport/connect'
import { PortTransport, type PortLike } from '@lesomnus/grpc-dgram/transport/port'
import type { WasmSock } from '@lesomnus/grpc-dgram/wasm'
import { random } from '../random.js'
import { assets } from './assets.js'
import { DEV, knock } from './door.js'
import type { Sandbox } from './index.js'
import { SandboxLink } from './link.js'

// What this module needs from a page, declared rather than by putting `DOM` in
// `lib` -- see `index.ts` and `store/idb.ts` for why. Each is in a page, a
// worker and Node, and the list is also the documentation of how little is
// asked for.
export interface AbortSignal {
	readonly aborted: boolean
	readonly reason: unknown
	addEventListener(type: 'abort', fn: () => void, opts?: { once?: boolean }): void
	removeEventListener(type: 'abort', fn: () => void): void
}
declare const AbortController: { new (): { readonly signal: AbortSignal; abort(reason?: unknown): void } }

interface MessagePortLike {
	postMessage(v: unknown): void
	onmessage: ((ev: { data: unknown }) => void) | null
	addEventListener(type: string, fn: (ev: unknown) => void): void
	removeEventListener(type: string, fn: (ev: unknown) => void): void
	start(): void
	close(): void
}
declare const MessageChannel: { new (): { readonly port1: MessagePortLike; readonly port2: MessagePortLike } }

declare function setTimeout(f: () => void, ms: number): unknown
declare function clearTimeout(t: unknown): void

/** Mode is a server per tab, or one for every tab of the origin. */
export type Mode = 'tab' | 'shared'

/**
 * State is where this tab stands with the server.
 *
 * It is replaced rather than changed, so a page that keeps the last one it saw
 * can compare.
 */
export interface State {
	/**
	 * `solo` is a server of this tab's own -- `tab` mode, or `shared` asked
	 * for where a page cannot share (see [Opts.mode]). `leader` runs the
	 * server the other tabs use; `follower` uses the one another tab runs.
	 */
	readonly role: 'solo' | 'leader' | 'follower'

	/**
	 * Whether there is a server underneath right now. False between a leader
	 * going and the next one being up, and calls made then fail `Unavailable`
	 * at once. Independent of [Sandbox.reachable]: a call goes out only when
	 * both hold.
	 */
	readonly connected: boolean

	/**
	 * Which data the server holds, or `undefined` before any server was
	 * reached.
	 *
	 * It changes exactly when what the server holds is no longer what it
	 * held. A page that kept anything about the data -- a local store, writes
	 * it has not sent -- kept it about data that no longer exists once this
	 * changes, and the simplest correct answer to that is a reload.
	 *
	 * In `tab` mode, and `solo`, the database is in the server's memory, so
	 * that is every time a server starts. In `shared` the database is kept,
	 * so it is a [Sandbox.reset], or a module built since the data was made
	 * -- and not a change of leader, which is a disconnection and keeps it.
	 */
	readonly generation: string | undefined

	/**
	 * Why the last server this tab knows of did not start or stopped on its
	 * own, until one is up again. A tab whose server will not start retries
	 * after a wait that doubles each time, so this is what a page shows rather
	 * than a spinner that never ends.
	 */
	readonly error: Error | undefined
}

/**
 * Boot is how far this tab has got towards a server it can call, which is what
 * a page shows while [start] has not answered and whenever the server is being
 * started again afterwards.
 *
 * [Load] says how many bytes; this says what the wait is *for*, and the two
 * are separate because most of a start has no bytes in it. After the last byte
 * the module still has to finish compiling, a worker has to start, and the
 * program has to run its init and -- the first time, on an empty database --
 * make the schema and the first rows. None of that moves a bar, and a page
 * that only has the bar shows a full one that does not go away.
 *
 * Told in order, each step once per attempt (a `retrying` each time), and with
 * nothing implied by a count: a response whose length is not knowable -- [Load.total]
 * 0, which a `.br` the template's build serves always is -- still gets
 * `compiling` the moment its last byte is in. So "the bytes are done" is read
 * off this and never inferred from `loaded === total`.
 *
 * The steps, by what a page might say:
 *
 *   - `loading`: this tab is reading the module. [Opts.onProgress] is told
 *     the bytes from here until `compiling`, and [Load.from] says whether they
 *     are the network's or the last visit's.
 *   - `compiling`: every byte is in and the compiler is finishing. It
 *     compiles as the bytes arrive, so this is usually short; read back from
 *     the cache, where bytes arrive faster than they compile, it is most of
 *     the wait.
 *   - `starting`: the module is compiled and a server of it is being
 *     started: a worker, the Go runtime, the program's init and its seed.
 *     [Opts.readyTimeoutMs] is how long this may take. A reset is this and
 *     `ready` and nothing before them, since the module is already compiled.
 *   - `waiting`: `shared` only. This tab is waiting for a server another tab
 *     runs -- for the tab that holds the lock to say it is up, or for one to
 *     take the lock. It is also where every tab starts, until it knows whether
 *     it is the one to load the module. A tab that waits is told no bytes and
 *     no `compiling`: those happen in the other tab.
 *   - `retrying`: a server did not start, or stopped on its own, and another
 *     attempt will be made; see [Boot.error] and [Boot.at]. What follows it is
 *     `waiting` or `loading` as the next attempt begins -- so a page that wants
 *     to keep the reason on the screen keeps it itself until `ready`.
 *   - `ready`: this tab is connected, and a call made now is answered. It is
 *     [State.connected] becoming true, said here too so that one callback
 *     describes the whole wait.
 *
 * A failure no attempt will follow is not a step: the start this tab is
 * waiting on rejects with it, and a server of a tab's own that stops after
 * that says so in [State] and is started again only by [Sandbox.reset]. The
 * next attempt is a new one all the same, and says its steps again: a reset
 * of a tab's own that failed and is asked again is `starting`, `starting`,
 * `ready` -- the second `starting` being the one a page that drew the
 * failure needs, to know the retry began.
 *
 * The same steps describe a start in the middle of a session. In `shared`,
 * when the tab running the server goes, the tab that takes over says
 * `loading` and is told [Opts.onProgress] again -- it loads the module afresh,
 * from the cache when it can -- and the others say `waiting`; every tab ends on
 * `ready`.
 */
export type Boot =
	| { readonly step: 'loading' | 'compiling' | 'waiting' | 'ready' }
	/** Reopening a generation that previously reached ready, independent of module caching. */
	| { readonly step: 'starting'; readonly reopening?: boolean }
	| {
		readonly step: 'retrying'

		/**
		 * Why the last attempt failed -- also [State.error]. In a tab that
		 * waits it is the message the failing tab posted, as an `Error` with
		 * that message and nothing else: its stack and cause stayed in that
		 * tab.
		 */
		readonly error: Error

		/**
		 * When this tab will itself try again, as `Date.now()` reads, or
		 * `undefined` when it does not know.
		 *
		 * It is known only to the tab whose server failed, after a wait that
		 * doubles each time (1s to 30s). Every other tab keeps asking for the
		 * lock, and any of them may take it first and try at once -- so in a
		 * tab that waits this is `undefined`, and the next step says when an
		 * attempt began.
		 */
		readonly at: number | undefined
	}

/** Validator is what names one build of the module, as the server said it. */
export interface Validator {
	readonly etag?: string
	readonly lastModified?: string
}

/** Host is a running server, as the tab that started it holds it. */
export interface Host {
	/** The build it runs, or `undefined` where the server named none. */
	readonly validator: Validator | undefined

	/** Settles when the server is gone on its own. */
	readonly exited: Promise<unknown>

	/** The wasm instance, for a page that wants it. */
	readonly sock: WasmSock | undefined

	/** dial is this tab's own connection, directly to the server. */
	dial(): Transport

	/**
	 * serve hands the server one end of a channel to serve as a peer of its
	 * own -- the end another tab's frames are relayed into -- at `door`, or at
	 * the `app` one without it.
	 */
	serve(port: MessagePortLike, door?: string): void

	close(): void
}

/**
 * Module is the app, loaded and not yet started: what a leader knows before
 * there is a server, which is the validator that decides the generation.
 */
export interface Module {
	/** The build it is, or `undefined` where the origin named none. */
	readonly validator: Validator | undefined

	/**
	 * start runs a server of it, resolving once it is up. `env` is the
	 * program's environment, and nothing is handed over without one: `tab`
	 * passes the page's [Opts.env] or none, and its server keeps everything
	 * in memory either way.
	 *
	 * `signal` abandons a start in progress: it rejects with the signal's
	 * reason and takes down whatever it had started, the worker above all --
	 * one left to finish starting would hold the files' store of the
	 * generation the next leader is about to open.
	 */
	start(env?: Record<string, string>, signal?: AbortSignal): Promise<Host>
}

/**
 * Kept is what the leader keeps for a sandbox's name between servers, and
 * between visits.
 */
export interface Kept {
	/** The generation the data is, and the name of its directory. */
	readonly generation: string

	/** The validator of the module that made the data, if it had one. */
	readonly validator?: Validator

	/**
	 * Whether a server ever came up on it. False is data a server was still
	 * making -- the schema and the first rows -- when its tab went.
	 */
	readonly up: boolean
}

/** Keep is where a leader keeps [Kept], and the directories it names. */
export interface Keep {
	read(name: string): Kept | undefined
	write(name: string, v: Kept): void

	/**
	 * sweep removes every generation's directory under the name's but
	 * `keep`'s. Best effort: a directory a worker still holds a file of
	 * refuses. One the page has just terminated lets go a moment later, so it
	 * is tried again for that moment; one held after it is removed the next
	 * time.
	 */
	sweep(name: string, keep: string): Promise<void>
}

/** Locks is the part of the Web Locks API this uses. */
export interface Locks {
	request(name: string, opts: { signal?: AbortSignal }, f: () => Promise<void> | void): Promise<unknown>
}

/** Channel is the part of a `BroadcastChannel` this uses. */
export interface Channel {
	postMessage(v: unknown): void
	addEventListener(type: 'message', fn: (ev: { data: unknown }) => void): void
	close(): void
}

/** Deps is what this needs from a page, handed in. */
export interface Deps {
	/**
	 * load fetches and compiles the module, and starts nothing. `compiling`
	 * is told once every byte is in, which only the loader can see; `signal`
	 * abandons the load, the download with it.
	 */
	load(how?: { compiling?: () => void; signal?: AbortSignal }): Promise<Module>

	/**
	 * probe asks the origin whether the module it serves now is still the one
	 * `v` names, without downloading it. True is "it changed"; anything this
	 * cannot tell is false, because a tab that steps down on a guess is a tab
	 * that can be made to step down forever.
	 */
	probe(v: Validator): Promise<boolean>

	/**
	 * sharing is what sharing needs, or `undefined` where the page cannot
	 * have all of it. Called only for `shared`, so `tab` touches none of it --
	 * no lock, no channel, and nothing kept.
	 */
	sharing(): { locks: Locks; channel(name: string): Channel; keep: Keep } | undefined

	/** warn is told, once per realm, that `shared` was asked for and not had. */
	warn(message: string): void
}

/**
 * The names of the two kinds of lock and of the channel, from the sandbox's
 * name -- so two apps on one origin, or one app mounted twice, do not share by
 * accident.
 */
export const leaderLock = (name: string) => `payday-sandbox:${name}`
export const tabLock = (name: string, tab: string) => `payday-sandbox:${name}:tab:${tab}`
export const channelName = (name: string) => `payday-sandbox:${name}`

/**
 * The directory everything a shared sandbox keeps is under, in the origin's
 * private file system: one per name, and in it one per generation.
 */
export const KEPT = 'payday-sandbox'

/**
 * dirName is the name's directory, spelt so that no name is two directories
 * or a path: what is not a letter, a digit, `-` or `.` is `_` and its code in
 * hexadecimal. `payday` is `payday`, and `a/b` is `a_2f_b` rather than a
 * directory inside another -- or a name with a `?`, which a SQLite URI would
 * read as the start of its parameters.
 */
export const dirName = (name: string) => name.replace(/[^A-Za-z0-9.-]/g, (c) => `_${c.charCodeAt(0).toString(16)}_`)

/** dirOf is what a server of generation `g` is handed as `PAYDAY_SANDBOX_DIR`. */
export const dirOf = (name: string, g: string) => `/${KEPT}/${dirName(name)}/${g}`

/** The environment variable a server reads it from: see [dirOf]. */
export const SANDBOX_DIR = 'PAYDAY_SANDBOX_DIR'

/**
 * RESERVED is the prefix of the names this layer keeps in a server's
 * environment: [SANDBOX_DIR] now, and whatever it has to tell a server next,
 * which a page's own names must not already be using.
 */
export const RESERVED = 'PAYDAY_SANDBOX_'

/**
 * envOf is what a leader of generation `g` starts its server with: the page's
 * environment, and this layer's laid over it.
 *
 * Over and not under, although [begin] already refused a page's name with the
 * prefix: the directory is what keeps two generations from being one database,
 * and that should not rest on one check alone.
 */
export const envOf = (env: Record<string, string> | undefined, name: string, g: string): Record<string, string> => ({ ...env, [SANDBOX_DIR]: dirOf(name, g) })

/**
 * Message is everything this posts on the channel.
 *
 * A plain object with the key `pdsandbox`, which nothing else on an origin
 * puts there; anything without it, or with a kind this does not know, is
 * dropped in silence, as a port drops input it cannot read.
 */
export type Message =
	/** A tab that has just arrived, asking the leader to say it is up. */
	| { pdsandbox: 'who'; tab: string }
	/**
	 * A tab that holds the lock now and is starting a server. Posted at once,
	 * before anything is loaded: it is what makes every other tab end its
	 * calls in flight promptly, since they are on a relay that no longer
	 * exists and a port connection has no timer that would ever end them.
	 */
	| { pdsandbox: 'starting'; leader: string }
	/** The leader, with the server up. */
	| { pdsandbox: 'up'; leader: string; generation: string; validator?: Validator }
	/**
	 * The leader, stopping on purpose, and why if it is a failure. A failure
	 * is also how a tab waiting on a reset learns it failed: see
	 * [Shared.resetFailed].
	 */
	| { pdsandbox: 'going'; leader: string; error?: string }
	/** A tab asking the leader for a connection to the server. */
	| { pdsandbox: 'open'; leader: string; tab: string; conn: number }
	/**
	 * The same, to a door of the server's by name. A kind of its own and not a
	 * field of `open`, which a leader of an earlier build would read past and
	 * connect the tab to the `app` door: this one it drops, and it says goodbye
	 * to the frames that follow, as to any connection it does not have.
	 */
	| { pdsandbox: 'door'; leader: string; tab: string; conn: number; door: string }
	/**
	 * One posted message of one connection, toward the leader (`up`) or the
	 * tab (`down`). A 0-byte one is the goodbye, relayed like any other, and
	 * whoever sees it forgets the connection.
	 */
	| { pdsandbox: 'frame'; to: 'leader' | 'tab'; leader: string; tab: string; conn: number; data: Uint8Array }
	/** A tab that found the module changed under the leader. */
	| { pdsandbox: 'stale'; leader: string }
	/**
	 * A tab asking the leader to start the data again. `generation` is the
	 * one it wants gone, so a leader that already started another -- for
	 * another tab's reset, or a reset this tab sent twice -- does nothing.
	 */
	| { pdsandbox: 'reset'; leader: string; generation: string }

const kinds = new Set(['who', 'starting', 'up', 'going', 'open', 'door', 'frame', 'stale', 'reset'])

function isMessage(v: unknown): v is Message {
	if (typeof v !== 'object' || v === null) return false
	const kind = (v as { pdsandbox?: unknown }).pdsandbox
	return typeof kind === 'string' && kinds.has(kind)
}

const GOODBYE = new Uint8Array(0)

/** How long a tab whose server would not start waits before asking again. */
export function backoff(failures: number): number {
	return Math.min(1000 * 2 ** Math.max(0, failures - 1), 30_000)
}

/**
 * fresh is a name for a tab, a term of a leader or a generation: it has to be
 * distinct, and need not be unguessable -- nobody is on the other side of
 * this but the same origin. So a page with no random source (plain HTTP, in
 * some browsers) still gets one.
 */
let count = 0
function fresh(): string {
	try {
		return Array.from(random(8), (b) => b.toString(16).padStart(2, '0')).join('')
	} catch {
		return `${Date.now().toString(36)}-${(++count).toString(36)}`
	}
}

// The sandboxes said to be running alone: once each, since a page may start
// several and one of them saying it says nothing of the next.
const warned = new Set<string>()

/**
 * How is what a page asks of a start beyond the module and the mode:
 * [Opts.signal] and [Opts.onBoot].
 */
export interface How {
	readonly signal?: AbortSignal
	readonly onBoot?: (v: Boot) => void
}

/**
 * begin starts a sandbox in the mode asked for: a server of this tab's own, or
 * a share of the origin's. `env` is the page's environment for the server
 * ([Opts.env]), handed to every server this tab starts.
 */
export async function begin(mode: Mode, name: string, deps: Deps, env?: Record<string, string>, how: How = {}): Promise<Sandbox> {
	const taken = Object.keys(env ?? {}).filter((k) => k.startsWith(RESERVED))
	if (taken.length > 0) {
		// Refused in every mode, although only `shared` sets one now: a page
		// that works in `tab` and stops working when it shares is a page whose
		// author learns this later and further from the cause.
		throw new Error(`payday sandbox: env sets ${taken.join(', ')}, and names starting with ${RESERVED} are reserved for the sandbox: it decides ${SANDBOX_DIR}, the directory of each generation of data, and a page that set it would point two generations at one database`)
	}

	// Before anything is asked for, so that a start abandoned already takes
	// nothing -- no lock, no channel, no download.
	if (how.signal?.aborted) throw how.signal.reason

	// A copy, so that a page changing its object afterwards does not change
	// what a reset, or the next leader in this tab, starts a server with.
	const own = env === undefined ? undefined : { ...env }

	if (mode === 'shared') {
		const can = deps.sharing()
		if (can !== undefined) return Shared.open(name, can.locks, can.channel(channelName(name)), can.keep, deps, own, how)

		// Said rather than refused: a page reached at `http://192.168.x.x:5173`
		// has no Web Locks, and a sandbox that works there alone is more use
		// than one that does not start. `state.role` says it too, for a page
		// that wants to show it.
		if (!warned.has(name)) {
			warned.add(name)
			deps.warn('payday sandbox: `shared` needs Web Locks, BroadcastChannel, localStorage and the origin private file system, and this page has not all of them (an insecure context?) -- running a server of its own, in memory')
		}
	}

	return solo(deps, own, how)
}

/**
 * Told is how [Opts.onBoot] is told: each step once, a page's callback that
 * throws is the page's own, and nothing after the start was abandoned or the
 * sandbox closed -- a page that left is not told what it left behind.
 */
class Told {
	private last: Boot['step'] | undefined
	private quiet = false

	constructor(private readonly fn: ((v: Boot) => void) | undefined) {}

	say(v: Boot): void {
		if (this.quiet || this.fn === undefined) return
		// A `retrying` each time: it is another failure, with its own reason.
		if (v.step !== 'retrying' && v.step === this.last) return
		this.last = v.step
		try { this.fn(v) } catch { /* the page's own */ }
	}

	hush(): void {
		this.quiet = true
	}

	/**
	 * forget is an attempt that ended in a failure nothing will try again,
	 * which no step says: the next attempt's first step is news, even where
	 * it is the step this one ended on.
	 */
	forget(): void {
		this.last = undefined
	}
}

/**
 * abortable is `p`, or the signal's reason the moment it is aborted. What `p`
 * answers after that is nobody's, so it goes to `drop` -- a server started for
 * a page that stopped waiting for it is a server to stop.
 *
 * It does not rely on `p` heeding the signal, although what this package hands
 * it does: a start that is abandoned is abandoned now, whatever is underneath.
 */
export function abortable<T>(p: Promise<T>, signal: AbortSignal | undefined, drop?: (v: T) => void): Promise<T> {
	if (signal === undefined) return p
	return new Promise<T>((resolve, reject) => {
		const stop = () => reject(signal.reason)
		if (signal.aborted) stop()
		else signal.addEventListener('abort', stop, { once: true })
		p.then(
			(v) => {
				signal.removeEventListener('abort', stop)
				if (signal.aborted) drop?.(v)
				else resolve(v)
			},
			(e) => {
				signal.removeEventListener('abort', stop)
				reject(e)
			},
		)
	})
}

/** devOf is a transport on the `dev` door of a server this tab runs. */
const devOf = (host: Host): Transport => knock(DEV, () => {
	const ch = new MessageChannel()
	host.serve(ch.port2, DEV)
	return ch.port1
})

/** solo is a server of this tab's own, which is what `tab` always was. */
async function solo(deps: Deps, env: Record<string, string> | undefined, how: How): Promise<Sandbox> {
	const told = new Told(how.onBoot)
	const signal = how.signal

	let mod: Module
	let host: Host
	try {
		told.say({ step: 'loading' })
		mod = await abortable(deps.load({ compiling: () => told.say({ step: 'compiling' }), ...(signal === undefined ? {} : { signal }) }), signal)
		told.say({ step: 'starting' })
		host = await abortable(mod.start(env, signal), signal, (h) => h.close())
	} catch (e) {
		told.hush()
		throw e
	}

	const link = new SandboxLink(host.dial(), devOf(host))
	const watchers = new Set<(s: State) => void>()
	let state: State = { role: 'solo', connected: true, generation: fresh(), error: undefined }
	let closed = false
	let resetting: Promise<void> | undefined

	// The server this tab means to be running: not one it stopped itself, for
	// a reset or a close, whose `exited` settles all the same.
	let serving: Host | undefined = host

	const set = (next: Partial<State>) => {
		state = { ...state, ...next }
		for (const fn of [...watchers]) {
			try { fn(state) } catch { /* the page's own */ }
		}
	}

	// A server that ends on its own -- a panic, a `log.Fatal` after it was up,
	// a `main` that returned -- is a server this tab no longer has, and its
	// calls would otherwise fail with nothing in `state` to say why. Nothing
	// starts it again: in `tab` there is no other tab to, and a server that
	// exited once is likely to again. [Sandbox.reset] does, when asked.
	const watchExit = (h: Host) => {
		void h.exited.then((cause) => {
			if (serving !== h) return
			serving = undefined
			const error = asError(cause ?? 'the sandbox server exited')
			link.detach(error)
			set({ connected: false, error })
		})
	}
	watchExit(host)
	told.say({ step: 'ready' })

	// A new server of the module already loaded: its database is in its
	// memory, so a new server is all a reset of it is.
	const reset = async () => {
		if (closed) throw new Error('payday sandbox: reset of a sandbox that was closed')
		link.detach('the sandbox is being reset')
		set({ connected: false })
		serving = undefined
		host.close()
		told.say({ step: 'starting' })
		try {
			host = await mod.start(env)
		} catch (e) {
			told.forget()
			set({ error: asError(e) })
			throw e
		}
		if (closed) {
			host.close()
			return
		}
		serving = host
		watchExit(host)
		link.attach(host.dial(), devOf(host))
		set({ connected: true, generation: fresh(), error: undefined })
		told.say({ step: 'ready' })
	}

	return {
		transport: link.transport,
		dev: link.dev,
		assets: assets(link.transport),
		get reachable() { return link.reachable },
		set reachable(value: boolean) { link.reachable = value },
		get sock() { return host.sock },
		get state() { return state },
		watch: (fn) => { watchers.add(fn); return () => { watchers.delete(fn) } },
		reset: () => {
			resetting ??= reset().finally(() => { resetting = undefined })
			return resetting
		},
		close: () => {
			if (closed) return
			closed = true
			told.hush()
			serving = undefined
			link.close()
			host.close()
			if (!state.connected) return
			set({ connected: false })
		},
	}
}

/**
 * Relay is a port-shaped object over the channel: what a tab that does not run
 * the server hands `PortTransport` for its end of one connection.
 */
class Relay implements PortLike {
	private readonly listeners = new Set<(ev: unknown) => void>()

	// Silent is a connection whose leader is already gone: its goodbye would
	// go to nobody, and to the next leader it would be noise about a
	// connection it never had.
	silent = false

	constructor(
		private readonly channel: Channel,
		readonly leader: string,
		readonly tab: string,
		readonly conn: number,
	) {}

	postMessage(data: Uint8Array): void {
		if (this.silent) return
		this.channel.postMessage({ pdsandbox: 'frame', to: 'leader', leader: this.leader, tab: this.tab, conn: this.conn, data } satisfies Message)
	}

	addEventListener(type: string, fn: (ev: unknown) => void): void {
		if (type === 'message') this.listeners.add(fn)
	}

	removeEventListener(type: string, fn: (ev: unknown) => void): void {
		if (type === 'message') this.listeners.delete(fn)
	}

	deliver(data: Uint8Array): void {
		for (const fn of [...this.listeners]) fn({ data })
	}

	close(): void {
		this.listeners.clear()
	}
}

/** Term is one tab's time holding the lock. */
interface Term {
	readonly id: string
	release: () => void
	/** The module this term loaded, which a reset starts again. */
	module: Module | undefined
	host: Host | undefined
	generation: string | undefined
	checking: boolean
	resetting: boolean
	/**
	 * What abandons what this term is doing -- the load, the server's start --
	 * once it is over: a worker still starting for a term that ended would
	 * hold the store the next one is about to open.
	 */
	readonly stop: { readonly signal: AbortSignal; abort(reason?: unknown): void }
	/** The leader's end of each relayed connection, by `tab/conn`. */
	readonly conns: Map<string, MessagePortLike>
	/** The request for each connected tab's lock, granted when it is gone. */
	readonly tabs: Map<string, { abort(): void }>
}

/** Shared is one tab's part in a sandbox shared by every tab of the origin. */
class Shared {
	readonly link = new SandboxLink()
	readonly id = fresh()

	private state: State = { role: 'follower', connected: false, generation: undefined, error: undefined }
	private readonly watchers = new Set<(s: State) => void>()
	private closed = false
	private readonly told: Told

	// As a follower: the leader this tab is connected to, and through what.
	private leader: string | undefined
	// The last tab to say it took the lock. A channel keeps each sender's
	// messages in order and nothing more, so an `up` a dead leader posted can
	// arrive after its successor's `starting`; connecting to it would be a
	// connection nobody answers once the successor lets the lock go too.
	private latest: string | undefined
	// The last leader this tab was connected to, which [leader] forgets once
	// it goes: a reset's `going` is two, and the second is the one that says
	// whether the new server started.
	private followed: string | undefined
	private conn: { relay: Relay; conn: Conn } | undefined
	// And its connection to the `dev` door, once a call was made on it.
	private dev: Relay | undefined
	private conns = 0
	private probed = false

	// As a leader: the term, and how many starts in a row have failed.
	private term: Term | undefined
	private failures = 0
	private queued: { abort(): void } | undefined
	private retry: unknown

	private releaseTab: (() => void) | undefined
	private settle: { resolve: () => void; reject: (e: unknown) => void } | undefined

	// A reset this tab asked for and has not seen happen: the generation it
	// wants gone, and the page waiting on it.
	private resetting: { from: string; done: Promise<void>; resolve: () => void; reject: (e: unknown) => void } | undefined

	private constructor(
		private readonly name: string,
		private readonly locks: Locks,
		private readonly channel: Channel,
		private readonly keep: Keep,
		private readonly deps: Deps,
		private readonly env: Record<string, string> | undefined,
		onBoot: ((v: Boot) => void) | undefined,
	) {
		this.told = new Told(onBoot)
	}

	static async open(name: string, locks: Locks, channel: Channel, keep: Keep, deps: Deps, env: Record<string, string> | undefined, how: How = {}): Promise<Sandbox> {
		const s = new Shared(name, locks, channel, keep, deps, env, how.onBoot)
		const ready = new Promise<void>((resolve, reject) => { s.settle = { resolve, reject } })
		const signal = how.signal

		// Until this tab knows whether it is the one to load the module, it is
		// waiting for a server -- whoever's it turns out to be.
		s.told.say({ step: 'waiting' })

		try {
			// Held before anything is posted, so that by the time a leader
			// asks for it -- having been told this tab exists -- it is this
			// tab's and is granted only when the tab is gone.
			await abortable(new Promise<void>((granted, failed) => {
				locks.request(tabLock(name, s.id), signal === undefined ? {} : { signal }, () => {
					// Granted as it was abandoned: nobody is left to let it go.
					if (signal?.aborted) return
					granted()
					return new Promise<void>((release) => { s.releaseTab = release })
				}).catch(failed)
			}), signal)
		} catch (e) {
			// Granted in the moment it was abandoned is still held: let go.
			s.releaseTab?.()
			s.told.hush()
			channel.close()
			throw e
		}

		channel.addEventListener('message', (ev) => s.receive(ev.data))
		s.queue()
		s.post({ pdsandbox: 'who', tab: s.id })

		// Abandoned while it waits -- for the lock, for a leader to say it is
		// up, for its own server to start -- is the start rejecting with the
		// reason and [close] taking everything back: the term and its worker,
		// the lock asked for, the channel, this tab's lock. After the start is
		// over the signal means nothing; stopping a sandbox that started is
		// what `close` is for.
		const abandon = () => {
			const waiting = s.settle
			s.settle = undefined
			waiting?.reject(signal?.reason)
		}
		signal?.addEventListener('abort', abandon, { once: true })

		try {
			await ready
		} catch (e) {
			s.close()
			throw e
		} finally {
			signal?.removeEventListener('abort', abandon)
		}

		const link = s.link
		return {
			transport: link.transport,
			dev: link.dev,
			assets: assets(link.transport),
			get reachable() { return link.reachable },
			set reachable(value: boolean) { link.reachable = value },
			get sock() { return s.term?.host?.sock },
			get state() { return s.state },
			watch: (fn) => { s.watchers.add(fn); return () => { s.watchers.delete(fn) } },
			reset: () => s.reset(),
			close: () => s.close(),
		}
	}

	private post(m: Message): void {
		if (this.closed) return
		this.channel.postMessage(m)
	}

	private set(next: Partial<State>): void {
		const was = this.state
		const now: State = { ...was, ...next }
		if (now.role === was.role && now.connected === was.connected && now.generation === was.generation && now.error === was.error) return
		this.state = now
		if (now.connected && this.settle !== undefined) {
			this.settle.resolve()
			this.settle = undefined
		}
		if (now.connected && !was.connected) this.told.say({ step: 'ready' })
		for (const fn of [...this.watchers]) {
			// One page's watcher throwing is not a reason for another's not to
			// hear, nor for this tab to stop following its leader.
			try { fn(now) } catch { /* the page's own */ }
		}
		if (now.connected) this.resetDone()
	}

	private receive(m: unknown): void {
		if (this.closed || !isMessage(m)) return
		switch (m.pdsandbox) {
			case 'who':
				if (this.term?.host !== undefined) this.announce(this.term)
				return
			case 'starting':
				// Another tab holds the lock, so whatever this one was
				// connected to is gone.
				this.latest = m.leader
				if (this.term === undefined) {
					this.lost('the tab running the sandbox server changed')
					this.told.say({ step: 'waiting' })
				}
				return
			case 'up':
				if (this.term === undefined) this.found(m.leader, m.generation, m.validator)
				return
			case 'going': {
				if (this.term !== undefined) return
				const error = typeof m.error === 'string' ? new Error(m.error) : undefined

				// The leader this tab is connected to; or, waiting, the last tab
				// to say it took the lock -- whose start it is waiting on -- or
				// failing that the one it followed until its first `going`. A
				// leader older than those is old news.
				if (m.leader !== (this.leader ?? this.latest ?? this.followed)) return
				this.lost(error ?? 'the tab running the sandbox server stopped it', error)
				if (error !== undefined) this.resetFailed(error)
				this.told.say(error === undefined ? { step: 'waiting' } : { step: 'retrying', error, at: undefined })
				return
			}
			case 'open':
			case 'door':
				if (this.term !== undefined && m.leader === this.term.id) this.accept(this.term, m.tab, m.conn, m.pdsandbox === 'door' ? m.door : undefined)
				return
			case 'frame':
				if (!(m.data instanceof Uint8Array)) return
				if (m.to === 'leader') this.toServer(m.leader, m.tab, m.conn, m.data)
				else this.toTab(m.leader, m.tab, m.conn, m.data)
				return
			case 'stale':
				if (this.term !== undefined && m.leader === this.term.id) this.check(this.term)
				return
			case 'reset':
				// Only by the leader it was meant for, and only of the data it
				// was asked about: a tab that took over since, or data started
				// again since, is a reset that already happened or one the
				// asking tab sends again to whoever is up -- see [resetDone].
				if (this.term !== undefined && m.leader === this.term.id && m.generation === this.term.generation) void this.restart(this.term)
				return
		}
	}

	// ---------------------------------------------------------------------
	// following
	// ---------------------------------------------------------------------

	/** found is a leader that says it is up. */
	private found(leader: string, generation: string, validator: Validator | undefined): void {
		if (this.conn !== undefined && this.leader === leader) return
		if (this.latest !== undefined && this.latest !== leader) return
		this.drop()

		this.leader = leader
		this.followed = leader
		const relay = new Relay(this.channel, leader, this.id, ++this.conns)
		this.post({ pdsandbox: 'open', leader, tab: this.id, conn: relay.conn })

		// `transfer: false` because a channel clones: there is nothing to hand
		// over, and asking to is an error the adapter would retry as a copy
		// on every frame.
		const conn = new Conn(new PortTransport(relay, { transfer: false }))
		this.conn = { relay, conn }
		this.link.attach(createDrpcTransport(conn), knock(DEV, () => {
			const relay = new Relay(this.channel, leader, this.id, ++this.conns)
			this.dev = relay
			this.post({ pdsandbox: 'door', leader, tab: this.id, conn: relay.conn, door: DEV })
			return relay
		}))
		this.set({ role: 'follower', connected: true, generation, error: undefined })

		// Once per tab, and by the tab that arrived: it is the one that may
		// have been loaded from a build the leader has not seen.
		if (!this.probed && validator !== undefined) {
			this.probed = true
			void this.deps.probe(validator).then(
				(changed) => { if (changed && this.leader === leader) this.post({ pdsandbox: 'stale', leader }) },
				() => {},
			)
		}
	}

	/** lost is the leader this tab was connected to, gone -- failed, if `error`. */
	private lost(cause: unknown, error?: Error): void {
		this.drop()
		this.leader = undefined
		this.link.detach(cause)
		this.set({ connected: false, ...(error === undefined ? {} : { error }) })
	}

	/** drop forgets this tab's connections, saying nothing to a leader that is gone. */
	private drop(): void {
		if (this.dev !== undefined) this.dev.silent = true
		this.dev = undefined

		const c = this.conn
		if (c === undefined) return
		this.conn = undefined
		c.relay.silent = true
		c.conn.close()
	}

	/** toTab is a frame from the leader, for this tab. */
	private toTab(leader: string, tab: string, conn: number, data: Uint8Array): void {
		const dev = this.dev
		if (tab === this.id && dev?.conn === conn && dev.leader === leader) {
			// The goodbye too: it is that door's to have refused, and says
			// nothing of the connection the app is on.
			dev.deliver(data)
			return
		}

		const c = this.conn
		if (tab !== this.id || c === undefined || c.relay.conn !== conn || c.relay.leader !== leader) return
		c.relay.deliver(data)
		if (data.byteLength !== 0) return

		// The leader ended this connection: the server dropped it, or the leader
		// never knew it -- a tab that took over while this one was not
		// listening. Either way there is a leader, so ask it to say so.
		this.conn = undefined
		this.lost('the sandbox server closed the connection')
		this.told.say({ step: 'waiting' })
		this.post({ pdsandbox: 'who', tab: this.id })
	}

	// ---------------------------------------------------------------------
	// leading
	// ---------------------------------------------------------------------

	/** queue asks for the lock, and keeps asking for as long as this tab lives. */
	private queue(): void {
		if (this.closed || this.queued !== undefined || this.term !== undefined) return
		const ctl = new AbortController()
		this.queued = ctl
		this.locks.request(leaderLock(this.name), { signal: ctl.signal }, () => this.take()).catch(() => {})
	}

	/** take is this tab holding the lock: it resolves when the tab lets it go. */
	private take(): Promise<void> {
		this.queued = undefined
		if (this.closed) return Promise.resolve()

		let release!: () => void
		const held = new Promise<void>((r) => { release = r })
		const term: Term = { id: fresh(), release, module: undefined, host: undefined, generation: undefined, checking: false, resetting: false, stop: new AbortController(), conns: new Map(), tabs: new Map() }

		// Before anything is loaded: see `starting` on [Message].
		this.post({ pdsandbox: 'starting', leader: term.id })
		this.latest = term.id
		this.lost('this tab took over the sandbox server')
		this.term = term
		this.set({ role: 'leader', connected: false })

		// Every term loads the module afresh, which is why a tab that takes
		// over in the middle of a session is told the bytes again.
		this.told.say({ step: 'loading' })
		void this.boot(term)
		return held
	}

	private async boot(term: Term): Promise<void> {
		let mod: Module
		try {
			mod = await this.deps.load({ compiling: () => { if (this.term === term) this.told.say({ step: 'compiling' }) }, signal: term.stop.signal })
		} catch (e) {
			this.stepDown(term, { error: asError(e) })
			return
		}
		if (this.term !== term) return
		term.module = mod

		const { generation, reopening } = this.generation(mod)
		await this.run(term, generation, reopening)
	}

	/**
	 * generation is the data a leader of module `mod` starts on: what is kept
	 * for the name, unless it is of another build or no server ever came up
	 * on it, and then a new one, kept before anything is made in it.
	 */
	private generation(mod: Module): { generation: string; reopening: boolean } {
		const kept = this.readKept()
		if (kept !== undefined && kept.up && !differs(kept.validator, mod.validator)) return { generation: kept.generation, reopening: true }

		return { generation: this.begin(mod), reopening: false }
	}

	/** begin is a new generation of data, kept as made by `mod` and not yet up. */
	private begin(mod: Module): string {
		const generation = fresh()
		this.writeKept({ generation, ...(mod.validator === undefined ? {} : { validator: mod.validator }), up: false })
		return generation
	}

	/**
	 * run starts the server on `generation`, once every other generation's
	 * directory is gone, and says so once it is up.
	 */
	private async run(term: Term, generation: string, reopening = false): Promise<void> {
		const mod = term.module
		if (mod === undefined) return

		// Before the server opens anything, so a directory it is about to use
		// is never the one being removed -- and best effort, because one a
		// worker of the last leader still holds a file in refuses: the files'
		// store holds its lock file for as long as its server runs, and a
		// reset sweeps the moment it has terminated that server. The sweep
		// waits a moment for it; what is still held is tried again by the next
		// leader.
		await this.keep.sweep(this.name, generation).catch(() => {})
		if (this.term !== term) return

		let host: Host
		let direct: Transport
		this.told.say({ step: 'starting', reopening })
		try {
			// This tab's `env`, which is the server's for every tab while
			// this one leads: see [Opts.env].
			host = await mod.start(envOf(this.env, this.name, generation), term.stop.signal)
		} catch (e) {
			this.stepDown(term, { error: asError(e) })
			return
		}

		if (this.term !== term) {
			host.close()
			return
		}

		try {
			direct = host.dial()
		} catch (e) {
			host.close()
			this.stepDown(term, { error: asError(e) })
			return
		}

		// Up, which is what makes the data this generation's for good: from
		// here a leader that loads the same module keeps it.
		const kept = this.readKept()
		if (kept?.generation === generation && !kept.up) this.writeKept({ ...kept, up: true })

		term.host = host
		term.generation = generation
		this.failures = 0
		this.link.attach(direct, devOf(host))
		this.set({ role: 'leader', connected: true, generation, error: undefined })
		this.announce(term)

		void host.exited.then((cause) => {
			// A server this term stopped itself, for a reset, is not one that
			// went on its own.
			if (term.host !== host) return
			this.stepDown(term, { error: asError(cause ?? 'the sandbox server exited') })
		})
	}

	/**
	 * restart is a reset, in the leader: it says it is going -- every tab's
	 * calls end and they wait for an `up` -- stops the server, and starts one
	 * on a new generation. The lock is kept throughout, so no other tab takes
	 * over in between.
	 */
	private async restart(term: Term): Promise<void> {
		const mod = term.module
		if (term.resetting || mod === undefined || term.host === undefined) return
		term.resetting = true

		this.post({ pdsandbox: 'going', leader: term.id })
		for (const port of term.conns.values()) farewell(port)
		term.conns.clear()
		const host = term.host
		term.host = undefined
		term.generation = undefined
		host.close()
		this.link.detach('the sandbox is being reset')
		this.set({ connected: false })

		try {
			await this.run(term, this.begin(mod))
		} finally {
			term.resetting = false
		}
	}

	/**
	 * reset is [Sandbox.reset]: this tab's server started again, if it is the
	 * leader, and otherwise the leader asked to. It resolves once this tab is
	 * connected to a server of another generation than the one it was on.
	 */
	reset(): Promise<void> {
		if (this.closed) return Promise.reject(new Error('payday sandbox: reset of a sandbox that was closed'))
		if (this.resetting !== undefined) return this.resetting.done

		const from = this.state.generation
		if (from === undefined) return Promise.reject(new Error('payday sandbox: reset before any server was reached'))

		let resolve!: () => void
		let reject!: (e: unknown) => void
		const done = new Promise<void>((res, rej) => { resolve = res; reject = rej })
		this.resetting = { from, done, resolve, reject }
		this.ask(from)
		return done
	}

	/** ask is the reset of `from` sent where it can happen now, if anywhere. */
	private ask(from: string): void {
		const term = this.term
		if (term !== undefined) {
			if (term.generation === from) void this.restart(term)
			return
		}
		if (this.leader !== undefined && this.conn !== undefined && this.state.generation === from) {
			this.post({ pdsandbox: 'reset', leader: this.leader, generation: from })
		}
	}

	/**
	 * resetDone is told every time this tab is connected. Another generation
	 * is the reset done; the same one is a reset that has not happened -- it
	 * reached a leader that went before it acted, or this tab took over
	 * itself -- so it is asked for again, of whoever is up now.
	 */
	private resetDone(): void {
		const r = this.resetting
		if (r === undefined) return
		if (this.state.generation !== r.from) {
			this.resetting = undefined
			r.resolve()
			return
		}
		this.ask(r.from)
	}

	private readKept(): Kept | undefined {
		try {
			return this.keep.read(this.name)
		} catch {
			// Unreadable is the same as nothing kept: a new generation, which
			// costs the data and never serves a database of another build.
			return undefined
		}
	}

	private writeKept(v: Kept): void {
		// Not kept is a generation no later leader recognises, which is a new
		// one next time: the same answer as unreadable, above.
		try { this.keep.write(this.name, v) } catch { /* quota, or storage refused */ }
	}

	private announce(term: Term): void {
		if (term.generation === undefined) return
		const validator = term.host?.validator
		this.post({ pdsandbox: 'up', leader: term.id, generation: term.generation, ...(validator === undefined ? {} : { validator }) })
	}

	/**
	 * stepDown ends this tab's term: it says so, stops the server and lets the
	 * lock go. A failure waits before asking for the lock again, so that a
	 * server that will not start is not started in a tight loop by a tab
	 * that keeps winning the lock it just let go.
	 */
	private stepDown(term: Term, how: { error?: Error; again?: boolean }): void {
		if (this.term !== term) return
		this.term = undefined
		term.stop.abort(how.error ?? new Error('payday sandbox: the term ended'))

		this.post({ pdsandbox: 'going', leader: term.id, ...(how.error === undefined ? {} : { error: how.error.message }) })
		for (const ctl of term.tabs.values()) ctl.abort()
		for (const port of term.conns.values()) farewell(port)
		term.conns.clear()
		term.host?.close()

		this.link.detach(how.error ?? 'the tab running the sandbox server stopped it')
		this.set({ role: 'follower', connected: false, ...(how.error === undefined ? {} : { error: how.error }) })
		term.release()
		if (how.error !== undefined) this.resetFailed(how.error)

		const waiting = this.settle
		if (how.error !== undefined && waiting !== undefined) {
			// The start this page is waiting on is the one that failed: it
			// rejects with the reason, as `tab` does, and leaves nothing.
			this.settle = undefined
			waiting.reject(how.error)
			return
		}

		if (this.closed) return
		if (how.error === undefined) {
			this.told.say({ step: 'waiting' })
			if (how.again !== false) this.queue()
			return
		}

		this.failures++
		const wait = backoff(this.failures)
		this.told.say({ step: 'retrying', error: how.error, at: Date.now() + wait })
		this.retry = setTimeout(() => {
			this.retry = undefined
			this.queue()
		}, wait)
	}

	/**
	 * resetFailed is a server failing while this tab waits on a reset it
	 * asked for: the reset rejects with why, whichever server it was.
	 *
	 * Whichever, and not only the one the reset itself started, because each
	 * is the start the reset is waiting for. The server of the new generation
	 * not starting is the plain case; after it, the next tab to take the lock
	 * starts on a new generation of its own -- the one that failed was never
	 * up -- and that start failing is the same reset failing again, one try
	 * later. Telling them apart would take a name on the channel for "the
	 * start a reset asked for", which a tab of an earlier build would not
	 * send, and a reset that waited on the ones it could not tell apart would
	 * be the reset that never answers. And a leader whose server stops before
	 * it acted on the reset -- it exited on its own -- is a reset that did not
	 * happen, for a reason worth saying: asking again asks whoever is up next.
	 *
	 * A leader that goes without a failure -- closed, or handing over to a
	 * rebuilt module -- rejects nothing: the reset is asked again of the next
	 * leader, see [resetDone]. Nor does a failure this tab hears of only as
	 * old news; see `going` in [receive].
	 *
	 * The tab that held the lock goes on as any leader whose server failed
	 * does: a wait, and the lock asked for again.
	 */
	private resetFailed(error: Error): void {
		const r = this.resetting
		if (r === undefined) return
		this.resetting = undefined
		r.reject(error)
	}

	/** accept is a tab asking for a connection to the server this tab runs. */
	private accept(term: Term, tab: string, conn: number, door?: string): void {
		const host = term.host
		const key = `${tab}/${conn}`
		if (host === undefined || term.conns.has(key)) return

		const ch = new MessageChannel()
		term.conns.set(key, ch.port1)
		ch.port1.onmessage = (ev) => {
			const data = bytes(ev.data)
			if (data === undefined) return
			this.post({ pdsandbox: 'frame', to: 'tab', leader: term.id, tab, conn, data })
			if (data.byteLength === 0) this.forget(term, key)
		}
		ch.port1.start()
		host.serve(ch.port2, door)
		this.watchTab(term, tab)
	}

	/**
	 * watchTab asks for a connected tab's lock, which is granted only once that
	 * tab is gone -- closed, crashed or discarded, none of which says goodbye
	 * -- and then ends its connections, so that its streams do not live on in
	 * the server.
	 */
	private watchTab(term: Term, tab: string): void {
		if (term.tabs.has(tab)) return
		const ctl = new AbortController()
		term.tabs.set(tab, ctl)
		this.locks.request(tabLock(this.name, tab), { signal: ctl.signal }, () => {
			term.tabs.delete(tab)
			if (this.term !== term) return
			for (const [key, port] of term.conns) {
				if (!key.startsWith(`${tab}/`)) continue
				term.conns.delete(key)
				farewell(port)
			}
		}).catch(() => {})
	}

	private forget(term: Term, key: string): void {
		const port = term.conns.get(key)
		if (port === undefined) return
		term.conns.delete(key)
		try { port.close() } catch { /* already closed */ }
	}

	/** toServer is a frame from a tab, for the server this tab runs. */
	private toServer(leader: string, tab: string, conn: number, data: Uint8Array): void {
		// Only the holder of the lock answers: it is the one tab that knows the
		// leader the frame was meant for is either itself or gone.
		const term = this.term
		if (term === undefined) return

		const key = `${tab}/${conn}`
		const port = leader === term.id ? term.conns.get(key) : undefined
		if (port === undefined) {
			// A connection this server does not have, which is a tab still
			// talking to a leader that has since changed. Ending it now is
			// what makes that tab fail fast instead of wait on nobody. Never
			// in answer to a goodbye, or two tabs could trade them forever.
			if (data.byteLength !== 0) this.post({ pdsandbox: 'frame', to: 'tab', leader, tab, conn, data: GOODBYE })
			return
		}

		port.postMessage(data)
		if (data.byteLength === 0) this.forget(term, key)
	}

	/** check is a tab saying the module changed: this tab asks for itself. */
	private check(term: Term): void {
		const v = term.host?.validator
		if (v === undefined || term.checking) return
		term.checking = true
		void this.deps.probe(v).then(
			(changed) => {
				term.checking = false
				// Asked for again at once: this is not a failure, and whoever
				// holds the lock next loads the module afresh.
				if (changed) this.stepDown(term, {})
			},
			() => { term.checking = false },
		)
	}

	close(): void {
		if (this.closed) return
		this.told.hush()
		const term = this.term
		if (term !== undefined) this.stepDown(term, { again: false })
		this.closed = true

		this.queued?.abort()
		this.queued = undefined
		if (this.retry !== undefined) clearTimeout(this.retry)

		// A follower says goodbye, so the server ends its calls now rather than
		// when the leader notices this tab's lock is free.
		const c = this.conn
		this.conn = undefined
		c?.conn.close()
		this.dev?.postMessage(GOODBYE)
		this.dev = undefined

		this.releaseTab?.()
		this.channel.close()
		this.link.close()
		this.set({ connected: false })

		const r = this.resetting
		this.resetting = undefined
		r?.reject(new Error('payday sandbox: closed before the reset it asked for was done'))
	}
}

function farewell(port: MessagePortLike): void {
	try { port.postMessage(GOODBYE) } catch { /* the far end is gone */ }
	try { port.close() } catch { /* already closed */ }
}

function bytes(v: unknown): Uint8Array | undefined {
	if (v instanceof Uint8Array) return v
	if (v instanceof ArrayBuffer) return new Uint8Array(v)
	if (ArrayBuffer.isView(v)) return new Uint8Array(v.buffer, v.byteOffset, v.byteLength)
	return undefined
}

function asError(v: unknown): Error {
	return v instanceof Error ? v : new Error(String(v))
}

/**
 * differs is whether two validators name two builds: by `ETag` where the
 * module has one, by `Last-Modified` where it has only that -- as [Deps.probe]
 * asks the origin. A module served with neither is never judged another
 * build, and nor is data kept with none: a tab starts the data again on
 * evidence. [Sandbox.reset] is then the only way to, and it is always there.
 */
export function differs(kept: Validator | undefined, now: Validator | undefined): boolean {
	if (kept === undefined || now === undefined) return false
	if (now.etag !== undefined) return kept.etag !== now.etag
	if (now.lastModified !== undefined) return kept.lastModified !== now.lastModified

	return false
}
