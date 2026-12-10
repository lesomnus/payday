// `shared` against several "tabs" in one process.
//
// What a page has and Node has not -- an origin's Web Locks, a
// `BroadcastChannel` between tabs -- is faked here, and faked so that a tab
// can be killed the way a browser kills one: its locks let go, its channel
// silent, and no goodbye from anything in it. Everything on the far side of
// the relay is real: a grpc-dgram `Server` behind a `PortGateway`, reached over
// `MessageChannel` ports through `createDrpcTransport`, so a call here is a
// genuine round trip and a goodbye is the actual teardown, not an assertion
// about a byte.

import { create } from '@bufbuild/protobuf'
import { Code, createClient, type Transport } from '@connectrpc/connect'
import { Conn, Server, type ServerContext } from '@lesomnus/grpc-dgram'
import { createDrpcTransport } from '@lesomnus/grpc-dgram/transport/connect'
import { PortGateway, PortTransport } from '@lesomnus/grpc-dgram/transport/port'
import { fromService } from '@lesomnus/grpc-dgram/transport/protobuf-es'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ResourceService, SearchResponseSchema } from '../../gen/payday/resource_pb.js'
import { WatchEventSchema } from '../../gen/payday/watch_pb.js'
import type { Sandbox } from './index.js'
import { backoff, begin, channelName, leaderLock, tabLock, type Channel, type Deps, type Host, type Locks, type Message, type State, type Validator } from './shared.js'

declare function structuredClone<T>(v: T): T
declare function queueMicrotask(f: () => void): void
declare function setTimeout(f: () => void, ms: number): unknown
type Port = {
	postMessage(v: unknown): void
	onmessage: ((ev: { data: unknown }) => void) | null
	start(): void
	close(): void
}
declare const MessageChannel: { new (): { port1: Port; port2: Port } }
declare const Headers: { new (init?: Record<string, string>): Record<string, unknown> }

// ---------------------------------------------------------------------------
// the origin: a lock manager and a channel, both shared by every tab
// ---------------------------------------------------------------------------

interface Ask {
	owner: Owner
	f: () => Promise<void> | void
	resolve: (v: unknown) => void
	reject: (e: unknown) => void
}

class Owner {
	dead = false
}

// LockManager is Web Locks with exclusive mode only, granting in the order
// asked -- which is what the platform does -- and able to let go of everything
// one tab holds when that tab dies.
class LockManager {
	readonly held = new Map<string, Ask>()
	private readonly queues = new Map<string, Ask[]>()
	readonly asked: string[] = []

	for(owner: Owner): Locks {
		return {
			request: (name, opts, f) => new Promise((resolve, reject) => {
				if (owner.dead) return
				this.asked.push(name)
				const ask: Ask = { owner, f, resolve, reject }
				const signal = opts.signal as ({ aborted: boolean; addEventListener(t: string, f: () => void): void } | undefined)
				if (signal?.aborted) return reject(new Error('AbortError'))
				signal?.addEventListener('abort', () => {
					const q = this.queues.get(name) ?? []
					const i = q.indexOf(ask)
					if (i < 0) return
					q.splice(i, 1)
					reject(new Error('AbortError'))
				})
				const q = this.queues.get(name) ?? []
				this.queues.set(name, q)
				q.push(ask)
				this.next(name)
			}),
		}
	}

	private next(name: string): void {
		if (this.held.has(name)) return
		const q = this.queues.get(name) ?? []
		const ask = q.shift()
		if (ask === undefined) return
		this.held.set(name, ask)
		queueMicrotask(() => {
			let done: Promise<unknown>
			try {
				done = Promise.resolve(ask.f())
			} catch (e) {
				done = Promise.reject(e)
			}
			done.then(ask.resolve, ask.reject).finally(() => this.release(name, ask))
		})
	}

	private release(name: string, ask: Ask): void {
		if (this.held.get(name) !== ask) return
		this.held.delete(name)
		this.next(name)
	}

