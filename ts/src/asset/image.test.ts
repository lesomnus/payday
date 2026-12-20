/**
 * Which variant of an editable image a page draws, against the generated
 * message and against plain numbers.
 */

import { create } from '@bufbuild/protobuf'
import { describe, expect, it } from 'vitest'

import { AssetSchema } from '../../gen/payday/asset_pb.js'
import { EditableImageSchema, ImageSchema, type Image } from '../../gen/payday/image_pb.js'
import { pick } from './index.js'

function image(width: number, height = width): Image {
	return create(ImageSchema, { file: create(AssetSchema, { name: `${width}x${height}` }), width, height })
}

describe('pick', () => {
	// Out of order on purpose: the field is the writer's, and nothing holds a
	// writer to the order the schema asks for.
	const vs = [image(512), image(128), image(1024)]
	const portrait = create(EditableImageSchema, { variants: vs })

	it.each([
		['smaller than the smallest', 64, vs[1]],
		['the size of one exactly', 128, vs[1]],
		['between two', 129, vs[0]],
		['the largest exactly', 1024, vs[2]],
		['larger than any', 4000, vs[2]],
		['nothing', 0, vs[1]],
		['less than nothing', -5, vs[1]],
		['not a number', Number.NaN, vs[2]],
	])('%s', (_, width, want) => {
		expect(pick(portrait, width)).toBe(want)
		expect(pick(vs, width)).toBe(want)
	})

	it('answers a file that composes with src and url', () => {
		expect(pick(portrait, 300)?.file?.name).toBe('512x512')
	})

	it('asks for the height too when it is given', () => {
		// A banner's proportions, drawn into a frame taller than they are.
		const banner = [image(1536, 512), image(768, 256), image(384, 128)]
		expect(pick(banner, 600)).toBe(banner[1])
		expect(pick(banner, 600, 300)).toBe(banner[0])
		expect(pick(banner, 600, 600), 'none tall enough: the largest').toBe(banner[0])
		expect(pick(banner, 0, 100)).toBe(banner[2])
	})

	it('chooses by the height, then the order, among equal widths', () => {
		const vs = [image(256, 300), image(256, 200), image(256, 200)]
		expect(pick(vs, 256)).toBe(vs[1])
		expect(pick(vs, 256, 250)).toBe(vs[0])
		expect(pick(vs, 1000)).toBe(vs[0])

		const same = [image(128), image(128)]
		expect(pick(same, 100)).toBe(same[0])
		expect(pick(same, 1000)).toBe(same[0])
	})

	it('answers a variant of no known size only when none has one', () => {
		const unknown = [image(0, 0), image(0, 0)]
		expect(pick([unknown[0], vs[1]], 0)).toBe(vs[1])
		expect(pick([unknown[0], vs[1]], 4000)).toBe(vs[1])
		expect(pick(unknown, 64)).toBe(unknown[0])
	})

	it('answers nothing for nothing', () => {
		expect(pick(undefined, 128)).toBeUndefined()
		expect(pick([], 128)).toBeUndefined()
		expect(pick(create(EditableImageSchema), 128)).toBeUndefined()
	})

	it('takes plain numbers', () => {
		const vs = [{ width: 200, height: 100, at: 'b' }, { width: 100, height: 50, at: 'a' }]
		expect(pick(vs, 150)?.at).toBe('b')
	})
})
