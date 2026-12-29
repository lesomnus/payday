/**
 * The query layer, against the actual server.
 *
 * What is worth checking here is the claim the whole layer exists for: a
 * component draws a row, the framework knows it drew that row because the call
 * went through it, and when the row changes everything drawing it is told --
 * with nothing declared anywhere.
 *
 * So the assertions are about **who was told**, not about what a request looks
 * like. Against a mock that would prove nothing: a mock agrees with whatever
 * this file believes, and the two things that can be wrong here are the shape
 * the server actually sends and the moment a subscriber is called.
 */

import { create, type DescMessage, type DescMethodUnary, type MessageInitShape } from '@bufbuild/protobuf'
import { timestampFromDate } from '@bufbuild/protobuf/wkt'
import { createGrpcTransport } from '@connectrpc/connect-node'
import { Code, ConnectError, createClient, type Transport } from '@connectrpc/connect'
import { afterAll, beforeAll, beforeEach, describe, expect, it } from 'vitest'

import { pdid } from '@lesomnus/payday'
import { Queries } from '@lesomnus/payday/query'
import { RetryInfoSchema } from '@lesomnus/payday/rpc'
import { key, Store } from '@lesomnus/payday/store'

import { Cell, entities, Robot, Tenant } from '../gen/entities.js'
import { CellService, RobotListRequestSchema, RobotPatchRequestSchema, RobotService } from '../gen/app/robot_svc_pb.js'
import { TenantService } from '../gen/app/payday/tenant_svc_pb.js'
import { RobotDomain } from '../gen/domains.js'
import { start, type Server } from './testsrv.js'
import type { Cell as CellMsg, Robot as RobotMsg } from '../gen/app/robot_pb.js'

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

let store: Store
let queries: Queries
let n = 0

beforeEach(() => {
	store = Store.open(entities, { name: 'q', identity: `t${n++}` })
	queries = new Queries(store, transport, entities)
})

/**
 * settled waits for one query to stop being pending, and **keeps drawing it**.
 *
 * The unsubscribe is deliberately not called: a query nobody is drawing rests,
 * which is what makes coming back to a page instant, and a test that let go
 * would be measuring a query that had stopped listening.
 */
function settled(key: string): Promise<void> {
	return new Promise<void>((ok) => {
		queries.subscribe(key, () => ok())
	})
}

/**
 * counting wraps the transport so a test can say **how many** calls the layer
 * made, which its own answers cannot: a stream the server would refuse and a
 * re-read that should not have happened both look like nothing from above.
 */
function counting(on: (kind: 'unary' | 'stream', method: string) => void): Transport {
	return {
		unary(method, ...rest) {
			on('unary', method.name)
			return transport.unary(method, ...rest)
		},
		stream(method, ...rest) {
			on('stream', method.name)
			return transport.stream(method, ...rest)
		},
	}
}

/** until waits for something to become true, or gives up loudly. */
async function until(f: () => boolean, ms = 10_000): Promise<void> {
	const end = Date.now() + ms
	while (!f()) {
		if (Date.now() > end) throw new Error('it never happened')
		await new Promise((ok) => setTimeout(ok, 25))
	}
}

async function tenantId(): Promise<Uint8Array> {
	const t = createClient(TenantService, transport)
	const tenant = await t.get({ ref: { key: { case: 'alias', value: 'acme' } } })

	return tenant.id
}

/** add writes past the query layer, which is how "somebody else did it" looks. */
async function add(alias: string): Promise<RobotMsg> {
	const c = createClient(RobotService, transport)

	return c.add({ tenant: { key: { case: 'id', value: await tenantId() } }, alias })
}

/** named is an alias short enough for the column and unique enough for a test. */
function named(prefix: string): string {
	return `${prefix}-${pdid.newId(RobotDomain)}`.slice(0, 24)
}

