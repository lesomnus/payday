/**
 * A write made through the query layer says why, against the actual server.
 *
 * What is checked is what reaches the wire -- the transport below records the
 * headers of every call it carries -- and, once, what the server did with it:
 * the line of the trail the write left. The server is the real one on the
 * other side of the recorder, so a reason this side lets through and the
 * server refuses, or a header it cannot decode, fails here rather than in a
 * page.
 *
 * The mirror is `fake-indexeddb`, for the same reason `idb.test.ts` gives.
 */

import { create, toBinary, type MessageShape } from '@bufbuild/protobuf'
import { createGrpcTransport } from '@connectrpc/connect-node'
import { Code, ConnectError, createClient, createRouterTransport, decodeBinaryHeader, type Transport } from '@connectrpc/connect'
import { afterAll, beforeAll, beforeEach, describe, expect, it } from 'vitest'

import 'fake-indexeddb/auto'

import { pdid } from '@lesomnus/payday'
import { MAX_REASON, Queries, REASON_HEADER } from '@lesomnus/payday/query'
import { DeviceQueue, Store, key } from '@lesomnus/payday/store'
import { deleteDisk, openDisk } from '@lesomnus/payday/store/idb'

import { entities } from '../gen/entities.js'
import { RobotSchema } from '../gen/app/robot_pb.js'
import { RobotService } from '../gen/app/robot_svc_pb.js'
import { AuditService } from '../gen/app/payday/audit_svc_pb.js'
import { TenantService } from '../gen/app/payday/tenant_svc_pb.js'
import { RobotDomain } from '../gen/domains.js'
import { start, type Server } from './testsrv.js'

let srv: Server
let transport: Transport

beforeAll(async () => {
	srv = await start()

	transport = createGrpcTransport({
		baseUrl: `http://${srv.addr}`,
		interceptors: [
			(next) => (req) => {
				req.header.set('authorization', 'Plain @acme/admin')
				return next(req)
			},
		],
	})
}, 90_000)

afterAll(() => {
	srv?.stop()
})

/** Sent is one call the layer made: which method, and the headers it said. */
interface Sent {
	readonly method: string
	readonly headers: Headers
}

/** sent is every call the layer made since the test began, in order. */
let sent: Sent[] = []

/** offline is whether the network is there; lose drops the next answer once. */
let offline = false
let lose = false

/** test counts the tests begun; see [recording]. */
let test = 0

/**
 * recording is `t` with the network this file takes away, writing down what
 * each call said.
 *
 * Offline for good once the test that made it is over: a page a failed test
 * left with a write waiting would otherwise send it during the next one, and
 * its calls would be written down as that test's.
 */
function recording(t: Transport): Transport {
	const mine = test
	const gone = () => offline || mine !== test

	return {
		async unary(method, signal, timeout, header, input, context) {
			if (gone()) throw new ConnectError('offline', Code.Unavailable)

			sent.push({ method: method.name, headers: new Headers(header) })
			const res = await t.unary(method, signal, timeout, header, input, context)
			if (lose) {
				lose = false
				throw new ConnectError('the answer was lost', Code.Unavailable)
			}

			return res
		},
		stream(method, signal, timeout, header, input, context) {
			if (gone()) return Promise.reject(new ConnectError('offline', Code.Unavailable))

			sent.push({ method: method.name, headers: new Headers(header) })
			return t.stream(method, signal, timeout, header, input, context)
		},
	}
}

/** said is what one recorded call said why, decoded, or null when it said nothing. */
function said(v: Sent | undefined): string | null {
	const h = v?.headers.get(REASON_HEADER)
	if (h === null || h === undefined) return null

	return new TextDecoder('utf-8', { fatal: true }).decode(decodeBinaryHeader(h))
}

let at: { name: string; identity: string }
let n = 0

beforeEach(async () => {
	test++
	sent = []
	offline = false
	lose = false

	at = { name: 'reason', identity: `t${n++}` }
	await deleteDisk(at)
})

/** opened is one page on the store at `at`: its mirror, hydrated, and its queries. */
async function opened(): Promise<{ store: Store; queries: Queries }> {
	const store = Store.open(entities, { ...at, disk: await openDisk(entities, at) })
	await store.hydrate()

	return { store, queries: new Queries(store, recording(transport), entities) }
}

let tenant: Uint8Array | undefined

async function tenantRef(): Promise<{ key: { case: 'id'; value: Uint8Array } }> {
	if (tenant === undefined) {
		const t = await createClient(TenantService, transport).get({ ref: { key: { case: 'alias', value: 'acme' } } })
		tenant = t.id
	}

	return { key: { case: 'id', value: tenant } }
}

