/**
 * What a generated entity declaration says, with what only payday says of one.
 *
 * What the ORM's schema says -- the key, the version, the edges, the contract --
 * is `@protobuf-orm/runtime`'s, and so is everything that reads it. The three
 * below are read by payday, or by an app, and by nothing under it.
 *
 * @module
 */

import type { EntityDesc as Orm } from '@protobuf-orm/runtime'

/** EntityDesc is one entity, as `pd gen --ts` declares it. */
export interface EntityDesc extends Orm {
	/** The byte an identifier of this entity carries; see `@lesomnus/payday/pdid`. */
	readonly domain: number

	/**
	 * The field a **person** names a row of this entity by, when it has one.
	 *
	 * `alias` where it is there at all, which is the same field the wall's
	 * slugs are made of -- `@acme/arm-01` is a tenant's and a robot's. It is
	 * here so that something holding a reference can show what the row is
	 * called instead of the sixteen bytes it is named by, which is what a
	 * uuid is good for and a person is not.
	 */
	readonly alias?: string

	/**
	 * The fields declared `(payday.field).secret` -- written, and never
	 * answered with -- as protobuf-es names them.
	 *
	 * No row this store holds has one, because the server never sends it. What
	 * can hold one is a **request**, and [Queries.send] keeps a request on disk
	 * until there is somebody to send it to; so it reads this and refuses a
	 * write that carries one, rather than leave a secret waiting in the clear.
	 * Absent for an entity with none, which is nearly every entity.
	 */
	readonly secrets?: readonly string[]
}
