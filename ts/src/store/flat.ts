/**
 * Taking a message apart, and putting one back together.
 *
 * This is the half of the store that the generator used to write per entity,
 * and the reason it does not have to is that a protobuf-es descriptor knows
 * every field's name and kind at run time. So `flatten` and `nest` are written
 * once, here, for every entity there will ever be.
 *
 * @module
 */

import { isFieldSet, type DescField, type DescMessage, type Message } from '@bufbuild/protobuf'
import { FeatureSet_FieldPresence } from '@bufbuild/protobuf/wkt'

import { key } from './desc.js'
import type { EntityDesc, Row } from './desc.js'

/**
 * Selected is what a request asked of a row: the select it carried, and the
 * message that select is.
 *
 * The descriptor is here because the store has nothing else to read the
 * select by. Its fields are the entity's by name, which is how the generator
 * writes both, but which of the entity's fields the select has a word for,
 * and whether a word is a switch or the select of an edge, is the select's
 * descriptor to say -- and an edge's own select is reached through it, at any
 * depth.
 *
 * Nothing at all is said of a reply to a request that carried no select,
 * because the server answers such a request with everything.
 */
export interface Selected {
	readonly schema: DescMessage
	readonly select: Message
}

/**
 * flatten turns a message into the row a table holds, and answers with the
 * neighbours it was carrying.
 *
 * Three things happen, and each is what makes this a store rather than a
 * cache of responses.
 *
 * **A reference becomes a key.** A row that arrived with its tenant nested is
 * stored as `tenantId`, and the tenant is stored once in its own table. Keeping
 * the nested copy would mean a tenant renamed in one place and stale in five
 * others, which is the ordinary way a cache goes wrong.
 *
 * **Bytes become text.** An identifier is sixteen bytes on the wire and a hex
 * string here; see [key] for why. It also means every reference in the store is
 * comparable with `===`, which a `Uint8Array` is not.
 *
 * **What was asked is what is said.** `said` is every key of the row the
 * reply speaks for: each field `asked` asked for, and every field when it is
 * undefined, which is what the server answers a request with no select. A
 * field it speaks for that arrived is in `row`; one that has presence and did
 * not arrive is not, and is cleared -- absent from the row, as it is from a
 * row first written without it. A field it does not speak for is in neither,
 * whatever the message reads there: a scalar of an entity has implicit
 * presence, so one nobody asked for reads as its default, and that default is
 * not an answer.
 *
 * A neighbour is written by the same rule: by what its edge's own select asked
 * of it, or as everything where no select said.
 */
export function flatten(
	desc: EntityDesc,
	v: Message,
	asked?: Selected,
): { row: Row; said: string[]; nested: Array<{ to: string; value: Message; asked: Selected | undefined }> } {
	const refs = new Map((desc.refs ?? []).map((r) => [r.field, r.to]))
	const row: Record<string, unknown> = {}
	const said: string[] = []
	const nested: Array<{ to: string; value: Message; asked: Selected | undefined }> = []
	const id = desc.key ?? 'id'

	for (const f of fields(desc.schema)) {
		const name = f.localName
		const ask = asked === undefined || name === id ? everything : askedOf(asked, f)
		if (ask === undefined) continue

		const got = (v as Record<string, unknown>)[name]
		const to = refs.get(name)
		if (to !== undefined) {
			said.push(`${name}Id`)
			if (got === undefined || got === null) continue

			// A neighbour. What is kept here is its key, and the neighbour
			// itself goes to its own table -- unless the server sent only the
			// key, which is how it answers an edge nobody gave a select of its
			// own, and an edge to a row the caller may not see.
			const n = got as Message
			row[`${name}Id`] = key((n as unknown as Record<string, unknown>).id as Uint8Array | undefined)

			const schema = f.message ?? desc.schema
			if (ask === everything || ask === reference) {
				if (isWhole(schema, n)) nested.push({ to, value: n, asked: undefined })
			} else if (carries(schema, n)) {
				nested.push({ to, value: n, asked: ask })
			}

			continue
		}

		said.push(name)
		if (got === undefined || got === null) continue
		if (hasPresence(f) && !isFieldSet(v as never, f)) continue

		row[name] = isBytes(f) ? key(got as Uint8Array) : got
	}

	return { row: row as Row, said, nested }
}

/** everything is a field asked for whole: there was no select, or it has no word for the field. */
const everything = Symbol('everything')

/** reference is an edge asked for as its key alone: `all`, with no select of the edge's own. */
const reference = Symbol('reference')

/**
 * askedOf is what `asked` asked of one field of the entity: nothing, the
 * field, its reference, or -- for an edge -- the select its neighbour is
 * read by.
 *
 * It mirrors `pdUnselect`, which the generator writes into every app's Sink
 * (`internal/pdgen/list.go`) and every `Get` and `List` with a select is
 * answered through, and the read before it (`<Entity>Select` in the app's
 * `server/bare`):
 *
 *   - A switch is asked when it is on or `all` is.
 *   - An edge with a select of its own is asked, and its neighbour is read
 *     by that select. One with none is asked only under `all`, which reads
 *     every column and so the edge's key; otherwise its key is not read and
 *     the edge never arrives.
 *   - A field the select has no word for is left alone by the server, so
 *     it is answered as it was read.
 *
 * The identifier is always answered, and `all` is not a field.
 */
