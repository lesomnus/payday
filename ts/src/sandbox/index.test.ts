// What `start` does with the page's fetch and worker, against fakes of both.
//
// The rest of a start -- who leads, what is kept, what a reset does -- is
// `shared.ts`'s and is tested there against a real drpc server. What is left
// here is what only this file sees: the end of the module's bytes, which no
// count says when the response has no length a page can use, the options
// grpc-dgram's `open` is handed, and that abandoning a start reaches the
// download and the worker. The worker answers as grpc-dgram's own does --
// `ready`, or `error` -- to the `start` it is posted, and nothing runs in it.

import { Code } from '@connectrpc/connect'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ResourceService } from '../../gen/payday/resource_pb.js'
import { start, type Boot, type Load, type Server, type StartupLog } from './index.js'

declare const AbortController: { new (): { readonly signal: { readonly aborted: boolean; readonly reason: unknown; addEventListener(t: 'abort', f: () => void, o?: { once?: boolean }): void; removeEventListener(t: 'abort', f: () => void): void }; abort(reason?: unknown): void } }
declare const Response: new (body: unknown, init?: { status?: number; headers?: Record<string, string> }) => { readonly body: unknown; arrayBuffer(): Promise<ArrayBuffer> }
declare const ReadableStream: new (src: { start?(c: { enqueue(v: Uint8Array): void; close(): void; error(e: unknown): void }): void; pull?(c: { enqueue(v: Uint8Array): void; close(): void }): Promise<void> | void }) => unknown
declare const URL: { new (url: string): { readonly href: string } }
declare function queueMicrotask(f: () => void): void
declare function setTimeout(f: () => void, ms: number): unknown

type Answer = 'ready' | 'never' | { error: string }

// FakeWorker is a worker running grpc-dgram's half, as far as the page can
// tell: it answers the `start` it is posted, and ends when terminated.
class FakeWorker {
	static made: FakeWorker[] = []
	static answer: Answer = 'ready'

	readonly posted: unknown[] = []
	terminated = false
	private readonly listeners = new Map<string, Set<(ev: unknown) => void>>()

	constructor(readonly url: unknown) {
		FakeWorker.made.push(this)
	}

	postMessage(msg: unknown): void {
		this.posted.push(msg)
		if ((msg as { drpc?: string }).drpc !== 'start') return
		const a = FakeWorker.answer
		if (a === 'never') return
		queueMicrotask(() => this.dispatch({ data: a === 'ready' ? { drpc: 'ready' } : { drpc: 'error', message: a.error } }))
	}

	addEventListener(type: string, fn: (ev: unknown) => void): void {
		const set = this.listeners.get(type) ?? new Set()
		set.add(fn)
		this.listeners.set(type, set)
	}

	removeEventListener(type: string, fn: (ev: unknown) => void): void {
		this.listeners.get(type)?.delete(fn)
	}

	terminate(): void {
		this.terminated = true
		this.listeners.clear()
	}

	dispatch(ev: unknown): void {
		if (this.terminated) return
		for (const fn of [...(this.listeners.get('message') ?? [])]) fn(ev)
	}

	get start(): Record<string, unknown> | undefined {
		return this.posted.find((m) => (m as { drpc?: string }).drpc === 'start') as Record<string, unknown> | undefined
	}
}

// A module's response: `chunks` bytes in that many reads, with `headers`;
// `hold` keeps the body open after them until the request is aborted.
function serve(chunks: number, headers: Record<string, string>, hold = false) {
	const asked: { signal?: { aborted: boolean } }[] = []
	const fetch = vi.fn(async (_url: string, init: { signal?: { aborted: boolean; addEventListener(t: 'abort', f: () => void): void; reason: unknown } } = {}) => {
		asked.push(init)
		let sent = 0
		const body = new ReadableStream({
			pull(c) {
				if (sent < chunks) {
					sent++
					c.enqueue(new Uint8Array(4))
					return
				}
				if (!hold) return c.close()
				// As a fetch handed a signal does: the body errors with it.
				return new Promise<void>((_, reject) => init.signal?.addEventListener('abort', () => reject(init.signal!.reason)))
			},
		})
		return new Response(body, { headers: { 'content-type': 'application/wasm', ...headers } })
	})
	return { fetch, asked }
}

function page(f: ReturnType<typeof serve>) {
	FakeWorker.made = []
	FakeWorker.answer = 'ready'
	vi.stubGlobal('fetch', f.fetch)
	vi.stubGlobal('Worker', FakeWorker)
	vi.stubGlobal('location', { href: 'http://localhost:5173/' })
	// Reads the whole body as `compileStreaming` does before it answers, and
	// answers with what `open` posts on: here, a token.
	vi.stubGlobal('WebAssembly', { compileStreaming: async (res: { arrayBuffer(): Promise<ArrayBuffer> }) => { await res.arrayBuffer(); return { module: true } } })
}

afterEach(() => {
	vi.unstubAllGlobals()
})

