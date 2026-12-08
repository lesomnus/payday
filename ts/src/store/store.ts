/**
 * The local store: a replica of what this caller may see, kept up to date by a
 * `Watch`.
 *
 * It is layer 3, and the last layer payday takes a position on. Above it is a
 * UI framework, which is taste; this is not taste, and that is the whole reason
 * to draw the line here.
 *
 * # Why a store rather than a cache
 *
 * A cache of responses answers the question that was asked. A store answers
 * questions nobody asked yet -- because it holds rows rather than replies, one
 * copy of each, reachable by identifier.
 *
 * Everything that makes that hard is mechanical and comes out of the schema:
 * normalizing a nested response, ordering two answers about one row, and
 * applying a change that arrived while nobody was looking. Every one of those
 * is a thing a person writing it by hand gets right four times and wrong the
 * fifth, which is exactly what is worth generating a caller for.
 *
 * # A reply says what it was asked
 *
 * A row here is the sum of the replies that carried it, and each is written as
 * what its request asked: a field asked for takes what arrived, or is cleared
 * when nothing did, and a field not asked for stays as it is held. The store
 * cannot read that off a message -- an unselected name reads as an empty
 * string, and a cleared edge as one nobody asked for -- so it is told: see
 * [Store.answer], and [Store.put] for a reply asked for everything.
 *
 * # It is in memory, and that is not a shortcut
 *
 * Reading has to be **synchronous**. A screen that re-renders when a row
 * changes asks the store for that row while it renders, and every reactive
 * binding worth having -- React's `useSyncExternalStore` most plainly -- takes
 * a function that answers now rather than a promise. IndexedDB cannot; so a
 * store on IndexedDB needs a copy in memory anyway, and once that copy exists
 * it is the store and the database is persistence.
 *
 * Which is a separate concern, and it is behind a seam: hand [Opts.disk] a
 * mirror and the rows are written out behind the reads, so a reload draws what
 * it had and finds out what changed behind that. See `disk.ts` for why memory
 * stays the truth, and `idb.ts` for the one implementation there is.
 *
 * # It is tied to what this caller can see
 *
 * A store is opened **for what a caller can see**, and one opened for another
 * is a different store. Nothing leaks if it is not -- the server never sent
 * anything the caller may not see -- but the screen is wrong: rows a narrowed
 * credential can no longer read are still there, and a page drawn from them
 * shows things that are not there any more.
 *
 * Note *what they can see* and not *user*. What a caller can see is the actor
 * **and the scope**: the same person holding a credential narrowed to one
 * customer sees that customer, and holding a whole one sees everything. Keyed
 * on the person, those two share a store and the narrowed session shows the
 * wide session's rows. See [identityOf].
 *
 * And it is said on every call made for it -- see [Queries] -- so a server that
 * can tell serves those calls only as the caller the store is for.
 *
 * @module
 */

import { create, fromBinary, toBinary, type Message } from '@bufbuild/protobuf'

import { bytes, key, type EntityDesc, type Row } from './desc.js'
import type { Disk } from './disk.js'
import { flatten, newer, type Selected } from './flat.js'
import { Writes } from './writes.js'

// In a page, in a worker and in Node, and the only thing outside the language
// this module needs. Declared rather than putting `DOM` in `lib`; see
// `digest.ts`.
declare const queueMicrotask: (f: () => void) => void

/** Opts is what a store is opened with. */
export interface Opts {
	/**
	 * What this caller can see, as a string.
	 *
	 * Not optional, and not the user's name: see the note on identity above,
	 * and [identityOf] for what to put here -- which, for a page signed in by
	 * cookie, is what the server said.
	 */
	readonly identity: string

	/** The name of the app, which is the rest of the store's name. */
	readonly name: string

	/**
	 * Where to mirror the rows, if anywhere.
	 *
	 * Absent is a store that lives as long as the page does, which is the right
	 * answer for plenty of apps. See `@lesomnus/payday/store/idb`, and note
	 * that a store opened with one still has to be told to [Store.hydrate].
	 */
	readonly disk?: Disk
}

/**
 * Key is what a subscription is on: one row, by entity and identifier.
 *
 * It is a string rather than a pair so that whatever else keeps state about
 * this store -- a query layer with result sets, say -- can key on the same bus
 * without payday having to know what it keys on. See [Store.touch].
 */
export type Key = string

