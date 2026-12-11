/**
 * The file client against a `fetch` made by hand: what it sends, and what it
 * makes of every answer it can be given. `internal/apptest/ts` has it against
 * the server.
 */

import { create, toBinary } from '@bufbuild/protobuf'
import { base64Encode } from '@bufbuild/protobuf/wire'
import { Code, ConnectError } from '@connectrpc/connect'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { AssetSchema } from '../../gen/payday/asset_pb.js'
import { BadRequestSchema } from '../../gen/google/rpc/error_details_pb.js'
import { violations } from '../pderr/index.js'
import { newId } from '../pdid/index.js'
import { AssetClient, embed, type BlobLike, type Fetch, type ResponseLike, type SignalLike } from './index.js'

declare const Blob: new (parts: readonly (BlobLike | Uint8Array | string)[], options?: { type?: string }) => BlobLike
declare const File: new (parts: readonly (BlobLike | Uint8Array | string)[], name: string, options?: { type?: string }) => BlobLike & { readonly name: string }
declare const AbortController: new () => { readonly signal: SignalLike; abort(reason?: unknown): void }
declare const TextEncoder: new () => { encode(v: string): Uint8Array }
declare const URL: { createObjectURL(b: BlobLike): string; revokeObjectURL(u: string): void }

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

/** hello is the SHA-256 of "hello", as a digest. */
const hello = 'sha256:2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824'

/**
 * server is a server that signs no upload: an ask is answered with its own
 * upload path, the one asked at, and the bytes with `bytes`.
 */
