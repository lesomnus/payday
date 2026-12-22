/**
 * What a page shows while the sandbox starts, and what it offers once it runs.
 *
 * Every app that runs in the sandbox wants the same two things and was
 * writing them itself: a screen for the wait before there is a server -- which
 * is tens of megabytes and a seed, and looks hung if nothing says which -- and
 * a way to start the data again, see where the tab stands and cut it off the
 * network. The runtime says all of it (`Opts.onBoot`, `Opts.onProgress`,
 * `Sandbox.state`, `reset`, `reachable`); this is it drawn.
 *
 * In three layers, because an app with its own design system and its own
 * translations wants the logic and not the looks:
 *
 *   - **hooks** -- [useSandboxStart], [useSandboxState], [useSandboxReset] --
 *     which draw nothing;
 *   - [SandboxScreen], the wait, mounted where nothing of the app exists yet;
 *   - [SandboxOverlay], a corner of the running app.
 *
 *     import { SandboxOverlay, SandboxScreen } from '@lesomnus/payday/react/sandbox'
 *
 *     <SandboxScreen opts={{ worker }}>
 *         {(box, phase) => <App box={box} overlay={<SandboxOverlay sandbox={box} boot={phase.boot} />} />}
 *     </SandboxScreen>
 *
 * # Only in the sandbox
 *
 * The runtime has no flag that says "this is a sandbox", and none is needed:
 * the overlay takes the [Sandbox] and draws nothing without one, and a page
 * built for a real server does not import this entry at all -- a dynamic
 * `import()` behind the app's own switch -- so it ships none of it.
 *
 * # It brings its own look
 *
 * Each control renders in an open shadow root. Page selectors cannot reach
 * its className. Use style for inline adjustments. The app itself remains
 * in the original tree. Strings live in [ScreenLabels] and [OverlayLabels].
 *
 * @module
 */

import {
	useCallback,
	useEffect,
	useId,
	useRef,
	useState,
	useSyncExternalStore,
	type CSSProperties,
	type KeyboardEvent,
	type ReactNode,
} from 'react'

import { ShadowSurface } from './shadow.js'
import { start as startSandbox, type AbortSignal, type Boot, type Load, type Opts, type Sandbox, type StartupLog, type State } from '../sandbox/index.js'

export type { Boot, Load, Opts, Sandbox, StartupLog, State }

// What this needs from a page, declared rather than by putting `DOM` in `lib`
// -- which is not a choice here: the runtime above is written against the few
// globals it declares, and does not compile beside the real ones. So this file
// is compiled where the runtime is, and the list is also the documentation of
// how little it asks for. The element types are `@types/react`'s, which are
// empty without `DOM`, so what is done to an element is said here too.
declare const AbortController: { new (): { readonly signal: AbortSignal; abort(reason?: unknown): void } }
declare const document: { readonly URL: string }
declare const matchMedia: ((query: string) => {
	readonly matches: boolean
	addEventListener(type: 'change', fn: () => void): void
	removeEventListener(type: 'change', fn: () => void): void
}) | undefined

interface Focusable {
	focus(): void
}

interface Buttons {
	querySelectorAll(selector: string): ArrayLike<Focusable>
}

// ---------------------------------------------------------------------------
// Hooks
// ---------------------------------------------------------------------------

/**
 * StartOpts is what [useSandboxStart] starts with: the runtime's options, and
 * the `start` to call.
 *
 * `onBoot`, `onProgress` and `signal` are the hook's to supply and it does;
 * given here as well, they are composed with its own rather than replaced --
 * the page's callbacks are told what the hook is told, and the page's signal
 * aborting abandons the start as the hook's own does.
 */
export interface StartOpts extends Opts {
	/**
	 * The runtime's `start`, unless said. It is here so a test can hand in a
	 * fake one -- a start that answers a scripted sequence of [Boot]s and a
	 * sandbox it can count the closes of -- without a wasm module, a worker or
	 * a browser.
	 */
	start?: (opts: Opts) => Promise<Sandbox>
}

/** Phase is where a start stands, for drawing: what [useSandboxStart] answers. */
export interface Phase {
	/** The last step the runtime told, or `undefined` before the first. */
	readonly boot: Boot | undefined

	/**
	 * The module's bytes while `start` has not answered, or `undefined` when
	 * this tab is not loading it: before the first byte, and in a tab that
	 * waits for another tab's server, which loads nothing. Forgotten at each
	 * `loading` and `waiting`, so an attempt after a `retrying` counts afresh.
	 *
	 * Not kept current once [Phase.sandbox] is set: it stays what the start
	 * left it. A tab that takes over the server mid-session reads the module
	 * again, a few hundred chunks of it, and nothing draws those bytes then --
	 * the screen is gone -- while every change to this phase re-renders the
	 * whole app under [SandboxScreen]. A page that wants them is told them
	 * by its own `onProgress`, which still is.
	 */
	readonly load: Load | undefined
	/** The latest public server messages during this attempt. */
	readonly startupLog: readonly StartupLog[]

	/**
	 * The reason of the last `retrying`, kept until `ready`. The runtime says
	 * it once, on the `retrying` step, and the steps of the next attempt
	 * follow at once -- so a page that showed only [Phase.boot] would show
	 * the reason for as long as it takes to start again, which is no time.
	 */
	readonly retried: Error | undefined

	/** The sandbox, once `start` answered. */
	readonly sandbox: Sandbox | undefined