/** named is an alias short enough for the column and unique enough for a test. */
function named(prefix: string): string {
	return `${prefix}-${pdid.newId(RobotDomain)}`.slice(0, 24)
}

/** robot is what the server holds for one identifier, read past every layer here. */
function robot(id: Uint8Array) {
	return createClient(RobotService, transport).get({ ref: { key: { case: 'id', value: id } } })
}

/** until waits for something to become true, or gives up loudly. */
async function until(f: () => boolean, ms = 10_000): Promise<void> {
	const end = Date.now() + ms
	while (!f()) {
		if (Date.now() > end) throw new Error('it never happened')
		await new Promise((ok) => setTimeout(ok, 25))
	}
}

/**
 * Not ASCII, so a header that carried the text rather than its bytes in base64
 * -- which a browser refuses to send -- or bytes in another encoding, would not
 * read back as this.
 */
const WHY = '10월 정기 점검에서 바뀐 이름 — décommissionné'

/**
 * AT_LIMIT is exactly [MAX_REASON] bytes of UTF-8 in fewer characters than
 * that, so a limit counted in characters, or in UTF-16 code units, lets
 * through what the server refuses.
 */
const AT_LIMIT = '가'.repeat(Math.floor(MAX_REASON / 3)) + 'a'.repeat(MAX_REASON % 3)

describe('a call says why', () => {
	it('in the header, which decodes to what was said', async () => {
		const { queries } = await opened()
		const ref = await tenantRef()

		const made = await queries.call(RobotService.method.add, { tenant: ref, alias: named('c') }, { reason: WHY })
		expect(sent.map((v) => v.method)).toEqual(['Add'])
		expect(said(sent[0])).toBe(WHY)
		expect((await robot(made.id)).id).toEqual(made.id)

		// And one that says nothing sends no such header at all, rather than
		// an empty one.
		sent = []
		await queries.call(RobotService.method.add, { tenant: ref, alias: named('c') })
		expect(sent[0]?.headers.has(REASON_HEADER)).toBe(false)
	})

	it('trimmed, and nothing when there is only space', async () => {
		const { queries } = await opened()
		const ref = await tenantRef()

		// Surrounding space is not counted: this is the limit once it is gone.
		await queries.call(RobotService.method.add, { tenant: ref, alias: named('c') }, { reason: ` \n${AT_LIMIT}\t ` })
		expect(said(sent[0])).toBe(AT_LIMIT)

		sent = []
		await queries.call(RobotService.method.add, { tenant: ref, alias: named('c') }, { reason: ' \t\n ' })
		expect(sent).toHaveLength(1)
		expect(sent[0]?.headers.has(REASON_HEADER)).toBe(false)
	})

	it('on the write and not on the lists read again after it', { timeout: 30_000 }, async () => {
		const { queries } = await opened()
		const ref = await tenantRef()

		const req = { filters: [], size: 100 }
		const list = queries.get(RobotService.method.list, req, { watch: false })
		await new Promise<void>((ok) => queries.subscribe(list.key, () => ok()))
		sent = []

		await queries.call(RobotService.method.add, { tenant: ref, alias: named('c') }, { reason: WHY })
		await until(() => sent.some((v) => v.method === 'List'))

		expect(sent.map((v) => v.method)).toEqual(['Add', 'List'])
		expect(said(sent[0])).toBe(WHY)
		expect(said(sent[1])).toBeNull()
	})
})

