// @vitest-environment jsdom

/**
 * The React binding, in a DOM.
 *
 * Everything under it is checked elsewhere and against the real server: the
 * store's rules in `store.test.ts`, the query layer's in `query.test.ts`. What
 * is left is the thirty lines that turn a subscription into a render, and the
 * only way to know they do is to render something and change a row under it.
 *
 * The transport is a fake here, deliberately. What these tests are about is
 * **who re-rendered**, and a real server would make that a question about
 * timing as well. Whether the server sends what this believes is
 * `query.test.ts`'s question, and it asks it of the real one.
 */

import { create } from '@bufbuild/protobuf'
import { timestampFromDate } from '@bufbuild/protobuf/wkt'
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { StrictMode } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { pdid } from '@lesomnus/payday'
import { Queries } from '@lesomnus/payday/query'
import { AssetClient, type ResponseLike } from '@lesomnus/payday/asset'
import { AssetSchema, type Asset } from '@lesomnus/payday/pdpb'
import { Provider, useAssetSrc, useCall, useQuery, useRow, useWrites, type App } from '@lesomnus/payday/react'
import { Store } from '@lesomnus/payday/store'

import { entities, Robot } from '../gen/entities.js'
import { RobotSchema, type Robot as RobotMsg } from '../gen/app/robot_pb.js'
import { RobotListResponseSchema, RobotService, RobotWatchResponseSchema } from '../gen/app/robot_svc_pb.js'
import { RobotDomain } from '../gen/domains.js'

const id = pdid.newId(RobotDomain).bytes

function robot(alias: string, at: Date): RobotMsg {
	return create(RobotSchema, { id, alias, dateUpdated: timestampFromDate(at) })
}

let app: App
let answer: RobotMsg

/** Methods the fake was asked for, so a test can say what did *not* happen. */
let asked: string[]

/** Set to make the next call fail, which is the other thing a write does. */
let refuse: boolean

beforeEach(() => {
	answer = robot('arm-01', new Date('2026-01-01T00:00:00Z'))
	asked = []
	refuse = false

	const store = Store.open(entities, { name: 'react', identity: 'x' })
	const transport = {
		async unary(method: { name: string }, ...rest: unknown[]) {
			asked.push(method.name)
			if (refuse) throw new Error('no')

			// One row that a write actually changes, so that a read made after
			// one sees what the write did rather than a canned answer.
			if (method.name === 'Patch') {
				const input = rest[3] as { alias: string }
				answer = robot(input.alias, new Date('2026-03-01T00:00:00Z'))
			}

			return {
				stream: false,
				service: RobotService,
				method,
				header: new Headers(),
				message: method.name === 'Patch' ? answer : create(RobotListResponseSchema, { items: [answer] }),
				trailer: new Headers(),
			}
		},
		// No watch. These tests move rows by hand, which is what "somebody else
		// changed it" looks like from in here -- and every query below says so
		// with `watch: false`, so nothing should ever reach this.
		async *stream() {
			throw new Error('no stream')
		},
	} as never

	app = { store, queries: new Queries(store, transport, entities) }
})

afterEach(cleanup)

/** One component drawing one row, by name so a test can find it. */
function Alias(props: { at: string }): React.ReactNode {
	const { data } = useQuery(RobotService.method.list, { filters: [] }, { watch: false })

	return <span data-testid={props.at}>{data?.items[0]?.alias ?? '...'}</span>
}

/** flush lets whatever the first render started finish. */
async function flush(): Promise<void> {
	await act(async () => {
		await new Promise((ok) => setTimeout(ok, 0))
	})
}

describe('a component draws what a query answered', () => {
	it('renders what came back', async () => {
		render(
			<Provider app={app}>
				<Alias at="a" />
			</Provider>,
		)

		// Nothing has answered yet, and the hook says so rather than throwing or
		// suspending -- what to show while waiting is the app's decision.
		expect(screen.getByTestId('a').textContent).toBe('...')

		await flush()
		expect(screen.getByTestId('a').textContent).toBe('arm-01')
	})
})

