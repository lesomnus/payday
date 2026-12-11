// The file client over the bridge, against a grpc-dgram `Server` in this
// process that answers `payday.AssetBridge/Fetch` as `asset/bridge.go` does:
// a head, then the body, each way. The server here keeps files by digest and
// nothing more -- what the Go handler does with a request is the Go tests',
// and the two together in a page are `internal/apptest/ts`'s.

import { create } from '@bufbuild/protobuf'
import { BytesValueSchema, type BytesValue } from '@bufbuild/protobuf/wkt'
import { Code, ConnectError } from '@connectrpc/connect'
import { Conn, Server, type ServerReader, type ServerWriter } from '@lesomnus/grpc-dgram'
import { createDrpcTransport } from '@lesomnus/grpc-dgram/transport/connect'
import { PortGateway, PortTransport } from '@lesomnus/grpc-dgram/transport/port'
import { fromMethod } from '@lesomnus/grpc-dgram/transport/protobuf-es'
import { afterEach, describe, expect, it } from 'vitest'

import { AssetClient, type BlobLike } from '../asset/index.js'
import { Sha256 } from '../asset/sha256.js'
import { assets, BASE, bridge, CHUNK, METHOD } from './assets.js'
import { SandboxLink } from './link.js'

type Port = { postMessage(v: unknown): void; onmessage: ((ev: { data: unknown }) => void) | null; start(): void; close(): void }
declare const MessageChannel: { new (): { port1: Port; port2: Port } }
declare const Blob: new (parts: readonly (BlobLike | Uint8Array | string)[], options?: { type?: string }) => BlobLike
declare const TextEncoder: new () => { encode(v: string): Uint8Array }
declare const TextDecoder: new () => { decode(v: Uint8Array): string }

/** A request as the server read it off the stream. */
interface Got {
	method: string
	path: string
	headers: Record<string, string[]>
	length: number | undefined
	chunks: number[]
}

type Stream = ServerReader<BytesValue> & ServerWriter<BytesValue>

const bytes = (v: Uint8Array) => create(BytesValueSchema, { value: v })
const json = (v: unknown) => bytes(new TextEncoder().encode(JSON.stringify(v)))

/**
 * served is a server answering the bridge as the Go handler would for a store
 * that signs nothing: an ask is told to POST to the path it was sent to, the
 * bytes are kept by their digest, and a GET of `<path>/<digest>` is the bytes.
 * `hold` is awaited after each chunk of a body is read, for a test to stop an
 * upload half way.
 */
function served(o: { bridge?: boolean; hold?: (n: number) => Promise<void>; refuse?: boolean } = {}) {
	const gw = new PortGateway()
	const server = new Server(gw)
	const files = new Map<string, Uint8Array>()
	const got: Got[] = []

	if (o.bridge !== false) {
		server.register(fromMethod(METHOD), async (s: Stream) => {
			const head = await s.recv()
			const h = JSON.parse(new TextDecoder().decode(head!.value)) as Omit<Got, 'chunks'>
			const g: Got = { ...h, chunks: [] }
			got.push(g)

			const parts: Uint8Array[] = []
			for (;;) {
				const m = await s.recv()
				if (m === undefined) break
				parts.push(m.value)
				g.chunks.push(m.value.length)
				await o.hold?.(g.chunks.length)
			}
			const body = new Uint8Array(parts.reduce((n, p) => n + p.length, 0))
			parts.reduce((at, p) => (body.set(p, at), at + p.length), 0)

			const answer = async (status: number, headers: Record<string, string[]>, b?: Uint8Array) => {
				await s.send(json({ status, headers }))
				// A chunk a message, as the server sends them.
				for (let at = 0; b !== undefined && at < b.length; at += CHUNK) await s.send(bytes(b.subarray(at, at + CHUNK)))
			}

			if (o.refuse === true) {
				return answer(401, { 'Content-Type': ['application/json'] }, new TextEncoder().encode(JSON.stringify({ code: 'unauthenticated', message: 'who is this' })))
			}
			const type = h.headers['content-type']?.[0]
			if (h.method === 'POST' && type === 'application/json') {
				return answer(200, { 'Content-Type': ['application/json'] }, new TextEncoder().encode(JSON.stringify({ upload: { method: 'POST', url: h.path } })))
			}
			if (h.method === 'POST') {
				const digest = `sha256:${new Sha256().update(body).hex()}`
				files.set(digest, body)
				return answer(201, { 'Content-Type': ['application/json'] }, new TextEncoder().encode(JSON.stringify({ ref: { digest, size: String(body.length) } })))
			}
			const f = files.get(h.path.split('/').at(-1) ?? '')
			if (f === undefined) return answer(404, { 'Content-Type': ['application/json'] }, new TextEncoder().encode(JSON.stringify({ code: 'not_found', message: 'no such file' })))
			return answer(200, { 'Content-Type': ['application/octet-stream'], 'Content-Length': [String(f.length)] }, f)
		})
	}

	const ch = new MessageChannel()
	void gw.servePeer(server, ch.port2)
	const link = new SandboxLink(createDrpcTransport(new Conn(new PortTransport(ch.port1))))
	opened.push(() => {
		link.close()
		gw.close()
		ch.port1.close()
		ch.port2.close()
	})

	return { link, files, got }
}

const opened: (() => void)[] = []
afterEach(() => {
	for (const f of opened.splice(0)) f()
})

