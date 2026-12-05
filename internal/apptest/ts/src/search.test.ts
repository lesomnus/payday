/**
 * A search, as the page draws one, against the actual server.
 *
 * What is worth knowing is that the row in a hit's `Any` is one this page can
 * unpack and say -- its type, its name, its identifier -- and that the answer's
 * other two halves come through: what a fake answer would say is whatever this
 * file believes.
 */

import { create } from '@bufbuild/protobuf'
import { createGrpcTransport } from '@connectrpc/connect-node'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'

import { pdid } from '@lesomnus/payday'
import { SearchIncomplete_Reason, SearchResponseSchema } from '@lesomnus/payday/pdpb'

import { app } from './client.js'
import { search, searched } from './search.js'
import { start, type Server } from './testsrv.js'

let srv: Server
let transport: ReturnType<typeof createGrpcTransport>

beforeAll(async () => {
	srv = await start()
	transport = createGrpcTransport({
		baseUrl: `http://${srv.addr}`,
		interceptors: [
			(next) => (req) => {
				req.header.set('authorization', 'Plain @acme/admin')
				return next(req)
			},
		],
	})
}, 90_000)

afterAll(() => {
	srv?.stop()
})

describe('a search, as a page draws it', () => {
	it('says what each row is, what it is called and which it is', async () => {
		const c = app(transport)
		const tenant = await c.tenant.get({ ref: { key: { case: 'alias', value: 'acme' } } })
		const made = await c.robot.add({ tenant: { key: { case: 'id', value: tenant.id } }, alias: 'searched-arm' })

		const got = await search(transport, 'searched-arm')

		expect(got.found).toContainEqual({
			type: 'app.Robot',
			name: 'searched-arm',
			id: pdid.from(made.id).toString(),
		})

		// A search of every type, with no engine, reads none that has no List,
		// and says so.
		expect(got.incomplete).toContain('app.Machine: NO_LIST')
	})

	it('says a row matched past the last', () => {
		const got = searched(
			create(SearchResponseSchema, {
				more: true,
				incomplete: [{ type: 'app.Robot', reason: SearchIncomplete_Reason.UNFINISHED }],
			}),
		)

		expect(got).toEqual({ found: [], more: true, incomplete: ['app.Robot: UNFINISHED'] })
	})
})
