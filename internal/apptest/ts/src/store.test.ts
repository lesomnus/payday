/**
 * The store, over this app's own generated declarations.
 *
 * It is here rather than in payday's package because what is worth testing is
 * the pair: a runtime written once, and declarations a generator wrote from a
 * real schema. A test with a hand-written declaration would be a test of the
 * runtime against a fixture somebody chose to suit it.
 */

import { create, type MessageInitShape } from '@bufbuild/protobuf'
import { timestampFromDate } from '@bufbuild/protobuf/wkt'
import { beforeEach, describe, expect, it } from 'vitest'

import { pdid } from '@lesomnus/payday'
import { key, Store, type Selected } from '@lesomnus/payday/store'

import { entities, Audit, Cell, Robot, Tenant } from '../gen/entities.js'
import { CellSchema, RobotSchema, type Robot as RobotMsg } from '../gen/app/robot_pb.js'
import { RobotSelectSchema } from '../gen/app/robot_svc_pb.js'
import { TenantSchema } from '../gen/app/payday/tenant_pb.js'
import { CellDomain, RobotDomain, TenantDomain } from '../gen/domains.js'

let store: Store
let n = 0

beforeEach(() => {
	store = Store.open(entities, { name: 'apptest', identity: `t${n++}` })
})

/** a robot, with a tenant nested the way the server sends one. */
function robot(alias: string, at: Date, tenant?: { id: Uint8Array; alias: string }): RobotMsg {
	const t = tenant ?? { id: pdid.newId(TenantDomain).bytes, alias: 'acme' }

	return create(RobotSchema, {
		id: pdid.newId(RobotDomain).bytes,
		alias,
		dateUpdated: timestampFromDate(at),
		tenant: create(TenantSchema, { id: t.id, alias: t.alias }),
	})
}

/** selected is a robot's select, as a request carries one. */
function selected(v: MessageInitShape<typeof RobotSelectSchema>): Selected {
	return { schema: RobotSelectSchema, select: create(RobotSelectSchema, v) }
}

describe('a store holds rows and not replies', () => {
	it('takes a nested response apart', () => {
		const v = robot('arm-01', new Date())
		store.put(Robot.typeName, v)

		// The robot is a row with a key where its tenant was.
		const row = store.row(Robot.typeName, v.id)
		expect(row).toBeDefined()
		expect(row?.alias).toBe('arm-01')
		expect(row?.['tenant']).toBeUndefined()
		expect(row?.['tenantId']).toBeTypeOf('string')

		// And the tenant is a row of its own, once, in its own table -- which is
		// what makes a rename land everywhere rather than in one of six copies.
		const tenants = store.all(Tenant.typeName)
		expect(tenants).toHaveLength(1)
		expect(tenants[0]?.alias).toBe('acme')
	})

	it('reads a row back as the message it came from', () => {
		const v = robot('arm-01', new Date())
		store.put(Robot.typeName, v)

		const got = store.get<RobotMsg>(Robot.typeName, v.id)
		expect(got?.alias).toBe('arm-01')
		expect(pdid.from(got!.id).toString()).toBe(pdid.from(v.id).toString())

		// The neighbour comes back as a reference and not as a copy: reading it
		// is one lookup by primary key, rather than a join nobody asked for.
		expect(got?.tenant?.id).toBeDefined()
		expect(got?.tenant?.alias).toBe('')
	})

	it('keeps one copy of a row two responses carried', () => {
		const t = { id: pdid.newId(TenantDomain).bytes, alias: 'acme' }
		store.put(Robot.typeName, robot('arm-01', new Date(), t), robot('arm-02', new Date(), t))

		expect(store.all(Tenant.typeName).length).toBe(1)
		expect(store.all(Robot.typeName).length).toBe(2)
	})
})