	// crash is the browser letting go of every lock a tab held, and of every
	// request it had queued, with nothing in the tab running to say so.
	crash(owner: Owner): void {
		owner.dead = true
		for (const [name, q] of this.queues) this.queues.set(name, q.filter((a) => a.owner !== owner))
		for (const [name, ask] of [...this.held]) if (ask.owner === owner) this.release(name, ask)
	}
}

// Hub is the origin's `BroadcastChannel`s: what one posts reaches every other
// one of the same name, cloned, in the order it was posted, and never the one
// that posted it.
class Hub {
	private readonly members = new Set<FakeChannel>()
	readonly opened: string[] = []
	readonly seen: Message[] = []

	channel(name: string, owner: Owner): FakeChannel {
		this.opened.push(name)
		const c = new FakeChannel(this, name, owner)
		this.members.add(c)
		return c
	}

	deliver(from: FakeChannel, v: unknown): void {
		this.seen.push(v as Message)
		for (const m of this.members) {
			if (m === from || m.name !== from.name) continue
			const copy = structuredClone(v)
			queueMicrotask(() => m.dispatch(copy))
		}
	}

	leave(c: FakeChannel): void {
		this.members.delete(c)
	}
}

class FakeChannel implements Channel {
	private readonly listeners = new Set<(ev: { data: unknown }) => void>()
	closed = false

	constructor(private readonly hub: Hub, readonly name: string, private readonly owner: Owner) {}

	postMessage(v: unknown): void {
		// A dead tab runs nothing, so nothing it would have posted arrives;
		// a channel closed by its own code throws, as a page's does.
		if (this.owner.dead) return
		if (this.closed) throw new Error('InvalidStateError')
		this.hub.deliver(this, v)
	}

	addEventListener(_: 'message', fn: (ev: { data: unknown }) => void): void {
		this.listeners.add(fn)
	}

	dispatch(data: unknown): void {
		if (this.closed || this.owner.dead) return
		for (const fn of [...this.listeners]) fn({ data })
	}

	close(): void {
		this.closed = true
		this.hub.leave(this)
	}
}

// ---------------------------------------------------------------------------
// the server: a real one, as many as get started
// ---------------------------------------------------------------------------

const methods = fromService(ResourceService)

// Live is one started server, and what can be asked of it afterwards.
interface Live {
	n: number
	host: Host
	// The signal of every Watch it is serving, to see one end.
	readonly watches: { caller: string; signal: { aborted: boolean } }[]
	closed: boolean
}

class Origin {
	readonly locks = new LockManager()
	readonly hub = new Hub()
	readonly servers: Live[] = []
	readonly ports: Port[] = []
	// What the next server says it runs, and whether a probe says it changed.
	build = 'v1'
	failing = false
	hanging = false
	boots = 0
	probes: Validator[] = []

	boot(): Promise<Host> {
		this.boots++
		if (this.failing) return Promise.reject(new Error('the module would not start'))
		if (this.hanging) return new Promise(() => {})

		const gw = new PortGateway()
		const server = new Server(gw)
		const live: Live = { n: this.servers.length + 1, host: undefined as never, watches: [], closed: false }
		const caller = (ctx: ServerContext) => ctx.metadata?.['authorization']?.[0] ?? 'nobody'

		// Search answers who called, in a field it has no other use for here;
		// "hang" is a call that never answers, to be in flight when the
		// leader goes.
		server.register(methods.search, async (req, ctx) => {
			if (req.query === 'hang') await new Promise(() => {})
			return create(SearchResponseSchema, { incomplete: [{ type: `${caller(ctx)}@${live.n}` }] })
		})
		// Watch sends one event saying who called and which server, then
		// stays open until it is ended.
		server.register(methods.watch, async (_req, stream, ctx) => {
			live.watches.push({ caller: caller(ctx), signal: ctx.signal })
			await stream.send(create(WatchEventSchema, { method: `${caller(ctx)}@${live.n}` }))
			await new Promise<void>((res) => {
				if (ctx.signal.aborted) return res()
				ctx.signal.addEventListener('abort', () => res(), { once: true })
			})
		})

		let exit!: (v: unknown) => void
		const exited = new Promise<unknown>((r) => { exit = r })
		const validator = { etag: this.build }
		live.host = {
			validator,
			exited,
			sock: undefined,
			dial: () => {
				const ch = new MessageChannel()
				this.ports.push(ch.port1, ch.port2)
				void gw.servePeer(server, ch.port2)
				return createDrpcTransport(new Conn(new PortTransport(ch.port1)))
			},
			serve: (port) => {
				this.ports.push(port as Port)
				void gw.servePeer(server, port)
			},
			close: () => {
				if (live.closed) return
				live.closed = true
				gw.close()
				exit('closed')
			},
		}
		this.servers.push(live)
		return Promise.resolve(live.host)
	}