/**
 * WRITES is the key [Store.writes] changing is said on.
 *
 * Not a row's -- a row's key always holds a `/` -- so nothing drawing a row is
 * woken by it.
 */
export const WRITES: Key = 'payday:writes'

/** Store is every entity of one app, for one caller. */
export class Store {
	/** `<app>:<identity>`, which is what the mirror and the lock on its writes are named by. */
	readonly name: string

	/**
	 * What this caller can see, as the store was opened with it; see
	 * [Opts.identity]. [Queries] says it on every call it makes for this store.
	 */
	readonly identity: string

	/**
	 * writes are what this caller made that the server has not answered yet,
	 * kept beside the rows and dropped with them; see `writes.ts`, and
	 * [Queries.send] for what sends them.
	 */
	readonly writes: Writes

	private readonly by: Map<string, EntityDesc>
	private readonly rows = new Map<string, Map<string, Row>>()
	private readonly listeners = new Map<Key, Set<() => void>>()

	/** Keys written during the current batch, notified when it ends. */
	private pending: Set<Key> | undefined

	private readonly disk: Disk | undefined

	/** What a layer above kept beside the rows; see [Store.blob]. */
	private readonly blobs = new Map<string, Uint8Array>()

	/** What the mirror has not been told about yet; see [Store.mirror]. */
	private queued = new Set<Key>()
	private queuedBlobs = new Set<string>()
	private scheduled = false
	private flushing: Promise<void> = Promise.resolve()
	private failed: unknown

	/** What [Store.close] answers, once it has been asked. */
	private closing: Promise<void> | undefined

	/** Whether the mirror has been closed, after which nothing reaches it. */
	private shut = false

	/**
	 * heard is, for each row written before the mirror was read, the keys the
	 * replies spoke for -- or [GONE] for a row one said is gone -- so that
	 * [Store.hydrate] lands the mirror's row under them rather than over them.
	 * Kept only by a store with a mirror, and only until it has been read.
	 */
	private heard: Map<Key, Set<string> | typeof GONE> | undefined

	/**
	 * heardBlobs is every answer kept or dropped here before the mirror was
	 * read, which [Store.hydrate] does not take the mirror's in place of. Kept
	 * as [Store.heard] is.
	 */
	private heardBlobs: Set<string> | undefined

	/** Whether [Store.hydrate] is reading the mirror, which nothing is written to meanwhile. */
	private reading = false

	/** What the last [Store.forget] did to the mirror, for [Store.close]. */
	private forgotten: Promise<void> = Promise.resolve()

	private constructor(app: string, identity: string, by: Map<string, EntityDesc>, disk: Disk | undefined) {
		this.name = `${app}:${identity}`
		this.identity = identity
		this.by = by
		this.disk = disk
		this.heard = disk === undefined ? undefined : new Map()
		this.heardBlobs = disk === undefined ? undefined : new Set()
		this.writes = new Writes(disk?.queue, () => this.touch(WRITES))
		for (const typeName of by.keys()) this.rows.set(typeName, new Map())
	}

	/** open answers with the store for `opts.identity`. */
	static open(entities: readonly EntityDesc[], opts: Opts): Store {
		const by = new Map<string, EntityDesc>()
		for (const v of entities) by.set(v.typeName, v)

		return new Store(opts.name, opts.identity, by, opts.disk)
	}