describe('a query names the rows it drew', () => {
	it('answers, and puts what it carried in the store', async () => {
		const made = await add(named('q'))

		const e = queries.get(RobotService.method.list, {
			filters: [{ ref: { key: { case: 'id', value: made.id } } }],
		})
		expect(e.state).toBe('pending')

		await settled(e.key)

		const got = queries.get(RobotService.method.list, {
			filters: [{ ref: { key: { case: 'id', value: made.id } } }],
		})
		expect(got.state).toBe('ok')
		expect(got.data?.items).toHaveLength(1)
		expect(got.data?.items[0]?.alias).toBe(made.alias)

		// A row, not a reply: the store holds it by identifier, which is what
		// makes it the same row when something else asks for it.
		expect(store.row(Robot.typeName, made.id)).toBeDefined()

		// And the tenant is a row of its own rather than a copy inside the
		// robot. This entity declares `with: ["tenant"]`, so the list buys the
		// join and the answer carries the whole tenant -- which is a second row
		// here, once, however many robots named it.
		expect(store.all(Tenant.typeName)).toHaveLength(1)
		expect(store.row(Robot.typeName, made.id)?.['tenant']).toBe(key(await tenantId()))
	})

	it('asks once for the same question twice', async () => {
		const made = await add(named('q2'))
		const req = { filters: [{ ref: { key: { case: 'id' as const, value: made.id } } }] }

		const a = queries.get(RobotService.method.list, req)

		// Built again, field by field, which is what a component re-rendering
		// does. The same question is the same entry.
		const b = queries.get(RobotService.method.list, {
			filters: [{ ref: { key: { case: 'id' as const, value: made.id } } }],
		})

		expect(b).toBe(a)
	})
})

describe('a row changing re-renders everything drawing it', () => {
	it('tells two queries about one row', { timeout: 30_000 }, async () => {
		const made = await add(named('q3'))

		// Two different questions whose answers both carry this row: the list it
		// is in, and the row itself. On a page these are two components.
		const list = queries.get(RobotService.method.list, {
			filters: [{ ref: { key: { case: 'id', value: made.id } } }],
		})
		const one = queries.get(RobotService.method.get, {
			ref: { key: { case: 'id', value: made.id } },
		})

		await Promise.all([settled(list.key), settled(one.key)])

		let toldList = 0
		let toldOne = 0
		queries.subscribe(list.key, () => toldList++)
		queries.subscribe(one.key, () => toldOne++)

		// Somebody else changes it -- which on a page is another tab, another
		// user, or this app's own write somewhere far from these components.
		const c = createClient(RobotService, transport)
		const now = await c.get({ ref: { key: { case: 'id', value: made.id } } })
		const renamed = `${made.alias}-x`.slice(0, 32)
		await c.patch({
			ref: { key: { case: 'id', value: made.id } },
			alias: renamed,
			dateUpdated: now.dateUpdated,
		})

		// The news comes back over the `Watch` the list opened, which is a round
		// trip. Waiting for the **value** rather than for the first
		// notification: the watch says the current state as soon as it is
		// established, so a test that woke on the first news would be woken by
		// the snapshot and assert into the gap.
		await until(() => store.get<RobotMsg>(Robot.typeName, made.id)?.alias === renamed)

		// Nothing here told either of them about the other. What did is that
		// both answers named the same row, and the change went into one store.
		expect(toldList).toBeGreaterThan(0)
		expect(toldOne).toBeGreaterThan(0)

		expect(store.get<RobotMsg>(Robot.typeName, made.id)?.alias).toBe(renamed)

		// Asked again rather than read off the object from before: an entry is
		// a new object every time it changes, which is what lets a binding tell
		// that it did. Holding the old one is holding the old answer.
		const now2 = queries.get(RobotService.method.list, {
			filters: [{ ref: { key: { case: 'id', value: made.id } } }],
		})
		expect(now2.data?.items[0]?.alias).toBe(renamed)
	})
})

