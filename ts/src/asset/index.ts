/**
 * A page's files: upload one, download one, and the small one written inside
 * the call.
 *
 * ```ts
 * const files = new AssetClient({ baseUrl: ADDR, fetch: send, headers: () => ({ authorization }) })
 *
 * const manual = await files.upload(input.files[0])          // its digest, its name, its type
 * await robots.patch({ ref, manual })                           // the row claims it
 * const blob = await files.download(row.manual)                 // the bytes, typed by the row
 * img.src = URL.createObjectURL(blob)
 * ```
 *
 * The bytes go over HTTP and never through a call -- the server's `asset`
 * package says why -- so what a write carries is the digest an upload
 * answered, and what a read answers is the URL the server wrote. This is the
 * HTTP half, so that a page does not write `fetch` against `/assets/` itself.
 *
 * # It is handed what the transport is handed
 *
 * The server's address, the `fetch` and the headers -- the same three the page
 * gives its Connect transport, given again. A transport says none of them back
 * (Connect keeps both inside it), and which credential a page sends, and how,
 * is the page's: a token in a header, or a cookie its `fetch` includes. One
 * place deciding that for both is the page.
 *
 * # A refusal is a ConnectError
 *
 * The server answers a refusal of a file as it answers a refused call --
 * Connect's JSON of the status, at the HTTP status of the code -- and this
 * reads it back into the same error: `err.code` is the code, and
 * `@lesomnus/payday/pderr` reads its field violations. Every other failure is
 * one too, of the code a call would have failed with: a page in front that
 * answered no JSON is the code its HTTP status means, a network that is not
 * there is `unavailable`, and an abort is `canceled`.
 *
 * # Under the sandbox
 *
 * The server in the page has no HTTP to upload to or download from (payday#410,
 * Q16). A file is written there inside the call ([embed]), and the row then
 * answers a `ref` whose URL nothing in the page serves -- so a client made with
 * no `baseUrl` refuses an upload and the download of a `ref` with a
 * ConnectError that says so, rather than a `fetch` failing at a relative URL.
 *
 * It imports neither the query layer nor the sandbox, and needs no DOM in the
 * compiler's `lib`: the little of a browser it uses is declared below.
 *
 * @module
 */

import { create, fromJson, type JsonValue } from '@bufbuild/protobuf'
import { base64Decode } from '@bufbuild/protobuf/wire'
import { Code, ConnectError } from '@connectrpc/connect'

import { AssetSchema, type Asset } from '../../gen/payday/asset_pb.js'
import { from } from '../pdid/index.js'

// The whole of what this module needs from a browser, declared rather than by
// putting `DOM` in `lib`: Node and a worker have them too. See
// `store/idb.ts` for the same reasoning.

/** BlobLike is a `Blob`, a `File`, or anything else with bytes and a type. */
export interface BlobLike {
	readonly size: number
	readonly type: string
	arrayBuffer(): Promise<ArrayBuffer>
	slice(start?: number, end?: number, contentType?: string): BlobLike
}

/**
 * PlatformBlob is what a download answers: the platform's own `Blob` where the
 * compiler knows one -- a page's `DOM`, Node's types -- so that a page hands
 * it to `URL.createObjectURL` as it is; and [BlobLike] where it knows none,
 * which is this package's own compilation.
 *
 * Read off `globalThis` where it is used rather than here, which is what a
 * declaration file lets it be: the answer is the compiler's that reads it.
 */
export type PlatformBlob = typeof globalThis extends { Blob: { prototype: infer B } } ? B : BlobLike

/** SignalLike is an `AbortSignal`, as much of it as is read here. */
export interface SignalLike {
	readonly aborted: boolean
	readonly reason?: unknown
}

/** ResponseLike is a `fetch` answer, as much of it as is read here. */
export interface ResponseLike {
	readonly status: number
	readonly statusText: string
	readonly headers: { get(name: string): string | null }
	text(): Promise<string>
	blob(): Promise<BlobLike>
}

/**
 * Fetch is the `fetch` the client sends with. The page's own, given its
 * `RequestInit` as Connect's transport gives it one: a page that signs in by
 * cookie passes the function that adds `credentials: 'include'`.
 *
 * The second argument is `any` because this module declares no DOM: what it
 * passes is a `RequestInit` -- a method, headers as a record, a body that is a
 * `Blob` or bytes, a signal -- and a type written here would be one the DOM's
 * `fetch` is not assignable to.
 */
export type Fetch = (input: string, init?: any) => Promise<ResponseLike>

declare const fetch: Fetch | undefined
declare const Blob: new (parts: readonly (BlobLike | Uint8Array)[], options?: { type?: string }) => BlobLike

