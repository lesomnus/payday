import { mkdir, mkdtemp, readdir, readFile, rm, writeFile } from 'node:fs/promises'
import { createServer as listen, type AddressInfo } from 'node:net'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { brotliDecompressSync } from 'node:zlib'

import { build, createServer, preview, resolveConfig, type InlineConfig } from 'vite'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { payday, type Options } from './index.js'

const COOP = 'Cross-Origin-Opener-Policy'
const COEP = 'Cross-Origin-Embedder-Policy'
const wasm = Buffer.from('\0asm'.repeat(5000))

/** A page on disk, with a module in `public/` as `pd sandbox build` leaves one. */
let root: string

beforeEach(async () => {
	vi.stubEnv('PORT', undefined)
	root = await mkdtemp(join(tmpdir(), 'payday-vite-'))
	await mkdir(join(root, 'public', 'deep'), { recursive: true })
	await writeFile(join(root, 'index.html'), '<div id="root"></div><script type="module" src="/main.js"></script>')
	await writeFile(join(root, 'main.js'), 'document.title = "built"\n')
	await writeFile(join(root, 'public', 'app.wasm'), wasm)
	await writeFile(join(root, 'public', 'deep', 'other.wasm'), wasm)
})
afterEach(async () => {
	vi.unstubAllEnvs()
	await rm(root, { recursive: true, force: true })
})

const config = (more: InlineConfig = {}, opts?: Options): InlineConfig => ({
	root, configFile: false, logLevel: 'silent', plugins: [payday(opts)], ...more,
})

const free = () => new Promise<number>((resolve, reject) => {
	const s = listen().once('error', reject).listen(0, 'localhost', () => {
		const { port } = s.address() as AddressInfo
		s.close(() => resolve(port))
	})
})

describe('what Vite makes of the plugin', () => {
	it('isolates both servers and keeps grpc-dgram out of pre-bundling', async () => {
		const c = await resolveConfig(config({ optimizeDeps: { exclude: ['mine'] } }), 'serve')

		expect(c.server.headers).toMatchObject({ [COOP]: 'same-origin', [COEP]: 'require-corp' })
		expect(c.preview.headers).toMatchObject({ [COOP]: 'same-origin', [COEP]: 'require-corp' })
		expect(c.optimizeDeps.exclude).toEqual(expect.arrayContaining(['mine', '@lesomnus/grpc-dgram']))
		expect(c.server.strictPort).toBeFalsy()
	})

	it('leaves the app the headers it sets, on the preview as well', async () => {
		const c = await resolveConfig(config({ server: { headers: { [COEP]: 'credentialless', 'x-mine': '1' } } }), 'serve')

		for (const got of [c.server.headers, c.preview.headers]) {
			expect(got).toMatchObject({ [COOP]: 'same-origin', [COEP]: 'credentialless', 'x-mine': '1' })
		}
	})

	it('listens where PORT says and sends the headers', async () => {
		const p = await free()
		vi.stubEnv('PORT', String(p))

		const s = await createServer(config({ optimizeDeps: { noDiscovery: true } }))
		try {
			await s.listen()
			expect((s.httpServer?.address() as AddressInfo).port).toBe(p)

			const res = await fetch(`http://localhost:${p}/`)
			expect(res.status).toBe(200)
			expect(res.headers.get(COOP)).toBe('same-origin')
			expect(res.headers.get(COEP)).toBe('require-corp')
		} finally {
			await s.close()
		}
	})

	it('fails where the port PORT names is taken', async () => {
		const other = listen()
		await new Promise<void>((resolve) => { other.listen(0, 'localhost', resolve) })
		vi.stubEnv('PORT', String((other.address() as AddressInfo).port))

		const s = await createServer(config({ optimizeDeps: { noDiscovery: true } }))
		try {
			await expect(s.listen()).rejects.toThrow(/in use/)
		} finally {
			await s.close()
			other.close()
		}
	})

	it('refuses a PORT that is not one, naming it, and reads it for the dev server alone', async () => {
		for (const bad of ['', 'eighty', '80a', '0', '65536', '-1', '8080.5']) {
			vi.stubEnv('PORT', bad)
			await expect(resolveConfig(config(), 'serve'), bad).rejects.toThrow(/PORT/)
			await expect(resolveConfig(config(), 'build'), bad).resolves.toBeDefined()
		}
	})

	it('takes a port it was given over PORT, which is how --port arrives', async () => {
		vi.stubEnv('PORT', '4999')
		const c = await resolveConfig(config({ server: { port: 4998 } }), 'serve')

		expect(c.server.port).toBe(4998)
		expect(c.server.strictPort).toBe(true)
	})
})

describe('a build', () => {
	const left = async (dir: string) => (await readdir(dir, { recursive: true })).filter((v) => v.includes('.wasm')).sort()

	it('leaves a .br beside every .wasm, wherever it is built to, and serves it isolated', async () => {
		await build(config({ build: { outDir: 'site' } }))

		const site = join(root, 'site')
		expect(await left(site)).toEqual(['app.wasm', 'app.wasm.br', 'deep/other.wasm', 'deep/other.wasm.br'])
		expect(brotliDecompressSync(await readFile(join(site, 'app.wasm.br'))).equals(wasm)).toBe(true)

		const s = await preview(config({ build: { outDir: 'site' }, preview: { port: await free() } }))
		try {
			const res = await fetch(s.resolvedUrls?.local[0] ?? '')
			expect(res.status).toBe(200)
			expect(res.headers.get(COEP)).toBe('require-corp')
		} finally {
			await s.close()
		}
	})

	it('leaves none where it is told not to', async () => {
		await build(config({}, { brotli: false }))
		expect(await left(join(root, 'dist'))).toEqual(['app.wasm', 'deep/other.wasm'])
	})

	it('compresses at the quality it is given', async () => {
		// Text, since what is above compresses to nothing at any quality.
		await writeFile(join(root, 'public', 'app.wasm'), await readFile(new URL('./index.ts', import.meta.url)))
		const size = async (opts?: Options) => {
			await build(config({}, opts))
			return (await readFile(join(root, 'dist', 'app.wasm.br'))).length
		}
		expect(await size({ brotli: { quality: 0 } })).toBeGreaterThan(await size())
	})

	it('that fails says why, and nothing of the files it did not write', async () => {
		await writeFile(join(root, 'main.js'), 'import "./missing.js"\n')
		await expect(build(config())).rejects.toThrow(/missing\.js/)
	})
})