describe('a query that is read again and fails', () => {
	it('keeps its answer, with the failure beside it, until a read succeeds', async () => {
		function List(): React.ReactNode {
			const { state, data, error } = useQuery(RobotService.method.list, { filters: [] }, { watch: false })

			return <span data-testid="a">{`${state} ${data?.items[0]?.alias} ${String(error)}`}</span>
		}
		render(
			<Provider app={app}>
				<List />
			</Provider>,
		)
		await flush()
		expect(screen.getByTestId('a').textContent).toBe('ok arm-01 undefined')

		refuse = true
		app.queries.forget()
		await flush()
		expect(screen.getByTestId('a').textContent).toBe('error arm-01 Error: no')

		refuse = false
		app.queries.forget()
		await flush()
		expect(screen.getByTestId('a').textContent).toBe('ok arm-01 undefined')
	})
})

describe('a query a component asks to have read every so often', () => {
	afterEach(() => vi.useRealTimers())

	it('is, at an interval that may change, and is not once the component goes', async () => {
		vi.useFakeTimers()
		const pass = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms))

		function Polled(props: { every?: number }): React.ReactNode {
			const { every } = props
			const { data } = useQuery(RobotService.method.list, { filters: [] }, every === undefined ? {} : { every })

			return <span data-testid="p">{data?.items[0]?.alias ?? '...'}</span>
		}
		const at = (every?: number) => (
			<Provider app={app}>
				<Alias at="a" />
				<Polled {...(every === undefined ? {} : { every })} />
			</Provider>
		)

		const { rerender, unmount } = render(at(5_000))
		await pass(0)
		answer = robot('renamed', new Date('2026-01-02T00:00:00Z'))
		await pass(5_000)
		expect(screen.getByTestId('p').textContent).toBe('renamed')
		expect(screen.getByTestId('a').textContent).toBe('renamed')
		expect(asked).toHaveLength(2)

		rerender(at(1_000))
		await pass(1_000)
		expect(asked).toHaveLength(3)

		rerender(at())
		await pass(60_000)
		expect(asked).toHaveLength(3)

		rerender(at(5_000))
		unmount()
		const was = asked.length
		await pass(60_000)
		expect(asked).toHaveLength(was)
	})
})

describe('one row, two places, one change', () => {
	it('re-renders both, with nothing joining them up', async () => {
		render(
			<Provider app={app}>
				<Alias at="a" />
				<Alias at="b" />
			</Provider>,
		)

		await flush()
		expect(screen.getByTestId('a').textContent).toBe('arm-01')
		expect(screen.getByTestId('b').textContent).toBe('arm-01')

		// Somebody else changes it. On a page this is a `Watch` item, another
		// query's answer, or this app's own write somewhere far from here --
		// they all end up in the same place, which is the point.
		await act(async () => {
			app.store.put(
				Robot.typeName,
				create(RobotSchema, {
					id,
					alias: 'renamed',
					dateUpdated: timestampFromDate(new Date('2026-01-02T00:00:00Z')),
				}),
			)
		})

		expect(screen.getByTestId('a').textContent).toBe('renamed')
		expect(screen.getByTestId('b').textContent).toBe('renamed')
	})

	it('does not re-render for an answer it decided to ignore', async () => {
		let renders = 0

		function Counting(): React.ReactNode {
			renders++
			const { data } = useQuery(RobotService.method.list, { filters: [] }, { watch: false })

			return <span data-testid="c">{data?.items[0]?.alias ?? '...'}</span>
		}

		render(
			<Provider app={app}>
				<Counting />
			</Provider>,
		)
		await flush()

		const was = renders
		await act(async () => {
			// Older than what is held, so the store keeps what it has -- and a
			// screen that redrew for it would be redrawing for nothing.
			app.store.put(
				Robot.typeName,
				create(RobotSchema, {
					id,
					alias: 'stale',
					dateUpdated: timestampFromDate(new Date('2025-01-01T00:00:00Z')),
				}),
			)
		})

		expect(renders).toBe(was)
		expect(screen.getByTestId('c').textContent).toBe('arm-01')
	})
})

