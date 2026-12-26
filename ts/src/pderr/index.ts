/**
 * A refusal, as a form can use it.
 *
 * The server puts the field path beside the message rather than inside it, in a
 * `google.rpc.BadRequest`; this is the other end of that. A page that had to
 * parse the message to find out which box to draw under would be making the
 * message a wire format nobody declared, and every rewording of it would break
 * a page.
 *
 * # The words are not for the person filling in the form
 *
 * payday does not carry a language, a tone, or a set of translations, and a
 * framework that starts writing sentences for end users has taken all three on.
 * So [Violation.why] is developer prose: what a UI matches on is the **code and
 * the field path**, and the sentence it shows is the app's, from a table the
 * app owns.
 *
 * That is why [violations] answers with paths and not with a rendered message,
 * and why [messages] takes the table rather than having one.
 *
 * # Why, when the code is not enough
 *
 * Some refusals of one code are answered differently -- a patch whose test did
 * not hold is read again and written again, a row another still names is not --
 * and those say which they are in a `google.rpc.ErrorInfo`: [reasonOf] reads
 * it, and [Reason] is the list. How long to wait before the same call is served
 * is beside it, and [retryAfter] reads that.
 *
 * @module
 */

import { ConnectError, Code } from '@connectrpc/connect'

import { BadRequestSchema, ErrorInfoSchema, RetryInfoSchema } from '../../gen/google/rpc/error_details_pb.js'

/** Violation is one field of a request that was not acceptable. */
export interface Violation {
	/**
	 * Where it was, as a path from the root of the request in the proto field
	 * names: `alias`, `slug.tenant.alias`, `items[2].alias`.
	 *
	 * Empty means the request as a whole -- two fields that are each fine and
	 * contradict each other have nowhere else to go.
	 */
	readonly field: string

	/** The rule that was broken, for whoever is reading the code. */
	readonly why: string
}

/**
 * violations answers with what an error says was wrong, and an empty list for
 * one that does not say.
 *
 * Empty is the whole of the answer a page needs for every refusal that was
 * never about a form: it has a message and a code, which is what it had before
 * any of this, and it renders whatever it renders for a refusal it cannot
 * place.
 */
export function violations(err: unknown): Violation[] {
	if (!(err instanceof ConnectError)) return []

	const vs: Violation[] = []
	for (const d of err.findDetails(BadRequestSchema)) {
		for (const f of d.fieldViolations) {
			vs.push({ field: f.field, why: f.description })
		}
	}

	return vs
}

/**
 * byField is [violations] keyed by the box to draw under.
 *
 * Several violations on one field are joined, because a form has one place to
 * put them and dropping the second would be dropping a rule the caller also
 * broke.
 */
export function byField(err: unknown): Map<string, string[]> {
	const vs = new Map<string, string[]>()
	for (const v of violations(err)) {
		const got = vs.get(v.field)
		if (got === undefined) vs.set(v.field, [v.why])
		else got.push(v.why)
	}

	return vs
}

/**
 * messages renders a refusal with **the app's** words.
 *
 * `say` is the app's table: it is given the field path and the developer prose,
 * and answers with what to show somebody -- or undefined, which falls back to
 * whatever `say` does with an unknown field.
 *
 * It exists so that the fallback is a thing the app decides rather than
 * developer prose leaking onto a page, which is what happens when a UI shows
 * `err.message` because the field was not in its table.
 */
export function messages(
	err: unknown,
	say: (field: string, why: string) => string,
): Map<string, string[]> {
	const vs = new Map<string, string[]>()
	for (const v of violations(err)) {
		const got = vs.get(v.field)
		const text = say(v.field, v.why)
		if (got === undefined) vs.set(v.field, [text])
		else got.push(text)
	}

	return vs
}

/**
 * isInvalid reports a refusal that is about the request rather than about the
 * caller, the row, or the server.
 *
 * It is the check a form makes before looking for violations: everything else
 * -- gone, not allowed, not reachable -- is a different thing to show and none
 * of it belongs under a box.
 */
