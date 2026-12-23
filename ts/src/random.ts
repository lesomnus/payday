/**
 * Bytes nobody can guess, from wherever this is running.
 *
 * There is no falling back to `Math.random`. A runtime with no random source is
 * a runtime that cannot name a row, and quietly naming one guessably instead
 * answers a question nobody asked -- the Go half stops the process for the same
 * reason. A browser has one on every page, plain HTTP included, and so has
 * Node; what is left is a runtime that is neither.
 */
export function random(n: number): Uint8Array {
	const source = (globalThis as { crypto?: { getRandomValues?: (v: Uint8Array) => Uint8Array } })
		.crypto;
	if (source?.getRandomValues === undefined) {
		throw new Error(
			"payday: no crypto.getRandomValues, so nothing here can name a row",
		);
	}

	return source.getRandomValues(new Uint8Array(n));
}
