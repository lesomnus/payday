// @vitest-environment jsdom

/**
 * A list that grows a page at a time, in a DOM.
 *
 * Over a transport that pages an array, for the reason `react.test.tsx` gives.
 * Its cursor is the last row of the page, as a server's is, so a row added in
 * front moves every page after it.
 */

import { create } from '@bufbuild/protobuf'
import { timestampFromDate } from '@bufbuild/protobuf/wkt'
import { act, cleanup, render } from '@testing-library/react'
import { StrictMode } from 'react'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'

import { pdid } from '@lesomnus/payday'
import { Queries } from '@lesomnus/payday/query'
import { Provider, useList, type App, type List } from '@lesomnus/payday/react'
import { Store } from '@lesomnus/payday/store'

import { entities, Robot } from '../gen/entities.js'
import { RobotSchema, type Robot as RobotMsg } from '../gen/app/robot_pb.js'
import { RobotListResponseSchema, RobotService, type RobotListRequest } from '../gen/app/robot_svc_pb.js'
import { RobotDomain } from '../gen/domains.js'

let tick = 0
function robot(alias: string, id = pdid.newId(RobotDomain).bytes): RobotMsg {
	return create(RobotSchema, { id, alias, dateUpdated: timestampFromDate(new Date(Date.UTC(2026, 0, 1) + tick++)) })
}

let rows: RobotMsg[]
let app: App

/** The cursor of each `List` that was made. */
let asked: string[]

/** Cursors that are refused. */
let refused: Set<string>

/** Answers of a cursor's own, in place of the page of `rows`. */
let canned: Record<string, { items: RobotMsg[]; next: string }>

/** What a page drew, each time it did. */
let drawn: List<RobotMsg>[]

const now = () => drawn.at(-1)!
const names = (v = now()) => v.items.map((r) => r.alias).join(' ')

function page(req: RobotListRequest): { items: RobotMsg[]; next: string } {
	const from = rows.findIndex((r) => r.alias === req.after) + 1
	const items = rows.slice(from, from + req.size)

	return { items, next: from + req.size < rows.length ? items.at(-1)!.alias : '' }
}

beforeEach(() => {
	rows = ['a', 'b', 'c', 'd', 'e'].map((v) => robot(v))
	asked = []
	refused = new Set()
	canned = {}
	drawn = []

	const transport = {
		async unary(method: { name: string }, _signal: unknown, _timeout: unknown, _header: unknown, req: never) {
			const say = (message: unknown) => ({
				stream: false,
				service: RobotService,
				method,
				header: new Headers(),
				message,
				trailer: new Headers(),
			})
			if (method.name === 'Add') {
				const v = robot((req as { alias: string }).alias)
				rows.unshift(v)

				return say(v)
			}

			const { after = '' } = req as RobotListRequest
			asked.push(after)
			if (refused.has(after)) throw new Error(`no ${after}`)

			return say(create(RobotListResponseSchema, canned[after] ?? page(req)))
		},
		async *stream() {
			throw new Error('no stream')
		},
	} as never

	const store = Store.open(entities, { name: 'list', identity: 'x' })
	app = { store, queries: new Queries(store, transport, entities) }
})
afterEach(cleanup)

function Robots(props: { size: number }): null {
	drawn.push(useList(RobotService.method.list, { filters: [], size: props.size }))

	return null
}
const at = (size = 2) => (
	<StrictMode>
		<Provider app={app}>
			<Robots size={size} />
		</Provider>
	</StrictMode>
)

/** settle lets every page that follows another be read. */
const settle = () => act(() => new Promise<void>((ok) => setTimeout(ok, 5)))
const draw = async () => {
	const got = render(at())
	await settle()

	return got
}
const more = async () => {
	act(() => now().more!())
	await settle()
}

