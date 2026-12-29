/** What [Queries.send] will not leave on a disk. */

import { isFieldSet, type DescMessage, type DescMethod, type Message } from '@bufbuild/protobuf'

import type { EntityDesc } from '../store/index.js'
import { nameOf, type Keepable } from './engine/queue.js'
import { itemsOf } from './query.js'

/**
 * PATCH is the document a generated `Apply` carries; see [keepsNoSecret] for why
 * a queued one is read by it.
 */
const PATCH = 'patch.Patch'

/**
 * keepsNoSecret throws for a request that sets a field the method's entity
 * declares a secret; see [Queries.send].
 *
 * By name, because that is what a request has of its entity: the contract
 * carries an entity's fields under their own names, and not their options.
 *
 * Except for a patch, which is refused by what it is. A `patch.Patch` names
 * what it writes by field number, by name, by JSON name, as whichever member
 * of a oneof happens to be set, or as a whole message assigned at once --
 * and the server's `Apply` maps every one of those onto the entity's
 * columns, the secret ones included. Telling here that a document leaves a
 * secret alone would be reading it as the server does, and a reading that
 * misses one shape keeps a secret on disk; so a patch to an entity that
 * keeps one waits for nobody, and goes with [Queries.call].
 */
export function keepsNoSecret(entities: readonly EntityDesc[]): Keepable {
	return (method, req) => {
		// An `AddMany` carries the request of an `Add` for each row it writes,
		// and a secret one of them sets would wait on disk the same as one a
		// request of its own did.
		const many = itemsOf(method, req)
		const asked: [DescMessage, Message][] =
			many === undefined ? [[method.input, req]] : many.items.map((v) => [many.desc, v])

		const patch = method.input.fields.find((f) => f.fieldKind === 'message' && f.message.typeName === PATCH)

		for (const e of entities) {
			if (e.service?.typeName !== method.parent.typeName) continue

			const secrets = e.secrets ?? []
			if (secrets.length > 0 && patch !== undefined && isFieldSet(req, patch)) {
				throw new Error(
					`query: ${nameOf(method)} carries a patch, and ${e.typeName} keeps ${secrets.join(', ')} secret; ` +
						'a write that waits is kept on disk, so this one goes with call()',
				)
			}

			for (const [desc, m] of asked) {
				for (const name of secrets) {
					const f = desc.fields.find((v) => v.localName === name)
					if (f === undefined || !isFieldSet(m, f)) continue

					throw new Error(
						`query: ${nameOf(method)} sets ${name}, which ${e.typeName} keeps secret; ` +
							'a write that waits is kept on disk, so this one goes with call()',
					)
				}
			}
		}
	}
}
