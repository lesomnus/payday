/**
 * What the engine reads off a request and its descriptor.
 *
 * @module
 */

import { create, type DescField, type DescMessage, type DescMethod, type Message } from '@bufbuild/protobuf'

import type { EntityDesc } from '../../store/desc.js'

/**
 * keyOf is what makes two asks the same ask.
 *
 * The request is walked in the order of its fields' names rather than
 * `JSON.stringify`d, because two requests built in a different order are the
 * same request and a page that built one of them in a loop would otherwise make
 * a second call for it.
 */
export function keyOf(method: DescMethod, input: Message): string {
	return `${method.parent.typeName}/${method.name}#${stable(input)}`
}

function stable(v: unknown): string {
	if (v === undefined || v === null) return 'null'
	if (v instanceof Uint8Array) return `b${Array.from(v, (b) => b.toString(16).padStart(2, '0')).join('')}`
	if (Array.isArray(v)) return `[${v.map(stable).join(',')}]`
	if (typeof v === 'object') {
		const es = Object.entries(v as Record<string, unknown>)
			.filter(([k]) => k !== '$typeName' && k !== '$unknown')
			.sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))

		return `{${es.map(([k, w]) => `${k}:${stable(w)}`).join(',')}}`
	}

	return typeof v === 'bigint' ? `${v}n` : JSON.stringify(v)
}

/**
 * itemsOf is the `Add` requests an `AddMany` carries, and what they are, or
 * undefined for any other method.
 *
 * By name and shape, as `Erase` is found: the ORM generates an `AddMany` beside
 * an entity's `Add` taking its `Add` requests as `items`.
 */
export function itemsOf(method: DescMethod, req: Message): { desc: DescMessage; items: Message[] } | undefined {
	if (method.name !== 'AddMany') return undefined

	const f = method.input.fields.find((v) => v.localName === 'items')
	if (f === undefined || f.fieldKind !== 'list' || f.listKind !== 'message') return undefined

	return { desc: f.message, items: (req as unknown as Record<string, Message[]>)[f.localName] ?? [] }
}

/**
 * messageOf is the message a field holds, singly or in a list, or nothing when
 * it holds neither.
 *
 * A repeated message is `fieldKind: "list"` with `listKind: "message"` rather
 * than a message field that repeats, which is the shape that made the first
 * version of this walk skip every list -- so `items` was never looked in, and a
 * `List` normalized nothing at all.
 */
export function messageOf(f: DescField): DescMessage | undefined {
	if (f.fieldKind === 'message') return f.message
	if (f.fieldKind === 'list' && f.listKind === 'message') return f.message

	return undefined
}

/**
 * versioned is a request whose answer goes into the store, with the version of
 * every entity its select reads asked for as well: the store orders two answers
 * about a row by it ([newer]), and a row that came without one reads as older
 * than any it holds and replaces none -- which, since a field a read did not
 * select is not answered, is every read whose select left the stamp out. So
 * what this layer sends asks for it, at every edge the select fills, and
 * `all`, which asks for it already, is left as it is. A request with no select
 * answers everything and is sent as it was written, and so is a call an app
 * makes past this layer: what it asked for is its own.
 *
 * A select is its entity's fields by name, an edge's own select under the
 * edge's name, and is named `<Entity>Select` -- which is how the generator
 * writes it, and how the entity is found here.
 */
export function versioned(d: DescMessage, req: Message, entities: ReadonlyMap<string, EntityDesc>): Message {
	const f = d.fields.find((v) => v.localName === 'select')
	const sel = f === undefined ? undefined : (req as unknown as Record<string, unknown>)['select']
	if (f?.message === undefined || sel === undefined || sel === null) return req

	return create(d, { ...(req as object), select: withVersion(f.message, sel as Record<string, unknown>, entities) } as never)
}

function withVersion(
	d: DescMessage,
	sel: Record<string, unknown>,
	entities: ReadonlyMap<string, EntityDesc>,
): Record<string, unknown> {
	const out: Record<string, unknown> = { ...sel }
	const entity = d.typeName.endsWith('Select') ? entities.get(d.typeName.slice(0, -'Select'.length)) : undefined
	const version = entity?.version
	if (version !== undefined && out['all'] !== true && d.fields.some((v) => v.localName === version)) {
		out[version] = true
	}

	for (const v of d.fields) {
		if (v.fieldKind !== 'message') continue
		const got = out[v.localName]
		if (got === undefined || got === null) continue
		out[v.localName] = create(v.message, withVersion(v.message, got as Record<string, unknown>, entities) as never)
	}

	return create(d, out as never) as unknown as Record<string, unknown>
}
