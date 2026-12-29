/** How the query engine reads a payday server's refusals. */

import { fateOf, retryAfter, unjudged, type Faults } from '@protobuf-orm/runtime/faults'

import { Reason, reasonOf } from '../pderr/index.js'

/**
 * faults is the engine's own reading, and one thing more: a stream payday ended
 * because it did not keep up is opened again at once.
 *
 * The engine's is `worthRetrying` of `pdcmd/verb.go`, and the waits it goes by
 * are `watch --retry`'s there, so a page and a terminal come back to a restarted
 * server alike. Two are told apart that a command does not have to, since it
 * exits: `signin` and `absent`; see [Fate]. A `signin` that a read met is also
 * what tells the page: `session.tsx` asks who is signed in when a call is refused
 * so.
 */
export const faults: Faults = {
	retryAfter,
	unjudged,
	fate(err) {
		const v = fateOf(err)

		return v === 'wait' && reasonOf(err) === Reason.FellBehind ? 'now' : v
	},
}