describe('a write lands where everything is reading', () => {
	it('stores what it answered with, without a watch bringing it back', async () => {
		const alias = named('w')
		const made = await queries.call(RobotService.method.add, {
			tenant: { key: { case: 'id', value: await tenantId() } },
			alias,
		})

		// No round trip and no stream: the write's own answer is the row, and
		// it went in on the way past.
		expect(store.get<RobotMsg>(Robot.typeName, made.id)?.alias).toBe(alias)
	})

	it('grows a list somebody is drawing', { timeout: 30_000 }, async () => {
		// **No watch.** Which is the point of the test: what puts the new row in
		// this list is the write, not a stream telling it afterwards.
		const req = { filters: [], size: 100 }
		const list = queries.get(RobotService.method.list, req, { watch: false })
		await settled(list.key)

		let told = 0
		queries.subscribe(list.key, () => told++)

		const before = queries.get(RobotService.method.list, req, { watch: false }).data?.items.length ?? 0

		const alias = named('w2')
		await queries.call(RobotService.method.add, {
			tenant: { key: { case: 'id', value: await tenantId() } },
			alias,
		})

		// The list is read again because the write touched an entity it answers
		// with a set of -- nothing here declared that, and the request the list
		// was made with could not have contained it.
		await until(() => {
			const items = queries.get(RobotService.method.list, req, { watch: false }).data?.items
			return items !== undefined && items.some((v) => v.alias === alias)
		})

		expect(told).toBeGreaterThan(0)
		expect(queries.get(RobotService.method.list, req, { watch: false }).data?.items.length).toBe(before + 1)
	})

	it('does not read again for a write told not to', { timeout: 30_000 }, async () => {
		const req = { filters: [], size: 100 }
		const list = queries.get(RobotService.method.list, req, { watch: false })
		await settled(list.key)

		const before = queries.get(RobotService.method.list, req, { watch: false }).data?.items.length ?? 0

		const alias = named('w3')
		const made = await queries.call(
			RobotService.method.add,
			{ tenant: { key: { case: 'id', value: await tenantId() } }, alias },
			{ revalidate: false },
		)

		// The row is still stored -- absorbing the answer is not the part that
		// was turned off, and a caller writing in a loop still wants it.
		expect(store.row(Robot.typeName, made.id)).toBeDefined()

		// But the list was not asked again, so it answers with what it had.
		expect(queries.get(RobotService.method.list, req, { watch: false }).data?.items.length).toBe(before)
	})

	it('takes an erased row off the screen at once', { timeout: 30_000 }, async () => {
		const made = await add(named('w4'))

		const req = { filters: [{ ref: { key: { case: 'id' as const, value: made.id } } }] }
		const list = queries.get(RobotService.method.list, req, { watch: false })
		await settled(list.key)
		expect(queries.get(RobotService.method.list, req, { watch: false }).data?.items).toHaveLength(1)

		await queries.call(RobotService.method.erase, { key: { case: 'id', value: made.id } })

		// The answer to an `Erase` says whether it erased and names no row, so
		// what says which row is gone is the request -- and it says it now
		// rather than a round trip from now.
		expect(store.row(Robot.typeName, made.id)).toBeUndefined()
		expect(queries.get(RobotService.method.list, req, { watch: false }).data?.items).toHaveLength(0)
	})

	it('takes one erased by its name off as well, out of a Get too', { timeout: 30_000 }, async () => {
		const made = await add(named('w5'))
		const id = { ref: { key: { case: 'id' as const, value: made.id } } }

		const calls: string[] = []
		queries = new Queries(store, counting((_, method) => calls.push(method)), entities)
		const list = queries.get(RobotService.method.list, { filters: [id] }, { watch: false })
		await settled(list.key)
		const get = queries.get(RobotService.method.get, id, { watch: false })
		await settled(get.key)
		expect(queries.get(RobotService.method.get, id, { watch: false }).data?.alias).toBe(made.alias)

		calls.length = 0
		const slug = { alias: made.alias, tenant: { key: { case: 'id' as const, value: await tenantId() } } }
		await queries.call(RobotService.method.erase, { key: { case: 'slug', value: slug } }, { revalidate: false })

		// The page holds one robot under that name in that tenant, so that is the
		// row, and nothing has to be read to find it out.
		expect(store.row(Robot.typeName, made.id)).toBeUndefined()
		expect(queries.get(RobotService.method.list, { filters: [id] }, { watch: false }).data?.items).toHaveLength(0)
		expect(queries.get(RobotService.method.get, id, { watch: false }).data).toBeUndefined()
		expect(calls).toEqual(['Erase'])
	})
})

describe('forget is how somebody says the world moved', () => {
	it('reads again, for a change nothing here could have known about', { timeout: 30_000 }, async () => {
		const req = { filters: [], size: 100 }
		const list = queries.get(RobotService.method.list, req, { watch: false })
		await settled(list.key)

		// Written past the query layer and with no watch open, which is the one
		// case the layer genuinely cannot see: another tab, another person, a
		// job on the server.
		const alias = named('f')
		await add(alias)

		const has = (): boolean =>
			queries.get(RobotService.method.list, req, { watch: false }).data?.items.some((v) => v.alias === alias) ??
			false
		expect(has()).toBe(false)

		queries.forget()
		await until(has)
	})
})

