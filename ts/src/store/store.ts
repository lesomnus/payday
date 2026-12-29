/**
 * The ORM's store, under payday's name.
 *
 * What is payday's here is two values: that a kept write remembers a [Meta], and
 * that what a store holds outside the page is named under [PREFIX]. An app says
 * neither, since a mirror opened under one name and a lock taken under another
 * is a store that two pages do not share.
 *
 * @module
 */

import { Store as Orm, type Disk as OrmDisk, type Opts as OrmOpts, type Queue as OrmQueue, type Queued as OrmQueued } from '@protobuf-orm/runtime/store'

import type { EntityDesc } from './desc.js'
import type { Meta } from './meta.js'

/** PREFIX is what the names of payday's databases and locks begin with. */
export const PREFIX = 'payday'

/** Opts is what a store is opened with; see [identityOf] for its `identity`. */
export type Opts = Omit<OrmOpts<Meta>, 'prefix'>

/** Queued is one write a mirror keeps, with what payday remembers of it. */
export type Queued = OrmQueued<Meta>

/** Queue is where such writes are kept. */
export type Queue = OrmQueue<Meta>

/** Disk is a mirror of a store; see `@lesomnus/payday/store/idb`. */
export type Disk = OrmDisk<Meta>

/** Store is every entity of one app, for one caller, over what payday declares of them. */
export class Store extends Orm<Meta, EntityDesc> {
	protected constructor(entities: readonly EntityDesc[], opts: Opts) {
		super(entities, { ...opts, prefix: PREFIX })
	}

	/**
	 * open is the store of one caller. Told nothing of a disk, it lives as long
	 * as the page. It is the ORM's, said again so that a `prefix` is refused and
	 * not ignored.
	 */
	static override open(entities: readonly EntityDesc[], opts: Opts): Store {
		return new Store(entities, opts)
	}
}