	/**
	 * hydrate fills this store from its mirror, once.
	 *
	 * Await it before the first render and the page draws what it had. Call it
	 * later and it is still safe: a store that reads its mirror after a reply
	 * landed ends with the row it would hold had the mirror been read first.
	 * Until it has, the store remembers which keys of each row the replies
	 * spoke for ([Store.heard]), and a row the mirror holds lands by them:
	 *
	 *   - one memory does not hold is the mirror's row;
	 *   - one the mirror holds at a later version than memory is the mirror's
	 *     row, since every reply here was older than it and would have written
	 *     nothing over it;
	 *   - otherwise it is memory's row over the mirror's, less the keys the
	 *     replies spoke for: a field no reply here asked for comes from the
	 *     mirror, and one a reply spoke for is as the reply left it, cleared
	 *     included. That row goes back to the mirror.
	 *
	 * And a row a reply here said is gone stays gone.
	 *
	 * An answer a query kept here ([Store.setBlob]) before this is done is
	 * that query's, and the mirror's for the same key is not taken; nor is one
	 * this page dropped. The mirror's answer for a key nothing here kept is.
	 *
	 * Nothing reaches the mirror while this reads it, so that what a reply
	 * lands meanwhile does not replace the copy being read; it is written out
	 * once this is done. A reply written out before this was called has
	 * replaced the mirror's copy of its row already, and costs the fields only
	 * the mirror had of it until something asks for them again -- nothing
	 * stale comes back. So this is called first, as the page opens, awaited or
	 * not.
	 *
	 * What it does **not** do is make anything current. The rows are as old as
	 * the tab that wrote them, and what makes them true again is the reads a
	 * page makes anyway -- drawn over what was already there instead of over a
	 * spinner. A `Watch` closes the rest.
	 *
	 * The writes that were waiting come back too, and stay waiting: sending
	 * them is the query layer's, the next time it can.
	 */
	async hydrate(): Promise<void> {
		if (this.disk === undefined) return

		this.reading = true
		try {
			await this.writes.reload()

			const held = await this.disk.load()
			const kept = this.heardBlobs
			for (const [k, v] of held.blobs) if (!kept?.has(k)) this.blobs.set(k, v)

			const heard = this.heard
			this.batch(() => {
				for (const [k, row] of held.rows) {
					const at = k.indexOf('/')
					if (at < 0) continue

					const typeName = k.slice(0, at)
					const rows = this.rows.get(typeName)

					// An entity this app no longer has. The stamp catches a schema
					// that moved, so this is the narrow case of a mirror written by
					// something that shared the name -- and dropping it is right.
					if (rows === undefined) continue

					const said = heard?.get(k)
					if (said === GONE) continue

					const id = k.slice(at + 1)
					const was = rows.get(id)
					if (was === undefined || !newer(this.desc(typeName), was, row)) {
						rows.set(id, row)
						this.dirty(k)
						continue
					}

					// Memory's is as new as the mirror's or newer. The mirror
					// holds the row as a store last held it, whole -- a field
					// cleared is a key it went to disk without -- and what a
					// reply here spoke for is the reply's, whether it arrived or
					// not. Spoken for by nothing remembered, which is a second
					// hydrate, it is what memory holds.
					const next: Record<string, unknown> = { ...row }
					for (const name of said ?? Object.keys(was)) delete next[name]
					rows.set(id, { ...next, ...was } as Row)
					this.dirty(k)
					this.mirror(k)
				}
			})
		} finally {
			this.heard = undefined
			this.heardBlobs = undefined
			this.reading = false
			if (this.queued.size > 0 || this.queuedBlobs.size > 0) this.schedule()
		}
	}

	/**
	 * flushed answers when everything written so far has reached the mirror,
	 * and throws if the last attempt to reach it did not.
	 *
	 * Nothing has to await this. Writing out is behind the reads on purpose --
	 * a render must never wait on a disk -- so a mirror that fails costs the
	 * mirror and nothing else, and the store goes on being right. This is for a
	 * test, and for an app that would like to say something when the copy it
	 * thought it had is not there.
	 */
	async flushed(): Promise<void> {
		// A write made this turn is still only scheduled, so waiting on the
		// chain now would be waiting on the one before it. Yield until the
		// scheduled turn has run and its work is on the chain.
		while (this.scheduled) await Promise.resolve()

		await this.flushing
		if (this.failed !== undefined) throw this.failed
	}

