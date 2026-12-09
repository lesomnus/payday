/**
 * The file client against a `fetch` made by hand: what it sends, and what it
 * makes of every answer it can be given. `internal/apptest/ts` has it against
 * the server.
 */

import { create, toBinary } from '@bufbuild/protobuf'
import { base64Encode } from '@bufbuild/protobuf/wire'
import { Code, ConnectError } from '@connectrpc/connect'
import { describe, expect, it } from 'vitest'

import { AssetSchema } from '../../gen/payday/asset_pb.js'
import { BadRequestSchema } from '../../gen/google/rpc/error_details_pb.js'
import { violations } from '../pderr/index.js'
import { newId } from '../pdid/index.js'
import { AssetClient, embed, type BlobLike, type Fetch, type ResponseLike, type SignalLike } from './index.js'

declare const Blob: new (parts: readonly (BlobLike | Uint8Array | string)[], options?: { type?: string }) => BlobLike
declare const File: new (parts: readonly (BlobLike | Uint8Array | string)[], name: string, options?: { type?: string }) => BlobLike & { readonly name: string }
declare const AbortController: new () => { readonly signal: SignalLike; abort(reason?: unknown): void }
declare const TextEncoder: new () => { encode(v: string): Uint8Array }

interface Sent {
	url: string
	method: string
	headers: Record<string, string>
	body: unknown
	signal: SignalLike | undefined
}

function answer(status: number, body: string, type = 'application/json'): ResponseLike {
	return {
		status,
		statusText: `status ${status}`,
		headers: { get: (k: string) => (k.toLowerCase() === 'content-type' ? type : null) },
		text: async () => body,
		blob: async () => new Blob([body], { type: 'application/octet-stream' }),
	}
}

/** fake is a `fetch` that answers `res` and keeps what it was sent. */
function fake(res: (s: Sent) => ResponseLike | Promise<ResponseLike>): { fetch: Fetch; sent: Sent[] } {
	const sent: Sent[] = []
	return {
		sent,
		fetch: async (url, init) => {
			const s: Sent = { url, method: init?.method, headers: init?.headers, body: init?.body, signal: init?.signal }
			sent.push(s)
			return res(s)
		},
	}
}

const digest = `sha256:${'a'.repeat(64)}`
const uploaded = JSON.stringify({ ref: { digest, size: '5' } })

/** caught is what `p` rejects with, as a ConnectError. */
async function caught(p: Promise<unknown>): Promise<ConnectError> {
	try {
		await p
	} catch (err) {
		expect(err).toBeInstanceOf(ConnectError)
		return err as ConnectError
	}
	throw new Error('it did not fail')
}

describe('upload', () => {
	it('sends the bytes with the page\'s headers, and answers the server\'s digest with the file\'s own name and type', async () => {
		const f = fake(() => answer(201, uploaded))
		let asked = 0
		const c = new AssetClient({
			baseUrl: 'http://localhost:8080/',
			fetch: f.fetch,
			headers: () => {
				asked++
				return { authorization: 'Bearer t', 'content-type': 'text/plain' }
			},
		})

		const file = new File(['hello'], 'hello.txt', { type: 'text/plain' })
		const a = await c.upload(file)

		expect(f.sent).toHaveLength(1)
		expect(f.sent[0]?.url).toBe('http://localhost:8080/assets/')
		expect(f.sent[0]?.method).toBe('POST')
		expect(f.sent[0]?.body).toBe(file)
		// The page's credential, and the one type the server takes, whatever
		// the page said.
		expect(f.sent[0]?.headers).toEqual({ authorization: 'Bearer t', 'content-type': 'application/octet-stream' })
		expect(asked).toBe(1)

		expect(a.body.case).toBe('ref')
		expect(a.body.case === 'ref' && a.body.value.digest).toBe(digest)
		expect(a.body.case === 'ref' && a.body.value.size).toBe(5n)
		expect(a.name).toBe('hello.txt')
		expect(a.mediaType).toBe('text/plain')
	})

	it('names the tenant it is for, by identifier or bytes', async () => {
		const f = fake(() => answer(200, uploaded))
		const c = new AssetClient({ baseUrl: 'http://h', fetch: f.fetch, path: '/files/' })
		const t = newId(1)

		const a = await c.upload(new Uint8Array([1, 2, 3]), { tenant: t.bytes, name: 'n', mediaType: 'application/x-thing' })
		await c.upload(new Uint8Array([1]), { tenant: t.toString() })

		expect(f.sent.map((s) => s.url)).toEqual([`http://h/files/${t.toString()}`, `http://h/files/${t.toString()}`])
		expect(a.name).toBe('n')
		expect(a.mediaType).toBe('application/x-thing')
	})

	it('refuses an answer that is not a file', async () => {
		const c = new AssetClient({ baseUrl: 'http://h', fetch: fake(() => answer(201, '{"ref":{}}')).fetch })
		expect((await caught(c.upload(new Uint8Array([1])))).code).toBe(Code.Internal)
	})
})

