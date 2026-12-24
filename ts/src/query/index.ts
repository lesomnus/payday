/**
 * Reads that keep themselves up to date; see [Queries].
 *
 *   const queries = new Queries(store, transport, entities)
 *   const entry = queries.get(RobotService.method.list, { filters: [] })
 *
 * A framework binding is a few lines over this -- `subscribe` and a snapshot --
 * and `@lesomnus/payday/react` is that for React.
 *
 * @module
 */

export { IDENTITY_HEADER, MAX_REASON, Queries, REASON_HEADER, keyOf } from './query.js'
export type { CallOpts, Entry, QueriesOpts, QueryOpts, SendOpts, State, SubscribeOpts, Write } from './query.js'