	/**
	 * close lets go of the mirror, once everything this store was told to write
	 * to it has had its turn -- a [Store.forget] above all -- and answers when
	 * it has.
	 *
	 * Writing out is behind the reads, a turn or more late, so a mirror closed
	 * at once closes under what is still queued for it: those writes fail where
	 * nobody sees, and a forget among them leaves the signed-out caller's rows
	 * and answers on the disk, for the next person on that browser. Closed once
	 * the queue has drained instead, so `forget(); close()`, which is what
	 * signing out is, leaves nothing behind whether or not anybody waits.
	 *
	 * Nothing has to await it. A page that wants to know the mirror is closed
	 * -- before it opens the next caller's, or tells somebody this browser
	 * holds nothing of theirs -- does. Asked twice, it answers the same.
	 *
	 * A row written after it is kept in memory and not written out, so a store
	 * still being fed, by a `Watch` that has not stopped yet, cannot hold its
	 * mirror open for as long as rows keep coming. A forget after it still goes
	 * ahead of the close.
	 *
	 * # A forget that did not reach the mirror
	 *
	 * The mirror is closed all the same, and the answer rejects with what the
	 * forget failed with.
	 *
	 * Closed, because a connection left open holds up every other page's delete
	 * and upgrade of the database -- the thing letting go is for -- and nothing
	 * would ever close it later. Rejected, and not written to a console, because
	 * what to do about it is the app's: tell the person this browser still
	 * holds what they saw, or delete the mirror (`deleteDisk`). A library's
	 * console line is one an app can neither route nor act on, and this package
	 * writes none. Not awaited, the rejection is an unhandled one, which a
	 * browser prints with its error: loud rather than lost.
	 *
	 * A forget's failure only. A row that did not reach the mirror costs the
	 * next reload a spinner, which [Store.flushed] is there to say; a forget
	 * that did not reach it leaves a signed-out caller's data on the disk.
	 */
	close(): Promise<void> {
		if (this.closing !== undefined) return this.closing

		const disk = this.disk
		this.closing = (async () => {
			try {
				await this.drained()
			} finally {
				this.shut = true
				disk?.close()
			}

			await this.forgotten
		})()

		return this.closing
	}

	/**
	 * drained answers when nothing is queued for the mirror any more: what was on
	 * the chain when it was asked, and whatever was put on it meanwhile.
	 */
	private async drained(): Promise<void> {
		for (;;) {
			while (this.scheduled) await Promise.resolve()

			const last = this.flushing
			await last
			if (last === this.flushing && !this.scheduled) return
		}
	}

	/**
	 * blob is what a layer above this one left beside the rows, **now**.
	 *
	 * Rows are not the whole of what a page draws: a list is an order and a
	 * membership, and neither of those is in any row. So the query layer keeps
	 * the answers it gave here, and a reloaded page draws the list it had on
	 * its first frame instead of a spinner. See `disk.ts`.
	 *
	 * It is here rather than beside the query layer for one reason and it is
	 * not convenience: this is what knows the credential, holds the mirror, and
	 * is told to [Store.forget]. Answers kept anywhere else would be answers
	 * that outlive the logout that dropped the rows they name.
	 */
	blob(key: string): Uint8Array | undefined {
		return this.blobs.get(key)
	}

	/** setBlob keeps one, or drops it when given nothing. */
	setBlob(key: string, v: Uint8Array | undefined): void {
		this.heardBlobs?.add(key)
		if (v === undefined) this.blobs.delete(key)
		else this.blobs.set(key, v)

		this.mirrorBlob(key)
	}

	/** desc is the declaration for one entity. */
	desc(typeName: string): EntityDesc {
		const v = this.by.get(typeName)
		if (v === undefined) throw new Error(`store: this app has no ${typeName}`)

		return v
	}

	/** rowKey is what a subscription on one row is keyed by. */
	rowKey(typeName: string, id: Uint8Array | string): Key {
		return `${typeName}/${key(id)}`
	}

	/**
	 * subscribe calls `cb` when any of `keys` is written, and answers with the
	 * way to stop.
	 *
	 * The keys are read once. A caller whose set of keys changes -- a list that
	 * grew a row -- subscribes again, which is what a reactive binding does on
	 * every render anyway.
	 */
	subscribe(keys: Iterable<Key>, cb: () => void): () => void {
		const on: Key[] = []
		for (const k of keys) {
			let set = this.listeners.get(k)
			if (set === undefined) {
				set = new Set()
				this.listeners.set(k, set)
			}

			set.add(cb)
			on.push(k)
		}

		return () => {
			for (const k of on) {
				const set = this.listeners.get(k)
				if (set === undefined) continue

				set.delete(cb)
				if (set.size === 0) this.listeners.delete(k)
			}
		}
	}

	/**
	 * touch says a key changed, for state this store does not hold.
	 *
	 * A query layer keeps result sets -- which rows a filter answered with --
	 * and those change for reasons the store cannot see. Rather than a second
	 * notification bus beside this one, it says so here.
	 */
	touch(...keys: Key[]): void {
		if (this.pending !== undefined) {
			for (const k of keys) this.pending.add(k)
			return
		}

		for (const k of keys) this.fire(k)
	}

	/**
	 * row is what is held for one row, or undefined, **now**.
	 *
	 * Synchronous on purpose; see the note on memory above.
	 */
	row(typeName: string, id: Uint8Array | string): Row | undefined {
		return this.rows.get(typeName)?.get(key(id))
	}

