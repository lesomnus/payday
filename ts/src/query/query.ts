/**
 * Reads that keep themselves up to date.
 *
 * # What this is for
 *
 * A screen calls an RPC to show something. Because the call goes through here,
 * this knows **which rows were drawn** -- so when one of them changes, whatever
 * drew it is told, and every place it appears changes at once. Nothing is
 * declared: the dependency is what rendering asked for.
 *
 * That is the whole of it, and everything else follows:
 *
 *   - two components asking the same thing share one call and one entry;
 *   - a row written by any answer -- another query, a `Watch`, a write -- shows
 *     up wherever it is on screen, because they are all reading one copy;
 *   - and what a `Watch` is *for* becomes clear. Without it "stale" is a guess
 *     with a timer on it. With it the server says which row changed and what it
 *     is now, so a row on screen and watched is not stale, and cache
 *     invalidation shrinks to the rows on screen that nobody is watching.
 *
 * # What it does not do
 *
 * Decide anything about the wire. A query is a method descriptor and a request;
 * what carries it is the `Transport` handed in, which is a real server in
 * production and a Go server compiled to wasm in the sandbox, and neither is
 * known here.
 *
 * # And the writes that wait
 *
 * A write made with no connection is kept rather than failed -- see
 * [Queries.send] -- and sent in the order it was made once there is somebody
 * to send it to. It is drawn as what it is, a write waiting, and **not** as the
 * row it will make: guessing the row is the optimistic update this layer does
 * not have, and the reason is the same one. The answer is the row.
 *
 * # Every call says whose store it is for
 *
 * The store's identity goes on every call made here, in [IDENTITY_HEADER], and
 * a server that can tell -- `auth/authsession` -- serves it only as the caller
 * the store is for. A credential every page of an origin shares, a cookie, is
 * whoever signed in last; a page still holding the store of the one before is
 * refused, rather than reading the next person's rows into that store or
 * sending the writes it was keeping as them.
 *
 * # A write may say why
 *
 * In [REASON_HEADER], on the write's own call and on nothing this layer reads
 * by itself. A kept write keeps what it said, as it keeps who it was made as,
 * and says it on every attempt; see [Queries.send].
 *
 * @module
 */

import {
	create,
	fromBinary,
	isFieldSet,
	toBinary,
	type DescField,
	type DescMessage,
	type DescMethod,
	type DescMethodUnary,
	type DescService,
	type Message,
	type MessageInitShape,
	type MessageShape,
} from '@bufbuild/protobuf'
import { Code, ConnectError, createClient, encodeBinaryHeader, type CallOptions, type Transport } from '@connectrpc/connect'

import { Reason, reasonOf as refusedFor, retryAfter } from '../pderr/index.js'
import { random } from '../random.js'
import { WRITES, key, type EntityDesc, type Key, type Queued, type Refusal, type Representation, type Presence, type Selected, type Store, type Writes } from '../store/index.js'

/**
 * IDENTITY_HEADER is what every call made here says its store's identity in,
 * and what `auth/authsession` reads it from (`authsession.IdentityHeader`).
 *
 * A server whose credential is not a session has nothing to compare it with
 * and reads nothing here; one that is serves the call only as a session that
 * identity names. See the note on the module.
 */
export const IDENTITY_HEADER = 'payday-identity'

/**
 * REASON_HEADER is what a write made here says why it is made in, when its
 * caller said: `access.ReasonKey` on the server, whose interceptor hands it to
 * the trail, so it is on every line the write leaves (`Audit.reason`).
 *
 * A `-bin` key, so it is any text a person writes, in any language: the value
 * is the text's UTF-8 in base64, as connect-es's `encodeBinaryHeader` makes it.
 */
export const REASON_HEADER = 'payday-reason-bin'

/**
 * MAX_REASON is how long a reason may be, in bytes of UTF-8: the server's
 * `access.MaxReason`, past which it refuses the call rather than keep part of
 * the sentence. Checked here as well, so that a write [Queries.send] keeps is
 * not one the server will refuse whatever happens -- see [reasonOf].
 */
export const MAX_REASON = 1024

/**
 * PATCH is the document a generated `Apply` carries; see
 * [Queries.refuseSecret] for why a queued one is read by it.
 */
const PATCH = 'patch.Patch'

/** MAX_WAIT is the longest a timer takes; one asked for more fires at once. */
const MAX_WAIT = 2 ** 31 - 1

/**
 * How long a query that lost its stream waits before it asks again: `LEAST`
 * the first time, twice that each time after, and never more than `MOST`. The
 * numbers are `watch --retry`'s (`pdcmd/verb.go`), so a page and a terminal
 * come back to a restarted server alike.
 *
 * Unlike the terminal, of which there is one, a page takes a random part of the
 * upper half of it: a deploy ends every stream of every page at once, and they
 * would otherwise all come back at once, and again after each wait.
 */
const LEAST = 250
const MOST = 8_000

/**
 * STEADY is how long a stream stays open before it counts as one that worked,
 * whether or not it had anything to say; see [Queries.watch].
 */
const STEADY = 5_000

// Declared rather than putting `DOM` in `lib`: these are in a page, a
// worker and Node, and they are all this module needs from outside the
// language. See `store/identity.ts` for the same reasoning.
declare function setTimeout(f: () => void, ms: number): unknown
declare function clearTimeout(id: unknown): void
type AbortSignal = { readonly aborted: boolean }
type Aborter = { readonly signal: AbortSignal; abort(): void }
declare const AbortController: { new (): Aborter }

// Web Locks, which is what makes "one page sends a store's writes" true across
// tabs. In a page, a worker and Node; absent is a realm of one, see [exclusive].
// `onLine` is a page's and a worker's; Node has none, and is never offline.
declare const navigator: { readonly locks?: Locks; readonly onLine?: boolean } | undefined
// A page has a `document` and says there whether anybody can see it. A worker
// and Node have none, and are never hidden.
declare const document:
	| (Record<'addEventListener' | 'removeEventListener', (type: 'visibilitychange', cb: () => void) => void> & {
			readonly visibilityState: string
	  })
	| undefined
type Page = Record<'addEventListener' | 'removeEventListener', (type: 'online', cb: () => void) => void>
type Locks = { request<T>(name: string, f: () => Promise<T>): Promise<T> }

/** State is where a query has got to. */
export type State = 'pending' | 'ok' | 'error'

/** Entry is one query: the same object for as long as anybody is asking. */
export interface Entry<O extends Message = Message> {
	readonly key: string
	readonly state: State

	/**
	 * The answer, with every row in it read from the store rather than from
	 * what arrived -- which is what makes one row shown in six places six
	 * views of one thing.
	 */
	readonly data: O | undefined

	readonly error: unknown

	/**
	 * Whether other people's writes are reaching this answer now.
	 *
	 *   - `true`: its `Watch` is open and has answered.
	 *   - `false`: it is meant to be, and is not. The stream ended, and is being
	 *     opened again or was refused; `data` is as of when it was last read.
	 *   - `undefined`: nothing is wrong and nothing is watched. A filterless
	 *     list, one over anything but rows, `{ watch: false }`, a deployment that
	 *     publishes no changes -- or a stream that has not answered yet.
	 *
	 * So what a page draws a warning for is `live === false`, not `!live`.
	 */
	readonly live?: boolean | undefined

	/** How many times this answer has changed, for whoever caches on it. */
	readonly rev: number
}

interface Live<O extends Message = Message> {
	key: string
	method: DescMethod
	input: Message
	entry: Entry<O>

	/** What this query was asked with, kept so a re-read is the same query. */
	opts: QueryOpts

	/** The rows this answer named, in the order they were found. */
	refs: { typeName: string; id: string }[]

	/** What arrived, kept as the shape to rebuild from the store. */
	res: Message | undefined

	/** Who is drawing it, and how often each asked for it to be read; see [Queries.pace]. */
	listeners: Map<() => void, number>
	off: (() => void) | undefined
	/** Nobody is drawing this; see [Queries.rest]. */
	idle: boolean

	/** How long the next wait to open its stream again is; see [LEAST]. */
	wait: number

	/** Calls off what will ask again -- a timer, or the browser's `online` -- while something will. */
	waiting: (() => void) | undefined

	/**
	 * Asks again when any other call is answered, rather than after a time: it
	 * was refused for its credential, or the browser is offline. See
	 * [Queries.answered].
	 */
	parked: boolean

	/** The timer of a stream that is open and not yet [STEADY]. */
	settling: unknown

	/** What has been tried once since a stream was last [STEADY]; see [Queries.lost]. */
	tried: { credential: boolean; atOnce: boolean }

	/** Its `Watch` was refused in a way asking again does not change; see [fateOf]. */
	over: 'refused' | 'absent' | undefined

	/** Which read is the current one; see [Queries.run]. */
	gen: number

	/** When the last read was over, and undefined while one is on its way. */
	read: number | undefined

	/** Calls off the next read by [SubscribeOpts.every], while one is planned. */
	pacing: (() => void) | undefined

	stop: Aborter | undefined
	cache: { rev: number; data: Message | undefined } | undefined
}

/** CallOpts is what a write may be told beyond its request. */
export interface CallOpts {
	/**
	 * Re-read the lists whose membership this write may have changed.
	 *
	 * On by default. Off for a caller making a run of writes who reads once
	 * when they are done -- and who then owns that read, since nothing else
	 * will make it.
	 */
	readonly revalidate?: boolean

	/**
	 * Why the write is made, for the trail to keep on every line it leaves; see
	 * [REASON_HEADER].
	 *
	 * Trimmed of surrounding space, and nothing once it is, which sends no
	 * header. One the server would refuse -- longer than [MAX_REASON] bytes, or
	 * not text -- rejects the call `InvalidArgument` before anything is sent.
	 */
	readonly reason?: string
}

/**
 * SendOpts is what a write [Queries.send] keeps may be told beyond its request.
 *
 * Not [CallOpts]: what a kept write is sent with has to be kept with it, and
 * `revalidate` would be an option taken and ignored -- the writes a drain sends
 * are followed by one re-read of each list they touched, whoever asked for
 * what.
 */