describe('a filterless list is not watched', () => {
	it('opens no stream for { filters: [] }', { timeout: 30_000 }, async () => {
		let streams = 0
		const q = new Queries(
			store,
			counting((kind) => {
				if (kind === 'stream') streams++
			}),
			entities,
		)

		// **Not** `{ watch: false }`, which is what every other list here says.
		// The point is the default, over the shape a filterless page actually
		// sends: protobuf-es materializes the repeated field, so `filters`
		// arrives as `[]` and never as absent.
		const req = { filters: [], size: 100 }
		const e = q.get(RobotService.method.list, req)
		await new Promise<void>((ok) => q.subscribe(e.key, () => ok()))
		expect(q.get(RobotService.method.list, req).state).toBe('ok')

		// The server would refuse this watch -- one that names no rows is the
		// whole table -- and the reopen path swallows the refusal, so the only
		// honest witness is the transport: no stream was asked for at all.
		await new Promise((ok) => setTimeout(ok, 200))
		expect(streams).toBe(0)

		// A filter is the whole difference: the same list over one row opens
		// its watch. Which is also what proves this counter counts.
		const made = await add(named('nw'))
		const f = q.get(RobotService.method.list, {
			filters: [{ ref: { key: { case: 'id', value: made.id } } }],
		})
		await new Promise<void>((ok) => q.subscribe(f.key, () => ok()))
		await until(() => streams === 1)
	})
})

describe('a watch that is refused', () => {
	/** drawn is one row's list with the watch answered by `refuse`, and the calls it took, in order. */
	async function drawn(refuse: () => ConnectError): Promise<{ calls: string[]; q: Queries; req: MessageInitShape<typeof RobotListRequestSchema> }> {
		const calls: string[] = []
		const q = new Queries(
			store,
			counting((kind, method) => {
				calls.push(method)
				if (kind === 'stream') throw refuse()
			}),
			entities,
		)

		const made = await add(named('rw'))
		const req = { filters: [{ ref: { key: { case: 'id' as const, value: made.id } } }] }
		const e = q.get(RobotService.method.list, req)
		await new Promise<void>((ok) => q.subscribe(e.key, () => ok()))
		await until(() => calls.includes('Watch'))

		return { calls, q, req }
	}

	it('is not opened again by a deployment that has none', { timeout: 30_000 }, async () => {
		const { calls, q, req } = await drawn(() => new ConnectError('nothing to watch', Code.Unimplemented))

		await new Promise((ok) => setTimeout(ok, 200))
		expect(calls).toEqual(['List', 'Watch'])

		// Nor when the list is read again.
		q.forget(RobotService.method.list, create(RobotListRequestSchema, req))
		await until(() => calls.length > 2)
		await new Promise((ok) => setTimeout(ok, 200))
		expect(calls).toEqual(['List', 'Watch', 'List'])
	})

	it('is opened again after the wait the server asked for, and not before', { timeout: 30_000 }, async () => {
		const at: number[] = []
		const { calls } = await drawn(() => {
			at.push(Date.now())
			return new ConnectError('too many calls', Code.ResourceExhausted, undefined, [
				{ desc: RetryInfoSchema, value: { retryDelay: { seconds: 0n, nanos: 300_000_000 } } },
			])
		})

		await until(() => at.length === 2)
		expect(at[1]! - at[0]!).toBeGreaterThanOrEqual(290)
		expect(calls).toEqual(['List', 'Watch', 'List', 'Watch'])
	})

	it('is opened again at once for anything else', { timeout: 30_000 }, async () => {
		const { calls } = await drawn(() => new ConnectError('this stream fell behind', Code.ResourceExhausted))

		await until(() => calls.length === 4)
		expect(calls).toEqual(['List', 'Watch', 'List', 'Watch'])
	})
})