	/**
	 * all is every row held for one entity, in no order.
	 *
	 * There is no order because there is no index: what a page shows in an order
	 * is a `List`, and the server ordered it -- by a key it has an index for,
	 * which is the whole of why `list.order` is refused when it does not end in
	 * the key. Sorting a partial copy here would answer a different question
	 * confidently.
	 */
	all(typeName: string): Row[] {
		const rows = this.rows.get(typeName)
		if (rows === undefined) throw new Error(`store: this app has no ${typeName}`)

		return [...rows.values()]
	}

	/**
	 * get answers with a row as the message it came from, or undefined.
	 *
	 * The neighbours are **not** filled back in. What comes back is the row,
	 * with a reference where the neighbour was, and reading a neighbour is
	 * asking for it by name -- which is one lookup against a primary key rather
	 * than a join nobody asked for. A page that wants both asks for both.
	 */
	get<T extends Message>(typeName: string, id: Uint8Array | string): T | undefined {
		const row = this.row(typeName, id)
		if (row === undefined) return undefined

		return this.message<T>(typeName, row)
	}

	/** message is a row read back as the message it came from. */
	message<T extends Message>(typeName: string, row: Row): T {
		const desc = this.desc(typeName)
		const refs = new Map((desc.refs ?? []).map((r) => [`${r.field}Id`, r.field]))

		const init: Record<string, unknown> = {}
		for (const [k, got] of Object.entries(row)) {
			const ref = refs.get(k)
			if (ref !== undefined) {
				if (typeof got === 'string' && got !== '') init[ref] = { id: bytes(got) }
				continue
			}

			const f = desc.schema.fields.find((v) => v.localName === k)
			if (f === undefined) continue

			init[k] = f.fieldKind === 'scalar' && f.scalar === 12 && typeof got === 'string' ? bytes(got) : got
		}

		return create(desc.schema, init) as T
	}

	/**
	 * put writes a message and everything it was carrying, each as the whole of
	 * its row.
	 *
	 * Whole, because nothing says otherwise: it is what the server answers a
	 * request with no select -- a `Get` by `ref` alone, an `Add`, a method of
	 * the app's own -- so every field is taken from the message, and one with
	 * presence that is not there is cleared. A reply to a request that carried a
	 * select goes in by [Store.answer], which is told what it asked.
	 */
	put(typeName: string, ...vs: Message[]): void {
		this.answer(typeName, undefined, ...vs)
	}

	/**
	 * answer writes the rows a reply carried, told what its request asked of
	 * them: the select it carried, or undefined for none.
	 *
	 * A field the select asked for takes what arrived, and is cleared when
	 * nothing did. A field it did not ask for stays as it is held, whatever the
	 * message reads there -- an unselected name reads as an empty string, and
	 * is not one. A neighbour is written by what its edge's own select asked of
	 * it. See [flatten], and `askedOf` beside it for which function on the
	 * server this mirrors.
	 *
	 * [Queries] calls this for every reply it takes in, with the select the
	 * request was sent with.
	 */
	answer(typeName: string, asked: Selected | undefined, ...vs: Message[]): void {
		this.batch(() => {
			for (const v of vs) this.write(typeName, v, asked)
		})
	}

	/**
	 * apply takes one message of a `Watch` and writes what it says.
	 *
	 * A watch sends **state**: an item names a row, and either carries what it
	 * is now or carries nothing, which is how a removal is said. So this is two
	 * cases and no third -- there is no tombstone to recognise and no ordering
	 * of deltas to preserve.
	 *
	 * What an item carries is the row whole: the server reads it as a `Get`
	 * with no select reads one, so it is written as [Store.put] writes, and a
	 * field the row no longer has is cleared.
	 *
	 * `action` is the RPC that made the change and is not read here. It is for
	 * whoever is watching to show something about, which is a decision no
	 * framework can make: `Erase` and `Deactivate` both arrive as an absent
	 * value, and only the app knows which of them is worth a sentence.
	 */
	apply(typeName: string, items: readonly { id: Uint8Array; value?: Message | undefined }[]): void {
		this.batch(() => {
			for (const item of items) {
				if (item.value === undefined) {
					// Absence is how a removal is said. Nothing else says it,
					// and nothing needs to.
					this.rows.get(typeName)?.delete(key(item.id))
					this.heard?.set(this.rowKey(typeName, item.id), GONE)
					this.dirty(this.rowKey(typeName, item.id))
					this.mirror(this.rowKey(typeName, item.id))
					continue
				}

				this.write(typeName, item.value, undefined)
			}
		})
	}

