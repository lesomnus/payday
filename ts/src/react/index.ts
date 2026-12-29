/**
 * React over a payday store, which is deliberately this small.
 *
 * §10.4 of the design draws the line at the store rather than at a hook: what
 * is worth enforcing is normalizing, ordering two answers about one row and
 * applying a `Watch`, none of which is taste. A view framework is taste, and a
 * framework payday *required* would be the thing that makes full-stack
 * frameworks fail.
 *
 * So this is a binding and not a layer. The hooks over a store and its queries
 * are the ORM's, and what is payday's is a list read a page at a time
 * ([useList]) and a file ([useAssetSrc]). An app that wants another framework
 * leaves this entry unimported and gives up nothing the store does.
 *
 * `react` is an **optional** peer dependency. Importing this entry is what
 * makes it required, and nothing else in the package reaches for it.
 *
 * @module
 */

import { useEffect, useRef, useState } from 'react'

import type { DescMessage } from '@bufbuild/protobuf'
import { hooksOf, type App as Base, type Call as OrmCall } from '@protobuf-orm/runtime/react'

import type { Asset } from '../../gen/payday/asset_pb.js'
import type { AssetClient, AssetSrc } from '../asset/index.js'
import type { CallOpts, Queries } from '../query/index.js'
import type { Store } from '../store/index.js'

export { useList, type List } from './list.js'

// Declared rather than by putting `DOM` in `lib`; `sandbox/index.ts` says why.
declare const AbortController: { new (): { readonly signal: { readonly aborted: boolean; readonly reason?: unknown }; abort(): void } }

/** App is what a page reads through. */
export interface App extends Base<Queries> {
	readonly store: Store
}

/** Call is a write, and where it has got to; see `useCall`. */
export type Call<I extends DescMessage, O extends DescMessage> = OrmCall<I, O, CallOpts>

/**
 * The hooks of `@protobuf-orm/runtime/react`, typed by payday's [Queries]: so
 * `useCall(...).call` takes a `reason`, and `useWrites` says whose a write is.
 *
 * They are the same functions over the same context, and are not wrapped, so a
 * component written against the ORM's own hooks reads the app this `Provider`
 * gave. That holds while there is one copy of the runtime in a page, which is
 * the one this package brings.
 */
export const { Provider, useApp, useCall, useQuery, useRow, useWrites } = hooksOf<App>()

/**
 * useAssetSrc is a URL of `asset` for an `<img src>` or an `<a href>`: what
 * [AssetClient.src] answers, undefined while it is being made, and revoked
 * when the component goes or `asset` changes.
 *
 *   const src = useAssetSrc(files, row.portrait)
 *   return <img src={src} />
 *
 * Against a server that is the file's URL at once; under the sandbox, or for
 * a page whose download needs a header -- a client made with `blobSrc`, or
 * `{ blob: true }` here -- a `blob:` URL of the bytes once they are here. A URL is shown only for the `asset` it was
 * made of: one for an asset since replaced is revoked and never answered,
 * whichever finished first, and a download still on its way is stopped.
 *
 * A file that could not be had stays undefined, which an `<img>` shows as no
 * picture. A page that says why calls `files.src` itself.
 */
export function useAssetSrc(files: AssetClient, asset: Asset | undefined, opts?: { readonly blob?: boolean }): string | undefined {
	// Unsaid stays unsaid, so that the client's own `blobSrc` decides.
	const blob = opts?.blob
	// What the URL is of, said as a string: a row read again is a new message
	// of the same file, which must not download it again. An embedded file is
	// its bytes and has no name of its own, so it is the message itself. The
	// client is in it too: another client is another run, and the URL the
	// last one made is revoked by then.
	const key =
		asset === undefined
			? undefined
			: `${idOf(files)} ${blob} ${asset.mediaType} ${asset.body.case === 'ref' ? `ref ${asset.body.value.url} ${asset.body.value.digest}` : `object ${idOf(asset)}`}`

	const [made, setMade] = useState<{ readonly key: string; readonly url: string } | undefined>(undefined)

	// Held in a ref so that the effect runs for a change of `key` alone; the
	// asset of a key is the same file whichever message carries it.
	const latest = useRef(asset)
	latest.current = asset

	useEffect(() => {
		const a = latest.current
		if (key === undefined || a === undefined) return

		// Each run owns what it makes: a StrictMode remount and a change of
		// asset both end the run before, which revokes its URL or, still
		// downloading, stops it and revokes what arrives anyway.
		const ac = new AbortController()
		let got: AssetSrc | undefined
		let ended = false
		files.src(a, blob === undefined ? { signal: ac.signal } : { signal: ac.signal, blob }).then(
			(s) => {
				if (ended) return s.revoke()
				got = s
				setMade({ key, url: s.url })
			},
			() => {},
		)

		return () => {
			ended = true
			ac.abort()
			got?.revoke()
		}
	}, [files, key, blob])

	// Answered only for the key it was made of: between a change of asset and
	// the effect that follows it, the one before is revoked already.
	return made !== undefined && made.key === key ? made.url : undefined
}

/** ids are a number for an object, for a key made of one. */
const ids = new WeakMap<object, number>()
let nextId = 0
function idOf(o: object): number {
	let n = ids.get(o)
	if (n === undefined) {
		n = nextId++
		ids.set(o, n)
	}
	return n
}
