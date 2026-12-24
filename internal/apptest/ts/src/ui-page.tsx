/**
 * The sandbox's loading screen and overlay, mounted as an app mounts them,
 * over the real sandbox: what `sandbox.browser.test.ts` looks at through
 * `ui.html`.
 *
 * The query string is the case:
 *
 *   - `url` -- where the module is, so a test can serve it with no length a
 *     page can count to (`/encoded/app.wasm`, `/chunked/app.wasm`);
 *   - `mode` and `name` -- `shared`, for two tabs on one server;
 *   - `fail` -- the first start points at a `wasm_exec.js` that is not there,
 *     and the next one, the Retry, does not. `fail=ready` is the same with a
 *     ready timeout no server meets, for one that has no `wasm_exec.js`;
 *   - `real` -- no sandbox at all, as a page built for a real server: the
 *     sandbox's UI is behind a dynamic `import()` this page never makes;
 *   - `holder` -- a detail page: the holder of that id, read by the id in the
 *     URL, as a page a reload comes back to.
 *
 * A new generation takes a detail page to this page without its `holder`,
 * which is this page's root: the id is of a row the new generation does
 * not have, so the URL is a page about nothing. It is what the template's
 * `sandbox.ts` does with `location.replace(import.meta.env.BASE_URL)`. A page
 * with no detail open is drawn again in place, from the new generation --
 * which the reset test reads -- and nothing in it is about a row that is
 * gone, since the list is read again.
 *
 * Every status the screen said is kept in `window.__seen`, in order, because
 * a cached start is over in a moment and the test cannot catch a screen that
 * is already gone.
 */

import { StrictMode, useEffect, useState, type ReactNode } from 'react'
import { createRoot } from 'react-dom/client'

import { Code, ConnectError } from '@connectrpc/connect'
import { from, parse } from '@lesomnus/payday/pdid'
import type { Mode, Opts, Sandbox } from '@lesomnus/payday/sandbox'

import { app as client, type App } from './client.js'
import { server } from './sandbox-server.js'

const q = new URLSearchParams(location.search)
const w = window as unknown as { __seen: string[]; __read: boolean; __app?: App; __box?: Sandbox; __generations: string[]; __idOf: (b: Uint8Array) => string }
w.__seen = []
w.__read = false
w.__generations = []
// An id's written form, which is what a URL holds of it.
w.__idOf = (b) => from(b).toString()

// What each status the screen draws said, as it said it -- and whether it ever
// counted bytes with no total, which is the line under the status.
const observer = new MutationObserver(() => {
	const root = document.querySelector('[data-payday="loading"]')?.shadowRoot
	if (!root) return
	observer.observe(root, { subtree: true, childList: true, characterData: true })
	const v = root.querySelector('[role="status"]')?.textContent ?? ''
	if (v !== '' && w.__seen.at(-1) !== v) w.__seen.push(v)
	if (/\d+\.\d MB\s+\/\s+— MB\s+—%/.test(root.textContent ?? '')) w.__read = true
})
observer.observe(document.body, { subtree: true, childList: true })

/** caller wraps a transport to say who is calling, as `shared.html` does. */
function caller(box: Sandbox): App {
	const raw = box.transport
	const who = (h: HeadersInit | undefined) => new Headers({ ...Object.fromEntries(new Headers(h)), authorization: 'Plain @acme/admin' })
	return client({
		unary: (m, s, t, h, i, x) => raw.unary(m, s, t, who(h), i, x),
		stream: (m, s, t, h, i, x) => raw.stream(m, s, t, who(h), i, x),
	})
}

/** Robots is the app: the aliases of the robots, read again on each generation. */
function Robots(props: { box: Sandbox; generation: string | undefined; connected: boolean }): ReactNode {
	const [aliases, setAliases] = useState<string[] | undefined>(undefined)
	useEffect(() => {
		if (!props.connected) return
		let live = true
		void caller(props.box).robot.list({ filters: [] }).then(
			(r) => { if (live) setAliases(r.items.map((v) => v.alias).sort()) },
			() => {},
		)
		return () => { live = false }
	}, [props.box, props.generation, props.connected])

	return <p id="robots">{aliases === undefined ? '…' : aliases.join(',')}</p>
}

/**
 * Holder is a detail page: one row by its id, as the URL names it. A row that
 * is not there -- an id from a generation before -- is `not found`, which is
 * what a page meets that arrives cold at such a URL.
 */
function Holder(props: { box: Sandbox; id: string; connected: boolean }): ReactNode {
	const [said, setSaid] = useState<string | undefined>(undefined)
	useEffect(() => {
		if (!props.connected) return
		let live = true
		void caller(props.box).holder.get({ ref: { key: { case: 'id', value: parse(props.id).bytes } } }).then(
			(r) => { if (live) setSaid(`${r.alias}`) },
			(e: unknown) => { if (live) setSaid(e instanceof ConnectError && e.code === Code.NotFound ? 'not found' : String(e)) },
		)
		return () => { live = false }
	}, [props.box, props.id, props.connected])

	return <p id="holder">{said ?? '…'}</p>
}

/** home is this page without a detail open: the same case, and no `holder`. */
function home(): string {
	const u = new URL(location.href)
	u.searchParams.delete('holder')
	return u.toString()
}

async function main(): Promise<void> {
	const root = createRoot(document.getElementById('root')!)

	if (q.has('real')) {
		// A page against a real server: the transport would be
		// `createConnectTransport`, and the sandbox's UI is not imported.
		root.render(<div id="app"><p>real server</p></div>)
		return
	}

	const { SandboxOverlay, SandboxScreen, useSandboxState } = await import('@lesomnus/payday/react/sandbox')
	const { start } = await import('@lesomnus/payday/sandbox')

	let failing = q.has('fail')
	const broken: Partial<Opts> = q.get('fail') === 'ready' ? { readyTimeoutMs: 1 } : { server: { ...server, wasmExec: '/nowhere/wasm_exec.js' } }
	const opts: Opts & { start: typeof start } = {
		server: { ...server, url: q.get('url') ?? server.url },
		mode: (q.get('mode') ?? 'tab') as Mode,
		...(q.has('name') ? { name: q.get('name')! } : {}),
		// The seam the hook has for a test, used here to fail the first start
		// for a real reason and let the Retry be the start any page makes.
		//
		// Failing until a start has failed, and not for one call: StrictMode
		// makes a first start and abandons it, and a flag spent on that one
		// would be a page whose start never fails.
		start: (o) => {
			if (!failing) return start(o)
			return start({ ...o, ...broken }).catch((e: unknown) => {
				if (o.signal?.aborted !== true) failing = false
				throw e
			})
		},
	}

	function Shell(props: { box: Sandbox; boot: Parameters<typeof SandboxOverlay>[0]['boot'] }): ReactNode {
		const state = useSandboxState(props.box)
		w.__box = props.box
		w.__app = caller(props.box)
		const detail = q.get('holder')
		return (
			<div id="app">
				<h1>apptest</h1>
				{detail === null
					? <Robots box={props.box} generation={state?.generation} connected={state?.connected ?? false} />
					: <Holder box={props.box} id={detail} connected={state?.connected ?? false} />}
				<SandboxOverlay
					sandbox={props.box}
					boot={props.boot}
					onGeneration={(g) => {
						w.__generations.push(g)
						if (detail !== null) location.replace(home())
					}}
				/>
			</div>
		)
	}

	root.render(
		<StrictMode>
			<SandboxScreen opts={opts}>{(box, phase) => <Shell box={box} boot={phase.boot} />}</SandboxScreen>
		</StrictMode>,
	)
}

void main()
