/**
 * A watched query stays live for as long as somebody is asking.
 *
 * In two halves. What a reopened stream has to bring back is asked of the
 * actual server, with only the way to it taken away: the wrapper ends a stream
 * the way a deploy, a broker or a proxy does, and what is on the other side is
 * real. **When** it is reopened is asked of a transport that answers from a
 * script, under a clock the test moves, since a wait that is measured is a wait
 * that is flaky.
 */

import { create } from '@bufbuild/protobuf'
import { createGrpcTransport } from '@connectrpc/connect-node'
import { Code, ConnectError, createClient, type Transport } from '@connectrpc/connect'
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest'

import { pdid } from '@lesomnus/payday'
import { DOMAIN, Reason } from '@lesomnus/payday/pderr'
import { Queries, type Entry } from '@lesomnus/payday/query'
import { ErrorInfoSchema, RetryInfoSchema } from '@lesomnus/payday/rpc'
import { Store } from '@lesomnus/payday/store'

import { entities } from '../gen/entities.js'
import { RobotSchema } from '../gen/app/robot_pb.js'
import { RobotListResponseSchema, RobotService, RobotWatchResponseSchema } from '../gen/app/robot_svc_pb.js'
import { TenantService } from '../gen/app/payday/tenant_svc_pb.js'
import { RobotDomain } from '../gen/domains.js'
import { start, type Server } from './testsrv.js'

let n = 0

/** opened is one page's store and queries over `t`. */
function opened(t: Transport): Queries {
	return new Queries(Store.open(entities, { name: 'live', identity: `t${n++}` }), t, entities)
}

/** one is the list of one row, which is a list that is watched. */
function one(id: Uint8Array) {
	return { filters: [{ ref: { key: { case: 'id' as const, value: id } } }] }
}

/** fellBehind is a stream ended the way the server ends one that did not keep up. */
function fellBehind(): ConnectError {
	return new ConnectError('fell behind', Code.ResourceExhausted, undefined, [
		{ desc: ErrorInfoSchema, value: { domain: DOMAIN, reason: Reason.FellBehind } },
	])
}