	/** Why `start` rejected, when it did; nothing will try again but [Phase.retry]. */
	readonly error: Error | undefined

	/**
	 * retry starts again, in the same page: what the last attempt had is
	 * abandoned, or closed if it had started, and the options are read again.
	 */
	retry(): void
}

// A start that has not said anything yet: the first render, and each retry.
const none: Omit<Phase, 'retry'> = { boot: undefined, startupLog: [], load: undefined, retried: undefined, sandbox: undefined, error: undefined }

/**
 * useSandboxStart starts the sandbox and answers how far it has got.
 *
 * **The options are read once per attempt** -- when the component mounts and
 * on each [Phase.retry] -- and not compared. A page writes them inline, as
 * `{ worker: new URL(...) }`, so they are a new object every render, and
 * restarting on identity would restart on every render; comparing them deeply
 * would have to know what is equal about a `URL` and a function. And a start
 * is not cheap to repeat: it is a server, its seed and in `shared` a lock. So
 * a change takes effect at the next attempt, and a page that wants one now
 * calls `retry()` or remounts with a `key`.
 *
 * It is right under StrictMode, which runs an effect twice: the first run's
 * start is abandoned through `signal` before the second is made, a sandbox
 * that answered after its effect was cleaned up is closed, and so there is
 * never a second server in the page. Unmounting closes the sandbox -- the
 * component that started it is what owns it.
 */
export function useSandboxStart(opts: StartOpts): Phase {
	// Written during render rather than in an effect so that the effect below
	// reads the options of the render that scheduled it. It is a ref and not
	// state because reading it must not be a reason to start again.
	const latest = useRef(opts)
	latest.current = opts

	const [attempt, setAttempt] = useState(0)
	const [phase, setPhase] = useState(none)

	useEffect(() => {
		const { start: begin = startSandbox, onBoot, onProgress, onStartupLog, signal: outer, ...rest } = latest.current
		const stop = new AbortController()
		const live = () => !stop.signal.aborted

		const fromOuter = () => stop.abort(outer?.reason)
		if (outer?.aborted) fromOuter()
		else outer?.addEventListener('abort', fromOuter, { once: true })

		let got: Sandbox | undefined
		const p = begin({
			...rest,
			signal: stop.signal,
			onBoot: (v) => {
				// The runtime says nothing after an abandon; a `start` handed
				// in may, and an abandoned attempt's steps are not this one's.
				if (!live()) return
				onBoot?.(v)
				setPhase((o) => ({
					...o,
					boot: v,
					startupLog: v.step === 'loading' || v.step === 'waiting' ? [] : o.startupLog,
					load: o.sandbox === undefined && (v.step === 'loading' || v.step === 'waiting') ? undefined : o.load,
					retried: v.step === 'retrying' ? v.error : v.step === 'ready' ? undefined : o.retried,
				}))
			},
			onStartupLog: record => {
				if (!live()) return
				onStartupLog?.(record)
				if (got === undefined) setPhase(o => ({ ...o, startupLog: [...o.startupLog.slice(-11), record] }))
			},
			onProgress: (v) => {
				if (!live()) return
				onProgress?.(v)
				// No render per chunk once the app is up: see [Phase.load]. A
				// step still is one, being a handful and what the overlay draws.
				if (got !== undefined) return
				setPhase((o) => ({ ...o, load: v }))
			},
		})
		p.then(
			(box) => {
				// Answered after the cleanup: a server nobody will use, and in
				// `shared` one holding the lock the next attempt asks for.
				if (!live()) {
					box.close()
					return
				}
				got = box
				setPhase((o) => ({ ...o, sandbox: box }))
			},
			(e: unknown) => {
				if (!live()) return
				setPhase((o) => ({ ...o, error: asError(e) }))
			},
		)

		return () => {
			outer?.removeEventListener('abort', fromOuter)
			stop.abort(new Error('payday sandbox: the component that started it is gone'))
			got?.close()
		}
	}, [attempt])

	const retry = useCallback(() => {
		setPhase(none)
		setAttempt((n) => n + 1)
	}, [])

	return { ...phase, retry }
}

const nothing = () => () => {}
const undef = () => undefined

/**
 * useSandboxState is the sandbox's [State], kept current through `watch`, or
 * `undefined` without a sandbox.
 */
export function useSandboxState(sandbox: Sandbox | undefined): State | undefined {
	// The runtime replaces the state rather than changing it, so the snapshot
	// is the object itself and is stable between changes -- which is what
	// `useSyncExternalStore` needs to not render forever.
	const subscribe = useCallback((fn: () => void) => sandbox?.watch(() => fn()) ?? (() => {}), [sandbox])
	const snapshot = useCallback(() => sandbox?.state, [sandbox])

	return useSyncExternalStore(sandbox === undefined ? nothing : subscribe, sandbox === undefined ? undef : snapshot, sandbox === undefined ? undef : snapshot)
}

/** Resetting is what [useSandboxReset] answers. */
export interface Resetting {
	/**
	 * reset asks the sandbox to start its data again. Asked while one is in
	 * flight, it answers the same promise and starts nothing. It never
	 * rejects: a failure is [Resetting.error], and asking again after it asks
	 * again.
	 */
	reset(): Promise<void>

	/** Whether a reset this hook asked for has not settled. */
	readonly pending: boolean

	/** Why the last reset failed, until the next is asked. */
	readonly error: Error | undefined
}

