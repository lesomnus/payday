/**
 * A page's files, under the sandbox: the `fetch` an `AssetClient` sends with,
 * reaching the server in the page rather than one over HTTP.
 *
 * The server in a page has no listener, so a request the file client would
 * have sent over HTTP is carried on the connection the calls already travel:
 * one stream of `payday.AssetBridge/Fetch` a request, which the Go server
 * hands to the very `asset.Handler` it serves over HTTP elsewhere -- the same
 * routes, admitted by the same chain as `/payday.AssetService/Upload` or
 * `/Download`, held to the same limit, kept in the same store. The client
 * above is unchanged: it asks, sends the bytes where it is told and reads them
 * back, and this is the `fetch` it does that with.
 *
 * In `shared` the stream goes where every call of a follower goes, through the
 * tab running the server, as drpc frames; nothing here knows which tab that
 * is. A change of that tab, a reset, and `reachable = false` end a transfer
 * in flight `Unavailable`, as they end a call, and nothing is sent again.
 *
 * # The wire
 *
 * Every message each way is a `google.protobuf.BytesValue`. The first is the
 * head, as JSON -- `{method, path, headers, length}` up, `{status, headers}`
 * down -- and the rest are the body, [CHUNK] at a time; the server's note on
 * `asset/bridge.go` says why it is not a message of its own. A file is never
 * one message: what is in flight of it is a chunk times the stream's window,
 * and a body is read off its `Blob` a chunk at a time as the window opens.
 *
 * @module
 */

import { create, createFileRegistry, type DescMethodBiDiStreaming } from '@bufbuild/protobuf'
import { BytesValueSchema, FileDescriptorProtoSchema, file_google_protobuf_wrappers, type BytesValue } from '@bufbuild/protobuf/wkt'
import { Code, ConnectError, type Transport } from '@connectrpc/connect'

import type { BlobLike, Fetch, ResponseLike } from '../asset/index.js'

// What this needs from the platform, declared rather than by putting `DOM` in
// `lib`; see `index.ts`.
declare const Blob: new (parts: readonly Uint8Array[], options?: { type?: string }) => BlobLike
declare const TextEncoder: { new (): { encode(v: string): Uint8Array } }
declare const TextDecoder: { new (): { decode(v: Uint8Array): string } }

/**
 * Assets is what an `AssetClient` is given to reach the files of the server in
 * the page, in place of a server's address:
 *
 *     const files = new AssetClient({ ...box.assets, headers: { authorization } })
 *
 * The rest -- the headers, the path -- is the page's, as on a server.
 */
export interface Assets {
	/**
	 * An address that is no server's: what the client puts in front of a
	 * file's path, and what [Assets.fetch] takes off again. A URL the client
	 * makes of it (`AssetClient.url`) names nothing a browser can open, as
	 * nothing in a page serves one.
	 */
	readonly baseUrl: string

	/** The `fetch` the client sends with, which carries each request to the server in the page. */
	readonly fetch: Fetch

	/**
	 * Always true: the server is the one in the page, so `AssetClient.src`
	 * answers a `blob:` URL of a file's bytes where against a server it
	 * answers the file's URL.
	 */
	readonly inPage: true
}

/** BASE is [Assets.baseUrl]: a scheme of no network, so that nothing sends a request to it by mistake. */
export const BASE = 'payday-sandbox:'

/**
 * CHUNK is the most of a body one message carries, each way: what is in
 * flight of a file is this times the stream's window of 32 messages, 2 MiB,
 * however large the file. The server's is the same.
 */
export const CHUNK = 64 << 10

/**
 * The method, described here rather than generated: a `.proto` would put it
 * in payday's schema, pushed to the registry and generated into every client,
 * for a method only this file and `asset/bridge.go` ever name.
 */
const registry = createFileRegistry(
	create(FileDescriptorProtoSchema, {
		name: 'payday/asset_bridge.proto',
		package: 'payday',
		dependency: ['google/protobuf/wrappers.proto'],
		syntax: 'proto3',
		service: [
			{
				name: 'AssetBridge',
				method: [
					{
						name: 'Fetch',
						inputType: '.google.protobuf.BytesValue',
						outputType: '.google.protobuf.BytesValue',
						clientStreaming: true,
						serverStreaming: true,
					},
				],
			},
		],
	}),
	(name) => (name === 'google/protobuf/wrappers.proto' ? file_google_protobuf_wrappers : undefined),
)

/**
 * METHOD is the bridge's one method: `/payday.AssetBridge/Fetch`. Typed by
 * hand, since a registry made at run time knows the types and the compiler
 * does not; the descriptor above is what it is checked against.
 */
export const METHOD = registry.getService('payday.AssetBridge')!.methods[0] as DescMethodBiDiStreaming<typeof BytesValueSchema, typeof BytesValueSchema>

/** assets is what [Assets] a page is handed for `transport`, the sandbox's own. */
export function assets(transport: Transport): Assets {
	return { baseUrl: BASE, fetch: bridge(transport), inPage: true }
}

/** Init is as much of a `RequestInit` as the file client sends. */
interface Init {
	readonly method?: string
	readonly headers?: Record<string, string>
	readonly body?: BlobLike | Uint8Array | string
	readonly signal?: AbortSignal
}

type AbortSignal = NonNullable<Parameters<Transport['stream']>[1]>

/**
 * bridge is a `fetch` that sends each request over `transport` to the server
 * in the page; see the note on the module.
 */
