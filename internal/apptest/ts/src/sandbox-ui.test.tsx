// @vitest-environment jsdom

/**
 * The sandbox's loading screen and overlay, against a `start` that is a
 * script.
 *
 * What is tested here is what the components do with what the runtime tells
 * them -- which steps they draw, what a start abandoned under StrictMode
 * leaves, what a reset asks and when -- and the runtime's part is a fake that
 * answers what a test says, when it says. Whether the runtime says those
 * things is `ts/src/sandbox`'s question, and whether the two together reach an
 * app in a browser is `sandbox.browser.test.ts`'s.
 */

import { StrictMode, useEffect, useRef, type ReactNode } from 'react'
import { act, cleanup, fireEvent, render, renderHook, screen, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi, type Mock } from 'vitest'

import type { Boot, Load, Opts, Sandbox, State } from '@lesomnus/payday/sandbox'
import {
	defaultOverlayLabels,
	defaultScreenLabels,
	SandboxOverlay,
	SandboxScreen,
	useSandboxReset,
	useSandboxStart,
	type Phase,
	type StartOpts,
} from '@lesomnus/payday/react/sandbox'

afterEach(cleanup)

/** Box is a sandbox whose state a test moves, counting what was asked of it. */
type Box = Sandbox & { set(s: Partial<State>): void; close: Mock<() => void>; reset: Mock<() => Promise<void>> }

function box(s: Partial<State> = {}): Box {
	let state: State = { role: 'solo', connected: true, generation: 'g1', error: undefined, ...s }
	const watchers = new Set<(s: State) => void>()
	return {
		transport: {} as never,
		dev: {} as never,
		assets: {} as never,
		reachable: true,
		sock: undefined,
		get state() { return state },
		watch(fn) { watchers.add(fn); return () => { watchers.delete(fn) } },
		reset: vi.fn<() => Promise<void>>(async () => {}),
		close: vi.fn<() => void>(),
		set(next) {
			state = { ...state, ...next }
			for (const fn of [...watchers]) fn(state)
		},
	}
}

/** Call is one `start`, which the test answers. */
interface Call {
	readonly opts: Opts
	boot(v: Boot): void
	progress(v: Partial<Load>): void
	resolve(b?: Box): Box
	reject(e: unknown): void
}

/**
 * starts is a `start` that answers nothing until told. `heeds` is whether it
 * rejects at once when its signal aborts, as the runtime's does; one that does
 * not is a start that answers after the page stopped waiting.
 */
function starts(heeds = true) {
	const calls: Call[] = []
	const start = (opts: Opts) =>
		new Promise<Sandbox>((resolve, reject) => {
			if (heeds) opts.signal?.addEventListener('abort', () => reject(opts.signal!.reason), { once: true })
			calls.push({
				opts,
				boot: (v) => act(() => opts.onBoot?.(v)),
				progress: (v) => act(() => opts.onProgress?.({ loaded: 0, total: 0, from: 'network', rate: 0, keeping: true, ...v })),
				resolve: (b = box()) => { resolve(b); return b },
				reject,
			})
		})
	return { calls, start }
}

/** settle lets a promise the test answered reach the component. */
async function settle(): Promise<void> {
	await act(async () => { await new Promise((ok) => setTimeout(ok, 0)) })
}

/** App counts its own mounts, so a test can say it was never put up twice. */
let mounts = 0
function App(props: { box: Sandbox }): ReactNode {
	useEffect(() => { mounts++ }, [])
	return <p data-testid="app">{props.box.state.generation}</p>
}

const shadow = () => document.querySelector('[data-payday]')!.shadowRoot!
const surface = () => within(shadow().querySelector('div')!)

const worker = '/w.js'