/** HeaderSource is what each request carries beside the bytes: the credential. */
export type HeaderSource = Record<string, string> | (() => Record<string, string> | Promise<Record<string, string>>)

/** Options are what a page gives the client; see the note on the module. */
export interface Options {
	/**
	 * The server's address: what the transport is given as `baseUrl`, which a
	 * file path is appended to as a method's is. None is a page with no server
	 * to reach -- the sandbox -- where an upload and the download of a `ref`
	 * are refused; see the note on the module.
	 */
	readonly baseUrl?: string

	/** The `fetch` to send with, and the global one when none is given. */
	readonly fetch?: Fetch

	/**
	 * What each request carries: a record, or a function asked for one on each
	 * request -- what an interceptor would set on a call, a token in
	 * `authorization` among it.
	 */
	readonly headers?: HeaderSource

	/**
	 * Where the server serves its files: `assets.path` in its configuration,
	 * and `/assets/` unless that says otherwise.
	 */
	readonly path?: string
}

/** UploadOptions is what an upload says besides the bytes. */
export interface UploadOptions {
	/**
	 * The tenant whose namespace the file goes to, as its identifier or its
	 * bytes: for a row of a tenant other than the caller's own, or a caller
	 * of none. None is the caller's own. It is the tenant of the row that will refer to the
	 * file, since a row finds only what was uploaded for its own.
	 */
	readonly tenant?: Uint8Array | string

	/** What to call the file: a `File`'s own name when none is given. */
	readonly name?: string

	/** What the file is: a `Blob`'s own type when none is given. */
	readonly mediaType?: string

	/** Stops the upload; it is then refused `canceled`. */
	readonly signal?: SignalLike
}

/** DownloadOptions is what a download says besides the file. */
export interface DownloadOptions {
	/** Stops the download; it is then refused `canceled`. */
	readonly signal?: SignalLike
}

/** DEFAULT_PATH is where a server serves its files unless it says otherwise. */
export const DEFAULT_PATH = '/assets/'

/** AssetClient is the files of one server; see the note on the module. */
export class AssetClient {
	private readonly base: string | undefined
	private readonly send: Fetch | undefined
	private readonly headers: HeaderSource | undefined
	private readonly path: string

	constructor(o: Options = {}) {
		this.base = o.baseUrl === undefined || o.baseUrl === '' ? undefined : o.baseUrl.replace(/\/+$/, '')
		// Called unbound, never as a method of this client: a browser's `fetch`
		// refuses a `this` that is not the window ("Illegal invocation"), and a
		// page may hand in `window.fetch` itself. Node's does not care, which
		// is how a client holding it as a property passes every test there.
		// The global is read when a request is sent, not now, as a call would.
		const given = o.fetch
		this.send =
			given !== undefined
				? (input, init) => given(input, init)
				: typeof fetch === 'function'
					? (input, init) => (fetch as Fetch)(input, init)
					: undefined
		this.headers = o.headers
		this.path = o.path ?? DEFAULT_PATH
		if (!this.path.startsWith('/') || !this.path.endsWith('/')) {
			throw new ConnectError(`path ${JSON.stringify(this.path)}: it begins and ends with a "/", as the server's assets.path does`, Code.InvalidArgument)
		}
	}

	/**
	 * upload sends the bytes to the caller's tenant, or the one `o.tenant`
	 * names, and answers with the file to write a row with: its digest and size
	 * from the server, and its name and type from a `File` or from `o`.
	 *
	 * The name and the type are this side's because the server's answer has
	 * neither: the bytes are all an upload sends, and the same bytes are one
	 * file whatever each row calls them. Nothing is hashed here either.
	 */
	async upload(body: BlobLike | Uint8Array, o: UploadOptions = {}): Promise<Asset> {
		let p = this.path
		if (o.tenant !== undefined) p += typeof o.tenant === 'string' ? o.tenant : from(o.tenant).toString()

		const res = await this.request('POST', p, o.signal, body)
		if (res.status !== 200 && res.status !== 201) throw await refusal(res)

		const text = await read(res, o.signal)
		let a: Asset
		try {
			a = fromJson(AssetSchema, JSON.parse(text) as JsonValue, { ignoreUnknownFields: true })
		} catch {
			a = create(AssetSchema)
		}
		if (a.body.case !== 'ref' || a.body.value.digest === '') {
			throw new ConnectError(`POST ${p} answered ${res.status} with what is not a file: ${clip(text)}`, Code.Internal)
		}

		a.name = o.name ?? nameOf(body)
		a.mediaType = o.mediaType ?? (body instanceof Uint8Array ? '' : body.type)

		return a
	}