/**
 * useSandboxReset is [Sandbox.reset] with what a button needs: whether one is
 * in flight, and why the last one failed.
 *
 * The runtime already shares one promise between callers; this keeps its own
 * as well, so that a second press is not a second `.then` and the failure is
 * reported once rather than once per press.
 */
export function useSandboxReset(sandbox: Sandbox | undefined): Resetting {
	const [pending, setPending] = useState(false)
	const [error, setError] = useState<Error | undefined>(undefined)
	const flight = useRef<Promise<void> | undefined>(undefined)

	const reset = useCallback((): Promise<void> => {
		if (sandbox === undefined) return Promise.resolve()
		if (flight.current !== undefined) return flight.current

		setPending(true)
		setError(undefined)

		let asked: Promise<void>
		try {
			asked = sandbox.reset()
		} catch (e) {
			asked = Promise.reject(e)
		}
		const p = asked.then(
			() => {},
			(e: unknown) => { setError(asError(e)) },
		).finally(() => {
			flight.current = undefined
			setPending(false)
		})
		flight.current = p

		return p
	}, [sandbox])

	return { reset, pending, error }
}

function asError(e: unknown): Error {
	return e instanceof Error ? e : new Error(String(e))
}

// ---------------------------------------------------------------------------
// Look
// ---------------------------------------------------------------------------

/**
 * useMedia is whether a media query matches, kept current. False where there
 * is no `matchMedia` -- jsdom, a server render -- which is the light, moving
 * look.
 */
function useMedia(query: string): boolean {
	const subscribe = useCallback((fn: () => void) => {
		if (typeof matchMedia === 'undefined') return () => {}
		const m = matchMedia(query)
		m.addEventListener('change', fn)
		return () => m.removeEventListener('change', fn)
	}, [query])
	const read = useCallback(() => typeof matchMedia !== 'undefined' && matchMedia(query).matches, [query])

	return useSyncExternalStore(subscribe, read, () => false)
}

interface Theme {
	readonly ground: string
	readonly card: string
	readonly ink: string
	readonly dim: string
	readonly line: string
	readonly accent: string
	readonly bad: string
	readonly good: string
	readonly warn: string
}

// Devtools is dark always, as a browser's own panel is. These are surfaces the
// app's users see, in the app's own theme, so they follow the viewer's.
const light: Theme = { ground: '#f6f6f6', card: '#ffffff', ink: '#1d1d1d', dim: '#666666', line: '#d8d8d8', accent: '#2f6fdb', bad: '#b42318', good: '#2e7d32', warn: '#a15c00' }
const dark: Theme = { ground: '#101010', card: '#1b1b1b', ink: '#e6e6e6', dim: '#9a9a9a', line: '#333333', accent: '#7db4ff', bad: '#ff8a80', good: '#81c784', warn: '#ffb86b' }

function useTheme(): Theme {
	return useMedia('(prefers-color-scheme: dark)') ? dark : light
}

const font = '13px/1.5 system-ui, -apple-system, "Segoe UI", sans-serif'

// What is in the accessibility tree and nowhere on the screen: the live region
// the overlay announces through while its panel is closed.
const hidden: CSSProperties = { position: 'absolute', width: 1, height: 1, padding: 0, margin: -1, overflow: 'hidden', clip: 'rect(0 0 0 0)', whiteSpace: 'nowrap', border: 0 }

// Under every layer of Devtools -- its bytes view is 2147482999 and its sheet
// 2147483000 -- so the panel somebody is working in stays over this rather
// than under it, and over anything an app is likely to have. See [Corner].
const Z = 2147482990

function button(t: Theme, primary = false): CSSProperties {
	return {
		font: 'inherit',
		padding: '4px 12px',
		borderRadius: 4,
		border: `1px solid ${primary ? t.accent : t.line}`,
		background: primary ? t.accent : t.card,
		color: primary ? t.card : t.ink,
		cursor: 'pointer',
	}
}

/** mb is a byte count in megabytes, as a person reads a download. */
function mb(n: number): string {
	return `${(n / 1e6).toFixed(1).padStart(6)} MB`
}

// ---------------------------------------------------------------------------
// Screen
// ---------------------------------------------------------------------------

/** ScreenLabels is every string [SandboxScreen] puts on the page. */
export interface ScreenLabels {
	/** Before the runtime has said anything. */
	readonly begin: string
	/** `loading`, before the first byte. */
	readonly loading: string
	/** `loading`, with bytes from the network. */
	readonly fromNetwork: string
	/** `loading`, with bytes kept from the last visit. */
	readonly fromCache: string
	/** How many bytes so far; `total` is 0 when the length is not knowable. */
	readonly bytes: (v: Load) => string
	/** The accessible name of the progress bar. */
	readonly progress: string
	readonly compiling: string
	readonly starting: string
	/** Under `starting`: why it may be long. */
	readonly startingHint: string
	readonly reopening: string
	readonly waiting: string
	readonly retrying: string
	/** `start` rejected. */
	readonly failed: string
	/** The button that starts again. */
	readonly retry: string
	/** What an error says, under a failure or a `retrying`. */
	readonly cause: (e: Error) => string
	/** [Load.keeping] false: why the next visit downloads it all again. */
	readonly notKeeping: string
}

