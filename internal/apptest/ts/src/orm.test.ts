/**
 * What `@lesomnus/payday/orm` gives an app, over this app's own declarations.
 *
 * It is `@protobuf-orm/runtime`'s and is tested there. What is asked here is that
 * payday's declarations, which say more than the ORM's, are taken as they are.
 */

import { create } from '@bufbuild/protobuf'
import { timestampFromDate } from '@bufbuild/protobuf/wkt'
import { expect, it } from 'vitest'

import { pdid } from '@lesomnus/payday'
import { entityMap, keyOf, patchOf, picks, refOf, refsOf, uuid, versioned } from '@lesomnus/payday/orm'
import { key, Store } from '@lesomnus/payday/store'

import { RobotSchema } from '../gen/app/robot_pb.js'
import { RobotGetRequestSchema, RobotPatchRequestSchema, RobotRefSchema } from '../gen/app/robot_svc_pb.js'
import { RobotDomain } from '../gen/domains.js'
import { entities, Robot } from '../gen/entities.js'

const id = pdid.newId(RobotDomain).bytes
const robot = create(RobotSchema, { id, alias: 'arm-01', dateUpdated: timestampFromDate(new Date('2026-01-01T00:00:00Z')) })
const ref = create(RobotRefSchema, { key: { case: 'id', value: id } })
const all = entityMap(entities)

it('names a row, as it came and as the store holds it', () => {
	const store = Store.open(entities, { name: 'orm', identity: 'x' })
	store.put(Robot.typeName, robot)
	const row = store.row(Robot.typeName, id)!

	expect(keyOf(Robot, robot)).toBe(key(id))
	expect(keyOf(Robot, row)).toBe(key(id))
	expect(refOf(Robot, row)).toEqual(ref)
	expect(refsOf(Robot, robot, all)).toContainEqual(ref)
	expect(picks(Robot, ref, robot, all)).toBe(true)
	expect(uuid.text(id)).toBe(pdid.from(id).toString())
})

it('writes the patch of one, at the version it was read at', () => {
	expect(patchOf(Robot, RobotPatchRequestSchema, robot, { alias: 'arm-02' }, { clear: ['cell'] })).toEqual(
		create(RobotPatchRequestSchema, { ref, alias: 'arm-02', cellNull: true, dateUpdated: robot.dateUpdated! }),
	)
	expect(() => patchOf(Robot, RobotPatchRequestSchema, create(RobotSchema, { id }), {})).toThrow('dateUpdated')
})

it('asks for the version of what a select reads', () => {
	const req = versioned(RobotGetRequestSchema, create(RobotGetRequestSchema, { ref, select: { alias: true } }), all)
	expect(req.select?.dateUpdated).toBe(true)
})
