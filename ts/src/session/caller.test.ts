import { Code, ConnectError, type Interceptor } from '@connectrpc/connect'
import { describe, expect, it, vi } from 'vitest'
import { caller, type Caller } from './index.js'

declare function setTimeout(f: () => void, ms: number): unknown

type Session = { identity: string } | null

/** Every test is a page of its own name, on Node's own BroadcastChannel. */
let n = 0
const page = () => `caller-test-${n++}`

const settled = () => new Promise<void>((resolve) => setTimeout(resolve, 20))

/** One call through the caller's interceptor, refused with `code` or answered. */
async function call(c: Caller, code?: Code): Promise<unknown> {
	const refusal = new ConnectError('refused', code)
	const next = async () => {
		if (code !== undefined) throw refusal
		return 'answered'
	}
	const run = (c.interceptor as (next: unknown) => ReturnType<Interceptor>)(next)

	return (run({} as never) as Promise<unknown>).catch((err: unknown) => {
		expect(err).toBe(refusal)
		return 'refused'
	})
}

/** A `which` that answers when it is told to. */
function asked() {
	const answers: ((v: Session) => void)[] = []
	const which = vi.fn(() => new Promise<Session>((resolve) => { answers.push(resolve) }))

	return { which, answer: (v: Session, i = 0) => answers[i]?.(v) }
}

describe('a call refused for its session', () => {
	it('lets go of the store when the session is somebody else, or nobody', async () => {
		for (const now of [{ identity: 'b' }, null]) {
			const c = caller(page(), async () => now)
			const leave = vi.fn()
			c.hold('a', leave)

			expect(await call(c, Code.Unauthenticated)).toBe('refused')
			await settled()
			expect(leave.mock.calls).toEqual([[false]])
		}
	})

	it('keeps the store when the session is still its own, or cannot be asked', async () => {
		for (const which of [async () => ({ identity: 'a' }), async () => { throw new Error('unreachable') }]) {
			const c = caller(page(), which)
			const leave = vi.fn()
			c.hold('a', leave)

			await call(c, Code.Unauthenticated)
			await settled()
			expect(leave).not.toHaveBeenCalled()
		}
	})

	it('asks nothing of a call refused for something else, answered, or made with no store', async () => {
		const which = vi.fn(async () => null)
		const c = caller(page(), which)
		await call(c, Code.Unauthenticated)

		c.hold('a', () => {})
		await call(c, Code.PermissionDenied)
		expect(await call(c)).toBe('answered')

		c.drop()
		await call(c, Code.Unauthenticated)
		expect(which).not.toHaveBeenCalled()
	})

	it('asks once for several refused together, and again for one refused later', async () => {
		const q = asked()
		const c = caller(page(), q.which)
		c.hold('a', () => {})

		await Promise.all([call(c, Code.Unauthenticated), call(c, Code.Unauthenticated), call(c, Code.Unauthenticated)])
		expect(q.which).toHaveBeenCalledTimes(1)

		q.answer({ identity: 'a' })
		await settled()
		await call(c, Code.Unauthenticated)
		expect(q.which).toHaveBeenCalledTimes(2)
	})

	it('does not loop where the question is refused through the same transport', async () => {
		const which = vi.fn(async (): Promise<Session> => {
			await call(c, Code.Unauthenticated)
			throw new Error('refused')
		})
		const c: Caller = caller(page(), which)
		c.hold('a', () => {})

		await call(c, Code.Unauthenticated)
		await settled()
		expect(which).toHaveBeenCalledTimes(1)
	})

	it('answers for the store that was asked about, and not the one held since', async () => {
		const q = asked()
		const c = caller(page(), q.which)
		const [first, second] = [vi.fn(), vi.fn()]

		c.hold('a', first)
		await call(c, Code.Unauthenticated)
		c.hold('b', second)

		// Its own question, though the first is still out.
		await call(c, Code.Unauthenticated)
		expect(q.which).toHaveBeenCalledTimes(2)

		q.answer({ identity: 'b' }, 0)
		q.answer({ identity: 'b' }, 1)
		await settled()
		expect(first.mock.calls).toEqual([[false]])
		expect(second).not.toHaveBeenCalled()

		// And the first having left did not take the second's hold with it.
		await call(c, Code.Unauthenticated)
		expect(q.which).toHaveBeenCalledTimes(3)
	})
})

describe('a sign-out', () => {
	it('forgets here, and in every tab that held the same store', async () => {
		const name = page()
		const [here, same, other, elsewhere] = [vi.fn(), vi.fn(), vi.fn(), vi.fn()]
		const held = caller(name, async () => null).hold('a', here)
		caller(name, async () => null).hold('a', same)
		caller(name, async () => null).hold('b', other)
		caller(page(), async () => null).hold('a', elsewhere)

		expect(held.identity).toBe('a')
		held.out()
		expect(here.mock.calls).toEqual([[true]])

		await vi.waitFor(() => {
			expect(same.mock.calls).toEqual([[true]])
			// Its session ended too, since the cookie is every tab's; what it
			// holds is somebody else's.
			expect(other.mock.calls).toEqual([[false]])
		})
		expect(elsewhere).not.toHaveBeenCalled()
	})

	it('lets go once, whatever else is refused or said', async () => {
		const c = caller(page(), async () => null)
		const leave = vi.fn()
		const held = c.hold('a', leave)

		held.out()
		held.out()
		await call(c, Code.Unauthenticated)
		await settled()
		expect(leave.mock.calls).toEqual([[true]])
	})

	it('is nothing to a tab that draws nobody', async () => {
		const name = page()
		const form = caller(name, async () => null)
		const leave = vi.fn()
		form.hold('a', leave)
		form.drop()

		caller(name, async () => null).hold('a', () => {}).out()
		await settled()
		expect(leave).not.toHaveBeenCalled()
	})
})