export interface SendOpts {
	/**
	 * Why the write is made, kept with it and said on every attempt to send it,
	 * by this page or a later one; see [CallOpts.reason] for what is refused.
	 * A refused reason rejects `send`, and nothing is kept.
	 */
	readonly reason?: string
}

/**
 * Write is one write [Queries.send] is holding: waiting to be sent, or refused
 * when it was.
 */
export interface Write {
	/** What it is called here, from when it was made until it is let go. */
	readonly id: string

	/** `<service>/<method>`, which is what it was made with. */
	readonly name: string

	/**
	 * The method, and undefined when this page knows no service by that name --
	 * a write kept by a deploy that had one. It waits rather than being dropped;
	 * see [QueriesOpts.services].
	 */
	readonly method: DescMethod | undefined

	/** The request, read back, and undefined wherever `method` is. */
	readonly input: Message | undefined

	readonly at: Date
	readonly presence: Presence | undefined

	/**
	 * Why it was made, as it was said -- trimmed -- and what every attempt to
	 * send it says; undefined when nothing was.
	 */
	readonly reason: string | undefined

	readonly state: 'waiting' | 'refused'

	/**
	 * What the server refused it with: the `ConnectError` a call would have
	 * thrown, details and all, so whatever reads one -- `pderr` among them --
	 * reads this the same way.
	 */
	readonly error: ConnectError | undefined
}

/** QueriesOpts is what the query layer may be told beyond its store. */
export interface QueriesOpts {
	/** Device-owned writes and a person-specific cache. Make with DeviceQueue.represent. */
	readonly representation?: Representation

	/**
	 * Services beside the entities', for a write [Queries.send] kept to one of
	 * them.
	 *
	 * Every entity's service is known already, an app's own RPCs on it
	 * included. A write to some other service is kept by name, and reading it
	 * back after a reload needs the descriptor -- which a page that has not sent
	 * through that service yet has only if it was told here.
	 */
	readonly services?: readonly DescService[]
}

/** Opts is what a query may be told beyond its request. */
export interface QueryOpts {
	/**
	 * Open the sibling `Watch` for as long as anybody is asking this, so the
	 * rows it answered with stay current without anybody polling.
	 *
	 * On by default when the service has one, this query names at least one
	 * filter, and every filter is a `ref` and nothing beside it, because the
	 * alternative is a screen that is quietly wrong and a timer somebody has to
	 * tune. Any other list is left unwatched: the server refuses a watch over
	 * the whole table, and one over anything but the rows it names, so a page
	 * that wants liveness says which rows it is about. `true` insists either
	 * way. Whether it is live now is [Entry.live].
	 */
	readonly watch?: boolean
}

/** SubscribeOpts is what one who draws a query may ask of it for as long as they do. */
export interface SubscribeOpts {
	/**
	 * Read the query again this many milliseconds after its last answer, or
	 * failure, for as long as this subscriber is there.
	 *
	 * For what a `Watch` does not reach: it is about rows that were there when
	 * it opened, so a list by anything but `ref` does not hear of a row somebody
	 * else added. This is polling, and what it shows is as old as the interval.
	 *
	 * The shortest interval of those drawing a query is the one it is read at.
	 * Nothing is read while the page is hidden, and once when it is shown again.
	 * A read that fails leaves the answer as it was, says `error`, and is
	 * followed by the next, which waits longer where the refusal says how long
	 * -- a page shown again before that is over included.
	 * Left out, or not above zero, is none.
	 */
	readonly every?: number
}

/** Meta is what a kept write remembers beside its request; see [Queued.meta]. */
interface Meta {
	/** The original represented person and cache; neither changes when the device changes operators. */
	readonly presence?: Presence
	readonly reader?: string

	/**
	 * Why it was made, as the caller said it, and absent when they said
	 * nothing. The trail is told what they said when they made it, whoever is
	 * there when it is sent.
	 */
	readonly reason?: string
}

/** Queries is every read a page has asked for, and what each of them named. */
export class Queries {
	private readonly store: Store
	private readonly representation: Representation | undefined
	private readonly queue: Writes
	private closed = false
	private readonly transport: Transport
	private readonly live = new Map<string, Live>()
	private readonly clients = new Map<DescService, Record<string, unknown>>()

	/** Which entities each method answers with a set of; see [Queries.setsOf]. */
	private readonly sets = new Map<DescMethod, ReadonlySet<string>>()

	/** Which message types are entities, by full name. */
	private readonly entities: Map<string, EntityDesc>

	/** Every service a kept write may name, by full name; see [Queries.methodOf]. */
	private readonly services = new Map<string, DescService>()

	/** The drain that is running, and the one waiting to; see [Queries.flush]. */
	private flushing: Promise<void> = Promise.resolve()
	private next: Promise<void> | undefined

	/** The timer of the wait a server asked for, while there is one; see [Queries.later]. */
	private held: unknown

	/** What [Queries.writes] last answered, and what it was answered from. */
	private seen: { of: readonly Queued[]; v: readonly Write[] } | undefined

	constructor(store: Store, transport: Transport, entities: readonly EntityDesc[], opts: QueriesOpts = {}) {
		this.store = store
		this.representation = opts.representation
		if (opts.representation && store.identity !== opts.representation.identity) {
			throw new Error('query: a represented person needs the Store identity from DeviceQueue.represent')
		}
		this.queue = opts.representation?.device.writes ?? store.writes
		this.transport = transport
		this.entities = new Map(entities.map((v) => [v.typeName, v]))

		for (const v of entities) if (v.service !== undefined) this.services.set(v.service.typeName, v.service)
		for (const v of opts.services ?? []) this.services.set(v.typeName, v)
	}

	/** Stops this person's reads and watches without discarding device-owned work. */
	close(): void {
		this.closed = true
		clearTimeout(this.held)
		this.held = undefined
		for (const v of this.live.values()) {
			v.gen++
			v.stop?.abort()
			this.still(v)
			v.off?.()
			v.listeners.clear()
			this.pace(v)
		}
		this.live.clear()
	}

	/**
	 * raw is the transport these queries are asked over, for a caller that
	 * wants the answer and **not** the bookkeeping.
	 *
	 * Everything else here puts what it read into the store, which is the
	 * point: a page asks a question and every screen holding one of those rows
	 * is right afterwards. That is exactly wrong for a caller whose subject is
	 * the store -- something showing what the server says beside what this side
	 * believes would make the two agree by looking at them.
	 *
	 * So it hands over the transport rather than a method to call: what to do
	 * with it is `createClient`, and nothing here is in the way -- including
	 * [IDENTITY_HEADER]. A call made through it is asked as whoever the
	 * transport carries, and is not bound to this store.
	 */
	get raw(): Transport {
		return this.transport
	}

	/**
	 * get answers with the entry for one query, starting it if nobody has.
	 *
	 * The same request twice is the same entry: `keyOf` is the method and the
	 * request, so two components showing the same thing make one call.
	 */
	get<I extends DescMessage, O extends DescMessage>(
		method: DescMethodUnary<I, O>,
		input: MessageInitShape<I>,
		opts: QueryOpts = {},
	): Entry<MessageShape<O>> {
		if (this.closed) throw new Error('query: these queries are closed')
		// Created before it is keyed, so that two callers who wrote the same
		// request differently -- one leaving a default out -- ask one question.
		const req = create(method.input, input) as Message
		const k = keyOf(method, req)

		let v = this.live.get(k)
		if (v === undefined) {
			v = {
				key: k,
				method: method as DescMethod,
				input: req,
				entry: { key: k, state: 'pending', data: undefined, error: undefined, rev: 0 },
				opts,
				refs: [],
				res: undefined,
				listeners: new Map(),
				off: undefined,
				idle: false,
				wait: LEAST,
				waiting: undefined,
				parked: false,
				settling: undefined,
				tried: { credential: false, atOnce: false },
				over: undefined,
				gen: 0,
				read: undefined,
				pacing: undefined,
				stop: undefined,
				cache: undefined,
			}
			this.live.set(k, v)

			// What this query answered last time the page was open, if the
			// store was given a mirror and has been hydrated. It is settled
			// **before** the read behind it starts, so a component that just
			// mounted draws its list on its first frame rather than a spinner
			// for something the tab had a second ago.
			this.restore(v)
			void this.run(v)
		}

		return v.entry as Entry<MessageShape<O>>
	}

	/**
	 * call makes a write and puts what it answered with into the store.
	 *
	 * This is the read path run backwards, and for the same reason. A write
	 * answers with the row it wrote, so absorbing it means **every place
	 * showing that row is right immediately** -- the form that submitted it,
	 * the list it is in, the header counting them -- without any of them being
	 * told, and without waiting for a `Watch` to come back around.
	 *
	 * What the answer cannot say is that a set changed. A row that was just
	 * created belongs in lists whose answers were settled before it existed,
	 * and no amount of reading the response reveals which. So after a write the
	 * lists over the entities it touched are read again -- only the ones
	 * somebody is drawing, since a query at rest re-reads when it is drawn
	 * again anyway.
	 *
	 * Deciding that locally instead -- inserting the row into the list it looks
	 * like it belongs in -- would mean evaluating the server's filter and the
	 * server's order against a partial copy, and being confidently wrong about
	 * a page boundary. The re-read is a round trip and it is the true answer.
	 *
	 * A removal is the one write whose answer names no row -- `Erase` answers
	 * with whether this call erased, not with what it erased -- so the subject
	 * is read from the request: `Erase` names a row, and a row erased is gone
	 * here at once. Anything else that removes -- an app's own `Deactivate` --
	 * says so with `store.apply`.
	 *
	 * A write may say why it is made, in `opts.reason`; see [REASON_HEADER].
	 * The reads this layer makes after it -- the lists read again -- say
	 * nothing: they are not the write, and the trail keeps no line of them.
	 */
	async call<I extends DescMessage, O extends DescMessage>(
		method: DescMethodUnary<I, O>,
		input: MessageInitShape<I>,
		opts: CallOpts = {},
	): Promise<MessageShape<O>> {
		return this.made(method, input, opts)
	}

