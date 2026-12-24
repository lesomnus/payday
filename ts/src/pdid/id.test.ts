import { beforeEach, describe, expect, it } from "vitest";

import { DomainError, NotAnIdError, Unknown, register } from "./domain.js";
import { Id, bytes, equal, from, newId, of, parse, text, withDomain } from "./id.js";
import { forget } from "./stamp.js";

// Domains used by the tests, registered as generated code would register them.
// Nothing here depends on them being these particular numbers.
const Tenant = 1;
const Holder = 2;
const Robot = 7;

register("test.Tenant", Tenant, "tenant");
register("test.Holder", Holder, "holder");
register("test.Robot", Robot, "robot");

beforeEach(() => {
	forget();
});

describe("a new identifier", () => {
	it("carries its domain", () => {
		const v = newId(Robot);

		expect(v.domain).toBe(Robot);
		expect(of(v.bytes)).toBe(Robot);
	});

	it("is a v8 with the standard variant", () => {
		const v = newId(Holder).bytes;

		expect(v[6] >> 4).toBe(8);
		expect(v[8] & 0xc0).toBe(0x80);
	});

	it("puts the domain in the last two digits of the fourth group", () => {
		// It is the whole reason byte 9 was chosen: somebody reading a log should
		// be able to see what a row was without counting bytes.
		const gs = newId(Robot).toString().split("-");

		expect(gs).toHaveLength(5);
		expect(gs[3].slice(2)).toBe("07");
	});

	it("is not the same one twice", () => {
		const seen = new Set<string>();
		for (let i = 0; i < 10000; i++) {
			const v = newId(Robot).toString();
			expect(seen.has(v), "made the same identifier twice").toBe(false);
			seen.add(v);
		}
	});

	it("refuses a domain that could not be written into a byte", () => {
		// TypeScript has one number type, so this is the check Go gets for free
		// from `uint8`. Without it 256 would be written as the byte 0, and an
		// identifier whose domain reads as Unknown looks exactly like one from
		// another deployment.
		expect(() => newId(256)).toThrow(RangeError);
		expect(() => newId(-1)).toThrow(RangeError);
		expect(() => newId(7.5)).toThrow(RangeError);
		expect(() => newId(Number.NaN)).toThrow(RangeError);
	});

	it("owns its bytes, so nothing it was made from can rename it", () => {
		const v = newId(Robot);
		const b = new Uint8Array(v.bytes);
		b[9] = Holder;

		expect(v.domain).toBe(Robot);
	});
});

describe("reading an identifier", () => {
	it("takes back what it wrote, as bytes and as text", () => {
		const v = newId(Holder);

		expect(parse(v.toString()).equals(v)).toBe(true);
		expect(from(v.bytes).equals(v)).toBe(true);
	});

	it("holds sixteen bytes and no other number, asking nothing else of them", () => {
		expect(() => new Id(new Uint8Array(15))).toThrow(NotAnIdError);
	});

	it("copies what it was handed, since a decoder goes on writing to its buffer", () => {
		const b = new Uint8Array(newId(Robot).bytes);
		const v = from(b);
		b[9] = Holder;

		expect(v.domain).toBe(Robot);
	});

	it("says the number of a domain nothing registered", () => {
		// This is what an identifier from another deployment looks like, and it
		// reads: the version and the variant are still ours to believe.
		const v = newId(200);

		expect(of(v.bytes)).toBe(200);
		expect(v.domain).toBe(200);
	});

	it("answers Unknown for bytes that say nothing", () => {
		expect(new Id(new Uint8Array(16)).domain).toBe(Unknown);
	});
});

describe("an identifier read where a kind of thing was expected", () => {
	it("is kept when it names one", () => {
		const v = newId(Robot);

		expect(v.expect(Robot)).toBe(v);
	});

	it("is refused when it names another, saying which it actually was", () => {
		// Before the round trip, and in words: the alternative is a request that
		// comes back NotFound, which says nothing about why.
		expect(() => newId(Holder).expect(Robot)).toThrow(DomainError);
		expect(() => newId(Holder).expect(Robot)).toThrow(/holder/);
		expect(() => newId(Holder).expect(Robot)).toThrow(/robot/);
	});
});

describe("an identifier written into a document", () => {
	it("goes in as the text it prints as, and not as an object of sixteen fields", () => {
		const v = newId(Robot);

		expect(JSON.stringify({ id: v })).toBe(`{"id":"${v}"}`);
	});
});

describe("changing the domain", () => {
	it("leaves everything else alone and leaves the original alone", () => {
		const v = newId(Holder);
		const u = withDomain(v, Robot);

		expect(u.domain).toBe(Robot);
		expect(v.domain, "the original was changed").toBe(Holder);

		const a = new Uint8Array(v.bytes);
		const b = new Uint8Array(u.bytes);
		a[9] = 0;
		b[9] = 0;
		expect(a).toEqual(b);
	});
});

describe("an identifier as text, for a screen", () => {
	const v4 = "f47ac10b-58cc-4372-a567-0e02b2c3d479";
	const zero = "00000000-0000-0000-0000-000000000000";

	it("is written whoever made it, where `from` throws", () => {
		for (const s of [newId(Robot).toString(), v4, zero]) {
			expect(text(bytes(s))).toBe(s);
		}
		expect(() => from(bytes(v4)!)).toThrow(NotAnIdError);
		expect(() => from(bytes(zero)!)).toThrow(NotAnIdError);
	});

	it("is nothing for bytes that are not sixteen", () => {
		expect(text(undefined)).toBe("");
		expect(text(new Uint8Array())).toBe("");
		expect(text(new Uint8Array(15))).toBe("");
		expect(text(new Uint8Array(17))).toBe("");
	});

	it("is read back with and without its hyphens, in either case", () => {
		const want = bytes(v4);
		expect(want).toHaveLength(16);
		expect(bytes(v4.replaceAll("-", ""))).toEqual(want);
		expect(bytes(v4.toUpperCase())).toEqual(want);
	});

	it("is nothing for a string that is not one", () => {
		for (const s of ["", "arm-01", v4.slice(1), `${v4}0`, v4.replace("f", "g"), "f47ac10b58cc-4372-a567-0e02b2c3-d479"]) {
			expect(bytes(s), s).toBeUndefined();
		}
	});

	it("is equal by its bytes, and an absent one equals nothing", () => {
		const v = newId(Robot).bytes;
		expect(equal(v, new Uint8Array(v))).toBe(true);
		expect(equal(v, bytes(v4))).toBe(false);
		expect(equal(bytes(zero), new Uint8Array(16))).toBe(true);

		expect(equal(undefined, undefined)).toBe(false);
		expect(equal(v, undefined)).toBe(false);
		expect(equal(undefined, v)).toBe(false);
		expect(equal(new Uint8Array(), new Uint8Array())).toBe(false);
		expect(equal(v.slice(0, 8), v.slice(0, 8))).toBe(false);
	});
});