describe('two answers about one row are put in order', () => {
	it('a stale answer does not overwrite a fresh one', () => {
		const early = robot('arm-01', new Date('2026-01-01T00:00:00Z'))

		const late = create(RobotSchema, {
			...early,
			alias: 'renamed',
			dateUpdated: timestampFromDate(new Date('2026-01-02T00:00:00Z')),
		})

		// The late one first, and the early one after it -- which is what a
		// snapshot racing an event looks like, and what an outbox draining after
		// a restart looks like.
		store.put(Robot.typeName, late)
		store.put(Robot.typeName, early)

		const got = store.get<RobotMsg>(Robot.typeName, early.id)
		expect(got?.alias).toBe('renamed')
	})

	it('a fresh answer does overwrite a stale one', () => {
		const early = robot('arm-01', new Date('2026-01-01T00:00:00Z'))
		const late = create(RobotSchema, {
			...early,
			alias: 'renamed',
			dateUpdated: timestampFromDate(new Date('2026-01-02T00:00:00Z')),
		})

		store.put(Robot.typeName, early)
		store.put(Robot.typeName, late)

		const got = store.get<RobotMsg>(Robot.typeName, early.id)
		expect(got?.alias).toBe('renamed')
	})

	it('a partial answer does not erase what it was not asked for', () => {
		const v = robot('arm-01', new Date('2026-01-01T00:00:00Z'))
		store.put(Robot.typeName, v)

		// What a request that selected only the name looks like coming back.
		const thin = create(RobotSchema, {
			id: v.id,
			alias: 'renamed',
			dateUpdated: timestampFromDate(new Date('2026-01-02T00:00:00Z')),
		})
		store.answer(Robot.typeName, selected({ alias: true, dateUpdated: true }), thin)

		const row = store.row(Robot.typeName, v.id)
		expect(row?.alias).toBe('renamed')
		expect(row?.['tenantId']).toBeTypeOf('string')
		expect(row?.['tenantId']).not.toBe('')
	})

	it('a reference-only neighbour does not replace the whole one', () => {
		const t = { id: pdid.newId(TenantDomain).bytes, alias: 'acme' }
		store.put(Robot.typeName, robot('arm-01', new Date(), t))

		// A second robot whose tenant came back as nothing but its identifier,
		// which is what a request that did not select it looks like. Storing
		// that as if it were the row would leave the tenant nameless.
		const bare = create(RobotSchema, {
			id: pdid.newId(RobotDomain).bytes,
			alias: 'arm-02',
			dateUpdated: timestampFromDate(new Date()),
			tenant: create(TenantSchema, { id: t.id }),
		})
		store.put(Robot.typeName, bare)

		const tenants = store.all(Tenant.typeName)
		expect(tenants).toHaveLength(1)
		expect(tenants[0]?.alias).toBe('acme')
	})
})

