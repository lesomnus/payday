/**
 * The mirror, as payday opens it: over this app's own generated declarations,
 * and under payday's names.
 *
 * What a mirror does is `@protobuf-orm/runtime`'s and is tested there. What is
 * payday's is that an app is not asked for a prefix, and that everything one
 * store has outside the page -- the mirror, a device's queue, the lock on the
 * writes -- is under the same one: a mirror under one name and a lock under
 * another is a write that two pages both send.
 *
 * `fake-indexeddb` is the IndexedDB here, and it is an implementation of the
 * specification rather than a stub that agrees with whatever this file
 * believes. What it cannot prove is the browser: quota, a private window that
 * refuses to open a database, two tabs on one origin.
 */

import { create } from '@bufbuild/protobuf'
import { timestampFromDate } from '@bufbuild/protobuf/wkt'
import { Code, ConnectError, createRouterTransport } from '@connectrpc/connect'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import 'fake-indexeddb/auto'

import { pdid } from '@lesomnus/payday'
import { Queries } from '@lesomnus/payday/query'
import { DeviceQueue, key, Store } from '@lesomnus/payday/store'
import { deleteDisk, deleteOtherDisks, openDisk, openQueue } from '@lesomnus/payday/store/idb'

import { entities, Robot, Tenant } from '../gen/entities.js'
import { RobotSchema, type Robot as RobotMsg } from '../gen/app/robot_pb.js'
import { RobotService } from '../gen/app/robot_svc_pb.js'
import { TenantSchema } from '../gen/app/payday/tenant_pb.js'
import { RobotDomain, TenantDomain } from '../gen/domains.js'

let at: { name: string; identity: string }
let n = 0

beforeEach(async () => {
	at = { name: 'idb', identity: `t${n++}` }
	await deleteDisk(at)
})

/** opened is a store with its mirror, filled from whatever is on disk. */
async function opened(o = at): Promise<Store> {
	const store = Store.open(entities, { ...o, disk: await openDisk(entities, o) })
	await store.hydrate()

	return store
}

/** a robot, with a tenant nested the way the server sends one. */
function robot(alias: string): RobotMsg {
	return create(RobotSchema, {
		id: pdid.newId(RobotDomain).bytes,
		alias,
		dateUpdated: timestampFromDate(new Date('2026-01-01T00:00:00Z')),
		tenant: create(TenantSchema, { id: pdid.newId(TenantDomain).bytes, alias: 'acme' }),
	})
}

/** names is every database this origin has. */
async function names(): Promise<(string | undefined)[]> {
	return (await indexedDB.databases()).map((v) => v.name)
}

describe('a reload draws what the last one had', () => {
	it('comes back with the rows, as the messages they were', async () => {
		const a = await opened()
		const v = robot('arm-01')
		a.put(Robot.typeName, v)
		await a.flushed()
		await a.close()

		// A second store over the same name and the same caller, which is what
		// a page that was reloaded is.
		const b = await opened()

		// Read back as a message and not as whatever the database happened to
		// hold: the timestamp is a `Timestamp` again, and the identifier is
		// bytes again.
		const got = b.get<RobotMsg>(Robot.typeName, v.id)
		expect(got?.alias).toBe('arm-01')
		expect(got?.dateUpdated?.seconds).toBe(v.dateUpdated?.seconds)
		expect(got?.id).toEqual(v.id)

		// And the neighbour is its own row, the way it was in memory -- the
		// mirror copies the store rather than the response.
		expect(b.all(Tenant.typeName)).toHaveLength(1)
		expect(b.row(Robot.typeName, v.id)?.['tenant']).toBe(key(v.tenant!.id))

		await b.close()
	})
})

describe('a mirror nobody will open again', () => {
	it('goes once somebody else is using the app', async () => {
		const theirs = { name: at.name, identity: `${at.identity}-other` }
		const another = { name: `${at.name}-other`, identity: at.identity }
		const prefixed = { name: `${at.name}:x`, identity: at.identity }

		for (const o of [at, theirs, another, prefixed]) {
			const s = await opened(o)
			s.put(Robot.typeName, robot('arm-01'))
			await s.flushed()
			await s.close()
		}

		// A device's queue is nobody's mirror, whoever it was opened as.
		const queue = await openQueue(theirs)
		queue.close()

		await deleteOtherDisks(at)

		const left = await names()
		expect(left).toContain(`payday/${at.name}:${at.identity}`)
		expect(left).not.toContain(`payday/${theirs.name}:${theirs.identity}`)
		expect(left).toContain(`payday-queue/${theirs.name}:${theirs.identity}`)

		// Other apps', including one whose name begins with this one's. A colon
		// in a name is escaped, so that the one left is before the identity.
		expect(left).toContain(`payday/${another.name}:${another.identity}`)
		expect(left).toContain(`payday/${encodeURIComponent(prefixed.name)}:${prefixed.identity}`)

		for (const o of [another, prefixed]) await deleteDisk(o)
	})
})

describe('the lock on the writes', () => {
	let locks: string[]
	beforeEach(() => {
		locks = []
		vi.stubGlobal('navigator', {
			locks: {
				request: (name: string, f: () => Promise<unknown>) => {
					locks.push(name)
					return f()
				},
			},
		})
	})
	afterEach(() => vi.unstubAllGlobals())

	const offline = createRouterTransport((r) =>
		r.service(RobotService, {
			add() {
				throw new ConnectError('offline', Code.Unavailable)
			},
		}),
	)
	const input = () => ({ id: pdid.newId(RobotDomain).bytes, alias: 'arm-01' })

	it('is named as the mirror is', async () => {
		const store = await opened()
		const queries = new Queries(store, offline, entities)
		await queries.send(RobotService.method.add, input())
		await queries.flush()

		expect(new Set(locks)).toEqual(new Set([`payday/${at.name}:${at.identity}/writes`]))
		queries.close()
		await store.forget()
		await store.close()
	})

	it('is the device\'s for the writes of whoever it represents', async () => {
		const device = new DeviceQueue({ ...at, disk: await openQueue(at) })
		const representation = await device.represent({ reference: 'session', subject: 'person' })
		const store = Store.open(entities, { name: at.name, identity: representation.identity })
		const queries = new Queries(store, offline, entities, { representation })
		await queries.send(RobotService.method.add, input())
		await queries.flush()

		expect(new Set(locks)).toEqual(new Set([`payday-queue/${at.name}:${at.identity}/writes`]))
		queries.close()
		await device.forget()
		device.close()
	})
})
