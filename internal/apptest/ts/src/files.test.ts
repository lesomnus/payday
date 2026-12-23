/**
 * Files, from a page's client, against the actual server: uploaded over its
 * HTTP listener, written on a row by a call, read back, and downloaded.
 *
 * The client is handed what a page hands it -- the HTTP address, a `fetch`,
 * the headers -- and the server is the app's, behind its own chain, with the
 * test server's credentials: `Plain` in `authorization`, and a session cookie,
 * which Node's `fetch` sends when it is told to as a browser sends it on its
 * own.
 */

import { createGrpcTransport } from '@connectrpc/connect-node'
import { Code, ConnectError, createClient, type Client } from '@connectrpc/connect'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'

import { pdid } from '@lesomnus/payday'
import { AssetClient, embed, type HeaderSource } from '@lesomnus/payday/asset'
import { violations } from '@lesomnus/payday/pderr'
import { IDENTITY_HEADER } from '@lesomnus/payday/query'
import type { Asset } from '@lesomnus/payday/pdpb'

import { RobotService } from '../gen/app/robot_svc_pb.js'
import { HolderService } from '../gen/app/payday/holder_svc_pb.js'
import { TenantService } from '../gen/app/payday/tenant_svc_pb.js'
import { TenantDomain } from '../gen/domains.js'
import { start, type Server } from './testsrv.js'

let srv: Server
let robots: Client<typeof RobotService>
let tenant: Uint8Array

const admin = { authorization: 'Plain @acme/admin' }

beforeAll(async () => {
	srv = await start()

	const transport = createGrpcTransport({
		baseUrl: `http://${srv.addr}`,
		interceptors: [
			(next) => (req) => {
				req.header.set('authorization', admin.authorization)
				return next(req)
			},
		],
	})
	robots = createClient(RobotService, transport)
	tenant = (await createClient(TenantService, transport).get({ ref: { key: { case: 'alias', value: 'acme' } } })).id
}, 90_000)

afterAll(() => {
	srv?.stop()
})

/** files is the client a page makes, on the test server's HTTP address. */
function files(headers?: HeaderSource): AssetClient {
	return new AssetClient({ baseUrl: `http://${srv.http}`, ...(headers === undefined ? {} : { headers }) })
}

let n = 0

/** written is a robot of `acme` written with `manual`, read back. */
async function written(manual: Asset): Promise<Asset> {
	const made = await robots.add({ tenant: { key: { case: 'id', value: tenant } }, alias: `files-${n++}`, manual })
	const got = await robots.get({ ref: { key: { case: 'id', value: made.id } } })
	expect(got.manual).toBeDefined()

	return got.manual as Asset
}