function server(bytes: (s: Sent) => ResponseLike = () => answer(201, uploaded)): (s: Sent) => ResponseLike {
	return (s) => {
		if (s.headers['content-type'] === 'application/json') {
			return answer(200, JSON.stringify({ upload: { method: 'POST', url: s.url.replace(/^https?:\/\/[^/]+/, '') } }))
		}
		return bytes(s)
	}
}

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
	it('asks with the digest, sends the bytes with the page\'s headers, and answers the server\'s digest with the file\'s own name and type', async () => {
		const f = fake(server())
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

		expect(f.sent).toHaveLength(2)
		expect(f.sent[0]?.url).toBe('http://localhost:8080/assets/')
		expect(f.sent[0]?.method).toBe('POST')
		expect(JSON.parse(f.sent[0]?.body as string)).toEqual({ ref: { digest: hello, size: '5' } })
		expect(f.sent[0]?.headers).toEqual({ authorization: 'Bearer t', 'content-type': 'application/json' })
		expect(f.sent[1]?.url).toBe('http://localhost:8080/assets/')
		expect(f.sent[1]?.method).toBe('POST')
		expect(f.sent[1]?.body).toBe(file)
		// The page's credential, and the one type the server takes, whatever
		// the page said.
		expect(f.sent[1]?.headers).toEqual({ authorization: 'Bearer t', 'content-type': 'application/octet-stream' })
		expect(asked).toBe(2)

		expect(a.body.case).toBe('ref')
		expect(a.body.case === 'ref' && a.body.value.digest).toBe(digest)
		expect(a.body.case === 'ref' && a.body.value.size).toBe(5n)
		expect(a.name).toBe('hello.txt')
		expect(a.mediaType).toBe('text/plain')
	})

	it('names the tenant it is for, by identifier or bytes', async () => {
		const f = fake(server(() => answer(200, uploaded)))
		const c = new AssetClient({ baseUrl: 'http://h', fetch: f.fetch, path: '/files/' })
		const t = newId(1)

		const a = await c.upload(new Uint8Array([1, 2, 3]), { tenant: t.bytes, name: 'n', mediaType: 'application/x-thing' })
		await c.upload(new Uint8Array([1]), { tenant: t.toString() })

		expect(f.sent.map((s) => s.url)).toEqual(Array(4).fill(`http://h/files/${t.toString()}`))
		expect(a.name).toBe('n')
		expect(a.mediaType).toBe('application/x-thing')
	})

	it('refuses an answer that is not a file', async () => {
		const c = new AssetClient({ baseUrl: 'http://h', fetch: fake(server(() => answer(201, '{"ref":{}}'))).fetch })
		expect((await caught(c.upload(new Uint8Array([1])))).code).toBe(Code.Internal)

		for (const body of ['{}', '{"asset":{},"upload":{}}', '{"upload":{"url":"/assets/"}}', 'nope']) {
			const c = new AssetClient({ baseUrl: 'http://h', fetch: fake(() => answer(200, body)).fetch })
			expect((await caught(c.upload(new Uint8Array([1])))).code, body).toBe(Code.Internal)
		}
	})

	it('sends nothing for a file the server holds', async () => {
		const f = fake(() => answer(200, JSON.stringify({ asset: { ref: { digest: hello, size: '5' } } })))
		const c = new AssetClient({ baseUrl: 'http://h', fetch: f.fetch })

		const a = await c.upload(new File(['hello'], 'hello.txt', { type: 'text/plain' }))
		expect(f.sent).toHaveLength(1)
		expect(a.body.case === 'ref' && a.body.value.digest).toBe(hello)
		expect(a.body.case === 'ref' && a.body.value.size).toBe(5n)
		expect(a.name).toBe('hello.txt')

		// And one that answers with another file is not believed.
		const other = new AssetClient({ baseUrl: 'http://h', fetch: fake(() => answer(200, JSON.stringify({ asset: { ref: { digest, size: '5' } } }))).fetch })
		expect((await caught(other.upload(new File(['hello'], 'hello.txt')))).code).toBe(Code.Internal)
	})

	it('sends the bytes to a server before the ask, which refuses it as a body it does not take', async () => {
		const f = fake((s) =>
			s.headers['content-type'] === 'application/json'
				? answer(415, JSON.stringify({ code: 'invalid_argument', message: '/assets/ takes a body of application/octet-stream' }))
				: answer(201, uploaded),
		)
		const c = new AssetClient({ baseUrl: 'http://h', fetch: f.fetch })
		const file = new File(['hello'], 'hello.txt')

		const a = await c.upload(file)
		expect(f.sent.map((s) => s.headers['content-type'])).toEqual(['application/json', 'application/octet-stream'])
		expect(f.sent[1]?.body).toBe(file)
		expect(a.body.case === 'ref' && a.body.value.digest).toBe(digest)
	})

	it('sends the bytes to a bucket with what the server said, and nothing of the page\'s', async () => {
		const signed = {
			method: 'PUT',
			url: 'https://bucket.example/blob/sha256:2cf2?X-Amz-Signature=secret',
			headers: { 'content-length': '5', 'content-type': 'application/octet-stream', 'if-none-match': '*', 'x-amz-checksum-sha256': 'LPJNul+wow4m6DsqxbninhsWHlwfp0JecwQzYpOLmCQ=' },
			expires: '2026-12-11T10:05:00Z',
		}
		const page = fake(() => answer(200, JSON.stringify({ upload: signed })))
		for (const status of [200, 412]) {
			const bucket: { url: string; init: Record<string, unknown> }[] = []
			const c = new AssetClient({
				baseUrl: 'http://h',
				fetch: page.fetch,
				headers: { authorization: 'Bearer t', 'payday-identity': 'store-1' },
				directFetch: async (url, init) => {
					bucket.push({ url, init })
					return answer(status, '')
				},
			})
			const file = new File(['hello'], 'hello.txt', { type: 'text/plain' })

			const a = await c.upload(file)
			expect(a.body.case === 'ref' && a.body.value.digest, String(status)).toBe(hello)
			expect(a.body.case === 'ref' && a.body.value.size).toBe(5n)
			expect(a.name).toBe('hello.txt')
			expect(bucket).toHaveLength(1)
			expect(bucket[0]?.url).toBe(signed.url)
			expect(bucket[0]?.init).toEqual({
				method: 'PUT',
				// Exactly what was signed, but the length, which is the body's.
				headers: { 'content-type': 'application/octet-stream', 'if-none-match': '*', 'x-amz-checksum-sha256': signed.headers['x-amz-checksum-sha256'] },
				body: file,
				signal: undefined,
				credentials: 'omit',
			})
		}

		const refused = new AssetClient({ baseUrl: 'http://h', fetch: page.fetch, directFetch: async () => answer(403, '<Error/>', 'application/xml') })
		const err = await caught(refused.upload(new File(['hello'], 'hello.txt')))
		expect(err.code).toBe(Code.PermissionDenied)
		expect(err.rawMessage).not.toContain('secret')

		let sent = 0
		const longer = new AssetClient({
			baseUrl: 'http://h',
			fetch: page.fetch,
			directFetch: async () => {
				sent++
				return answer(200, '')
			},
		})
		expect((await caught(longer.upload(new File(['hello!'], 'h')))).code).toBe(Code.Internal)
		expect(sent).toBe(0)
	})
})