/** defaultScreenLabels is what [SandboxScreen] says unless told otherwise. */
export const defaultScreenLabels: ScreenLabels = {
	begin: 'Starting the sandbox',
	loading: 'Fetching the app',
	fromNetwork: 'Downloading the app',
	fromCache: 'Reading the app kept from your last visit',
	bytes: v => {
		const total = v.total > 0 ? mb(v.total) : '    — MB'
		const percent = v.total > 0 ? (100 * v.loaded / v.total).toFixed(1).padStart(5) : '    —'
		const rate = v.rate > 0 ? (v.rate * 8 / 1e6).toFixed(1).padStart(8) : '       —'
		return `${mb(v.loaded)} / ${total}   ${percent}%   ${rate} Mbps`
	},
	progress: 'App module',
	compiling: 'Compiling the app',
	starting: 'Starting the server',
	reopening: 'Reopening the saved sandbox',
	startingHint: 'Creating the database and loading initial data.',
	waiting: 'Waiting for the server another tab runs',
	retrying: 'The server did not start; trying again',
	failed: 'The sandbox did not start',
	retry: 'Retry',
	cause: (e) => e.message,
	notKeeping: 'The app is not being kept for the next visit, so a reload downloads it again. Keeping it needs a secure context: open this page on localhost or https:// rather than by address.',
}

/** ScreenProps is what [SandboxScreen] takes. */
export interface ScreenProps {
	/** What the sandbox is started with; read once per attempt, see [useSandboxStart]. */
	readonly opts: StartOpts

	/**
	 * The app, once there is a server. Rendered from the moment `start`
	 * answers and never taken down by a later step: a takeover or a reset is
	 * the app's to show, through [SandboxOverlay], and not a reason to throw
	 * away everything it has on the screen. `phase` is passed on for that --
	 * `phase.boot` is the overlay's `boot`.
	 */
	readonly children: (sandbox: Sandbox, phase: Phase) => ReactNode

	readonly labels?: Partial<ScreenLabels>
	readonly className?: string
	readonly style?: CSSProperties
}

/**
 * SandboxScreen starts the sandbox and draws the wait, then renders the app.
 *
 * It goes **outside** everything -- the router, the payday `Provider`, the
 * app's own theme -- because none of them can exist before the transport
 * does, and that is the wait this is for.
 */
export function SandboxScreen(props: ScreenProps): ReactNode {
	const phase = useSandboxStart(props.opts)
	if (phase.sandbox !== undefined) return props.children(phase.sandbox, phase)

	return (
		<ShadowSurface name="loading">
			<Waiting phase={phase} labels={{ ...defaultScreenLabels, ...props.labels }} {...(props.className === undefined ? {} : { className: props.className })} {...(props.style === undefined ? {} : { style: props.style })} />
		</ShadowSurface>
	)
}

const mono = '13px/1.5 "Geist Mono", ui-monospace, "SFMono-Regular", Consolas, "Liberation Mono", monospace'

function startupLine({ time, level, message, attrs }: StartupLog): string {
	const fields = Object.entries(attrs ?? {}).map(([key, value]) => `${key}=${typeof value === 'string' ? JSON.stringify(value) : value}`)
	return [time, level?.padEnd(5), message, ...fields].filter(Boolean).join(' ')
}

const beamMotion = `
@keyframes payday-sweep {
	from { transform: translateX(-100%) }
	to { transform: translateX(190%) }
}
@keyframes payday-radiance {
	0%, 100% { opacity: .56; transform: scaleY(.8) }
	23% { opacity: .94; transform: scaleY(1.25) }
	46% { opacity: .7; transform: scaleY(1) }
	74% { opacity: 1; transform: scaleY(1.5) }
}
@keyframes payday-shimmer {
	0%, 100% { opacity: .4; transform: scale(.72, .7) }
	35% { opacity: .92; transform: scale(1.2, 1.4) }
	62% { opacity: .62; transform: scale(.96, 1) }
	86% { opacity: .84; transform: scale(1.1, 1.3) }
}`

function Beam({ label, load, still, theme: t }: { label: string; load: Load | undefined; still: boolean; theme: Theme }) {
	const measured = load && load.total > 0 ? load : undefined
	const sweep = !still
	const glow = t === dark ? '#32ff78' : '#00bd54'
	const core = t === dark ? '#afffbb' : '#16ef63'
	const light = sweep
		? `linear-gradient(90deg, transparent 8%, ${glow}80 48%, ${glow} 68%, #f2fff6 82%, ${core} 87%, transparent 100%)`
		: `linear-gradient(180deg, ${glow}, ${core} 55%, ${glow})`
	return (
		<div style={{ position: 'relative', height: 2, background: t.ground, borderRadius: 4, boxShadow: 'inset 0 1px 3px #0005' }}>
			<progress aria-label={label} style={hidden} {...(measured && { value: measured.loaded, max: measured.total })} />
			<style>{beamMotion}</style>
			<div aria-hidden="true" style={{
				position: 'absolute', top: -14, bottom: -14, left: 0, paddingBlock: 14, overflow: 'clip',
				width: measured ? `${100 * Math.min(1, measured.loaded / measured.total)}%` : '100%',
				transition: still ? 'none' : 'width 220ms ease-out',
			}}>
				{/* Let the last width update settle before the rail fades under the moving light. */}
				<div style={{
					position: 'absolute', inset: '14px 0', borderRadius: 4, background: glow + 'a6',
					opacity: measured ? 1 : 0,
					transition: still || measured ? 'none' : 'opacity 540ms ease-in-out 180ms',
				}} />
				<div style={{
					position: 'absolute', inset: 0, paddingBlock: 14,
					maskImage: sweep ? 'linear-gradient(90deg, transparent, black 9%, black 91%, transparent)' : undefined,
				}}>
					<div style={{
						position: 'relative', height: '100%', borderRadius: 4, background: light,
						width: sweep ? '54%' : '100%',
						animation: sweep ? 'payday-sweep 940ms cubic-bezier(.35,.14,.65,.86) infinite' : 'none',
					}}>
						<div style={{
							position: 'absolute', inset: '0', background: light, filter: 'blur(2px)',
							animation: still ? 'none' : 'payday-radiance 1.73s ease-in-out infinite',
						}} />
						<div style={{
							position: 'absolute', inset: '-6px 0', filter: 'blur(3px)',
							background: `radial-gradient(ellipse 24% 50% at 82% 50%, ${glow}66, transparent), radial-gradient(ellipse 32% 38% at 46% 50%, ${glow}33, transparent)`,
							transformOrigin: '80% 50%', animation: still ? 'none' : 'payday-shimmer 1.19s ease-in-out infinite',
						}} />
					</div>
				</div>
			</div>
		</div>
	)
}