describe('a reply says what it was asked', () => {
	const t1 = new Date('2026-01-01T00:00:00Z')
	const t2 = new Date('2026-01-02T00:00:00Z')

	/** whole is a robot as a read with no select answers it: every field, and each edge. */
	function whole(at: Date): RobotMsg {
		return create(RobotSchema, {
			...robot('arm-01', at),
			keeper: 'ops@example.com',
			dateAttested: timestampFromDate(t1),
			cell: create(CellSchema, { id: pdid.newId(CellDomain).bytes }),
		})
	}

	/** thin is the same robot carrying only what is given, at `at`. */
	function thin(v: RobotMsg, at: Date, more: { alias?: string } = {}): RobotMsg {
		return create(RobotSchema, { id: v.id, dateUpdated: timestampFromDate(at), ...more })
	}

	for (const [said, at] of [
		['newer', t2],
		['at the same version', t1],
	] as const) {
		it(`keeps what a narrower select did not ask for, ${said}`, () => {
			const v = whole(t1)
			store.put(Robot.typeName, v)

			store.answer(Robot.typeName, selected({ alias: true, dateUpdated: true }), thin(v, at, { alias: 'renamed' }))

			const row = store.row(Robot.typeName, v.id)
			expect(row?.alias).toBe('renamed')

			// A scalar, an edge and a moment, none of which it asked for: what
			// the message reads there is its default, and the store does not
			// take that for an answer.
			expect(row?.keeper).toBe('ops@example.com')
			expect(row?.['cellId']).toBe(key(v.cell!.id))
			expect(row?.['tenantId']).toBe(key(v.tenant!.id))
			expect(store.get<RobotMsg>(Robot.typeName, v.id)?.dateAttested?.seconds).toBe(v.dateAttested?.seconds)
		})
	}

	it('clears an edge and a moment it asked for and did not get', () => {
		const v = whole(t1)
		store.put(Robot.typeName, v)

		store.answer(Robot.typeName, selected({ cell: {}, dateAttested: true, dateUpdated: true }), thin(v, t2))

		const row = store.row(Robot.typeName, v.id)
		expect(row).not.toHaveProperty('cellId')
		expect(row).not.toHaveProperty('dateAttested')

		// Read back as the message, they are unset rather than empty.
		const got = store.get<RobotMsg>(Robot.typeName, v.id)
		expect(got?.cell).toBeUndefined()
		expect(got?.dateAttested).toBeUndefined()

		// And what it did not ask for is what it was.
		expect(row?.keeper).toBe('ops@example.com')
		expect(row?.['tenantId']).toBe(key(v.tenant!.id))
	})

	it('asks for every column with `all`, and for an edge only as its reference', () => {
		const v = whole(t1)
		store.put(Robot.typeName, v)

		// `all` with no select of its own for an edge reads the edge's key,
		// which is the reference: so an edge that came back with none is
		// cleared, as a column is.
		store.answer(Robot.typeName, selected({ all: true }), thin(v, t2, { alias: 'renamed' }))

		const row = store.row(Robot.typeName, v.id)
		expect(row?.alias).toBe('renamed')
		expect(row?.keeper).toBe('')
		expect(row).not.toHaveProperty('cellId')
		expect(row).not.toHaveProperty('dateAttested')
	})

	it('reads a message with nothing said of it as the whole row', () => {
		const v = whole(t1)
		store.put(Robot.typeName, v)

		// `put` is what a reply to a request with no select is, and such a
		// reply is every field: one that did not come is one that is not there.
		store.put(Robot.typeName, thin(v, t2, { alias: 'renamed' }))

		const row = store.row(Robot.typeName, v.id)
		expect(row?.alias).toBe('renamed')
		expect(row?.keeper).toBe('')
		expect(row).not.toHaveProperty('cellId')
		expect(row).not.toHaveProperty('tenantId')
		expect(row).not.toHaveProperty('dateAttested')
	})

	it('clears what a watch item carries no more of', () => {
		const v = whole(t1)
		store.put(Robot.typeName, v)

		const w = create(RobotSchema, { ...v, dateUpdated: timestampFromDate(t2) })
		w.dateAttested = undefined
		w.cell = undefined
		store.apply(Robot.typeName, [{ id: v.id, value: w }])

		const row = store.row(Robot.typeName, v.id)
		expect(row).not.toHaveProperty('dateAttested')
		expect(row).not.toHaveProperty('cellId')
		expect(row?.keeper).toBe('ops@example.com')
	})

	it('writes a neighbour by what its edge asked of it', () => {
		const tenant = pdid.newId(TenantDomain).bytes
		const outer = pdid.newId(CellDomain).bytes
		const c = create(CellSchema, {
			id: pdid.newId(CellDomain).bytes,
			alias: 'bay-1',
			tenant: create(TenantSchema, { id: tenant }),
			within: create(CellSchema, { id: outer }),
		})
		store.put(Cell.typeName, c)

		const v = whole(t1)
		v.cell = create(CellSchema, { id: c.id, alias: 'bay-2' })
		store.answer(Robot.typeName, selected({ alias: true, dateUpdated: true, cell: { alias: true } }), v)

		// The cell is a row of its own, and its edge's select asked it for its
		// alias and nothing else.
		const row = store.row(Cell.typeName, c.id)
		expect(row?.alias).toBe('bay-2')
		expect(row?.['tenantId']).toBe(key(tenant))
		expect(row?.['withinId']).toBe(key(outer))
	})

	it('does not write a neighbour that came back as its key alone', () => {
		const c = create(CellSchema, { id: pdid.newId(CellDomain).bytes, alias: 'bay-1' })
		store.put(Cell.typeName, c)

		// An edge asked for whose row the caller may not see: the server
		// answers it as the reference, and the neighbour is not a row that
		// lost its alias.
		const v = whole(t1)
		v.cell = create(CellSchema, { id: c.id })
		store.answer(Robot.typeName, selected({ dateUpdated: true, cell: { alias: true } }), v)

		expect(store.row(Robot.typeName, v.id)?.['cellId']).toBe(key(c.id))
		expect(store.row(Cell.typeName, c.id)?.alias).toBe('bay-1')
	})

	it('writes nothing from an older reply, nor from one with no version over one with', () => {
		const v = whole(t2)
		store.put(Robot.typeName, v)

		store.answer(Robot.typeName, selected({ alias: true, cell: {}, dateUpdated: true }), thin(v, t1, { alias: 'old' }))
		store.answer(Robot.typeName, selected({ alias: true, cell: {} }), create(RobotSchema, { id: v.id, alias: 'none' }))
		store.put(Robot.typeName, create(RobotSchema, { id: v.id, alias: 'none' }))

		const row = store.row(Robot.typeName, v.id)
		expect(row?.alias).toBe('arm-01')
		expect(row?.['cellId']).toBe(key(v.cell!.id))
	})
})