describe('a kept write says why', () => {
	it('on the call that sends it', async () => {
		const { queries } = await opened()
		const ref = await tenantRef()
		const id = pdid.newId(RobotDomain).bytes

		const w = await queries.send(RobotService.method.add, { id, tenant: ref, alias: named('s') }, { reason: WHY })
		expect(w.reason).toBe(WHY)
		await queries.flush()

		expect(queries.writes()).toEqual([])
		expect(sent.map((v) => v.method)).toEqual(['Add'])
		expect(said(sent[0])).toBe(WHY)
		expect((await robot(id)).id).toEqual(id)
	})

	it('the same after a reload, and on every attempt', async () => {
		const ref = await tenantRef()
		const id = pdid.newId(RobotDomain).bytes

		offline = true
		{
			const { store, queries } = await opened()
			await queries.send(RobotService.method.add, { id, tenant: ref, alias: named('s') }, { reason: WHY })
			await queries.flush()
			store.close()
		}

		// A page opened again, which has nothing of what was said but what the
		// mirror kept.
		const { queries } = await opened()
		const [w] = queries.writes()
		expect(w?.state).toBe('waiting')
		expect(w?.reason).toBe(WHY)

		// Sent, and its answer lost: the second `Add` is refused
		// `AlreadyExists`, and the row read back by its identifier. Both sends
		// of the write say why; the read says nothing -- it is this layer
		// asking, not the caller writing.
		offline = false
		lose = true
		await queries.flush()
		expect(queries.writes()).toHaveLength(1)
		await queries.flush()

		expect(queries.writes()).toEqual([])
		expect(sent.map((v) => v.method)).toEqual(['Add', 'Add', 'Get'])
		expect(sent.map(said)).toEqual([WHY, WHY, null])
	})

	it('nothing, for one kept before a write could say anything', async () => {
		const ref = await tenantRef()
		const id = pdid.newId(RobotDomain).bytes

		// What 0.1.8 kept: no `reason` member at all, not an empty one.
		const disk = await openDisk(entities, at)
		await disk.queue!.put({
			id: '000000000-0000-000000000000',
			method: 'app.RobotService/Add',
			input: toBinary(RobotService.method.add.input, create(RobotService.method.add.input, { id, tenant: ref, alias: named('o') })),
			at: Date.now(),
		})
		disk.close()

		const { queries } = await opened()
		const [w] = queries.writes()
		expect(w?.state).toBe('waiting')
		expect(w?.reason).toBeUndefined()

		await queries.flush()
		expect(queries.writes()).toEqual([])
		expect(sent.map((v) => v.method)).toEqual(['Add'])
		expect(sent[0]?.headers.has(REASON_HEADER)).toBe(false)
		expect((await robot(id)).id).toEqual(id)
	})

	it('and keeps nothing when there is only space', async () => {
		const { store, queries } = await opened()
		const ref = await tenantRef()

		offline = true
		const w = await queries.send(RobotService.method.add, { id: pdid.newId(RobotDomain).bytes, tenant: ref, alias: named('s') }, { reason: '   ' })
		expect(w.reason).toBeUndefined()
		expect(store.writes.all()[0]).not.toHaveProperty('reason')

		offline = false
		await queries.flush()
		expect(sent[0]?.headers.has(REASON_HEADER)).toBe(false)
	})

	it('and a refused one still says what it said', async () => {
		const ref = await tenantRef()

		const { queries } = await opened()
		await queries.send(RobotService.method.add, { id: pdid.newId(RobotDomain).bytes, tenant: ref, alias: 'Not A Slug!' }, { reason: WHY })
		await queries.flush()

		const [w] = queries.writes()
		expect(w?.state).toBe('refused')
		expect(w?.error?.code).toBe(Code.InvalidArgument)
		expect(w?.reason).toBe(WHY)
		expect(said(sent[0])).toBe(WHY)

		// Kept so on disk, as the refusal is.
		const again = await opened()
		expect(again.queries.writes()[0]?.reason).toBe(WHY)
		await again.queries.dismiss(w!.id)
	})
})

describe('a reason the server would refuse', () => {
	const over = [
		['one byte over the limit', `${AT_LIMIT}a`],
		['not text: half of a character', `${WHY}\ud800`],
		['not text: the other half alone', `\udc00${WHY}`],
	] as const

	it.each(over)('is not sent by call: %s', async (_, reason) => {
		const { queries } = await opened()
		const ref = await tenantRef()
		const alias = named('r')

		const got = queries.call(RobotService.method.add, { tenant: ref, alias }, { reason })
		await expect(got).rejects.toBeInstanceOf(ConnectError)
		await expect(got).rejects.toMatchObject({ code: Code.InvalidArgument })
		expect(sent).toEqual([])
	})

	it.each(over)('is not kept by send: %s', async (_, reason) => {
		const { queries } = await opened()
		const ref = await tenantRef()

		const got = queries.send(RobotService.method.add, { id: pdid.newId(RobotDomain).bytes, tenant: ref, alias: named('r') }, { reason })
		await expect(got).rejects.toBeInstanceOf(ConnectError)
		await expect(got).rejects.toMatchObject({ code: Code.InvalidArgument })

		expect(queries.writes()).toEqual([])
		expect((await opened()).queries.writes()).toEqual([])
		await queries.flush()
		expect(sent).toEqual([])
	})

	it('says the limit', async () => {
		const { queries } = await opened()

		await expect(
			queries.call(RobotService.method.add, { tenant: await tenantRef(), alias: named('r') }, { reason: `${AT_LIMIT}a` }),
		).rejects.toThrow(`${MAX_REASON} at most`)
	})

	it('is the server\'s limit: one exactly at it is sent, and kept', async () => {
		const { queries } = await opened()
		const ref = await tenantRef()
		const id = pdid.newId(RobotDomain).bytes

		expect(new TextEncoder().encode(AT_LIMIT).length).toBe(MAX_REASON)
		await queries.send(RobotService.method.add, { id, tenant: ref, alias: named('r') }, { reason: AT_LIMIT })
		await queries.flush()

		expect(queries.writes()).toEqual([])
		expect(said(sent[0])).toBe(AT_LIMIT)
		expect((await robot(id)).id).toEqual(id)
	})
})