describe('against the server, a query whose stream ends', () => {
	let srv: Server
	let transport: Transport
	let credential = 'Plain @acme/admin'

	beforeAll(async () => {
		srv = await start()
		transport = createGrpcTransport({
			baseUrl: `http://${srv.addr}`,
			interceptors: [
				(next) => (req) => {
					if (credential !== '') req.header.set('authorization', credential)
					return next(req)
				},
			],
		})
	}, 90_000)
	afterAll(() => srv?.stop())

	let q: Queries | undefined
	afterEach(() => {
		q?.close()
		credential = 'Plain @acme/admin'
	})

	/** Way is the way to the server: what goes over it, and how its streams end. */
	interface Way {
		lists: number
		watches: number
		/** How long each stream is let live, and what it then ends with; undefined lets it be. */
		ends: { ms: number; with?: () => ConnectError } | undefined
		/** Until when nothing answers. */
		down: number
		/** End the stream that is open, now. */
		cut: (err?: ConnectError) => void
		over: Transport
	}

	function way(): Way {
		const gone = () => new ConnectError('nobody is listening', Code.Unavailable)
		const w: Way = {
			lists: 0,
			watches: 0,
			ends: undefined,
			down: 0,
			cut: () => {},
			over: {
				async unary(method, ...rest) {
					if (method.name === 'List') w.lists++
					if (Date.now() < w.down) throw gone()
					return transport.unary(method, ...rest)
				},
				async stream(method, signal, ...rest) {
					w.watches++
					if (Date.now() < w.down) throw gone()

					const ac = new AbortController()
					signal?.addEventListener('abort', () => ac.abort())
					const res = await transport.stream(method, ac.signal, ...rest)

					const over = new Promise<{ err: ConnectError | undefined }>((ok) => {
						w.cut = (err) => ok({ err })
						const ends = w.ends
						if (ends !== undefined) setTimeout(() => ok({ err: ends.with?.() }), ends.ms)
					})

					return {
						...res,
						message: (async function* () {
							const it = res.message[Symbol.asyncIterator]()
							for (;;) {
								const got = await Promise.race([it.next(), over])
								if ('err' in got) {
									ac.abort()
									if (got.err !== undefined) throw got.err
									return
								}
								if (got.done) return
								yield got.value
							}
						})(),
					}
				},
			},
		}

		return w
	}

	async function made(): Promise<Uint8Array> {
		const tenant = await createClient(TenantService, transport).get({ ref: { key: { case: 'alias', value: 'acme' } } })
		const row = await createClient(RobotService, transport).add({
			tenant: { key: { case: 'id', value: tenant.id } },
			alias: named('lv'),
		})

		return row.id
	}

	const named = (prefix: string) => `${prefix}-${pdid.newId(RobotDomain)}`.slice(0, 24)

	/** renamed is somebody else changing the row, past every layer here. */
	async function renamed(id: Uint8Array): Promise<string> {
		const alias = named('rn')
		const c = createClient(RobotService, transport)
		const ref = { key: { case: 'id' as const, value: id } }
		const { dateUpdated } = await c.get({ ref })
		await c.patch({ ref, dateUpdated: dateUpdated!, alias })

		return alias
	}

	const until = (f: () => boolean) => vi.waitFor(() => expect(f()).toBe(true), { timeout: 15_000, interval: 10 })

	/** left lets streams be from here on, once the last that was to end has. */
	async function left(w: Way): Promise<void> {
		w.ends = undefined
		await new Promise((ok) => setTimeout(ok, 200))
	}

	/** drawn draws the list of one row, and keeps every state it was ever in. */
	function drawn(w: Way, id: Uint8Array) {
		q = opened(w.over)
		const at = q
		const now = () => at.get(RobotService.method.list, one(id))
		const seen: Entry[] = []
		at.subscribe(now().key, () => seen.push(now()))

		return { now, seen, alias: () => now().data?.items[0]?.alias }
	}

	it('normally, every 50 ms, keeps being opened and ends live', { timeout: 30_000 }, async () => {
		const id = await made()
		const w = way()
		w.ends = { ms: 50 }
		const { now, seen, alias } = drawn(w, id)

		await until(() => w.watches >= 5)
		await left(w)
		await until(() => now().live === true)

		const last = await renamed(id)
		await until(() => alias() === last)
		expect(now()).toMatchObject({ state: 'ok', live: true })
		expect(seen.map((v) => v.state)).not.toContain('error')
	})

	it('for having fallen behind, every time, keeps being opened and ends live', { timeout: 30_000 }, async () => {
		const id = await made()
		const w = way()
		w.ends = { ms: 50, with: fellBehind }
		const { now, seen, alias } = drawn(w, id)

		await until(() => w.watches >= 5)
		await left(w)
		await until(() => now().live === true)

		const last = await renamed(id)
		await until(() => alias() === last)
		expect(now()).toMatchObject({ state: 'ok', live: true })
		expect(seen.map((v) => v.state)).not.toContain('error')
	})

	it('with the server gone for a while, says so, keeps its answer, and comes back', { timeout: 30_000 }, async () => {
		const id = await made()
		const w = way()
		const { now, seen, alias } = drawn(w, id)
		await until(() => now().live === true)

		// Twice, because the first is the one that always worked.
		for (let i = 0; i < 2; i++) {
			// Long enough that the first read to ask again is refused as well,
			// whichever part of its wait it took.
			w.down = Date.now() + 400
			const lists = w.lists
			w.cut()
			await until(() => now().live === false)
			expect(alias()).toBeDefined()

			// While nothing is open, so only a read or a snapshot can say it.
			const last = await renamed(id)
			expect(alias()).not.toBe(last)

			await until(() => now().live === true)
			expect(w.lists - lists).toBeGreaterThanOrEqual(2)
			expect(alias()).toBe(last)
		}

		expect(seen.map((v) => v.state)).not.toContain('error')
	})

	it('for its credential, waits for another and is live under it', { timeout: 30_000 }, async () => {
		const id = await made()
		const w = way()
		const { now, alias } = drawn(w, id)
		await until(() => now().live === true)

		credential = ''
		w.cut(new ConnectError('the credential has ended', Code.Unauthenticated))

		// The server refuses the read as well, which is what a page notices.
		await until(() => now().state === 'error')
		expect((now().error as ConnectError).code).toBe(Code.Unauthenticated)
		expect(now().live).toBe(false)

		const lists = w.lists
		await new Promise((ok) => setTimeout(ok, 1_000))
		expect(w.lists, 'it asks again with the credential that was refused').toBe(lists)

		credential = 'Plain @acme/admin'
		const last = await renamed(id)
		await q!.call(RobotService.method.get, { ref: { key: { case: 'id', value: id } } }, { revalidate: false })

		await until(() => now().live === true)
		expect(now().state).toBe('ok')
		expect(alias()).toBe(last)
	})
})