describe('the hash', () => {
	/** digestOf is what an upload of `body` asks with. */
	async function digestOf(body: BlobLike | Uint8Array): Promise<string> {
		let said = ''
		const c = new AssetClient({
			baseUrl: 'http://h',
			fetch: async (_url, init) => {
				said = (JSON.parse(init.body) as { ref: { digest: string } }).ref.digest
				return answer(200, JSON.stringify({ asset: { ref: { digest: said } } }))
			},
		})
		await c.upload(body)
		return said
	}

	it('is SHA-256', async () => {
		const enc = new TextEncoder()
		expect(await digestOf(new Uint8Array())).toBe('sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855')
		expect(await digestOf(enc.encode('abc'))).toBe('sha256:ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad')
		expect(await digestOf(enc.encode('abcdbcdecdefdefgefghfghighijhijkijkljklmklmnlmnomnopnopq'))).toBe(
			'sha256:248d6a61d20638b8e5c026930c3e6039a33ce45964ff2167f6ecedd419db06c1',
		)
		expect(await digestOf(new Blob([enc.encode('a'.repeat(1_000_000))]))).toBe('sha256:cdc76e5c9914fb9281a1c7e284d73e67f1809a48a497200e046d39ccc7112cd0')
	})

	it('of a file read in slices is that of its bytes whole', async () => {
		// Past one slice of 4 MiB, and not a multiple of a block.
		const bytes = new Uint8Array((4 << 20) + 1001)
		for (let i = 0; i < bytes.length; i++) bytes[i] = (i * 31 + (i >> 9)) & 0xff
		const whole = await digestOf(bytes)
		expect(await digestOf(new Blob([bytes]))).toBe(whole)

		for (const n of [55, 56, 63, 64, 65, 119, 120, 128]) {
			expect(await digestOf(new Blob([bytes.subarray(0, n)])), String(n)).toBe(await digestOf(bytes.slice(0, n)))
		}
	})
})