describe('the start, under StrictMode', () => {
	it('abandons the first start and keeps one sandbox', async () => {
		const { calls, start } = starts()
		const { unmount } = render(
			<StrictMode>
				<SandboxScreen opts={{ worker, start }}>{(b) => <App box={b} />}</SandboxScreen>
			</StrictMode>,
		)

		expect(calls).toHaveLength(2)
		expect(calls[0]!.opts.signal?.aborted).toBe(true)
		expect(calls[1]!.opts.signal?.aborted).toBe(false)

		const live = calls[1]!.resolve()
		await settle()
		expect(screen.getByTestId('app').textContent).toBe('g1')
		expect(live.close).not.toHaveBeenCalled()

		// The component owns what it started.
		unmount()
		expect(live.close).toHaveBeenCalledTimes(1)
	})

	it('closes a sandbox that answered after its effect was cleaned up', async () => {
		const { calls, start } = starts(false)
		render(
			<StrictMode>
				<SandboxScreen opts={{ worker, start }}>{(b) => <App box={b} />}</SandboxScreen>
			</StrictMode>,
		)
		expect(calls).toHaveLength(2)

		const late = calls[0]!.resolve(box({ generation: 'late' }))
		const live = calls[1]!.resolve()
		await settle()

		expect(late.close).toHaveBeenCalledTimes(1)
		expect(live.close).not.toHaveBeenCalled()
		expect(screen.getByTestId('app').textContent).toBe('g1')
	})

	it('is not told the steps of the start it abandoned', async () => {
		const { calls, start } = starts(false)
		const onBoot = vi.fn()
		render(
			<StrictMode>
				<SandboxScreen opts={{ worker, start, onBoot }}>{(b) => <App box={b} />}</SandboxScreen>
			</StrictMode>,
		)
		calls[0]!.boot({ step: 'waiting' })
		expect(onBoot).not.toHaveBeenCalled()
		expect(surface().queryByText(defaultScreenLabels.waiting)).toBeNull()

		// The page's own callback is told what the hook is told.
		calls[1]!.boot({ step: 'starting' })
		expect(onBoot).toHaveBeenCalledWith({ step: 'starting' })
	})

	it('does not start again for options that are new each render', async () => {
		const { calls, start } = starts()
		const { rerender } = render(<SandboxScreen opts={{ worker, start }}>{(b) => <App box={b} />}</SandboxScreen>)
		rerender(<SandboxScreen opts={{ worker, start }}>{(b) => <App box={b} />}</SandboxScreen>)
		rerender(<SandboxScreen opts={{ worker: '/other.js', start }}>{(b) => <App box={b} />}</SandboxScreen>)
		expect(calls).toHaveLength(1)
		expect(calls[0]!.opts.worker).toBe(worker)
	})

	it("abandons the start when the page's own signal does", async () => {
		const { calls, start } = starts()
		const stop = new AbortController()
		render(<SandboxScreen opts={{ worker, start, signal: stop.signal }}>{(b) => <App box={b} />}</SandboxScreen>)
		act(() => stop.abort(new Error('gone')))
		expect(calls[0]!.opts.signal?.aborted).toBe(true)
	})
})