describe('a component is told whether its answer is live', () => {
	it('while its stream is open, and once it is not, and closes it when it goes', async () => {
		let end = (): void => {}
		let open = 0
		const { raw } = app.queries
		const over = {
			unary: raw.unary,
			async stream(method: { name: string }, signal: AbortSignal) {
				open++
				signal.addEventListener('abort', () => open--)

				return {
					stream: true,
					service: RobotService,
					method,
					header: new Headers(),
					trailer: new Headers(),
					message: (async function* () {
						yield create(RobotWatchResponseSchema, { items: [{ id, value: answer }] })
						await new Promise<void>((ok) => (end = ok))
					})(),
				}
			},
		} as never
		const live = { store: app.store, queries: new Queries(app.store, over, entities) }

		function Live(): React.ReactNode {
			const { data, live } = useQuery(RobotService.method.list, { filters: [{ ref: { key: { case: 'id', value: id } } }] })

			return <span data-testid="live">{`${data?.items[0]?.alias} ${live}`}</span>
		}

		// Strict, which mounts everything twice: what the first mount started
		// must be gone with it.
		const { unmount } = render(
			<StrictMode>
				<Provider app={live}>
					<Live />
				</Provider>
			</StrictMode>,
		)
		await flush()
		await flush()
		expect(screen.getByTestId('live').textContent).toBe('arm-01 true')
		expect(open).toBe(1)

		await act(async () => end())
		await flush()
		expect(screen.getByTestId('live').textContent).toBe('arm-01 false')

		const calls = asked.length
		unmount()
		await new Promise((ok) => setTimeout(ok, 400))
		expect(asked.length).toBe(calls)
	})
})

describe('useRow reads a row on its own', () => {
	it('follows the row and stops when the component goes', async () => {
		function Neighbour(): React.ReactNode {
			const v = useRow<RobotMsg>(Robot.typeName, id)

			return <span data-testid="n">{v?.alias ?? 'nothing'}</span>
		}

		const { unmount } = render(
			<Provider app={app}>
				<Neighbour />
			</Provider>,
		)

		// Nothing has it yet, which is the caller's cue to go and ask.
		expect(screen.getByTestId('n').textContent).toBe('nothing')

		await act(async () => {
			app.store.put(Robot.typeName, answer)
		})
		expect(screen.getByTestId('n').textContent).toBe('arm-01')

		// And letting go really lets go: a store that went on calling a
		// component that is not there is a leak and a warning in every console.
		unmount()
		app.store.put(
			Robot.typeName,
			create(RobotSchema, {
				id,
				alias: 'after',
				dateUpdated: timestampFromDate(new Date('2026-02-01T00:00:00Z')),
			}),
		)
	})
})

describe('a write shows up wherever the row is', () => {
	/** Rename is a form, reduced to the part that matters. */
	function Rename(props: { to: string }): React.ReactNode {
		const patch = useCall(RobotService.method.patch)

		return (
			<button
				data-testid="rename"
				onClick={() => {
					patch.call({ ref: { key: { case: 'id', value: id } }, alias: props.to }).catch(() => {})
				}}
			>
				{patch.state}
			</button>
		)
	}

	it('re-renders what was already drawing it, with nothing declared', async () => {
		render(
			<Provider app={app}>
				<Alias at="a" />
				<Rename to="renamed" />
			</Provider>,
		)

		await flush()
		expect(screen.getByTestId('a').textContent).toBe('arm-01')
		expect(screen.getByTestId('rename').textContent).toBe('idle')

		await act(async () => {
			fireEvent.click(screen.getByTestId('rename'))
		})
		await flush()

		expect(screen.getByTestId('rename').textContent).toBe('ok')

		// The list did not ask for this and was not told to invalidate. The
		// write's answer went into the store, and the list draws its rows from
		// there.
		expect(screen.getByTestId('a').textContent).toBe('renamed')
	})

	it('reads the lists again, because a set can change', async () => {
		render(
			<Provider app={app}>
				<Alias at="a" />
				<Rename to="renamed" />
			</Provider>,
		)
		await flush()
		expect(asked).toEqual(['List'])

		await act(async () => {
			fireEvent.click(screen.getByTestId('rename'))
		})
		await flush()

		// The write, and then the list -- which nothing joined up either. A
		// `Patch` can move a row across a filter, and only the server knows.
		expect(asked).toEqual(['List', 'Patch', 'List'])
	})

	it('says so when the write failed, and still throws', async () => {
		let caught: unknown

		function Failing(): React.ReactNode {
			const patch = useCall(RobotService.method.patch)

			return (
				<button
					data-testid="rename"
					onClick={() => {
						patch.call({ ref: { key: { case: 'id', value: id } }, alias: 'x' }).catch((err: unknown) => {
							caught = err
						})
					}}
				>
					{patch.state}
				</button>
			)
		}

		render(
			<Provider app={app}>
				<Failing />
			</Provider>,
		)

		refuse = true
		await act(async () => {
			fireEvent.click(screen.getByTestId('rename'))
		})
		await flush()

		expect(screen.getByTestId('rename').textContent).toBe('error')

		// Rendered *and* thrown. A submit handler that wants to stay on the
		// page catches it; one that does not is a write whose failure nobody
		// looked at, and that should be loud.
		expect(caught).toBeInstanceOf(Error)
	})
})

