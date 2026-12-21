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
 * const shown = await files.src(row.portrait)                   // a URL for an <img>, here and under the sandbox
 * img.src = shown.url                                           // and shown.revoke() when it goes
 * const banner = pick(row.banner, 1200 * devicePixelRatio)     // which variant of an EditableImage: files.src(banner.file)
 * ```
 *
 * The bytes go over HTTP and never through a call -- the server's `asset`
 * package says why -- so what a write carries is the digest an upload
 * answered, and what a read answers is the URL the server wrote. This is the
 * HTTP half, so that a page does not write `fetch` against `/assets/` itself.
 *
 * # Where the bytes go
 *
 * An upload hashes the file here, and asks the server with its digest and
 * size: the server answers that the tenant's namespace holds the file already
 * -- nothing is sent -- or with a URL its store signed for that tenant, a
 * bucket's, where the bytes go straight to it, or with its own upload path. A download asks where the file is, and
 * is answered with a URL the store signed, or with the bytes. A request to a
 * URL the store signed carries nothing of the page's: it is sent with
 * `credentials: 'omit'` and the headers the server said and no others, by
 * [Options.directFetch] -- never by the page's own `fetch`, which is the one
 * that adds a credential. A bucket a page reaches this way allows the page's
 * origin in its CORS; `docs/guide/files.md` says what to allow.
 *
 * A server that does not know the ask -- one before it -- refuses it as a
 * body of a type it does not take, and the bytes are sent to it as they
 * always were.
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
 * The server in the page has no HTTP to upload to or download from, and the
 * sandbox hands the page what reaches it instead: `box.assets`, an address and
 * a `fetch` that carry each request to the same handler on the connection the
 * calls take. Given those in place of a server's --
 *
 * ```ts
 * const files = new AssetClient({ ...box.assets, headers: () => ({ authorization }) })
 * ```
 *
 * -- the client is this one, unchanged: it asks, sends the bytes and reads
 * them back, and the server admits each request as it would over HTTP. A
 * file's URL still names nothing a browser opens there, so a page shows one by
 * a `blob:` URL of its bytes: what [AssetClient.src] answers there, since
 * `box.assets` says the server is in the page ([Options.inPage]).
 * `@lesomnus/payday/sandbox` says the rest.
 *
 * A client made with no `baseUrl` reaches no server, and refuses an upload and
 * the download of a `ref` with a ConnectError that says so, rather than a
 * `fetch` failing at a relative URL.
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
import { Sha256 } from './sha256.js'

export { pick, type Sized } from './image.js'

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
declare const URL: { createObjectURL(b: BlobLike): string; revokeObjectURL(u: string): void }

/** HeaderSource is what each request to the server carries beside the bytes: the credential. */
export type HeaderSource = Record<string, string> | (() => Record<string, string> | Promise<Record<string, string>>)

/** Options are what a page gives the client; see the note on the module. */
export interface Options {
	/**
	 * The server's address: what the transport is given as `baseUrl`, which a
	 * file path is appended to as a method's is -- or, under the sandbox, the
	 * one `box.assets` says, with its `fetch`. None is a client with no server
	 * to reach, where an upload and the download of a `ref` are refused; see
	 * the note on the module.
	 */
	readonly baseUrl?: string

	/** The `fetch` to send with, and the global one when none is given. */
	readonly fetch?: Fetch

	/**
	 * The `fetch` a request to the store itself -- a URL a bucket signed -- is
	 * sent with: the global one when none is given, and [Options.fetch] only
	 * where there is no global one. Not the page's own by default, because
	 * that is the one a page has add its credential (`credentials:
	 * 'include'`, a header), and the bucket is the one place it must not go.
	 * It is handed `credentials: 'omit'` and only the headers the server said.
	 */
	readonly directFetch?: Fetch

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

	/**
	 * That the server is the one in this page -- the sandbox's, which says so
	 * in `box.assets` -- so no URL on [Options.baseUrl] is one a browser
	 * opens, and [AssetClient.src] answers a `blob:` URL of the bytes. Unset
	 * for a server over HTTP.
	 *
	 * Said once here rather than read off the address: a check of `baseUrl`
	 * for the sandbox's scheme in each place that cares is one more place to
	 * miss when the address changes.
	 */
	readonly inPage?: boolean

	/**
	 * That [AssetClient.src] answers a `blob:` URL of the bytes against a
	 * server too, unless a call says `blob: false`: for a page whose download
	 * is admitted only by a header -- a token in `authorization` -- which no
	 * request an `<img>` or a link makes carries. Said here, beside
	 * [Options.headers] where the page says how it is admitted, rather than
	 * on each call. Under the sandbox a `blob:` URL is the only one there is,
	 * whatever this or a call says.
	 */
	readonly blobSrc?: boolean
}

/** UploadOptions is what an upload says besides the bytes. */
export interface UploadOptions {
	/**
	 * The tenant whose namespace the file goes to, as its identifier or its
	 * bytes: for a row of a tenant other than the caller's own, or a caller
	 * of none. None is the caller's own. A row takes only a file uploaded for
	 * its own tenant, so for a row of another, name the tenant of the row that
	 * will refer to the file.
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

/** SrcOptions is what [AssetClient.src] says besides the file. */
export interface SrcOptions {
	/** Stops the download a `blob:` URL is made of; it is then refused `canceled`. */
	readonly signal?: SignalLike

	/**
	 * A `blob:` URL of the bytes (true) or the file's own URL (false) against
	 * a server, for this call: [Options.blobSrc] when unsaid. Under the
	 * sandbox it is a `blob:` URL either way.
	 */
	readonly blob?: boolean
}

/**
 * AssetSrc is a URL a page puts in an `<img src>` or an `<a href>`, and owns:
 * see [AssetClient.src].
 */
export interface AssetSrc {
	/** The URL: the file's own on the server, or a `blob:` URL of its bytes. */
	readonly url: string

	/**
	 * The file's digest, `sha256:` and hex -- for a `data-asset` attribute,
	 * since a `blob:` URL says nothing of which file it is.
	 */
	readonly digest: string

	/**
	 * Lets the bytes of a `blob:` URL go, which the page holds until this or
	 * its unload; nothing for the server's URL. Once is enough, and twice is
	 * nothing.
	 */
	revoke(): void
}

/**
 * INERT are the types a `blob:` URL is typed as, by the row: raster images,
 * which a browser shows and runs nothing of. See [AssetClient.src].
 */
const INERT: ReadonlySet<string> = new Set(['image/png', 'image/jpeg', 'image/gif', 'image/webp', 'image/avif'])

/**
 * inertType is `mediaType` where it is one of [INERT], without its
 * parameters, and `application/octet-stream` otherwise.
 */
function inertType(mediaType: string): string {
	const t = (mediaType.split(';')[0] ?? '').trim().toLowerCase()
	return INERT.has(t) ? t : 'application/octet-stream'
}

/** DEFAULT_PATH is where a server serves its files unless it says otherwise. */
export const DEFAULT_PATH = '/assets/'

/** AssetClient is the files of one server; see the note on the module. */
export class AssetClient {
	private readonly base: string | undefined
	private readonly send: Fetch | undefined
	private readonly sendDirect: Fetch | undefined
	private readonly headers: HeaderSource | undefined
	private readonly path: string
	private readonly inPage: boolean
	private readonly blobSrc: boolean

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
		const direct = o.directFetch
		this.sendDirect =
			direct !== undefined
				? (input, init) => direct(input, init)
				: typeof fetch === 'function'
					? (input, init) => (fetch as Fetch)(input, init)
					: this.send
		this.headers = o.headers
		this.path = o.path ?? DEFAULT_PATH
		this.inPage = o.inPage === true
		this.blobSrc = o.blobSrc === true
		if (!this.path.startsWith('/') || !this.path.endsWith('/')) {
			throw new ConnectError(`path ${JSON.stringify(this.path)}: it begins and ends with a "/", as the server's assets.path does`, Code.InvalidArgument)
		}
	}

	/**
	 * upload sends the bytes to the caller's tenant, or the one `o.tenant`
	 * names, and answers with the file to write a row with: its digest and size,
	 * and its name and type from a `File` or from `o`.
	 *
	 * The file is hashed here first, read a slice of 4 MiB at a time, so that
	 * no more than a slice of a large file is held at once beside what the
	 * page holds already; bytes are hashed where they are. The server is then
	 * asked where the bytes go, and they are sent there -- to the server, or
	 * straight to the bucket its store signed a URL for -- or not at all, for a
	 * file the tenant's namespace holds already. See the note on the module.
	 *
	 * The name and the type are this side's because the server's answer has
	 * neither: the bytes are all an upload sends, and the same bytes are one
	 * file whatever each row calls them.
	 */
	async upload(body: BlobLike | Uint8Array, o: UploadOptions = {}): Promise<Asset> {
		let p = this.path
		if (o.tenant !== undefined) p += typeof o.tenant === 'string' ? o.tenant : from(o.tenant).toString()
		// Refused before the hashing, which would be work for nothing where
		// there is no server to send to.
		this.at(p)

		const size = body instanceof Uint8Array ? body.length : body.size
		const digest = `sha256:${await hash(body, o.signal)}`

		let a: Asset
		const to = await this.ask(p, digest, size, o.signal)
		if (to === undefined) {
			a = await this.sendBytes(p, body, o.signal)
		} else if (to.asset !== undefined) {
			a = to.asset
			if (a.body.case !== 'ref' || a.body.value.digest !== digest) {
				throw new ConnectError(`POST ${p} answered an ask about ${digest} with another file`, Code.Internal)
			}
		} else if (isServerPath(to.upload.url)) {
			if (to.upload.method !== 'POST') {
				throw new ConnectError(`POST ${p} answered an ask with ${to.upload.method} ${to.upload.url}, and the server takes the bytes by POST`, Code.Internal)
			}
			a = await this.sendBytes(to.upload.url, body, o.signal)
		} else {
			await this.direct(to.upload, body, size, o.signal)
			a = create(AssetSchema, { body: { case: 'ref', value: { digest, size: BigInt(size) } } })
		}

		a.name = o.name ?? nameOf(body)
		a.mediaType = o.mediaType ?? (body instanceof Uint8Array ? '' : body.type)

		return a
	}

	/**
	 * ask is where the bytes of `digest`, `size` long, go for the namespace
	 * `p` names; nothing from a server that does not know the ask, which
	 * refuses it 415 as a body of the wrong type and keeps nothing.
	 */
	private async ask(p: string, digest: string, size: number, signal: SignalLike | undefined): Promise<Asked | undefined> {
		const said = JSON.stringify({ ref: { digest, size: String(size) } })
		const res = await this.request('POST', p, signal, said, 'application/json')
		if (res.status === 415) {
			await read(res, signal).catch(() => '')
			return undefined
		}
		if (res.status !== 200) throw await refusal(res)

		const text = await read(res, signal)
		const to = asked(text)
		if (to === undefined) {
			throw new ConnectError(`POST ${p} answered an ask with what is not an answer to one: ${clip(text)}`, Code.Internal)
		}

		return to
	}

	/** sendBytes is the bytes to the server's upload path `p`, and the file it answers with. */
	private async sendBytes(p: string, body: BlobLike | Uint8Array, signal: SignalLike | undefined): Promise<Asset> {
		const res = await this.request('POST', p, signal, body, 'application/octet-stream')
		if (res.status !== 200 && res.status !== 201) throw await refusal(res)

		const text = await read(res, signal)
		let a: Asset
		try {
			a = fromJson(AssetSchema, JSON.parse(text) as JsonValue, { ignoreUnknownFields: true })
		} catch {
			a = create(AssetSchema)
		}
		if (a.body.case !== 'ref' || a.body.value.digest === '') {
			throw new ConnectError(`POST ${p} answered ${res.status} with what is not a file: ${clip(text)}`, Code.Internal)
		}

		return a
	}

	/**
	 * direct sends `body` by the request a store signed, with exactly the
	 * headers the server said, no credential, and nothing else of the page's.
	 * A 412 is the store holding the bytes already -- another upload of the
	 * same file got there first -- which is what this was for.
	 */
	private async direct(to: UploadTo, body: BlobLike | Uint8Array, size: number, signal: SignalLike | undefined): Promise<void> {
		if (!isStoreUrl(to.url) || (to.method !== 'PUT' && to.method !== 'POST')) {
			throw new ConnectError(`the server answered an ask with ${to.method} ${redact(to.url)}, which is not a request a file is sent by`, Code.Internal)
		}
		const headers: Record<string, string> = {}
		for (const [k, v] of Object.entries(to.headers ?? {})) {
			// The length is the body's own, which the platform writes and a
			// page may not; held to it here, since the signature is.
			if (k.toLowerCase() === 'content-length') {
				if (v !== String(size)) throw new ConnectError(`the server signed an upload of ${v} bytes, and the file is ${size}`, Code.Internal)
				continue
			}
			headers[k] = v
		}

		const send = this.sendDirect
		if (send === undefined) throw new ConnectError('there is no fetch here to send with: give the client one', Code.Unimplemented)
		let res: ResponseLike
		try {
			res = await send(to.url, { method: to.method, headers, body, signal, credentials: 'omit' })
		} catch (err) {
			throw failed(err, signal)
		}
		await read(res, signal).catch(() => '')
		if ((res.status >= 200 && res.status < 300) || res.status === 412) return

		throw new ConnectError(`${to.method} ${redact(to.url)} answered ${res.status} ${res.statusText}`, codeOf(res.status))
	}

	/**
	 * download answers with the bytes of `a`, typed as the row says the file
	 * is: what it carries for an `embedded` one, without a request, and for a
	 * `ref` what its URL serves -- or, where the server answers with where its
	 * store keeps the file, what that serves, asked for with nothing of the
	 * page's.
	 *
	 * The type is the row's because the server serves every file as
	 * `application/octet-stream` -- a file served as the type its uploader
	 * chose would be a page of theirs on the app's origin. A page shows a
	 * picture by a `blob:` URL of this wherever [AssetClient.url] in an
	 * `<img src>` would not do: under the sandbox, and where the download needs
	 * a header -- a token, `payday-identity` -- since an image request carries
	 * cookies and nothing else. [AssetClient.src] makes that choice, and types
	 * the `blob:` URL so that nothing in it runs.
	 */
	async download(a: Asset, o: DownloadOptions = {}): Promise<PlatformBlob> {
		if (a.body.case === 'embedded') return new Blob([a.body.value], { type: a.mediaType }) as PlatformBlob

		const p = pathOf(a)
		// Where the file is, rather than a redirect to it, which `fetch`
		// would follow with every header of this request; a server that keeps
		// the file itself answers with the bytes all the same.
		let res = await this.request('GET', p, o.signal, undefined, undefined, 'application/json')
		if (res.status !== 200) throw await refusal(res)

		if (mediaTypeOf(res) === 'application/json') {
			const text = await read(res, o.signal)
			const at = locationOf(text)
			if (at === undefined) {
				throw new ConnectError(`GET ${p} answered with what is not where the file is: ${clip(text)}`, Code.Internal)
			}
			const send = this.sendDirect
			if (send === undefined) throw new ConnectError('there is no fetch here to send with: give the client one', Code.Unimplemented)
			try {
				res = await send(at, { method: 'GET', signal: o.signal, credentials: 'omit' })
			} catch (err) {
				throw failed(err, o.signal)
			}
			if (res.status !== 200) {
				await read(res, o.signal).catch(() => '')
				throw new ConnectError(`GET ${redact(at)} answered ${res.status} ${res.statusText}`, codeOf(res.status))
			}
		}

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
	 * address. It is for a link a person follows, or an `<img src>`, where the
	 * download is admitted by what the browser sends on its own -- a session
	 * cookie -- or by nothing, for a public file; see [AssetClient.download].
	 * [AssetClient.src] answers it where it does, and a `blob:` URL where it
	 * does not.
	 */
	url(a: Asset): string {
		return this.at(pathOf(a))
	}

	/**
	 * src is a URL of `a` for an `<img src>` or an `<a href>`, made the way
	 * that works where this client is, and owned by the caller:
	 *
	 * ```tsx
	 * const s = await files.src(row.portrait, { signal })
	 * img.src = s.url                    // <img src={s.url} data-asset={s.digest} />
	 * s.revoke()                         // when the element goes
	 * ```
	 *
	 * Against a server it is [AssetClient.url], and nothing is fetched: the
	 * browser asks for it, with its cookies and nothing a page adds, which a
	 * download admitted by a session cookie or by the public set allows. The
	 * devtools then show the file's path and digest. Under the sandbox
	 * ([Options.inPage]) no URL reaches the server in the page, and on a page
	 * whose download needs a header ([Options.blobSrc], or [SrcOptions.blob]
	 * for one call) none carries it: there the bytes are downloaded by
	 * [AssetClient.download] and the URL is a `blob:` URL of them. An `embedded` file, which has no URL, is a `blob:`
	 * URL of its own bytes, without a request.
	 *
	 * A `blob:` URL is of the page's origin, so the bytes behind it, opened in
	 * a frame or a tab of their own, are a document of the app's: typed
	 * `text/html` or `image/svg+xml`, a page of whoever uploaded them, running
	 * as the app. So it is typed by the row's `media_type` only for a raster
	 * image -- PNG, JPEG, GIF, WebP, AVIF -- and `application/octet-stream`
	 * otherwise, which a browser opened on it downloads rather than runs. An
	 * `<img>`, `<video>` and `<audio>` read what the bytes are whatever they
	 * are typed, so the type is for a tab, and a picture is all that is shown
	 * there by it. Audio and video are left out with PDF: a viewer of one is
	 * more of a program than a picture, and showing one in a tab is not worth
	 * finding out what each browser's runs. [AssetClient.download] answers
	 * the row's type, for a page that knows what it does with it.
	 *
	 * Each call answers a URL of its own -- two of one file are two `blob:`
	 * URLs, each holding the bytes -- and the caller revokes each it was
	 * answered, when the element showing it goes. Revoking the server's URL
	 * does nothing, so a page revokes whatever it was answered. A file with
	 * no `ref` and no bytes is refused as [AssetClient.download] refuses it.
	 */
	async src(a: Asset, o: SrcOptions = {}): Promise<AssetSrc> {
		if (o.signal?.aborted === true) throw failed(o.signal.reason ?? new Error('aborted'), o.signal)
		if (a.body.case === 'embedded') {
			return blobSrc(new Blob([a.body.value]), `sha256:${new Sha256().update(a.body.value).hex()}`, a.mediaType, o.signal)
		}

		const url = this.url(a)
		const digest = a.body.case === 'ref' ? a.body.value.digest : ''
		if (!this.inPage && !(o.blob ?? this.blobSrc)) return { url, digest, revoke: () => {} }

		return blobSrc(await this.download(a, o.signal === undefined ? {} : { signal: o.signal }), digest, a.mediaType, o.signal)
	}

	private at(p: string): string {
		if (this.base === undefined) {
			throw new ConnectError(
				'this client was given no server to reach (baseUrl), so it neither uploads nor downloads a file: give it the server\'s address, or under the sandbox what the sandbox answers with -- new AssetClient({ ...box.assets, headers })',
				Code.Unimplemented,
			)
		}

		return this.base + encodeURI(p)
	}

	private async request(
		method: string,
		p: string,
		signal: SignalLike | undefined,
		body?: BlobLike | Uint8Array | string,
		type?: string,
		accept?: string,
	): Promise<ResponseLike> {
		const url = this.at(p)
		if (this.send === undefined) {
			throw new ConnectError('there is no fetch here to send with: give the client one', Code.Unimplemented)
		}

		// Taken into a local and called so, for the reason `send` is.
		const said = this.headers
		const headers: Record<string, string> = { ...(typeof said === 'function' ? await said() : said) }
		// Said last, so that nothing the page says replaces them: the type is
		// one of the two the server takes a body as, neither of which a page
		// on another origin can send without asking first.
		if (type !== undefined) headers['content-type'] = type
		if (accept !== undefined) headers.accept = accept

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
 * 64 KiB unless the server says otherwise. The server claims it as it claims
 * an upload, and the row it is written on answers a `ref`, here and under the
 * sandbox alike.
 */
export async function embed(body: BlobLike | Uint8Array, o: { readonly name?: string; readonly mediaType?: string } = {}): Promise<Asset> {
	const bytes = body instanceof Uint8Array ? body : new Uint8Array(await body.arrayBuffer())

	return create(AssetSchema, {
		body: { case: 'embedded', value: bytes },
		name: o.name ?? nameOf(body),
		mediaType: o.mediaType ?? (body instanceof Uint8Array ? '' : body.type),
	})
}

/**
 * blobSrc is a `blob:` URL of `b`, typed by [inertType], unless `signal` was
 * aborted while it was read: then none is made, rather than one nobody holds.
 */
function blobSrc(b: BlobLike, digest: string, mediaType: string, signal: SignalLike | undefined): AssetSrc {
	if (signal?.aborted === true) throw failed(signal.reason ?? new Error('aborted'), signal)

	let url: string | undefined = URL.createObjectURL(b.slice(0, b.size, inertType(mediaType)))
	return {
		url,
		digest,
		revoke: () => {
			if (url === undefined) return
			URL.revokeObjectURL(url)
			url = undefined
		},
	}
}

/** The most of a file read into memory at once to hash it. */
const SLICE = 4 << 20

/** hash is the SHA-256 of `body` in hex, read a [SLICE] at a time. */
async function hash(body: BlobLike | Uint8Array, signal: SignalLike | undefined): Promise<string> {
	const h = new Sha256()
	if (body instanceof Uint8Array) return h.update(body).hex()

	for (let at = 0; at < body.size; at += SLICE) {
		if (signal?.aborted === true) throw failed(signal.reason ?? new Error('aborted'), signal)
		let b: ArrayBuffer
		try {
			b = await body.slice(at, Math.min(at + SLICE, body.size)).arrayBuffer()
		} catch (err) {
			throw new ConnectError(`the file could not be read: ${err instanceof Error ? err.message : String(err)}`, Code.InvalidArgument)
		}
		h.update(new Uint8Array(b))
	}

	return h.hex()
}

/** UploadTo is a request to send the bytes with, as the server answers an ask. */
interface UploadTo {
	readonly method: string
	readonly url: string
	readonly headers?: Record<string, string>
	readonly expires?: string
}

/** Asked is the answer to an ask: the file, or where to send it. */
type Asked = { readonly asset: Asset; readonly upload?: undefined } | { readonly asset?: undefined; readonly upload: UploadTo }

/** asked is the answer `text` is, or nothing for one it is not. */
function asked(text: string): Asked | undefined {
	let v: unknown
	try {
		v = JSON.parse(text)
	} catch {
		return undefined
	}
	if (typeof v !== 'object' || v === null) return undefined

	const { asset, upload } = v as { asset?: unknown; upload?: unknown }
	if ((asset === undefined) === (upload === undefined)) return undefined
	if (asset !== undefined) {
		try {
			return { asset: fromJson(AssetSchema, asset as JsonValue, { ignoreUnknownFields: true }) }
		} catch {
			return undefined
		}
	}

	const u = upload as { method?: unknown; url?: unknown; headers?: unknown; expires?: unknown }
	if (typeof u !== 'object' || u === null || typeof u.method !== 'string' || typeof u.url !== 'string') return undefined
	const headers: Record<string, string> = {}
	if (u.headers !== undefined) {
		if (typeof u.headers !== 'object' || u.headers === null) return undefined
		for (const [k, x] of Object.entries(u.headers)) {
			if (typeof x !== 'string') return undefined
			headers[k] = x
		}
	}

	return { upload: { method: u.method, url: u.url, headers, ...(typeof u.expires === 'string' ? { expires: u.expires } : {}) } }
}

/** locationOf is the URL a download's answer says the file is at, or nothing. */
function locationOf(text: string): string | undefined {
	try {
		const v = JSON.parse(text) as { url?: unknown }
		return typeof v?.url === 'string' && isStoreUrl(v.url) ? v.url : undefined
	} catch {
		return undefined
	}
}

/** isServerPath is whether `u` is a path on the server, which is what the server writes for its own. */
function isServerPath(u: string): boolean {
	return u.startsWith('/') && !u.startsWith('//') && !/[?#\\]/.test(u)
}

/** isStoreUrl is whether `u` is a URL a request can be sent to: http or https, with a host. */
function isStoreUrl(u: string): boolean {
	return /^https?:\/\/[^/?#\\]+/i.test(u)
}

/** redact is `u` without its query, which holds a signature that is a bearer's. */
function redact(u: string): string {
	return u.split('?')[0] ?? ''
}

/** mediaTypeOf is the type of an answer, without its parameters. */
function mediaTypeOf(res: ResponseLike): string {
	return (res.headers.get('content-type') ?? '').split(';')[0]?.trim().toLowerCase() ?? ''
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

	if (mediaTypeOf(res) === 'application/json') {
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