describe('the loading screen', () => {
	const mount = (labels?: Parameters<typeof SandboxScreen>[0]['labels']) => {
		const { calls, start } = starts()
		mounts = 0
		render(
			<SandboxScreen opts={{ worker, start }} {...(labels === undefined ? {} : { labels })}>
				{(b, phase) => (
					<>
						<App box={b} />
						<SandboxOverlay sandbox={b} boot={phase.boot} />
					</>
				)}
			</SandboxScreen>,
		)
		return calls[0]!
	}
	const status = () => surface().getByRole('status').textContent

	it('says each step of a first visit, with the bytes against the total', async () => {
		const c = mount()
		expect(status()).toBe(defaultScreenLabels.begin)

		c.boot({ step: 'loading' })
		expect(status()).toBe(defaultScreenLabels.loading)

		c.progress({ loaded: 25e6, total: 50e6, from: 'network', rate: 5e6 })
		expect(status()).toBe(defaultScreenLabels.fromNetwork)
		const bar = surface().getByRole('progressbar')
		expect(bar.getAttribute('value')).toBe('25000000')
		expect(bar.getAttribute('max')).toBe('50000000')
		expect(surface().getByText('25.0 MB / 50.0 MB 50.0% 40.0 Mbps')).toBeTruthy()

		const sweep = shadow().querySelector('[style*="animation: payday-sweep"]')
		expect(sweep).toBeTruthy()
		c.boot({ step: 'compiling' })
		expect(shadow().querySelector('[style*="animation: payday-sweep"]')).toBe(sweep)
		expect(status()).toBe(defaultScreenLabels.compiling)
		expect(surface().getByRole('progressbar').hasAttribute('value')).toBe(false)

		c.boot({ step: 'starting' })
		expect(status()).toBe(defaultScreenLabels.starting)
		expect(surface().getByText(defaultScreenLabels.startingHint)).toBeTruthy()
		c.boot({ step: 'starting', reopening: true })
		expect(status()).toBe(defaultScreenLabels.reopening)
		expect(surface().queryByText(defaultScreenLabels.startingHint)).toBeNull()
		// No bytes once the module is in: what is left is the server.
		expect(surface().queryByText(/Mbps/)).toBeNull()

		c.boot({ step: 'ready' })
		c.resolve()
		await settle()
		expect(screen.getByTestId('app')).toBeTruthy()
	})

	it('keeps the latest worker messages until the next attempt', () => {
		const c = mount()
		c.boot({ step: 'starting' })
		for (let i = 0; i < 14; i++) act(() => c.opts.onStartupLog?.({ message: 'line ' + i }))
		expect(surface().getByRole('log').children.length).toBe(12)
		expect(surface().queryByText('line 1')).toBeNull()
		expect(surface().getByText('line 13')).toBeTruthy()
		act(() => c.opts.onStartupLog?.({ message: 'seed change', attrs: { what: 'part A', did: 'released', count: 3 } }))
		expect(surface().getByText('seed change what="part A" did="released" count=3')).toBeTruthy()
		c.boot({ step: 'loading' })
		expect(surface().queryByRole('log')).toBeNull()
	})

	it('says the bytes are from the last visit when they are', () => {
		const c = mount()
		c.boot({ step: 'loading' })
		c.progress({ loaded: 1e6, total: 50e6, from: 'cache' })
		expect(status()).toBe(defaultScreenLabels.fromCache)
		expect(surface().queryByText(defaultScreenLabels.notKeeping)).toBeNull()
	})

	it('counts what it read with no bar to fill when the length is not knowable', () => {
		const c = mount()
		c.boot({ step: 'loading' })
		c.progress({ loaded: 3e6, total: 0 })
		const bar = surface().getByRole('progressbar')
		expect(bar.hasAttribute('value')).toBe(false)
		expect(surface().getByText('3.0 MB / — MB —% — Mbps')).toBeTruthy()
	})

	it('says why the next visit downloads it all again', () => {
		const c = mount()
		c.boot({ step: 'loading' })
		c.progress({ loaded: 1, total: 2, keeping: false })
		expect(surface().getByText(defaultScreenLabels.notKeeping)).toBeTruthy()
	})

	it('draws no download for a tab that only waits', async () => {
		const c = mount()
		c.boot({ step: 'waiting' })
		expect(status()).toBe(defaultScreenLabels.waiting)
		expect(surface().queryByText(/MB/)).toBeNull()
		expect(surface().queryByText(defaultScreenLabels.fromNetwork)).toBeNull()

		c.boot({ step: 'ready' })
		c.resolve(box({ role: 'follower' }))
		await settle()
		expect(screen.getByTestId('app')).toBeTruthy()
	})

	it('keeps why a start failed on the screen while the next attempt begins', () => {
		const c = mount()
		c.boot({ step: 'waiting' })
		c.boot({ step: 'loading' })
		c.progress({ loaded: 50e6, total: 50e6 })
		c.boot({ step: 'starting' })
		c.boot({ step: 'retrying', error: new Error('no globalThis.drpcServe after 10000 ms'), at: Date.now() + 1000 })
		expect(status()).toBe(defaultScreenLabels.retrying)
		expect(surface().getByText('no globalThis.drpcServe after 10000 ms')).toBeTruthy()

		// The next attempt's bytes are its own: the last attempt's full bar is
		// not this one's.
		c.boot({ step: 'waiting' })
		c.boot({ step: 'loading' })
		expect(status()).toBe(defaultScreenLabels.loading)
		expect(surface().queryByText(/Mbps/)).toBeNull()
		expect(surface().getByText('no globalThis.drpcServe after 10000 ms')).toBeTruthy()

		// And it is gone once a server is up.
		c.boot({ step: 'ready' })
		expect(surface().queryByText('no globalThis.drpcServe after 10000 ms')).toBeNull()
	})

	it('shows why it did not start, and starts again in the same page', async () => {
		const { calls, start } = starts()
		render(<SandboxScreen opts={{ worker, start }}>{(b) => <App box={b} />}</SandboxScreen>)

		calls[0]!.boot({ step: 'starting' })
		calls[0]!.reject(new Error('GET /wasm_exec.js failed: 404'))
		await settle()
		expect(surface().getByRole('alert').textContent).toBe('GET /wasm_exec.js failed: 404')
		expect(status()).toBe(defaultScreenLabels.failed)

		fireEvent.click(surface().getByRole('button', { name: defaultScreenLabels.retry }))
		expect(calls).toHaveLength(2)
		expect(surface().queryByRole('alert')).toBeNull()
		expect(status()).toBe(defaultScreenLabels.begin)

		calls[1]!.resolve()
		await settle()
		expect(screen.getByTestId('app')).toBeTruthy()
	})

	it('leaves the app up through a start in the middle of the session', async () => {
		const c = mount()
		c.boot({ step: 'ready' })
		c.resolve()
		await settle()
		expect(mounts).toBe(1)

		// A takeover: this tab becomes the leader and loads the module again.
		c.boot({ step: 'waiting' })
		c.boot({ step: 'loading' })
		c.progress({ loaded: 1, total: 2 })
		c.boot({ step: 'starting' })
		expect(screen.getByTestId('app')).toBeTruthy()
		expect(surface().queryByText(defaultScreenLabels.starting)).toBeNull()
		expect(mounts).toBe(1)
	})

	it('re-renders the app per step and not per chunk of a module read mid-session', async () => {
		const { calls, start } = starts()
		const onProgress = vi.fn()
		let renders = 0
		render(
			<SandboxScreen opts={{ worker, start, onProgress }}>
				{(b, phase) => {
					renders++
					return <SandboxOverlay sandbox={b} boot={phase.boot} />
				}}
			</SandboxScreen>,
		)
		const c = calls[0]!
		c.boot({ step: 'ready' })
		c.resolve()
		await settle()
		const before = renders

		// A takeover: this tab is the leader now and reads the module again.
		const steps: Boot[] = [{ step: 'loading' }, { step: 'compiling' }, { step: 'starting' }, { step: 'ready' }]
		c.boot(steps[0]!)
		for (let i = 1; i <= 300; i++) c.progress({ loaded: i, total: 300 })
		for (const v of steps.slice(1)) c.boot(v)

		expect(renders - before).toBeLessThanOrEqual(steps.length)
		expect(renders - before).toBeGreaterThan(0)
		// The page's own callback is still told every chunk.
		expect(onProgress).toHaveBeenCalledTimes(300)
	})

	it('says what it is told to', () => {
		const c = mount({ waiting: 'En attente', bytes: (v) => `${v.loaded} octets` })
		c.boot({ step: 'waiting' })
		expect(status()).toBe('En attente')
		c.boot({ step: 'loading' })
		c.progress({ loaded: 7, total: 0 })
		expect(surface().getByText('7 octets')).toBeTruthy()
	})
})