describe('a watch keeps it up to date', () => {
	it('writes what an item carries', () => {
		const v = robot('arm-01', new Date())
		store.apply(Robot.typeName, [{ id: v.id, value: v }])

		expect((store.get<RobotMsg>(Robot.typeName, v.id))?.alias).toBe('arm-01')
	})

	it('takes a row away when the value is absent', () => {
		const v = robot('arm-01', new Date())
		store.put(Robot.typeName, v)

		// Which is the whole of how a removal is said: the row is named, the
		// value is not there, and the RPC that did it says what happened. There
		// is no tombstone to recognise.
		store.apply(Robot.typeName, [{ id: v.id }])

		expect(store.get(Robot.typeName, v.id)).toBeUndefined()
	})
})

describe('a store belongs to whoever it was opened for', () => {
	it('another credential is another store', () => {
		const v = robot('arm-01', new Date())
		store.put(Robot.typeName, v)

		const other = Store.open(entities, { name: 'apptest', identity: 'somebody-else' })

		// Nothing leaked -- the server never sent this to them. What is wrong
		// without this is the screen: rows a narrowed credential can no longer
		// read, still drawn.
		expect(other.get(Robot.typeName, v.id)).toBeUndefined()

		other.forget()
	})

	it('forgetting throws the copy away', () => {
		const v = robot('arm-01', new Date())
		store.put(Robot.typeName, v)

		let told = 0
		store.subscribe([store.rowKey(Robot.typeName, v.id)], () => told++)

		store.forget()

		expect(store.get(Robot.typeName, v.id)).toBeUndefined()

		// And everything drawn from those rows hears about it, because a screen
		// drawn from rows that are gone is a screen showing what is not there.
		expect(told).toBe(1)
	})
})

describe('which columns hold an identifier', () => {
	// The whole reason `ids` is generated rather than worked out: `bytes` is
	// all a descriptor says, and every sixteen bytes can be read as a uuid --
	// so anything deciding from the value prints a trace as somebody's row.
	it('is what the schema declared a uuid, and not what merely looks like one', () => {
		expect(Audit.ids).toContain('id')
		expect(Audit.ids, 'not only the one called `id`').toContain('actorId')
		expect(Audit.ids).toContain('objectId')

		// Sixteen bytes of OpenTelemetry, declared `bytes` and nothing more.
		expect(Audit.ids, 'a trace is not a row anybody can look up').not.toContain('traceId')
		expect(Audit.ids, 'a marshalled document is not an identifier').not.toContain('patch')
	})

	it('says which field a person names a row by', () => {
		// So that something holding a reference can show `acme` instead of the
		// sixteen bytes the row is actually named by.
		expect(Tenant.alias).toBe('alias')
		expect(Robot.alias).toBe('alias')
	})

	it('says which one names the row', () => {
		// Generated rather than assumed: a table linking the column called
		// `id` would be reading a name to decide what it means.
		expect(Audit.key).toBe('id')
		expect(Robot.key).toBe('id')
	})
})