	/** made is [Queries.call], over `over` where it is not these queries' own transport. */
	private async made<I extends DescMessage, O extends DescMessage>(
		method: DescMethodUnary<I, O>,
		input: MessageInitShape<I>,
		opts: CallOpts,
		over?: Transport,
	): Promise<MessageShape<O>> {
		const reason = reasonOf(opts.reason)
		const req = create(method.input, input) as Message
		const res = (await this.invoke(method as DescMethod, req, saying(this.said(), reason), over)) as Message

		if (this.closed || this.store.writes.closed) throw new ConnectError('query: this operator is done', Code.Canceled)
		const touched = this.landed(method as DescMethod, req, res)
		if (opts.revalidate !== false) this.revalidate(touched)
		this.answered()
		this.resume()

		return res as MessageShape<O>
	}

	/**
	 * send is [Queries.call] for a write that may have to wait for a
	 * connection, and it answers once the write is **kept** -- not once it is
	 * made.
	 *
	 *   const id = pdid.newId(RobotDomain).bytes
	 *   await queries.send(RobotService.method.add, { id, tenant, alias })
	 *
	 * The write goes to the store's mirror first, so a page closed a moment
	 * later still has it, and is then tried. Answered, it lands the way a
	 * call's answer does. Not answered -- no network, or a server that is not
	 * there -- it waits, and the ones made after it wait behind it, so they are
	 * sent in the order they were made. Refused, it stays in [Queries.writes]
	 * with the error the call would have thrown, until somebody lets it go.
	 *
	 * # The same write, however many times it is sent
	 *
	 * An answer can be lost on the way back, and the write is then sent again.
	 * So what is worth queueing is a write that is the same write twice, and an
	 * `Add` that names its row is the case this knows: the identifier is minted
	 * here, the second `Add` is refused `AlreadyExists`, and the row is read by
	 * that identifier instead -- which is the answer the first one never got.
	 * An `AddMany` whose every item names its row is that many of them, read
	 * back a row at a time. An `Erase` is the same write by nature. A `Patch` that names the version it
	 * read is refused the second time, which is right about the row and wrong
	 * about the write; and an app's own RPC is the same write twice when its
	 * request carries an identifier the server knows it by.
	 *
	 * Whether a request may name its row is the server's to say, and the
	 * app's to decide: `pd.Minter()` keeps an identifier of the right domain,
	 * and an app that writes its own minter may refuse one or replace it.
	 * Refused, a queued `Add` is a refused write. Replaced, the answer this
	 * relies on never comes -- the second `Add` makes a second row. And what
	 * this side mints has to be what that minter accepts, which is the app's
	 * to keep in step as well.
	 *
	 * # When it is sent
	 *
	 * Now, and then whenever anything answers: a read that came back is a
	 * connection that came back. A page that would like to try sooner -- on the
	 * browser's `online`, say -- calls [Queries.flush].
	 *
	 * # Who it is sent as
	 *
	 * The caller the store is for, and nobody else. The transport carries
	 * whoever it carries **when the write is sent**, not when it was made: a
	 * page holding a bearer token for one person sends as that person either
	 * way, and a credential every page of the origin shares -- a cookie -- is
	 * whoever signed in last, in any tab. So the write says whose store it is
	 * from, as every call here does, and a server that can tell serves it only
	 * as them: under somebody else's session it is refused `Unauthenticated`,
	 * and waits.
	 *
	 * Waits, and is not refused, because `Unauthenticated` is about the
	 * credential and not about the write. A session that idles out while the
	 * page is offline -- which is the page this is for -- is the same caller
	 * once they sign in again, and the store opened then is this one: what was
	 * waiting goes, as them. A write is let go only when they sign out, with
	 * [Store.forget] -- in every page holding this store, since a cookie is
	 * every page's -- after which it keeps nothing and sends nothing.
	 *
	 * # What it will not keep
	 *
	 * A request that sets a field its entity declares a secret, since a write
	 * that waits is kept on disk and the secret would wait there in the clear.
	 * That is refused here, before anything is kept; send it with
	 * [Queries.call]. It is read off the entity whose service the method is on,
	 * so a secret in an RPC of the app's own -- a password, a token -- is not
	 * seen, and keeping those out of a queue is the app's.
	 *
	 * And a patch document to such an entity, whatever it names: an `Apply`
	 * says what it writes in terms only the server reads, so nothing here can
	 * tell that it leaves the secret alone.
	 *
	 * # Why it was made
	 *
	 * Said in `opts.reason`, and kept with the write, so every attempt to send
	 * it says the same -- a reload and a later deploy of the page included --
	 * and nothing else: the `Get` that asks whether an `Add` already landed is
	 * a read, and says nothing. A reason the server would refuse is refused
	 * here, before anything is kept: kept, it would be a write that can only
	 * ever be refused, found out when the page is back online and the person
	 * who wrote it may have gone.
	 */
	async send<I extends DescMessage, O extends DescMessage>(
		method: DescMethodUnary<I, O>,
		input: MessageInitShape<I>,
		opts: SendOpts = {},
	): Promise<Write> {
		if (this.closed || this.store.writes.closed) throw new Error('query: this operator is done')
		const reason = reasonOf(opts.reason)
		const req = create(method.input, input)
		this.refuseSecret(method as DescMethod, req)
		this.services.set(method.parent.typeName, method.parent)

		const meta: Meta = {
			...(this.representation ? { presence: this.representation.presence, reader: this.store.identity } : {}),
			...(reason === undefined ? {} : { reason }),
		}
		const v: Queued<Meta> = {
			id: mint(),
			method: nameOf(method as DescMethod),
			input: toBinary(method.input, req),
			at: Date.now(),
			...(Object.keys(meta).length === 0 ? {} : { meta }),
		}
		await this.queue.add(v)

		void this.flush().catch(() => {})

		return this.writeOf(v)
	}

	/**
	 * writes is every write [Queries.send] is holding, in the order they were
	 * made, **now** -- the same array until one is kept, sent or refused.
	 */
	writes(): readonly Write[] {
		const of = this.queue.all()
		if (this.seen?.of === of) return this.seen.v

		const v = of.filter((w) => this.owns(w)).map((w) => this.writeOf(w))
		this.seen = { of, v }

		return v
	}

	/** subscribeWrites tells `cb` when [Queries.writes] would answer differently. */
	subscribeWrites(cb: () => void): () => void {
		return this.representation?.device.subscribe(cb) ?? this.store.subscribe([WRITES], cb)
	}

	/**
	 * flush sends what is waiting, in order, and answers when it has sent what
	 * it can.
	 *
	 * One at a time per store, across every page of the origin where the
	 * platform has Web Locks: two tabs open on one store both hold its queue,
	 * and a write is an effect, so only one of them may be sending it. The one
	 * that holds the lock reads the queue from the mirror before it starts, so
	 * what another tab sent is not sent again and what another tab kept is
	 * sent.
	 *
	 * Nothing is sent while a wait the server asked for is on: the queue is sent
	 * when it is over, whoever asks in between. The wait is kept with the queue,
	 * so it holds for every page on the store, whichever of them was told, and
	 * one that asked meanwhile sends the queue when that page has closed.
	 *
	 * Rejects only when the mirror does. What the server says lands in
	 * [Queries.writes], not here.
	 */
	flush(): Promise<void> {
		if (this.next !== undefined) return this.next

		const next = this.flushing.then(() => {
			this.next = undefined

			return exclusive(this.lockName(), () => this.drain())
		})
		this.next = next
		this.flushing = next.catch(() => {})

		return next
	}

	/**
	 * dismiss lets a write go: a refused one somebody has read, or a waiting
	 * one taken back before it was sent.
	 *
	 * Under the same lock as sending, so a write is either sent or let go and
	 * never both. And read back first, as for sending: another page may have
	 * been told to wait since, and the write may be the one that says so; see
	 * [Writes.drop].
	 */
	dismiss(id: string): Promise<void> {
		return exclusive(this.lockName(), async () => {
			await this.queue.reload()
			await this.queue.drop(id)
		})
	}

	/**
	 * subscribe tells `cb` when this query's answer changes -- because it
	 * arrived, or because one of the rows it named did.
	 *
	 * What is in `opts` is this subscriber's and ends with it, unlike the
	 * [QueryOpts] of [Queries.get], which are of whoever asked first.
	 */
	subscribe(key: string, cb: () => void, opts: SubscribeOpts = {}): () => void {
		const v = this.live.get(key)
		if (v === undefined) return () => {}

		const first = v.listeners.size === 0
		v.listeners.set(cb, opts.every !== undefined && opts.every > 0 ? opts.every : Infinity)
		if (first) this.wake(v)
		this.pace(v)

		return () => {
			v.listeners.delete(cb)
			if (v.listeners.size === 0) this.rest(v)
			this.pace(v)
		}
	}

	/**
	 * forget drops a query's answer so the next ask goes to the server.
	 *
	 * Rarely what is wanted. A row on screen and watched is not stale -- the
	 * server says when it changes -- so this is for the ones nothing is
	 * watching, and for "I have a reason to believe the world moved".
	 *
	 * It asks for the stream again too, where the server refused one: a page
	 * that signed in again, or was granted something, and makes no other call
	 * says so with this.
	 */
	forget(method?: DescMethod, input?: Message): void {
		for (const w of [...this.live.values()]) {
			if (method !== undefined && w.method !== method) continue
			if (input !== undefined && method !== undefined && w.key !== keyOf(method, input)) continue

			w.cache = undefined
			if (w.over === 'refused') w.over = undefined
			this.store.setBlob(w.key, undefined)
			void this.run(w)
		}
	}