describe('useWrites draws what is waiting to be sent', () => {
	it('follows a write from kept to sent', async () => {
		function Waiting(): React.ReactNode {
			const ws = useWrites()

			return <span data-testid="waiting">{ws.filter((w) => w.state === 'waiting').length}</span>
		}

		render(
			<Provider app={app}>
				<Waiting />
			</Provider>,
		)
		expect(screen.getByTestId('waiting').textContent).toBe('0')

		// A transport that throws rather than answers is nobody there, so the
		// write is kept instead of failed.
		refuse = true
		await act(async () => {
			await app.queries.send(RobotService.method.patch, { ref: { key: { case: 'id', value: id } }, alias: 'kept' })
		})
		await flush()
		expect(screen.getByTestId('waiting').textContent).toBe('1')

		refuse = false
		await act(async () => {
			await app.queries.flush()
		})
		expect(screen.getByTestId('waiting').textContent).toBe('0')
		expect(app.store.row(Robot.typeName, id)?.['alias']).toBe('kept')
	})
})

describe('useAssetSrc', () => {
	// jsdom makes no `blob:` URL, so these are counted here: every one made
	// has to be revoked by the time the component is gone.
	let made: string[]
	let revoked: string[]
	beforeEach(() => {
		made = []
		revoked = []
		URL.createObjectURL = vi.fn(() => {
			const u = `blob:test/${made.length}`
			made.push(u)
			return u
		})
		URL.revokeObjectURL = vi.fn((u: string) => void revoked.push(u))
	})

	const file = (n: number, mediaType = 'image/png'): Asset => {
		const digest = `sha256:${String(n).repeat(64).slice(0, 64)}`
		return create(AssetSchema, { body: { case: 'ref', value: { digest, url: `/files/t/${digest}` } }, mediaType })
	}
	const urlOf = (a: Asset): string => (a.body.case === 'ref' ? a.body.value.url : '')

	/**
	 * held is a client whose downloads wait to be let go, by path, in any
	 * order -- a download is not stopped by its signal, so that one let go
	 * after its asset was replaced arrives as a slow network's would.
	 */
	function held(inPage: boolean, blobSrc = false) {
		const waiting = new Map<string, () => void>()
		const asked: string[] = []
		const baseUrl = inPage ? 'payday-sandbox:' : 'http://h'
		const files = new AssetClient({
			baseUrl,
			inPage,
			blobSrc,
			fetch: (url) => {
				asked.push(url)
				return new Promise<ResponseLike>((ok) =>
					waiting.set(url.slice(baseUrl.length), () =>
						ok({
							status: 200,
							statusText: 'OK',
							headers: { get: () => 'application/octet-stream' },
							text: async () => '',
							blob: async () => new Blob(['png']),
						}),
					),
				)
			},
		})
		const release = async (a: Asset) => {
			await act(async () => {
				waiting.get(urlOf(a))?.()
				await new Promise((ok) => setTimeout(ok, 0))
			})
		}
		return { files, asked, release }
	}

	/** shown is every URL the component rendered, in order. */
	let shown: (string | undefined)[]
	function Picture(props: { files: AssetClient; asset: Asset | undefined; blob?: boolean }): React.ReactNode {
		const src = useAssetSrc(props.files, props.asset, props.blob === undefined ? undefined : { blob: props.blob })
		shown.push(src)
		return <img data-testid="p" src={src} />
	}
	beforeEach(() => {
		shown = []
	})

	it('against a server is the file\'s URL, and downloads nothing', async () => {
		const { files, asked } = held(false)
		const a = file(1)
		render(
			<StrictMode>
				<Picture files={files} asset={a} />
			</StrictMode>,
		)
		await flush()

		expect(screen.getByTestId('p').getAttribute('src')).toBe(`http://h${urlOf(a)}`)
		expect(asked).toEqual([])
		expect(made).toEqual([])
	})

	it('under the sandbox is undefined until the bytes are here, then a blob: URL, revoked when it goes', async () => {
		const { files, release } = held(true)
		const a = file(1)
		const { unmount } = render(
			<StrictMode>
				<Picture files={files} asset={a} />
			</StrictMode>,
		)
		await flush()
		expect(screen.getByTestId('p').getAttribute('src')).toBeNull()

		await release(a)
		const url = screen.getByTestId('p').getAttribute('src')
		expect(url).toMatch(/^blob:test\//)
		// StrictMode's first run was stopped, so the one shown is the only one made.
		expect(made).toEqual([url])

		unmount()
		expect(revoked).toEqual([url])
	})

	it('never shows the URL of an asset since replaced, and revokes it', async () => {
		const { files, release } = held(true)
		const a = file(1)
		const b = file(2)
		const { rerender, unmount } = render(<Picture files={files} asset={a} />)
		await flush()
		rerender(<Picture files={files} asset={b} />)
		await flush()

		// The second arrives first; the first after it, still downloading
		// when it was replaced.
		await release(b)
		const bUrl = screen.getByTestId('p').getAttribute('src')
		expect(bUrl).toMatch(/^blob:/)
		await release(a)
		expect(screen.getByTestId('p').getAttribute('src')).toBe(bUrl)

		// And the other way round: a shown, then replaced by c.
		const c = file(3)
		rerender(<Picture files={files} asset={c} />)
		expect(screen.getByTestId('p').getAttribute('src')).toBeNull()
		expect(revoked).toContain(bUrl)
		await release(c)

		unmount()
		const ever = shown.filter((v) => v !== undefined)
		expect(new Set(ever).size).toBe(2)
		expect(made.filter((u) => !revoked.includes(u))).toEqual([])
	})

	it('does not download a file again for a row read again', async () => {
		const { files, asked, release } = held(true)
		const a = file(1)
		const { rerender } = render(<Picture files={files} asset={a} />)
		await flush()
		await release(a)
		rerender(<Picture files={files} asset={file(1)} />)
		await flush()

		expect(asked).toHaveLength(1)
		expect(screen.getByTestId('p').getAttribute('src')).toBe(made[0])
	})

	it('against a server is a blob: URL when it is asked for one', async () => {
		const { files, asked, release } = held(false)
		const a = file(1)
		render(<Picture files={files} asset={a} blob />)
		await flush()
		await release(a)

		expect(asked).toEqual([`http://h${urlOf(a)}`])
		expect(screen.getByTestId('p').getAttribute('src')).toMatch(/^blob:/)
	})

	it('against a server follows the client\'s blobSrc, unless it is told otherwise', async () => {
		const { files, asked, release } = held(false, true)
		const a = file(1)
		const { rerender } = render(<Picture files={files} asset={a} />)
		await flush()
		await release(a)
		expect(asked).toHaveLength(1)
		expect(screen.getByTestId('p').getAttribute('src')).toMatch(/^blob:/)

		rerender(<Picture files={files} asset={a} blob={false} />)
		await flush()
		expect(screen.getByTestId('p').getAttribute('src')).toBe(`http://h${urlOf(a)}`)
		expect(asked).toHaveLength(1)
	})
})
