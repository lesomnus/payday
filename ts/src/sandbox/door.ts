import { Code, ConnectError, type Transport } from '@connectrpc/connect'
import { Conn } from '@lesomnus/grpc-dgram'
import { createDrpcTransport } from '@lesomnus/grpc-dgram/transport/connect'
import { PortTransport, type PortLike } from '@lesomnus/grpc-dgram/transport/port'

/** The door [Sandbox.dev] is on; `docs/conformance.md`, "Doors". */
export const DEV = 'dev'

/**
 * knock is a transport on the door `name`, dialled by the first call made on
 * it: a page that never opens the developer panel opens no second connection.
 *
 * `dial` answers this end of a port whose other end the server was asked to
 * serve at that door. A server that has no such door refuses with the goodbye,
 * and all a refusal says is that the port is over. It is told from a server
 * that went away by nothing having come first, and it is said here, on this
 * call and every later one, since a caller would otherwise read `transport
 * closed` of a sandbox that is plainly up.
 */
export function knock(name: string, dial: () => PortLike): Transport {
	let inner: Transport | undefined
	let refused: ConnectError | undefined

	const at = (): Transport => {
		if (refused !== undefined) throw refused
		if (inner !== undefined) return inner

		const port = dial()
		let served = false

		// Before the connection's own listener, so that this has seen the
		// goodbye by the time it fails the calls.
		port.addEventListener?.('message', (ev) => {
			if (!isGoodbye((ev as { data?: unknown }).data)) served = true
			else if (served) inner = undefined
			else refused = new ConnectError(`the sandbox server has no \`${name}\` door`, Code.Unavailable)
		})

		// `transfer: false` because the port may be a relay over a channel,
		// which clones; see `Shared.found`.
		inner = createDrpcTransport(new Conn(new PortTransport(port, { transfer: false })))
		return inner
	}

	const ask = async <T>(f: (t: Transport) => Promise<T>): Promise<T> => {
		const t = at()
		try {
			return await f(t)
		} catch (e) {
			throw refused ?? e
		}
	}

	return {
		unary: (method, signal, timeoutMs, header, input, contextValues) => ask((t) => t.unary(method, signal, timeoutMs, header, input, contextValues)),
		stream: (method, signal, timeoutMs, header, input, contextValues) => ask((t) => t.stream(method, signal, timeoutMs, header, input, contextValues)),
	}
}

const isGoodbye = (v: unknown): boolean => (v instanceof ArrayBuffer || ArrayBuffer.isView(v)) && v.byteLength === 0
