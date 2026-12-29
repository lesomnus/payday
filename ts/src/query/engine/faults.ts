/**
 * What a failed call means to the engine: whether to ask again, and when.
 *
 * What is here reads gRPC's codes and `google.rpc.RetryInfo`, so it holds of any
 * server. One that says more -- in a detail of its own -- is read by a [Faults]
 * of its own, over these.
 *
 * @module
 */

import { create, toBinary } from '@bufbuild/protobuf'
import { Code, ConnectError } from '@connectrpc/connect'

import { RetryInfoSchema } from '../../../gen/google/rpc/error_details_pb.js'
import type { Refusal } from '../../store/disk.js'

/**
 * Fate is what a watched query does once nothing keeps it current:
 *
 *   - `wait`: it asks again after a while, and longer after each time.
 *   - `now`: the stream lost its place and not its server, so it is opened again
 *     at once, and once only until one has lasted; after that it is a `wait`.
 *   - `signin`: not asked again on a timer, and asked again once there is
 *     another credential.
 *   - `refused`: asking again with the same words changes nothing.
 *   - `absent`: this deployment publishes nothing, so the query is not one that
 *     lost its stream but one that has none.
 */
export type Fate = 'wait' | 'now' | 'signin' | 'refused' | 'absent'

/**
 * Faults is how the errors of one server are read. Each one left out is the
 * function of that name here ([fateOf] for `fate`), and those do not ask the
 * ones that were given: [unjudged] reads the delay with [retryAfter].
 */
export interface Faults {
	/** How long the server said to wait, in milliseconds, and undefined when it did not. */
	retryAfter(err: unknown): number | undefined

	/** Whether a write that failed with this was not judged, so that it is kept and sent again. */
	unjudged(err: unknown): boolean

	/** What a watched query does about it; `undefined` is a stream the server closed without an error. */
	fate(err: unknown): Fate
}

/** comesBack is whether a query of this fate asks again by itself. */
export function comesBack(v: Fate): boolean {
	return v === 'wait' || v === 'now'
}

/**
 * retryAfter is how long to wait, in milliseconds, before the same call is
 * made again, and undefined for a refusal that waiting does not answer.
 *
 * Rounded up: a call made a fraction of a millisecond early is refused again.
 */
export function retryAfter(err: unknown): number | undefined {
	if (!(err instanceof ConnectError)) return undefined

	const d = err.findDetails(RetryInfoSchema)[0]?.retryDelay
	if (d === undefined) return undefined

	return Math.max(0, Number(d.seconds) * 1000 + Math.ceil(d.nanos / 1e6))
}

/**
 * unjudged is whether a failed call is one the server did not judge the write
 * by -- the only kind worth sending again.
 *
 * Unanswered, mostly. `Unavailable` is a proxy or the transport saying so.
 * `Canceled` and `DeadlineExceeded` are this side giving up, which says nothing
 * about whether the server got it. `Unknown` with a cause is a `fetch` that
 * failed, which is how connect-web reports a page with no network: the
 * `TypeError` wrapped in a ConnectError with no code of its own. And something
 * that is not a ConnectError at all is a transport that broke before it could
 * say anything.
 *
 * And `Unauthenticated`, which the server did say -- about the credential, and
 * not about the write. There was none, it had ended, or it was not the one this
 * store is for. A session that idles out while a page is offline is the case a
 * queue exists for, and the write is the same write once its caller signs in
 * again; refused now, it would be a count taken in a basement lost to a
 * timeout.
 *
 * And a refusal that says how long to wait (`google.rpc.RetryInfo`), which is
 * about how many calls there were and not about this one: a queue sent all at
 * once, when the network is back, is what meets a rate limit. The delay is what
 * tells it from the refusals of the same code that no wait answers -- a write
 * larger than the server takes stays refused.
 *
 * Anything else, the server said -- and saying it again changes nothing.
 */
export function unjudged(err: unknown): boolean {
	if (!(err instanceof ConnectError)) return true
	if (retryAfter(err) !== undefined) return true

	switch (err.code) {
		case Code.Unavailable:
		case Code.Canceled:
		case Code.DeadlineExceeded:
		case Code.Unauthenticated:
			return true
		case Code.Unknown:
			return err.cause !== undefined && !(err.cause instanceof ConnectError)
		default:
			return false
	}
}

/**
 * fateOf is what a watched query does about the way its stream ended, or about
 * a read of it that failed.
 *
 * A status the request itself caused is not fixed by asking again with the same
 * words, and everything else is about the server or the way to it, which come
 * back. A stream that ended with no error is the server closing it, and comes
 * back.
 *
 * Never `now`: which stream lost its place and not its server is told by
 * something beside the code, and that is the server's own.
 */
export function fateOf(err: unknown): Fate {
	if (!(err instanceof ConnectError)) return 'wait'

	switch (err.code) {
		case Code.Unauthenticated:
			return 'signin'
		case Code.Unimplemented:
			return 'absent'
		case Code.InvalidArgument:
		case Code.NotFound:
		case Code.PermissionDenied:
		case Code.FailedPrecondition:
			return 'refused'
		default:
			return 'wait'
	}
}

/** refusalOf is a refusal in the shape a mirror holds. */
export function refusalOf(err: ConnectError): Refusal {
	return {
		code: err.code,
		message: err.rawMessage,
		details: err.details.map((d) => {
			if (!('desc' in d)) return { type: d.type, value: d.value }

			return { type: d.desc.typeName, value: toBinary(d.desc, create(d.desc, d.value)) }
		}),
	}
}

/** errorOf is a kept refusal as the error a call would have thrown. */
export function errorOf(v: Refusal): ConnectError {
	const err = new ConnectError(v.message, v.code)
	err.details = v.details.map((d) => ({ type: d.type, value: d.value }))

	return err
}
