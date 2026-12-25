/**
 * The whole app, in the page.
 *
 * Almost all of this is `@lesomnus/payday/sandbox` now, and what is left is the
 * one thing payday cannot know: which services this app has. Which server it is
 * is `sandbox-server.ts` beside it.
 *
 * The Go half is the same server the process runs: the same generated services,
 * the same stack, the same wall from the same schema. Two things differ and
 * both are one line in `wasm/main.go` -- the database is SQLite in a Worker
 * rather than a file, and calls arrive over a message port rather than HTTP/2.
 *
 * @module
 */

import { start as open, type Opts, type Sandbox as Instance } from '@lesomnus/payday/sandbox'

import { app, type App } from './client.js'
import { server } from './sandbox-server.js'

/** Sandbox is this app, and the instance it is running inside. */
export interface Sandbox extends Instance {
	readonly app: App

	/**
	 * The transport underneath, for a page that wants to wrap it -- to say who
	 * is calling, say.
	 *
	 * Handed on rather than left to be rebuilt from [Sandbox.sock], and that is
	 * not a convenience. A page that called `createDrpcTransport` itself would
	 * be using **its** copy of `@lesomnus/grpc-dgram` on a socket opened by the
	 * one `@lesomnus/payday` resolved, and in this repository those are two
	 * copies: payday's TypeScript is linked by path and a linked package brings
	 * its own `node_modules`. What that costs is not a type error -- it is a
	 * refusal arriving with no status, so `NotFound` reads as `Unknown`.
	 *
	 * A published payday has one copy, because `@lesomnus/grpc-dgram` is a peer
	 * dependency. This is the seam that makes the linked case behave like the
	 * published one, and it is worth having anyway: dialing again is a second
	 * connection nobody asked for.
	 */
	readonly transport: Instance['transport']

	/**
	 * The wasm instance, for a page that wants to take it down -- in a tab
	 * that runs the server, which in `shared` is the leader alone.
	 */
	readonly sock: Instance['sock']

	/** close stops this tab's part; see `Sandbox.close` in the package. */
	close(): void
}

/**
 * start compiles the app into the page and answers with a client for it.
 *
 * `opts` is what the page wants of it, and nothing of which server it is.
 * `onProgress` is how far the module has got, for a page that would rather show
 * that than nothing: this one is 72MB, and even read back from the last visit
 * that is long enough that silence reads as a hang. `Load.from` says which of
 * the two is happening, which is worth putting on the screen -- see
 * `Opts.cache`, and why the browser's own cache is not what keeps it.
 */
export async function start(opts: Omit<Opts, 'server' | 'url' | 'worker' | 'wasmExec'> = {}): Promise<Sandbox> {
	const box = await open({ ...opts, server })

	// `box.transport` is a Connect `Transport` like any other, which is the
	// whole reason a sandbox is worth having: `app()` is the same call the real
	// server gets, and nothing above it knows which one it got. Code that only
	// ever ran against a fake is code that has never run.
	return Object.assign(box, { app: app(box.transport) })
}
