import { describe, expect, it } from "vitest";

import { domainName, domains, register } from "./domain.js";

const Robot = 7;

register("test.Robot", Robot, "robot");

// What the registry answers is in the vectors (`src/vectors.test.ts`); here is
// what only TypeScript can be asked.
describe("the registry", () => {
	it("refuses a declaration that leaves the word out", () => {
		// Which the signature stops in TypeScript and does not stop anywhere
		// else -- this package is published, and a JavaScript caller reaches
		// this function with two arguments. It used to store
		// `undefined` as the name and say nothing, so the domain registered and
		// every slug that read it back got `domain(11)` instead of a word.
		// @ts-expect-error -- the point is the call TypeScript refuses
		expect(() => register("test.Eleven", 11)).toThrow();
	});

	it("lists what it has, for a message that wants to say so", () => {
		expect([...domains().values()]).toContain("robot");

		// A copy: a diagnostic that walked the registry should not be able to
		// edit it on the way past.
		domains().set(200, "spaceship");
		expect(domainName(200)).toBe("domain(200)");
	});
});
