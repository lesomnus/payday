/**
 * A list a page grows a page at a time; see [useList].
 *
 * @module
 */

import { useMemo, useSyncExternalStore } from 'react'

import { create, type DescMessage, type DescMethodUnary, type Message, type MessageInitShape, type MessageShape } from '@bufbuild/protobuf'
import { keyOf } from '@protobuf-orm/runtime'

import type { Entry, Queries } from '../query/index.js'
import type { Store } from '../store/index.js'
import { useApp } from './index.js'

/** Row is a row of what a `List` answers. */
type Row<O extends DescMessage> = MessageShape<O> extends { items: (infer T)[]; next: string } ? T : never

/** List is as much of a list as was asked for, and what can be done about the rest. */
export interface List<T> {
	/** The rows of every page asked for, in the list's order, each once. */
	readonly items: readonly T[]

	/** Whether rows asked for are on their way: the first ones, more, or a page tried again. */
	readonly pending: boolean

	/** Why a page could not be read, while the rows that are held stay in `items`. */
	readonly error: unknown

	/** Asks for the next page. Undefined when there is none, or none is known of yet. */
	readonly more: (() => void) | undefined

	/** Reads what failed again, and nothing else. Undefined when nothing did. */
	readonly retry: (() => void) | undefined
}

/**
 * useList reads a `List` a page at a time, and keeps every page it has read
 * as current as [useQuery] keeps one.
 *
 *   const { items, pending, error, more, retry } =
 *     useList(RobotService.method.list, { filters: [], size: 50 })
 *
 * A page is where the one before says to carry on, and that moves: a write
 * reads the pages again, and one whose last row is another now is followed by
 * another page. The rows of the pages being replaced stay until the new ones
 * are here, so a list does not shrink under somebody reading it.
 *
 * Another request is another list, from its first page.
 *
 * Each page is a query. A list of many of them is read again with as many
 * calls after each write to its entity.
 */
export function useList<I extends DescMessage, O extends DescMessage>(
	method: DescMethodUnary<I, O>,
	input: MessageInitShape<I>,
): List<Row<O>> {
	const { store, queries } = useApp()

	// Asked for here so that it is the key which says "the same question", as
	// in [useQuery]. It is the first page's own entry.
	const { key: at } = queries.get(method, input)

	const [subscribe, snapshot] = useMemo(
		() => pagesOf(store, queries, method, input),
		// eslint-disable-next-line react-hooks/exhaustive-deps
		[store, queries, at],
	)

	return useSyncExternalStore(subscribe, snapshot, snapshot) as List<Row<O>>
}

/** Page is one page of the list: what is asked, and what has come of it. */
interface Page {
	readonly input: Message
	readonly entry: Entry
}

/** pagesOf is the pages of one list, as `useSyncExternalStore` takes them. */
function pagesOf(
	store: Store,
	queries: Queries,
	method: DescMethodUnary,
	input: MessageInitShape<DescMessage>,
): [subscribe: (cb: () => void) => () => void, snapshot: () => List<Message>] {
	/** How many pages with a row on them are wanted. */
	let want = 1

	let pages: Page[] = []
	let list: List<Message> | undefined

	/** The pages as they were when none of them was missing, for what is on screen meanwhile. */
	let whole: Page[] = []

	/** The failures being tried again; one that fails again is another entry. */
	let retried: Entry[] = []

	let told = () => {}

	const snapshot = (): List<Message> => {
		const got: Page[] = []
		const seen = new Set<string>()
		let next: string | undefined = (create(method.input, input) as unknown as { after: string }).after
		for (let full = 0; next !== undefined && full < want && !seen.has(next); ) {
			seen.add(next)
			const req = create(method.input, { ...input, after: next } as never) as Message
			const entry = queries.get(method, req as never)
			got.push({ input: req, entry })

			const data = answerOf(entry)
			// An empty page is not one somebody asked to see, and is followed.
			if (data !== undefined && data.items.length > 0) full++
			next = data?.next || undefined
		}
		if (list !== undefined && got.length === pages.length && got.every((p, i) => p.entry === pages[i]!.entry)) return list
		pages = got

		const last = got.at(-1)!
		const missing = last.entry.data === undefined
		if (!missing) whole = got

		const items = new Map<unknown, Message>()
		for (const p of missing ? [...got, ...whole.slice(got.length - 1)] : got) {
			for (const v of answerOf(p.entry)?.items ?? []) {
				const desc = store.entities.get(v.$typeName)
				const id = (desc && keyOf(desc, v)) ?? v
				if (!items.has(id)) items.set(id, v)
			}
		}

		const wanted = want
		const looped = next !== undefined && seen.has(next)
		const failed = got.filter((p) => p.entry.state === 'error' && !retried.includes(p.entry))

		return (list = {
			items: [...items.values()],
			pending: last.entry.state === 'pending' || got.some((p) => retried.includes(p.entry)),
			error: failed[0]?.entry.error ?? (looped ? new Error('page: repeated continuation token') : undefined),
			more:
				next === undefined || looped
					? undefined
					: () => {
							want = Math.max(want, wanted + 1)
							told()
						},
			retry:
				failed.length === 0
					? undefined
					: () => {
							retried = failed.map((p) => p.entry)
							list = undefined
							for (const p of failed) queries.forget(method, p.input)
							told()
						},
		})
	}

	const subscribe = (cb: () => void): (() => void) => {
		const offs = new Map<string, () => void>()

		// Follows the pages as they are now: a query is read for as long as
		// somebody draws it, so one the list has moved away from is let go.
		const follow = () => {
			snapshot()
			for (const { entry } of pages) if (!offs.has(entry.key)) offs.set(entry.key, queries.subscribe(entry.key, told))
			for (const [k, off] of offs) {
				if (pages.some((p) => p.entry.key === k)) continue
				offs.delete(k)
				off()
			}
		}
		told = () => {
			follow()
			cb()
		}
		follow()

		return () => {
			told = () => {}
			for (const off of offs.values()) off()
			offs.clear()
		}
	}

	return [subscribe, snapshot]
}

/** answerOf is what a page answered, as a `List` answers. */
function answerOf(entry: Entry): { readonly items: Message[]; readonly next: string } | undefined {
	return entry.data as unknown as { items: Message[]; next: string } | undefined
}