	/**
	 * forget throws this caller's copy away.
	 *
	 * What it is for is logging out. The rows are not a secret -- the server
	 * only ever sent what that caller could see -- but they are *that caller's*,
	 * and leaving them where the next one opens the same page is the kind of
	 * thing that looks like a leak whether or not it is one.
	 *
	 * Everything subscribed hears about it, because a screen drawn from rows
	 * that are gone is a screen showing what is no longer there.
	 *
	 * The writes it never sent go as well. They are this caller's, and sending
	 * them as the next one would be the next one doing them -- so a page that
	 * would rather not lose them reads [Store.writes] before it logs out, and
	 * says so. And the store keeps no more: a write made after this would be
	 * sent as whoever the transport carries next. With a credential every page
	 * shares, such as a cookie, that is a reason to call this in every page
	 * holding the store, not only the one that signed out.
	 *
	 * It is for signing out, and not for a session that ended by itself. One
	 * that idled out is the same caller once they sign in again, and what they
	 * were keeping is theirs to send then; see [Queries.send].
	 *
	 * The store forgets at once; the mirror does when the writes queued for it
	 * ahead of this have gone, and what this answers is when it has -- or why it
	 * could not. Nothing has to await it: [Store.close] closes the mirror only
	 * after it, and rejects with what it failed with. A store already closed
	 * has no mirror left to clear, and this rejects saying so.
	 */
	forget(): Promise<void> {
		this.batch(() => {
			for (const [typeName, rows] of this.rows) {
				for (const id of rows.keys()) this.dirty(`${typeName}/${id}`)
				rows.clear()
			}

			for (const k of this.listeners.keys()) this.dirty(k)
		})

		// The answers go too, and they matter more than the rows do: an answer
		// is a list of identifiers this caller was allowed to see, and one left
		// behind would be drawn on the next page before anything asked.
		this.blobs.clear()

		// The mirror goes as a whole rather than a key at a time -- what is
		// being said here is "this caller is done", and half a mirror left
		// behind by a failed key-by-key delete is the outcome worth ruling out.
		this.queued.clear()
		this.queuedBlobs.clear()
		this.writes.clear()

		const disk = this.disk
		if (disk === undefined) return Promise.resolve()
		if (this.shut) {
			return Promise.reject(
				new Error('store: its mirror was closed before it was told to forget, so nothing cleared it; deleteDisk deletes it'),
			)
		}

		this.forgotten = this.chain(() => disk.clear())

		return this.forgotten
	}

	/**
	 * write is one message, taken apart and reconciled, and then its
	 * neighbours.
	 *
	 * Depth-first and unbounded, because the nesting is: a response may carry a
	 * robot's tenant, and one day a tenant's something-else. What bounds it is
	 * the schema -- an entity graph with a cycle in it would need a seen-set,
	 * and there is no such graph, since an edge is a foreign key and a cycle of
	 * foreign keys cannot be written in the first place.
	 */
	private write(typeName: string, v: Message, asked: Selected | undefined): void {
		const desc = this.desc(typeName)
		const { row, said, nested } = flatten(desc, v, asked)
		if (row.id === '') return

		const rows = this.rows.get(typeName)
		if (rows === undefined) throw new Error(`store: this app has no ${typeName}`)

		const was = rows.get(row.id)
		if (newer(desc, row, was)) {
			// What the reply speaks for is replaced, and the rest is kept. A
			// reply carries what the request asked, so a row that arrived with
			// three of its eight fields is not a row whose other five are now
			// empty -- and treating it as one is how a page loses a name it was
			// showing a moment ago. But of the three it was asked for, one that
			// did not come is one the server cleared, and keeping the old one
			// is a page showing what is no longer so.
			const next: Record<string, unknown> = { ...was }
			for (const k of said) delete next[k]
			rows.set(row.id, { ...next, ...row } as Row)
			this.hear(`${typeName}/${row.id}`, said)
			this.dirty(`${typeName}/${row.id}`)
			this.mirror(`${typeName}/${row.id}`)
		}

		for (const n of nested) this.write(n.to, n.value, n.asked)
	}