	deps(warn: (m: string) => void = () => {}): Deps {
		return {
			boot: () => this.boot(),
			probe: async (v) => {
				this.probes.push(v)
				return v.etag !== this.build
			},
			sharing: () => undefined,
			warn,
		}
	}

	tab(name = 'payday'): Tab {
		const owner = new Owner()
		const channels: FakeChannel[] = []
		const deps: Deps = {
			...this.deps(),
			sharing: () => ({
				locks: this.locks.for(owner),
				channel: (n) => {
					const c = this.hub.channel(n, owner)
					channels.push(c)
					return c
				},
			}),
		}
		const box = begin('shared', name, deps)
		void box.catch(() => {})
		const states: State[] = []
		const t: Tab = {
			box,
			owner,
			states,
			ready: async () => {
				const b = await box
				b.watch((s) => states.push(s))
				return b
			},
			crash: () => {
				this.locks.crash(owner)
				for (const c of channels) c.close()
			},
		}
		return t
	}

	shutdown(): void {
		for (const s of this.servers) s.host.close()
		for (const p of this.ports.splice(0)) {
			try { p.close() } catch { /* closed */ }
		}
	}
}

interface Tab {
	box: Promise<Sandbox>
	owner: Owner
	states: State[]
	ready(): Promise<Sandbox>
	crash(): void
}

const origins: Origin[] = []
function origin(): Origin {
	const o = new Origin()
	origins.push(o)
	return o
}

afterEach(() => {
	vi.useRealTimers()
	for (const o of origins.splice(0)) o.shutdown()
})

async function until(what: string, f: () => boolean, ms = 3000): Promise<void> {
	const end = Date.now() + ms
	while (!f()) {
		if (Date.now() > end) throw new Error(`timed out waiting for ${what}`)
		await new Promise<void>((r) => { setTimeout(() => r(), 1) })
	}
}

// within fails a promise that has not settled in `ms`, which is what a test of
// "does not hang" has to be: without it a regression is a test that never
// ends rather than one that says what it was waiting for.
function within<T>(p: Promise<T>, what: string, ms = 2000): Promise<T> {
	return Promise.race([p, new Promise<never>((_, reject) => setTimeout(() => reject(new Error(`${what} did not settle in ${ms}ms`)), ms))])
}

function as(transport: Transport, who: string): Transport {
	const add = (h: unknown) => {
		const headers = new Headers(h as Record<string, string>) as unknown as { set(k: string, v: string): void }
		headers.set('authorization', who)
		return headers as never
	}
	return {
		unary: (m, s, t, h, i, c) => transport.unary(m, s, t, add(h), i, c),
		stream: (m, s, t, h, i, c) => transport.stream(m, s, t, add(h), i, c),
	}
}

const client = (b: Sandbox, who: string) => createClient(ResourceService, as(b.transport, who))
const whoAnswered = async (b: Sandbox, who: string) => (await client(b, who).search({ query: 'x' })).incomplete[0]?.type

