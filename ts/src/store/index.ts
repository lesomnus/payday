/**
 * The local store, which is layer 3 of the client and the last layer payday
 * takes a position on.
 *
 * It is `@protobuf-orm/runtime`'s, opened over the declarations `pd gen --ts`
 * writes. What is payday's is what is in this directory: what else a declaration
 * says ([EntityDesc]), whose store it is ([identityOf]), and a device several
 * people take turns at ([DeviceQueue]).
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

export { Store } from './store.js'
export type { Disk, Opts, Queue, Queued } from './store.js'
export { identityOf } from './identity.js'
export type { EntityDesc } from './desc.js'

export { DeviceQueue } from './device.js'
export type { DeviceOpts, Presence, Representation } from './device.js'

// The rest of the ORM's store, as it is.
export { bytes, flatten, key, newer, roundtrip, Writes, WRITES } from '@protobuf-orm/runtime/store'
export type { Change, Changes, Held, Hold, Key, KeyValue, RefDesc, Refusal, Row, Selected } from '@protobuf-orm/runtime/store'