/** caught is what `p` rejects with, as a ConnectError. */
async function caught(p: Promise<unknown>): Promise<ConnectError> {
	try {
		await p
	} catch (err) {
		expect(err).toBeInstanceOf(ConnectError)
		return err as ConnectError
	}
	throw new Error('it did not reject')
}

/** file is `n` bytes nobody would mistake for another file's. */
function file(n: number): Uint8Array {
	const b = new Uint8Array(n)
	for (let i = 0; i < n; i++) b[i] = (i * 7 + (i >> 8)) & 0xff
	return b
}

describe('the bridge', () => {
	it('carries the client\'s upload and download, a chunk a message', async () => {
		const { link, got } = served()
		const files = new AssetClient({ ...assets(link.transport), headers: { authorization: 'Plain @acme/admin' } })

		// More than a chunk and not a whole number of them, as a `Blob`: what
		// a page uploads, read a chunk at a time.
		const content = file(3 * CHUNK + 100)
		const a = await files.upload(new Blob([content], { type: 'text/plain' }), { name: 'manual.txt' })
		expect(a.body.case).toBe('ref')
		expect(a.name).toBe('manual.txt')

		// Asked, and then sent to the path the ask answered: each with the
		// page's own headers, the length, and the body in chunks.
		expect(got.map((g) => `${g.method} ${g.path} ${g.headers['content-type']?.[0]} ${g.headers['authorization']?.[0]}`)).toEqual([
			'POST /assets/ application/json Plain @acme/admin',
			'POST /assets/ application/octet-stream Plain @acme/admin',
		])
		expect(got[1]!.length).toBe(content.length)
		expect(got[1]!.chunks).toEqual([CHUNK, CHUNK, CHUNK, 100])

		// The row holds the URL the server wrote, a path; the client sends it
		// back through the bridge, and the bytes are the file's.
		if (a.body.case !== 'ref') throw new Error('not a ref')
		a.body.value.url = `/assets/t/${a.body.value.digest}`
		const blob = await files.download(a)
		expect(new Uint8Array(await blob.arrayBuffer())).toEqual(content)
		expect(got[2]).toMatchObject({ method: 'GET', path: a.body.value.url, chunks: [] })
		expect(got[2]!.headers['accept']).toEqual(['application/json'])

		// A URL made of it names the sandbox, and nothing a browser opens.
		expect(files.url(a)).toBe(`${BASE}${a.body.value.url}`)

		// So one for an `<img>` is a `blob:` URL of the bytes, downloaded
		// through the bridge: `box.assets` says the server is in the page.
		expect(assets(link.transport).inPage).toBe(true)
		const s = await files.src(a)
		expect(s.url).toMatch(/^blob:/)
		expect(s.digest).toBe(a.body.value.digest)
		expect(got[3]).toMatchObject({ method: 'GET', path: a.body.value.url })
		s.revoke()
	})

	it('reads a refusal as the client reads one over HTTP', async () => {
		const { link } = served({ refuse: true })
		const files = new AssetClient(assets(link.transport))

		const e = await caught(files.upload(file(10)))
		expect(e.code).toBe(Code.Unauthenticated)
		expect(e.rawMessage).toBe('who is this')
	})

	it('says what to do about a server that serves no files', async () => {
		const { link } = served({ bridge: false })
		const files = new AssetClient(assets(link.transport))

		const e = await caught(files.upload(file(10)))
		expect(e.code).toBe(Code.Unimplemented)
		expect(e.rawMessage).toContain('RegisterBridge')
	})

	it('ends a transfer in flight unavailable when the sandbox is disconnected, and sends nothing again', async () => {
		let reached!: () => void
		const half = new Promise<void>((r) => { reached = r })
		const { link, got } = served({
			hold: async (n) => {
				if (n !== 2) return
				reached()
				await new Promise(() => {})
			},
		})
		const files = new AssetClient(assets(link.transport))

		const up = caught(files.upload(file(4 * CHUNK)))
		await half
		link.detach('the tab running the server went')
		const e = await up
		expect(e.code).toBe(Code.Unavailable)

		// The ask, and the upload that was cut: nothing after it.
		expect(got.map((g) => g.headers['content-type']?.[0])).toEqual(['application/json', 'application/octet-stream'])

		// And `reachable`, which is the page's own switch, the same way.
		link.attach(createDrpcTransport(new Conn(new PortTransport(new MessageChannel().port1))))
		link.reachable = false
		expect((await caught(files.upload(file(1)))).code).toBe(Code.Unavailable)
	})

	it('reaches only the sandbox\'s server, by a path on it', async () => {
		const { link, got } = served()
		const send = bridge(link.transport)

		for (const url of ['https://example.com/assets/', `${BASE}//example.com/assets/`, `${BASE}assets/`]) {
			expect((await caught(send(url))).code, url).toBe(Code.InvalidArgument)
		}
		expect(got).toEqual([])

		// And a string body is its bytes, with their length.
		const res = await send(`${BASE}/assets/`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: '{"é":1}' })
		expect(res.status).toBe(200)
		expect(res.statusText).toBe('OK')
		expect(res.headers.get('Content-Type')).toBe('application/json')
		expect(got[0]!.length).toBe(new TextEncoder().encode('{"é":1}').length)

		// The name the Go server registers, and the shape: a stream each way.
		expect(`/${METHOD.parent.typeName}/${METHOD.name}`).toBe('/payday.AssetBridge/Fetch')
		expect(METHOD.methodKind).toBe('bidi_streaming')
	})
})
