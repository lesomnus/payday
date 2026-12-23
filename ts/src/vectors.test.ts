/**
 * The rules of `pdid` and `slug` that both halves have, read from the one file
 * the Go tests read. What each group and each kind of refusal is, and why the
 * file is where it is, is said in `internal/vectors/vectors.go`.
 */

import { describe, expect, it, vi } from "vitest";

import file from "../../internal/vectors/vectors.json" with { type: "json" };

type Case = { why: string; refused?: string; skip?: { go?: string; ts?: string } };
type IdCase = Case & { in: string; domain?: number; out?: string };
type Declare = { call: string; entity: string; domain: number; name: string; refused?: string };
type RegistryCase = Case & {
	steps: Declare[];
	lookup: Record<string, number | null>;
	domainOf: Record<string, number | null>;
	name: Record<string, string>;
	domains: Record<string, string>;
};
type AliasCase = Case & { in: string; valid: boolean; out?: string };
type SlugCase = Case & { in: string; tenant?: string; alias?: string; domain?: number; out?: string };
type NewCase = Case & { tenant: string; alias: string; domain: number; out?: string };
type ExpectCase = Case & { in: string; domain: number; out?: string };
type IsCase = Case & { in: string; out: boolean };

type Groups = {
	idBytes: IdCase[];
	idText: IdCase[];
	registry: RegistryCase[];
	aliasGrammar: AliasCase[];
	aliasTrim: AliasCase[];
	aliasFold: AliasCase[];
	slugDomains: Declare[];
	slugParse: SlugCase[];
	slugNew: NewCase[];
	slugExpect: ExpectCase[];
	slugIs: IsCase[];
};

// The compiler reads a literal type out of the file, a union of every shape a
// vector has, which is not the one a loop over them wants.
const { aliasMaxLen, alphabet, ...groups } = file as unknown as Groups & {
	aliasMaxLen: number;
	alphabet: string;
};

/**
 * The package as a page that has just loaded has it. The registry is the
 * module's own, so what a vector declares goes into a module nobody else has.
 */
async function fresh() {
	vi.resetModules();

	return {
		pdid: await import("./pdid/index.js"),
		slug: await import("./slug/index.js"),
	};
}

type Payday = Awaited<ReturnType<typeof fresh>>;

function declare({ pdid }: Payday, v: Declare): void {
	switch (v.call) {
		case "register":
			return pdid.register(v.entity, v.domain, v.name);
		case "formerly":
			return pdid.formerly(v.entity, v.domain, v.name);
		default:
			return expect.unreachable(`no call ${v.call}`);
	}
}

/** Which kind of refusal `e` is, in the file's words. */
function kind({ pdid, slug }: Payday, e: unknown): string {
	if (e instanceof slug.AliasError) return e.part;
	if (e instanceof slug.NoSuchDomainError) return "no-such-domain";
	if (e instanceof pdid.DomainError) return "domain";
	// One error where Go has two; see `NotAnIdError`.
	if (e instanceof pdid.NotAnIdError) return "not-a-uuid or not-ours";

	return String(e);
}

/** Runs `f`, and answers with what it did or with the kind of its refusal. */
function run<T>(p: Payday, f: () => T): { got?: T; refused?: string } {
	try {
		return { got: f() };
	} catch (e) {
		return { refused: kind(p, e) };
	}
}

/** One test for each vector, and the reason in the place of one not run. */
function each<T extends Case>(vs: T[], f: (v: T) => void | Promise<void>): void {
	for (const v of vs) {
		it(v.why, async (ctx) => {
			for (const [side, why] of Object.entries(v.skip ?? {})) {
				expect(["go", "ts"], "a side that is skipped").toContain(side);
				expect(why, "why it is skipped").not.toBe("");
			}
			if (v.skip?.ts !== undefined) {
				ctx.skip(v.skip.ts);
			}

			await f(v);
		});
	}
}

function bytes(hex: string): Uint8Array {
	return Uint8Array.from(hex.match(/../g) ?? [], (v) => Number.parseInt(v, 16));
}

describe("the vectors", () => {
	it("are the groups read here, and none holds nothing", () => {
		// A loop over nothing passes, and so does a group nothing loops over.
		const read: Record<keyof Groups, true> = {
			idBytes: true,
			idText: true,
			registry: true,
			aliasGrammar: true,
			aliasTrim: true,
			aliasFold: true,
			slugDomains: true,
			slugParse: true,
			slugNew: true,
			slugExpect: true,
			slugIs: true,
		};

		expect(Object.keys(groups).sort()).toEqual(Object.keys(read).sort());
		for (const [name, vs] of Object.entries(groups)) {
			expect(vs.length, name).toBeGreaterThan(0);
		}
	});
});

