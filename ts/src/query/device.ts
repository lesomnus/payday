/** The queue of a device's writes, which every person it represents shares. */

import type { Representation } from '../store/index.js'
import type { WriteQueue } from './engine/queue.js'

/**
 * deviceQueue is where a represented person's writes wait: with the device's,
 * whose lock is named for the device, since every person's page sends them all.
 */
export function deviceQueue({ device }: Representation): WriteQueue {
	return {
		writes: device.writes,
		lock: `payday-queue/${device.name}/writes`,
		subscribe: (cb) => device.subscribe(cb),
	}
}