describe('the fetch', () => {
	/** unbound is a fetch that refuses to be called as a method, as a browser's does. */
	function unbound(calls: { n: number }): Fetch {
		return function (this: unknown, _url: string) {
			if (this !== undefined && this !== globalThis) throw new TypeError('Illegal invocation')
			calls.n++
			return Promise.resolve(answer(201, uploaded))
		} as Fetch
	}

	it('given is called unbound', async () => {
		const calls = { n: 0 }
		const c = new AssetClient({ baseUrl: 'http://h', fetch: unbound(calls) })
		await c.upload(new Uint8Array([1]))
		expect(calls.n).toBe(1)
	})

	it('of the platform is called unbound', async () => {
		const calls = { n: 0 }
		const g = globalThis as { fetch?: unknown }
		const was = g.fetch
		g.fetch = unbound(calls)
		try {
			const c = new AssetClient({ baseUrl: 'http://h' })
			await c.upload(new Uint8Array([1]))
		} finally {
			g.fetch = was
		}
		expect(calls.n).toBe(1)
	})
})

describe('a refusal', () => {
	it('is the code and the details the server refused with, which pderr reads', async () => {
		const bad = create(BadRequestSchema, { fieldViolations: [{ field: 'manual.name', description: 'not a name' }] })
		const body = JSON.stringify({
			code: 'invalid_argument',
			message: 'manual.name: not a name',
			// Unpadded, as the server writes it.
			details: [{ type: 'google.rpc.BadRequest', value: base64Encode(toBinary(BadRequestSchema, bad), 'std_raw') }],
		})
		const c = new AssetClient({ baseUrl: 'http://h', fetch: fake(() => answer(400, body)).fetch })

		const err = await caught(c.upload(new Uint8Array([1])))
		expect(err.code).toBe(Code.InvalidArgument)
		expect(err.rawMessage).toBe('manual.name: not a name')
		expect(violations(err)).toEqual([{ field: 'manual.name', why: 'not a name' }])
	})

	it('of every code is read as that code', async () => {
		const names: [string, Code][] = [
			['canceled', Code.Canceled],
			['unknown', Code.Unknown],
			['invalid_argument', Code.InvalidArgument],
			['deadline_exceeded', Code.DeadlineExceeded],
			['not_found', Code.NotFound],
			['already_exists', Code.AlreadyExists],
			['permission_denied', Code.PermissionDenied],
			['resource_exhausted', Code.ResourceExhausted],
			['failed_precondition', Code.FailedPrecondition],
			['aborted', Code.Aborted],
			['out_of_range', Code.OutOfRange],
			['unimplemented', Code.Unimplemented],
			['internal', Code.Internal],
			['unavailable', Code.Unavailable],
			['data_loss', Code.DataLoss],
			['unauthenticated', Code.Unauthenticated],
		]
		for (const [name, code] of names) {
			const c = new AssetClient({ baseUrl: 'http://h', fetch: fake(() => answer(418, JSON.stringify({ code: name, message: name }))).fetch })
			expect((await caught(c.upload(new Uint8Array([1])))).code, name).toBe(code)
		}
	})

	it('that is not the server\'s is the code its status means', async () => {
		for (const [status, code] of [
			[413, Code.ResourceExhausted],
			[502, Code.Unavailable],
			[404, Code.Unimplemented],
			[401, Code.Unauthenticated],
			[418, Code.Unknown],
		] as const) {
			const c = new AssetClient({ baseUrl: 'http://h', fetch: fake(() => answer(status, '<html>nginx says no</html>\nmore', 'text/html')).fetch })
			const err = await caught(c.upload(new Uint8Array([1])))
			expect(err.code, String(status)).toBe(code)
			expect(err.rawMessage).toContain('nginx says no')
		}

		// JSON that is not a status is the same.
		const c = new AssetClient({ baseUrl: 'http://h', fetch: fake(() => answer(503, '{"error":"down"}')).fetch })
		expect((await caught(c.upload(new Uint8Array([1])))).code).toBe(Code.Unavailable)
	})

	it('of no answer at all is unavailable', async () => {
		const c = new AssetClient({
			baseUrl: 'http://h',
			fetch: async () => {
				throw new TypeError('Failed to fetch')
			},
		})
		const err = await caught(c.upload(new Uint8Array([1])))
		expect(err.code).toBe(Code.Unavailable)
		expect(err.cause).toBeInstanceOf(TypeError)
	})
})

