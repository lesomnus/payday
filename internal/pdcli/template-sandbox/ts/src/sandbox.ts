/**
 * The whole app, in the page.
 *
 * Almost all of this is `@lesomnus/payday/sandbox`. What is left is the two
 * things payday cannot know: which services this app has, and where this app's
 * worker file is -- and what the page does when the data is not the data any
 * more, [follow]. `sandbox-page.tsx` beside it is the page's half, the screen
 * and the corner `main.tsx` reaches the app through.
 *
 * A reload is a fresh server: new instance, new database, nothing left over.
 * Somebody working on the front end starts no backend, migrates nothing, and
 * does not have to remember what state they left it in.
 *
 * Unless the tabs share one, which is [SHARED] -- for trying the app as two
 * people at once, one in each tab, on data that is still there tomorrow.
 *
 *     const sb = await start()
 *     const t = await sb.app.tenant.get({ ref: { key: { case: 'alias', value: 'acme' } } })
 *
 * And the files, with the client a page makes against a server, given
 * `sb.assets` where it would be given the server's address: it uploads and
 * downloads through the server in the page, admitted by the same chain.
 *
 *     const files = new AssetClient({ ...sb.assets, headers: { authorization: 'Plain @acme/admin' } })
 *
 * @module
 */

import { start as open, type Load, type Opts, type Sandbox as Instance } from '@lesomnus/payday/sandbox'

import { app, type App } from './client.js'
import worker from './sandbox-worker.ts?worker&url'

/**
 * Whether the tabs of this origin share one server, from the dev
 * configuration: `VITE_PAYDAY_SANDBOX=shared` in `.env.development.local`, or
 * on the command line of `npm run dev`. Anything else is a server per tab.
 *
 * The same variable, set at all, is what makes `main.tsx` reach the app
 * through the sandbox rather than a server -- so `tab` is the sandbox with a
 * server per tab, and `start()` here, called by a page of its own without it,
 * is a server per tab too. `.env.development.local` rather than `.env.local`
 * because `vite build` reads the second as well, and a build for a real
 * server would be a sandbox.
 *
 * Shared, one tab runs the server and the others reach it through that tab, so
 * a row written in one is read in another and each tab can call as somebody
 * else, and the database is kept in the browser: closing every tab and coming
 * back finds what was written. Closing or reloading the tab that runs it is a
 * disconnection for the rest -- calls in flight end `Unavailable` and nothing
 * is sent again -- and the tab that takes over serves the same data.
 * `sb.reset()`, from any tab, starts the data again; so does a rebuilt module.
 * See `Opts.mode` in `@lesomnus/payday/sandbox`, which also says why sharing
 * needs the page on `localhost` or `https://`.
 *
 * The line is all it takes to move between the two. The module is the same
 * build either way: the page tells the server where to keep its database, or
 * nothing, as it starts it.
 */
const SHARED = import.meta.env['VITE_PAYDAY_SANDBOX'] === 'shared'

/**
 * opts is how this app's sandbox starts, for whatever starts it: [start]
 * below, and `SandboxScreen` in `sandbox-page.tsx`.
 *
 * The worker is this file's to know and not the package's, because
 * `sandbox-worker.ts` sits beside it: a default inside `@lesomnus/payday`
 * would resolve against `node_modules`. It is imported with `?worker&url`,
 * which Vite answers with the URL of the worker **built** -- its imports
 * bundled -- in `vite build` as on the dev server. `new URL('./sandbox-worker.ts',
 * import.meta.url)`, which this was, is an asset to `vite build`: the file's
 * own TypeScript, inlined as a `data:video/mp2t` URL, and a worker that fails
 * at once.
 */
export const opts: Opts = {
	url: '/app.wasm',
	worker,
	mode: SHARED ? 'shared' : 'tab',
}

/**
 * follow takes the page to its root when the data is not the data it started
 * on, and answers with what stops it.
 *
 * A new generation is data that is not the data this page drew, wrote or
 * kept anything about: a reset, from this tab or another, or a module rebuilt
 * since. What the page holds -- its store, the writes it has not sent -- is
 * about rows that are gone, and the simplest thing that is correct is to
 * start the page again. A change of the tab that runs the server keeps the
 * generation, and is a disconnection and nothing more.
 *
 * Again **at the root** (`import.meta.env.BASE_URL`), and not `reload()`:
 * the URL can name a row -- a detail page at `/things/<id>` -- and the new
 * generation has none of the old one's rows, so a reload to it is a page
 * about something that is not there. A page that arrives at such a URL
 * cold, on a generation the URL was not made in, meets what it meets against
 * a real server for a row somebody deleted: a `NotFound`.
 *
 * The mirror of the store survives a reload, and `main.tsx` opens it with the
 * generation in its identity, so the next one is a new mirror and the old
 * one goes (`deleteOtherDisks`).
 */
export function follow(box: Instance): () => void {
	const seen = box.state.generation

	return box.watch((s) => {
		if (s.generation !== undefined && s.generation !== seen) location.replace(import.meta.env.BASE_URL)
	})
}

/** Sandbox is this app, and the instance it is running inside. */
export interface Sandbox extends Instance {
	readonly app: App

	/**
	 * The transport underneath, for a page that wants to wrap it -- to say who
	 * is calling, say.
	 *
	 * Wrap this rather than calling `createDrpcTransport` on [Sandbox.sock]
	 * again. A second transport is a second connection nobody asked for, and if
	 * `@lesomnus/grpc-dgram` ever resolves to two copies the socket and the
	 * transport come from different ones -- which is not a type error, it is a
	 * refusal arriving with no status.
	 */
	readonly transport: Instance['transport']

	/**
	 * The wasm instance, for a page that wants to take it down -- in a tab
	 * that runs the server, which when the tabs share one is one tab alone.
	 */
	readonly sock: Instance['sock']

	/** close stops this tab's part. A reload does the same thing more thoroughly. */
	close(): void
}

/**
 * start compiles the app into the page and answers with a client for it, for
 * a page that draws its own wait or none -- a script, a test. The page
 * `main.tsx` reaches through `sandbox-page.tsx` draws payday's.
 *
 * `onProgress` is how far the module has got. A payday app compiled to wasm is
 * tens of megabytes, and that is long enough that a page saying only "starting"
 * is indistinguishable from a page that has hung -- so a page with somewhere to
 * draw should pass this. `Load.from` says whether the bytes are the server's or
 * the last visit's, which is worth showing: reading a module off a disk fills a
 * bar exactly like downloading it does.
 *
 * See `Opts` in `@lesomnus/payday/sandbox` for `Load.total` being 0, and for
 * why the module is kept in the Cache API rather than the browser's own.
 */
export async function start(url = opts.url, onProgress?: (v: Load) => void): Promise<Sandbox> {
	const box = await open({
		...opts,
		...(url === undefined ? {} : { url }),

		// Passed on rather than defaulted, because a sandbox with nowhere to
		// draw has no use for the count.
		...(onProgress === undefined ? {} : { onProgress }),
	})

	follow(box)

	// `box.transport` is a Connect `Transport` like any other, which is the
	// whole reason a sandbox is worth having: `app()` is the same call the real
	// server gets, and nothing above it knows which one it got. Code that only
	// ever ran against a fake is code that has never run.
	return Object.assign(box, { app: app(box.transport) })
}
