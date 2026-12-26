/**
 * The local store, which is layer 3 of the client and the last layer payday
 * takes a position on.
 *
 * It is opened over the declarations `pd gen --ts` writes, and everything it
 * does is written once rather than per entity -- see [EntityDesc] for why that
 * is the whole design.
 *
 *   import { Store } from '@lesomnus/payday/store'
 *   import { entities, Robot } from './gen/entities.js'
 *
 *   const store = Store.open(entities, { name: 'acme', identity: await identityOf(token) })
 *   store.put(Robot.typeName, await client.robot.get({ ref }))
 *
 * A `Get` with no select answers the whole row, which is what `put` writes. One
 * that carried a select goes in by `answer`, told what it asked -- the version
 * among it, or the row replaces none the store holds (see [newer]):
 *
 *   const select = create(RobotSelectSchema, { alias: true, dateUpdated: true })
 *   store.answer(Robot.typeName, { schema: RobotSelectSchema, select }, await client.robot.get({ ref, select }))
 *
 * @module
 */

export { Store, WRITES, roundtrip } from './store.js'
export type { Key, Opts } from './store.js'
export { Writes } from './writes.js'
export { identityOf } from './identity.js'
export { key, bytes } from './desc.js'
export type { EntityDesc, RefDesc, Row } from './desc.js'
export { flatten, newer } from './flat.js'
export type { Selected } from './flat.js'
export type { Changes, Disk, Held, Hold, Queue, Queued, Refusal } from './disk.js'

export { DeviceQueue } from './device.js'
export type { DeviceOpts, Presence, Representation } from './device.js'