	/**
	 * run makes the call and writes what comes back.
	 *
	 * Numbered, because a query is read again for reasons that overlap -- a
	 * write landed, a stream reopened, a rested page came back -- and two reads
	 * in flight answer in whatever order the network chose. The rows are safe
	 * either way, since the store orders them by version; the **membership** is
	 * not, so the older read stands down rather than settling an answer that
	 * has already been superseded.
	 *
	 * `again` is a read this layer makes by itself, to open a stream again or
	 * because an interval was over. It is a query's own business and no evidence
	 * for the others; see [Queries.answered].
	 */
	private async run(v: Live, again = false): Promise<void> {
		const gen = ++v.gen

		// This read is the asking it was parked for.
		if (v.parked) this.still(v)

		// The next is planned once this one is over.
		v.read = undefined
		this.pace(v)

		let answered = false
		let wait = 0
		try {
			const res = (await this.invoke(v.method, v.input)) as Message
			answered = true
			if (!again) this.answered(v)
			this.resume()
			if (gen !== v.gen) return

			// Into the store first, so the rows exist before anything reads
			// them, and the entry names them afterwards.
			v.refs = this.absorb(v.method.output, res, this.asked(v.method, v.input))
			v.res = res

			this.settle(v, 'ok', undefined)
			this.watch(v)
		} catch (err) {
			if (gen !== v.gen) return
			wait = retryAfter(err) ?? 0

			// Only a read nothing is open behind, and only the server's failure:
			// a stream that is still open says when it ends, and an answer this
			// side could not take is the same answer next time.
			const mine = !answered && v.stop === undefined && this.watched(v) !== undefined

			// The answer of a query that was live stays on screen through a
			// server that is restarting, and says it is not live. Replacing it
			// with an error for each read a deploy refuses would blank a page
			// every time one goes out.
			if (!(mine && v.entry.live === false && fateOf(err) === 'wait')) this.settle(v, 'error', err)
			if (mine) this.lost(v, err, true)
		} finally {
			if (gen === v.gen) {
				v.read = Date.now() + wait
				this.pace(v)
			}
		}
	}

	/**
	 * pace plans the next read of a query somebody asked to have read every so
	 * often, in place of the one planned before; see [SubscribeOpts.every].
	 *
	 * Called whenever what it goes by has moved: a read began or was over, or
	 * who is drawing it changed. While a read is on its way there is nothing to
	 * plan, so a server slower than the interval is asked one read at a time.
	 *
	 * A page shown again is read at once, unless the last read was refused with
	 * a wait that is not over: then the next is where it would have been had the
	 * page stayed.
	 */
	private pace(v: Live): void {
		v.pacing?.()
		v.pacing = undefined

		const every = Math.min(...v.listeners.values())
		const read = v.read
		if (read === undefined || every === Infinity) return

		const again = () => {
			if (!this.store.writes.closed) void this.run(v, true)
		}
		const page = typeof document === 'undefined' ? undefined : document
		const hidden = page?.visibilityState === 'hidden'
		const id = hidden ? undefined : setTimeout(again, Math.min(Math.max(read + every - Date.now(), 0), MAX_WAIT))
		const turned = () => (hidden && Date.now() >= read ? again() : this.pace(v))

		page?.addEventListener('visibilitychange', turned)
		v.pacing = () => {
			clearTimeout(id)
			page?.removeEventListener('visibilitychange', turned)
		}
	}

	/**
	 * landed is the answer to a write put where everything reading will see
	 * it, and answers with the entities whose lists it may have moved.
	 *
	 * A removal is the one write whose answer names no row -- see
	 * [Queries.call] -- so its subject is read from the request.
	 */
	private landed(method: DescMethod, req: Message, res: Message): Set<string> {
		const touched = new Set<string>()
		for (const r of this.absorb(method.output, res, this.asked(method, req))) touched.add(r.typeName)

		const gone = this.erased(method, req)
		if (gone !== undefined) {
			// The identifier is there only when the row was named by one. A ref
			// by slug says which row to the server and not to this, and the
			// re-read after is what takes it off the screen.
			if (gone.id !== undefined) this.store.apply(gone.typeName, [{ id: gone.id }])
			touched.add(gone.typeName)
		}

		return touched
	}

	/**
	 * drain sends every write that is waiting, in order, and stops at the first
	 * the server did not judge -- not answered, or refused for the credential
	 * it carried or for how many calls there were, rather than for what it
	 * asked. The rest would not be judged
	 * either, and would arrive out of order if they were.
	 *
	 * A refused write does not stop it. The server judged that one, and the
	 * next is judged on its own; one that needed the refused one to have
	 * happened is refused for that, which is what it should say.
	 *
	 * The lists are read again **once**, when it stops, over every entity the
	 * writes touched: a replay of two hundred writes made in a basement is one
	 * re-read of each list on screen, not two hundred.
	 */
	private async drain(): Promise<void> {
		const q = this.queue

		// The caller is done, and whatever another page left on the mirror
		// since is theirs to send, not this page's -- which no longer knows
		// who it would be sending as.
		if (this.closed || q.closed) return

		// The server said when to ask again, and [Queries.later] does.
		if (this.held !== undefined) return

		// Another page on this store may have sent some of these, or kept more.
		await q.reload()

		// Or been told to wait, which holds for this one too. It asks again
		// then as well, since the page that was told may be gone by that time.
		const wait = q.wait()
		if (wait > 0) {
			this.later(wait)
			return
		}

		const touched = new Set<string>()
		let sent = false
		try {
			for (const w of q.all()) {
				if (w.refused !== undefined) continue

				// Let go since the loop began: dismissed, or the caller is
				// done -- and sending what a caller who has gone wrote, under
				// whatever credential the transport carries now, is the one
				// thing this must not do.
				if (this.closed) return
				if (!q.has(w.id)) continue

				// Left waiting rather than dropped: a later deploy, or a page
				// told about the service, can still send it.
				const method = this.methodOf(w.method)
				if (method === undefined) continue

				let req: Message
				try {
					req = fromBinary(method.input, w.input) as Message
				} catch (err) {
					await q.refuse(w.id, {
						code: Code.DataLoss,
						message: `the request no longer reads as a ${method.input.typeName}: ${String(err)}`,
						details: [],
					})
					continue
				}

				if (this.representation && (!metaOf(w)?.presence || !metaOf(w)?.reader)) {
					await q.refuse(w.id, { code: Code.DataLoss, message: 'device write has no original presence', details: [] })
					continue
				}
				const got = await this.attempt(method, req, this.said(w), metaOf(w)?.reason)
				if (got === undefined) return
				if (got instanceof ConnectError) {
					await q.refuse(w.id, refusalOf(got))
					continue
				}

				sent = true

				// Let go before it lands, so that a page closed in between
				// sends it again -- which an `Add` with its own identifier
				// survives -- rather than keeping a write that happened.
				await q.drop(w.id)
				// An answer for A must never populate B's cache, including an Add retry's Get.
				if (!this.closed && !this.store.writes.closed && this.owns(w)) {
					for (const t of this.landed(method, req, got)) touched.add(t)
				}
			}
		} finally {
			this.revalidate(touched)
			if (sent) this.answered()
		}
	}

	/**
	 * attempt sends one write, and answers with the answer, with the refusal,
	 * or with nothing when nobody judged it.
	 *
	 * The write says why it was made, and only the write: [Queries.already]
	 * is handed the headers without it, since what it sends is a `Get`: a read,
	 * which leaves no line for a reason to be kept on, and which the caller did
	 * not make -- this layer asks it to find out what became of their write.
	 */
	private async attempt(
		method: DescMethod,
		req: Message,
		headers: Record<string, string>,
		reason: string | undefined,
	): Promise<Message | ConnectError | undefined> {
		try {
			return (await this.invoke(method, req, saying(headers, reason))) as Message
		} catch (err) {
			if (unjudged(err)) {
				await this.hold(err)
				return undefined
			}

			const e = ConnectError.from(err)
			if (e.code !== Code.AlreadyExists) return e

			const was = await this.already(method, req, headers)
			if (was === null) return undefined

			return was ?? e
		}
	}

	/**
	 * already is the row an `Add` made the last time it was sent, when it was --
	 * undefined when it was not, and null when that could not be asked.
	 *
	 * `AlreadyExists` is the one refusal that can mean "this already
	 * happened", and it can as well mean a slug somebody else holds. So the row
	 * is read by the identifier this side minted: there, it is the answer the
	 * first send never got; not there, the refusal was about something else and
	 * stands.
	 *
	 * An `AddMany` is every row it names or none of them, so it happened only
	 * if each of its rows is there -- each read as its `Add` would be, and one
	 * that names none, or is not there, is a refusal that stands.
	 */
	private async already(method: DescMethod, req: Message, headers: Record<string, string>): Promise<Message | undefined | null> {
		if (method.name === 'AddMany') {
			const add = method.parent.methods.find((m) => m.name === 'Add' && m.methodKind === 'unary')
			const items = itemsOf(method, req)?.items
			if (add === undefined || items === undefined || items.length === 0) return undefined

			const rows: Message[] = []
			for (const item of items) {
				const was = await this.already(add, item, headers)
				if (was === undefined || was === null) return was

				rows.push(was)
			}

			return create(method.output, { items: rows } as never) as Message
		}
		if (method.name !== 'Add') return undefined

		const id = (req as unknown as { id?: unknown }).id
		if (!(id instanceof Uint8Array) || id.length === 0) return undefined

		const get = method.parent.methods.find((m) => m.name === 'Get' && m.methodKind === 'unary')
		if (get === undefined) return undefined

		try {
			const ref = create(get.input, { ref: { key: { case: 'id', value: id } } } as never) as Message

			return (await this.invoke(get, ref, headers)) as Message
		} catch (err) {
			if (!unjudged(err)) return undefined

			await this.hold(err)
			return null
		}
	}

	/**
	 * hold keeps the queue where it is for as long as the refusal says to wait,
	 * and sends it after.
	 *
	 * Kept with the queue, because the next to send may be another page; see
	 * [Writes.hold].
	 */
	private async hold(err: unknown): Promise<void> {
		const asked = retryAfter(err)
		if (asked === undefined) return

		const ms = Math.min(asked, MAX_WAIT)
		const from = Date.now()
		this.later(ms)
		await this.queue.hold({ from, until: from + ms })
	}

	/**
	 * later sends the queue in `ms`, and nothing from here before that.
	 *
	 * On a timer and not on the next call that comes back, as [Queries.resume]
	 * is: a page that is rate-limited is online, and may make no other call.
	 */
	private later(ms: number): void {
		if (this.closed || this.held !== undefined) return

		this.held = setTimeout(() => {
			this.held = undefined
			void this.flush().catch(() => {})
		}, Math.min(ms, MAX_WAIT))
	}