/** bytesOf is a download, whole. */
async function bytesOf(b: Blob): Promise<Uint8Array> {
	return new Uint8Array(await b.arrayBuffer())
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

describe('a file from a page', () => {
	it('goes up, is written on a row, is read back and comes down the same', async () => {
		const c = files(admin)
		const content = new TextEncoder().encode('how to keep a robot, from a page')

		const up = await c.upload(new File([content], 'manual.txt', { type: 'text/plain' }))
		expect(up.body.case).toBe('ref')
		expect(up.name).toBe('manual.txt')
		expect(up.mediaType).toBe('text/plain')

		const row = await written(up)
		expect(row.body.case).toBe('ref')
		expect(row.body.case === 'ref' && row.body.value.digest).toBe(up.body.case === 'ref' && up.body.value.digest)
		expect(row.body.case === 'ref' && row.body.value.size).toBe(BigInt(content.length))
		expect(row.name).toBe('manual.txt')
		expect(row.mediaType).toBe('text/plain')
		expect(c.url(row)).toBe(`http://${srv.http}${row.body.case === 'ref' ? row.body.value.url : ''}`)

		// A Blob of the page's own platform, typed as the row says, which is
		// what `URL.createObjectURL` is handed.
		const got: Blob = await c.download(row)
		expect(got.type).toBe('text/plain')
		expect(await bytesOf(got)).toEqual(content)
	})

	it('written inside the call is read back as a file the server holds', async () => {
		const c = files(admin)
		const content = new TextEncoder().encode('small enough for the call')

		const row = await written(await embed(new File([content], 'note.txt', { type: 'text/plain' })))
		expect(row.body.case).toBe('ref')
		expect(row.name).toBe('note.txt')
		expect(await bytesOf(await c.download(row))).toEqual(content)
	})

	it('goes up and comes down by a session cookie, held to the store it is for', async () => {
		const holders = createClient(
			HolderService,
			createGrpcTransport({
				baseUrl: `http://${srv.addr}`,
				interceptors: [
					(next) => (req) => {
						req.header.set('authorization', admin.authorization)
						return next(req)
					},
				],
			}),
		)
		const me = await holders.get({ ref: { key: { case: 'slug', value: { alias: 'admin', tenant: { key: { case: 'alias', value: 'acme' } } } } } })

		const res = await fetch(`http://${srv.http}/session`, {
			method: 'POST',
			headers: { 'content-type': 'application/json' },
			body: JSON.stringify({ Id: pdid.from(me.id).toString() }),
		})
		expect(res.status).toBe(204)
		const cookie = res.headers.getSetCookie()[0]?.split(';')[0] ?? ''
		expect(cookie).not.toBe('')
		const { identity } = (await (await fetch(`http://${srv.http}/session`, { headers: { cookie } })).json()) as { identity: string }

		// The cookie, and the identity of the store the page holds, as the
		// query layer says it on a call.
		const c = files(() => ({ cookie, [IDENTITY_HEADER]: identity }))
		const content = new TextEncoder().encode('by cookie')
		const row = await written(await c.upload(new File([content], 'cookie.txt')))
		expect(await bytesOf(await c.download(row))).toEqual(content)

		// A page holding somebody else's store is refused as its call would
		// be: the cookie is good, and is not that store's.
		const other = files(() => ({ cookie, [IDENTITY_HEADER]: 'somebody-else' }))
		expect((await caught(other.upload(new File([content], 'x')))).code).toBe(Code.Unauthenticated)
		expect((await caught(other.download(row))).code).toBe(Code.Unauthenticated)
	})
})

describe('a refusal of a file is a ConnectError', () => {
	it('of no credential', async () => {
		const c = files()
		expect((await caught(c.upload(new Uint8Array([1])))).code).toBe(Code.Unauthenticated)

		const row = await written(await files(admin).upload(new Uint8Array([2])))
		expect((await caught(c.download(row))).code).toBe(Code.Unauthenticated)
	})

	it('of more than the server takes, 413', async () => {
		const err = await caught(files(admin).upload(new Uint8Array((1 << 20) + 1)))
		expect(err.code).toBe(Code.ResourceExhausted)
	})

	it('of a file that is not there, whichever tenant the URL names', async () => {
		const row = await written(await files(admin).upload(new Uint8Array([3])))
		if (row.body.case !== 'ref') throw new Error('the row holds no ref')
		const missing = 'sha256:' + '0'.repeat(64)
		const here = { ...row, body: { case: 'ref' as const, value: { ...row.body.value, url: row.body.value.url.replace(/sha256:[0-9a-f]{64}$/, missing) } } }
		const elsewhere = { ...row, body: { case: 'ref' as const, value: { ...row.body.value, url: `/files/${pdid.newId(TenantDomain).toString()}/${missing}` } } }

		const a = await caught(files(admin).download(here))
		const b = await caught(files(admin).download(elsewhere))
		expect(a.code).toBe(Code.NotFound)
		expect(b.code).toBe(Code.NotFound)
		expect(b.rawMessage).toBe(a.rawMessage)
	})

	it('for another tenant, which the server takes no file for from this caller', async () => {
		const err = await caught(files(admin).upload(new Uint8Array([5]), { tenant: pdid.newId(TenantDomain).bytes }))
		expect(err.code).toBe(Code.NotFound)
	})

	it('whose fields pderr reads, from the write the upload was for', async () => {
		const up = await files(admin).upload(new Uint8Array([4]), { name: 'a/b' })
		const err = await caught(written(up))
		expect(err.code).toBe(Code.InvalidArgument)
		expect(violations(err).map((v) => v.field)).toEqual(['manual.name'])
	})
})

describe('an upload', () => {
	it('is stopped by its signal, and is then canceled', async () => {
		const ac = new AbortController()
		const going = files(admin).upload(new Uint8Array(900 << 10), { signal: ac.signal })
		ac.abort()

		expect((await caught(going)).code).toBe(Code.Canceled)
	})
})
