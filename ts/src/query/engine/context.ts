/**
 * Who is calling, and what a kept write remembers of it.
 *
 * The engine makes calls and keeps writes, and knows neither who for nor why.
 * An app whose server is told either says so here; one whose transport carries
 * all there is to say needs none of this.
 *
 * @module
 */

/** Calling is the call that is about to be made, for [CallContext.headers]. */
export type Calling<M> =
	/** A read, or the stream that keeps one current. */
	| { readonly kind: 'read' | 'watch' }
	/** A write, with when it was made if it was kept: then it may be sent long after, and more than once. */
	| { readonly kind: 'write'; readonly meta: M | undefined; readonly at?: number }
	/**
	 * The read that asks what became of a kept write whose answer was lost.
	 *
	 * Not a `read`, since it is about somebody's write and is asked as whoever
	 * made it; and not a `write`, since it changes nothing and its caller did
	 * not make it, so what a write says of itself has no place on it.
	 */
	| { readonly kind: 'probe'; readonly meta: M | undefined; readonly at: number }

/**
 * CallContext is what an app says on every call made for it.
 *
 * `O` is what a caller may say of a write, beside what the engine takes itself
 * ([CallOpts]), and `M` what is kept of it: the engine carries both and reads
 * neither.
 */
export interface CallContext<M = undefined, O = unknown> {
	/**
	 * What a write made now is to remember, from what its caller said.
	 *
	 * Asked before anything is sent or kept, so it is also where a caller is
	 * refused: what it throws, the write is rejected with. What it answers is
	 * kept with a write that waits ([Queued.meta]), so it has to survive a
	 * structured clone; `undefined` keeps nothing.
	 */
	meta(opts: O | undefined): M | undefined

	/**
	 * The headers of one call.
	 *
	 * A kept write is read back from a disk, maybe one another version wrote,
	 * so what it remembers may not be enough to send it by. A `ConnectError`
	 * thrown for one refuses that write, as the server's would, and the writes
	 * behind it go on.
	 */
	headers(call: Calling<M>): Record<string, string>

	/**
	 * Whether a kept write is this caller's, for a queue that several share:
	 * every write there is sent, and only one's own are shown and have their
	 * answers put in the store. Left out, they all are.
	 */
	owns?(meta: M | undefined): boolean
}
