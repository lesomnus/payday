/**
 * The page, on the app in the page: what `main.tsx` reaches the app through
 * when it is built or served with `VITE_PAYDAY_SANDBOX` set.
 *
 * The wait and the corner are payday's, from `@lesomnus/payday/react/sandbox`:
 * `SandboxScreen` until there is a server -- the download or the last visit's
 * module, compiling, starting it and its seed, another tab's server, a start
 * that failed and its Retry -- and `SandboxOverlay` once there is, with where
 * the data is, this tab's connection, an offline switch and the reset. The
 * developer panel at the bottom is payday's too. What is left here is what
 * payday cannot know: the transport this page calls as somebody with, and what
 * the page does on a new generation, which is `follow` in `sandbox.ts`.
 *
 * A sandbox has two doors to one server. The page's own screens call through
 * `box.transport`, which serves what the real server serves, so a screen that
 * works here works there; the panel writes through `box.dev`, which has `Patch`
 * and `Apply` open and is on no real server. The panel shows rows as it is, and
 * edits them once it is handed an editor, `monaco`: see payday's
 * docs/guide/client.md, "The panel".
 *
 * `main.tsx` imports this with a dynamic `import()` behind the variable, so a
 * build for a real server has none of it: not this file, not the sandbox, not
 * the wasm glue or the worker.
 *
 * @module
 */

import { StrictMode, useEffect, type ReactNode } from 'react'
import { createRoot } from 'react-dom/client'

import { Devtools } from '@lesomnus/payday/react/devtools'
import { SandboxOverlay, SandboxScreen, type Boot, type Sandbox } from '@lesomnus/payday/react/sandbox'
import { withHeaders } from '@lesomnus/payday/sandbox'

import { entities } from '../gen/entities.js'
import { events } from '../gen/events.js'
import type { Backend } from './main.js'
import { follow, opts } from './sandbox.js'

/**
 * sandboxed starts the sandbox behind payday's screen, and answers how the
 * page reaches it once it has started.
 *
 * The screen and the corner are a React root of their own, beside the page's
 * rather than around it, so that `main.tsx` renders its page as it does
 * against a server: the screen covers the window until there is a server, and
 * the overlay is fixed-positioned and takes no room from the page.
 */
export function sandboxed(): Promise<Backend> {
	const at = document.body.appendChild(document.createElement('div'))

	return new Promise((resolve) => {
		createRoot(at).render(
			<StrictMode>
				<SandboxScreen opts={opts}>{(box, phase) => <Running box={box} boot={phase.boot} ready={resolve} />}</SandboxScreen>
			</StrictMode>,
		)
	})
}

/** Running is the sandbox once it has started: the page is told, and the corner drawn. */
function Running(props: { box: Sandbox; boot: Boot | undefined; ready: (b: Backend) => void }): ReactNode {
	const { box, ready } = props

	useEffect(() => follow(box), [box])

	// Told twice under StrictMode, which is a promise resolved once.
	useEffect(() => {
		ready({
			transport: (who) => withHeaders(box.transport, { authorization: `Plain ${who}` }),
			files: box.assets,
			store: (identity) => `${identity}@${box.state.generation ?? ''}`,
			panel: (who) => <Devtools entities={entities} registry={events} dev={withHeaders(box.dev, { authorization: `Plain ${who}` })} />,
		})
	}, [box, ready])

	return <SandboxOverlay sandbox={box} boot={props.boot} />
}