	/**
	 * refuseSecret throws for a request that sets a field the method's entity
	 * declares a secret; see [Queries.send].
	 *
	 * By name, because that is what a request has of its entity: the contract
	 * carries an entity's fields under their own names, and not their options.
	 *
	 * Except for a patch, which is refused by what it is. A `patch.Patch` names
	 * what it writes by field number, by name, by JSON name, as whichever member
	 * of a oneof happens to be set, or as a whole message assigned at once --
	 * and the server's `Apply` maps every one of those onto the entity's
	 * columns, the secret ones included. Telling here that a document leaves a
	 * secret alone would be reading it as the server does, and a reading that
	 * misses one shape keeps a secret on disk; so a patch to an entity that
	 * keeps one waits for nobody, and goes with [Queries.call].
	 */
	private refuseSecret(method: DescMethod, req: Message): void {
		// An `AddMany` carries the request of an `Add` for each row it writes,
		// and a secret one of them sets would wait on disk the same as one a
		// request of its own did.
		const many = itemsOf(method, req)
		const asked: [DescMessage, Message][] =
			many === undefined ? [[method.input, req]] : many.items.map((v) => [many.desc, v])

		const patch = method.input.fields.find((f) => f.fieldKind === 'message' && f.message.typeName === PATCH)

		for (const e of this.entities.values()) {
			if (e.service?.typeName !== method.parent.typeName) continue

			const secrets = e.secrets ?? []
			if (secrets.length > 0 && patch !== undefined && isFieldSet(req, patch)) {
				throw new Error(
					`query: ${nameOf(method)} carries a patch, and ${e.typeName} keeps ${secrets.join(', ')} secret; ` +
						'a write that waits is kept on disk, so this one goes with call()',
				)
			}

			for (const [desc, m] of asked) {
				for (const name of secrets) {
					const f = desc.fields.find((v) => v.localName === name)
					if (f === undefined || !isFieldSet(m, f)) continue

					throw new Error(
						`query: ${nameOf(method)} sets ${name}, which ${e.typeName} keeps secret; ` +
							'a write that waits is kept on disk, so this one goes with call()',
					)
				}
			}
		}
	}

	/**
	 * resume sends what is waiting, once a call has shown there is somebody to
	 * send it to.
	 */
	private resume(): void {
		if (!this.queue.all().some((w) => w.refused === undefined)) return

		void this.flush().catch(() => {})
	}

	/** methodOf is the unary method a kept write names, if this page has it. */
	private methodOf(name: string): DescMethod | undefined {
		const at = name.lastIndexOf('/')
		if (at < 0) return undefined

		const m = this.services.get(name.slice(0, at))?.methods.find((v) => v.name === name.slice(at + 1))

		return m?.methodKind === 'unary' ? m : undefined
	}

	/** writeOf is a kept write as a page reads one. */
	private writeOf(v: Queued): Write {
		const method = this.methodOf(v.method)

		let input: Message | undefined
		if (method !== undefined) {
			try {
				input = fromBinary(method.input, v.input) as Message
			} catch {
				input = undefined
			}
		}

		return {
			id: v.id,
			name: v.method,
			method,
			input,
			at: new Date(v.at),
			presence: metaOf(v)?.presence,
			reason: metaOf(v)?.reason,
			state: v.refused === undefined ? 'waiting' : 'refused',
			error: v.refused === undefined ? undefined : errorOf(v.refused),
		}
	}

	private owns(write: Queued): boolean {
		const presence = this.representation?.presence
		const was = metaOf(write)
		return presence === undefined || (was?.reader === this.store.identity &&
			was.presence?.reference === presence.reference && was.presence.subject === presence.subject)
	}

	/** lockName is what one store's sending is serialized on, across pages. */
	private lockName(): string {
		return this.representation ? `payday-queue/${this.representation.device.name}/writes` : `payday/${this.store.name}/writes`
	}

	private async invoke(method: DescMethod, input: Message, headers = this.said(), over?: Transport): Promise<unknown> {
		if (this.closed) throw new ConnectError('query: these queries are closed', Code.Canceled)
		let client = over === undefined ? this.clients.get(method.parent) : createClient(method.parent, over) as unknown as Record<string, unknown>
		if (client === undefined) {
			client = createClient(method.parent, this.transport) as unknown as Record<string, unknown>
			this.clients.set(method.parent, client)
		}

		const f = client[method.localName] as (v: Message, o: CallOptions) => Promise<unknown>

		return f(versioned(method.input, input, this.entities), { headers })
	}

	/** said is what every call made here says of its store; see [IDENTITY_HEADER]. */
	private said(write?: Queued): Record<string, string> {
		const representation = this.representation
		if (!representation) return { [IDENTITY_HEADER]: this.store.identity }
		const presence = (write && metaOf(write)?.presence) ?? representation.presence
		return {
			[IDENTITY_HEADER]: representation.device.identity,
			'payday-presence': presence.reference,
			'payday-subject': presence.subject,
			...(write ? { 'payday-recorded': new Date(write.at).toISOString() } : {}),
		}
	}

	/**
	 * asked is what a request asked of the rows its reply carries: the select
	 * it was sent with -- by [versioned], so with the version too -- or
	 * undefined for a request that carried none, which the server answers
	 * with everything.
	 */
	private asked(method: DescMethod, req: Message): Selected | undefined {
		const f = method.input.fields.find((v) => v.localName === 'select')
		if (f?.fieldKind !== 'message') return undefined

		const sent = versioned(method.input, req, this.entities)
		if (!isFieldSet(sent, f)) return undefined

		return { schema: f.message, select: (sent as unknown as Record<string, Message>)['select']! }
	}

	/**
	 * absorb writes every entity a response carried into the store, told what
	 * the request asked of it, and answers with what it named.
	 *
	 * The order is the response's, because that is the order the server chose
	 * and it is the only one that means anything -- a page shows a list in the
	 * order a `List` answered, sorted by a key the server has an index for.
	 *
	 * A select is about the entity it is named for, `<Entity>Select`, which is
	 * how the generator writes it and how [versioned] reads it. A row of any
	 * other entity in the reply is written as everything: a select says
	 * nothing of it.
	 */
	private absorb(desc: DescMessage, v: Message, asked: Selected | undefined): { typeName: string; id: string }[] {
		const refs: { typeName: string; id: string }[] = []

		const walk = (d: DescMessage, m: Message): void => {
			const entity = this.entities.get(d.typeName)
			if (entity !== undefined) {
				const id = key((m as unknown as { id?: Uint8Array }).id)
				if (id !== '') {
					const of = asked?.schema.typeName === `${d.typeName}Select` ? asked : undefined
					this.store.answer(d.typeName, of, m)
					refs.push({ typeName: d.typeName, id })
				}

				return
			}

			for (const f of d.fields) {
				const at = messageOf(f)
				if (at === undefined) continue

				const got = (m as unknown as Record<string, unknown>)[f.localName]
				if (got === undefined || got === null) continue

				if (f.fieldKind === 'list') {
					for (const w of got as Message[]) walk(at, w)
				} else {
					walk(at, got as Message)
				}
			}
		}

		walk(desc, v)

		return refs
	}

	/**
	 * data is the answer with its rows read from the store.
	 *
	 * Cached on `rev`, which is what `useSyncExternalStore` needs: a snapshot
	 * that is the same object until something actually changed, or React
	 * renders forever.
	 */
	private materialize(v: Live): Message | undefined {
		if (v.res === undefined) return undefined
		if (v.cache !== undefined && v.cache.rev === v.entry.rev) return v.cache.data

		const rebuild = (d: DescMessage, m: Message): Message | undefined => {
			if (this.entities.has(d.typeName)) {
				const id = key((m as unknown as { id?: Uint8Array }).id)

				// The store's copy when there is one, and what arrived when
				// there is not: a neighbour that came back as a reference was
				// never written, and dropping it would lose which row it names.
				// Undefined only when a `Watch` said the row is gone.
				const row = this.store.row(d.typeName, id)
				if (row === undefined) return this.store.desc(d.typeName).version === undefined ? m : undefined

				return this.store.message(d.typeName, row)
			}

			const init: Record<string, unknown> = { ...(m as unknown as Record<string, unknown>) }
			for (const f of d.fields) {
				const at = messageOf(f)
				if (at === undefined) continue

				const got = init[f.localName]
				if (got === undefined || got === null) continue

				if (f.fieldKind === 'list') {
					init[f.localName] = (got as Message[])
						.map((w) => rebuild(at, w))
						.filter((w): w is Message => w !== undefined)
				} else {
					init[f.localName] = rebuild(at, got as Message)
				}
			}

			return create(d, init as never)
		}

		const data = rebuild(v.method.output, v.res)
		v.cache = { rev: v.entry.rev, data }

		return data
	}

	/**
	 * restore is what this query answered the last time the page was open.
	 *
	 * The answer is kept as the bytes of the response it was, beside the rows
	 * and under the same credential -- see [Store.blob]. Which is the whole
	 * trick: the rows came back with [Store.hydrate], so restoring the
	 * **order and the membership** is what is left, and that is exactly a
	 * response.
	 *
	 * It is as old as the tab that wrote it, and it is drawn as though it were
	 * true, because [Queries.run] is already on its way behind it. A row it
	 * names that has since been erased is on screen for one round trip; that is
	 * what "cached" costs, and it is the same bargain [Queries.rest] makes.
	 */
	private restore(v: Live): void {
		const held = this.store.blob(v.key)
		if (held === undefined) return

		try {
			const res = fromBinary(v.method.output, held) as Message
			v.refs = this.absorb(v.method.output, res, this.asked(v.method, v.input))
			v.res = res
		} catch {
			// Bytes that no longer decode, which is a response message whose
			// shape moved under a mirror the entity stamp did not cover. Drop
			// it and wait for the read, which is where this would have ended up
			// anyway.
			this.store.setBlob(v.key, undefined)

			return
		}

		this.settle(v, 'ok', undefined)
	}

