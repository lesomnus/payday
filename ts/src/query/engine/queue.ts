/**
 * Where the writes that wait are, and what makes one page send them.
 *
 * @module
 */

import type { DescMethod, Message } from '@bufbuild/protobuf'

import { random } from '../../random.js'
import { WRITES, type Store } from '../../store/store.js'
import type { Writes } from '../../store/writes.js'

// Web Locks, which is what makes "one page sends a store's writes" true across
// tabs. In a page, a worker and Node; absent is a realm of one, see [exclusive].
declare const navigator: { readonly locks?: Locks } | undefined
type Locks = { request<T>(name: string, f: () => Promise<T>): Promise<T> }

/** WriteQueue is the writes that wait, and how those who send them stay out of each other's way. */
export interface WriteQueue {
	readonly writes: Writes

	/**
	 * What their sending is serialized on, across pages: the name of a Web Lock.
	 *
	 * The same for everything that sends this queue -- a page of another version
	 * included, while both are open -- and for nothing else.
	 */
	readonly lock: string

	/** Tells `cb` when `writes` changed, until what it answers is called. */
	subscribe(cb: () => void): () => void
}

/** queueOf is the queue a store keeps beside its rows, its lock named under `prefix`. */
export function queueOf(store: Store, prefix: string): WriteQueue {
	return {
		writes: store.writes,
		lock: `${prefix}/${store.name}/writes`,
		subscribe: (cb) => store.subscribe([WRITES], cb),
	}
}

/**
 * Keepable throws for a write that must not be kept, before it is.
 *
 * A write that waits is on somebody's disk in the clear for as long as it does,
 * and what must not lie there is the app's to know. What is thrown is what
 * [Queries.send] rejects with; the same write may still go with [Queries.call].
 */
export type Keepable = (method: DescMethod, req: Message) => void

/** nameOf is how a kept write names its method. */
export function nameOf(method: DescMethod): string {
	return `${method.parent.typeName}/${method.name}`
}

/**
 * mint is a kept write's name, which sorts in the order writes were made: the
 * time, then a count for two in one millisecond, then enough randomness that
 * two pages minting at once do not collide.
 */
export function mint(): string {
	const at = Date.now()
	count = at === last ? count + 1 : 0
	last = at

	const tail = Array.from(random(6), (b) => b.toString(16).padStart(2, '0')).join('')

	return `${at.toString(36).padStart(9, '0')}-${count.toString(36).padStart(4, '0')}-${tail}`
}

let last = 0
let count = 0

/** One holder at a time per name, within this realm, where there are no Web Locks. */
const held = new Map<string, Promise<void>>()

/**
 * exclusive runs `f` holding `name`: across every page of the origin where
 * the platform has Web Locks, and across everything in this realm where it
 * does not -- which is a realm with no other page to be exclusive of.
 */
export async function exclusive<T>(name: string, f: () => Promise<T>): Promise<T> {
	const locks = typeof navigator === 'undefined' ? undefined : navigator.locks
	if (locks !== undefined) return locks.request(name, f)

	const before = held.get(name) ?? Promise.resolve()
	const run = before.then(f, f)
	const tail = run.then(
		() => {},
		() => {},
	)
	held.set(name, tail)

	try {
		return await run
	} finally {
		if (held.get(name) === tail) held.delete(name)
	}
}
