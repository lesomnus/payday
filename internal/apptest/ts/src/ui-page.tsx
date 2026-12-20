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
 *     and the next one, the Retry, does not;
 *   - `real` -- no sandbox at all, as a page built for a real server: the
 *     sandbox's UI is behind a dynamic `import()` this page never makes.
 *
 * Every status the screen said is kept in `window.__seen`, in order, because
 * a cached start is over in a moment and the test cannot catch a screen that
 * is already gone.
 */

import { StrictMode, useEffect, useState, type ReactNode } from 'react'
import { createRoot } from 'react-dom/client'

import type { Mode, Opts, Sandbox } from '@lesomnus/payday/sandbox'

import { app as client, type App } from './client.js'

const q = new URLSearchParams(location.search)
const w = window as unknown as { __seen: string[]; __read: boolean; __app?: App; __box?: Sandbox; __generations: string[] }
w.__seen = []
w.__read = false
w.__generations = []

// What each status the screen draws said, as it said it -- and whether it ever
// counted bytes with no total, which is the line under the status.
new MutationObserver(() => {
	const v = document.querySelector('[role="status"]')?.textContent ?? ''
	if (v !== '' && w.__seen.at(-1) !== v) w.__seen.push(v)
	if (/ MB read/.test(document.body.textContent ?? '')) w.__read = true
}).observe(document.body, { subtree: true, childList: true, characterData: true })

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
	const opts: Opts & { start: typeof start } = {
		url: q.get('url') ?? '/app.wasm',
		worker: new URL('./sandbox-worker.ts', import.meta.url),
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
			return start({ ...o, wasmExec: '/nowhere/wasm_exec.js' }).catch((e: unknown) => {
				if (o.signal?.aborted !== true) failing = false
				throw e
			})
		},
	}

	function Shell(props: { box: Sandbox; boot: Parameters<typeof SandboxOverlay>[0]['boot'] }): ReactNode {
		const state = useSandboxState(props.box)
		w.__box = props.box
		w.__app = caller(props.box)
		return (
			<div id="app">
				<h1>apptest</h1>
				<Robots box={props.box} generation={state?.generation} connected={state?.connected ?? false} />
				<SandboxOverlay sandbox={props.box} boot={props.boot} onGeneration={(g) => w.__generations.push(g)} />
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