	/** hear remembers what a reply spoke for, while the mirror is still to be read; see [Store.heard]. */
	private hear(k: Key, said: readonly string[]): void {
		const heard = this.heard
		if (heard === undefined) return

		let got = heard.get(k)
		if (got === undefined || got === GONE) {
			got = new Set()
			heard.set(k, got)
		}
		for (const name of said) got.add(name)
	}

	/**
	 * batch runs `f` and tells everything subscribed once it is done.
	 *
	 * A response carrying twenty rows is one change to a screen, and a
	 * subscriber told twenty times renders nineteen frames nobody asked for.
	 * Reentrant, since writing a message writes its neighbours.
	 */
	private batch(f: () => void): void {
		if (this.pending !== undefined) {
			f()
			return
		}

		const keys = new Set<Key>()
		this.pending = keys
		try {
			f()
		} finally {
			this.pending = undefined
		}

		for (const k of keys) this.fire(k)
	}

	private dirty(k: Key): void {
		this.pending?.add(k)
	}

	/**
	 * mirror says a row wants writing out.
	 *
	 * Keys and not rows, so that a row written three times in one turn is one
	 * write of what it finally is. And on a microtask rather than at once,
	 * because a response carrying twenty rows should be one transaction --
	 * which is the same reason [Store.batch] exists, one layer down.
	 *
	 * Separate from [Store.dirty] and not derived from it: `touch` puts keys
	 * on that bus which are not rows at all, and a mirror asked to write one of
	 * those would be writing a query's identity to disk.
	 */
	private mirror(k: Key): void {
		if (this.disk === undefined || this.closing !== undefined) return

		this.queued.add(k)
		this.schedule()
	}

	private mirrorBlob(k: string): void {
		if (this.disk === undefined || this.closing !== undefined) return

		this.queuedBlobs.add(k)
		this.schedule()
	}

	private schedule(): void {
		if (this.scheduled) return

		this.scheduled = true
		queueMicrotask(() => {
			this.scheduled = false

			// Held while the mirror is being read. Written now, a row a reply
			// put here would replace the mirror's copy before the read reached
			// it, and what no reply here asked for would be lost with it.
			// Hydrate sends what was held.
			if (this.reading) return

			const keys = this.queued
			const blobs = this.queuedBlobs
			if (keys.size === 0 && blobs.size === 0) return

			this.queued = new Set()
			this.queuedBlobs = new Set()

			const disk = this.disk
			if (disk === undefined) return

			// Read now rather than when the write lands: what belongs on disk
			// is what the row is, and by the time this runs it is whatever the
			// last writer left.
			const rows: [Key, Row | undefined][] = []
			for (const at of keys) {
				const i = at.indexOf('/')
				rows.push([at, this.rows.get(at.slice(0, i))?.get(at.slice(i + 1))])
			}

			const kept: [string, Uint8Array | undefined][] = []
			for (const at of blobs) kept.push([at, this.blobs.get(at)])

			this.chain(() => disk.save({ rows, blobs: kept }))
		})
	}

	/**
	 * chain runs one mirror write after the last one has finished, and answers
	 * with how that write went, for whoever asked for it -- a [Store.forget].
	 *
	 * A thunk and not a promise, so the transaction is **opened** in turn as
	 * well: two overlapping ones commit in whatever order the database chose,
	 * and the later write is not always the later commit -- which would leave
	 * the mirror holding a row the store had already moved past.
	 */
	private chain(work: () => Promise<void>): Promise<void> {
		const done = this.flushing.then(work)
		this.flushing = done.then(
			() => {
				this.failed = undefined
			},
			(err: unknown) => {
				// Remembered here for [Store.flushed], and answered to whoever
				// asked for this write. A mirror that failed is a mirror, and
				// the store above it is still the truth.
				this.failed = err
			},
		)

		return done
	}

	private fire(k: Key): void {
		const set = this.listeners.get(k)
		if (set === undefined) return

		// Copied, because a listener may unsubscribe while being told.
		for (const cb of [...set]) cb()
	}
}

/** GONE is a row a reply said is gone, in [Store.heard]. */
const GONE = Symbol('gone')

/** roundtrip is a message copied through the wire form, for a test. */
export function roundtrip<T extends Message>(desc: EntityDesc, v: T): T {
	return fromBinary(desc.schema, toBinary(desc.schema, v)) as T
}
