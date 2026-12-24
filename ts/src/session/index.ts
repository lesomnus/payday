/**
 * What a page signed in by a session cookie notices, and when it lets go.
 *
 * The cookie is every tab's: whoever signed in last, in any tab, is who every
 * page of the origin sends as. The query layer says which store each call is
 * for and the server refuses a call the cookie is not that store's session
 * for, so a page left holding one person's store never reads the next person's
 * rows into it. What is left to the page is noticing, and [caller] is that:
 *
 *   - A call refused `Unauthenticated` may be a session that ended, or one
 *     that is somebody else's now. The page asks again who is signed in, and
 *     lets go of its store if that is not the store's caller -- without
 *     forgetting it: a session that idled out is the same person once they
 *     sign in again, the same store, and what they wrote offline goes then.
 *   - Signing out, in any tab, is said to every other on a `BroadcastChannel`.
 *
 * What a page does next is its own: the form, going to an issuer or not, what
 * is drawn meanwhile. `docs/guide/signing-in.md` has it in a page.
 *
 * @module
 */

import { Code, ConnectError, type Interceptor } from '@connectrpc/connect'

// The little of a page this needs, declared because this package compiles
// with no `DOM`.
declare const BroadcastChannel: new (name: string) => {
	onmessage: ((e: { readonly data: unknown }) => void) | null
	postMessage(v: unknown): void
}

/** Held is the store a page is drawing, as [Caller.hold] answers it. */
export interface Held {
	/** The store's caller, as `GET /session` names it. */
	readonly identity: string

	/**
	 * out is a sign-out, called once the server has ended the session: every
	 * other tab is told, and this page lets go, forgetting.
	 */
	out(): void
}

/** Caller is one page's hold on whose store it draws. */
export interface Caller {
	/**
	 * What the page's transport is built with. A call refused
	 * `Unauthenticated` asks who is signed in now, and is still refused.
	 *
	 * It sees the refusal of a call and not one that ends a stream already
	 * open. The query layer reads again when its stream ends so, and that read
	 * is a call; a stream an app opens itself is the app's to follow with one.
	 */
	readonly interceptor: Interceptor

	/**
	 * hold says the page draws `identity`'s store from now on, and `leave` is
	 * how it lets go: the store is not this session's any more. Called with
	 * true, its person signed out, and what it holds is to be forgotten first;
	 * with false, it is only to be closed. Then the page asks again who is
	 * signed in. It is called once at most, however many calls are refused.
	 *
	 * A tab told of a sign-out gets true when it was drawing that same
	 * identity. A page that would rather only the tab that signed out forgets
	 * keeps that in its `leave`.
	 */
	hold(identity: string, leave: (forget: boolean) => void): Held

	/** drop says the page draws nobody's store, which a sign-in form is. */
	drop(): void
}

/**
 * caller watches whose session the browser holds, for one page.
 *
 *     const c = caller('acme', which)
 *     const transport = createConnectTransport({ baseUrl, fetch: send, interceptors: [c.interceptor] })
 *
 *     const { out } = c.hold(session.identity, (forget) => void close(forget).then(boot))
 *
 * `name` is what the pages that share a sign-out have in common: they talk on
 * the channel `<name>/signed-out`. Make one caller for the life of the page;
 * the channel stays open as long.
 *
 * `which` asks the server which session the browser holds -- `GET /session` --
 * and answers null for none. One that fails says nothing of the session, so
 * the page keeps its store.
 */
export function caller(name: string, which: () => Promise<{ readonly identity: string } | null>): Caller {
	interface Drawn {
		readonly identity: string
		readonly leave: (forget: boolean) => void
		asking: boolean
	}
	let drawn: Drawn | undefined

	const signedOut = new BroadcastChannel(`${name}/signed-out`)
	signedOut.onmessage = (e) => drawn?.leave(e.data === drawn.identity)

	// One question at a time for a store. Refusals come in bunches, every query
	// a screen draws; and where the question is itself a call through this
	// interceptor, a server refusing everything would be asked again by the
	// refusal of each answer. Kept on the store rather than on the caller, so
	// that a question still out about the last one does not swallow the first
	// refusal of the next.
	const lost = (): void => {
		const at = drawn
		if (at === undefined || at.asking) return
		at.asking = true

		void which()
			.then(
				// The same caller still, and it was refused for something else:
				// starting the page again would only lose what is on it.
				(now) => {
					if (now?.identity !== at.identity) at.leave(false)
				},
				() => {},
			)
			.finally(() => {
				at.asking = false
			})
	}

	return {
		interceptor: (next) => async (req) => {
			try {
				return await next(req)
			} catch (err) {
				if (ConnectError.from(err).code === Code.Unauthenticated) lost()
				throw err
			}
		},

		hold(identity, leave) {
			let left = false
			const at: Drawn = {
				identity,
				asking: false,
				leave: (forget) => {
					if (left) return
					left = true

					if (drawn === at) drawn = undefined
					leave(forget)
				},
			}
			drawn = at

			return {
				identity,
				out: () => {
					signedOut.postMessage(identity)
					at.leave(true)
				},
			}
		},

		drop() {
			drawn = undefined
		},
	}
}
