/**
 * A query kept current by the `Watch` beside it, which is payday's.
 *
 * @module
 */

import { create, isFieldSet, type DescMessage, type DescMethod, type Message } from '@bufbuild/protobuf'
import { createClient } from '@connectrpc/connect'
import { messageOf, type LiveSource, type Signal } from '@protobuf-orm/runtime/query'

/**
 * watches finds the sibling `Watch` of a query, and nothing for one that has
 * none or that it would refuse.
 *
 * The sibling is found rather than named: a service that answers a `List`
 * over filters answers a `Watch` over filters of the same type, so the
 * request is the query's own. That is a payday shape rather than a general
 * one, and this is payday's package.
 *
 * Only over filters that each name a row by `ref`, which is what a
 * generated `Watch` takes: it is about the rows its filters name, resolved
 * when it opens, and it refuses a filter that names none -- a tenant, an
 * edge, a field -- though the `List` beside it takes it. Opened over one, it
 * is a call made to be refused, and a query that says it is not live when
 * nothing is wrong with it. So such a list is not watched, as a filterless
 * one is not, and is current by the re-reads a write of this client's makes.
 * So is one whose filter bounds a range, beside its `ref` or not, which the
 * `Watch` refuses as well.
 *
 * And being about the rows that were there when it opened, it does not tell a
 * list of a row somebody else added; [SubscribeOpts.every] is for that.
 */
export const watches: LiveSource = {
	source({ method, input, insist }) {
		const m = siblingWatch(method)
		if (m === undefined) return undefined

		// `[]` counts as no filters, and it is the shape that actually
		// arrives: protobuf-es materializes the repeated field, so a
		// filterless list carries `filters: []` and never leaves it out. The
		// server refuses the watch either way -- a watch says which rows it
		// is about, and one that says nothing is the whole table, for as long
		// as it is open. A page that wants other people's writes live names a
		// filter; `watch: true` still insists, for a server whose `Watch`
		// takes the whole table.
		if (!insist && !namesRows(filtersOf(input), filterOf(m))) return undefined

		return {
			async *open({ signal, transport, headers, onOpen }) {
				const client = createClient(m.parent, transport) as unknown as Record<string, unknown>
				const f = client[m.localName] as (
					v: Message,
					o: { signal: Signal; headers: Record<string, string>; onHeader: () => void },
				) => AsyncIterable<Message>

				// **Not** `skipSnapshot`. The list answered a moment ago and the
				// stream is established a moment after that, and anything that
				// changed in between is not replayed -- a skipped snapshot
				// loses it, and the store then holds a stale row until the next
				// write happens to correct it. Which is what `skip_snapshot`
				// says in the schema, and what it is off by default for.
				//
				// The snapshot re-sends rows the list just sent. That costs a
				// message and nothing else: the store reconciles by version, so
				// an answer it already has changes nothing and tells nobody.
				const req = create(m.input, { filters: filtersOf(input) } as never)
				for await (const res of f(req, { signal, headers, onHeader: onOpen })) {
					const items = (res as unknown as Record<string, unknown>)['items'] as
						| { id: Uint8Array; value?: Message }[]
						| undefined
					if (items === undefined) {
						yield []
						continue
					}

					const typeName = entityOf(m)
					yield items.map((v) => ({ typeName, key: v.id, value: v.value }))
				}
			},
		}
	},
}

/**
 * namesRows is whether every filter of a list sets its `ref` and nothing
 * beside it, which is what a generated `Watch` takes (payday#494): the List
 * reads every field a filter sets as one more condition, and the Watch refuses
 * a filter it would have read as the ref alone -- a range bound, an edge, a
 * map, anything. `[]` names none.
 *
 * Set is presence, as the server reads it: a field given `0`, `""` or `false`
 * on purpose is set where the field has presence, and a map or a list is set
 * when it holds something. `isFieldSet` reads an init object as it reads a
 * message `create` made -- a field left `undefined` is not set, and neither is
 * one a message keeps unset on its prototype. `desc` is the filter's
 * descriptor; without one, an init object's own keys are what there is to go
 * by.
 */
function namesRows(filters: unknown, desc: DescMessage | undefined): boolean {
	if (!Array.isArray(filters) || filters.length === 0) return false

	return filters.every((f) => {
		if (typeof f !== 'object' || f === null) return false
		const v = f as Record<string, unknown>
		if (desc === undefined) {
			return v['ref'] !== undefined && Object.entries(v).every(([k, x]) => k === 'ref' || k === '$typeName' || x === undefined)
		}

		return desc.fields.every((d) => isFieldSet(v as never, d) === (d.localName === 'ref'))
	})
}

/** filtersOf is the filters a query was asked with, as they were given. */
function filtersOf(input: Message): unknown {
	return (input as unknown as Record<string, unknown>)['filters']
}

/** filterOf is the message of the filters a `Watch` takes, if it takes any. */
function filterOf(watch: DescMethod): DescMessage | undefined {
	const fs = watch.input.fields.find((f) => f.localName === 'filters')

	return fs === undefined ? undefined : messageOf(fs)
}

/** siblingWatch is the streaming method beside a query, when there is one. */
function siblingWatch(method: DescMethod): DescMethod | undefined {
	for (const m of method.parent.methods) {
		if (m.methodKind !== 'server_streaming') continue
		if (m.name !== 'Watch') continue

		return m
	}

	return undefined
}

/** entityOf is what a `Watch` on this method is about. */
function entityOf(watch: DescMethod): string {
	const items = watch.output.fields.find((f) => f.localName === 'items')
	const item = items === undefined ? undefined : messageOf(items)
	if (item === undefined) throw new Error(`query: ${watch.name} answers with no items`)

	const value = item.fields.find((f) => f.localName === 'value')
	const of = value === undefined ? undefined : messageOf(value)
	if (of === undefined) throw new Error(`query: ${watch.name} carries no value`)

	return of.typeName
}