describe('the overlay', () => {
	const toggle = () => surface().getByRole('button', { name: defaultOverlayLabels.toggle })

	it('is nothing at all without a sandbox', () => {
		const { container } = render(<SandboxOverlay sandbox={undefined} />)
		expect(container.innerHTML).toBe('')
	})

	it('opens from its toggle and closes on Escape, back onto the toggle', () => {
		render(<SandboxOverlay sandbox={box()} />)
		expect(toggle().getAttribute('aria-expanded')).toBe('false')
		expect(surface().queryByRole('heading', { name: defaultOverlayLabels.title })).toBeNull()

		fireEvent.click(toggle())
		expect(toggle().getAttribute('aria-expanded')).toBe('true')
		const panel = surface().getByRole('region', { name: defaultOverlayLabels.title })

		const reset = surface().getByRole('button', { name: defaultOverlayLabels.reset })
		reset.focus()
		fireEvent.keyDown(reset, { key: 'Escape' })
		expect(panel.isConnected).toBe(false)
		expect(shadow().activeElement).toBe(toggle())
	})

	it('says where the data is by who runs the server', () => {
		const solo = box()
		const { unmount } = render(<SandboxOverlay sandbox={solo} />)
		fireEvent.click(toggle())
		expect(surface().getByText(defaultOverlayLabels.kept('solo'))).toBeTruthy()
		expect(surface().getByText(defaultOverlayLabels.role('solo'))).toBeTruthy()
		unmount()

		render(<SandboxOverlay sandbox={box({ role: 'follower' })} />)
		fireEvent.click(toggle())
		expect(surface().getByText(defaultOverlayLabels.kept('follower'))).toBeTruthy()
		expect(surface().getByText(defaultOverlayLabels.role('follower'))).toBeTruthy()
	})

	it('follows the state, and says a server that stopped', () => {
		const b = box({ role: 'leader' })
		render(<SandboxOverlay sandbox={b} />)
		fireEvent.click(toggle())
		const link = surface().getByRole('link', { name: defaultOverlayLabels.openTab })
		expect(link.getAttribute('href')).toBe(document.URL)
		expect(link.getAttribute('target')).toBe('_blank')
		act(() => b.set({ connected: false, error: new Error('the sandbox server exited') }))
		expect(surface().queryByRole('link')).toBeNull()
		expect(surface().getByRole('alert').textContent).toBe('the sandbox server exited')
		expect(surface().getAllByText(defaultOverlayLabels.disconnected).length).toBeGreaterThan(0)
	})

	it('says a start in the middle of the session from the step it is given', () => {
		const b = box({ role: 'follower', connected: false })
		render(<SandboxOverlay sandbox={b} boot={{ step: 'waiting' }} />)
		// Announced with the panel closed.
		expect(surface().getByRole('status').textContent).toContain(defaultOverlayLabels.restarting('waiting'))
	})

	it('cuts this tab off and back on', () => {
		const b = box()
		render(<SandboxOverlay sandbox={b} />)
		fireEvent.click(toggle())
		const sw = surface().getByRole('switch', { name: defaultOverlayLabels.offline })
		expect(surface().getByText(defaultOverlayLabels.offlineHint)).toBeTruthy()

		fireEvent.click(sw)
		expect(b.reachable).toBe(false)
		expect((sw as HTMLInputElement).checked).toBe(true)
		fireEvent.click(sw)
		expect(b.reachable).toBe(true)
	})

	it('asks before a reset, and a cancel asks nothing', () => {
		const b = box({ role: 'leader' })
		render(<SandboxOverlay sandbox={b} />)
		fireEvent.click(toggle())
		const reset = surface().getByRole('button', { name: defaultOverlayLabels.reset })

		fireEvent.click(reset)
		const dialog = surface().getByRole('dialog', { name: defaultOverlayLabels.confirmTitle })
		expect(dialog.getAttribute('aria-modal')).toBe('true')
		// The scope, as it is: every tab sharing it, and what is not erased.
		expect(dialog.textContent).toContain(defaultOverlayLabels.confirmBody(true))
		expect(dialog.textContent).toContain(defaultOverlayLabels.confirmKept)
		const cancel = surface().getByRole('button', { name: defaultOverlayLabels.cancel })
		expect(shadow().activeElement).toBe(cancel)

		// Focus stays in: Tab from the last goes to the first, and back.
		const confirm = surface().getByRole('button', { name: defaultOverlayLabels.confirm })
		confirm.focus()
		fireEvent.keyDown(confirm, { key: 'Tab' })
		expect(shadow().activeElement).toBe(cancel)
		fireEvent.keyDown(cancel, { key: 'Tab', shiftKey: true })
		expect(shadow().activeElement).toBe(confirm)

		fireEvent.click(cancel)
		expect(surface().queryByRole('dialog')).toBeNull()
		expect(b.reset).not.toHaveBeenCalled()

		expect(shadow().activeElement).toBe(surface().getByRole('button', { name: defaultOverlayLabels.reset }))

		// And Escape is the dialog's Cancel: the dialog goes, the panel stays,
		// and focus is back on the button that opened it -- as the backdrop.
		fireEvent.click(surface().getByRole('button', { name: defaultOverlayLabels.reset }))
		fireEvent.keyDown(surface().getByRole('dialog'), { key: 'Escape' })
		expect(surface().queryByRole('dialog')).toBeNull()
		expect(surface().getByRole('region', { name: defaultOverlayLabels.title })).toBeTruthy()
		expect(toggle().getAttribute('aria-expanded')).toBe('true')
		expect(shadow().activeElement).toBe(surface().getByRole('button', { name: defaultOverlayLabels.reset }))

		fireEvent.click(surface().getByRole('button', { name: defaultOverlayLabels.reset }))
		fireEvent.click(shadow().querySelector('[aria-hidden="true"][style*="inset"]')!)
		expect(surface().queryByRole('dialog')).toBeNull()
		expect(shadow().activeElement).toBe(surface().getByRole('button', { name: defaultOverlayLabels.reset }))
		expect(b.reset).not.toHaveBeenCalled()

		// Escape again, now in the panel, closes it onto the toggle.
		fireEvent.keyDown(shadow().activeElement!, { key: 'Escape' })
		expect(surface().queryByRole('region', { name: defaultOverlayLabels.title })).toBeNull()
		expect(shadow().activeElement).toBe(toggle())
	})

	it("says a tab's own server is all a reset of one erases", () => {
		render(<SandboxOverlay sandbox={box()} />)
		fireEvent.click(toggle())
		fireEvent.click(surface().getByRole('button', { name: defaultOverlayLabels.reset }))
		expect(surface().getByRole('dialog').textContent).toContain(defaultOverlayLabels.confirmBody(false))
	})

	it('resets once at a time, shows why one failed, and tries again', async () => {
		const b = box({ role: 'leader' })
		let fail!: (e: unknown) => void
		let pass!: () => void
		b.reset.mockImplementationOnce(() => new Promise<void>((_, r) => { fail = r }))
		b.reset.mockImplementationOnce(() => new Promise<void>((r) => { pass = r }))
		render(<SandboxOverlay sandbox={b} />)
		fireEvent.click(toggle())

		fireEvent.click(surface().getByRole('button', { name: defaultOverlayLabels.reset }))
		fireEvent.click(surface().getByRole('button', { name: defaultOverlayLabels.confirm }))
		expect(b.reset).toHaveBeenCalledTimes(1)

		const busy = surface().getByRole('button', { name: defaultOverlayLabels.resetting })
		expect(busy.getAttribute('aria-disabled')).toBe('true')
		expect(shadow().activeElement).toBe(busy)
		fireEvent.click(busy)
		expect(surface().queryByRole('dialog')).toBeNull()
		expect(b.reset).toHaveBeenCalledTimes(1)

		await act(async () => fail(new Error('payday sandbox: the new server did not start')))
		const alert = surface().getByRole('alert')
		expect(alert.textContent).toContain(defaultOverlayLabels.resetFailed)
		expect(alert.textContent).toContain('the new server did not start')

		fireEvent.click(surface().getByRole('button', { name: defaultOverlayLabels.resetRetry }))
		expect(b.reset).toHaveBeenCalledTimes(2)
		expect(surface().queryByRole('alert')).toBeNull()

		await act(async () => pass())
		expect(surface().queryByRole('alert')).toBeNull()
		expect(surface().getByRole('button', { name: defaultOverlayLabels.reset }).getAttribute('aria-disabled')).toBe('false')
		expect(surface().getByRole('status').textContent).toContain(defaultOverlayLabels.resetDone)
	})

	it('tells the page of a new generation, and not of the first', () => {
		const b = box()
		const onGeneration = vi.fn()
		render(<SandboxOverlay sandbox={b} onGeneration={onGeneration} />)
		expect(onGeneration).not.toHaveBeenCalled()
		act(() => b.set({ connected: false }))
		act(() => b.set({ connected: true, generation: 'g2' }))
		expect(onGeneration).toHaveBeenCalledExactlyOnceWith('g2', 'g1')
	})

	it('says what it is told to', () => {
		render(<SandboxOverlay sandbox={box({ role: 'leader' })} corner="bottom-left" labels={{ toggle: 'Bac à sable', reset: 'Réinitialiser', confirmBody: (shared) => (shared ? 'tous les onglets' : 'cet onglet') }} />)
		const t = surface().getByRole('button', { name: 'Bac à sable' })
		expect(t.style.bottom).toBe('8px')
		expect(t.style.left).toBe('8px')
		fireEvent.click(t)
		fireEvent.click(surface().getByRole('button', { name: 'Réinitialiser' }))
		expect(surface().getByRole('dialog').textContent).toContain('tous les onglets')
	})
})

