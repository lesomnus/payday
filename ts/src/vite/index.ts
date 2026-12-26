/**
 * What it takes to serve and build a page with payday's sandbox in it, as a
 * Vite plugin:
 *
 *     import react from '@vitejs/plugin-react'
 *     import { payday } from '@lesomnus/payday/vite'
 *     import { defineConfig } from 'vite'
 *
 *     export default defineConfig({ plugins: [react(), payday()] })
 *
 * Four settings, none of them payday's to fix elsewhere, and each fails in a
 * way that does not name its cause: see [payday]. `pd doctor` takes the plugin
 * for the two of them it looks for in a `vite.config.ts`.
 *
 * It runs in Node, where a `vite.config.ts` does, and never in the page.
 *
 * @module
 */

import { readdir, readFile, writeFile } from 'node:fs/promises'
import { join, resolve } from 'node:path'
import { env } from 'node:process'
import { promisify } from 'node:util'
import { brotliCompress, constants } from 'node:zlib'

import type { Plugin } from 'vite'

const compress = promisify(brotliCompress)

/**
 * SQLite in a Worker cancels work with a `SharedArrayBuffer`, which does not
 * exist without cross-origin isolation. The symptom is "it works on the other
 * dev server".
 */
const ISOLATED = {
	'Cross-Origin-Opener-Policy': 'same-origin',
	'Cross-Origin-Embedder-Policy': 'require-corp',
}

/** Options is what [payday] can be told. */
export interface Options {
	/**
	 * The `.br` a build writes beside each `.wasm`: false for none, or the
	 * brotli quality, 0 to 11. 9 unless said.
	 *
	 * Measured on payday's own sandbox -- the whole app as `GOOS=js GOARCH=wasm
	 * go build ./wasm` leaves it, 67.8 MB:
	 *
	 *	q5   11.1 MB    1.2s
	 *	q9   10.7 MB    4.7s
	 *	q11   9.2 MB  131.5s
	 *
	 * The last one buys 1.5 MB for two minutes. That is a fine trade for an
	 * artifact built once and downloaded many times, and a bad one for anything
	 * built in a loop.
	 */
	readonly brotli?: false | { readonly quality: number }
}

/**
 * payday is the plugin. It sets:
 *
 *   - **The cross-origin isolation headers**, `Cross-Origin-Opener-Policy:
 *     same-origin` and `Cross-Origin-Embedder-Policy: require-corp`, on the dev
 *     server and on `vite preview`. SQLite in a Worker cancels work with a
 *     `SharedArrayBuffer`, which does not exist without them. A host that
 *     serves the build has to send them itself.
 *   - **`@lesomnus/grpc-dgram` out of dependency pre-bundling.** The worker it
 *     starts is `new URL("./wasm/worker.mjs", import.meta.url)`, and
 *     pre-bundling rewrites the module into `.vite/deps/`, where that resolves
 *     to nothing. The failure is "the worker itself failed", which does not
 *     mention bundling.
 *   - **The dev server's port as `PORT`**, where it is set, and strictly. A
 *     tool that starts the page itself says in `PORT` which port it will show.
 *     Vite reads no variable for it, and given a port in use it moves to the
 *     next free one, and either is a frame on a port nothing answers on. So a
 *     start where the port is taken fails, and a value that is not a port is
 *     refused naming the variable. Not set, the port is Vite's.
 *   - **A `.br` beside every `.wasm` a build leaves.** The sandbox's module is
 *     tens of megabytes and compresses about sixfold. Something has to serve
 *     it: a host that does content negotiation, nginx with `brotli_static` or
 *     most CDNs, picks it up, and `vite preview` does not.
 *
 * What the app's own configuration says wins: a header it sets to another
 * value, and a `server.port`, which is also where `--port` arrives -- so an app
 * that writes a port of its own in the file does not hear `PORT`. The rest of
 * the configuration is the app's, `base`, `build` and the dev proxy among it.
 */
export function payday(opts: Options = {}): Plugin {
	/** Where the build leaves its files, once it has written them. */
	let out: string | undefined
	let written = false

	return {
		name: 'payday',

		config(c, { command, isPreview }) {
			return {
				optimizeDeps: { exclude: ['@lesomnus/grpc-dgram'] },
				server: {
					headers: { ...ISOLATED, ...c.server?.headers },
					...(command === 'serve' && isPreview !== true ? port(c.server?.port) : undefined),
				},
				// Vite gives a preview the dev server's headers where it has none
				// of its own, and saying some here must not take that away.
				preview: { headers: { ...ISOLATED, ...(c.preview?.headers ?? c.server?.headers) } },
			}
		},

		configResolved(c) {
			// A dev server that stops closes its bundle too, and has built none.
			out = c.command === 'build' ? resolve(c.root, c.build.outDir) : undefined
		},

		writeBundle() {
			written = true
		},

		// `closeBundle` rather than `writeBundle`, because what is being
		// compressed is in `public/`, and this is the hook that is after
		// everything a build writes. It is called for a build that failed as
		// well, whose own error is the one to be read.
		async closeBundle() {
			if (out === undefined || !written || opts.brotli === false) return
			written = false

			const quality = opts.brotli?.quality ?? 9
			for (const f of await readdir(out, { recursive: true })) {
				if (!f.endsWith('.wasm')) continue

				const at = join(out, f)
				const b = await readFile(at)
				const v = await compress(b, {
					params: { [constants.BROTLI_PARAM_QUALITY]: quality, [constants.BROTLI_PARAM_SIZE_HINT]: b.length },
				})
				await writeFile(at + '.br', v)

				const mb = (n: number) => (n / 1048576).toFixed(1)
				this.info(`${at}.br  ${mb(b.length)} MB -> ${mb(v.length)} MB`)
			}
		},
	}
}

/** port is what `PORT` says of the dev server, or nothing; `said` is a port it was given already. */
function port(said: number | undefined): { port?: number; strictPort: true } | undefined {
	const v = env['PORT']
	if (v === undefined) return undefined

	const n = Number(v)
	if (!/^[0-9]+$/.test(v) || n < 1 || n > 65535) {
		throw new Error(`PORT is ${JSON.stringify(v)}, which is not a port: the dev server listens on the port PORT names, from 1 to 65535`)
	}

	return said === undefined ? { port: n, strictPort: true } : { strictPort: true }
}
