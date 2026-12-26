import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { signInMark } from './index.js'

type Heard = (e: { key: string | null; newValue: string | null }) => void

const kept = new Map<string, string>()
const listeners = new Set<Heard>()

beforeEach(() => {
	kept.clear()
	listeners.clear()
	vi.stubGlobal('localStorage', {
		getItem: (k: string) => kept.get(k) ?? null,
		setItem: (k: string, v: string) => void kept.set(k, v),
		removeItem: (k: string) => void kept.delete(k),
	})
	vi.stubGlobal('addEventListener', (_: string, f: Heard) => void listeners.add(f))
	vi.stubGlobal('removeEventListener', (_: string, f: Heard) => void listeners.delete(f))
})
afterEach(() => { vi.unstubAllGlobals() })

const said = (key: string | null, newValue: string | null) => { for (const f of listeners) f({ key, newValue }) }

describe('signInMark', () => {
	it('is leave to go to the issuer once, until a page has a session again', () => {
		const m = signInMark('acme')
		expect(m.take()).toBe(false)

		m.set()
		expect(m.take()).toBe(true)
		expect(m.take()).toBe(false)
	})

	it('is gone after a sign-out, and is one app own', () => {
		const m = signInMark('acme')
		m.set()
		expect(signInMark('other').take()).toBe(false)

		m.forget()
		expect(m.take()).toBe(false)
	})

	it('hears another tab sign in, and nothing else, until it is told to stop', () => {
		const f = vi.fn()
		const stop = signInMark('acme').elsewhere(f)

		said('acme.signed-in', null)
		said('other.signed-in', '1')
		said(null, null)
		expect(f).not.toHaveBeenCalled()

		said('acme.signed-in', '1')
		expect(f).toHaveBeenCalledTimes(1)

		stop()
		said('acme.signed-in', '1')
		expect(f).toHaveBeenCalledTimes(1)
	})

	it('is never signed in where storage is refused', () => {
		// As a browser refuses it: the property itself throws.
		vi.unstubAllGlobals()
		const was = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
		Object.defineProperty(globalThis, 'localStorage', { configurable: true, get() { throw new Error('denied') } })
		try {
			const m = signInMark('acme')
			m.set()
			m.forget()
			expect(m.take()).toBe(false)
		} finally {
			if (was === undefined) delete (globalThis as Record<string, unknown>)['localStorage']
			else Object.defineProperty(globalThis, 'localStorage', was)
		}
	})
})