	/** settle moves an entry on and tells whoever is drawing it. */
	private settle(v: Live, state: State, error: unknown): void {
		this.resubscribe(v)

		// Kept for the next time this page is opened, and kept only when there
		// is something to keep: an error is not an answer, and a query that
		// failed should ask again rather than draw what it managed last week.
		if (state === 'ok' && v.res !== undefined) {
			this.store.setBlob(v.key, toBinary(v.method.output, v.res))
		}

		this.renew(v, { state, error, rev: v.entry.rev + 1 })
	}

	/**
	 * renew is a new entry with what changed in it, told to whoever is drawing
	 * it. A new one each time, because that is how a framework sees a change.
	 *
	 * `data` is a getter over the live entry, so that reading it re-reads the
	 * store, and is cached on `rev` inside -- so an entry only [Entry.live]
	 * changed in answers with the same object it did.
	 */
	private renew(v: Live, change: Partial<Pick<Entry, 'state' | 'error' | 'live' | 'rev'>>): void {
		const { key, state, error, live, rev } = v.entry
		v.entry = Object.defineProperty({ key, state, error, live, rev, ...change }, 'data', {
			get: () => this.materialize(v),
			enumerable: true,
		}) as Entry

		for (const cb of [...v.listeners.keys()]) cb()
	}

	/** show says whether the answer is live, when that changed. */
	private show(v: Live, live: boolean | undefined): void {
		if (v.entry.live !== live) this.renew(v, { live })
	}

	/**
	 * resubscribe points this entry at the rows it now names.
	 *
	 * A row leaving the answer stops mattering to it, which is why the whole
	 * subscription is replaced rather than added to: an entry that kept every
	 * row it ever saw would redraw for rows it no longer shows.
	 */
	private resubscribe(v: Live): void {
		v.off?.()

		const keys: Key[] = v.refs.map((r) => this.store.rowKey(r.typeName, r.id))
		v.off = this.store.subscribe(keys, () => this.renew(v, { rev: v.entry.rev + 1 }))
	}

	/**
	 * watched is the sibling `Watch` this query is kept current by, and nothing
	 * for one that is not.
	 *
	 * The sibling is found rather than named: a service that answers a `List`
	 * over filters answers a `Watch` over filters of the same type, so the
	 * request is the query's own. That is a payday shape rather than a general
	 * one, and this is payday's package.
	 *
	 * Only over filters that each name a row by `ref`, which is what a
	 * generated `Watch` takes: it is about the rows its filters name, resolved
	 * when it opens, and it refuses a filter that names none -- a tenant, an
	 * edge, a field -- though the `List` beside it takes it. Opened over one, it
	 * is a call made to be refused, and a query that says it is not live when
	 * nothing is wrong with it. So such a list is not watched, as a filterless
	 * one is not, and is current by the re-reads a write of this client's makes.
	 * So is one whose filter bounds a range, beside its `ref` or not, which the
	 * `Watch` refuses as well.
	 */
	private watched(v: Live): DescMethod | undefined {
		if (v.opts.watch === false || v.over !== undefined) return undefined

		const m = siblingWatch(v.method)
		if (m === undefined || v.opts.watch === true) return m

		// `[]` counts as no filters, and it is the shape that actually
		// arrives: protobuf-es materializes the repeated field, so a
		// filterless list carries `filters: []` and never leaves it out. The
		// server refuses the watch either way -- a watch says which rows it
		// is about, and one that says nothing is the whole table, for as long
		// as it is open. A page that wants other people's writes live names a
		// filter; `watch: true` still insists, for a server whose `Watch`
		// takes the whole table.
		return namesRows(filtersOf(v), filterOf(m)) ? m : undefined
	}

	/**
	 * watch opens the sibling `Watch` for as long as anybody is asking this;
	 * see [Queries.watched] for which queries have one, and [Queries.lost] for
	 * what happens when it ends.
	 */
	private watch(v: Live): void {
		// At rest there is nobody to keep it current for: the last listener left
		// while the read was on its way.
		if (v.stop !== undefined || v.idle) return

		// It lost its stream a moment ago and asks again when its wait is over,
		// which a read made in between for another reason does not shorten.
		if (v.waiting !== undefined) return

		const m = this.watched(v)
		if (m === undefined) return

		const stop = new AbortController()
		v.stop = stop

		// Open and quiet is a stream that works, once the server has answered
		// it. One it has not answered is a call that is hanging, and is not
		// called live however long it hangs.
		let opened = false
		v.settling = setTimeout(() => {
			v.settling = undefined
			v.wait = LEAST
			v.tried = { credential: false, atOnce: false }
			if (opened) this.show(v, true)
		}, STEADY)

		void (async () => {
			let failed: unknown
			try {
				const client = createClient(m.parent, this.transport) as unknown as Record<string, unknown>
				const f = client[m.localName] as (
					v: Message,
					o: { signal: AbortSignal; headers: Record<string, string>; onHeader: () => void },
				) => AsyncIterable<Message>

				// **Not** `skipSnapshot`. The list answered a moment ago and the
				// stream is established a moment after that, and anything that
				// changed in between is not replayed -- a skipped snapshot
				// loses it, and the store then holds a stale row until the next
				// write happens to correct it. Which is what `skip_snapshot`
				// says in the schema, and what it is off by default for.
				//
				// The snapshot re-sends rows the list just sent. That costs a
				// message and nothing else: the store reconciles by version, so
				// an answer it already has changes nothing and tells nobody.
				const req = create(m.input, { filters: filtersOf(v) } as never)
				for await (const res of f(req, {
					signal: stop.signal,
					headers: this.said(),
					onHeader: () => {
						opened = true
						if (v.settling === undefined && !stop.signal.aborted) this.show(v, true)
					},
				})) {
					if (this.closed || this.store.writes.closed || stop.signal.aborted) return

					// It answered, so the next loss starts over rather than
					// carrying on from a wait that failures before it wound up.
					v.wait = LEAST

					const items = (res as unknown as Record<string, unknown>)['items'] as
						| { id: Uint8Array; value?: Message }[]
						| undefined
					if (items !== undefined) this.store.apply(entityOf(m), items)

					// After what it brought is in the store, and unless drawing
					// that is what made the last listener leave.
					if (!stop.signal.aborted) this.show(v, true)
				}
			} catch (err) {
				// Fall through to the same place a stream that simply ended
				// does.
				failed = err
			}

			if (stop.signal.aborted) return

			clearTimeout(v.settling)
			v.settling = undefined
			v.stop = undefined
			this.lost(v, failed, false)
		})()
	}

	/**
	 * lost is what a watched query does when nothing is keeping it current: its
	 * stream ended, or the read that would have opened one failed. `err` is
	 * undefined for a stream the server simply closed.
	 *
	 * It asks again, by running the query again, for as long as somebody is
	 * drawing it. That re-reads and re-establishes, so whatever changed while it
	 * was down is seen: the read says which rows are in the answer, and the
	 * snapshot what happened between the read and the stream.
	 *
	 * How soon is by the rule `watch --retry` has; see [fateOf] and [LEAST]. Two
	 * endings are asked about once without it, and once only until a stream has
	 * been [STEADY] again, since either could follow every stream there is:
	 *
	 *   - A stream that fell behind lost its place and not its server, so it is
	 *     opened again at once. One that falls behind every time is a page that
	 *     cannot keep up, and hurrying it is the wrong help.
	 *   - A stream ended for its credential may have outlived a token the
	 *     transport has since replaced, and the read is what finds out. Refused,
	 *     that is also what tells the page, which sees no error from a stream:
	 *     `session.tsx` asks who is signed in when a call is refused so.
	 *
	 * After that a credential is waited for; see [Queries.answered].
	 */
	private lost(v: Live, err: unknown, read: boolean): void {
		if (this.closed || this.store.writes.closed || v.idle) return

		// Asked for and never drawn, by a render that was thrown away. Nobody
		// is asking, and the first who does starts it again.
		if (v.listeners.size === 0) {
			this.rest(v)
			return
		}

		const fate = fateOf(err)

		// A refused read says nothing about the stream: the next read that is
		// answered opens it.
		if (!read) {
			if (fate === 'refused' || fate === 'absent') v.over = fate
			this.show(v, fate === 'absent' ? undefined : false)

			// Whoever was told may have stopped drawing it.
			if (v.idle) return
		}
		if (v.waiting !== undefined) return

		if (fate === 'signin') {
			if (read || v.tried.credential) {
				v.parked = true
				return
			}
			v.tried.credential = true
		} else if (fate !== 'wait') return

		if (refusedFor(err) === Reason.FellBehind && !v.tried.atOnce) {
			v.tried.atOnce = true
			this.after(v, 0)
			return
		}

		// On top of what the server asked for and not instead of it: every page
		// it refused was told the same number.
		const ms = v.wait * (0.5 + Math.random() / 2)
		v.wait = Math.min(v.wait * 2, MOST)
		this.after(v, (retryAfter(err) ?? 0) + ms)
	}

	/**
	 * after asks for the query again in `ms`, or once the browser is online if
	 * it says it is not by then.
	 *
	 * A browser can say so and be wrong -- a server on this machine, or in this
	 * page, is reachable with the network gone -- so another call that is
	 * answered is believed over it.
	 */
	private after(v: Live, ms: number): void {
		const id = setTimeout(() => {
			v.waiting = undefined
			if (this.store.writes.closed) return

			const page = globalThis as unknown as Partial<Page>
			if (typeof navigator === 'undefined' || navigator.onLine !== false || page.addEventListener === undefined) {
				void this.run(v, true)
				return
			}

			const online = () => {
				v.wait = LEAST
				void this.run(v, true)
			}
			page.addEventListener('online', online)
			v.waiting = () => page.removeEventListener?.('online', online)
			v.parked = true
		}, Math.min(ms, MAX_WAIT))
		v.waiting = () => clearTimeout(id)
	}

	/** still calls off everything a query has pending but its stream. */
	private still(v: Live): void {
		v.waiting?.()
		v.waiting = undefined
		v.parked = false
		clearTimeout(v.settling)
		v.settling = undefined
	}