describe('an abort', () => {
	it('stops an upload under way, which is then canceled', async () => {
		const ac = new AbortController()
		let started: () => void = () => {}
		const going = new Promise<void>((ok) => (started = ok))

		const c = new AssetClient({
			baseUrl: 'http://h',
			// As fetch does: the signal it was given ends it.
			fetch: (_url, init) =>
				new Promise((_ok, no) => {
					const signal = init?.signal as { addEventListener(t: string, f: () => void): void; reason: unknown }
					signal.addEventListener('abort', () => no(signal.reason))
					started()
				}),
		})

		const p = c.upload(new Uint8Array(1 << 20), { signal: ac.signal })
		await going
		ac.abort()

		expect((await caught(p)).code).toBe(Code.Canceled)
	})
})

describe('download', () => {
	it('answers an embedded file without a request, typed as the row says', async () => {
		const f = fake(() => answer(500, ''))
		const c = new AssetClient({ fetch: f.fetch })
		const a = create(AssetSchema, { body: { case: 'embedded', value: new TextEncoder().encode('small') }, mediaType: 'text/plain' })

		const b = await c.download(a)
		expect(f.sent).toHaveLength(0)
		expect(b.type).toBe('text/plain')
		expect(new Uint8Array(await b.arrayBuffer())).toEqual(new TextEncoder().encode('small'))
	})

	it('fetches a ref by its URL on the address, typed as the row says', async () => {
		const f = fake(() => answer(200, 'the bytes', 'application/octet-stream'))
		const c = new AssetClient({ baseUrl: 'http://h/acme', fetch: f.fetch, headers: { authorization: 'Bearer t' } })
		const a = create(AssetSchema, { body: { case: 'ref', value: { digest, url: `/assets/t/${digest}` } }, mediaType: 'image/png' })

		const b = await c.download(a)
		expect(f.sent[0]?.url).toBe(`http://h/acme/assets/t/${digest}`)
		expect(f.sent[0]?.method).toBe('GET')
		expect(f.sent[0]?.headers).toEqual({ authorization: 'Bearer t' })
		expect(b.type).toBe('image/png')
		expect(b.size).toBe('the bytes'.length)
		expect(c.url(a)).toBe(`http://h/acme/assets/t/${digest}`)
	})

	it('follows no URL that is not a path on the server', async () => {
		const f = fake(() => answer(200, 'theirs'))
		const c = new AssetClient({ baseUrl: 'http://h', fetch: f.fetch })
		for (const url of ['https://elsewhere.example/x', '//elsewhere.example/x', 'assets/x', '/assets/x?y']) {
			const a = create(AssetSchema, { body: { case: 'ref', value: { digest, url } } })
			expect((await caught(c.download(a))).code, url).toBe(Code.InvalidArgument)
			expect(() => c.url(a)).toThrow(ConnectError)
		}
		expect(f.sent).toHaveLength(0)

		// And an upload's answer, which no row has claimed, has none.
		const unclaimed = create(AssetSchema, { body: { case: 'ref', value: { digest } } })
		expect((await caught(c.download(unclaimed))).code).toBe(Code.FailedPrecondition)
	})
})

describe('with no address -- the sandbox', () => {
	it('refuses an upload and the download of a ref, saying why, and asks nothing', async () => {
		const f = fake(() => answer(201, uploaded))
		const c = new AssetClient({ fetch: f.fetch })

		const up = await caught(c.upload(new Uint8Array([1])))
		expect(up.code).toBe(Code.Unimplemented)
		expect(up.rawMessage).toContain('embed')

		const a = create(AssetSchema, { body: { case: 'ref', value: { digest, url: `/assets/t/${digest}` } } })
		expect((await caught(c.download(a))).code).toBe(Code.Unimplemented)
		expect(f.sent).toHaveLength(0)
	})
})

describe('embed', () => {
	it('carries the bytes, with a File\'s name and type', async () => {
		const a = await embed(new File(['tiny'], 'tiny.txt', { type: 'text/plain' }))
		expect(a.body.case).toBe('embedded')
		expect(a.body.case === 'embedded' && a.body.value).toEqual(new TextEncoder().encode('tiny'))
		expect(a.name).toBe('tiny.txt')
		expect(a.mediaType).toBe('text/plain')

		const b = await embed(new Uint8Array([1, 2]), { name: 'two', mediaType: 'application/x-two' })
		expect(b.name).toBe('two')
		expect(b.mediaType).toBe('application/x-two')
	})
})
