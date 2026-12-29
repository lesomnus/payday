/**
 * What this app's declarations say, and that the store is opened over them.
 *
 * The store is `@protobuf-orm/runtime`'s and is tested there, over a schema of
 * its own. What is here is the pair: the declarations a generator wrote from a
 * real payday schema, and the store payday gives an app.
 */

import { create } from '@bufbuild/protobuf'
import { timestampFromDate } from '@bufbuild/protobuf/wkt'
import { describe, expect, it } from 'vitest'

import { pdid } from '@lesomnus/payday'
import { key, Store } from '@lesomnus/payday/store'

import { entities, Audit, Robot, Tenant } from '../gen/entities.js'
import { RobotSchema } from '../gen/app/robot_pb.js'
import { TenantSchema } from '../gen/app/payday/tenant_pb.js'
import { RobotDomain, TenantDomain } from '../gen/domains.js'

describe('a store holds rows and not replies', () => {
	it('takes a nested response apart', () => {
		const store = Store.open(entities, { name: 'apptest', identity: 'nested' })
		const v = create(RobotSchema, {
			id: pdid.newId(RobotDomain).bytes,
			alias: 'arm-01',
			dateUpdated: timestampFromDate(new Date()),
			tenant: create(TenantSchema, { id: pdid.newId(TenantDomain).bytes, alias: 'acme' }),
		})
		store.put(Robot.typeName, v)

		// The robot is a row with a key where its tenant was.
		const row = store.row(Robot.typeName, v.id)
		expect(row).toBeDefined()
		expect(row?.alias).toBe('arm-01')
		expect(row?.['tenant']).toBe(key(v.tenant!.id))

		// And the tenant is a row of its own, once, in its own table -- which is
		// what makes a rename land everywhere rather than in one of six copies.
		const tenants = store.all(Tenant.typeName)
		expect(tenants).toHaveLength(1)
		expect(tenants[0]?.alias).toBe('acme')
	})
})

describe('the store is a class of payday\'s', () => {
	it('is one an app can tell, and answers with what payday declares', () => {
		const store = Store.open(entities, { name: 'apptest', identity: 'class' })
		expect(store).toBeInstanceOf(Store)
		expect(store.desc(Robot.typeName).domain).toBe(Robot.domain)
		expect(store.entities.get(Tenant.typeName)?.alias).toBe('alias')
	})

	it('has the prefix it has, whatever it is told', () => {
		// @ts-expect-error a store and its mirror are under one prefix, and it is not an app's to say
		expect(Store.open(entities, { name: 'apptest', identity: 'prefix', prefix: 'mine' }).prefix).toBe('payday')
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
		// them. Nothing ever read it: rows are reached by key, and order
		// and membership are the server's answers. An index here would only
		// serve a query over whatever this store happens to hold, which would
		// answer a different question confidently.
		expect(Robot).not.toHaveProperty('index')

		// What is left is what protobuf does not say **here**. The ORM's half,
		// which protoc-gen-orm-ts writes, is what the store and the queries go
		// by: the key, the version and the edges of a row, and the contract's own
		// messages for naming one and asking for part of one. `service` is
		// something protobuf does say, and says in another file. Two of it
		// nothing reads, and are for a caller that has to *show* a row: `erased`,
		// and `ids`, since `bytes` is all a descriptor says about a column the
		// schema declared a uuid.
		//
		// payday's half is `domain`, `alias`, and `secrets`, which no row holds --
		// the server never answers with one -- and a request can: the query layer
		// reads it to refuse keeping a write on disk with a secret in it.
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
