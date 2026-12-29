/** What a kept write remembers beside its request. */

import type { Presence } from './device.js'

/**
 * Meta is said again on every attempt to send the write, by this page or a later
 * one; see `query/context.ts`, which makes it and reads it.
 */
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