describe('when a stream is opened again', () => {
	const id = pdid.newId(RobotDomain).bytes

	/** Ending is what a scripted call does: hang open after `opens`, or end. */
	type Ending = 'open' | 'silent' | 'closed' | ConnectError

	/** What the script says next; past its end, the last of it for ever. */
	let watches: Ending[]
	let lists: ('ok' | ConnectError)[]

	/** How long a `List` takes to answer. */
	let slow: number

	/** When each call was made, by the fake clock. */
	let at: { list: number[]; watch: number[] }

	const next = <T>(vs: T[], i: number): T => vs[Math.min(i, vs.length - 1)]!

	/** end ends the stream that is open. */
	let end: (err?: ConnectError) => void

	const answer = () => create(RobotSchema, { id, alias: 'arm-01' })
	const scripted = {
		async unary(method: { name: string }) {
			if (method.name === 'List') {
				at.list.push(Date.now())
				const v = next(lists, at.list.length - 1)
				if (slow > 0) await new Promise((ok) => setTimeout(ok, slow))
				if (v !== 'ok') throw v
			}

			return {
				stream: false,
				service: RobotService,
				method,
				header: new Headers(),
				message: method.name === 'List' ? create(RobotListResponseSchema, { items: [answer()] }) : answer(),
				trailer: new Headers(),
			}
		},
		async stream(method: { name: string }, signal?: AbortSignal) {
			at.watch.push(Date.now())
			const v = next(watches, at.watch.length - 1)
			if (v instanceof ConnectError) throw v

			const over = new Promise<void>((ok, no) => {
				end = (err) => (err === undefined ? ok() : no(err))
				signal?.addEventListener('abort', () => no(new ConnectError('aborted', Code.Canceled)))
			})
			over.catch(() => {})

			return {
				stream: true,
				service: RobotService,
				method,
				header: new Headers(),
				trailer: new Headers(),
				message: (async function* () {
					if (v === 'closed') return
					if (v === 'open') yield create(RobotWatchResponseSchema, { items: [{ id, value: answer() }] })
					await over
				})(),
			}
		},
	} as unknown as Transport

	let q: Queries

	beforeEach(() => {
		vi.useFakeTimers()
		// The whole of each wait, so that what is measured is the wait.
		vi.spyOn(Math, 'random').mockReturnValue(1)

		watches = ['open']
		lists = ['ok']
		slow = 0
		at = { list: [], watch: [] }
		q = opened(scripted)
	})
	afterEach(() => {
		q.close()
		expect(vi.getTimerCount(), 'closed queries left a timer').toBe(0)
		vi.useRealTimers()
		vi.restoreAllMocks()
		vi.unstubAllGlobals()
	})

	const now = (input: ReturnType<typeof one> = one(id)) => q.get(RobotService.method.list, input)
	const pass = (ms: number) => vi.advanceTimersByTimeAsync(ms)
	const draw = async () => {
		const off = q.subscribe(now().key, () => {})
		await pass(0)

		return off
	}

	/** gaps is how long passed between one call and the next. */
	const gaps = (vs: number[]) => vs.slice(1).map((v, i) => v - vs[i]!)

	const unavailable = new ConnectError('no', Code.Unavailable)
	const unauthenticated = new ConnectError('who', Code.Unauthenticated)

	it('waits longer each time, and never longer than eight seconds', async () => {
		watches = [unavailable]
		await draw()
		expect(now()).toMatchObject({ state: 'ok', live: false })

		await pass(60_000)
		expect(gaps(at.watch).slice(0, 8)).toEqual([250, 500, 1000, 2000, 4000, 8000, 8000, 8000])

		// Each is the query read again, not the stream alone.
		expect(at.list).toEqual(at.watch)
	})

	it('takes a random part of the upper half of a wait', async () => {
		vi.mocked(Math.random).mockReturnValue(0)
		watches = [unavailable]
		await draw()

		await pass(2_000)
		expect(gaps(at.watch).slice(0, 3)).toEqual([125, 250, 500])
	})

	it('starts over after a stream that delivered something', async () => {
		watches = [unavailable, unavailable, unavailable, 'open', unavailable]
		await draw()
		await pass(1_750)
		expect(at.watch).toHaveLength(4)
		expect(now().live).toBe(true)

		end()
		await pass(0)
		expect(now().live).toBe(false)
		await pass(249)
		expect(at.watch).toHaveLength(4)
		await pass(1)
		expect(at.watch).toHaveLength(5)
	})

	it('starts over after a stream that stayed open with nothing to say', async () => {
		watches = [unavailable, unavailable, unavailable, 'silent', unavailable]
		await draw()
		await pass(1_750)
		expect(at.watch).toHaveLength(4)
		expect(now().live).toBe(false)

		await pass(5_000)
		expect(now().live, 'a quiet stream is a live one').toBe(true)

		end()
		await pass(250)
		expect(at.watch).toHaveLength(5)
	})

	it('does not start over after one that was closed without a word', async () => {
		watches = ['closed']
		await draw()
		await pass(1_750)
		expect(gaps(at.watch)).toEqual([250, 500, 1000])
	})

	it.each(['Unavailable', 'ResourceExhausted', 'Aborted', 'Internal', 'Unknown', 'DeadlineExceeded'] as const)(
		'is opened again after %s, however often',
		async (code) => {
			watches = [...Array.from({ length: 6 }, () => new ConnectError('no', Code[code])), 'open']
			await draw()
			await pass(60_000)

			expect(at.watch).toHaveLength(7)
			expect(now()).toMatchObject({ state: 'ok', live: true })
		},
	)

	it.each(['InvalidArgument', 'PermissionDenied', 'NotFound', 'FailedPrecondition'] as const)(
		'is not opened again after %s, until somebody asks',
		async (code) => {
			watches = [new ConnectError('no', Code[code]), 'open']
			const off = await draw()
			await pass(60_000)

			expect(at).toMatchObject({ list: [expect.anything()], watch: [expect.anything()] })
			expect(vi.getTimerCount()).toBe(0)
			expect(now()).toMatchObject({ state: 'ok', live: false })

			// Drawn again, it is asked for again.
			off()
			await draw()
			expect(now().live).toBe(true)
		},
	)

	it('is asked for again by forget after a refusal', async () => {
		watches = [new ConnectError('no', Code.PermissionDenied), 'open']
		await draw()
		q.forget()
		await pass(0)
		expect(now().live).toBe(true)
	})

	it('is not opened again where nothing is published, and that is not a loss', async () => {
		watches = [new ConnectError('no', Code.Unimplemented)]
		await draw()
		await pass(60_000)

		expect(at.watch).toHaveLength(1)
		expect(now().state).toBe('ok')
		expect(now().live).toBeUndefined()
	})

	it('waits as long as the server says, and its own wait after', async () => {
		watches = [
			new ConnectError('too many', Code.ResourceExhausted, undefined, [
				{ desc: RetryInfoSchema, value: { retryDelay: { seconds: 3n, nanos: 0 } } },
			]),
			'open',
		]
		await draw()
		await pass(60_000)
		expect(gaps(at.watch)).toEqual([3_250])
	})

	it('is opened again at once when it fell behind, and only once in a row', async () => {
		await draw()
		end(fellBehind())
		await pass(1)
		expect(at.watch).toHaveLength(2)

		end(fellBehind())
		await pass(249)
		expect(at.watch).toHaveLength(2)
		await pass(1)
		expect(at.watch).toHaveLength(3)

		await pass(5_000)
		end(fellBehind())
		await pass(1)
		expect(at.watch).toHaveLength(4)
	})

	it('asks once with whatever credential the page has now, then waits for a call to be answered', async () => {
		await draw()
		watches = [unauthenticated]
		end(unauthenticated)
		await pass(60_000)

		expect(at.watch).toHaveLength(2)
		expect(vi.getTimerCount()).toBe(0)
		expect(now().live).toBe(false)

		watches = ['open']
		await q.call(RobotService.method.get, { ref: { key: { case: 'id', value: id } } })
		await pass(0)
		expect(at.watch).toHaveLength(3)
		expect(now().live).toBe(true)
	})

	it('is opened again under a credential that was replaced, with nobody asking', async () => {
		await draw()
		end(unauthenticated)
		await pass(250)
		expect(now().live).toBe(true)
	})

	it('does not have two waiting queries start each other', async () => {
		watches = [unauthenticated]
		const other = one(pdid.newId(RobotDomain).bytes)
		await draw()
		q.subscribe(now(other).key, () => {})
		await pass(60_000)

		const was = at.watch.length
		await q.call(RobotService.method.get, { ref: { key: { case: 'id', value: id } } })
		await pass(60_000)
		expect(at.watch.length - was).toBe(2)
	})

	it('reads again a watched query whose first read found nobody', async () => {
		lists = [unavailable, unavailable, 'ok']
		await draw()
		expect(now().state).toBe('error')

		await pass(750)
		expect(now()).toMatchObject({ state: 'ok', live: true })
	})

	it('waits for the browser to be online', async () => {
		const page = new EventTarget()
		vi.stubGlobal('addEventListener', page.addEventListener.bind(page))
		vi.stubGlobal('removeEventListener', page.removeEventListener.bind(page))
		const browser = { onLine: true }
		vi.stubGlobal('navigator', browser)

		await draw()
		browser.onLine = false
		end(unavailable)
		await pass(60_000)
		expect(at.list).toHaveLength(1)
		expect(vi.getTimerCount()).toBe(0)

		browser.onLine = true
		page.dispatchEvent(new Event('online'))
		await pass(0)
		expect(now().live).toBe(true)

		// Heard once: the next is somebody else's.
		page.dispatchEvent(new Event('online'))
		await pass(0)
		expect(at.list).toHaveLength(2)

		// And a query that is gone by then does not hear it.
		browser.onLine = false
		end(unavailable)
		await pass(60_000)
		q.close()
		page.dispatchEvent(new Event('online'))
		await pass(0)
		expect(at.list).toHaveLength(2)
	})

	it('believes an answered call over a browser that says it is offline', async () => {
		vi.stubGlobal('addEventListener', () => {})
		vi.stubGlobal('removeEventListener', () => {})
		vi.stubGlobal('navigator', { onLine: false })

		await draw()
		end()
		await pass(60_000)
		expect(now().live).toBe(false)

		await q.call(RobotService.method.get, { ref: { key: { case: 'id', value: id } } })
		await pass(0)
		expect(now().live).toBe(true)
	})

	it('is not while nobody draws it: while it waits, while it is open, while it is read', async () => {
		watches = ['open', unavailable]
		let off = await draw()
		expect(vi.getTimerCount()).toBe(1)
		off()
		expect(vi.getTimerCount()).toBe(0)

		off = await draw()
		expect(vi.getTimerCount()).toBe(1)
		off()
		expect(vi.getTimerCount()).toBe(0)

		// Let go before the read is answered, which opens nothing.
		q.subscribe(now().key, () => {})()
		const was = at.watch.length
		await pass(60_000)
		expect(at.watch).toHaveLength(was)
		expect(vi.getTimerCount()).toBe(0)
		expect(now().live).toBeUndefined()
	})

	it('says nothing of a query that is not watched', async () => {
		const asks = [
			[{ filters: [] }, {}],
			[{ filters: [{ tenant: { key: { case: 'alias' as const, value: 'acme' } } }] }, {}],
			[one(id), { watch: false }],
		] as const
		for (const [input, opts] of asks) {
			const e = q.get(RobotService.method.list, input as never, opts)
			const off = q.subscribe(e.key, () => {})
			await pass(60_000)
			const got = q.get(RobotService.method.list, input as never, opts)
			expect(got.state).toBe('ok')
			expect(got.live).toBeUndefined()
			off()
		}
		expect(at.watch).toHaveLength(0)
	})

	it('keeps the same answer when only whether it is live changed', async () => {
		await draw()
		const was = now()
		end()
		await pass(0)
		expect(now()).not.toBe(was)
		expect(now().data).toBe(was.data)
		expect(now().rev).toBe(was.rev)
	})

	describe('a query read every so often', () => {
		const every = (ms: number, on = q) => {
			const e = on.get(RobotService.method.list, { filters: [] })

			return on.subscribe(e.key, () => {}, { every: ms })
		}
		const got = () => q.get(RobotService.method.list, { filters: [] })

		/** reads is when each `List` was made, from the first. */
		const reads = () => at.list.map((v) => v - at.list[0]!)

		it('is read that long after its last answer', async () => {
			slow = 2_000
			every(5_000)
			await pass(16_000)
			expect(reads()).toEqual([0, 7_000, 14_000])
		})

		it('is not read for an interval that is none', async () => {
			every(0)
			every(NaN)
			await pass(60_000)
			expect(reads()).toEqual([0])
		})

		it('is read at the shortest interval of those drawing it', async () => {
			every(10_000)
			await pass(4_000)

			// Counted from the answer that is there, not from who came.
			const off = every(5_000)
			await pass(6_000)
			expect(reads()).toEqual([0, 5_000, 10_000])

			// One that asked for none does not hold it up, and one that has gone
			// takes its interval along.
			q.subscribe(got().key, () => {})
			off()
			await pass(20_000)
			expect(reads()).toEqual([0, 5_000, 10_000, 20_000, 30_000])
		})

		it('is read at once by one who comes later than its interval', async () => {
			q.subscribe(got().key, () => {})
			await pass(60_000)
			every(5_000)
			await pass(0)
			expect(reads()).toEqual([0, 60_000])
		})

		it('counts from a read made for another reason', async () => {
			every(5_000)
			await pass(3_000)
			await q.call(RobotService.method.patch, { ref: { key: { case: 'id', value: id } }, alias: 'arm-01' })
			await pass(5_000)
			expect(reads()).toEqual([0, 3_000, 8_000])
		})

		it('keeps its answer beside a read that failed, and reads again', async () => {
			lists = ['ok', unavailable, 'ok']
			every(5_000)
			await pass(5_000)
			expect(got()).toMatchObject({ state: 'error', error: unavailable })
			expect(got().data).toMatchObject({ items: [{ alias: 'arm-01' }] })

			await pass(5_000)
			expect(got()).toMatchObject({ state: 'ok', error: undefined })
			expect(reads()).toEqual([0, 5_000, 10_000])
		})

		it('waits longer where it was told to', async () => {
			lists = [
				new ConnectError('too many', Code.ResourceExhausted, undefined, [
					{ desc: RetryInfoSchema, value: { retryDelay: { seconds: 30n, nanos: 0 } } },
				]),
				'ok',
			]
			every(5_000)
			await pass(36_000)
			expect(reads()).toEqual([0, 35_000])
		})

		it('is not read while the page is hidden, and once when it is shown', async () => {
			const page = Object.assign(new EventTarget(), { visibilityState: 'visible' })
			vi.stubGlobal('document', page)
			const turn = (to: string) => {
				page.visibilityState = to
				page.dispatchEvent(new Event('visibilitychange'))
			}

			every(5_000)
			await pass(1_000)
			turn('hidden')
			expect(vi.getTimerCount()).toBe(0)
			await pass(60_000)
			expect(reads()).toEqual([0])

			turn('visible')
			await pass(5_000)
			expect(reads()).toEqual([0, 61_000, 66_000])

			// Hidden while a read is on its way, it is the last until it is shown.
			slow = 1_000
			await pass(5_000)
			turn('hidden')
			await pass(60_000)
			expect(reads()).toEqual([0, 61_000, 66_000, 71_000])

			// And a page that has let go is not listening.
			q.close()
			turn('visible')
			await pass(60_000)
			expect(at.list).toHaveLength(4)
		})

		it('is not read for being shown again before the wait it was told of is over', async () => {
			const page = Object.assign(new EventTarget(), { visibilityState: 'visible' })
			vi.stubGlobal('document', page)
			const turn = (to: string) => {
				page.visibilityState = to
				page.dispatchEvent(new Event('visibilitychange'))
			}
			const later = new ConnectError('too many', Code.ResourceExhausted, undefined, [
				{ desc: RetryInfoSchema, value: { retryDelay: { seconds: 30n, nanos: 0 } } },
			])

			lists = [later, later, 'ok']
			every(5_000)
			await pass(1_000)
			turn('hidden')
			await pass(1_000)
			turn('visible')
			expect(vi.getTimerCount()).toBe(1)

			// Back and forth plans it anew each time, and it is still one read.
			turn('hidden')
			expect(vi.getTimerCount()).toBe(0)
			turn('visible')
			await pass(32_999)
			expect(reads()).toEqual([0])

			// Shown the moment the planned one is due, it is that one.
			vi.setSystemTime(Date.now() + 1)
			turn('hidden')
			turn('visible')
			await pass(1_000)
			expect(reads()).toEqual([0, 35_000])

			// Shown once the wait is over, though not yet the interval after it,
			// it is read at once, as with no wait at all.
			turn('hidden')
			await pass(30_000)
			turn('visible')
			await pass(0)
			expect(reads()).toEqual([0, 35_000, 66_000])
			await pass(4_999)
			expect(at.list).toHaveLength(3)
		})

		it('is not read once nobody draws it, or its caller has signed out', async () => {
			every(5_000)()
			await pass(60_000)
			expect(reads()).toEqual([0])
			expect(vi.getTimerCount()).toBe(0)

			const store = Store.open(entities, { name: 'live', identity: `t${n++}` })
			const mine = new Queries(store, scripted, entities)
			every(5_000, mine)
			await pass(0)
			await store.forget()
			await pass(60_000)
			expect(at.list).toHaveLength(2)
			mine.close()
		})

		it('is read beside its stream, which stays as it is', async () => {
			q.subscribe(now().key, () => {}, { every: 5_000 })
			await pass(10_000)
			expect(at.list).toHaveLength(3)
			expect(at.watch).toHaveLength(1)
			expect(now().live).toBe(true)
		})
	})
})