	/**
	 * answered asks again for every query waiting on a credential, or on a
	 * browser that says it is offline, because a call has just been answered.
	 *
	 * Nothing tells this layer that somebody signed in: the credential is the
	 * transport's, or the browser's own cookie, and neither says when it
	 * changes. What it sees is that a call was served, which is what a new
	 * credential looks like from here.
	 *
	 * Only a call somebody made. A read this layer made to open a stream again
	 * does not count, or two queries whose reads are served and whose streams
	 * are not would each keep starting the other for ever.
	 */
	private answered(by?: Live): void {
		for (const v of [...this.live.values()]) if (v.parked && v !== by) void this.run(v, true)
	}

	/**
	 * revalidate reads again every drawn query whose set the write may have
	 * changed.
	 *
	 * "May have" is the whole of it, and it is deliberately coarse: a row
	 * created belongs to some lists over its entity, a row erased leaves some,
	 * and a row edited can cross a filter it was inside -- and the only thing
	 * that knows which is the server. So the test is on the **entity**, and it
	 * is answered from the method's output type rather than from the rows an
	 * answer happened to name, because a list that came back empty named none
	 * and is exactly the one a create should fill.
	 *
	 * Only lists. A `Get` over a ref has no membership to change: if its row
	 * moved, the store already told everything drawing it, and reading again
	 * would be a call whose answer is the row that is already on screen.
	 */
	private revalidate(touched: ReadonlySet<string>): void {
		if (touched.size === 0) return

		for (const v of [...this.live.values()]) {
			// A query at rest re-reads when somebody draws it again; see
			// [Queries.wake]. Reading it now is a call for a screen that is not
			// there, and a page that has been open a while has more of those
			// than it has visible ones.
			if (v.idle) continue

			let hit = false
			for (const t of this.setsOf(v.method)) {
				if (!touched.has(t)) continue

				hit = true
				break
			}
			if (!hit) continue

			void this.run(v)
		}
	}

	/**
	 * setsOf is the entities a method answers with a **set** of.
	 *
	 * Read off the output descriptor, so it is a property of the method and is
	 * worked out once: `RobotListResponse` carries `repeated Robot items`, and
	 * a `Get` answering with one `Robot` carries no set at all.
	 */
	private setsOf(method: DescMethod): ReadonlySet<string> {
		let got = this.sets.get(method)
		if (got !== undefined) return got

		const out = new Set<string>()
		const seen = new Set<string>()

		const walk = (d: DescMessage, inList: boolean): void => {
			const at = `${d.typeName}:${inList}`
			if (seen.has(at)) return
			seen.add(at)

			if (this.entities.has(d.typeName)) {
				if (inList) out.add(d.typeName)

				return
			}

			for (const f of d.fields) {
				const to = messageOf(f)
				if (to === undefined) continue

				walk(to, inList || f.fieldKind === 'list')
			}
		}

		walk(method.output, false)
		this.sets.set(method, out)
		got = out

		return got
	}

	/**
	 * erased is the row a removal names, and what entity it is of.
	 *
	 * By name, the way `Watch` is found: payday generates `Erase` on every
	 * entity service, taking that entity's ref and answering with whether this
	 * call erased -- naming no row. This is payday's package and that is
	 * payday's shape.
	 *
	 * The entity is read from a sibling -- `Add` and `Get` answer with it -- so
	 * that a removal whose ref this cannot resolve still says *which* lists
	 * moved.
	 */
	private erased(method: DescMethod, input: Message): { typeName: string; id?: Uint8Array } | undefined {
		if (method.name !== 'Erase') return undefined

		let typeName: string | undefined
		for (const m of method.parent.methods) {
			if (!this.entities.has(m.output.typeName)) continue

			typeName = m.output.typeName
			break
		}
		if (typeName === undefined) return undefined

		// `oneof key { bytes id = 1; ... }` -- by identifier or by slug, and
		// only the first names a row this store holds.
		const ref = input as unknown as { key?: { case?: string; value?: unknown } }
		const id = ref.key?.case === 'id' ? ref.key.value : undefined

		return id instanceof Uint8Array ? { typeName, id } : { typeName }
	}

	/**
	 * rest is what a query does when nobody is drawing it any more.
	 *
	 * The **answer stays**. What stops is the stream and the row subscription:
	 * a page that navigated away should not go on holding a `Watch` open, and
	 * nothing needs to be told about a row nobody is showing. Coming back is
	 * then instant -- the cached answer, drawn at once, with a fresh call
	 * behind it.
	 *
	 * Dropping the entry instead is the eager version, and it makes going back
	 * a spinner for something the page had a moment ago. Keeping it is what
	 * "cached" means, and [Queries.forget] is how somebody says they have a
	 * reason to believe it moved.
	 */
	private rest(v: Live): void {
		v.off?.()
		v.off = undefined
		v.stop?.abort()
		v.stop = undefined
		this.still(v)
		v.idle = true

		// Whoever draws it next is asking for the first time.
		v.wait = LEAST
		v.tried = { credential: false, atOnce: false }
		v.over = undefined
		this.show(v, undefined)
	}

	/**
	 * wake is somebody drawing a rested query again: show what is held, and
	 * find out whether it is still true.
	 */
	private wake(v: Live): void {
		if (!v.idle) return

		v.idle = false
		this.resubscribe(v)
		void this.run(v)
	}
}

/**
 * callOver is [Queries.call] made over another transport than the queries' own:
 * the answer lands in the store and the lists are read again as after any
 * write, and the writes kept for later still go where they always did.
 *
 * It is the developer panel's, for the sandbox's `dev` door, and is not
 * exported from the package.
 */
export function callOver<I extends DescMessage, O extends DescMessage>(
	queries: Queries,
	over: Transport,
	method: DescMethodUnary<I, O>,
	input: MessageInitShape<I>,
): Promise<MessageShape<O>> {
	return queries['made'](method, input, {}, over)
}

/**
 * keyOf is what makes two asks the same ask.
 *
 * The request is walked in field order rather than `JSON.stringify`d, because
 * two requests built in a different order are the same request and a page that
 * built one of them in a loop would otherwise make a second call for it.
 */
export function keyOf(method: DescMethod, input: Message): string {
	return `${method.parent.typeName}/${method.name}#${stable(input)}`
}

function stable(v: unknown): string {
	if (v === undefined || v === null) return 'null'
	if (v instanceof Uint8Array) return `b${Array.from(v, (b) => b.toString(16).padStart(2, '0')).join('')}`
	if (Array.isArray(v)) return `[${v.map(stable).join(',')}]`
	if (typeof v === 'object') {
		const es = Object.entries(v as Record<string, unknown>)
			.filter(([k]) => k !== '$typeName' && k !== '$unknown')
			.sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))

		return `{${es.map(([k, w]) => `${k}:${stable(w)}`).join(',')}}`
	}

	return typeof v === 'bigint' ? `${v}n` : JSON.stringify(v)
}

/**
 * messageOf is the message a field holds, singly or in a list, or nothing when
 * it holds neither.
 *
 * A repeated message is `fieldKind: "list"` with `listKind: "message"` rather
 * than a message field that repeats, which is the shape that made the first
 * version of this walk skip every list -- so `items` was never looked in, and a
 * `List` normalized nothing at all.
 */
/**
 * itemsOf is the `Add` requests an `AddMany` carries, and what they are, or
 * undefined for any other method.
 *
 * By name and shape, as `Erase` and `Watch` are found: the ORM generates an
 * `AddMany` beside an entity's `Add` taking its `Add` requests as `items`.
 */
function itemsOf(method: DescMethod, req: Message): { desc: DescMessage; items: Message[] } | undefined {
	if (method.name !== 'AddMany') return undefined

	const f = method.input.fields.find((v) => v.localName === 'items')
	if (f === undefined || f.fieldKind !== 'list' || f.listKind !== 'message') return undefined

	return { desc: f.message, items: (req as unknown as Record<string, Message[]>)[f.localName] ?? [] }
}

function messageOf(f: DescField): DescMessage | undefined {
	if (f.fieldKind === 'message') return f.message
	if (f.fieldKind === 'list' && f.listKind === 'message') return f.message

	return undefined
}

/**
 * unjudged is whether a failed call is one the server did not judge the write
 * by -- the only kind worth sending again.
 *
 * Unanswered, mostly. `Unavailable` is a proxy or the transport saying so.
 * `Canceled` and `DeadlineExceeded` are this side giving up, which says nothing
 * about whether the server got it. `Unknown` with a cause is a `fetch` that
 * failed, which is how connect-web reports a page with no network: the
 * `TypeError` wrapped in a ConnectError with no code of its own. And something
 * that is not a ConnectError at all is a transport that broke before it could
 * say anything.
 *
 * And `Unauthenticated`, which the server did say -- about the credential, and
 * not about the write. There was none, it had ended, or it was not the one this
 * store is for. A session that idles out while a page is offline is the case a
 * queue exists for, and the write is the same write once its caller signs in
 * again; refused now, it would be a count taken in a basement lost to a
 * timeout.
 *
 * And a refusal that says how long to wait (`google.rpc.RetryInfo`), which is
 * about how many calls there were and not about this one: a queue sent all at
 * once, when the network is back, is what meets a rate limit. The delay is what
 * tells it from the refusals of the same code that no wait answers -- a write
 * larger than the server takes stays refused.
 *
 * Anything else, the server said -- and saying it again changes nothing.
 */
function unjudged(err: unknown): boolean {
	if (!(err instanceof ConnectError)) return true
	if (retryAfter(err) !== undefined) return true

	switch (err.code) {
		case Code.Unavailable:
		case Code.Canceled:
		case Code.DeadlineExceeded:
		case Code.Unauthenticated:
			return true
		case Code.Unknown:
			return err.cause !== undefined && !(err.cause instanceof ConnectError)
		default:
			return false
	}
}

