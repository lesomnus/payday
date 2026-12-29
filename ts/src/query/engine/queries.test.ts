import { create, createFileRegistry, type DescMethodUnary, type Message } from '@bufbuild/protobuf'
import { FileDescriptorProtoSchema } from '@bufbuild/protobuf/wkt'
import { Code, ConnectError, createRouterTransport } from '@connectrpc/connect'
import { describe, expect, it } from 'vitest'

import type { EntityDesc } from '../../store/desc.js'
import { Store } from '../../store/store.js'
import { Queries, type CallContext, type Change, type LiveSource } from './index.js'

// A page, a worker and Node have these; `DOM` is not in `lib` here.
declare function setTimeout(f: () => void, ms: number): unknown
type Headers = { get(name: string): string | null; keys(): Iterable<string> }

// The engine by itself, over a schema of its own: what it does with nothing
// plugged in, and what it asks of what is. How it behaves otherwise is held by
// the tests of the app, which run it against a server.
const bytes = { type: 12, label: 1 } as const
const text = { type: 9, label: 1 } as const
const file = create(FileDescriptorProtoSchema, {
	name: 't.proto',
	package: 't',
	syntax: 'proto3',
	messageType: [
		{ name: 'Thing', field: [{ name: 'id', number: 1, ...bytes }, { name: 'alias', number: 2, ...text }] },
		{ name: 'Owner', field: [{ name: 'id', number: 1, ...bytes }, { name: 'alias', number: 2, ...text }] },
		{ name: 'ThingAddRequest', field: [{ name: 'id', number: 1, ...bytes }, { name: 'alias', number: 2, ...text }] },
		{ name: 'BothRequest' },
		{
			name: 'BothResponse',
			field: [
				{ name: 'things', number: 1, type: 11, typeName: '.t.Thing', label: 3 },
				{ name: 'owners', number: 2, type: 11, typeName: '.t.Owner', label: 3 },
			],
		},
	],
	service: [
		{
			name: 'ThingService',
			method: [
				{ name: 'Add', inputType: '.t.ThingAddRequest', outputType: '.t.Thing' },
				{ name: 'Both', inputType: '.t.BothRequest', outputType: '.t.BothResponse' },
			],
		},
	],
})
const registry = createFileRegistry(file, () => undefined)
const service = registry.getService('t.ThingService')!
const Thing = registry.getMessage('t.Thing')!
const Owner = registry.getMessage('t.Owner')!
const add = service.method['add'] as DescMethodUnary
const both = service.method['both'] as DescMethodUnary
const entities: EntityDesc[] = [
	{ typeName: 't.Thing', domain: 1, schema: Thing, service } as EntityDesc,
	{ typeName: 't.Owner', domain: 2, schema: Owner } as EntityDesc,
]

const id = (n: number) => new Uint8Array(16).fill(n)
const row = (desc: typeof Thing, n: number, alias: string) => create(desc, { id: id(n), alias } as never) as Message

/** served is a server of those two methods, and the headers of each call to it. */
function served() {
	const heads: Headers[] = []
	const transport = createRouterTransport((r) =>
		r.service(service, {
			add(req: Message, ctx: { requestHeader: Headers }) {
				heads.push(ctx.requestHeader)
				return create(Thing, { ...(req as object), $typeName: undefined } as never)
			},
			both(_: Message, ctx: { requestHeader: Headers }) {
				heads.push(ctx.requestHeader)
				return create(both.output, { things: [row(Thing, 1, 'thing')], owners: [row(Owner, 2, 'owner')] } as never)
			},
		} as never),
	)

	return { heads, transport }
}

const opened = () => Store.open(entities, { name: 'engine', identity: 'me' })

describe('with nothing plugged in', () => {
	it('says nothing of its caller, keeps nothing of one, and watches nothing', async () => {
		const { heads, transport } = served()
		const store = opened()
		const q = new Queries(store, transport, entities)

		let kept: unknown
		const off = q.subscribeWrites(() => (kept ??= store.writes.all()[0]))
		const w = await q.send(add, { id: id(3), alias: 'a' } as never)
		off()
		await q.flush()

		expect(kept).toMatchObject({ id: w.id, method: 't.ThingService/Add' })
		expect(kept).not.toHaveProperty('meta')
		expect(q.writes()).toEqual([])
		expect(store.row('t.Thing', id(3))).toMatchObject({ alias: 'a' })

		const entry = q.get(both, {} as never)
		await new Promise<void>((ok) => q.subscribe(entry.key, ok))
		expect(q.get(both, {} as never)).toMatchObject({ state: 'ok', live: undefined })
		expect([...heads[0]!.keys()].sort()).toEqual([...heads[1]!.keys()].sort())
		q.close()
	})
})

describe('a call context', () => {
	it('is told what each call is, and refuses a write it cannot speak for without holding up the next', async () => {
		const { heads, transport } = served()
		const asked: string[] = []
		const context: CallContext<{ why: string }, { why: string }> = {
			meta: (opts) => (opts === undefined ? undefined : { why: opts.why }),
			headers(call) {
				asked.push(call.kind)
				if (call.kind !== 'write') return {}
				if (call.meta === undefined) throw new ConnectError('nobody said why', Code.DataLoss)

				return { why: call.meta.why, kept: String(call.at !== undefined) }
			},
		}
		const q = new Queries(opened(), transport, entities, { context })

		await q.call(add, { id: id(1), alias: 'a' } as never, { why: 'called' })
		await q.send(add, { id: id(2), alias: 'b' } as never)
		await q.send(add, { id: id(3), alias: 'c' } as never, { why: 'sent' })
		await q.flush()

		expect(heads.map((h) => [h.get('why'), h.get('kept')])).toEqual([['called', 'false'], ['sent', 'true']])
		expect(q.writes()).toHaveLength(1)
		expect(q.writes()[0]).toMatchObject({ state: 'refused', error: { code: Code.DataLoss, rawMessage: 'nobody said why' } })
		expect(new Set(asked)).toEqual(new Set(['write']))
		q.close()
	})
})

describe('a live source', () => {
	it('changes rows of any entity, a batch at a time', async () => {
		const { transport } = served()
		let push!: (v: readonly Change[]) => void
		const batch = new Promise<readonly Change[]>((ok) => (push = ok))
		const live: LiveSource = {
			source: ({ method }) =>
				method !== both
					? undefined
					: {
							async *open({ onOpen, signal }) {
								onOpen()
								yield await batch
								while (!signal.aborted) await new Promise((ok) => setTimeout(() => ok(undefined), 5))
							},
						},
		}
		const store = opened()
		const q = new Queries(store, transport, entities, { live })
		const { key } = q.get(both, {} as never)
		const until = async (f: () => boolean) => {
			while (!f()) await new Promise((ok) => setTimeout(() => ok(undefined), 5))
		}
		q.subscribe(key, () => {})
		await until(() => q.get(both, {} as never).state === 'ok')

		push([
			{ typeName: 't.Thing', id: id(1), value: row(Thing, 1, 'moved') },
			{ typeName: 't.Owner', id: id(2) },
		])
		await until(() => q.get(both, {} as never).live === true)
		expect(store.row('t.Thing', id(1))).toMatchObject({ alias: 'moved' })
		expect(store.row('t.Owner', id(2))).toBeUndefined()
		q.close()
	})
})