describe("an identifier", async () => {
	const p = await fresh();
	const { pdid } = p;

	const is = (c: IdCase, f: () => InstanceType<typeof pdid.Id>) => {
		const { got, refused } = run(p, f);
		if (c.refused !== undefined) {
			expect(["not-a-uuid", "not-ours"]).toContain(c.refused);
			expect(refused).toBe("not-a-uuid or not-ours");
			return;
		}

		expect(refused).toBeUndefined();
		expect(got?.domain).toBe(c.domain);
		expect(got?.toString()).toBe(c.out);
	};

	describe("of bytes", () => {
		each(groups.idBytes, (c) => {
			const b = bytes(c.in);
			expect(pdid.of(b)).toBe(c.domain);
			is(c, () => pdid.from(b));
			if (c.refused === undefined) {
				expect(pdid.from(b).bytes).toEqual(b);
			}
		});
	});
	describe("of text", () => {
		each(groups.idText, (c) => is(c, () => pdid.parse(c.in)));
	});
});

describe("the registry", () => {
	each(groups.registry, async (c) => {
		const p = await fresh();
		for (const s of c.steps) {
			if (s.refused === undefined) {
				declare(p, s);
			} else {
				expect(s.refused).toBe("schema");
				expect(() => declare(p, s), JSON.stringify(s)).toThrow(/^pdid: /);
			}
		}

		for (const [k, want] of Object.entries(c.lookup)) {
			expect(p.pdid.lookup(k), `lookup ${k}`).toBe(want ?? undefined);
		}
		for (const [k, want] of Object.entries(c.domainOf)) {
			expect(p.pdid.domainOf(k), `domainOf ${k}`).toBe(want ?? undefined);
		}
		for (const [k, want] of Object.entries(c.name)) {
			expect(p.pdid.domainName(Number(k)), `domainName ${k}`).toBe(want);
		}
		expect(Object.fromEntries(p.pdid.domains())).toEqual(c.domains);
	});
});

describe("an alias", async () => {
	const p = await fresh();
	const { slug } = p;

	it("is as long, and a made-up one is of the letters, that Go says", () => {
		expect(slug.aliasMaxLen).toBe(aliasMaxLen);
		expect(slug.alphabet).toBe(alphabet);
	});

	for (const [name, vs] of [
		["grammar", groups.aliasGrammar],
		["trim", groups.aliasTrim],
		["fold", groups.aliasFold],
	] as const) {
		describe(name, () => {
			each(vs, (c) => {
				expect(run(p, () => slug.validate(c.in)).refused).toBe(c.valid ? undefined : "alias");
				expect(run(p, () => slug.parseAlias(c.in))).toEqual(
					c.refused === undefined ? { got: c.out } : { refused: c.refused },
				);
			});
		});
	}
});

describe("a slug", async () => {
	const p = await fresh();
	const { pdid, slug } = p;
	for (const v of groups.slugDomains) {
		declare(p, v);
	}

	const written = (c: Case & { out?: string }, f: () => InstanceType<typeof slug.Slug>) => {
		expect(run(p, () => f().toString())).toEqual(
			c.refused === undefined ? { got: c.out } : { refused: c.refused },
		);
	};

	describe("parse", () => {
		each(groups.slugParse, (c) => {
			written(c, () => slug.parse(c.in));
			if (c.refused !== undefined) {
				return;
			}

			const v = slug.parse(c.in);
			expect([v.tenant, v.alias, v.domain]).toEqual([c.tenant, c.alias, c.domain]);
			expect([v.hasTenant, v.hasDomain]).toEqual([c.tenant !== "", c.domain !== 0]);

			// What is written reads back, unless its kind has no word to be written
			// with.
			if (!v.hasDomain || pdid.domainOf(pdid.domainName(v.domain)) === v.domain) {
				expect(slug.parse(v.toString()).equals(v)).toBe(true);
			}
		});
	});
	describe("new", () => {
		each(groups.slugNew, (c) => written(c, () => new slug.Slug(c.tenant, c.alias, c.domain)));
	});
	describe("expect", () => {
		each(groups.slugExpect, (c) => written(c, () => slug.parse(c.in).expect(c.domain)));
	});
	describe("is", () => {
		each(groups.slugIs, (c) => expect(slug.is(c.in)).toBe(c.out));
	});
});
