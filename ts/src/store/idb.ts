/**
 * The mirror of a store on IndexedDB, which is `@protobuf-orm/runtime/store/idb`
 * with its databases named under payday's prefix; see [PREFIX].
 *
 *   const at = { name: 'acme', identity: await identityOf(token) }
 *   const store = Store.open(entities, { ...at, disk: await openDisk(entities, at) })
 *   await store.hydrate()
 *
 * @module
 */

import * as orm from '@protobuf-orm/runtime/store/idb'

import type { EntityDesc } from './desc.js'
import type { Meta } from './meta.js'
import { PREFIX, type Disk, type Queue } from './store.js'

export type { DiskOpts } from '@protobuf-orm/runtime/store/idb'

/** At is which store this is the mirror of; the same shape [Store.open] takes. */
export type At = Omit<orm.At, 'prefix'>

const under = (at: At): orm.At => ({ name: at.name, identity: at.identity, prefix: PREFIX })

/** openDisk is the mirror of one caller's store, `payday/<name>:<identity>`, ready to read. */
export function openDisk(entities: readonly EntityDesc[], at: At, opts?: orm.DiskOpts): Promise<Disk> {
	return orm.openDisk<Meta>(entities, under(at), opts)
}

/**
 * openQueue is a device's queue, `payday-queue/<name>:<identity>`, for a
 * [DeviceQueue]. No mirror is deleted with it.
 */
export function openQueue(at: At): Promise<Queue & { close(): void }> {
	return orm.openQueue<Meta>(under(at))
}

/** deleteDisk removes one caller's mirror entirely, for a test or a wipe. */
export function deleteDisk(at: At): Promise<void> {
	return orm.deleteDisk(under(at))
}

/**
 * deleteOtherDisks removes every mirror of this app but the one for `at`, and the
 * writes other callers never sent with them: what a page calls once it knows
 * whose store it is opening. It never rejects.
 */
export function deleteOtherDisks(at: At): Promise<void> {
	return orm.deleteOtherDisks(under(at))
}