describe('a list a Watch does not take is not watched', () => {
	it('opens no stream, and reads once, for a list over a tenant', { timeout: 30_000 }, async () => {
		let streams = 0
		let lists = 0
		const q = new Queries(
			store,
			counting((kind, method) => {
				if (kind === 'stream') streams++
				if (kind === 'unary' && method === 'List') lists++
			}),
			entities,
		)

		// A filter the List takes and the generated Watch refuses: it names a
		// tenant and no row. Opened anyway, the watch was refused at once, the
		// reopen path read the list a second time, and the second watch was
		// refused too -- a list that was never live, for three calls more.
		await add(named('tw'))
		const req = { filters: [{ tenant: { key: { case: 'alias' as const, value: 'acme' } } }], size: 100 }
		const e = q.get(RobotService.method.list, req)
		await new Promise<void>((ok) => q.subscribe(e.key, () => ok()))
		expect(q.get(RobotService.method.list, req).data?.items.length).toBeGreaterThan(0)

		await new Promise((ok) => setTimeout(ok, 300))
		expect(streams).toBe(0)
		expect(lists).toBe(1)

		// And one filter that names a row beside one that does not is the same:
		// the Watch refuses the whole request.
		const made = await add(named('tm'))
		const mixed = {
			filters: [
				{ ref: { key: { case: 'id' as const, value: made.id } } },
				{ tenant: { key: { case: 'alias' as const, value: 'acme' } } },
			],
		}
		const m = q.get(RobotService.method.list, mixed)
		await new Promise<void>((ok) => q.subscribe(m.key, () => ok()))
		await new Promise((ok) => setTimeout(ok, 300))
		expect(streams).toBe(0)
	})

	it('opens no stream for a list that bounds a range beside its ref', { timeout: 30_000 }, async () => {
		let streams = 0
		let lists = 0
		const q = new Queries(
			store,
			counting((kind, method) => {
				if (kind === 'stream') streams++
				if (kind === 'unary' && method === 'List') lists++
			}),
			entities,
		)

		// A filter that names its row and bounds a range (payday#491): the
		// List answers the row if it is in the interval, and the Watch refuses
		// it, as it would otherwise watch the row and drop the bound. Asked as
		// an init object, with a zero for a bound -- which is a bound, and
		// not "not said" -- and as a message `create` made, which keeps an
		// unset field on its prototype.
		const made = await add(named('rw'))
		const ref = { key: { case: 'id' as const, value: made.id } }
		const plain = { filters: [{ ref, runsFrom: 0n }] }
		const e = q.get(RobotService.method.list, plain)
		await new Promise<void>((ok) => q.subscribe(e.key, () => ok()))
		expect(q.get(RobotService.method.list, plain).data?.items.length).toBe(1)

		const built = create(RobotListRequestSchema, {
			filters: [{ ref, dateCreatedFrom: timestampFromDate(new Date('2000-01-01T00:00:00Z')) }],
		})
		const m = q.get(RobotService.method.list, built)
		await new Promise<void>((ok) => q.subscribe(m.key, () => ok()))

		await new Promise((ok) => setTimeout(ok, 300))
		expect(streams).toBe(0)
		expect(lists).toBe(2)

		// And the same row with no bound is watched, which is what proves the
		// counter counts and that it is the bound that kept it from a stream.
		const f = q.get(RobotService.method.list, create(RobotListRequestSchema, { filters: [{ ref }] }))
		await new Promise<void>((ok) => q.subscribe(f.key, () => ok()))
		await until(() => streams === 1)
	})

	it('opens no stream for a list that sets anything beside its ref', { timeout: 30_000 }, async () => {
		let streams = 0
		const q = new Queries(
			store,
			counting((kind) => {
				if (kind === 'stream') streams++
			}),
			entities,
		)

		// The List reads each field a filter sets as one more condition, and
		// the Watch refuses a filter it would read as the ref alone
		// (payday#494): an edge, an edge to another package, a bound of zero.
		// As init objects and as messages `create` made, each a request of its
		// own (a size apiece), since one the layer already holds is not read
		// again.
		const made = await add(named('ro'))
		const ref = { key: { case: 'id' as const, value: made.id } }
		const tenant = { key: { case: 'alias' as const, value: 'acme' } }
		const thing = { key: { case: 'id' as const, value: made.id } }
		const asked = [
			{ filters: [{ ref, tenant }], size: 11 },
			{ filters: [{ ref, thing }], size: 12 },
			{ filters: [{ ref, runsUntil: 0n }], size: 13 },
			create(RobotListRequestSchema, { filters: [{ ref, tenant }], size: 14 }),
			create(RobotListRequestSchema, { filters: [{ ref, runsFrom: 0n }], size: 15 }),
			create(RobotListRequestSchema, { filters: [{ ref }, { ref, thing }], size: 16 }),
		]
		for (const req of asked) {
			const e = q.get(RobotService.method.list, req)
			await new Promise<void>((ok) => q.subscribe(e.key, () => ok()))
		}
		await new Promise((ok) => setTimeout(ok, 300))
		expect(streams).toBe(0)

		// A field named and left undefined is not set, and neither is one
		// `create` left alone: the ref is all either says, and it is watched.
		const alone = q.get(RobotService.method.list, { filters: [{ ref, tenant: undefined }] })
		await new Promise<void>((ok) => q.subscribe(alone.key, () => ok()))
		await until(() => streams === 1)

		const built = q.get(RobotService.method.list, create(RobotListRequestSchema, { filters: [{ ref }], size: 5 }))
		await new Promise<void>((ok) => q.subscribe(built.key, () => ok()))
		await until(() => streams === 2)
	})

	it('which the server does refuse, of an edge beside a ref', async () => {
		const made = await add(named('re'))
		const c = createClient(RobotService, transport)
		const s = c.watch({
			filters: [{ ref: { key: { case: 'id', value: made.id } }, tenant: { key: { case: 'alias', value: 'acme' } } }],
		})
		await expect(
			(async () => {
				for await (const _ of s) {
					// nothing arrives
				}
			})(),
		).rejects.toThrow('a watch takes a ref and nothing beside it, and this filter also sets tenant,')
	})

	it('which the server does refuse, of a range', async () => {
		const made = await add(named('rr'))
		const c = createClient(RobotService, transport)
		const s = c.watch({ filters: [{ ref: { key: { case: 'id', value: made.id } }, runsUntil: 1n }] })
		await expect(
			(async () => {
				for await (const _ of s) {
					// nothing arrives
				}
			})(),
		).rejects.toThrow('a watch takes a ref and nothing beside it, and this filter also sets runs_until,')
	})

	it('which the server does refuse', async () => {
		const c = createClient(RobotService, transport)
		const s = c.watch({ filters: [{ tenant: { key: { case: 'alias', value: 'acme' } } }] })
		await expect(
			(async () => {
				for await (const _ of s) {
					// nothing arrives
				}
			})(),
		).rejects.toThrow('a watch says which rows it is about by naming them')
	})
})

