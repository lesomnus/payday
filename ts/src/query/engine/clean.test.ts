import { readFileSync, readdirSync } from 'node:fs'
import { describe, expect, it } from 'vitest'

// The engine is the ORM's and not payday's, and is to move out of this
// repository with the store it stands on. Anything of payday's it reached for
// would come along, or keep it here.

const dir = new URL('./', import.meta.url)
const files = readdirSync(dir).filter((v) => v.endsWith('.ts') && !v.endsWith('.test.ts'))

/** What the engine may import: itself, what moves with it, and what an app installs. */
const ALLOWED = [
	/^\.\/[a-z]+\.js$/,
	/^\.\.\/\.\.\/store\/(desc|disk|flat|store|writes)\.js$/,
	/^\.\.\/\.\.\/random\.js$/,
	/^\.\.\/\.\.\/\.\.\/gen\/google\/rpc\/error_details_pb\.js$/,
	/^@bufbuild\/protobuf$/,
	/^@connectrpc\/connect$/,
]

describe('the query engine', () => {
	it('is read here', () => {
		expect(files).toContain('queries.ts')
	})

	it.each(files)('%s knows nothing of payday', (name) => {
		const text = readFileSync(new URL(name, dir), 'utf8')
		expect(text).not.toMatch(/payday/i)

		const from = [...text.matchAll(/(?:from|import)\s*\(?\s*'([^']+)'/g)].map((v) => v[1]!)
		expect(from.filter((v) => !ALLOWED.some((a) => a.test(v)))).toEqual([])
	})
})