describe('a sandbox shared by tabs', () => {
	it('is run by one tab, which alone loads the module', async () => {
		const o = origin()
		const [a, b, c] = [o.tab(), o.tab(), o.tab()]
		const boxes = await Promise.all([a.ready(), b.ready(), c.ready()])

		expect(o.boots).toBe(1)
		expect(boxes.map((v) => v.state.role).sort()).toEqual(['follower', 'follower', 'leader'])
		expect(new Set(boxes.map((v) => v.state.generation)).size).toBe(1)
		expect(boxes.every((v) => v.state.connected)).toBe(true)
		expect(o.locks.held.has(leaderLock('payday'))).toBe(true)
	})

	it('relays a unary call and a stream for each follower, as its own caller', async () => {
		const o = origin()
		const leader = await o.tab().ready()
		const [one, two] = await Promise.all([o.tab().ready(), o.tab().ready()])

		// Two followers at once, each as somebody else: the headers are each
		// call's own, so the server sees two callers.
		expect(await Promise.all([whoAnswered(one, 'Plain @acme/one'), whoAnswered(two, 'Plain @acme/two'), whoAnswered(leader, 'Plain @acme/lead')]))
			.toEqual(['Plain @acme/one@1', 'Plain @acme/two@1', 'Plain @acme/lead@1'])

		const stream = client(one, 'Plain @acme/one').watch({})[Symbol.asyncIterator]()
		expect((await stream.next()).value?.method).toBe('Plain @acme/one@1')
		await stream.return?.()
	})

	it('ends calls in flight when the leader goes, and the next tab takes over', async () => {
		const o = origin()
		const a = o.tab()
		const leader = await a.ready()
		const b = o.tab()
		const follower = await b.ready()
		const was = follower.state.generation

		const pending = client(follower, 'Plain @acme/b').search({ query: 'hang' })
		const stream = client(follower, 'Plain @acme/b').watch({})[Symbol.asyncIterator]()
		await stream.next()
		const next = stream.next()

		leader.close()

		await expect(within(pending, 'the unary call')).rejects.toMatchObject({ code: Code.Unavailable })
		await expect(within(next, 'the stream')).rejects.toMatchObject({ code: Code.Unavailable })

		await until('the follower to lead', () => follower.state.role === 'leader' && follower.state.connected)
		expect(o.boots).toBe(2)
		expect(follower.state.generation).not.toBe(was)
		expect(await whoAnswered(follower, 'Plain @acme/b')).toBe('Plain @acme/b@2')

		// And `watch` said both: gone, and back as leader of a new generation.
		expect(b.states.some((s) => !s.connected)).toBe(true)
		const last = b.states[b.states.length - 1]
		expect(last).toMatchObject({ role: 'leader', connected: true })
		expect(last?.generation).not.toBe(was)
	})

	it('ends calls in flight when the leader dies without a word', async () => {
		// No `going`: the tab is killed, its lock let go by the browser. What
		// ends the follower's calls is the next leader saying it holds the
		// lock -- before it has loaded anything.
		const o = origin()
		const a = o.tab()
		await a.ready()
		// `successor` asks for the lock before `b`, so it takes over
		// and `b` hears of it only on the channel.
		const successor = o.tab()
		const b = o.tab()
		const [, follower] = await Promise.all([successor.ready(), b.ready()])

		// The next leader's server never comes up and it keeps the lock, so
		// nothing but `starting` can end what is in flight.
		o.hanging = true
		const stream = client(follower, 'Plain @acme/b').watch({})[Symbol.asyncIterator]()
		await stream.next()
		const next = stream.next()

		a.crash()
		o.servers[0]?.host.close()

		await expect(within(next, 'the stream')).rejects.toMatchObject({ code: Code.Unavailable })
	})

	it('ends the streams of a follower that died, in the server', async () => {
		const o = origin()
		await o.tab().ready()
		const b = o.tab()
		const follower = await b.ready()

		const stream = client(follower, 'Plain @acme/b').watch({})[Symbol.asyncIterator]()
		await stream.next()
		const served = o.servers[0]?.watches.find((w) => w.caller === 'Plain @acme/b')
		expect(served?.signal.aborted).toBe(false)

		// Killed: no goodbye on the channel, only its lock let go.
		b.crash()

		await until('the server to end the dead tab\'s stream', () => served?.signal.aborted === true)
	})

	it('says goodbye to a frame for a connection it does not have', async () => {
		const o = origin()
		const leader = await o.tab().ready()
		expect(leader.state.role).toBe('leader')

		// A tab that is still talking to a leader that has since changed.
		const stranger = new Owner()
		const ch = o.hub.channel(channelName('payday'), stranger)
		const got: Message[] = []
		ch.addEventListener('message', (ev) => got.push(ev.data as Message))
		ch.postMessage({ pdsandbox: 'frame', to: 'leader', leader: 'gone', tab: 'lost', conn: 7, data: new Uint8Array([1, 2, 3]) } satisfies Message)

		await until('a goodbye', () => got.some((m) => m.pdsandbox === 'frame' && m.to === 'tab' && m.tab === 'lost' && m.conn === 7))
		const bye = got.find((m) => m.pdsandbox === 'frame' && m.tab === 'lost')
		expect(bye).toMatchObject({ leader: 'gone', data: new Uint8Array(0) })
	})

	it('hands over when a tab finds the module was rebuilt', async () => {
		const o = origin()
		const a = o.tab()
		const old = await a.ready()
		expect(old.state.role).toBe('leader')

		o.build = 'v2'
		const b = o.tab()
		await b.ready()

		// The leader agreed, stepped down and asked again; whoever holds the
		// lock now started the build the origin serves.
		await until('a server of the new build', () => o.boots === 2 && o.servers[1]?.closed === false)
		await until('both connected again', () => old.state.connected && b.states.at(-1)?.connected === true)
		expect(old.state.role).toBe('follower')
		expect(o.servers[0]?.closed).toBe(true)
		expect(o.servers[1]?.host.validator).toEqual({ etag: 'v2' })

		// And it stays put: the new build is current, so nothing steps down
		// again.
		o.tab()
		await new Promise<void>((r) => { setTimeout(() => r(), 50) })
		expect(o.boots).toBe(2)
	})

	it('does not step down on a tab that is wrong about the module', async () => {
		const o = origin()
		const a = await o.tab().ready()
		// A tab that says "stale" when the leader's own probe says not.
		const ch = o.hub.channel(channelName('payday'), new Owner())
		const up = o.hub.seen.find((m) => m.pdsandbox === 'up')
		ch.postMessage({ pdsandbox: 'stale', leader: up?.pdsandbox === 'up' ? up.leader : '' } satisfies Message)
		await until('the leader to check', () => o.probes.length > 0)
		await new Promise<void>((r) => { setTimeout(() => r(), 20) })
		expect(o.boots).toBe(1)
		expect(a.state).toMatchObject({ role: 'leader', connected: true })
	})

	it('does not follow a leader older than the last to take the lock', async () => {
		// A channel orders each sender's messages and nothing more, so the
		// `up` of a leader that is gone can arrive after its successor said it
		// took over. Followed, it is a connection nobody will ever answer.
		const o = origin()
		await o.tab().ready()
		const follower = await o.tab().ready()

		const ch = o.hub.channel(channelName('payday'), new Owner())
		ch.postMessage({ pdsandbox: 'starting', leader: 'next' } satisfies Message)
		ch.postMessage({ pdsandbox: 'up', leader: 'gone', generation: 'old' } satisfies Message)
		await until('the follower to hear it', () => !follower.state.connected)
		await new Promise<void>((r) => { setTimeout(() => r(), 20) })
		expect(follower.state.generation).not.toBe('old')
		expect(follower.state.connected).toBe(false)

		ch.postMessage({ pdsandbox: 'up', leader: 'next', generation: 'new' } satisfies Message)
		await until('the follower to follow the latest', () => follower.state.generation === 'new')
	})

	it('waits longer each time a server will not start, rather than spin', async () => {
		const o = origin()
		const a = o.tab()
		const leader = await a.ready()
		const b = o.tab()
		const follower = await b.ready()

		vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
		o.failing = true
		leader.close()

		const settle = async () => { for (let i = 0; i < 50; i++) await Promise.resolve() }
		await settle()
		expect(o.boots).toBe(2)
		expect(follower.state.connected).toBe(false)
		expect(follower.state.error?.message).toBe('the module would not start')

		// Nothing more until the wait is over, however many turns go by.
		await settle()
		expect(o.boots).toBe(2)

		await vi.advanceTimersByTimeAsync(backoff(1) - 1)
		expect(o.boots).toBe(2)
		await vi.advanceTimersByTimeAsync(1)
		await settle()
		expect(o.boots).toBe(3)

		// Twice as long the second time.
		await vi.advanceTimersByTimeAsync(backoff(2) - 1)
		expect(o.boots).toBe(3)
		await vi.advanceTimersByTimeAsync(1)
		await settle()
		expect(o.boots).toBe(4)

		// And up, once it starts.
		o.failing = false
		await vi.advanceTimersByTimeAsync(backoff(3))
		vi.useRealTimers()
		await until('a server', () => follower.state.connected)
		expect(follower.state).toMatchObject({ role: 'leader', error: undefined })
	})

	it('rejects a start whose own server did not come up, and leaves nothing held', async () => {
		const o = origin()
		o.failing = true
		await expect(o.tab().box).rejects.toThrow('the module would not start')
		await until('every lock let go', () => o.locks.held.size === 0)

		o.failing = false
		const next = await o.tab().ready()
		expect(next.state).toMatchObject({ role: 'leader', connected: true })
	})

	it('shares only with tabs of the same name', async () => {
		const o = origin()
		const [a, b] = await Promise.all([o.tab('one').ready(), o.tab('two').ready()])
		expect([a.state.role, b.state.role]).toEqual(['leader', 'leader'])
		expect(o.boots).toBe(2)
		expect(o.locks.asked).toContain(leaderLock('one'))
		expect(o.locks.asked).toContain(leaderLock('two'))
		expect(o.locks.asked.some((n) => n.startsWith(tabLock('one', '')))).toBe(true)
	})
})

