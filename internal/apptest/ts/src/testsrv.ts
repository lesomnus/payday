/**
 * The server these tests send bytes to.
 *
 * It is a real server on purpose -- a mock would agree with whatever the
 * TypeScript believes, which is the one thing not worth checking -- so what a
 * test file needs is a process, an address to reach it at, and a way to stop
 * it.
 *
 * # Built once, before any of them, which is the whole of why this exists
 *
 * `go run` compiles and then runs, so a `go run` waited on with a deadline is a
 * deadline over a compilation. That is fine on a warm build cache and is not
 * fine on a cold one: the cache key includes `go.sum`, so the first run after
 * any dependency moves pays for the whole app -- twice over, because the two
 * server-backed files run at once and each was compiling its own copy. It went
 * over a minute in CI and both failed saying the server printed no address,
 * which was true and said nothing about why.
 *
 * So the build is [setup], which vitest runs once before any worker starts and
 * holds to no per-test deadline, and what a file does is start what was built.
 * The deadline stays on the part it was written for: a server that started and
 * did not say where.
 *
 * It builds for every run, including `test:sandbox`, which runs the browser
 * file alone and uses no server. That is a warm cache and a second of it. A
 * setup that skipped the build by reading which script invoked it would be a
 * setup that guesses, and the run it guessed wrong about is the one where the
 * server-backed files fail having been told nothing built one.
 *
 * # Another server than this checkout's
 *
 * `PDTEST_TESTSRV` already set is the server to start, and nothing is built.
 * `PDTEST_SANDBOX_WORKER` and `PDTEST_SANDBOX_WASM` are the same for the
 * browser file, and with them nothing is built either: such a run is about a
 * server that is not this one, and may be on a machine with no Go. What each
 * has to be is in `../CONFORMANCE.md`.
 */

import { execFile, spawn, type ChildProcessWithoutNullStreams } from 'node:child_process'
import { access, constants, mkdtemp, rm, stat } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { promisify } from 'node:util'

const run = promisify(execFile)

const here = dirname(fileURLToPath(import.meta.url))

/** repo is the checkout, which is where `go` is run from. */
export const repo = resolve(here, '../../../..')

/**
 * bin names the built server, in the environment because that is what a
 * `globalSetup` and a test worker share -- the setup runs in its own process
 * and returns before any worker exists.
 */
const bin = 'PDTEST_TESTSRV'

/** The two files of another sandbox, for `sandbox.browser.test.ts`. */
const worker = 'PDTEST_SANDBOX_WORKER'
const wasm = 'PDTEST_SANDBOX_WASM'

/**
 * refusal is an error of its sentence alone. Vitest fails to print the stack of
 * one thrown in a globalSetup -- `code.charCodeAt is not a function`, in place
 * of what was said -- and where this is thrown is nothing to somebody whose
 * variable is wrong.
 */
function refusal(why: string): Error {
	return Object.assign(new Error(why), { stack: `Error: ${why}` })
}

/**
 * given says whether the variable `name` names a file, and refuses one that is
 * not there or not usable. A relative path is one from where vitest runs, and
 * is left absolute, since what reads it next may run somewhere else.
 */
async function given(name: string, usable: 'an executable' | 'a readable'): Promise<boolean> {
	const said = process.env[name]
	if (said === undefined || said === '') return false

	const path = resolve(said)
	const is = await stat(path).catch(() => undefined)
	if (is === undefined) throw refusal(`${name} names ${path}, which does not exist`)
	const can = await access(path, usable === 'an executable' ? constants.X_OK : constants.R_OK).then(() => true, () => false)
	if (!is.isFile() || !can) throw refusal(`${name} names ${path}, which is not ${usable} file`)

	process.env[name] = path
	return true
}

/**
 * setup builds the server and takes it away afterwards, unless the environment
 * names what to run instead. It is vitest's `globalSetup`; see the note above
 * for why the build is here rather than in the file that starts one, and for
 * what the environment names.
 *
 * The binary goes to a directory of its own rather than into the checkout: a
 * test run that leaves an executable behind has changed the tree it was run
 * against.
 */
export default async function setup(): Promise<() => Promise<void>> {
	const others = [await given(worker, 'a readable'), await given(wasm, 'a readable')]
	if (others[0] !== others[1]) throw refusal(`${worker} and ${wasm} are one sandbox's two files, and only one of them is set`)
	if ((await given(bin, 'an executable')) || others[0]) return async () => {}

	const dir = await mkdtemp(join(tmpdir(), 'payday-testsrv-'))
	const path = join(dir, 'testsrv')

	await run('go', ['build', '-o', path, './internal/apptest/testsrv'], { cwd: repo })
	process.env[bin] = path

	return async () => {
		// Or a setup run again in this process, as vitest's watch does when its
		// configuration changes, would take it for one it was given.
		delete process.env[bin]
		await rm(dir, { recursive: true, force: true })
	}
}

/** Server is one running `testsrv`, and where to reach it. */
export interface Server {
	/** Where its services answer gRPC. */
	addr: string

	/**
	 * Its HTTP address: where a page signs in -- `GET`, `POST` and `DELETE
	 * /session` -- and uploads and downloads files, at `/files/`.
	 */
	http: string

	stop: () => void
}

/** start runs the built server and answers once it has said its addresses. */
export async function start(): Promise<Server> {
	const path = process.env[bin]
	if (path === undefined || path === '') {
		throw new Error(`${bin} is not set and nothing built the server, which ${worker} and ${wasm} stop globalSetup from doing`)
	}

	const p = spawn(path, [], { cwd: repo })
	const [addr = '', http = ''] = await said(p, 2)

	return { addr, http, stop: () => p.kill() }
}

/** said answers with the first `n` lines the server printed, or gives up loudly. */
function said(p: ChildProcessWithoutNullStreams, n: number): Promise<string[]> {
	return new Promise((ok, no) => {
		const t = setTimeout(() => no(new Error('the server printed no address')), 60_000)
		let buf = ''

		p.stdout.on('data', (b: Buffer) => {
			buf += b.toString()
			const lines = buf.split('\n')
			if (lines.length <= n) return

			clearTimeout(t)
			ok(lines.slice(0, n).map((v) => v.trim()))
		})
		p.on('error', no)
		p.stderr.on('data', (b: Buffer) => process.stderr.write(b))
	})
}