const worker = 'http://localhost:5173/src/sandbox-worker.ts'

describe('start, in a page', () => {
	it('compiles a validated cache hit directly when cache progress is disabled', async () => {
		const f = serve(1, { etag: '"same"' })
		page(f)
		const cached = await f.fetch('/app.wasm')
		vi.stubGlobal('caches', { open: async () => ({ match: async () => cached }) })
		vi.stubGlobal('fetch', async () => new Response(null, { status: 304 }))
		const compileStreaming = vi.fn(async () => ({ module: true }))
		vi.stubGlobal('WebAssembly', { compileStreaming })
		const steps: string[] = []
		const onProgress = vi.fn()
		const box = await start({ worker, cacheProgress: false, onProgress, onBoot: v => steps.push(v.step) })
		expect(compileStreaming).toHaveBeenCalledWith(cached)
		expect(onProgress).not.toHaveBeenCalled()
		expect(steps).toEqual(['loading', 'compiling', 'starting', 'ready'])
		box.close()
	})

	it('says the bytes are done on a response of no knowable length, and then starting and ready', async () => {
		// A `.br` the template's build serves, as a static host negotiates it:
		// a length that counts compressed bytes and a stream of decompressed
		// ones, so [Load.total] is 0 and no count ever says "done".
		const f = serve(3, { 'content-encoding': 'br', 'content-length': '5' })
		page(f)
		const log: string[] = []
		const loads: Load[] = []
		const box = await start({
			worker,
			cache: false,
			onProgress: (v) => { loads.push(v); log.push(`bytes ${v.loaded}/${v.total}`) },
			onBoot: (v: Boot) => log.push(v.step),
		})

		expect(loads.every((v) => v.total === 0)).toBe(true)
		expect(log).toEqual(['loading', 'bytes 4/0', 'bytes 8/0', 'bytes 12/0', 'compiling', 'starting', 'ready'])
		box.close()
	})

	it('fetches the module itself for a page that asked only for the steps', async () => {
		const f = serve(1, {})
		page(f)
		const steps: string[] = []
		const box = await start({ worker, cache: false, onBoot: (v) => steps.push(v.step) })
		expect(f.fetch).toHaveBeenCalledTimes(1)
		expect(FakeWorker.made[0]?.start?.['app']).toEqual({ module: true })
		expect(steps).toEqual(['loading', 'compiling', 'starting', 'ready'])
		box.close()
	})

	it('hands the worker a compiled module when nothing at all was asked for', async () => {
		// No cache, as on an insecure address, no count and no steps: a URL
		// posted on would be resolved against the worker's script.
		const f = serve(1, {})
		page(f)
		const box = await start({ server: { name: 'one', worker, url: 'app.wasm' } })
		expect(f.fetch).toHaveBeenCalledTimes(1)
		expect(FakeWorker.made[0]?.start?.['app']).toEqual({ module: true })
		box.close()
	})

	it('starts two servers in one page, each its own module in its own worker', async () => {
		const f = serve(1, {})
		page(f)
		const [a, b] = await Promise.all([
			start({ server: { name: 'one', worker, url: '/one/app.wasm', wasmExec: 'one/wasm_exec.js' } }),
			start({ server: { name: 'two', worker: '/two/worker.js', url: new URL('http://localhost:5173/two/app.wasm') } }),
		])
		expect(f.fetch.mock.calls.map((v) => v[0]).sort()).toEqual(['/one/app.wasm', 'http://localhost:5173/two/app.wasm'])

		const of = (url: string) => FakeWorker.made.find((w) => String((w.url as { href?: string }).href) === url)
		const [one, two] = [of(worker), of('http://localhost:5173/two/worker.js')]
		expect(one?.start?.['wasmExec']).toBe('http://localhost:5173/one/wasm_exec.js')
		expect(two?.start).not.toHaveProperty('wasmExec')

		a.close()
		expect(one?.terminated).toBe(true)
		expect(two?.terminated).toBe(false)
		expect(b.state.connected).toBe(true)
		b.close()
	})

	it('refuses a server said twice, by half or not at all', async () => {
		page(serve(1, {}))
		const server: Server = { name: 'one', worker, url: '/app.wasm' }
		await expect(start({ server, worker })).rejects.toThrow('worker given beside `server`')
		await expect(start({ server, url: '/b.wasm', wasmExec: '/x.js' })).rejects.toThrow('url, wasmExec given beside `server`')
		await expect(start({ server: { ...server, name: '' } })).rejects.toThrow('says no name')
		await expect(start({})).rejects.toThrow('needs `server`')
		expect(FakeWorker.made).toEqual([])
	})

	it('hands grpc-dgram the ready timeout it was given, and its own default otherwise', async () => {
		const f = serve(1, {})
		page(f)
		const given = await start({ worker, cache: false, onBoot: () => {}, readyTimeoutMs: 60_000 })
		expect(FakeWorker.made[0]?.start?.['readyTimeoutMs']).toBe(60_000)
		given.close()

		const unsaid = await start({ worker, cache: false, onBoot: () => {} })
		expect(FakeWorker.made[1]?.start?.['readyTimeoutMs']).toBe(10_000)
		unsaid.close()

		// 0 is grpc-dgram's "no limit", and is passed as said.
		const none = await start({ worker, cache: false, onBoot: () => {}, readyTimeoutMs: 0 })
		expect(FakeWorker.made[2]?.start?.['readyTimeoutMs']).toBe(0)
		none.close()
	})

	it('forwards only explicit worker logs before the server is ready', async () => {
		page(serve(1, {}))
		FakeWorker.answer = 'never'
		const lines: StartupLog[] = []
		const pending = start({ worker, cache: false, onBoot: () => {}, onStartupLog: line => lines.push(line) })
		await until(() => FakeWorker.made[0]?.start !== undefined)
		const w = FakeWorker.made[0]!
		w.dispatch({ data: { message: 'private' } })
		w.dispatch({ data: { paydayStartup: 'Checking SQLite' } })
		const record = { message: 'seed change', level: 'DEBUG', attrs: { what: 'part A', did: 'released', count: 3 } }
		w.dispatch({ data: { paydayStartup: record } })
		w.dispatch({ data: { paydayStartup: { message: 'invalid', attrs: { nested: {} } } } })
		w.dispatch({ data: { drpc: 'ready' } })
		const box = await pending
		w.dispatch({ data: { paydayStartup: 'after startup' } })
		expect(lines).toEqual([{ message: 'Checking SQLite' }, record])
		box.close()
	})

	it('names the door in the message that hands the worker a port, and none for the app\'s', async () => {
		page(serve(1, {}))
		const box = await start({ worker, cache: false })
		const w = FakeWorker.made[0]!
		const serves = () => w.posted.filter((m) => (m as { drpc?: string }).drpc === 'serve')
		expect(serves()).toEqual([{ drpc: 'serve' }])

		const method = ResourceService.method.search
		const call = box.dev.unary(method, undefined, undefined, undefined, {}).catch((e: unknown) => e)
		expect(serves()).toEqual([{ drpc: 'serve' }, { drpc: 'serve', door: 'dev' }])
		box.close()
		expect(await call).toMatchObject({ code: Code.Unavailable })
	})

	it('ends the worker it made when the sandbox is closed', async () => {
		const f = serve(1, {})
		page(f)
		const box = await start({ worker, cache: false, onBoot: () => {} })
		expect(String((FakeWorker.made[0]?.url as { href?: string } | undefined)?.href)).toBe(worker)
		expect(FakeWorker.made[0]?.terminated).toBe(false)
		box.close()
		expect(FakeWorker.made[0]?.terminated).toBe(true)
	})

	it('stops the download when abandoned, and starts no worker', async () => {
		const f = serve(2, {}, true)
		page(f)
		const stop = new AbortController()
		const steps: string[] = []
		const box = start({ worker, cache: false, signal: stop.signal, onBoot: (v) => steps.push(v.step) })
		await until(() => f.asked.length === 1)
		const reason = new Error('the component went away')
		stop.abort(reason)

		await expect(box).rejects.toBe(reason)
		expect(f.asked[0]?.signal?.aborted).toBe(true)
		expect(FakeWorker.made).toEqual([])
		expect(steps).toEqual(['loading'])
	})

	it('ends a worker still starting when abandoned, and starts again in the same page', async () => {
		const f = serve(1, {})
		page(f)
		FakeWorker.answer = 'never'
		const stop = new AbortController()
		const box = start({ worker, cache: false, signal: stop.signal, onBoot: () => {} })
		await until(() => FakeWorker.made[0]?.start !== undefined)
		const reason = new Error('the component went away')
		stop.abort(reason)

		await expect(box).rejects.toBe(reason)
		expect(FakeWorker.made[0]?.terminated).toBe(true)

		FakeWorker.answer = 'ready'
		const again = await start({ worker, cache: false, onBoot: () => {} })
		expect(again.state).toMatchObject({ role: 'solo', connected: true })
		again.close()
	})

	it('rejects with why a server did not start, ends its worker, and starts again in the same page', async () => {
		const f = serve(1, {})
		page(f)
		FakeWorker.answer = { error: 'no globalThis.drpcServe after 10000 ms' }
		await expect(start({ worker, cache: false, onBoot: () => {} })).rejects.toThrow('no globalThis.drpcServe after 10000 ms')
		expect(FakeWorker.made[0]?.terminated).toBe(true)

		FakeWorker.answer = 'ready'
		const again = await start({ worker, cache: false, onBoot: () => {} })
		expect(again.state.connected).toBe(true)
		again.close()
	})
})

async function until(f: () => boolean, ms = 2000): Promise<void> {
	const end = Date.now() + ms
	while (!f()) {
		if (Date.now() > end) throw new Error('timed out')
		await new Promise<void>((r) => { setTimeout(() => r(), 1) })
	}
}