/**
 * The line of the trail a write left, read back through the server: the one
 * place that says the header was not only sent but understood -- decoded,
 * handed to the trail, and kept whole.
 *
 * Over the process's server and not the sandbox's, which runs no access
 * interceptor (`sandbox.Chain`), and so reads no reason at all.
 */
describe('the trail keeps what a write said', () => {
	/** lines is the trail's lines about one row, as the server answers them. */
	async function lines(id: Uint8Array): Promise<{ action: string; reason: string }[]> {
		const got = await createClient(AuditService, transport).list({ filters: [{ objectId: id }], size: 100 })

		return got.items.map((v) => ({ action: v.action, reason: v.reason }))
	}

	it('for a call and for a write that waited', async () => {
		const ref = await tenantRef()
		const { queries } = await opened()

		const made = await queries.call(RobotService.method.add, { tenant: ref, alias: named('t') }, { reason: WHY })
		expect(await lines(made.id)).toContainEqual({ action: '/app.RobotService/Add', reason: WHY })

		const id = pdid.newId(RobotDomain).bytes
		offline = true
		await queries.send(RobotService.method.add, { id, tenant: ref, alias: named('t') }, { reason: '  a count taken in the basement  ' })
		offline = false
		await queries.flush()
		expect(await lines(id)).toContainEqual({ action: '/app.RobotService/Add', reason: 'a count taken in the basement' })

		// And one that said nothing leaves nothing.
		const quiet = await queries.call(RobotService.method.add, { tenant: ref, alias: named('t') })
		expect(await lines(quiet.id)).toContainEqual({ action: '/app.RobotService/Add', reason: '' })
	})
})

/**
 * A represented write: a device sending for a person. What it says of whose
 * write it is and why are both kept with it, and go together on the one call.
 *
 * Over a router, as `device.test.ts` is: the verifier is the Go tests', and
 * what is checked here is the wire.
 */
describe('a represented write', () => {
	it('carries its presence and its reason on the same call, and the read after it neither reason', async () => {
		const device = new DeviceQueue({ name: `reason-${pdid.newId(RobotDomain)}`, identity: 'station' })
		const a = await device.represent({ reference: 'session-a', subject: 'person-a' })

		const rows = new Map<string, MessageShape<typeof RobotSchema>>()
		let lost = true
		const seen: Sent[] = []
		const router = createRouterTransport((router) =>
			router.service(RobotService, {
				add(req, ctx) {
					seen.push({ method: 'Add', headers: new Headers(ctx.requestHeader) })
					if (rows.has(key(req.id))) throw new ConnectError('already written', Code.AlreadyExists)
					const row = create(RobotSchema, { id: req.id, alias: req.alias })
					rows.set(key(req.id), row)
					if (lost) {
						lost = false
						throw new ConnectError('the answer was lost', Code.Unavailable)
					}
					return row
				},
				get(req, ctx) {
					seen.push({ method: 'Get', headers: new Headers(ctx.requestHeader) })
					const row = rows.get(key(req.ref?.key.case === 'id' ? req.ref.key.value : undefined))
					if (!row) throw new ConnectError('not found', Code.NotFound)
					return row
				},
			}),
		)

		const store = Store.open(entities, { name: 'reason-device', identity: a.identity })
		const queries = new Queries(store, router, entities, { representation: a })
		const w = await queries.send(RobotService.method.add, { id: pdid.newId(RobotDomain).bytes, alias: 'a' }, { reason: WHY })
		expect(w.reason).toBe(WHY)
		expect(w.presence).toEqual({ reference: 'session-a', subject: 'person-a' })

		await queries.flush()
		await queries.flush()
		expect(device.writes.all()).toEqual([])

		expect(seen.map((v) => v.method)).toEqual(['Add', 'Add', 'Get'])
		for (const v of seen) {
			expect(v.headers.get('payday-presence')).toBe('session-a')
			expect(v.headers.get('payday-subject')).toBe('person-a')
		}
		expect(seen.map(said)).toEqual([WHY, WHY, null])

		await device.forget()
	})
})