	/**
	 * download answers with the bytes of `a`, typed as the row says the file
	 * is: what it carries for an `embedded` one, without a request, and for a
	 * `ref` what its URL serves.
	 *
	 * The type is the row's because the server serves every file as
	 * `application/octet-stream` -- a file served as the type its uploader
	 * chose would be a page of theirs on the app's origin. So a page shows a
	 * picture by a `blob:` URL of this, and never by putting [AssetClient.url]
	 * in an `<img src>`: that request carries no header, and is refused or
	 * served as bytes no browser renders.
	 */
	async download(a: Asset, o: DownloadOptions = {}): Promise<PlatformBlob> {
		if (a.body.case === 'embedded') return new Blob([a.body.value], { type: a.mediaType }) as PlatformBlob

		const p = pathOf(a)
		const res = await this.request('GET', p, o.signal)
		if (res.status !== 200) throw await refusal(res)

		let b: BlobLike
		try {
			b = await res.blob()
		} catch (err) {
			throw failed(err, o.signal)
		}

		return b.slice(0, b.size, a.mediaType) as PlatformBlob
	}

	/**
	 * url is where `a` is downloaded from: its `ref.url` on the server's
	 * address. It is for a link a person follows with the credential their
	 * browser sends on its own -- a cookie -- and not for `<img src>`; see
	 * [AssetClient.download].
	 */
	url(a: Asset): string {
		return this.at(pathOf(a))
	}

	private at(p: string): string {
		if (this.base === undefined) {
			throw new ConnectError(
				'this page reaches no server over HTTP -- the sandbox has none -- so it neither uploads nor downloads a file: write a small one inside the call (embed), and it is not read back here',
				Code.Unimplemented,
			)
		}

		return this.base + encodeURI(p)
	}

	private async request(method: string, p: string, signal: SignalLike | undefined, body?: BlobLike | Uint8Array): Promise<ResponseLike> {
		const url = this.at(p)
		if (this.send === undefined) {
			throw new ConnectError('there is no fetch here to send with: give the client one', Code.Unimplemented)
		}

		// Taken into a local and called so, for the reason `send` is.
		const said = this.headers
		const headers: Record<string, string> = { ...(typeof said === 'function' ? await said() : said) }
		// Said last, so that nothing the page says replaces it: it is the one
		// type the server takes a body as, and the one a page on another
		// origin cannot send without asking first.
		if (body !== undefined) headers['content-type'] = 'application/octet-stream'

		try {
			return await this.send(url, { method, headers, body, signal })
		} catch (err) {
			throw failed(err, signal)
		}
	}
}

/**
 * embed is a file written inside the call: `embedded`, with its name and type,
 * for a file small enough that a second request costs more than its bytes --
 * 64 KiB unless the server says otherwise -- and for every file under the
 * sandbox, which has no upload. The server claims it as it claims an upload,
 * and the row it is written on answers a `ref`.
 */
export async function embed(body: BlobLike | Uint8Array, o: { readonly name?: string; readonly mediaType?: string } = {}): Promise<Asset> {
	const bytes = body instanceof Uint8Array ? body : new Uint8Array(await body.arrayBuffer())

	return create(AssetSchema, {
		body: { case: 'embedded', value: bytes },
		name: o.name ?? nameOf(body),
		mediaType: o.mediaType ?? (body instanceof Uint8Array ? '' : body.type),
	})
}

/** nameOf is a `File`'s name, and nothing for anything else. */
function nameOf(body: BlobLike | Uint8Array): string {
	const name = (body as { readonly name?: unknown }).name
	return typeof name === 'string' ? name : ''
}

/**
 * pathOf is the path `a` is downloaded from. A URL that is anything but a path
 * on the server is refused rather than followed: the server writes a path,
 * and a row that held a URL of another host would have the page's credential
 * sent there.
 */
