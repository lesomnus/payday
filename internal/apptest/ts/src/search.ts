/**
 * A search of every type, as a page shows one: what each row is, what a person
 * knows it by, and which row exactly -- and what the answer did not hold.
 *
 * It is `payday.ResourceService/Search` called as any other service is, with
 * `createClient` and whatever transport the page has: the sandbox's, where the
 * search is always the one with no engine, or a real server's. Nothing here
 * knows which.
 *
 * @module
 */

import { createRegistry, type Registry } from '@bufbuild/protobuf'
import { anyUnpack } from '@bufbuild/protobuf/wkt'
import { createClient, type Transport } from '@connectrpc/connect'

import { pdid } from '@lesomnus/payday'
import { ResourceService, SearchIncomplete_Reason, type SearchResponse } from '@lesomnus/payday/pdpb'

import { entities } from '../gen/entities.js'

/** One row a search found. */
export interface Found {
	/** The full name of its message: `app.Robot`. */
	readonly type: string
	/** Its alias, or its name, or `-` for a row that has neither. */
	readonly name: string
	/** Its identifier, as a person writes one back. */
	readonly id: string
}

/** What a search answered, ready to be drawn. */
export interface Searched {
	readonly found: readonly Found[]
	/**
	 * There may be a row past the last one shown that matched: `more`. With no
	 * engine, as in the sandbox, there is one; with one, the search may also
	 * have stopped reading candidates before it found another.
	 */
	readonly more: boolean
	/** Each type not searched to the end, and why: `app.Machine: NO_LIST`. */
	readonly incomplete: readonly string[]
}

/**
 * Every row type this app has, which is what a hit's `Any` is unpacked by.
 *
 * Read off the generated declarations rather than listed, so an entity that
 * declares a search tomorrow is one this already knows.
 */
const rows: Registry = createRegistry(...entities.map((e) => e.schema))

/** search asks for `query` across every type that declares a search. */
export async function search(transport: Transport, query: string): Promise<Searched> {
	const res = await createClient(ResourceService, transport).search({ query })
	return searched(res)
}

/**
 * searched is an answer as a page draws it.
 *
 * A hit whose type this page does not know -- a server of a newer build -- is
 * still a row, said by the type its `Any` names: dropping it would be a page
 * showing fewer rows than were found and saying nothing.
 */
export function searched(res: SearchResponse, registry: Registry = rows): Searched {
	const found = res.hits.map((h): Found => {
		const type = h.value?.typeUrl.slice(h.value.typeUrl.lastIndexOf('/') + 1) ?? '-'
		const v = h.value === undefined ? undefined : anyUnpack(h.value, registry)
		if (v === undefined) {
			return { type, name: '-', id: '-' }
		}

		const row = v as unknown as { alias?: unknown; name?: unknown; id?: unknown }
		const name = [row.alias, row.name].find((s): s is string => typeof s === 'string' && s !== '') ?? '-'
		let id = '-'
		if (row.id instanceof Uint8Array) {
			try {
				id = pdid.from(row.id).toString()
			} catch {
				// Not an identifier this app makes; the row is still shown.
			}
		}

		return { type, name, id }
	})

	return {
		found,
		more: res.more,
		incomplete: res.incomplete.map((v) => `${v.type}: ${SearchIncomplete_Reason[v.reason]}`),
	}
}