export function bridge(transport: Transport): Fetch {
	return async (input: string, init?: Init): Promise<ResponseLike> => {
		if (!input.startsWith(BASE)) {
			throw new ConnectError(`${input} is not a file of the sandbox: the sandbox's files are reached by its own address, ${BASE}`, Code.InvalidArgument)
		}
		const path = input.slice(BASE.length)
		if (!path.startsWith('/') || path.startsWith('//')) {
			throw new ConnectError(`${JSON.stringify(path)} is not a path on the sandbox's server`, Code.InvalidArgument)
		}

		const method = init?.method ?? 'GET'
		const body = typeof init?.body === 'string' ? new TextEncoder().encode(init.body) : init?.body
		const headers: Record<string, string[]> = {}
		for (const [k, v] of Object.entries(init?.headers ?? {})) headers[k] = [v]

		const head = JSON.stringify({
			method,
			path,
			headers,
			...(body === undefined ? {} : { length: body instanceof Uint8Array ? body.length : body.size }),
		})

		let it: AsyncIterator<BytesValue>
		let first: IteratorResult<BytesValue>
		try {
			const res = await transport.stream(METHOD, init?.signal, undefined, undefined, sent(new TextEncoder().encode(head), body))
			it = res.message[Symbol.asyncIterator]()
			first = await it.next()
		} catch (err) {
			throw unbridged(err)
		}
		if (first.done === true) {
			throw new ConnectError(`${method} ${path}: the sandbox's server answered nothing`, Code.Internal)
		}
		let answer: { status?: unknown; headers?: unknown }
		try {
			answer = JSON.parse(new TextDecoder().decode(first.value.value)) as typeof answer
		} catch {
			answer = {}
		}
		if (typeof answer.status !== 'number') {
			throw new ConnectError(`${method} ${path}: the sandbox's server answered with what is not a response`, Code.Internal)
		}

		return response(answer.status, answer.headers, it)
	}
}

/**
 * sent is what goes up the stream: the head, and then the body a [CHUNK] at a
 * time, read off a `Blob` only as each is sent -- so a file the page holds as
 * a `File` is not read into memory whole to be sent.
 */
async function* sent(head: Uint8Array, body: BlobLike | Uint8Array | undefined): AsyncIterable<{ value: Uint8Array }> {
	yield { value: head }
	if (body === undefined) return

	const size = body instanceof Uint8Array ? body.length : body.size
	for (let at = 0; at < size; at += CHUNK) {
		const end = Math.min(at + CHUNK, size)
		yield { value: body instanceof Uint8Array ? body.subarray(at, end) : new Uint8Array(await body.slice(at, end).arrayBuffer()) }
	}
}

/**
 * response is the answer, its body read off the stream when it is asked for:
 * the chunks as they arrive, and then one `Blob` of them or their text.
 */
function response(status: number, said: unknown, it: AsyncIterator<BytesValue>): ResponseLike {
	const headers = new Map<string, string>()
	if (typeof said === 'object' && said !== null) {
		for (const [k, vs] of Object.entries(said)) {
			if (Array.isArray(vs) && typeof vs[0] === 'string') headers.set(k.toLowerCase(), vs.join(', '))
		}
	}

	let read: Promise<Uint8Array[]> | undefined
	const chunks = () =>
		(read ??= (async () => {
			const out: Uint8Array[] = []
			try {
				for (;;) {
					const next = await it.next()
					if (next.done === true) return out
					out.push(next.value.value)
				}
			} catch (err) {
				throw unbridged(err)
			}
		})())

	return {
		status,
		statusText: STATUS_TEXT[status] ?? '',
		headers: { get: (name) => headers.get(name.toLowerCase()) ?? null },
		async text() {
			const cs = await chunks()
			const all = new Uint8Array(cs.reduce((n, c) => n + c.length, 0))
			let at = 0
			for (const c of cs) {
				all.set(c, at)
				at += c.length
			}
			return new TextDecoder().decode(all)
		},
		async blob() {
			// One `Blob` of the chunks as they arrived, and not one array of
			// them first: the chunks are let go of once it holds them.
			return new Blob(await chunks(), { type: headers.get('content-type') ?? '' })
		},
	}
}

/**
 * unbridged is a failure of the stream as the file client says one: the
 * transport's own `ConnectError` -- `unavailable` for a sandbox disconnected,
 * reset or closed, `canceled` for a request the page stopped -- and, for a
 * server that serves no files, a sentence that says what to do about it.
 */
function unbridged(err: unknown): ConnectError {
	const e = ConnectError.from(err)
	if (e.code === Code.Unimplemented) {
		return new ConnectError(
			`the sandbox's server serves no files to the page: its wasm/main.go registers no bridge -- asset.Handler.RegisterBridge, and asset.SkipBridge around the stream interceptors (docs/guide/files.md, "Under the sandbox") -- ${e.rawMessage}`,
			Code.Unimplemented,
			undefined,
			undefined,
			err,
		)
	}

	return e
}

/** What a status is called, for the client's messages, which say it. */
const STATUS_TEXT: Record<number, string | undefined> = {
	200: 'OK',
	201: 'Created',
	204: 'No Content',
	304: 'Not Modified',
	400: 'Bad Request',
	401: 'Unauthorized',
	403: 'Forbidden',
	404: 'Not Found',
	405: 'Method Not Allowed',
	409: 'Conflict',
	412: 'Precondition Failed',
	413: 'Content Too Large',
	415: 'Unsupported Media Type',
	429: 'Too Many Requests',
	500: 'Internal Server Error',
	501: 'Not Implemented',
	503: 'Service Unavailable',
}