function pathOf(a: Asset): string {
	if (a.body.case !== 'ref' || a.body.value.url === '') {
		throw new ConnectError('the file has no URL: a file is downloaded by the URL a row that claimed it holds, and this is not one', Code.FailedPrecondition)
	}

	const u = a.body.value.url
	if (!u.startsWith('/') || u.startsWith('//') || /[?#\\]/.test(u)) {
		throw new ConnectError(`the file's URL ${JSON.stringify(u)} is not a path on the server, which is all a server writes`, Code.InvalidArgument)
	}

	return u
}

/** read is the body of an answer, failing as the request would have. */
async function read(res: ResponseLike, signal: SignalLike | undefined): Promise<string> {
	try {
		return await res.text()
	} catch (err) {
		throw failed(err, signal)
	}
}

/**
 * failed is a request that got no answer, as a ConnectError: `canceled` when
 * the page stopped it, and `unavailable` otherwise -- what connect-web says of
 * a call whose `fetch` failed is `unknown`, which no page knows to retry.
 */
function failed(err: unknown, signal: SignalLike | undefined): ConnectError {
	if (err instanceof ConnectError) return err
	if (signal?.aborted === true || (err instanceof Error && (err.name === 'AbortError' || err.name === 'TimeoutError'))) {
		return new ConnectError(err instanceof Error ? err.message : String(err), Code.Canceled, undefined, undefined, err)
	}

	return new ConnectError(err instanceof Error ? err.message : String(err), Code.Unavailable, undefined, undefined, err)
}

/**
 * refusal is an answer that is not the file, as a ConnectError.
 *
 * The server's is Connect's JSON of the status it refused with, read back with
 * its details, which is what `pderr` reads. Anything else -- a proxy's page,
 * a gateway that timed out -- is the code its HTTP status means and the start
 * of what it said.
 *
 * Read here rather than by `errorFromJson` from `@connectrpc/connect`'s
 * `protocol-connect`, which does this and is marked internal there, outside
 * its semantic versioning: a page on a later Connect of the same major would
 * be the one to find out it moved. What is read is payday's own wire, which
 * `asset.Handler` writes, and a test holds the two ends together.
 */
async function refusal(res: ResponseLike): Promise<ConnectError> {
	let text = ''
	try {
		text = await res.text()
	} catch {
		// Nothing more to say than the status does.
	}

	if ((res.headers.get('content-type') ?? '').split(';')[0]?.trim() === 'application/json') {
		const e = fromWire(text)
		if (e !== undefined) return e
	}

	const said = clip(text)
	return new ConnectError(`answered ${res.status} ${res.statusText}, and not as payday's server does${said === '' ? '' : `: ${said}`}`, codeOf(res.status))
}

/** fromWire is the ConnectError `text` is the JSON of, or nothing for one it is not. */
function fromWire(text: string): ConnectError | undefined {
	let v: unknown
	try {
		v = JSON.parse(text)
	} catch {
		return undefined
	}
	if (typeof v !== 'object' || v === null) return undefined

	const w = v as { code?: unknown; message?: unknown; details?: unknown }
	const code = typeof w.code === 'string' ? CODES[w.code] : undefined
	if (code === undefined) return undefined

	const e = new ConnectError(typeof w.message === 'string' ? w.message : '', code)
	if (Array.isArray(w.details)) {
		for (const d of w.details as unknown[]) {
			const { type, value, debug } = (d ?? {}) as { type?: unknown; value?: unknown; debug?: JsonValue }
			if (typeof type !== 'string' || typeof value !== 'string') return undefined
			try {
				e.details.push({ type, value: base64Decode(value), ...(debug === undefined ? {} : { debug }) })
			} catch {
				return undefined
			}
		}
	}

	return e
}

/** CODES are the codes as Connect writes them, which is how the server names a refusal's. */
const CODES: Record<string, Code | undefined> = {
	canceled: Code.Canceled,
	unknown: Code.Unknown,
	invalid_argument: Code.InvalidArgument,
	deadline_exceeded: Code.DeadlineExceeded,
	not_found: Code.NotFound,
	already_exists: Code.AlreadyExists,
	permission_denied: Code.PermissionDenied,
	resource_exhausted: Code.ResourceExhausted,
	failed_precondition: Code.FailedPrecondition,
	aborted: Code.Aborted,
	out_of_range: Code.OutOfRange,
	unimplemented: Code.Unimplemented,
	internal: Code.Internal,
	unavailable: Code.Unavailable,
	data_loss: Code.DataLoss,
	unauthenticated: Code.Unauthenticated,
}

/**
 * codeOf is the code an HTTP status is read as when the answer says none of
 * its own: Connect's reading, and 413 -- which a proxy in front answers a body
 * over its own limit with -- as the too large the server says it is.
 */
function codeOf(status: number): Code {
	switch (status) {
		case 400:
			return Code.Internal
		case 401:
			return Code.Unauthenticated
		case 403:
			return Code.PermissionDenied
		case 404:
			return Code.Unimplemented
		case 413:
			return Code.ResourceExhausted
		case 429:
		case 502:
		case 503:
		case 504:
			return Code.Unavailable
		default:
			return Code.Unknown
	}
}

/** clip is the start of a body, for a message: a proxy's page is kilobytes of markup. */
function clip(text: string): string {
	const line = text.trim().split('\n')[0] ?? ''
	return line.length > 200 ? `${line.slice(0, 200)}...` : line
}