describe('the hooks, with no look', () => {
	it('reports one failure for a reset asked twice', async () => {
		const b = box()
		let fail!: (e: unknown) => void
		b.reset.mockImplementationOnce(() => new Promise<void>((_, r) => { fail = r }))
		const { result } = renderHook(() => useSandboxReset(b))

		let one!: Promise<void>
		let two!: Promise<void>
		act(() => { one = result.current.reset(); two = result.current.reset() })
		expect(one).toBe(two)
		expect(b.reset).toHaveBeenCalledTimes(1)
		expect(result.current.pending).toBe(true)

		await act(async () => { fail(new Error('no')); await one })
		expect(result.current.pending).toBe(false)
		expect(result.current.error?.message).toBe('no')

		// And it asks again after.
		await act(async () => { await result.current.reset() })
		expect(b.reset).toHaveBeenCalledTimes(2)
		expect(result.current.error).toBeUndefined()
	})

	it('answers the phase for a page that draws its own', async () => {
		const { calls, start } = starts()
		const seen: Phase[] = []
		function Own(): ReactNode {
			const p = useSandboxStart({ worker, start })
			const last = useRef(p)
			last.current = p
			seen.push(p)
			return <p>{p.boot?.step ?? 'none'}</p>
		}
		render(<Own />)
		calls[0]!.boot({ step: 'loading' })
		calls[0]!.progress({ loaded: 1, total: 2 })
		expect(seen.at(-1)).toMatchObject({ boot: { step: 'loading' }, load: { loaded: 1, total: 2 }, sandbox: undefined, error: undefined })
		const b = calls[0]!.resolve()
		await settle()
		expect(seen.at(-1)?.sandbox).toBe(b)
	})
})

