/**
 * A domain says what kind of thing an identifier names.
 *
 * It is a number the schema declares and never a name, because it has to fit in
 * one byte of an identifier. The name is what a person writes -- see
 * {@link register} -- and the two are declared together so that they cannot
 * drift.
 *
 * Go says this with a `uint8` and TypeScript has one number type, so the range
 * is checked wherever a domain is written rather than by the type. It is not a
 * formality: `d & 0xff` would store 256 as the byte 0, and 0 is what an
 * identifier from another deployment reads as -- a silent demotion to "not one
 * of ours" instead of a mistake somebody hears about.
 */
export type Domain = number;

/**
 * The domain of an identifier that is not one of ours, and the one number
 * nothing may be registered as. An entity that forgot to declare a domain would
 * otherwise be every entity that forgot.
 */
export const Unknown: Domain = 0;

/**
 * What the schema declared, as generated code said it.
 *
 * The Go half locks this because a test that registers something is a write
 * after the reads have started. Here there is one thread and nothing to lock,
 * and the thing worth knowing instead is that a worker is another realm: it
 * loads its own copy of this module and registers into its own tables, so a
 * domain declared on the page is not declared in the worker.
 */
const byEntity = new Map<string, Domain>();
const byName = new Map<string, Domain>();
const names = new Map<Domain, string>();

/** Words two apps on this page write for two things, so each names nothing here. */
const ambiguous = new Set<string>();

/** Numbers two apps on this page gave to two things, so each has no one name. */
const shared = new Set<Domain>();

/**
 * What an earlier build called a domain: its message's full name then, and the
 * word a person wrote it as. Read only where what is registered now says
 * nothing. See {@link formerly}.
 */
const formerEntity = new Map<string, Domain>();
const formerName = new Map<string, Domain>();
const formerAmbiguous = new Set<string>();

/**
 * Records what the schema declared: the message `entity` is of domain `d`, and
 * a person writes that domain as `name`.
 *
 * Generated code calls it as the module loads, which is why it throws rather
 * than answering with anything -- a message of two domains, or a domain of
 * {@link Unknown}, is a schema that should not have generated, and there is
 * nobody to hand a result to at that point.
 *
 * Registering the same entity twice with the same values is allowed, so that a
 * bundle holding two copies of the generated code does not fail to load.
 *
 * # Two apps on one page
 *
 * A number and a word are each app's own to choose: 7 is one app's asset and
 * another's site, and two apps that both have a `Site` both write `site`. That
 * is recorded rather than refused, as the Go half does, since refusing it is a
 * page that does not load over a name to show. The number stops having a name,
 * so it reads as `domain(7)`, which is true of both. The word stops answering,
 * so a slug that holds it is refused, there being no right answer to give. What
 * neither touches is {@link lookup}, keyed by a full name, which a proto
 * package keeps an app's own.
 */
export function register(entity: string, d: Domain, name: string): void {
	assertDeclared(entity, d, name);

	const e = byEntity.get(entity);
	if (e !== undefined && e !== d) {
		throw new Error(`pdid: ${entity}: already registered as domain ${e}, now ${d}`);
	}
	byEntity.set(entity, d);

	claim(byName, ambiguous, name, d);

	const n = names.get(d);
	if (n !== undefined && n !== name) {
		shared.add(d);
	} else {
		names.set(d, name);
	}
}

/**
 * Records what an earlier build called domain `d`: the full name its message
 * had then, `entity`, and the word a person wrote it as, `name`
 * (`(payday.entity).formerly`). Generated code calls it beside
 * {@link register}, once for each name the schema says the entity had.
 *
 * A slug written then is still in a bookmark or a document, and the server
 * reads it: without this the page refuses a name the server takes.
 *
 * What the domain is called now does not change. {@link domainName} and
 * {@link domains} say the name {@link register} was given, and a former name
 * never shadows one: {@link lookup} and {@link domainOf} answer what is
 * registered now first, whatever order the modules loaded in. A former word two
 * apps mean two things by answers nothing, as a word of now does.
 */
export function formerly(entity: string, d: Domain, name: string): void {
	assertDeclared(entity, d, name);

	const e = formerEntity.get(entity);
	if (e !== undefined && e !== d) {
		throw new Error(`pdid: ${entity}: said to have been domain ${e}, now ${d}`);
	}
	formerEntity.set(entity, d);

	claim(formerName, formerAmbiguous, name, d);
}

