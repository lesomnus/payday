/**
 * Every row of a `List`, read once; see [all].
 *
 *   for await (const robot of all(client.list, { filters: [] })) ...
 *
 * The page side of the Go package `page`, with its contract. It needs neither
 * a store nor React: what it takes is a client's method.
 *
 * @module
 */

import { Code, ConnectError, type CallOptions } from '@connectrpc/connect'

/** AllOpts is what every call of a walk is made with, and where it gives up. */
export interface AllOpts extends CallOptions {
	/**
	 * The most rows to answer with. One more is an error rather than the end,
	 * since a list cut short reads as the whole of one.
	 */
	readonly max?: number
}

/**
 * all walks every page of `list`, from the `after` the request starts at, and
 * keeps one page at a time.
 *
 *   const client = createClient(RobotService, transport)
 *   for await (const robot of all(client.list, { filters: [] }, { signal, max: 10_000 })) ...
 *
 * Nothing is asked before the loop starts, and the next page only once every
 * row of the one before was taken, so a `break` ends the calls as well. Each
 * loop over what this answers starts again from the request.
 *
 * An empty page that has a `next` is followed; only an empty `next` ends the
 * list. A `next` seen before is an error, as it would be followed for ever.
 * A failed call throws what it threw and is not made again, and an abort of
 * `signal` throws, between two rows too. `timeoutMs` is of each call.
 *
 * It is a read made once. Nothing it answered goes into a store and nothing
 * keeps it current: a page that draws a list wants a live query.
 */
export function all<Q extends { after?: string }, T>(
	list: (req: Q, opts?: CallOptions) => Promise<{ items: T[]; next: string }>,
	req?: Q,
	opts: AllOpts = {},
): AsyncIterable<T> {
	const { max = Infinity, ...call } = opts

	return {
		async *[Symbol.asyncIterator]() {
			const stopped = () => {
				if (call.signal?.aborted) throw ConnectError.from(call.signal.reason, Code.Canceled)
			}

			const at = { ...req, after: req?.after ?? '' } as Q & { after: string }
			const seen = new Set([at.after])
			for (let n = 0; ; ) {
				stopped()
				// A copy for each call: a transport may still hold the last one.
				const res = await list({ ...at }, call)
				for (const v of res.items) {
					stopped()
					if (++n > max) throw new Error(`page: the list has more than the ${max} rows asked for`)
					yield v
				}

				if (res.next === '') return
				if (seen.has(res.next)) throw new Error('page: repeated continuation token')
				seen.add(res.next)
				at.after = res.next
			}
		},
	}
}