/**
 * Waiting is the screen itself, apart from the start: what [SandboxScreen]
 * draws for a [Phase], and nothing else.
 */
function Waiting(props: { phase: Phase; labels: ScreenLabels; className?: string; style?: CSSProperties }): ReactNode {
	const t = useTheme()
	const still = useMedia('(prefers-reduced-motion: reduce)')
	const { phase, labels: l } = props
	const step = phase.boot?.step
	const reopening = phase.boot?.step === 'starting' && phase.boot.reopening

	// Only while this tab is reading the module. A tab that waits for another
	// tab's server is told no bytes, and drawing a download it is not doing
	// would be the one thing this screen exists not to say.
	const load = step === 'loading' ? phase.load : undefined

	let title: string
	if (phase.error !== undefined) title = l.failed
	else if (step === undefined) title = l.begin
	else if (step === 'loading') title = load === undefined ? l.loading : load.from === 'cache' ? l.fromCache : l.fromNetwork
	else if (step === 'compiling') title = l.compiling
	else if (step === 'starting') title = reopening ? l.reopening : l.starting
	else if (step === 'waiting') title = l.waiting
	else if (step === 'retrying') title = l.retrying
	else title = l.starting

	const log = useRef<HTMLDivElement>(null)
	useEffect(() => {
		const el = log.current as { scrollTop: number; scrollHeight: number } | null
		if (el) el.scrollTop = el.scrollHeight
	}, [phase.startupLog])

	const shown = phase.error ?? phase.retried
	const busy = phase.error === undefined

	return (
		<div className={props.className} aria-busy={busy} style={{
			position: 'fixed', inset: 0, zIndex: Z, display: 'grid', placeItems: 'center',
			background: t.ground, color: t.ink, font: mono, ...props.style,
		}}>
			<div style={{
				width: 'min(520px, 100vw - 32px)', height: 'min(448px, 100dvh - 32px)',
				padding: '24px clamp(16px, 5vw, 28px)', background: t.card, borderRadius: 18,
				boxSizing: 'border-box', overflowX: 'hidden', overflowY: 'auto', scrollbarWidth: 'none', fontVariantNumeric: 'tabular-nums',
			}}>
				<div style={{ color: t.dim, fontSize: 12, letterSpacing: '0.16em', fontWeight: 700 }}>PAYDAY</div>
				<div role="status" style={{ fontSize: 16, fontWeight: 600, margin: '10px 0 20px' }}>{title}</div>
				{/* Start at the first known fraction without shrinking from 100%.
				    phase.load survives compilation so the sweep keeps its timeline. */}
				{busy && <Beam key={phase.load && phase.load.total > 0 ? 'download' : 'pending'} label={l.progress} load={load} still={still} theme={t} />}
				{busy && <div style={{ height: 40, paddingTop: 10, textAlign: 'right', whiteSpace: 'pre-wrap', fontSize: 12, color: t.dim }}>
					{load !== undefined && l.bytes(load)}
				</div>}
				{shown !== undefined && (
					<div role={busy ? undefined : 'alert'} style={{ color: t.bad, whiteSpace: 'pre-wrap', overflowWrap: 'anywhere', marginBottom: 12 }}>
						{l.cause(shown)}
					</div>
				)}
				{!busy && <button type="button" style={{ ...button(t, true), marginBottom: 12 }} onClick={phase.retry}>{l.retry}</button>}
				{phase.load?.keeping === false && <div style={{ color: t.warn }}>{l.notKeeping}</div>}
				{busy && step === 'starting' && !reopening && phase.startupLog.length === 0 && <div style={{ color: t.dim }}>{l.startingHint}</div>}
				{phase.startupLog.length > 0 && (
					<div ref={log} role="log" style={{ maxHeight: 264, overflowY: 'auto', scrollbarWidth: 'none', fontSize: 12, lineHeight: '22px', color: t.dim }}>
						{phase.startupLog.map(startupLine).map((line, i) => (
							<div key={i} style={{ display: 'flex', gap: 10, color: i === phase.startupLog.length - 1 ? t.ink : undefined }}>
								<span aria-hidden="true" style={{ color: t.accent }}>›</span>
								<span style={{ minWidth: 0, whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }} title={line}>{line}</span>
							</div>
						))}
					</div>
				)}
			</div>
		</div>
	)
}

