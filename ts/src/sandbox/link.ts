import { Code, ConnectError, type Transport } from '@connectrpc/connect'

type Signal = NonNullable<Parameters<Transport['unary']>[1]>
declare const AbortController: {
	new (): { readonly signal: Signal; abort(reason?: unknown): void }
}

const unreachable = () => new ConnectError('sandbox is unreachable', Code.Unavailable)
const canceled = () => new ConnectError('sandbox call canceled', Code.Canceled)
const disconnected = (cause: unknown) => {
	const why = cause instanceof Error ? `: ${cause.message}` : typeof cause === 'string' ? `: ${cause}` : ''
	return new ConnectError(`sandbox is not connected to a server${why}`, Code.Unavailable, undefined, undefined, cause)
}

/**
 * One stable transport, with a new set of calls after every reconnection.
 *
 * Two things stand between a call and the server, and they are kept apart
 * because two different parties say them: [reachable] is the page pretending
 * the network is down, and [attach]/[detach] is the sandbox changing which
 * connection is underneath -- a tab sharing a server whose leader changed. A
 * call goes out only when both hold, and ending either ends what is in flight
 * the same way, `Unavailable`, because to a page they are the same event.
 */
export class SandboxLink {
	readonly transport: Transport

	/**
	 * The same over the server's `dev` door. One link for both, since what ends
	 * the calls of one ends the calls of the other.
	 */
	readonly dev: Transport
	private online = true
	private closed = false
	private inner: Transport | undefined
	private innerDev: Transport | undefined
	private cause: unknown
	private readonly calls = new Set<Flight>()

	/**
	 * Without an inner transport the link starts detached, and every call
	 * fails `Unavailable` at once until [attach].
	 */
	constructor(inner?: Transport, dev?: Transport) {
		this.inner = inner
		this.innerDev = dev
		this.transport = this.over(() => this.inner)
		this.dev = this.over(() => this.innerDev)
	}

	/** over is a transport on whichever connection `of` answers at each call. */
	private over(of: () => Transport | undefined): Transport {
		return {
			unary: async (method, signal, timeout, headers, input, context) => {
				const [call, inner] = this.begin(of(), signal)
				try {
					return await call.run(() => inner.unary(method, call.signal, timeout, headers, input, context))
				} finally {
					call.finish()
				}
			},
			stream: async (method, signal, timeout, headers, input, context) => {
				const [call, inner] = this.begin(of(), signal)
				try {
					const response = await call.run(() => inner.stream(method, call.signal, timeout, headers, input, context))
					return { ...response, message: messages(response.message, call) }
				} catch (err) {
					call.finish()
					throw err
				}
			},
		}
	}

	get reachable(): boolean { return this.online }
	set reachable(value: boolean) {
		if (this.closed && value) throw new ConnectError('sandbox is closed', Code.Unavailable)
		if (this.online === value) return
		this.online = value
		if (!value) this.abortAll(unreachable())
	}

	/**
	 * attach puts a connection underneath. Calls made from here on use it;
	 * calls that already failed stay failed, because nothing here is resent.
	 */
	attach(inner: Transport, dev?: Transport): void {
		if (this.closed) return
		this.inner = inner
		this.innerDev = dev
		this.cause = undefined
	}

	/**
	 * detach takes the connection away: calls and streams in flight end
	 * `Unavailable` now, and calls made before the next [attach] fail
	 * `Unavailable` at once.
	 *
	 * At once rather than held until a server is back, because a held call is
	 * one the page believes is in progress against a server that may never
	 * come -- and a write that went out on the connection that died may have
	 * been done. Whether to send it again is the caller's question, and
	 * `queries.send` already answers it for the writes it keeps.
	 */
	detach(cause?: unknown): void {
		this.inner = undefined
		this.innerDev = undefined
		this.cause = cause
		this.abortAll(disconnected(cause))
	}

	close(): void {
		this.closed = true
		this.reachable = false
		this.inner = undefined
		this.innerDev = undefined
	}

	private abortAll(reason: ConnectError): void {
		for (const call of this.calls) call.abort(reason)
	}

	private begin(inner: Transport | undefined, signal: Signal | undefined): [Flight, Transport] {
		if (!this.online) throw unreachable()
		if (inner === undefined) throw disconnected(this.cause)
		if (signal?.aborted) throw ConnectError.from(signal.reason, Code.Canceled)
		const call = new Flight(signal, () => this.calls.delete(call))
		this.calls.add(call)
		return [call, inner]
	}
}

// Race the transport with the disconnect as well as signaling it. Otherwise a
// transport waiting on an idle receive could keep the page waiting forever.
class Flight {
	private readonly controller = new AbortController()
	readonly signal = this.controller.signal
	private readonly stopped: Promise<never>
	private reject!: (reason: unknown) => void
	private failure: ConnectError | undefined
	private readonly cancel = () => this.abort(ConnectError.from(this.parent?.reason, Code.Canceled))

	constructor(private readonly parent: Signal | undefined, private readonly release: () => void) {
		this.stopped = new Promise<never>((_, reject) => { this.reject = reject })
		// A stream can be disconnected between next() calls, when nobody is
		// racing this promise yet. Its next read still observes the failure.
		void this.stopped.catch(() => {})
		parent?.addEventListener('abort', this.cancel, { once: true })
	}

	async run<T>(operation: () => Promise<T>): Promise<T> {
		if (this.failure !== undefined) throw this.failure
		try {
			const value = await Promise.race([operation(), this.stopped])
			if (this.failure !== undefined) throw this.failure
			return value
		} catch (err) {
			// The inner transport may reject with Canceled synchronously when
			// we abort it. The page still needs the disconnect's Unavailable.
			throw this.failure ?? err
		}
	}

	abort(reason: ConnectError): void {
		if (this.failure !== undefined) return
		this.failure = reason
		this.controller.abort(reason)
		this.reject(reason)
		this.finish()
	}

	finish(): void {
		this.parent?.removeEventListener('abort', this.cancel)
		this.release()
	}
}

async function* messages<T>(source: AsyncIterable<T>, call: Flight): AsyncIterable<T> {
	const iterator = source[Symbol.asyncIterator]()
	let complete = false
	try {
		for (;;) {
			const next = await call.run(() => iterator.next())
			if (next.done) { complete = true; return }
			yield next.value
		}
	} finally {
		if (complete) call.finish()
		else call.abort(canceled())
		// An iterator blocked in next() may also block return(). The signal
		// has already canceled its RPC; don't delay reporting Unavailable.
		try { void iterator.return?.().catch(() => {}) } catch { /* cleanup cannot replace the RPC error */ }
	}
}
