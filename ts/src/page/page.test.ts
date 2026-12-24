import { Code, ConnectError, type CallOptions } from '@connectrpc/connect'
import { describe, expect, it } from 'vitest'

import { all } from './index.js'

// As in `asset.test.ts`: `lib` here has no `DOM`.
declare const AbortController: new () => { readonly signal: NonNullable<CallOptions['signal']>; abort(): void }

type Req = { after?: string; size?: number }
type Res = { items: string[]; next: string }

/** listOf is a `List` that answers a page by its cursor, and says what it was asked. */
function listOf(pages: Record<string, Res>) {
	const asked: Req[] = []
	const opts: (CallOptions | undefined)[] = []
	const list = async (req: Req, o?: CallOptions): Promise<Res> => {
		asked.push(req)
		opts.push(o)

		const res = pages[req.after ?? '']
		if (res === undefined) throw new Error(`no page at ${req.after}`)

		return res
	}

	return { list, asked, opts }
}

/** taken is what a loop got, and what it threw. */
async function taken<T>(vs: AsyncIterable<T>): Promise<{ got: T[]; err: unknown }> {
	const got: T[] = []
	try {
		for await (const v of vs) got.push(v)
	} catch (err) {
		return { got, err }
	}

	return { got, err: undefined }
}

const three = {
	'': { items: ['a', 'b'], next: '1' },
	'1': { items: ['c'], next: '2' },
	'2': { items: ['d'], next: '' },
}

describe('every page of a list', () => {
	it('is read in order, with the request on each and the caller\'s left as it was', async () => {
		const { list, asked } = listOf(three)
		const req = { size: 2 }

		expect(await taken(all(list, req))).toEqual({ got: ['a', 'b', 'c', 'd'], err: undefined })
		expect(asked).toEqual([
			{ size: 2, after: '' },
			{ size: 2, after: '1' },
			{ size: 2, after: '2' },
		])
		expect(req).toEqual({ size: 2 })
	})

	it('starts at the request\'s cursor, and again for each loop', async () => {
		const { list } = listOf(three)
		const vs = all(list, { after: '1' })

		expect((await taken(vs)).got).toEqual(['c', 'd'])
		expect((await taken(vs)).got).toEqual(['c', 'd'])
	})

	it('is asked for as it is taken, and not after a break', async () => {
		const { list, asked } = listOf(three)
		const vs = all(list)
		expect(asked).toHaveLength(0)

		for await (const v of vs) {
			expect(asked).toHaveLength(1)
			if (v === 'b') break
		}
		expect(asked).toHaveLength(1)
	})

	it('goes on past an empty page that has a next', async () => {
		const { list } = listOf({ '': { items: [], next: '1' }, '1': { items: ['a'], next: '' } })

		expect(await taken(all(list))).toEqual({ got: ['a'], err: undefined })
	})

	it('is an error once a cursor comes back, the first one included', async () => {
		for (const [start, back] of [['', '1'], ['0', '0']] as const) {
			const { list, asked } = listOf({ [start]: { items: ['a'], next: '1' }, '1': { items: ['b'], next: back } })
			const { got, err } = await taken(all(list, { after: start }))

			expect(got).toEqual(['a', 'b'])
			expect(String(err)).toContain('repeated continuation token')
			expect(asked).toHaveLength(2)
		}
	})

	it('throws for one row more than max, and not for as many', async () => {
		const { list } = listOf(three)

		expect((await taken(all(list, {}, { max: 4 }))).err).toBeUndefined()

		const { got, err } = await taken(all(list, {}, { max: 3 }))
		expect(got).toEqual(['a', 'b', 'c'])
		expect(String(err)).toContain('more than the 3 rows')
	})

	it('throws what a call threw, after what it had, and does not ask again', async () => {
		const { list, asked } = listOf({ '': { items: ['a'], next: '1' } })
		const { got, err } = await taken(all(list))

		expect(got).toEqual(['a'])
		expect(String(err)).toContain('no page at 1')
		expect(asked).toHaveLength(2)
	})

	it('stops when it is aborted, between two rows too, and hands the signal to each call', async () => {
		const { list, asked, opts } = listOf(three)
		const ac = new AbortController()

		const got: string[] = []
		const walk = async () => {
			for await (const v of all(list, {}, { signal: ac.signal, timeoutMs: 1_000, max: 9 })) {
				got.push(v)
				ac.abort()
			}
		}
		const err = await walk().catch((e: unknown) => e)

		expect(err).toBeInstanceOf(ConnectError)
		expect((err as ConnectError).code).toBe(Code.Canceled)
		expect(got).toEqual(['a'])
		expect(opts).toEqual([{ signal: ac.signal, timeoutMs: 1_000 }])

		// And one aborted before it began asks for nothing.
		expect((await taken(all(list, {}, { signal: ac.signal }))).err).toBeInstanceOf(ConnectError)
		expect(asked).toHaveLength(1)
	})
})
