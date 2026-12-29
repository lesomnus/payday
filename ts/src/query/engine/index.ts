/**
 * The query engine: reads that keep themselves up to date, and writes that wait;
 * see [Queries].
 *
 * It knows the ORM's contract and gRPC, and nothing of who uses it. What is an
 * app's or a framework's own is given to it; see [QueriesOpts].
 *
 * @module
 */

export { Queries } from './queries.js'
export type { CallOpts, Entry, QueriesOpts, QueryOpts, State, SubscribeOpts, Write } from './queries.js'
export type { CallContext, Calling } from './context.js'
export { fateOf, retryAfter, unjudged } from './faults.js'
export type { Fate, Faults } from './faults.js'
export type { Change, LiveSource, LiveStream, Signal } from './live.js'
export { nameOf } from './queue.js'
export type { Keepable, WriteQueue } from './queue.js'
export { itemsOf, keyOf, messageOf } from './shape.js'
