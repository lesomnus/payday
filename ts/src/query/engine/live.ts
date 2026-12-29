/**
 * What pushes changes, for the engine to keep an answer current by.
 *
 * The engine owns the life of a stream: when it is opened, when it counts as
 * working, what is done when it ends. What it does not know is which queries a
 * server can push for, how that is asked, and what an item of it looks like;
 * that is a [LiveSource]. With none, a query is as current as its last read.
 *
 * @module
 */

import type { DescMethod, Message } from '@bufbuild/protobuf'
import type { Transport } from '@connectrpc/connect'

/** Signal is an `AbortSignal`, by the one thing the engine reads of it, since `DOM` is not in `lib` here. */
export type Signal = { readonly aborted: boolean }

/** Change is one row as it is now, whole, or with no value one that is gone. */
export interface Change {
	readonly typeName: string
	readonly id: Uint8Array
	readonly value?: Message | undefined
}

/** LiveSource says how one query is kept current. */
export interface LiveSource {
	/**
	 * The stream for a query, or undefined for one nothing keeps current.
	 *
	 * `insist` is [QueryOpts.watch] set to `true`: the page asks for a stream
	 * where this would have judged that the server gives none.
	 *
	 * Asked when a stream is to be opened, and also only to know whether there
	 * is one, so it is cheap and opens nothing.
	 */
	source(query: { readonly method: DescMethod; readonly input: Message; readonly insist: boolean }): LiveStream | undefined
}

/** LiveStream is one query's stream, not open yet. */
export interface LiveStream {
	/**
	 * Open it, and answer with what changed, a batch at a time.
	 *
	 * The engine relies on three things:
	 *
	 *   - It begins with what the rows are **now**. The read before it answered a
	 *     moment ago, and a change between the two would otherwise be lost until
	 *     the next one happens to correct it.
	 *   - A change is the whole row and never a delta, so one that is sent twice,
	 *     or that the store already has, changes nothing.
	 *   - Ending, with an error or without, means changes may have been missed:
	 *     the engine reads the query again and opens another. So an error that
	 *     ends it is thrown, for [Faults.fate] to read.
	 *
	 * A batch may be empty; it still says that the stream works. `onOpen` is
	 * called once the server has answered, before there is anything to say.
	 */
	open(on: {
		readonly signal: Signal
		readonly transport: Transport
		readonly headers: Record<string, string>
		onOpen(): void
	}): AsyncIterable<readonly Change[]>
}