describe('a list takes a select', () => {
	it('and the store passes it through, keeping each edge it filled', { timeout: 30_000 }, async () => {
		const made = await add(named('sel'))
		const req = {
			filters: [{ ref: { key: { case: 'id' as const, value: made.id } } }],
			select: { alias: true, tenant: { alias: true } },
		}
		const e = queries.get(RobotService.method.list, req, { watch: false })
		await new Promise<void>((ok) => queries.subscribe(e.key, () => ok()))
		const items = queries.get(RobotService.method.list, req, { watch: false }).data?.items
		expect(items).toHaveLength(1)

		// A row's edge is its reference in the store, as for a Get; what the
		// select filled is the edge's own row, under its own entity, from the
		// one call.
		const tenant = items?.[0]?.tenant?.id
		expect(tenant).toBeDefined()
		expect((store.get(Tenant.typeName, tenant!) as unknown as { alias?: string } | undefined)?.alias).toBe('acme')
	})
})

describe('a select a query sends for the store', () => {
	it('asks for the version of what it reads, so the store can order it', { timeout: 30_000 }, async () => {
		const made = await add(named('ver'))

		// The page asked for the alias and nothing else, its tenant's alias
		// too. What the store holds of each has the stamp it orders by: a row
		// with none reads as older than any and would replace nothing.
		const req = {
			filters: [{ ref: { key: { case: 'id' as const, value: made.id } } }],
			select: { alias: true, tenant: { alias: true } },
		}
		const e = queries.get(RobotService.method.list, req, { watch: false })
		await new Promise<void>((ok) => queries.subscribe(e.key, () => ok()))

		const seconds = (v: unknown) => Number((v as { dateUpdated?: { seconds?: bigint } } | undefined)?.dateUpdated?.seconds ?? 0)
		const robot = store.get(Robot.typeName, made.id)
		expect(seconds(robot)).toBeGreaterThan(0)
		expect(seconds(store.get(Tenant.typeName, await tenantId()))).toBeGreaterThan(0)

		// And a Get the same.
		const one = queries.get(RobotService.method.get, {
			ref: { key: { case: 'id', value: made.id } },
			select: { alias: true },
		})
		await new Promise<void>((ok) => queries.subscribe(one.key, () => ok()))
		expect(seconds(store.get(Robot.typeName, made.id))).toBeGreaterThan(0)
	})
})

