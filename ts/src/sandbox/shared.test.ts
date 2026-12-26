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
//
// What a shared sandbox keeps is faked as the origin's: one record per name,
// as `localStorage` holds it, and a directory per generation, as the origin's
// private file system does -- each a "database" of the rows written to the
// servers that were handed it.

import { create } from '@bufbuild/protobuf'
import { BytesValueSchema, type BytesValue } from '@bufbuild/protobuf/wkt'
import { Code, createClient, type Transport } from '@connectrpc/connect'
import { Conn, Server, type ServerContext, type ServerReader, type ServerWriter } from '@lesomnus/grpc-dgram'
import { createDrpcTransport } from '@lesomnus/grpc-dgram/transport/connect'
import { PortGateway, PortTransport } from '@lesomnus/grpc-dgram/transport/port'
import { fromMethod, fromService } from '@lesomnus/grpc-dgram/transport/protobuf-es'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ResourceService, SearchResponseSchema, type SearchRequest } from '../../gen/payday/resource_pb.js'
import { WatchEventSchema } from '../../gen/payday/watch_pb.js'
import { CHUNK, METHOD } from './assets.js'
import type { Sandbox } from './index.js'
import { backoff, begin, channelName, differs, dirName, dirOf, envOf, leaderLock, SANDBOX_DIR, tabLock, type AbortSignal, type Boot, type Channel, type Deps, type Host, type How, type Keep, type Kept, type Locks, type Message, type State, type Validator } from './shared.js'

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
declare const TextEncoder: { new (): { encode(v: string): Uint8Array } }
declare const TextDecoder: { new (): { decode(v: Uint8Array): string } }
declare const AbortController: { new (): { readonly signal: AbortSignal; abort(reason?: unknown): void } }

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
	// What it was started with: nothing in `tab` mode unless the page said.
	env: Record<string, string> | undefined
	// The signal of every Watch it is serving, to see one end.
	readonly watches: { caller: string; signal: { aborted: boolean } }[]
	closed: boolean
	// die is the program ending on its own, as a panic or a `log.Fatal` does:
	// nothing in the tab asked for it.
	die(cause: unknown): void
}

// Store is the origin's `localStorage` and private file system, as far as a
// shared sandbox uses them: the record each leader reads and writes, and the
// directories its servers keep their rows in.
class Store implements Keep {
	readonly kept = new Map<string, Kept>()
	readonly dirs = new Map<string, string[]>()
	// Directories a worker still holds, which refuse to be removed.
	readonly held = new Set<string>()
	readonly swept: { name: string; keep: string }[] = []

	read(name: string): Kept | undefined {
		const v = this.kept.get(name)
		return v === undefined ? undefined : structuredClone(v)
	}

	write(name: string, v: Kept): void {
		this.kept.set(name, structuredClone(v))
	}

	async sweep(name: string, keep: string): Promise<void> {
		this.swept.push({ name, keep })
		const under = `/payday-sandbox/${dirName(name)}/`
		for (const dir of [...this.dirs.keys()]) {
			if (!dir.startsWith(under) || dir === dirOf(name, keep) || this.held.has(dir)) continue
			this.dirs.delete(dir)
		}
	}

	// rows is the database in `dir`: made empty on first use, as a server
	// handed a new directory makes it, and seeded as an empty one is.
	rows(dir: string): string[] {
		let v = this.dirs.get(dir)
		if (v === undefined) {
			v = ['seed']
			this.dirs.set(dir, v)
		}
		return v
	}
}

class Origin {
	readonly locks = new LockManager()
	readonly hub = new Hub()
	readonly servers: Live[] = []
	readonly ports: Port[] = []
	// What the next server says it runs, and whether a probe says it changed.
	build = 'v1'
	failing = false
	// How many of the next servers fail to start, as `failing` does for all.
	failNext = 0
	hanging = false
	// A server with no `dev` door, as one built before there were doors.
	doorless = false
	// A load that never answers until it is abandoned.
	stalling = false
	boots = 0
	loads = 0
	// The signal every load and every start was handed, in order.
	readonly loadSignals: (AbortSignal | undefined)[] = []
	readonly bootSignals: (AbortSignal | undefined)[] = []
	probes: Validator[] = []
	readonly store = new Store()
	// Settled once a server is holding a file's request half way, to be in
	// flight when the leader goes.
	held!: () => void
	readonly holding = new Promise<void>((r) => { this.held = r })

	load(how?: { compiling?: () => void; signal?: AbortSignal }) {
		this.loads++
		this.loadSignals.push(how?.signal)
		const validator = { etag: this.build }
		const mod = { validator, start: (env?: Record<string, string>, signal?: AbortSignal) => this.boot(validator, env, signal) }
		if (this.stalling) {
			// As a fetch handed the signal does: nothing until it is aborted,
			// and then the reason.
			return new Promise<typeof mod>((_, reject) => how?.signal?.addEventListener('abort', () => reject(how.signal!.reason), { once: true }))
		}
		how?.compiling?.()
		return Promise.resolve(mod)
	}

