import { describe, expect, it } from "vitest";

import {
	AliasError,
	aliasMaxLen,
	alphabet,
	parseAlias,
	randomAlias,
	randomAliasN,
	validate,
} from "./alias.js";

// What the alphabet exists to keep out of a name somebody has to read off a
// screen and type somewhere else.
const confusable = "il01o";

// What is an alias, and what a string is read as, is in the vectors
// (`src/vectors.test.ts`).
describe("an alias", () => {
	it("says which half of a slug was the problem", () => {
		try {
			validate("1cme");
			expect.unreachable();
		} catch (e) {
			expect(e).toBeInstanceOf(AliasError);
			expect((e as AliasError).part).toBe("alias");
		}
	});
});

describe("reading an alias", () => {
	it("judges what it normalized, not what it was given", () => {
		// Trimming happens first, so a name that is only spaces is empty rather
		// than malformed, and the message says so.
		expect(() => parseAlias("   ")).toThrow(/empty/);
	});
});

describe("a name nobody chose", () => {
	it("is an alias", () => {
		for (let i = 0; i < 1000; i++) {
			const v = randomAlias();
			expect(v).toHaveLength(7);
			expect(() => validate(v), v).not.toThrow();
		}
	});

	// The birthday bound is the point rather than a nuisance, and demanding
	// none was this test being wrong about its own subject.
	//
	// Ten thousand draws from 23^7 collide about 1.5% of the time -- n^2/2N, or
	// 1e8 over 6.8e9 -- so a test that asserted uniqueness failed about one run
	// in seventy, and it did, here, after the Go twin had already been fixed
	// for it. What is worth asserting is that the draws are wide and
	// independent; uniqueness is the database's to enforce.
	it("collides about as often as the arithmetic says", () => {
		const n = 10000;
		const seen = new Set<string>();
		let dups = 0;
		for (let i = 0; i < n; i++) {
			const v = randomAlias();
			if (seen.has(v)) dups++;
			seen.add(v);
		}

		// One is expected about one run in seventy; three would mean the draws
		// are not what they claim to be, and that is what this catches.
		expect(dups, `the names are narrower than ${alphabet.length}^7`).toBeLessThan(3);
	});

	it("holds nothing that can be misread", () => {
		for (let i = 0; i < 1000; i++) {
			const v = randomAliasN(aliasMaxLen);
			for (const c of confusable) {
				expect(v.includes(c), `${v} holds a ${c}`).toBe(false);
			}
		}
	});

	it("can begin with any letter of the alphabet", () => {
		// This is the defect the letters-only alphabet closed. Drawing the first
		// character from its own modulus is what made it possible, and the
		// modulus was one short: over a thirty-six character charset, `v % ('z' -
		// 'a')` never reaches the z.
		const seen = new Set<string>();
		for (let i = 0; i < 5000; i++) {
			seen.add(randomAlias()[0]);
		}

		for (const c of alphabet) {
			expect(seen.has(c), `no name ever began with ${c}`).toBe(true);
		}
	});

	it("refuses a length that is not an alias", () => {
		expect(() => randomAliasN(0)).toThrow(RangeError);
		expect(() => randomAliasN(-1)).toThrow(RangeError);
		expect(() => randomAliasN(aliasMaxLen + 1)).toThrow(RangeError);
	});
});
