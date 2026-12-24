import { create } from '@bufbuild/protobuf'
import type { Transport } from '@connectrpc/connect'
import { describe, expect, it } from 'vitest'
import { ResourceService } from '../../gen/payday/resource_pb.js'
import { withHeaders } from './headers.js'

type Got = { get(k: string): string | null; set(k: string, v: string): void }
type HeadersInit = Parameters<Transport['unary']>[3]
declare const Headers: { new (init?: unknown): Got }

const method = ResourceService.method.watch
const unaryMethod = { ...method, methodKind: 'unary' as const }
const input = async function* () { yield {} }

/** A transport that keeps the arguments each call reached it with. */
function fixture() {
	const calls: unknown[][] = []
	const answer = { service: method.parent, method, header: new Headers(), trailer: new Headers() }
	const inner = {
		async unary(...args: unknown[]) {
			calls.push(args)
			return { ...answer, stream: false, message: create(method.output) }
		},
		async stream(...args: unknown[]) {
			calls.push(args)
			return { ...answer, stream: true, message: (async function* () {})() }
		},
	} as unknown as Transport

	return { inner, calls, header: (i: number) => new Headers(calls[i]?.[3]) }
}

const sent = (v: Record<string, string>) => v as unknown as HeadersInit

describe('withHeaders', () => {
	it('puts the headers on a unary call and on a stream, beside the call own', async () => {
		const f = fixture()
		const t = withHeaders(f.inner, { authorization: 'Plain @acme/admin' })

		await t.unary(unaryMethod, undefined, undefined, sent({ 'x-own': '1' }), {})
		await t.stream(method, undefined, undefined, undefined, input())

		expect(f.header(0).get('authorization')).toBe('Plain @acme/admin')
		expect(f.header(0).get('x-own')).toBe('1')
		expect(f.header(1).get('authorization')).toBe('Plain @acme/admin')
	})

	it('replaces the call own header of the name, and leaves what it was given alone', async () => {
		const f = fixture()
		const own = new Headers({ Authorization: 'Plain @acme/somebody' })
		await withHeaders(f.inner, [['authorization', 'Plain @acme/admin']]).unary(unaryMethod, undefined, undefined, own as unknown as HeadersInit, {})

		expect(f.header(0).get('authorization')).toBe('Plain @acme/admin')
		expect(own.get('authorization')).toBe('Plain @acme/somebody')
	})

	it('hands on every other argument as it came', async () => {
		const f = fixture()
		const t = withHeaders(f.inner, { a: 'b' })
		const [signal, message, values] = [{}, {}, {}] as never[]

		await t.unary(unaryMethod, signal, 250, undefined, message as never, values)
		await t.stream(method, signal, 500, undefined, message as never, values)

		for (const [i, m, ms] of [[0, unaryMethod, 250], [1, method, 500]] as const) {
			const [gotMethod, gotSignal, gotMs, , gotMessage, gotValues] = f.calls[i] ?? []
			expect(gotMethod).toBe(m)
			expect(gotSignal).toBe(signal)
			expect(gotMs).toBe(ms)
			expect(gotMessage).toBe(message)
			expect(gotValues).toBe(values)
		}
	})
})