function askedOf(asked: Selected, f: DescField): typeof everything | typeof reference | Selected | undefined {
	const sd = asked.schema.fields.find((v) => v.localName === f.localName)
	if (sd === undefined || sd.localName === 'all') return everything

	const all = (asked.select as unknown as Record<string, unknown>)['all'] === true
	if (sd.fieldKind === 'scalar' && sd.scalar === 8 /* ScalarType.BOOL */) {
		return all || (asked.select as unknown as Record<string, unknown>)[sd.localName] === true ? everything : undefined
	}

	if (sd.fieldKind === 'message' && f.fieldKind === 'message') {
		if (isFieldSet(asked.select as never, sd)) {
			return { schema: sd.message, select: (asked.select as unknown as Record<string, Message>)[sd.localName]! }
		}

		return all ? reference : undefined
	}

	return everything
}

/**
 * carries reports whether a neighbour an edge's select asked for is a row or
 * only a reference to one.
 *
 * The server answers an edge whose row the caller may not see as the key
 * alone, as it answers an edge nobody gave a select: the narrowing an edge's
 * select is read through leaves the neighbour unread, and the relations clear
 * one they refuse to its key (`Guard.Carried` in payday's `relation`). So a neighbour that
 * arrived with nothing but its key is that reference, and writing it as a
 * row would clear every field its select asked for. One that carries
 * anything else is the row its select read -- which, from the query layer,
 * has its version at the least, since every select it sends asks for that.
 */
function carries(d: DescMessage, v: Message): boolean {
	return d.fields.some((f) => f.localName !== 'id' && isFieldSet(v as never, f))
}

/**
 * hasPresence is whether a field can be unset as well as empty: a message, or
 * a scalar declared with explicit presence. For the rest, what the message
 * reads is what arrived, its default included.
 */
function hasPresence(f: DescField): boolean {
	if (f.fieldKind === 'message') return true
	if (f.fieldKind === 'scalar' || f.fieldKind === 'enum') return f.presence !== FeatureSet_FieldPresence.IMPLICIT

	return false
}

/**
 * isWhole reports whether a nested message is a row or only a reference to one,
 * where no select said what was asked of it.
 *
 * A reply to a request with no select carries a neighbour as the server read
 * it: the whole row where something loaded it -- a list's `with:` -- and
 * otherwise nothing but the identifier. Storing the second as if
 * it were the first replaces a complete row with an almost-empty one, and does
 * it silently -- an empty string is a legal name.
 *
 * The test is whether any field besides the key differs from its default, and
 * it is asked of the **descriptor** rather than of the object. That is not
 * fussiness: a message built by protobuf-es has every field present, so
 * `Object.entries` sees `labels: {}` and `alias: ""` on a message that carries
 * nothing at all. Reading the descriptor is the difference between "this field
 * exists" and "this field was said", and only the second one means anything
 * here.
 *
 * There is no flag on the wire for this, and there should not be: a request
 * asked for some of a row and got what it asked for. What is missing is the
 * question nobody asked.
 */
function isWhole(d: DescMessage, v: Message): boolean {
	const got = v as Record<string, unknown>

	for (const f of d.fields) {
		if (f.localName === 'id') continue

		// The timestamps are never evidence. A caller does not write them --
		// the server stamps them -- so their presence says nothing about
		// whether this message is a row or a reference to one. It is not a
		// nicety: a Go server sends an unselected `date_updated` as Go's zero
		// time, which is the year 1, which is a value. Reading that as data is
		// how a reference-only tenant gets stored as a nameless tenant.
		if (f.fieldKind === 'message' && f.message?.typeName === 'google.protobuf.Timestamp') continue

		const w = got[f.localName]
		if (w === undefined || w === null) continue

		switch (typeof w) {
			case 'string':
				if (w !== '') return true
				continue
			case 'number':
				if (w !== 0) return true
				continue
			case 'bigint':
				if (w !== 0n) return true
				continue
			case 'boolean':
				if (w) return true
				continue
		}

		if (w instanceof Uint8Array) {
			if (w.length > 0) return true
			continue
		}
		if (Array.isArray(w)) {
			if (w.length > 0) return true
			continue
		}
		if (typeof w === 'object') {
			// A map or a nested message. Both are objects with keys, and an
			// empty one of either says nothing.
			if (Object.keys(w as object).some((k) => k !== '$typeName')) return true
			continue
		}
	}

	return false
}

/** fields is every declared field of a message, including those in a oneof. */
export function* fields(d: DescMessage): Generator<DescField> {
	for (const f of d.fields) yield f
}

function isBytes(f: DescField): boolean {
	return f.fieldKind === 'scalar' && f.scalar === 12 /* ScalarType.BYTES */
}

/**
 * newer reports whether `a` should replace `b`.
 *
 * The version is a timestamp the server stamps on every write, and comparing it
 * is the whole of what keeps a late answer from erasing a fresh one. Two
 * answers about one row arrive out of order often enough to be ordinary: a
 * snapshot racing an event, a reconnection replaying, an outbox draining after
 * a restart.
 *
 * An entity with no version always replaces, and that is not a compromise --
 * generation refuses a `watch:` without one, so the only entities that get here
 * are ones nothing streams, whose rows change only when this client asked them
 * to.
 */
export function newer(desc: EntityDesc, a: Row, b: Row | undefined): boolean {
	if (b === undefined) return true
	if (desc.version === undefined) return true

	return stamp(a[desc.version]) >= stamp(b[desc.version])
}

/** stamp is a protobuf Timestamp as a number, and 0 for one that is not there. */
function stamp(v: unknown): number {
	if (v === undefined || v === null) return 0

	const t = v as { seconds?: bigint; nanos?: number }
	if (t.seconds === undefined) return 0

	return Number(t.seconds) * 1e9 + (t.nanos ?? 0)
}