function assertDeclared(entity: string, d: Domain, name: string): void {
	assertDomain(d);
	if (d === Unknown) {
		throw new Error(
			`pdid: ${entity}: domain 0 is what an unregistered identifier reads as, so nothing may hold it`,
		);
	}
	// Falsy rather than `=== ""`, because this package is published and a
	// JavaScript caller is not stopped by the signature. Left at the empty
	// check, `register("Asset", 7)` from JS stored `undefined` as the name and
	// said nothing -- the domain is then registered, and every slug that reads
	// it back gets `domain(7)` instead of the word the schema chose.
	if (!entity || !name) {
		throw new Error(`pdid: domain ${d}: an entity and a name are both required`);
	}
}

/** Gives `name` to `d` in `words`, or to nobody once two domains have claimed it. */
function claim(words: Map<string, Domain>, lost: Set<string>, name: string, d: Domain): void {
	if (lost.has(name)) {
		return;
	}

	const v = words.get(name);
	if (v !== undefined && v !== d) {
		words.delete(name);
		lost.add(name);
		return;
	}

	words.set(name, d);
}

/**
 * Answers with the domain of the message with the given full name: the one
 * registered now, or, for a name an earlier build gave it, what
 * {@link formerly} says it was.
 */
export function lookup(entity: string): Domain | undefined {
	return byEntity.get(entity) ?? formerEntity.get(entity);
}

/**
 * Answers with the domain a person writes as `name`, which is how the `#domain`
 * of a slug is read -- and with the one a word an earlier build wrote it as
 * names ({@link formerly}), where no domain is written so now.
 */
export function domainOf(name: string): Domain | undefined {
	const d = byName.get(name);
	if (d !== undefined || ambiguous.has(name)) {
		// A word two apps write now is not a former one's to answer.
		return d;
	}

	return formerName.get(name);
}

/**
 * The name the schema gave this domain, or its number if nothing registered it
 * -- which is what an identifier from somewhere else looks like -- or if two
 * apps on this page call it two things.
 */
export function domainName(d: Domain): string {
	const v = names.get(d);
	if (v !== undefined && !shared.has(d)) {
		return v;
	}
	if (d === Unknown) {
		return "unknown";
	}

	return `domain(${d})`;
}

/**
 * Lists what has been registered, for a diagnostic that wants to say what this
 * side does know about. A number two apps call two things has no name to list.
 */
export function domains(): Map<Domain, string> {
	return new Map([...names].filter(([d]) => !shared.has(d)));
}

/**
 * An identifier of the wrong kind.
 *
 * A slug that says it names one kind of thing where another was expected throws
 * a subclass of this rather than an error of its own: whatever wants to know
 * "was I handed the wrong kind of thing" is asking one question, and whether it
 * was written as text or as sixteen bytes is not part of it.
 *
 * It carries no status code, unlike the Go half. This layer knows neither
 * protobuf nor a transport, and a code here would be the first thing to know
 * one.
 */
export class DomainError extends Error {
	constructor(
		readonly want: Domain,
		readonly got: Domain,
		message?: string,
	) {
		super(message ?? `id: names a ${domainName(got)}, and this is a ${domainName(want)}`);
		this.name = "DomainError";
	}
}

/**
 * Sixteen bytes, or the text of them, that do not say what they name.
 *
 * The Go half has two errors here -- one for text that is not a UUID at all and
 * one for a UUID that is not ours -- because its parsing comes from another
 * package. They are one thing to whoever asked: a string that does not name a
 * row in this deployment. The message says which rule broke.
 */
export class NotAnIdError extends Error {
	constructor(
		readonly value: string,
		why: string,
	) {
		super(`id: ${why}`);
		this.name = "NotAnIdError";
	}
}

/**
 * Refuses a domain that could not be written into a byte.
 *
 * `Number` is the only number TypeScript has, so this is the check Go gets from
 * declaring `uint8`: without it a domain of 300, or of 7.5, would be written as
 * some other domain and the identifier would name the wrong kind of thing while
 * looking perfectly well-formed.
 */
export function assertDomain(d: Domain): void {
	if (!Number.isInteger(d) || d < 0 || d > 0xff) {
		throw new RangeError(`pdid: ${d} is not a domain; a domain is a whole number from 0 to 255`);
	}
}
