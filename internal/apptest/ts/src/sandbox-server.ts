/**
 * This app's sandbox server, as a page starts one: `start({ server })`.
 *
 * It is the only module here that knows which worker boots the server and
 * where its module is, and so the only one another implementation's sandbox
 * would come with in its place. `CONFORMANCE.md` says how the browser suite
 * puts another server's two files behind it.
 *
 * The worker is imported with `?worker&url`, which Vite answers with the URL
 * of the worker built. The module's URL is one every build has, with no hash in
 * it: `Server.url` in the package says why.
 *
 * @module
 */

import type { Server } from '@lesomnus/payday/sandbox'

import worker from './sandbox-worker.ts?worker&url'

export const server: Server = {
	name: 'apptest',
	worker,
	url: '/app.wasm',
}