describe('the fetch', () => {
	/** unbound is a fetch that refuses to be called as a method, as a browser's does. */
	function unbound(calls: { n: number }): Fetch {
		return function (this: unknown, _url: string, init?: { headers: Record<string, string> }) {
			if (this !== undefined && this !== globalThis) throw new TypeError('Illegal invocation')
			calls.n++
			return Promise.resolve(init?.headers['content-type'] === 'application/json' ? answer(415, '') : answer(201, uploaded))
		} as Fetch
	}

	it('given is called unbound', async () => {
		const calls = { n: 0 }
		const c = new AssetClient({ baseUrl: 'http://h', fetch: unbound(calls) })
		await c.upload(new Uint8Array([1]))
		expect(calls.n).toBe(2)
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
		expect(calls.n).toBe(2)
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
		// Asking where the file is, which a server that keeps it answers
		// with the bytes.
		expect(f.sent[0]?.headers).toEqual({ authorization: 'Bearer t', accept: 'application/json' })
		expect(b.type).toBe('image/png')
		expect(b.size).toBe('the bytes'.length)
		expect(c.url(a)).toBe(`http://h/acme/assets/t/${digest}`)
	})

	it('fetches from where the server says, with nothing of the page\'s', async () => {
		const at = 'https://bucket.example/blob/x?X-Amz-Signature=secret'
		const f = fake(() => answer(200, JSON.stringify({ url: at, expires: '2026-12-11T10:05:00Z' })))
		const bucket: { url: string; init: Record<string, unknown> }[] = []
		const c = new AssetClient({
			baseUrl: 'http://h',
			fetch: f.fetch,
			headers: { authorization: 'Bearer t', 'payday-identity': 'store-1' },
			directFetch: async (url, init) => {
				bucket.push({ url, init })
				return answer(200, 'from the bucket', 'binary/octet-stream')
			},
		})
		const a = create(AssetSchema, { body: { case: 'ref', value: { digest, url: `/assets/t/${digest}` } }, mediaType: 'image/png' })

		const b = await c.download(a)
		expect(f.sent).toHaveLength(1)
		expect(bucket).toEqual([{ url: at, init: { method: 'GET', signal: undefined, credentials: 'omit' } }])
		expect(b.type).toBe('image/png')
		expect(b.size).toBe('from the bucket'.length)

		const refused = new AssetClient({ baseUrl: 'http://h', fetch: f.fetch, directFetch: async () => answer(403, '<Error/>', 'application/xml') })
		const err = await caught(refused.download(a))
		expect(err.code).toBe(Code.PermissionDenied)
		expect(err.rawMessage).not.toContain('secret')

		for (const body of ['{}', '{"url":"/assets/elsewhere"}', '{"url":"file:///etc/passwd"}']) {
			const c = new AssetClient({ baseUrl: 'http://h', fetch: fake(() => answer(200, body)).fetch, directFetch: async () => answer(200, 'x') })
			expect((await caught(c.download(a))).code, body).toBe(Code.Internal)
		}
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
		expect(up.rawMessage).toContain('box.assets')

		const a = create(AssetSchema, { body: { case: 'ref', value: { digest, url: `/assets/t/${digest}` } } })
		expect((await caught(c.download(a))).code).toBe(Code.Unimplemented)
		expect(f.sent).toHaveLength(0)
	})
})