// ---------------------------------------------------------------------------
// Overlay
// ---------------------------------------------------------------------------

/**
 * Corner is where the overlay's toggle sits.
 *
 * `top-right` unless said, and the reason is Devtools: its handle is at the
 * bottom's middle and its sheet, open, is the whole bottom edge, so either
 * bottom corner would sit on the sheet's search box; and the bytes view it
 * opens is the whole right edge, which is rarer. The top is the edge Devtools
 * never has, and the right is where a status sits in most apps.
 */
export type Corner = 'top-left' | 'top-right' | 'bottom-left' | 'bottom-right'

/** OverlayLabels is every string [SandboxOverlay] puts on the page. */
export interface OverlayLabels {
	/** The toggle's text. */
	readonly toggle: string
	/** The panel's heading. */
	readonly title: string
	readonly storage: string
	/** Where the data is, by [State.role]. */
	readonly kept: (role: State['role']) => string
	readonly connection: string
	readonly connected: string
	readonly disconnected: string
	/** Who runs the server, by [State.role]. */
	readonly role: (role: State['role']) => string
	/** A start in the middle of a session, by the step it is at. */
	readonly restarting: (step: Boot['step']) => string
	/** What an error says. */
	readonly cause: (e: Error) => string
	/** The offline switch. */
	readonly offline: string
	/** Under it: that it is this tab's alone. */
	readonly offlineHint: string
	readonly openTab: string
	readonly openTabHint: string
	readonly reset: string
	readonly resetting: string
	readonly resetDone: string
	readonly resetFailed: string
	readonly resetRetry: string
	readonly confirmTitle: string
	/** What a reset erases; `shared` is whether other tabs share the server. */
	readonly confirmBody: (shared: boolean) => string
	/** What a reset leaves. */
	readonly confirmKept: string
	readonly cancel: string
	readonly confirm: string
}

/** defaultOverlayLabels is what [SandboxOverlay] says unless told otherwise. */
export const defaultOverlayLabels: OverlayLabels = {
	toggle: 'Sandbox',
	title: 'Sandbox',
	storage: 'Storage',
	kept: (role) => (role === 'solo' ? "In this tab's memory: a reload starts from the first rows again" : "Kept in this browser's storage for every tab of this site, until reset"),
	connection: 'Connection',
	connected: 'Connected',
	disconnected: 'Disconnected',
	role: (role) => (role === 'solo' ? "This tab's own server" : role === 'leader' ? 'This tab runs the server for the others' : 'Through the server another tab runs'),
	restarting: (step) => (step === 'waiting' ? 'Waiting for a server' : step === 'retrying' ? 'The server did not start; trying again' : step === 'ready' ? 'Connected' : 'Starting the server again'),
	cause: (e) => e.message,
	openTab: 'Open app in a new tab',
	openTabHint: 'Keep this tab open. Reload the new tab to reuse this server.',
	offline: 'Simulate offline',
	offlineHint: 'This tab only: other tabs keep reaching the server.',
	reset: 'Reset sandbox',
	resetting: 'Resetting…',
	resetDone: 'Reset: the data starts again',
	resetFailed: 'The reset failed',
	resetRetry: 'Try again',
	confirmTitle: 'Reset the sandbox?',
	confirmBody: (shared) =>
		shared
			? "This erases the server's database and files for every tab of this site that shares this sandbox, and starts again from the first rows."
			: "This erases this tab's server's database and files, and starts again from the first rows.",
	confirmKept: 'The downloaded app is kept, and so is anything this page keeps itself, such as an offline copy in IndexedDB.',
	cancel: 'Cancel',
	confirm: 'Reset',
}

/** OverlayProps is what [SandboxOverlay] takes. */
export interface OverlayProps {
	/**
	 * The running sandbox, or `undefined` for none -- and then nothing at
	 * all is rendered. That is how "only in the sandbox" is said: the runtime
	 * has no flag for it, and a page against a real server has no sandbox to
	 * hand over.
	 */
	readonly sandbox: Sandbox | undefined

	/**
	 * The last [Boot], for a start in the middle of a session -- a takeover,
	 * a reset -- which [State] says only as `connected: false`. [Phase.boot]
	 * from [SandboxScreen]'s children, or whatever the page's own `onBoot`
	 * kept.
	 */
	readonly boot?: Boot | undefined

	/** Where the toggle sits; see [Corner]. */
	readonly corner?: Corner

	/**
	 * Told when the data is not the data any more: [State.generation]
	 * changed, by a reset from any tab or a rebuilt module. Not the first
	 * one, which is the data the page started on.
	 *
	 * What to do then is the app's, and the component does not guess. The
	 * template does not do it here at all: `follow` in its `sandbox.ts`
	 * watches the sandbox itself, so it acts whether or not this is mounted,
	 * and starts the page again **at its root**, `import.meta.env.BASE_URL`.
	 * A reload would drop every cache and keep the URL, and a URL can name a
	 * row -- a detail page -- that the new generation does not have. A page
	 * that wants it here writes the same:
	 *
	 *     <SandboxOverlay sandbox={box} onGeneration={() => location.replace(import.meta.env.BASE_URL)} />
	 */
	readonly onGeneration?: (generation: string, previous: string) => void

	readonly labels?: Partial<OverlayLabels>
	readonly className?: string
	readonly style?: CSSProperties
}