/**
 * fateOf is what a watched query does about the way its stream ended, or about
 * a read of it that failed.
 *
 * It is `worthRetrying` of `pdcmd/verb.go`, which says why: a status the
 * request itself caused is not fixed by asking again with the same words, and
 * everything else is about the server or the way to it, which come back. A
 * stream that ended with no error is the server closing it, and comes back.
 *
 * Two are told apart that a command does not have to, since it exits:
 *
 *   - `signin`, for `Unauthenticated`: not asked again on a timer, and asked
 *     again once there is another credential.
 *   - `absent`, for `Unimplemented`: this deployment publishes nothing, so the
 *     query is not one that lost its stream but one that has none.
 */
function fateOf(err: unknown): 'wait' | 'signin' | 'refused' | 'absent' {
	if (!(err instanceof ConnectError)) return 'wait'

	switch (err.code) {
		case Code.Unauthenticated:
			return 'signin'
		case Code.Unimplemented:
			return 'absent'
		case Code.InvalidArgument:
		case Code.NotFound:
		case Code.PermissionDenied:
		case Code.FailedPrecondition:
			return 'refused'
		default:
			return 'wait'
	}
}

/** refusalOf is a refusal in the shape a mirror holds. */
function refusalOf(err: ConnectError): Refusal {
	return {
		code: err.code,
		message: err.rawMessage,
		details: err.details.map((d) => {
			if (!('desc' in d)) return { type: d.type, value: d.value }

			return { type: d.desc.typeName, value: toBinary(d.desc, create(d.desc, d.value)) }
		}),
	}
}

/** errorOf is a kept refusal as the error a call would have thrown. */
function errorOf(v: Refusal): ConnectError {
	const err = new ConnectError(v.message, v.code)
	err.details = v.details.map((d) => ({ type: d.type, value: d.value }))

	return err
}

/**
 * reasonOf is a reason as it is sent and kept: trimmed, undefined for one that
 * says nothing, and refused `InvalidArgument` for one the server would refuse.
 *
 * Refused here because the server refuses it whole -- a reason is kept whole
 * or the call does not happen -- and a write [Queries.send] kept with one would
 * be refused on every attempt, long after whoever wrote it could have said it
 * shorter. Cutting it to fit was the other way, and the server's own rule is
 * against it: a trail that keeps half a sentence says something nobody said.
 *
 * Trimmed by the language's `trim`, which is not quite Go's `TrimSpace` -- it
 * takes a byte-order mark and leaves U+0085. The server trims again, so what
 * it keeps is never longer than what was measured here, and a reason this
 * lets through is never one it refuses for its length.
 *
 * Not text is a lone surrogate, which `encodeBinaryHeader` -- `TextEncoder`
 * under it -- would send as U+FFFD: a sentence nobody wrote, with nothing to
 * say so. Walked here rather than asked of `isWellFormed`, which is ES2024
 * and newer than this package's floor, and the same walk counts the bytes.
 */
function reasonOf(v: string | undefined): string | undefined {
	const s = v?.trim()
	if (s === undefined || s === '') return undefined

	let n = 0
	for (let i = 0; i < s.length; i++) {
		const c = s.charCodeAt(i)
		if (c < 0x80) n += 1
		else if (c < 0x800) n += 2
		else if (c >= 0xd800 && c <= 0xdbff && i + 1 < s.length && s.charCodeAt(i + 1) >= 0xdc00 && s.charCodeAt(i + 1) <= 0xdfff) {
			n += 4
			i++
		} else if (c >= 0xd800 && c <= 0xdfff) {
			throw new ConnectError(
				`query: a reason is a sentence of text, and this one has half of a character at ${i} (a lone surrogate)`,
				Code.InvalidArgument,
			)
		} else n += 3
	}
	if (n > MAX_REASON) {
		throw new ConnectError(`query: a reason is ${n} bytes, and the server keeps ${MAX_REASON} at most`, Code.InvalidArgument)
	}

	return s
}

/** saying is `headers` with the reason a write says, when it says one; see [REASON_HEADER]. */
function saying(headers: Record<string, string>, reason: string | undefined): Record<string, string> {
	if (reason === undefined || reason === '') return headers

	return { ...headers, [REASON_HEADER]: encodeBinaryHeader(reason) }
}

/** metaOf is what [Queries.send] kept with a write; nothing else keeps one. */
function metaOf(v: Queued): Meta | undefined {
	return v.meta as Meta | undefined
}

/** nameOf is how a kept write names its method. */
function nameOf(method: DescMethod): string {
	return `${method.parent.typeName}/${method.name}`
}

/**
 * mint is a kept write's name, which sorts in the order writes were made: the
 * time, then a count for two in one millisecond, then enough randomness that
 * two pages minting at once do not collide.
 */
function mint(): string {
	const at = Date.now()
	count = at === last ? count + 1 : 0
	last = at

	const tail = Array.from(random(6), (b) => b.toString(16).padStart(2, '0')).join('')

	return `${at.toString(36).padStart(9, '0')}-${count.toString(36).padStart(4, '0')}-${tail}`
}

let last = 0
let count = 0

/** One holder at a time per name, within this realm, where there are no Web Locks. */
const held = new Map<string, Promise<void>>()

/**
 * exclusive runs `f` holding `name`: across every page of the origin where
 * the platform has Web Locks, and across everything in this realm where it
 * does not -- which is a realm with no other page to be exclusive of.
 */
async function exclusive<T>(name: string, f: () => Promise<T>): Promise<T> {
	const locks = typeof navigator === 'undefined' ? undefined : navigator.locks
	if (locks !== undefined) return locks.request(name, f)

	const before = held.get(name) ?? Promise.resolve()
	const run = before.then(f, f)
	const tail = run.then(
		() => {},
		() => {},
	)
	held.set(name, tail)

	try {
		return await run
	} finally {
		if (held.get(name) === tail) held.delete(name)
	}
}

/**
 * namesRows is whether every filter of a list sets its `ref` and nothing
 * beside it, which is what a generated `Watch` takes (payday#494): the List
 * reads every field a filter sets as one more condition, and the Watch refuses
 * a filter it would have read as the ref alone -- a range bound, an edge, a
 * map, anything. `[]` names none.
 *
 * Set is presence, as the server reads it: a field given `0`, `""` or `false`
 * on purpose is set where the field has presence, and a map or a list is set
 * when it holds something. `isFieldSet` reads an init object as it reads a
 * message `create` made -- a field left `undefined` is not set, and neither is
 * one a message keeps unset on its prototype. `desc` is the filter's
 * descriptor; without one, an init object's own keys are what there is to go
 * by.
 */
function namesRows(filters: unknown, desc: DescMessage | undefined): boolean {
	if (!Array.isArray(filters) || filters.length === 0) return false

	return filters.every((f) => {
		if (typeof f !== 'object' || f === null) return false
		const v = f as Record<string, unknown>
		if (desc === undefined) {
			return v['ref'] !== undefined && Object.entries(v).every(([k, x]) => k === 'ref' || k === '$typeName' || x === undefined)
		}

		return desc.fields.every((d) => isFieldSet(v as never, d) === (d.localName === 'ref'))
	})
}

/** filtersOf is the filters a query was asked with, as they were given. */
function filtersOf(v: Live): unknown {
	return (v.input as unknown as Record<string, unknown>)['filters']
}

/** filterOf is the message of the filters a `Watch` takes, if it takes any. */
function filterOf(watch: DescMethod): DescMessage | undefined {
	const fs = watch.input.fields.find((f) => f.localName === 'filters')

	return fs === undefined ? undefined : messageOf(fs)
}

/**
 * versioned is a request whose answer goes into the store, with the version of
 * every entity its select reads asked for as well: the store orders two answers
 * about a row by it ([newer]), and a row that came without one reads as older
 * than any it holds and replaces none -- which, since a field a read did not
 * select is not answered, is every read whose select left the stamp out. So
 * what this layer sends asks for it, at every edge the select fills, and
 * `all`, which asks for it already, is left as it is. A request with no select
 * answers everything and is sent as it was written, and so is a call an app
 * makes past this layer: what it asked for is its own.
 *
 * A select is its entity's fields by name, an edge's own select under the
 * edge's name, and is named `<Entity>Select` -- which is how the generator
 * writes it, and how the entity is found here.
 */
export function versioned(d: DescMessage, req: Message, entities: ReadonlyMap<string, EntityDesc>): Message {
	const f = d.fields.find((v) => v.localName === 'select')
	const sel = f === undefined ? undefined : (req as unknown as Record<string, unknown>)['select']
	if (f?.message === undefined || sel === undefined || sel === null) return req

	return create(d, { ...(req as object), select: withVersion(f.message, sel as Record<string, unknown>, entities) } as never)
}

function withVersion(
	d: DescMessage,
	sel: Record<string, unknown>,
	entities: ReadonlyMap<string, EntityDesc>,
): Record<string, unknown> {
	const out: Record<string, unknown> = { ...sel }
	const entity = d.typeName.endsWith('Select') ? entities.get(d.typeName.slice(0, -'Select'.length)) : undefined
	const version = entity?.version
	if (version !== undefined && out['all'] !== true && d.fields.some((v) => v.localName === version)) {
		out[version] = true
	}

	for (const v of d.fields) {
		if (v.fieldKind !== 'message') continue
		const got = out[v.localName]
		if (got === undefined || got === null) continue
		out[v.localName] = create(v.message, withVersion(v.message, got as Record<string, unknown>, entities) as never)
	}

	return create(d, out as never) as unknown as Record<string, unknown>
}

/** siblingWatch is the streaming method beside a query, when there is one. */
function siblingWatch(method: DescMethod): DescMethod | undefined {
	for (const m of method.parent.methods) {
		if (m.methodKind !== 'server_streaming') continue
		if (m.name !== 'Watch') continue

		return m
	}

	return undefined
}

/** entityOf is what a `Watch` on this method is about. */
function entityOf(watch: DescMethod): string {
	const items = watch.output.fields.find((f) => f.localName === 'items')
	const item = items === undefined ? undefined : messageOf(items)
	if (item === undefined) throw new Error(`query: ${watch.name} answers with no items`)

	const value = item.fields.find((f) => f.localName === 'value')
	const of = value === undefined ? undefined : messageOf(value)
	if (of === undefined) throw new Error(`query: ${watch.name} carries no value`)

	return of.typeName
}
