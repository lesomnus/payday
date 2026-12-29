/**
 * What payday says on every call: whose store it is for, and why a write was
 * made; see [IDENTITY_HEADER] and [REASON_HEADER].
 *
 * @module
 */

import { Code, ConnectError, encodeBinaryHeader } from '@connectrpc/connect'

import type { Presence, Representation, Store } from '../store/index.js'
import type { CallContext } from './engine/context.js'
import type { SendOpts } from './query.js'

/**
 * IDENTITY_HEADER is what every call made here says its store's identity in,
 * and what `auth/authsession` reads it from (`authsession.IdentityHeader`).
 *
 * A server whose credential is not a session has nothing to compare it with
 * and reads nothing here; one that is serves the call only as a session that
 * identity names. See the note on the module.
 */
export const IDENTITY_HEADER = 'payday-identity'

/**
 * REASON_HEADER is what a write made here says why it is made in, when its
 * caller said: `access.ReasonKey` on the server, whose interceptor hands it to
 * the trail, so it is on every line the write leaves (`Audit.reason`).
 *
 * A `-bin` key, so it is any text a person writes, in any language: the value
 * is the text's UTF-8 in base64, as connect-es's `encodeBinaryHeader` makes it.
 */
export const REASON_HEADER = 'payday-reason-bin'

/**
 * MAX_REASON is how long a reason may be, in bytes of UTF-8: the server's
 * `access.MaxReason`, past which it refuses the call rather than keep part of
 * the sentence. Checked here as well, so that a write [Queries.send] keeps is
 * not one the server will refuse whatever happens -- see [reasonOf].
 */
export const MAX_REASON = 1024

/** Meta is what a kept write remembers beside its request; see [Queued.meta]. */
export interface Meta {
	/** The original represented person and cache; neither changes when the device changes operators. */
	readonly presence?: Presence
	readonly reader?: string

	/**
	 * Why it was made, as the caller said it, and absent when they said
	 * nothing. The trail is told what they said when they made it, whoever is
	 * there when it is sent.
	 */
	readonly reason?: string
}

/**
 * contextOf is the context of the calls made for one store, and for the person
 * a device represents when there is one.
 */
export function contextOf(store: Store, representation: Representation | undefined): CallContext<Meta, SendOpts> {
	return {
		meta(opts) {
			const reason = reasonOf(opts?.reason)
			if (representation === undefined && reason === undefined) return undefined

			return {
				...(representation ? { presence: representation.presence, reader: store.identity } : {}),
				...(reason === undefined ? {} : { reason }),
			}
		},

		headers(call) {
			const meta = 'meta' in call ? call.meta : undefined
			// The write says why it was made, and only the write. The read that
			// asks what became of it leaves no line for a reason to be kept on,
			// and the caller did not make it: the query layer did.
			const reason = call.kind === 'write' ? meta?.reason : undefined

			if (!representation) return saying({ [IDENTITY_HEADER]: store.identity }, reason)

			const at = 'at' in call ? call.at : undefined
			if (at !== undefined && (!meta?.presence || !meta.reader)) {
				throw new ConnectError('device write has no original presence', Code.DataLoss)
			}

			const presence = meta?.presence ?? representation.presence
			return saying(
				{
					[IDENTITY_HEADER]: representation.device.identity,
					'payday-presence': presence.reference,
					'payday-subject': presence.subject,
					...(at === undefined ? {} : { 'payday-recorded': new Date(at).toISOString() }),
				},
				reason,
			)
		},

		owns(meta) {
			const presence = representation?.presence
			return presence === undefined || (meta?.reader === store.identity &&
				meta.presence?.reference === presence.reference && meta.presence.subject === presence.subject)
		},
	}
}

/**
 * reasonOf is a reason as it is sent and kept: trimmed, undefined for one that
 * says nothing, and refused `InvalidArgument` for one the server would refuse.
 *
 * Refused here because the server refuses it whole -- a reason is kept whole
 * or the call does not happen -- and a write [Queries.send] kept with one would
 * be refused on every attempt, long after whoever wrote it could have said it
 * shorter. Cutting it to fit was the other way, and the server's own rule is
 * against it: a trail that keeps half a sentence says something nobody said.
 *
 * Trimmed by the language's `trim`, which is not quite Go's `TrimSpace` -- it
 * takes a byte-order mark and leaves U+0085. The server trims again, so what
 * it keeps is never longer than what was measured here, and a reason this
 * lets through is never one it refuses for its length.
 *
 * Not text is a lone surrogate, which `encodeBinaryHeader` -- `TextEncoder`
 * under it -- would send as U+FFFD: a sentence nobody wrote, with nothing to
 * say so. Walked here rather than asked of `isWellFormed`, which is ES2024
 * and newer than this package's floor, and the same walk counts the bytes.
 */
function reasonOf(v: string | undefined): string | undefined {
	const s = v?.trim()
	if (s === undefined || s === '') return undefined

	let n = 0
	for (let i = 0; i < s.length; i++) {
		const c = s.charCodeAt(i)
		if (c < 0x80) n += 1
		else if (c < 0x800) n += 2
		else if (c >= 0xd800 && c <= 0xdbff && i + 1 < s.length && s.charCodeAt(i + 1) >= 0xdc00 && s.charCodeAt(i + 1) <= 0xdfff) {
			n += 4
			i++
		} else if (c >= 0xd800 && c <= 0xdfff) {
			throw new ConnectError(
				`query: a reason is a sentence of text, and this one has half of a character at ${i} (a lone surrogate)`,
				Code.InvalidArgument,
			)
		} else n += 3
	}
	if (n > MAX_REASON) {
		throw new ConnectError(`query: a reason is ${n} bytes, and the server keeps ${MAX_REASON} at most`, Code.InvalidArgument)
	}

	return s
}

/** saying is `headers` with the reason a write says, when it says one; see [REASON_HEADER]. */
function saying(headers: Record<string, string>, reason: string | undefined): Record<string, string> {
	if (reason === undefined || reason === '') return headers

	return { ...headers, [REASON_HEADER]: encodeBinaryHeader(reason) }
}