describe('a sandbox of its own', () => {
	it('takes no lock and opens no channel in tab mode', async () => {
		const o = origin()
		const sharing = vi.fn(() => ({ locks: o.locks.for(new Owner()), channel: (n: string) => o.hub.channel(n, new Owner()) }))
		const box = await begin('tab', 'payday', { ...o.deps(), sharing })

		expect(sharing).not.toHaveBeenCalled()
		expect(o.locks.asked).toEqual([])
		expect(o.hub.opened).toEqual([])
		expect(box.state).toMatchObject({ role: 'solo', connected: true })
		expect(await whoAnswered(box, 'Plain @acme/me')).toBe('Plain @acme/me@1')

		const seen: State[] = []
		box.watch((s) => seen.push(s))
		box.close()
		expect(seen).toEqual([expect.objectContaining({ connected: false })])
	})

	it('runs one of its own where sharing cannot be had, and says so once', async () => {
		const o = origin()
		const warn = vi.fn()
		const deps = { ...o.deps(warn), sharing: () => undefined }

		const box = await begin('shared', 'payday', deps)
		expect(box.state.role).toBe('solo')
		expect(await whoAnswered(box, 'Plain @acme/me')).toBe('Plain @acme/me@1')
		await begin('shared', 'payday', deps)

		expect(warn).toHaveBeenCalledTimes(1)
		expect(warn.mock.calls[0]?.[0]).toContain('shared')
	})
})