describe('src', () => {
	/**
	 * made are the `blob:` URLs made while a test runs, with the `Blob` each
	 * names, and revoked the ones let go: the platform's own are replaced, so
	 * that a test reads what it was asked to make.
	 */
	let made: { url: string; blob: BlobLike }[] = []
	let revoked: string[] = []
	const platform = () => {
		made = []
		revoked = []
		vi.spyOn(URL, 'createObjectURL').mockImplementation((blob) => {
			const url = `blob:http://page/${made.length}`
			made.push({ url, blob })
			return url
		})
		vi.spyOn(URL, 'revokeObjectURL').mockImplementation((url) => void revoked.push(url))
	}
	afterEach(() => void vi.restoreAllMocks())

	const png = create(AssetSchema, { body: { case: 'ref', value: { digest, url: `/assets/t/${digest}` } }, mediaType: 'image/png' })

	it('against a server is the file\'s URL, and fetches nothing', async () => {
		platform()
		const f = fake(() => answer(200, 'the bytes', 'application/octet-stream'))
		const c = new AssetClient({ baseUrl: 'http://h/acme', fetch: f.fetch, directFetch: f.fetch, headers: { authorization: 'Bearer t' } })

		const s = await c.src(png)
		expect(s.url).toBe(`http://h/acme/assets/t/${digest}`)
		expect(s.digest).toBe(digest)
		s.revoke()
		s.revoke()
		expect(f.sent).toHaveLength(0)
		expect(made).toHaveLength(0)
		expect(revoked).toHaveLength(0)
	})

	it('under the sandbox is a blob: URL of the bytes, which revoke lets go once', async () => {
		platform()
		const f = fake(() => answer(200, 'the bytes', 'application/octet-stream'))
		const c = new AssetClient({ baseUrl: 'payday-sandbox:', fetch: f.fetch, inPage: true })

		const s = await c.src(png)
		expect(f.sent.map((v) => `${v.method} ${v.url}`)).toEqual([`GET payday-sandbox:/assets/t/${digest}`])
		expect(s.url).toBe('blob:http://page/0')
		expect(s.digest).toBe(digest)
		expect(made[0]?.blob.type).toBe('image/png')
		expect(made[0]?.blob.size).toBe('the bytes'.length)

		expect(revoked).toEqual([])
		s.revoke()
		s.revoke()
		expect(revoked).toEqual(['blob:http://page/0'])
	})

	it('against a server is a blob: URL when it is asked for one, for a download a header admits', async () => {
		platform()
		const f = fake(() => answer(200, 'the bytes', 'application/octet-stream'))
		const c = new AssetClient({ baseUrl: 'http://h', fetch: f.fetch, headers: { authorization: 'Bearer t' } })

		const s = await c.src(png, { blob: true })
		expect(f.sent[0]?.headers.authorization).toBe('Bearer t')
		expect(s.url).toBe('blob:http://page/0')
		s.revoke()
		expect(revoked).toEqual([s.url])
	})

	it('against a server is a blob: URL by default on a client made so, and a call says otherwise', async () => {
		platform()
		const f = fake(() => answer(200, 'the bytes', 'application/octet-stream'))
		const c = new AssetClient({ baseUrl: 'http://h', fetch: f.fetch, headers: { authorization: 'Bearer t' }, blobSrc: true })

		const s = await c.src(png)
		expect(s.url).toBe('blob:http://page/0')
		expect(f.sent).toHaveLength(1)

		const plain = await c.src(png, { blob: false })
		expect(plain.url).toBe(`http://h/assets/t/${digest}`)
		expect(f.sent).toHaveLength(1)
		expect(made).toHaveLength(1)
	})

	it('under the sandbox is a blob: URL whatever a call says', async () => {
		platform()
		const f = fake(() => answer(200, 'the bytes', 'application/octet-stream'))
		const c = new AssetClient({ baseUrl: 'payday-sandbox:', fetch: f.fetch, inPage: true })

		expect((await c.src(png, { blob: false })).url).toBe('blob:http://page/0')
	})

	it('types a blob: URL by the row only for a raster image', async () => {
		platform()
		const f = fake(() => answer(200, '<svg onload="alert(1)"/>', 'application/octet-stream'))
		const c = new AssetClient({ baseUrl: 'payday-sandbox:', fetch: f.fetch, inPage: true })

		const types: Record<string, string> = {
			'image/png': 'image/png',
			'image/jpeg': 'image/jpeg',
			'image/gif': 'image/gif',
			'image/webp': 'image/webp',
			'image/avif': 'image/avif',
			'Image/PNG; foo=bar': 'image/png',
			'image/svg+xml': 'application/octet-stream',
			'text/html': 'application/octet-stream',
			'text/plain': 'application/octet-stream',
			'application/xhtml+xml': 'application/octet-stream',
			'application/pdf': 'application/octet-stream',
			'video/mp4': 'application/octet-stream',
			'': 'application/octet-stream',
		}
		for (const [mediaType, want] of Object.entries(types)) {
			const s = await c.src(create(AssetSchema, { body: png.body, mediaType }))
			expect(made.at(-1)?.blob.type, mediaType).toBe(want)
			s.revoke()
		}

		// And an embedded one, from its own bytes.
		const e = create(AssetSchema, { body: { case: 'embedded', value: new TextEncoder().encode('<svg/>') }, mediaType: 'image/svg+xml' })
		await c.src(e)
		expect(made.at(-1)?.blob.type).toBe('application/octet-stream')
	})

	it('of an embedded file is a blob: URL of its bytes, without a request, against a server too', async () => {
		platform()
		const f = fake(() => answer(500, ''))
		const c = new AssetClient({ baseUrl: 'http://h', fetch: f.fetch })
		const a = create(AssetSchema, { body: { case: 'embedded', value: new TextEncoder().encode('hello') }, mediaType: 'image/png' })

		const s = await c.src(a)
		expect(f.sent).toHaveLength(0)
		expect(s.url).toBe('blob:http://page/0')
		expect(s.digest).toBe(hello)
		expect(new Uint8Array(await made[0]!.blob.arrayBuffer())).toEqual(new TextEncoder().encode('hello'))
	})

	it('called twice is two URLs, each the caller\'s to revoke', async () => {
		platform()
		const c = new AssetClient({ baseUrl: 'payday-sandbox:', fetch: fake(() => answer(200, 'x', 'application/octet-stream')).fetch, inPage: true })

		const one = await c.src(png)
		const two = await c.src(png)
		expect(one.url).not.toBe(two.url)
		one.revoke()
		expect(revoked).toEqual([one.url])
		two.revoke()
		expect(revoked).toEqual([one.url, two.url])
	})

	it('is refused for a file with no URL, as a download is', async () => {
		platform()
		const f = fake(() => answer(200, 'x'))
		for (const inPage of [false, true]) {
			const c = new AssetClient({ baseUrl: 'http://h', fetch: f.fetch, inPage })
			expect((await caught(c.src(create(AssetSchema, { body: { case: 'ref', value: { digest } } })))).code).toBe(Code.FailedPrecondition)
			expect((await caught(c.src(create(AssetSchema)))).code).toBe(Code.FailedPrecondition)
			expect((await caught(c.src(create(AssetSchema, { body: { case: 'ref', value: { digest, url: 'https://elsewhere/x' } } })))).code).toBe(Code.InvalidArgument)
		}
		expect(f.sent).toHaveLength(0)
		expect(made).toHaveLength(0)
	})

	it('stopped is canceled, and makes no URL', async () => {
		platform()

		// Before it began.
		const before = new AbortController()
		before.abort()
		const f = fake(() => answer(200, 'x', 'application/octet-stream'))
		for (const inPage of [false, true]) {
			const c = new AssetClient({ baseUrl: 'http://h', fetch: f.fetch, inPage })
			expect((await caught(c.src(png, { signal: before.signal }))).code).toBe(Code.Canceled)
		}
		expect(f.sent).toHaveLength(0)

		// While the bytes are on their way.
		const during = new AbortController()
		let started: () => void = () => {}
		const going = new Promise<void>((ok) => (started = ok))
		const c = new AssetClient({
			baseUrl: 'payday-sandbox:',
			inPage: true,
			fetch: (_url, init) =>
				new Promise((_ok, no) => {
					const signal = init?.signal as { addEventListener(t: string, f: () => void): void; reason: unknown }
					signal.addEventListener('abort', () => no(signal.reason))
					started()
				}),
		})
		const p = c.src(png, { signal: during.signal })
		await going
		during.abort()
		expect((await caught(p)).code).toBe(Code.Canceled)

		// After they arrived, before the URL is made: none is.
		const after = new AbortController()
		const late = new AssetClient({
			baseUrl: 'payday-sandbox:',
			inPage: true,
			fetch: async () => ({
				...answer(200, 'x', 'application/octet-stream'),
				blob: async () => {
					after.abort()
					return new Blob(['x'])
				},
			}),
		})
		expect((await caught(late.src(png, { signal: after.signal }))).code).toBe(Code.Canceled)

		expect(made).toHaveLength(0)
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
