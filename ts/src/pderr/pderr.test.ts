import { create, toBinary } from '@bufbuild/protobuf'
import { Code, ConnectError } from '@connectrpc/connect'
import { describe, expect, it } from 'vitest'

import { BadRequestSchema, ErrorInfoSchema, RetryInfoSchema } from '../../gen/google/rpc/error_details_pb.js'
import { DOMAIN, Reason, reasonOf, retryAfter, violations } from './index.js'

/** wired is an error as a transport hands it over, off the wire: details as bytes. */
function wired(code: Code, ...details: ConstructorParameters<typeof ConnectError>[3] & object): ConnectError {
	const err = new ConnectError('no', code)
	err.details = details.map((d) => {
		if (!('desc' in d)) return d

		return { type: d.desc.typeName, value: toBinary(d.desc, create(d.desc, d.value)) }
	})

	return err
}

describe('reasonOf', () => {
	it('is what payday said, whatever else is beside it', () => {
		const err = wired(
			Code.FailedPrecondition,
			{ desc: BadRequestSchema, value: { fieldViolations: [{ field: 'ref.digest', description: 'nothing there' }] } },
			{ desc: ErrorInfoSchema, value: { domain: 'app.example', reason: 'NOT_YET' } },
			{ desc: ErrorInfoSchema, value: { domain: DOMAIN, reason: Reason.FileNotUploaded } },
		)

		expect(reasonOf(err)).toBe(Reason.FileNotUploaded)
		expect(violations(err)).toEqual([{ field: 'ref.digest', why: 'nothing there' }])
	})

	it('is nothing for an error that says none of payday\'s', () => {
		expect(reasonOf(undefined)).toBeUndefined()
		expect(reasonOf(new Error('no'))).toBeUndefined()
		expect(reasonOf(new ConnectError('no', Code.FailedPrecondition))).toBeUndefined()
		expect(
			reasonOf(wired(Code.FailedPrecondition, { desc: ErrorInfoSchema, value: { domain: 'app.example', reason: Reason.RowInUse } })),
		).toBeUndefined()
	})
})

describe('retryAfter', () => {
	it('is the wait in milliseconds, and never short of it', () => {
		const after = (seconds: bigint, nanos: number) =>
			wired(Code.ResourceExhausted, { desc: RetryInfoSchema, value: { retryDelay: { seconds, nanos } } })

		expect(retryAfter(after(2n, 500_000_000))).toBe(2500)
		expect(retryAfter(after(0n, 1))).toBe(1)
		expect(retryAfter(after(0n, 0))).toBe(0)
	})

	it('is nothing where waiting is not the answer', () => {
		expect(retryAfter(new Error('no'))).toBeUndefined()
		expect(retryAfter(wired(Code.ResourceExhausted, { desc: ErrorInfoSchema, value: { domain: DOMAIN, reason: Reason.FellBehind } }))).toBeUndefined()
	})
})