	boot(validator: Validator, env: Record<string, string> | undefined, signal?: AbortSignal): Promise<Host> {
		this.boots++
		this.bootSignals.push(signal)
		if (this.failing) return Promise.reject(new Error('the module would not start'))
		if (this.failNext > 0) {
			this.failNext--
			return Promise.reject(new Error('the module would not start'))
		}
		if (this.hanging) return new Promise(() => {})

		const gw = new PortGateway()
		const server = new Server(gw)
		const live: Live = { n: this.servers.length + 1, host: undefined as never, env, watches: [], closed: false, die: () => {} }
		// Its `dev` door is another server on the same rows, which says of
		// itself that it is one. A door it does not have gets the goodbye.
		const dev = new Server(gw)
		const serve = (port: Port, door?: string) => {
			this.ports.push(port)
			if (door === undefined) void gw.servePeer(server, port)
			else if (door === 'dev' && !this.doorless) void gw.servePeer(dev, port)
			else port.postMessage(new Uint8Array(0))
		}
		const caller = (ctx: ServerContext) => ctx.metadata?.['authorization']?.[0] ?? 'nobody'

		// The server's database: in the directory it was handed, which
		// outlives it, or in its memory.
		const dir = env?.[SANDBOX_DIR]
		const memory = ['seed']
		const rows = () => (dir === undefined ? memory : this.store.rows(dir))
		rows()

		// Search answers who called, in a field it has no other use for here;
		// "hang" is a call that never answers, to be in flight when the
		// leader goes. `write:x` puts a row in the database and `read`
		// answers them, in the same field.
		const search = (at: string) => async (req: SearchRequest, ctx: ServerContext) => {
			if (req.query === 'hang') await new Promise(() => {})
			if (req.query.startsWith('write:')) rows().push(req.query.slice('write:'.length))
			if (req.query === 'read') return create(SearchResponseSchema, { incomplete: rows().map((type) => ({ type })) })
			return create(SearchResponseSchema, { incomplete: [{ type: `${caller(ctx)}@${live.n}${at}` }] })
		}
		server.register(methods.search, search(''))
		dev.register(methods.search, search('/dev'))
		// The files' bridge answers what it was sent and which server read
		// it: the method, the path, the caller the request's own headers
		// say, and how many bytes of body. `/hang` holds a request after its
		// first chunk.
		server.register(fromMethod(METHOD), async (s: ServerReader<BytesValue> & ServerWriter<BytesValue>) => {
			const head = JSON.parse(new TextDecoder().decode((await s.recv())!.value)) as { method: string; path: string; headers: Record<string, string[]> }
			let n = 0
			for (;;) {
				const m = await s.recv()
				if (m === undefined) break
				n += m.value.length
				if (head.path === '/hang') {
					this.held()
					await new Promise(() => {})
				}
			}
			await s.send(create(BytesValueSchema, { value: new TextEncoder().encode(JSON.stringify({ status: 200, headers: {} })) }))
			await s.send(create(BytesValueSchema, { value: new TextEncoder().encode(`${head.method} ${head.path} ${head.headers['authorization']?.[0]} ${n}@${live.n}`) }))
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
			serve: (port, door) => serve(port as Port, door),
			close: () => {
				if (live.closed) return
				live.closed = true
				gw.close()
				exit('closed')
			},
		}
		live.die = (cause) => {
			if (live.closed) return
			live.closed = true
			gw.close()
			exit(cause)
		}
		this.servers.push(live)
		return Promise.resolve(live.host)
	}

	deps(warn: (m: string) => void = () => {}): Deps {
		return {
			load: (how) => this.load(how),
			probe: async (v) => {
				this.probes.push(v)
				return v.etag !== this.build
			},
			sharing: () => undefined,
			warn,
		}
	}

	// tab is a page of the origin starting a sandbox. Given `owner`, it is
	// another start in a page that already made one.
	tab(name = 'payday', env?: Record<string, string>, how: How = {}, owner = new Owner()): Tab {
		const channels: FakeChannel[] = []
		const steps: Boot[] = []
		const deps: Deps = {
			...this.deps(),
			sharing: () => ({
				locks: this.locks.for(owner),
				channel: (n) => {
					const c = this.hub.channel(n, owner)
					channels.push(c)
					return c
				},
				keep: this.store,
			}),
		}
		const box = begin('shared', name, deps, env, { ...how, onBoot: (v) => { steps.push(v); how.onBoot?.(v) } })
		void box.catch(() => {})
		const states: State[] = []
		const t: Tab = {
			box,
			owner,
			states,
			steps,
			channels,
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
	// Every step [Opts.onBoot] was told, in order.
	steps: Boot[]
	channels: FakeChannel[]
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
const write = async (b: Sandbox, row: string) => { await client(b, 'Plain @acme/me').search({ query: `write:${row}` }) }
const read = async (b: Sandbox) => (await client(b, 'Plain @acme/me').search({ query: 'read' })).incomplete.map((v) => v.type)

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

	it('carries a follower\'s files to the server the leader runs, and ends one in flight when it goes', async () => {
		const o = origin()
		const leader = await o.tab().ready()
		const follower = await o.tab().ready()
		expect(follower.state.role).toBe('follower')

		// Through the relay, a chunk a frame, to the one server, as the
		// request's own caller and not the leader's.
		const send = (path: string, body: Uint8Array) =>
			follower.assets.fetch(`${follower.assets.baseUrl}${path}`, { method: 'POST', headers: { authorization: 'Plain @acme/f' }, body })
		const res = await send('/files/', new Uint8Array(3 * CHUNK + 1))
		expect(res.status).toBe(200)
		expect(await res.text()).toBe(`POST /files/ Plain @acme/f ${3 * CHUNK + 1}@1`)

		// And a transfer in flight when the leader goes ends unavailable, as
		// a call does, and is not sent again to the next one.
		const pending = send('/hang', new Uint8Array(2 * CHUNK))
		await within(o.holding, 'the server to hold the request')
		leader.close()
		await expect(within(pending, 'the transfer')).rejects.toMatchObject({ code: Code.Unavailable })
		await until('the follower to lead', () => follower.state.role === 'leader' && follower.state.connected)
		expect(o.boots).toBe(2)
	})

	it('ends calls in flight when the leader goes, and the next tab takes over on the same data', async () => {
		const o = origin()
		const a = o.tab()
		const leader = await a.ready()
		const b = o.tab()
		const follower = await b.ready()
		const was = follower.state.generation
		await write(follower, 'kept')

		const pending = client(follower, 'Plain @acme/b').search({ query: 'hang' })
		const stream = client(follower, 'Plain @acme/b').watch({})[Symbol.asyncIterator]()
		await stream.next()
		const next = stream.next()

		leader.close()

		await expect(within(pending, 'the unary call')).rejects.toMatchObject({ code: Code.Unavailable })
		await expect(within(next, 'the stream')).rejects.toMatchObject({ code: Code.Unavailable })

		await until('the follower to lead', () => follower.state.role === 'leader' && follower.state.connected)
		expect(o.boots).toBe(2)
		expect(await whoAnswered(follower, 'Plain @acme/b')).toBe('Plain @acme/b@2')

		// A new server, on the directory the last one had: the row is there
		// and it is the same generation -- a disconnection, and nothing lost.
		expect(o.servers.map((v) => v.env)).toEqual([{ [SANDBOX_DIR]: dirOf('payday', was!) }, { [SANDBOX_DIR]: dirOf('payday', was!) }])
		expect(await read(follower)).toEqual(['seed', 'kept'])
		expect(follower.state.generation).toBe(was)

		// And `watch` said both: gone, and back as leader of the same one.
		expect(b.states.some((s) => !s.connected)).toBe(true)
		const last = b.states[b.states.length - 1]
		expect(last).toMatchObject({ role: 'leader', connected: true, generation: was })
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

		// On data of its own: the old build's is of a schema the new one may
		// not have, and there is no migration in a page.
		expect(o.servers[1]?.env).not.toEqual(o.servers[0]?.env)
		expect(old.state.generation).toBe(o.store.kept.get('payday')?.generation)
		expect(o.store.kept.get('payday')).toMatchObject({ validator: { etag: 'v2' }, up: true })
		expect(await read(old)).toEqual(['seed'])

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

describe('the dev door', () => {
	const at = async (t: Transport) => (await createClient(ResourceService, as(t, 'Plain @acme/me')).search({ query: 'x' })).incomplete[0]?.type

	it('is the same server by another door, from every tab, and dialled only when used', async () => {
		const o = origin()
		const leader = await o.tab().ready()
		const follower = await o.tab().ready()
		const solo = await begin('tab', 'alone', o.deps())

		const doors = () => o.hub.seen.filter((m) => m.pdsandbox === 'door').length
		await whoAnswered(follower, 'Plain @acme/me')
		expect(doors()).toBe(0)

		expect(await at(leader.dev)).toBe('Plain @acme/me@1/dev')
		expect(await at(follower.dev)).toBe('Plain @acme/me@1/dev')
		expect(await at(solo.dev)).toBe('Plain @acme/me@2/dev')
		expect(await at(follower.transport)).toBe('Plain @acme/me@1')

		// The same rows, and one connection however many calls.
		await createClient(ResourceService, follower.dev).search({ query: 'write:by-dev' })
		expect(await read(leader)).toEqual(['seed', 'by-dev'])
		expect(doors()).toBe(1)
	})

	it('is refused by a server that has none, and says so, and the app door is as it was', async () => {
		const o = origin()
		o.doorless = true
		const leader = await o.tab().ready()
		const follower = await o.tab().ready()

		for (const b of [leader, follower]) {
			for (let i = 0; i < 2; i++) {
				await expect(within(at(b.dev), 'the call')).rejects.toMatchObject({ code: Code.Unavailable, rawMessage: 'the sandbox server has no `dev` door' })
			}
			expect(b.state.connected).toBe(true)
			expect(await at(b.transport)).toBe('Plain @acme/me@1')
		}
	})

	it('is refused by a leader of a build that knows no doors, and never served as `app`', async () => {
		// A tab opened before a deploy: it drops a kind it does not know, and
		// says goodbye to a frame of a connection it does not have.
		const o = origin()
		const old = o.hub.channel(channelName('payday'), new Owner())
		const conns = new Set<number>()
		old.addEventListener('message', (ev) => {
			const m = ev.data as Message
			if (m.pdsandbox === 'who') old.postMessage({ pdsandbox: 'up', leader: 'old', generation: 'g1' } satisfies Message)
			if (m.pdsandbox === 'open') conns.add(m.conn)
			if (m.pdsandbox === 'frame' && !conns.has(m.conn) && m.data.byteLength !== 0) old.postMessage({ ...m, to: 'tab', data: new Uint8Array(0) } satisfies Message)
		})
		void o.locks.for(new Owner()).request(leaderLock('payday'), {}, () => new Promise(() => {}))

		const follower = await o.tab().ready()
		await expect(within(at(follower.dev), 'the call')).rejects.toMatchObject({ code: Code.Unavailable, rawMessage: 'the sandbox server has no `dev` door' })
		expect(follower.state).toMatchObject({ role: 'follower', connected: true })
		follower.close()
	})

	it('is cut and brought back with the app door', async () => {
		const o = origin()
		const leader = await o.tab().ready()
		const follower = await o.tab().ready()
		const hang = (b: Sandbox) => within(createClient(ResourceService, b.dev).search({ query: 'hang' }), 'the call')

		const cut = hang(follower)
		follower.reachable = false
		await expect(cut).rejects.toMatchObject({ code: Code.Unavailable })
		await expect(at(follower.dev)).rejects.toMatchObject({ code: Code.Unavailable })
		follower.reachable = true
		expect(await at(follower.dev)).toBe('Plain @acme/me@1/dev')

		// A reset, and then the leader gone: each is another server's door.
		const reset = hang(follower)
		void reset.catch(() => {})
		await follower.reset()
		await expect(reset).rejects.toMatchObject({ code: Code.Unavailable })
		expect(await at(follower.dev)).toBe('Plain @acme/me@2/dev')

		leader.close()
		await until('the follower to lead', () => follower.state.role === 'leader' && follower.state.connected)
		expect(await at(follower.dev)).toBe('Plain @acme/me@3/dev')
	})
})

describe('what a shared sandbox keeps', () => {
	// kept is data a server came up on before, as an earlier visit leaves it.
	const kept = (o: Origin, generation: string, rows: string[], v: Partial<Kept> = {}) => {
		o.store.kept.set('payday', { generation, validator: { etag: o.build }, up: true, ...v })
		o.store.dirs.set(dirOf('payday', generation), rows)
	}

	it('starts on the data kept for the same module, and removes every other generation', async () => {
		const o = origin()
		kept(o, 'g1', ['seed', 'mine'])
		o.store.dirs.set(dirOf('payday', 'g0'), ['seed'])
		o.store.dirs.set(dirOf('payday', 'g2'), ['seed'])
		// Another name's are not this one's to remove.
		o.store.dirs.set(dirOf('other', 'g9'), ['seed'])

		const box = await o.tab().ready()
		expect(box.state.generation).toBe('g1')
		expect(o.servers[0]?.env).toEqual({ [SANDBOX_DIR]: '/payday-sandbox/payday/g1' })
		expect(await read(box)).toEqual(['seed', 'mine'])
		expect([...o.store.dirs.keys()].sort()).toEqual([dirOf('other', 'g9'), dirOf('payday', 'g1')])
	})

	it('removes what it could not, the next time', async () => {
		const o = origin()
		kept(o, 'g1', ['seed'])
		o.store.dirs.set(dirOf('payday', 'g0'), ['seed'])
		o.store.held.add(dirOf('payday', 'g0'))

		const a = await o.tab().ready()
		expect(o.store.dirs.has(dirOf('payday', 'g0'))).toBe(true)

		o.store.held.clear()
		const b = o.tab()
		a.close()
		await b.ready()
		await until('the next leader up', () => o.boots === 2 && o.store.swept.length === 2)
		expect(o.store.dirs.has(dirOf('payday', 'g0'))).toBe(false)
	})

	it('starts a new generation for a module of another build', async () => {
		const o = origin()
		kept(o, 'g1', ['seed', 'theirs'], { validator: { etag: 'v0' } })

		const box = await o.tab().ready()
		expect(box.state.generation).not.toBe('g1')
		expect(await read(box)).toEqual(['seed'])
		expect(o.store.dirs.has(dirOf('payday', 'g1'))).toBe(false)
		expect(o.store.kept.get('payday')).toEqual({ generation: box.state.generation, validator: { etag: 'v1' }, up: true })
	})

	it('starts a new generation over data no server came up on', async () => {
		// A tab closed while its server was making the schema and the first
		// rows: the directory has some of them, and nothing says which.
		const o = origin()
		kept(o, 'g1', ['se'], { up: false })

		const box = await o.tab().ready()
		expect(box.state.generation).not.toBe('g1')
		expect(await read(box)).toEqual(['seed'])
		expect(o.store.dirs.has(dirOf('payday', 'g1'))).toBe(false)
	})

	it('keeps a generation only once a server came up on it', async () => {
		const o = origin()
		o.hanging = true
		void o.tab().box
		await until('a start', () => o.boots === 1)

		// Kept before the server is started, so that a tab closed now leaves
		// a record saying so -- and not yet up.
		const g = o.store.kept.get('payday')
		expect(g).toMatchObject({ validator: { etag: 'v1' }, up: false })
		expect(o.servers).toEqual([])
	})

	it('keeps the data where a module has no validator, until it is reset', async () => {
		expect(differs({ etag: 'v1' }, undefined)).toBe(false)
		expect(differs(undefined, { etag: 'v1' })).toBe(false)
		expect(differs({ etag: 'v1' }, { etag: 'v2' })).toBe(true)
		expect(differs({ lastModified: 'Mon' }, { lastModified: 'Tue' })).toBe(true)
		expect(differs({ etag: 'v1', lastModified: 'Mon' }, { etag: 'v1', lastModified: 'Tue' })).toBe(false)
	})

	it('is reset from a follower, in every tab', async () => {
		const o = origin()
		const a = o.tab()
		const leader = await a.ready()
		const b = o.tab()
		const follower = await b.ready()
		const was = leader.state.generation
		await write(follower, 'gone')

		await within(follower.reset(), 'the reset')

		// The follower resolves connected to the new generation; the leader
		// is on it too, and both read the first rows and nothing else.
		const now = follower.state.generation
		expect(now).not.toBe(was)
		expect(follower.state).toMatchObject({ role: 'follower', connected: true })
		expect(leader.state).toMatchObject({ role: 'leader', connected: true, generation: now })
		expect(await read(follower)).toEqual(['seed'])
		expect(await read(leader)).toEqual(['seed'])

		// One server stopped and one started, by the tab that holds the lock;
		// the old data is gone and the new is kept as up.
		expect(o.loads).toBe(1)
		expect(o.boots).toBe(2)
		expect(o.servers[0]?.closed).toBe(true)
		expect(o.store.dirs.has(dirOf('payday', was!))).toBe(false)
		expect(o.store.kept.get('payday')).toMatchObject({ generation: now, up: true })

		// Each tab's `watch` saw it go and come back as the new one.
		for (const t of [a, b]) {
			expect(t.states.some((s) => !s.connected)).toBe(true)
			expect(t.states.at(-1)).toMatchObject({ connected: true, generation: now })
		}
	})

	it('is reset from the leader', async () => {
		const o = origin()
		const leader = await o.tab().ready()
		const follower = await o.tab().ready()
		const was = leader.state.generation
		await write(leader, 'gone')

		await within(leader.reset(), 'the reset')

		expect(leader.state).toMatchObject({ role: 'leader', connected: true })
		expect(leader.state.generation).not.toBe(was)
		await until('the follower on the new generation', () => follower.state.connected && follower.state.generation === leader.state.generation)
		expect(await read(follower)).toEqual(['seed'])
	})

	it('asks the next leader for a reset the last one went before doing', async () => {
		const o = origin()
		const a = o.tab()
		await a.ready()
		// `successor` asks for the lock before `b`, so it takes over.
		const successor = o.tab()
		const b = o.tab()
		const [next, follower] = await Promise.all([successor.ready(), b.ready()])
		const was = follower.state.generation

		// Asked, and the leader killed before the message reaches it.
		const reset = follower.reset()
		a.crash()
		o.servers[0]?.host.close()

		// The successor starts on the data kept, which is the generation the
		// reset was asked of -- so the follower asks it.
		await within(reset, 'the reset')
		expect(next.state.role).toBe('leader')
		expect(follower.state.generation).not.toBe(was)
		expect(next.state.generation).toBe(follower.state.generation)
		expect(await read(follower)).toEqual(['seed'])
	})

	it('does a reset itself when it takes over before the leader did it', async () => {
		const o = origin()
		const a = o.tab()
		await a.ready()
		const b = o.tab()
		const follower = await b.ready()
		const was = follower.state.generation
		await write(follower, 'gone')

		const reset = follower.reset()
		a.crash()
		o.servers[0]?.host.close()

		await within(reset, 'the reset')
		expect(follower.state).toMatchObject({ role: 'leader', connected: true })
		expect(follower.state.generation).not.toBe(was)
		expect(await read(follower)).toEqual(['seed'])
	})

	it('rejects a reset when the tab is closed first', async () => {
		const o = origin()
		await o.tab().ready()
		const follower = await o.tab().ready()
		o.hanging = true
		const reset = follower.reset()
		follower.close()
		await expect(within(reset, 'the reset')).rejects.toThrow('closed')
	})

	it('does not reset data it was not asked about', async () => {
		const o = origin()
		const box = await o.tab().ready()
		const up = o.hub.seen.find((m) => m.pdsandbox === 'up')
		const ch = o.hub.channel(channelName('payday'), new Owner())
		ch.postMessage({ pdsandbox: 'reset', leader: up?.pdsandbox === 'up' ? up.leader : '', generation: 'another' } satisfies Message)
		ch.postMessage({ pdsandbox: 'reset', leader: 'gone', generation: box.state.generation! } satisfies Message)
		await new Promise<void>((r) => { setTimeout(() => r(), 30) })
		expect(o.boots).toBe(1)
		expect(box.state.connected).toBe(true)
	})

	it('names a directory for any name, and a path for none', () => {
		expect(dirName('payday')).toBe('payday')
		expect(dirName('my-app.v2')).toBe('my-app.v2')
		expect(dirName('a/b')).toBe('a_2f_b')
		expect(dirName('a?b#c')).toBe('a_3f_b_23_c')
		expect(dirName('a_2f_b')).not.toBe(dirName('a/b'))
	})
})

describe('a sandbox of its own', () => {
	it('takes no lock and opens no channel in tab mode', async () => {
		const o = origin()
		const sharing = vi.fn(() => ({ locks: o.locks.for(new Owner()), channel: (n: string) => o.hub.channel(n, new Owner()), keep: o.store }))
		const box = await begin('tab', 'payday', { ...o.deps(), sharing })

		expect(sharing).not.toHaveBeenCalled()
		expect(o.locks.asked).toEqual([])
		expect(o.hub.opened).toEqual([])
		expect(box.state).toMatchObject({ role: 'solo', connected: true })
		expect(await whoAnswered(box, 'Plain @acme/me')).toBe('Plain @acme/me@1')

		// Nothing handed to the server, and nothing kept: its database is its
		// memory.
		expect(o.servers[0]?.env).toBeUndefined()
		expect(o.store.kept.size).toBe(0)
		expect(o.store.dirs.size).toBe(0)

		const seen: State[] = []
		box.watch((s) => seen.push(s))
		box.close()
		expect(seen).toEqual([expect.objectContaining({ connected: false })])
	})

	it('is reset by starting its own server again', async () => {
		const o = origin()
		const box = await begin('tab', 'payday', o.deps())
		const was = box.state.generation
		await write(box, 'gone')

		await box.reset()

		expect(box.state).toMatchObject({ role: 'solo', connected: true })
		expect(box.state.generation).not.toBe(was)
		expect(o.loads).toBe(1)
		expect(o.servers.map((v) => v.closed)).toEqual([true, false])
		expect(o.servers[1]?.env).toBeUndefined()
		expect(await read(box)).toEqual(['seed'])
		expect(await whoAnswered(box, 'Plain @acme/me')).toBe('Plain @acme/me@2')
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

		// Once each: another sandbox of the page is told of its own.
		await begin('shared', 'another', deps)
		expect(warn).toHaveBeenCalledTimes(2)
		expect(o.servers[0]?.env).toBeUndefined()
	})
})

describe('what the page hands the server', () => {
	it('hands it to a server of its own, and again on a reset', async () => {
		const o = origin()
		const env = { PDTEST_SANDBOX_ENV: 'x' }
		const box = await begin('tab', 'payday', o.deps(), env)
		expect(o.servers[0]?.env).toEqual({ PDTEST_SANDBOX_ENV: 'x' })

		// What it was given, and not what the page's object says now.
		env.PDTEST_SANDBOX_ENV = 'changed'
		await box.reset()
		expect(o.servers[1]?.env).toEqual({ PDTEST_SANDBOX_ENV: 'x' })
	})

	it('hands it over where sharing cannot be had', async () => {
		const o = origin()
		const box = await begin('shared', 'payday', { ...o.deps(), sharing: () => undefined }, { PDTEST_SANDBOX_ENV: 'x' })
		expect(box.state.role).toBe('solo')
		expect(o.servers[0]?.env).toEqual({ PDTEST_SANDBOX_ENV: 'x' })
	})

	it('hands it to a shared server beside the directory', async () => {
		const o = origin()
		const box = await o.tab('payday', { PDTEST_SANDBOX_ENV: 'x' }).ready()
		expect(o.servers[0]?.env).toEqual({ PDTEST_SANDBOX_ENV: 'x', [SANDBOX_DIR]: dirOf('payday', box.state.generation!) })
	})

	it('starts a shared server with the env of the tab that leads', async () => {
		const o = origin()
		const a = await o.tab('payday', { PDTEST_SANDBOX_ENV: 'a' }).ready()
		await o.tab('payday', { PDTEST_SANDBOX_ENV: 'b' }).ready()
		expect(o.servers.map((v) => v.env?.['PDTEST_SANDBOX_ENV'])).toEqual(['a'])

		a.close()
		await until('the next leader up', () => o.servers.length === 2 && o.servers[1]?.closed === false)
		expect(o.servers[1]?.env?.['PDTEST_SANDBOX_ENV']).toBe('b')
	})

	it('lays its own directory over the page\'s', () => {
		expect(envOf({ [SANDBOX_DIR]: '/elsewhere', PDTEST_SANDBOX_ENV: 'x' }, 'payday', 'g1'))
			.toEqual({ PDTEST_SANDBOX_ENV: 'x', [SANDBOX_DIR]: dirOf('payday', 'g1') })
	})

	it('refuses a name it keeps for itself, in either mode, before loading anything', async () => {
		const o = origin()
		for (const env of [{ [SANDBOX_DIR]: '/elsewhere' }, { PAYDAY_SANDBOX_NEXT: '1', PDTEST_SANDBOX_ENV: 'x' }]) {
			await expect(begin('tab', 'payday', o.deps(), env)).rejects.toThrow('reserved')
			await expect(o.tab('payday', env).box).rejects.toThrow(Object.keys(env)[0]!)
		}
		expect(o.loads).toBe(0)
		expect(o.locks.asked).toEqual([])

		// The prefix is the sandbox's, and nothing else of payday's name is.
		await begin('tab', 'payday', o.deps(), { PAYDAY_OTHER: '1' })
		expect(o.servers[0]?.env).toEqual({ PAYDAY_OTHER: '1' })
	})
})

// What a page is told before `start` answers, and whenever the server is
// being put up again after it: see [Boot].
describe('the steps of a start', () => {
	const names = (v: Boot[]) => v.map((b) => b.step)

	it('says each, in a tab of its own', async () => {
		const o = origin()
		const steps: Boot[] = []
		const box = begin('tab', 'payday', o.deps(), undefined, { onBoot: (v) => steps.push(v) })

		// From the moment it is called, and not once it answers. (This
		// module loads at once, so `compiling` follows in the same turn.)
		expect(steps[0]?.step).toBe('loading')
		await box
		expect(names(steps)).toEqual(['loading', 'compiling', 'starting', 'ready'])

		// A reset starts the module already compiled: no bytes, and no
		// compile.
		await (await box).reset()
		expect(names(steps)).toEqual(['loading', 'compiling', 'starting', 'ready', 'starting', 'ready'])
	})

	it('says nothing more, and calls nothing, once the page\'s callback threw', async () => {
		const o = origin()
		let told = 0
		const box = await begin('tab', 'payday', o.deps(), undefined, { onBoot: () => { told++; throw new Error('the page\'s own') } })
		expect(told).toBe(4)
		expect(box.state.connected).toBe(true)
	})

	it('says a leader loads and a follower waits', async () => {
		const o = origin()
		const a = o.tab()
		await a.ready()
		const b = o.tab()
		await b.ready()

		expect(names(a.steps)).toEqual(['waiting', 'loading', 'compiling', 'starting', 'ready'])
		// The follower read no bytes and compiled nothing: the other tab did.
		expect(names(b.steps)).toEqual(['waiting', 'ready'])
	})

	it('says it again in the tab that takes over mid-session, which loads the module again', async () => {
		const o = origin()
		const a = await o.tab().ready()
		const b = o.tab()
		await b.ready()
		const c = o.tab()
		await c.ready()
		expect(o.loads).toBe(1)

		a.close()
		await until('b to lead', () => b.steps.at(-1)?.step === 'ready' && b.steps.length > 2)
		await until('c to follow it', () => c.steps.at(-1)?.step === 'ready' && c.steps.length > 2)

		// The tab that took over is told why its bytes are being read again;
		// the other waited and is back.
		expect(names(b.steps)).toEqual(['waiting', 'ready', 'waiting', 'loading', 'compiling', 'starting', 'ready'])
		expect(b.steps.at(-2)).toEqual({ step: 'starting', reopening: true })
		expect(names(c.steps)).toEqual(['waiting', 'ready', 'waiting', 'ready'])
		expect(o.loads).toBe(2)
	})

	it('says a reset, in the leader and the followers', async () => {
		const o = origin()
		const a = o.tab()
		const leader = await a.ready()
		const b = o.tab()
		await b.ready()

		await leader.reset()
		await until('the follower back', () => b.steps.length === 4)
		expect(names(a.steps).slice(-2)).toEqual(['starting', 'ready'])
		expect(a.steps.at(-2)).toEqual({ step: 'starting', reopening: false })
		expect(names(b.steps)).toEqual(['waiting', 'ready', 'waiting', 'ready'])
	})

	it('says a start that failed and when this tab tries again, and what a tab that waits can know', async () => {
		const o = origin()
		const a = await o.tab().ready()
		// `b` asks for the lock before `c`, so it takes over and fails.
		const b = o.tab()
		await b.ready()
		const c = o.tab()
		await c.ready()

		o.failNext = 1
		const before = Date.now()
		a.close()
		await until('b to fail', () => b.steps.some((v) => v.step === 'retrying'))

		// The tab whose server failed knows its own wait.
		const own = b.steps.find((v) => v.step === 'retrying')
		expect(own).toMatchObject({ error: { message: 'the module would not start' } })
		const at = own?.step === 'retrying' ? own.at : undefined
		expect(at).toBeGreaterThanOrEqual(before + backoff(1))
		expect(at).toBeLessThanOrEqual(Date.now() + backoff(1))

		// A tab that waits is told the reason the failing tab posted, and not
		// when: any tab that asks for the lock may take it first and try at
		// once, which `c` is about to.
		await until('c to hear it', () => c.steps.some((v) => v.step === 'retrying'))
		expect(c.steps.find((v) => v.step === 'retrying')).toMatchObject({ error: { message: 'the module would not start' }, at: undefined })
		await until('c to lead', () => c.steps.at(-1)?.step === 'ready' && o.servers.some((v) => !v.closed))
		expect(names(c.steps).slice(-5)).toEqual(['retrying', 'loading', 'compiling', 'starting', 'ready'])
	})

	it('says nothing once the sandbox is closed', async () => {
		const o = origin()
		const a = o.tab()
		const box = await a.ready()
		const n = a.steps.length
		box.close()
		await new Promise<void>((r) => { setTimeout(() => r(), 20) })
		expect(a.steps.length).toBe(n)
	})
})

describe('a start abandoned', () => {
	const reason = new Error('the component went away')

	it('rejects with the reason before anything is asked for, when it was aborted already', async () => {
		const o = origin()
		const stop = new AbortController()
		stop.abort(reason)
		await expect(begin('tab', 'payday', o.deps(), undefined, { signal: stop.signal })).rejects.toBe(reason)
		await expect(o.tab('payday', undefined, { signal: stop.signal }).box).rejects.toBe(reason)
		expect(o.loads).toBe(0)
		expect(o.locks.asked).toEqual([])
		expect(o.hub.opened).toEqual([])
	})

	it('stops the download, in a tab of its own, and starts again in the same page', async () => {
		const o = origin()
		o.stalling = true
		const stop = new AbortController()
		const steps: Boot[] = []
		const box = begin('tab', 'payday', o.deps(), undefined, { signal: stop.signal, onBoot: (v) => steps.push(v) })
		await until('a load', () => o.loads === 1)
		stop.abort(reason)

		await expect(within(box, 'the start')).rejects.toBe(reason)
		expect(o.loadSignals[0]?.aborted).toBe(true)
		expect(o.boots).toBe(0)

		o.stalling = false
		const again = await begin('tab', 'payday', o.deps())
		expect(await whoAnswered(again, 'Plain @acme/me')).toBe('Plain @acme/me@1')
		expect(steps.map((v) => v.step)).toEqual(['loading'])
	})

	it('takes down a server still starting, in a tab of its own', async () => {
		const o = origin()
		let up!: () => void
		const boot = o.boot.bind(o)
		o.boot = (v, env, signal) => new Promise<Host>((resolve, reject) => { up = () => boot(v, env, signal).then(resolve, reject) })
		const stop = new AbortController()
		const box = begin('tab', 'payday', o.deps(), undefined, { signal: stop.signal })
		await until('a start', () => up !== undefined)
		stop.abort(reason)
		await expect(within(box, 'the start')).rejects.toBe(reason)

		// The start was handed the signal -- the page's worker ends on it --
		// and a server that came up anyway, for nobody, is stopped.
		up()
		await until('the server', () => o.servers.length === 1)
		await until('it stopped', () => o.servers[0]?.closed === true)
	})

	it('does nothing once the start answered', async () => {
		const o = origin()
		const stop = new AbortController()
		const box = await begin('tab', 'payday', o.deps(), undefined, { signal: stop.signal })
		stop.abort(reason)
		expect(box.state.connected).toBe(true)
		expect(await whoAnswered(box, 'Plain @acme/me')).toBe('Plain @acme/me@1')

		const shared = await o.tab('payday', undefined, { signal: stop.signal }).box.catch((e) => e)
		expect(shared).toBe(reason)
	})

	it('lets go of everything a follower that waits took, and the page starts again', async () => {
		const o = origin()
		o.hanging = true
		// A leader whose server never comes up, so the next tab waits.
		void o.tab().box
		await until('a start', () => o.boots === 1)

		const page = new Owner()
		const stop = new AbortController()
		const b = o.tab('payday', undefined, { signal: stop.signal }, page)
		await until('b to wait', () => b.steps.length === 1 && o.locks.asked.filter((n) => n === leaderLock('payday')).length === 2)
		stop.abort(reason)
		await expect(within(b.box, 'the start')).rejects.toBe(reason)

		// Its own lock let go, its ask for the leader's withdrawn, its channel
		// closed -- and it never loaded anything.
		expect([...o.locks.held.keys()].some((n) => n.startsWith(tabLock('payday', '')) && o.locks.held.get(n)?.owner === page)).toBe(false)
		expect(b.channels.every((c) => c.closed)).toBe(true)
		expect(o.loads).toBe(1)

		// The same page, again: it waits as the first did, and leads once the
		// leader goes.
		o.hanging = false
		const c = o.tab('payday', undefined, {}, page)
		await until('c to wait', () => c.steps.length === 1)
		o.locks.crash([...o.locks.held.values()].find((a) => a.owner !== page)!.owner)
		const box = await within(c.box, 'the second start', 3000)
		expect(box.state).toMatchObject({ role: 'leader', connected: true })
	})

	it('takes down the leader\'s server still starting, and lets the lock go', async () => {
		const o = origin()
		o.hanging = true
		const stop = new AbortController()
		const a = o.tab('payday', undefined, { signal: stop.signal })
		await until('a start', () => o.boots === 1)
		stop.abort(reason)
		await expect(within(a.box, 'the start')).rejects.toBe(reason)

		// The start was handed what ends it, and it ended; nothing is held.
		expect(o.bootSignals[0]?.aborted).toBe(true)
		await until('every lock let go', () => o.locks.held.size === 0)

		o.hanging = false
		const next = await o.tab().ready()
		expect(next.state).toMatchObject({ role: 'leader', connected: true })
	})

	it('stops the leader\'s download', async () => {
		const o = origin()
		o.stalling = true
		const stop = new AbortController()
		const a = o.tab('payday', undefined, { signal: stop.signal })
		await until('a load', () => o.loads === 1)
		stop.abort(reason)
		await expect(within(a.box, 'the start')).rejects.toBe(reason)
		expect(o.loadSignals[0]?.aborted).toBe(true)
		await until('every lock let go', () => o.locks.held.size === 0)
	})
})

describe('a reset that fails', () => {
	// gate holds every server start from here on until the test says how it
	// ends, so that which start fails is the test's to say and not a race
	// with the tab next in line for the lock.
	const gate = (o: Origin) => {
		const starts: { go(): void; fail(): void }[] = []
		const real = o.boot.bind(o)
		o.boot = (v, env, signal) => {
			o.boots++
			return new Promise<Host>((resolve, reject) => {
				starts.push({
					go: () => { o.boots--; void real(v, env, signal).then(resolve, reject) },
					fail: () => reject(new Error('the module would not start')),
				})
			})
		}
		return starts
	}

	it('rejects in a tab of its own, and says `starting` again when asked again', async () => {
		const o = origin()
		const steps: Boot[] = []
		const box = await begin('tab', 'payday', o.deps(), undefined, { onBoot: (v) => steps.push(v) })

		o.failNext = 1
		await expect(box.reset()).rejects.toThrow('the module would not start')
		expect(box.state.error?.message).toBe('the module would not start')
		await box.reset()

		// The second `starting` is a new attempt, which a page that drew the
		// failure has to be told began.
		expect(steps.map((v) => v.step)).toEqual(['loading', 'compiling', 'starting', 'ready', 'starting', 'starting', 'ready'])
		expect(box.state).toMatchObject({ connected: true, error: undefined })
	})

	it('rejects in the follower that asked, and again when the next start fails too', async () => {
		const o = origin()
		const a = o.tab()
		await a.ready()
		const b = o.tab()
		const follower = await b.ready()
		const was = follower.state.generation
		const starts = gate(o)

		// The leader's restart, of the new generation, fails.
		const first = follower.reset()
		await until('the restart', () => starts.length === 1)
		starts[0]!.fail()
		await expect(within(first, 'the reset')).rejects.toThrow('the module would not start')

		// The follower is next for the lock and starts, on a generation of its
		// own; asked again meanwhile, the reset waits for that start -- and is
		// told it failed.
		await until('the next start', () => starts.length === 2)
		const second = follower.reset()
		expect(second).not.toBe(first)
		starts[1]!.fail()
		await expect(within(second, 'the second reset')).rejects.toThrow('the module would not start')

		// A third time, and whoever starts next comes up: it resolves, on a
		// generation that is not the one it was asked of.
		const third = follower.reset()
		await until('a start after the wait', () => starts.length === 3, 5000)
		starts[2]!.go()
		await within(third, 'the third reset', 3000)
		expect(follower.state.connected).toBe(true)
		expect(follower.state.generation).not.toBe(was)
	})

	it('rejects in the leader that asked, and again when it is asked in the wait and the next start fails', async () => {
		const o = origin()
		const a = o.tab()
		const leader = await a.ready()
		const was = leader.state.generation
		const starts = gate(o)

		const first = leader.reset()
		await until('the restart', () => starts.length === 1)
		starts[0]!.fail()
		await expect(within(first, 'the reset')).rejects.toThrow('the module would not start')
		expect(leader.state).toMatchObject({ role: 'follower', connected: false, error: { message: 'the module would not start' } })

		// Asked in the wait: nobody runs a server to ask, so it waits for the
		// start after the wait, which this tab makes, and is told it failed.
		const second = leader.reset()
		await until('the start after the wait', () => starts.length === 2, 3000)
		starts[1]!.fail()
		await expect(within(second, 'the second reset')).rejects.toThrow('the module would not start')

		const third = leader.reset()
		await until('the start after the longer wait', () => starts.length === 3, 5000)
		starts[2]!.go()
		await within(third, 'the third reset', 3000)
		expect(leader.state).toMatchObject({ role: 'leader', connected: true, error: undefined })
		expect(leader.state.generation).not.toBe(was)
	}, 15_000)

	it('rejects when the leader\'s server stops before it acted on the reset, and asking again resets', async () => {
		const o = origin()
		const a = o.tab()
		await a.ready()
		const b = o.tab()
		const follower = await b.ready()
		const was = follower.state.generation

		// The server dies in the same turn as the reset is asked, so the
		// leader steps down, and says why, before the ask reaches it.
		o.servers[0]?.die(new Error('the wasm instance exited'))
		await expect(within(follower.reset(), 'the reset')).rejects.toThrow('the wasm instance exited')

		// The follower takes over on the same data, since the reset never
		// happened -- and asked again, it happens.
		await until('the follower to lead', () => follower.state.role === 'leader' && follower.state.connected)
		expect(follower.state.generation).toBe(was)
		await within(follower.reset(), 'the second reset')
		expect(follower.state.generation).not.toBe(was)
	})

	it('rejects under a leader of an earlier build too, from the reason its `going` carried', async () => {
		// A leader of a build from before this: a tab opened before a deploy.
		// It says nothing of resets, and nothing new is needed of it.
		const o = origin()
		const old = o.hub.channel(channelName('payday'), new Owner())
		const asked: Message[] = []
		old.addEventListener('message', (ev) => {
			const m = ev.data as Message
			asked.push(m)
			if (m.pdsandbox === 'who') old.postMessage({ pdsandbox: 'up', leader: 'old', generation: 'g1' } satisfies Message)
		})
		// It holds the lock, as a leader does, so the tab follows it.
		void o.locks.for(new Owner()).request(leaderLock('payday'), {}, () => new Promise(() => {}))

		const b = o.tab()
		const follower = await b.ready()
		expect(follower.state).toMatchObject({ role: 'follower', generation: 'g1' })

		const reset = follower.reset()
		await until('the reset asked', () => asked.some((m) => m.pdsandbox === 'reset'))
		old.postMessage({ pdsandbox: 'going', leader: 'old' } satisfies Message)
		old.postMessage({ pdsandbox: 'going', leader: 'old', error: 'the module would not start' } satisfies Message)
		await expect(within(reset, 'the reset')).rejects.toThrow('the module would not start')
		expect(follower.state.error?.message).toBe('the module would not start')

		// And a leader that goes without failing is not a failure: asked again,
		// the reset waits for the next one and resolves on another generation.
		const again = follower.reset()
		old.postMessage({ pdsandbox: 'up', leader: 'old', generation: 'g2' } satisfies Message)
		await within(again, 'the second reset')
		expect(follower.state.generation).toBe('g2')
	})

	it('answers the same promise while one is in progress', async () => {
		const o = origin()
		const box = await o.tab().ready()
		const one = box.reset()
		expect(box.reset()).toBe(one)
		await one
	})
})

describe('a server of its own that stops on its own', () => {
	it('says so in state, ends its calls, and is started again only by a reset', async () => {
		const o = origin()
		const box = await begin('tab', 'payday', o.deps())
		const seen: State[] = []
		box.watch((s) => seen.push(s))

		const pending = client(box, 'Plain @acme/me').search({ query: 'hang' })
		o.servers[0]?.die(new Error('the wasm instance exited'))

		await expect(within(pending, 'the call')).rejects.toMatchObject({ code: Code.Unavailable })
		await until('the state', () => !box.state.connected)
		expect(box.state).toMatchObject({ role: 'solo', connected: false, error: { message: 'the wasm instance exited' } })
		expect(seen).toEqual([expect.objectContaining({ connected: false, error: expect.objectContaining({ message: 'the wasm instance exited' }) })])
		await expect(client(box, 'Plain @acme/me').search({ query: 'x' })).rejects.toMatchObject({ code: Code.Unavailable, message: expect.stringContaining('the wasm instance exited') })
		expect(o.boots).toBe(1)

		await box.reset()
		expect(box.state).toMatchObject({ connected: true, error: undefined })
		expect(await whoAnswered(box, 'Plain @acme/me')).toBe('Plain @acme/me@2')
	})

	it('is not a server that stopped on its own when this tab stopped it', async () => {
		const o = origin()
		const box = await begin('tab', 'payday', o.deps())
		await box.reset()
		await new Promise<void>((r) => { setTimeout(() => r(), 10) })
		expect(box.state).toMatchObject({ connected: true, error: undefined })

		box.close()
		await new Promise<void>((r) => { setTimeout(() => r(), 10) })
		expect(box.state.error).toBeUndefined()
	})
})
