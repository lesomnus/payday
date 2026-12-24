import type { Transport } from '@connectrpc/connect'

// The page's own `HeadersInit`, by way of the transport that takes one: this
// package compiles with no `DOM`.
type HeadersInit = NonNullable<Parameters<Transport['unary']>[3]>

declare const Headers: {
	new (init?: HeadersInit): {
		set(name: string, value: string): void
		forEach(f: (value: string, name: string) => void): void
	}
}

/**
 * withHeaders is `t` with `headers` on every call made through it.
 *
 * For a transport that is handed over already built, which the sandbox's is
 * ([Sandbox.transport]): a header is an interceptor's to add, and there is no
 * `interceptors` option left to give one to.
 *
 *     const c = app(withHeaders(box.transport, { authorization: `Plain ${who}` }))
 *
 * A header named here replaces the call's own of that name. They are read
 * once, now, so a value that changes -- another person signed in -- is another
 * `withHeaders` on the same `t`, which dials nothing.
 */
export function withHeaders(t: Transport, headers: HeadersInit): Transport {
	const mine = new Headers(headers)
	const on = (h: HeadersInit | undefined): HeadersInit => {
		const v = new Headers(h)
		mine.forEach((value, name) => v.set(name, value))

		return v as HeadersInit
	}

	return {
		unary: (method, signal, timeoutMs, header, input, contextValues) => t.unary(method, signal, timeoutMs, on(header), input, contextValues),
		stream: (method, signal, timeoutMs, header, input, contextValues) => t.stream(method, signal, timeoutMs, on(header), input, contextValues),
	}
}