describe('what a declaration says, and what it deliberately does not', () => {
	it('carries no index, because nothing on this side could use one', () => {
		// The server's `indexes:` used to be here, written the way Dexie takes
		// them. Nothing ever read it: rows are reached by identifier, and order
		// and membership are the server's answers. An index here would only
		// serve a query over whatever this store happens to hold, which would
		// answer a different question confidently.
		expect(Robot).not.toHaveProperty('index')

		// What is left is what protobuf does not say **here**: four the store
		// reads, `service`, which protobuf does say and says in another file,
		// and two the store does not read at all -- `ids` and `key`, which are
		// for a caller that has to *show* a row. `bytes` is all a descriptor
		// says about a column the schema declared a uuid, and a field called
		// `id` is a convention rather than a fact. So a declaration is where
		// the two halves meet. And `secrets`, which no row holds -- the server
		// never answers with one -- and a request can: the query layer reads it
		// to refuse keeping a write on disk with a secret in it.
		//
		// `erased`, `ref` and `select` came with the ORM's half of a
		// declaration, which protoc-gen-orm-ts writes, and this store reads none
		// of the three: they are which field says a row was erased, and the
		// contract's own messages for naming a row and asking for part of one.
		//
		// The list is written out rather than counted so that a field arriving without a
		// reason has to be added to this line by somebody.
		expect(Object.keys(Robot).sort()).toEqual([
			'alias',
			'domain',
			'erased',
			'ids',
			'key',
			'ref',
			'refs',
			'schema',
			'secrets',
			'select',
			'service',
			'typeName',
			'version',
		])
	})
})

describe('a change tells whoever is drawing it', () => {
	it('says so when a row is written', () => {
		const v = robot('arm-01', new Date('2026-01-01T00:00:00Z'))
		store.put(Robot.typeName, v)

		let told = 0
		store.subscribe([store.rowKey(Robot.typeName, v.id)], () => told++)

		store.put(
			Robot.typeName,
			create(RobotSchema, {
				...v,
				alias: 'renamed',
				dateUpdated: timestampFromDate(new Date('2026-01-02T00:00:00Z')),
			}),
		)

		expect(told).toBe(1)
		expect(store.get<RobotMsg>(Robot.typeName, v.id)?.alias).toBe('renamed')
	})

	it('says nothing when the answer was stale', () => {
		const late = robot('arm-01', new Date('2026-01-02T00:00:00Z'))
		store.put(Robot.typeName, late)

		let told = 0
		store.subscribe([store.rowKey(Robot.typeName, late.id)], () => told++)

		// The one that lost the ordering. Nothing changed, so nothing rendered:
		// a store that told its subscribers about every arrival would redraw the
		// page for answers it decided to ignore.
		store.put(
			Robot.typeName,
			create(RobotSchema, {
				...late,
				alias: 'older',
				dateUpdated: timestampFromDate(new Date('2026-01-01T00:00:00Z')),
			}),
		)

		expect(told).toBe(0)
	})

	it('says it once for a response carrying many rows', () => {
		const t = { id: pdid.newId(TenantDomain).bytes, alias: 'acme' }
		store.put(Robot.typeName, robot('arm-01', new Date(), t))

		let told = 0
		store.subscribe([store.rowKey(Tenant.typeName, t.id)], () => told++)

		// Twenty rows all naming the same tenant is one change to a screen. A
		// subscriber told twenty times renders nineteen frames nobody asked for.
		store.put(
			Robot.typeName,
			...Array.from({ length: 20 }, (_, i) => robot(`arm-${i}`, new Date(), { ...t, alias: 'renamed' })),
		)

		expect(told).toBe(1)
	})

	it('says so when a watch takes a row away', () => {
		const v = robot('arm-01', new Date())
		store.put(Robot.typeName, v)

		let told = 0
		store.subscribe([store.rowKey(Robot.typeName, v.id)], () => told++)

		store.apply(Robot.typeName, [{ id: v.id }])

		expect(told).toBe(1)
		expect(store.get(Robot.typeName, v.id)).toBeUndefined()
	})

	it('stops when the subscription does', () => {
		const v = robot('arm-01', new Date('2026-01-01T00:00:00Z'))
		store.put(Robot.typeName, v)

		let told = 0
		const off = store.subscribe([store.rowKey(Robot.typeName, v.id)], () => told++)
		off()

		store.apply(Robot.typeName, [{ id: v.id }])

		expect(told).toBe(0)
	})
})