describe('the store writes what a reply was asked', () => {
	/**
	 * slug is an alias a slug is made of -- lowercase letters, digits and single
	 * hyphens, which an identifier's written form is not -- unique enough for a
	 * test.
	 */
	const slug = (prefix: string) => `${prefix}-${key(pdid.newId(RobotDomain).bytes).slice(-12)}`

	/** cell adds a cell past the query layer, inside `within` when it is given. */
	async function cell(within?: Uint8Array): Promise<CellMsg> {
		const c = createClient(CellService, transport)

		return c.add({
			tenant: { key: { case: 'id', value: await tenantId() } },
			alias: slug('cell'),
			...(within === undefined ? {} : { within: { key: { case: 'id' as const, value: within } } }),
		})
	}

	/** kept is a robot in a cell, attested and kept by somebody: an edge, a moment and a scalar. */
	async function kept(): Promise<{ robot: RobotMsg; cell: CellMsg }> {
		const at = await cell()
		const c = createClient(RobotService, transport)
		const made = await c.add({
			tenant: { key: { case: 'id', value: await tenantId() } },
			cell: { key: { case: 'id', value: at.id } },
			alias: slug('kept'),
			keeper: 'ops@example.com',
		})
		const robot = await patch(made.id, { dateAttested: timestampFromDate(new Date('2026-01-01T00:00:00Z')) })

		return { robot, cell: at }
	}

	/** patch writes past the query layer, at the version the row is at now. */
	async function patch(id: Uint8Array, more: Omit<MessageInitShape<typeof RobotPatchRequestSchema>, 'ref'>): Promise<RobotMsg> {
		const c = createClient(RobotService, transport)
		const now = await c.get({ ref: ref(id) })

		return c.patch({ ...more, ref: ref(id), dateUpdated: now.dateUpdated } as MessageInitShape<typeof RobotPatchRequestSchema>)
	}

	/** read asks through the query layer, with no watch, and waits for the answer. */
	async function read<I extends DescMessage, O extends DescMessage>(
		method: DescMethodUnary<I, O>,
		input: MessageInitShape<I>,
	): Promise<void> {
		queries.get(method, input, { watch: false })
		await until(() => queries.get(method, input, { watch: false }).state === 'ok')
	}

	const ref = (id: Uint8Array) => ({ key: { case: 'id' as const, value: id } })
	const row = (id: Uint8Array) => store.row(Robot.typeName, id)

	it('keeps what a narrower select did not ask for', { timeout: 30_000 }, async () => {
		const { robot, cell } = await kept()
		await read(RobotService.method.get, { ref: ref(robot.id) })
		expect(row(robot.id)?.['cell']).toBe(key(cell.id))

		// The list of the console in roster: the alias and nothing else. A
		// scalar, an edge and a moment it did not ask for are as they were.
		await read(RobotService.method.list, { filters: [{ ref: ref(robot.id) }], select: { alias: true } })
		expect(row(robot.id)?.alias).toBe(robot.alias)
		expect(row(robot.id)?.keeper).toBe('ops@example.com')
		expect(row(robot.id)?.['cell']).toBe(key(cell.id))
		expect(row(robot.id)).toHaveProperty('dateAttested')

		// And newer: somebody renamed it, and the page reads the new name.
		await patch(robot.id, { alias: slug('renamed') })
		await read(RobotService.method.get, { ref: ref(robot.id), select: { alias: true } })
		expect(row(robot.id)?.alias).not.toBe(robot.alias)
		expect(row(robot.id)?.keeper).toBe('ops@example.com')
		expect(row(robot.id)?.['cell']).toBe(key(cell.id))
		expect(row(robot.id)).toHaveProperty('dateAttested')
	})

	it('clears what it asked for and was answered without, and only that', { timeout: 30_000 }, async () => {
		const { robot, cell } = await kept()
		await read(RobotService.method.get, { ref: ref(robot.id) })

		await patch(robot.id, { cellNull: true, dateAttestedNull: true })

		// Not asked: the store cannot know, and keeps what it held.
		await read(RobotService.method.get, { ref: ref(robot.id), select: { alias: true } })
		expect(row(robot.id)?.['cell']).toBe(key(cell.id))
		expect(row(robot.id)).toHaveProperty('dateAttested')

		// Asked: the server answered with neither, and that is the answer.
		await read(RobotService.method.get, { ref: ref(robot.id), select: { cell: {}, dateAttested: true } })
		expect(row(robot.id)).not.toHaveProperty('cell')
		expect(row(robot.id)).not.toHaveProperty('dateAttested')
		expect(row(robot.id)?.keeper).toBe('ops@example.com')
	})

	it('clears an edge a write cleared, from its answer alone', { timeout: 30_000 }, async () => {
		const { robot, cell } = await kept()
		await read(RobotService.method.get, { ref: ref(robot.id) })
		expect(row(robot.id)?.['cell']).toBe(key(cell.id))

		// No select, and nothing done after it by the caller: the answer is
		// the row, and the row has no cell.
		const now = await createClient(RobotService, transport).get({ ref: ref(robot.id) })
		await queries.call(RobotService.method.patch, { ref: ref(robot.id), cellNull: true, dateUpdated: now.dateUpdated })
		expect(row(robot.id)).not.toHaveProperty('cell')
		expect(row(robot.id)?.keeper).toBe('ops@example.com')
	})

	it('clears what a watch item came without', { timeout: 30_000 }, async () => {
		const { robot } = await kept()
		const req = { filters: [{ ref: ref(robot.id) }] }
		const e = queries.get(RobotService.method.list, req)
		await settled(e.key)
		expect(row(robot.id)).toHaveProperty('dateAttested')

		// Past the query layer, so only the watch can say it.
		await patch(robot.id, { dateAttestedNull: true })

		await until(() => row(robot.id) !== undefined && !('dateAttested' in row(robot.id)!))
		expect(row(robot.id)?.keeper).toBe('ops@example.com')
	})

	it('writes a neighbour by what its edge asked of it', { timeout: 30_000 }, async () => {
		const outer = await cell()
		const inner = await cell(outer.id)
		const c = createClient(RobotService, transport)
		const robot = await c.add({
			tenant: { key: { case: 'id', value: await tenantId() } },
			cell: { key: { case: 'id', value: inner.id } },
			alias: slug('nb'),
		})

		await read(CellService.method.get, { ref: ref(inner.id) })
		expect(store.row(Cell.typeName, inner.id)?.['within']).toBe(key(outer.id))

		await read(RobotService.method.get, { ref: ref(robot.id), select: { cell: { alias: true } } })
		const got = store.row(Cell.typeName, inner.id)
		expect(got?.alias).toBe(inner.alias)
		expect(got?.['within']).toBe(key(outer.id))
		expect(got?.['tenant']).toBe(key(await tenantId()))
	})
})

