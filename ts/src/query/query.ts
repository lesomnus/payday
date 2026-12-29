/**
 * payday's [Queries]: `@protobuf-orm/runtime`'s, told what is payday's.
 *
 * What that does -- one copy of a row, lists read again after a write,
 * writes that wait -- is said there. What is payday's is a file each: what a call
 * says of its caller (`context.ts`), the `Watch` that keeps a query current
 * (`watch.ts`), what a refusal means (`faults.ts`), a device's queue
 * (`device.ts`), and what must not wait on a disk (`secret.ts`).
 *
 * # Every call says whose store it is for
 *
 * The store's identity goes on every call made here, in [IDENTITY_HEADER], and
 * a server that can tell -- `auth/authsession` -- serves it only as the caller
 * the store is for. A credential every page of an origin shares, a cookie, is
 * whoever signed in last; a page still holding the store of the one before is
 * refused, rather than reading the next person's rows into that store or
 * sending the writes it was keeping as them. A call made through [Queries.raw]
 * says no such thing.
 *
 * # A write may say why
 *
 * In [REASON_HEADER], on the write's own call and on nothing this layer reads
 * by itself: the lists read again after it are not the write, and the trail
 * keeps no line of them. A kept write keeps what it said, as it keeps who it was
 * made as, and says it on every attempt; see [Queries.send].
 *
 * @module
 */

import type { DescMessage, DescMethod, DescMethodUnary, DescService, Message, MessageInitShape, MessageShape } from '@bufbuild/protobuf'
import type { ConnectError, Transport } from '@connectrpc/connect'
import { Queries as Engine, type QueriesOpts as EngineOpts, type Write as Kept } from '@protobuf-orm/runtime/query'

import type { Meta } from '../store/meta.js'
import type { EntityDesc, Presence, Representation, Store } from '../store/index.js'
import { contextOf } from './context.js'
import { deviceQueue } from './device.js'
import { faults } from './faults.js'
import { keepsNoSecret } from './secret.js'
import { watches } from './watch.js'

export { IDENTITY_HEADER, MAX_REASON, REASON_HEADER } from './context.js'
export { keyOf } from '@protobuf-orm/runtime/query'
export type { Entry, QueryOpts, State, SubscribeOpts } from '@protobuf-orm/runtime/query'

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

/** Queries is every read a page has asked for, and what each of them named. */
export class Queries extends Engine<Meta, SendOpts> {
	/** What [Queries.writes] last answered, and what it was answered from. */
	private shown: { of: readonly Kept<Meta>[]; v: readonly Write[] } | undefined

	/**
	 * `entities` are the ones the store was opened with, and what is read of them
	 * here is what payday declares: the secrets a write must not wait on a disk
	 * with. Rows, keys and verbs are read by the store's own.
	 */
	constructor(store: Store, transport: Transport, entities: readonly EntityDesc[], opts: QueriesOpts = {}) {
		super(store, transport, engineOpts(store, entities, opts))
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
	 * back a row at a time. An `Erase` is the same write by nature. A `Patch`
	 * that names the version it read is refused the second time, which is right
	 * about the row and wrong about the write; and an app's own RPC is the same
	 * write twice when its request carries an identifier the server knows it by.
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
	override async send<I extends DescMessage, O extends DescMessage>(
		method: DescMethodUnary<I, O>,
		input: MessageInitShape<I>,
		opts: SendOpts = {},
	): Promise<Write> {
		return writeOf(await super.send(method, input, opts))
	}

	/**
	 * writes is every write [Queries.send] is holding, in the order they were
	 * made, **now** -- the same array until one is kept, sent or refused.
	 */
	override writes(): readonly Write[] {
		const of = super.writes()
		if (this.shown?.of !== of) this.shown = { of, v: of.map(writeOf) }

		return this.shown.v
	}
}

/** engineOpts is what is payday's, as the engine takes it. */
function engineOpts(store: Store, entities: readonly EntityDesc[], opts: QueriesOpts): EngineOpts<Meta, SendOpts> {
	const { representation, services } = opts
	if (representation && store.identity !== representation.identity) {
		throw new Error('query: a represented person needs the Store identity from DeviceQueue.represent')
	}

	return {
		context: contextOf(store, representation),
		live: watches,
		faults,
		keepable: keepsNoSecret(entities),
		...(representation === undefined ? {} : { queue: deviceQueue(representation) }),
		...(services === undefined ? {} : { services }),
	}
}

/** writeOf is a kept write with what payday keeps of it under names of their own. */
function writeOf({ meta, ...v }: Kept<Meta>): Write {
	return { ...v, presence: meta?.presence, reason: meta?.reason }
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
	return queries.call(method, input, { transport: over })
}