describe('a list that grows', () => {
	it('is its first page, then as many as were asked for, until there is no more', async () => {
		render(at())
		expect(now()).toMatchObject({ items: [], pending: true, error: undefined, more: undefined, retry: undefined })
		await settle()
		expect(names()).toBe('a b')
		expect(now().pending).toBe(false)

		// Twice from one drawing is one page, as a second click is.
		const { more: ask } = now()
		act(() => {
			ask!()
			ask!()
		})
		expect(names()).toBe('a b')
		expect(now()).toMatchObject({ pending: true, more: undefined })
		await settle()
		expect(names()).toBe('a b c d')

		await more()
		expect(names()).toBe('a b c d e')
		expect(now()).toMatchObject({ pending: false, error: undefined, more: undefined })
	})

	it('is the same list until something in it changed', async () => {
		const { rerender } = await draw()
		const was = now()
		rerender(at())
		expect(now()).toBe(was)
	})

	it('draws a row of any page as the store has it', async () => {
		await draw()
		await more()

		act(() => app.store.put(Robot.typeName, robot('renamed', rows[2]!.id)))
		expect(names()).toBe('a b renamed d')

		act(() => app.store.apply(Robot.typeName, [{ key: rows[0]!.id }]))
		expect(names()).toBe('b renamed d')
	})

	it('follows its pages where a write moved them, and does not shrink meanwhile', async () => {
		await draw()
		await more()
		await more()
		expect(names()).toBe('a b c d e')

		drawn = []
		await act(async () => {
			await app.queries.call(RobotService.method.add, { alias: 'new' })
		})
		await settle()
		expect(names()).toBe('new a b c d e')
		for (const v of drawn) {
			const all = v.items.map((r) => r.alias)
			expect(all.length).toBeGreaterThanOrEqual(4)
			expect(new Set(all).size).toBe(all.length)
		}

		// The pages it moved away from are let go: what a write reads again at
		// once is the three it is made of now.
		asked = []
		await act(async () => {
			await app.queries.call(RobotService.method.add, { alias: 'newer' })
		})
		expect(asked.slice(0, 3)).toEqual(['', 'a', 'c'])
		await settle()
		expect(names()).toBe('newer new a b c d')
		expect(now().more).toBeDefined()
	})

	it('keeps its rows beside a page that failed, and reads only that again', async () => {
		await draw()
		refused.add('b')
		await more()
		expect(names()).toBe('a b')
		expect(now()).toMatchObject({ pending: false, more: undefined })
		expect(String(now().error)).toContain('no b')

		// Again, and it fails again.
		asked = []
		act(() => now().retry!())
		expect(now()).toMatchObject({ pending: true, error: undefined, retry: undefined })
		await settle()
		expect(String(now().error)).toContain('no b')

		refused.clear()
		act(() => now().retry!())
		await settle()
		expect(names()).toBe('a b c d')
		expect(now()).toMatchObject({ pending: false, error: undefined, retry: undefined })
		expect(asked).toEqual(['b', 'b'])
	})

	it('keeps every row where a page it has fails to be read again', async () => {
		await draw()
		await more()
		refused.add('')
		app.queries.forget()
		await settle()
		expect(names()).toBe('a b c d')
		expect(String(now().error)).toContain('no ')
		expect(now().more).toBeDefined()

		refused.clear()
		asked = []
		act(() => now().retry!())
		await settle()
		expect(asked).toEqual([''])
		expect(now().error).toBeUndefined()
	})

	it('goes on past an empty page that has a next', async () => {
		canned = { '': { items: [], next: '1' }, '1': { items: [], next: 'b' } }
		await draw()
		expect(names()).toBe('c d')
		expect(now().more).toBeDefined()
	})

	it('says so when a cursor comes back, rather than ending there', async () => {
		canned = { b: { items: rows.slice(2, 4), next: 'b' } }
		await draw()
		await more()
		expect(names()).toBe('a b c d')
		expect(now()).toMatchObject({ pending: false, more: undefined })
		expect(String(now().error)).toContain('repeated continuation token')
	})

	it('draws a row that is on two pages once, where it came first', async () => {
		canned = { b: { items: [rows[1]!, rows[2]!], next: '' } }
		await draw()
		await more()
		expect(names()).toBe('a b c')
	})

	it('is another list for another request, from its first page', async () => {
		const { rerender } = await draw()
		await more()
		rerender(at(1))
		await settle()
		expect(names()).toBe('a')
	})

	it('is read by nobody once it is gone', async () => {
		const { unmount } = await draw()
		await more()
		const { more: ask } = now()
		unmount()

		asked = []
		ask?.()
		await app.queries.call(RobotService.method.add, { alias: 'new' })
		await settle()
		expect(asked).toHaveLength(0)
	})
})