export function isInvalid(err: unknown): boolean {
	return err instanceof ConnectError && err.code === Code.InvalidArgument
}

/** DOMAIN is the `domain` of every `google.rpc.ErrorInfo` payday answers with. */
export const DOMAIN = 'payday'

/**
 * Reason is why payday refused a call, where the code alone does not tell one
 * cause from another that is answered differently.
 *
 * A contract, as the message beside it is not: a reason keeps its spelling, its
 * meaning and its code. The table in `docs/guide/errors.md` says what to do
 * about each, and the server's list is `pderr.Reason` in Go.
 */
export const Reason = {
	/** `FailedPrecondition`: the row was written since it was read. Read it again. */
	PatchTestFailed: 'PATCH_TEST_FAILED',
	/** `FailedPrecondition`: another row still names the one to be erased. */
	RowInUse: 'ROW_IN_USE',
	/** `FailedPrecondition`: no file was uploaded under that digest. Upload it first. */
	FileNotUploaded: 'FILE_NOT_UPLOADED',
	/** `FailedPrecondition`: the deployment's file store takes no upload from a client. Asking again does not help; tell whoever runs the server. */
	NoDirectUpload: 'NO_DIRECT_UPLOAD',
	/** `FailedPrecondition`: the caller is in no tenant, and this is served in one. */
	NoTenant: 'NO_TENANT',
	/** `FailedPrecondition`: the caller may read more rows than a `List` that names none is narrowed by. */
	TooManyReadable: 'TOO_MANY_READABLE',
	/** `ResourceExhausted`: too many calls. The same one is served after [retryAfter]. */
	RateLimited: 'RATE_LIMITED',
	/** `ResourceExhausted`: a stream was ended because it did not keep up. Open it again. */
	FellBehind: 'FELL_BEHIND',
	/** `ResourceExhausted`: a message or an upload larger than the server takes. */
	TooLarge: 'TOO_LARGE',
	/** `InvalidArgument`: one call that counts as more than a caller may make at once. */
	CallTooCostly: 'CALL_TOO_COSTLY',
	/** `Unauthenticated`: a bearer token the server does not know, or no longer honours. */
	UnknownToken: 'UNKNOWN_TOKEN',
	/** `Unauthenticated`: a stream outlived the credential it was opened with. */
	CredentialExpired: 'CREDENTIAL_EXPIRED',
	/** `Unauthenticated`: the credential, or what it is allowed, changed under the call. Ask again. */
	CredentialChanged: 'CREDENTIAL_CHANGED',
	/** `Unimplemented`: this deployment publishes no changes. Do not ask again. */
	NoBroker: 'NO_BROKER',
	/** `Unimplemented`: the server writes through the method itself, and no caller may call it. */
	MethodClosed: 'METHOD_CLOSED',
} as const

export type Reason = (typeof Reason)[keyof typeof Reason]

/**
 * reasonOf is the reason payday refused for, and undefined for an error that
 * says none: one whose code is the whole answer, one with a reason of the
 * app's own domain, one that is no refusal at all.
 *
 * It may be one this page's version does not know, from a server that is
 * newer, so treat what is not in the list as you treat no reason.
 */
export function reasonOf(err: unknown): Reason | undefined {
	if (!(err instanceof ConnectError)) return undefined

	const v = err.findDetails(ErrorInfoSchema).find((v) => v.domain === DOMAIN)
	return v?.reason as Reason | undefined
}

/**
 * retryAfter is how long to wait, in milliseconds, before the same call is
 * made again, and undefined for a refusal that waiting does not answer.
 *
 * Rounded up: a call made a fraction of a millisecond early is refused again.
 */
export function retryAfter(err: unknown): number | undefined {
	if (!(err instanceof ConnectError)) return undefined

	const d = err.findDetails(RetryInfoSchema)[0]?.retryDelay
	if (d === undefined) return undefined

	return Math.max(0, Number(d.seconds) * 1000 + Math.ceil(d.nanos / 1e6))
}