// Two apps in one UI: a subtree each, and nothing of one reaches the other.
describe('two sandboxes in one document', () => {
	it('starts, resets and cuts each on its own', async () => {
		const one = starts()
		const two = starts()
		const Side = (props: { start: StartOpts['start']; name: string }) => (
			<SandboxScreen opts={{ server: { name: props.name, worker, url: '/app.wasm' }, start: props.start! }}>
				{(b, phase) => <SandboxOverlay sandbox={b} boot={phase.boot} labels={{ toggle: props.name }} />}
			</SandboxScreen>
		)
		render(<><Side name="one" start={one.start} /><Side name="two" start={two.start} /></>)
		const at = (i: number) => within(document.querySelectorAll('[data-payday]')[i]!.shadowRoot!.querySelector('div')!)

		two.calls[0]!.boot({ step: 'starting' })
		expect(at(0).getByRole('status').textContent).toBe(defaultScreenLabels.begin)
		expect(at(1).getByRole('status').textContent).toBe(defaultScreenLabels.starting)

		const [a, b] = [one.calls[0]!.resolve(), two.calls[0]!.resolve()]
		await settle()
		fireEvent.click(at(0).getByRole('button', { name: 'one' }))
		fireEvent.click(at(1).getByRole('button', { name: 'two' }))
		fireEvent.click(at(1).getByRole('switch'))
		expect([a.reachable, b.reachable]).toEqual([true, false])

		fireEvent.click(at(0).getByRole('button', { name: defaultOverlayLabels.reset }))
		fireEvent.click(at(0).getByRole('button', { name: defaultOverlayLabels.confirm }))
		await settle()
		expect(a.reset).toHaveBeenCalledTimes(1)
		expect(b.reset).not.toHaveBeenCalled()
	})
})