/**
 * SandboxOverlay is a small toggle in a corner of the running app, and the
 * panel it opens: where the data is, where the tab stands, a switch that takes
 * this tab off the network, and a reset.
 *
 * It takes no space from the app: everything is fixed-positioned, so opening
 * and closing it moves nothing. A `transform`, `filter` or `contain` on an
 * ancestor makes `fixed` relative to that ancestor instead of the viewport,
 * so mount it outside any.
 */
export function SandboxOverlay(props: OverlayProps): ReactNode {
	if (props.sandbox === undefined) return null
	return <ShadowSurface name="overlay"><Overlay {...props} sandbox={props.sandbox} /></ShadowSurface>
}

function Overlay(props: OverlayProps & { sandbox: Sandbox }): ReactNode {
	const { sandbox } = props
	const l = { ...defaultOverlayLabels, ...props.labels }
	const t = useTheme()
	const state = useSandboxState(sandbox) ?? sandbox.state
	const resetting = useSandboxReset(sandbox)

	const [open, setOpen] = useState(false)
	const [confirming, setConfirming] = useState(false)
	const [done, setDone] = useState(false)

	// `reachable` is a plain property that only the page sets, so there is
	// nothing to watch: this is the copy that renders, written through.
	const [offline, setOffline] = useState(() => !sandbox.reachable)

	const toggle = useRef<HTMLButtonElement & Focusable>(null)
	const resetButton = useRef<HTMLButtonElement & Focusable>(null)
	const cancel = useRef<HTMLButtonElement & Focusable>(null)
	const dialog = useRef<HTMLDivElement & Buttons>(null)
	const id = useId()

	// The generation the page was on, told once it is another.
	const seen = useRef(state.generation)
	const onGeneration = useRef(props.onGeneration)
	onGeneration.current = props.onGeneration
	useEffect(() => {
		const was = seen.current
		seen.current = state.generation
		if (was === undefined || state.generation === undefined || was === state.generation) return
		onGeneration.current?.(state.generation, was)
	}, [state.generation])

	// Into the dialog when it opens, and onto the safe answer.
	useEffect(() => {
		if (confirming) cancel.current?.focus()
	}, [confirming])

	const closeAll = () => {
		setConfirming(false)
		setOpen(false)
		toggle.current?.focus()
	}

	const onKey = (e: KeyboardEvent) => {
		if (e.key !== 'Escape') return
		e.stopPropagation()
		closeAll()
	}

	// Tab and Shift+Tab go round the dialog's own buttons: `aria-modal` says
	// the rest of the page is out of reach, and this is what makes it so.
	// What Cancel, the backdrop and Escape in the dialog all are: the dialog
	// gone and nothing else, back onto the button that opened it.
	const cancelDialog = () => {
		setConfirming(false)
		resetButton.current?.focus()
	}

	const onDialogKey = (e: KeyboardEvent) => {
		if (e.key === 'Escape') {
			e.stopPropagation()
			cancelDialog()
			return
		}
		if (e.key !== 'Tab') return
		const els = dialog.current?.querySelectorAll('button:not([disabled])')
		if (els === undefined || els.length === 0) return
		const first = els[0]!
		const last = els[els.length - 1]!
		if (e.shiftKey && e.target === first) {
			e.preventDefault()
			last.focus()
		} else if (!e.shiftKey && e.target === last) {
			e.preventDefault()
			first.focus()
		}
	}

	const doReset = () => {
		setConfirming(false)
		setDone(false)
		resetButton.current?.focus()
		void resetting.reset().then(() => setDone(true))
	}

	const shared = state.role !== 'solo'
	const restarting = props.boot !== undefined && props.boot.step !== 'ready' && !state.connected ? props.boot.step : undefined
	const ok = state.connected && !offline && state.error === undefined
	const dot = state.error !== undefined ? t.bad : ok ? t.good : t.warn

	// Said whether or not the panel is open, so somebody who cannot see the
	// dot hears the tab lose its server.
	const summary = [
		state.connected ? l.connected : l.disconnected,
		restarting === undefined ? undefined : l.restarting(restarting),
		resetting.pending ? l.resetting : done && resetting.error === undefined ? l.resetDone : undefined,
	].filter((v) => v !== undefined).join('. ')

	const [v, h] = (props.corner ?? 'top-right').split('-') as ['top' | 'bottom', 'left' | 'right']
	const edge = 8
	const at: CSSProperties = { [v]: edge, [h]: edge }
	const panelAt: CSSProperties = { [v]: edge + 34, [h]: edge }

	return (
		<div className={props.className} style={{ font, color: t.ink, ...props.style }}>
			<span role="status" style={hidden}>{summary}</span>

			<button
				ref={toggle}
				type="button"
				aria-expanded={open}
				aria-controls={`${id}-panel`}
				onClick={() => setOpen((o) => !o)}
				onKeyDown={open ? onKey : undefined}
				style={{
					position: 'fixed',
					...at,
					zIndex: Z,
					height: 28,
					display: 'flex',
					alignItems: 'center',
					gap: 6,
					padding: '0 10px',
					font: 'inherit',
					fontSize: 12,
					color: t.ink,
					background: t.card,
					border: `1px solid ${t.line}`,
					borderRadius: 14,
					boxShadow: '0 1px 4px rgba(0,0,0,.2)',
					cursor: 'pointer',
				}}
			>
				<span aria-hidden="true" style={{ width: 8, height: 8, borderRadius: 4, background: dot }} />
				{l.toggle}
			</button>

			{open && (
				<section
					id={`${id}-panel`}
					aria-labelledby={`${id}-title`}
					onKeyDown={onKey}
					style={{
						position: 'fixed',
						...panelAt,
						zIndex: Z,
						width: 'min(20rem, calc(100vw - 16px))',
						maxHeight: 'calc(100vh - 58px)',
						overflow: 'auto',
						boxSizing: 'border-box',
						padding: '12px 14px',
						background: t.card,
						color: t.ink,
						border: `1px solid ${t.line}`,
						borderRadius: 8,
						boxShadow: '0 4px 16px rgba(0,0,0,.25)',
					}}
				>
					<h2 id={`${id}-title`} style={{ margin: '0 0 8px', fontSize: 14 }}>{l.title}</h2>

					<dl style={{ margin: 0, display: 'grid', gridTemplateColumns: 'auto 1fr', gap: '4px 12px' }}>
						<dt style={{ color: t.dim }}>{l.storage}</dt>
						<dd style={{ margin: 0 }}>{l.kept(state.role)}</dd>
						<dt style={{ color: t.dim }}>{l.connection}</dt>
						<dd style={{ margin: 0 }}>
							{state.connected ? l.connected : l.disconnected}
							<br />
							<span style={{ color: t.dim }}>{l.role(state.role)}</span>
							{restarting !== undefined && <><br /><span style={{ color: t.warn }}>{l.restarting(restarting)}</span></>}
						</dd>
					</dl>
					{state.error !== undefined && (
						<p role="alert" style={{ margin: '8px 0 0', color: t.bad, overflowWrap: 'anywhere' }}>{l.cause(state.error)}</p>
					)}

					{state.role === 'leader' && state.connected && (
						<div style={{ marginTop: 12 }}>
							<a href={document.URL} target="_blank" rel="noopener noreferrer" style={{ color: t.ink }}>{l.openTab}</a>
							<p style={{ margin: '2px 0 0', color: t.dim, fontSize: 12 }}>{l.openTabHint}</p>
						</div>
					)}

					<label style={{ display: 'flex', alignItems: 'center', gap: 8, marginTop: 12, cursor: 'pointer' }}>
						<input
							type="checkbox"
							role="switch"
							checked={offline}
							onChange={() => {
								sandbox.reachable = offline
								setOffline(!offline)
							}}
						/>
						{l.offline}
					</label>
					<p style={{ margin: '2px 0 0 24px', color: t.dim, fontSize: 12 }}>{l.offlineHint}</p>

					<div style={{ marginTop: 12 }}>
						{/*
							`aria-disabled` rather than `disabled`: focus is on
							this button when a confirmed reset begins, and a
							disabled one drops it to the body, which a keyboard
							user then has to find their way back from.
						*/}
						<button ref={resetButton} type="button" aria-disabled={resetting.pending} onClick={() => { if (!resetting.pending) setConfirming(true) }} style={{ ...button(t), opacity: resetting.pending ? 0.6 : 1, cursor: resetting.pending ? 'progress' : 'pointer' }}>
							{resetting.pending ? l.resetting : l.reset}
						</button>
					</div>
					{resetting.error !== undefined && !resetting.pending && (
						<div role="alert" style={{ marginTop: 8, color: t.bad }}>
							<p style={{ margin: 0 }}>{l.resetFailed}</p>
							<p style={{ margin: 0, overflowWrap: 'anywhere' }}>{l.cause(resetting.error)}</p>
							<button type="button" onClick={doReset} style={{ ...button(t), marginTop: 6 }}>{l.resetRetry}</button>
						</div>
					)}
				</section>
			)}

			{confirming && (
				<>
					{/* Over the app and not in it: fixed, so it moves nothing. A click on it is a cancel. */}
					<div aria-hidden="true" onClick={cancelDialog} style={{ position: 'fixed', inset: 0, zIndex: Z, background: 'rgba(0,0,0,.35)' }} />
					<div
						ref={dialog}
						role="dialog"
						aria-modal="true"
						aria-labelledby={`${id}-confirm`}
						aria-describedby={`${id}-scope`}
						onKeyDown={onDialogKey}
						style={{
							position: 'fixed',
							top: '50%',
							left: '50%',
							transform: 'translate(-50%, -50%)',
							zIndex: Z,
							width: 'min(26rem, calc(100vw - 32px))',
							boxSizing: 'border-box',
							padding: '16px 20px',
							background: t.card,
							color: t.ink,
							border: `1px solid ${t.line}`,
							borderRadius: 8,
							boxShadow: '0 8px 32px rgba(0,0,0,.35)',
						}}
					>
						<h2 id={`${id}-confirm`} style={{ margin: '0 0 8px', fontSize: 15 }}>{l.confirmTitle}</h2>
						<div id={`${id}-scope`}>
							<p style={{ margin: '0 0 6px' }}>{l.confirmBody(shared)}</p>
							<p style={{ margin: 0, color: t.dim }}>{l.confirmKept}</p>
						</div>
						<div style={{ display: 'flex', justifyContent: 'flex-end', gap: 8, marginTop: 16 }}>
							<button ref={cancel} type="button" onClick={cancelDialog} style={button(t)}>{l.cancel}</button>
							<button type="button" onClick={doReset} style={{ ...button(t, true), background: t.bad, borderColor: t.bad }}>{l.confirm}</button>
						</div>
					</div>
				</>
			)}
		</div>
	)
}
