/** The queue of a device's writes, which every person it represents shares. */

import type { WriteQueue } from '@protobuf-orm/runtime/query'

import type { Meta } from '../store/meta.js'
import type { Representation } from '../store/index.js'
import { PREFIX } from '../store/store.js'

/**
 * deviceQueue is where a represented person's writes wait: with the device's,
 * whose lock is named for the device, since every person's page sends them all.
 */
export function deviceQueue({ device }: Representation): WriteQueue<Meta> {
	return {
		writes: device.writes,
		lock: `${PREFIX}-queue/${device.name}/writes`,
		subscribe: (cb) => device.subscribe(cb),
	}
}