describe('a query nobody is drawing rests', () => {
	it('is not revalidated at rest, and is read once when drawn again', { timeout: 30_000 }, async () => {
		let lists = 0
		const q = new Queries(
			store,
			counting((kind, method) => {
				if (kind === 'unary' && method === 'List') lists++
			}),
			entities,
		)

		const req = { filters: [], size: 100 }
		const e = q.get(RobotService.method.list, req, { watch: false })
		const off = q.subscribe(e.key, () => {})
		await until(() => q.get(RobotService.method.list, req, { watch: false }).state === 'ok')
		expect(lists).toBe(1)

		// The last listener lets go, which is a page navigating away. The
		// answer stays; the reading stops.
		off()

		// A write that grows this list. Re-reading it now would be a call for
		// a screen that is not there, so the write must not make one.
		await q.call(RobotService.method.add, {
			tenant: { key: { case: 'id', value: await tenantId() } },
			alias: named('r'),
		})
		await new Promise((ok) => setTimeout(ok, 200))
		expect(lists).toBe(1)

		// Coming back is the moment to find out whether the held answer is
		// still true -- once, not once per write that happened while away.
		q.subscribe(e.key, () => {})
		await until(() => lists === 2)
		await new Promise((ok) => setTimeout(ok, 200))
		expect(lists).toBe(2)
	})
})

/**
 * `Queries.raw` is for a caller whose subject is the store itself.
 *
 * Every other read here ends in `store.put`, which is what makes a page right
 * after a write it did not make. A caller showing what the server says beside
 * what this side believes needs the opposite: asking must not be what makes
 * them agree.
 */
describe('the transport, without the bookkeeping', () => {
	it('answers without writing what it read into the store', async () => {
		const made = await add(named('raw'))

		// Nothing has drawn this row, so the store has never heard of it.
		expect(store.row(Robot.typeName, made.id)).toBeUndefined()

		const c = createClient(RobotService, queries.raw)
		const got = await c.list({ filters: [{ ref: { key: { case: 'id', value: made.id } } }] })

		expect(got.items.map((v) => v.alias)).toEqual([made.alias])
		expect(store.row(Robot.typeName, made.id), 'reading it is what put it there').toBeUndefined()
	})

	it('is the same transport the queries themselves use', async () => {
		const made = await add(named('raw'))

		// The other half: through `get`, the answer does land -- so the test
		// above is about which path was taken and not about a query that
		// failed to arrive.
		const e = queries.get(RobotService.method.list, {
			filters: [{ ref: { key: { case: 'id', value: made.id } } }],
		})
		queries.subscribe(e.key, () => {})
		await until(() => queries.get(RobotService.method.list, { filters: [{ ref: { key: { case: 'id', value: made.id } } }] }).state === 'ok')

		expect(store.row(Robot.typeName, made.id)).toBeDefined()
	})
})
