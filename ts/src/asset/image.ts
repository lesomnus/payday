/**
 * Choosing which of an editable image's files to show (payday#499).
 *
 * `payday.EditableImage` keeps the edited picture at several sizes, each with
 * the size its file actually is. A page draws one at a size of its own, and
 * wants the smallest file that is not blurred there: [pick] is that choice,
 * written once so that every page makes it the same way.
 *
 * ```tsx
 * const shown = pick(row.portrait, 96 * devicePixelRatio)
 * const src = useAssetSrc(files, shown?.file)
 * ```
 *
 * It reads sizes and nothing else: no file is fetched or measured, and the
 * file it answers is shown by [AssetClient.src] or [AssetClient.url] as any
 * other is.
 *
 * @module
 */

/**
 * Sized is a file of an editable image as much as [pick] reads of it: a
 * `payday.Image`, from `@lesomnus/payday/pdpb` or from an app's own generated
 * copy of it, or anything else with the two numbers.
 */
export interface Sized {
	readonly width: number
	readonly height: number
}

/**
 * pick is the file of `image` to draw at `width` × `height` **device**
 * pixels -- the CSS size times `devicePixelRatio`: the smallest variant at
 * least that large, and where none is, the largest.
 *
 * `image` is a `payday.EditableImage`, or its `variants`, or nothing: a row
 * whose field is unset answers `undefined`, as one with no variants does. The
 * answer is the variant itself, so its `file` goes to `src` or `url` as it is.
 *
 * `height` left out, or zero, asks for a width alone, which is what a page
 * that lays the image out by its width asks; given, a variant fits only if it
 * is at least that tall as well -- a frame of other proportions than the
 * image, drawn with `object-fit: cover`.
 *
 * The order of `variants` is not trusted: the field is written by whoever
 * wrote the row, and the schema says ascending by width without anything
 * holding a writer to it. Of two that are as small, or as large, the one with
 * the smaller height, or the larger, and then the first. A variant whose width
 * is zero says nothing of its size and is answered only when no variant says
 * one, as the first of them. A need that is not a number -- NaN -- is met by
 * none, and is answered the largest.
 */
export function pick<I extends Sized>(image: { readonly variants: readonly I[] } | readonly I[] | undefined, width: number, height = 0): I | undefined {
	const vs: readonly I[] = image === undefined ? [] : 'variants' in image ? image.variants : image

	let fit: I | undefined
	let largest: I | undefined
	for (const v of vs) {
		if (!(v.width > 0)) continue
		if (largest === undefined || v.width > largest.width || (v.width === largest.width && v.height > largest.height)) largest = v
		if (!(v.width >= width && v.height >= height)) continue
		if (fit === undefined || v.width < fit.width || (v.width === fit.width && v.height < fit.height)) fit = v
	}

	return fit ?? largest ?? vs[0]
}
