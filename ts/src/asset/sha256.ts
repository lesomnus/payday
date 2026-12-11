/**
 * SHA-256, fed a piece at a time: what an upload hashes a file with before it
 * asks the server where the bytes go.
 *
 * Here rather than `crypto.subtle.digest`, which takes the whole of what it
 * hashes as one buffer -- a file of a gigabyte read into memory once to hash
 * it, and again to send it -- and is not there at all on a page served over
 * plain HTTP, which is how a development server on another machine is
 * reached. And rather than a dependency, for some eighty lines nobody has to
 * keep up to date: the algorithm is FIPS 180-4's and does not change.
 *
 * @module
 */

const K = new Uint32Array([
	0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5, 0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe,
	0x9bdc06a7, 0xc19bf174, 0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da, 0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7,
	0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967, 0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85, 0xa2bfe8a1, 0xa81a664b,
	0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070, 0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
	0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
])

/** Sha256 is one hash being computed: [Sha256.update] with each piece, then [Sha256.hex]. */
export class Sha256 {
	private readonly h = new Uint32Array([0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a, 0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19])
	private readonly w = new Uint32Array(64)
	private readonly block = new Uint8Array(64)
	private filled = 0
	private length = 0

	/** update hashes `b` after whatever came before it. */
	update(b: Uint8Array): this {
		let i = 0
		this.length += b.length
		if (this.filled > 0) {
			const n = Math.min(64 - this.filled, b.length)
			this.block.set(b.subarray(0, n), this.filled)
			this.filled += n
			i = n
			if (this.filled < 64) return this
			this.compress(this.block, 0)
			this.filled = 0
		}
		for (; i + 64 <= b.length; i += 64) this.compress(b, i)
		if (i < b.length) {
			this.block.set(b.subarray(i), 0)
			this.filled = b.length - i
		}

		return this
	}

	/** hex ends the hash and answers it in lower-case hex. */
	hex(): string {
		const bits = this.length * 8
		const pad = new Uint8Array((this.filled < 56 ? 64 : 128) - this.filled)
		pad[0] = 0x80
		const v = new DataView(pad.buffer)
		// The length in bits as 64 bits, big-endian; a file is never 2^53
		// bytes, so the high word is what division leaves.
		v.setUint32(pad.length - 8, Math.floor(bits / 0x100000000))
		v.setUint32(pad.length - 4, bits >>> 0)
		this.update(pad)

		let out = ''
		for (const x of this.h) out += x.toString(16).padStart(8, '0')
		return out
	}

	private compress(b: Uint8Array, at: number): void {
		const w = this.w
		for (let t = 0; t < 16; t++) {
			const j = at + t * 4
			w[t] = ((b[j] as number) << 24) | ((b[j + 1] as number) << 16) | ((b[j + 2] as number) << 8) | (b[j + 3] as number)
		}
		for (let t = 16; t < 64; t++) {
			const x = w[t - 15] as number
			const y = w[t - 2] as number
			const s0 = ((x >>> 7) | (x << 25)) ^ ((x >>> 18) | (x << 14)) ^ (x >>> 3)
			const s1 = ((y >>> 17) | (y << 15)) ^ ((y >>> 19) | (y << 13)) ^ (y >>> 10)
			w[t] = ((w[t - 16] as number) + s0 + (w[t - 7] as number) + s1) | 0
		}

		const h = this.h
		let a = h[0] as number
		let bb = h[1] as number
		let c = h[2] as number
		let d = h[3] as number
		let e = h[4] as number
		let f = h[5] as number
		let g = h[6] as number
		let hh = h[7] as number
		for (let t = 0; t < 64; t++) {
			const S1 = ((e >>> 6) | (e << 26)) ^ ((e >>> 11) | (e << 21)) ^ ((e >>> 25) | (e << 7))
			const ch = (e & f) ^ (~e & g)
			const t1 = (hh + S1 + ch + (K[t] as number) + (w[t] as number)) | 0
			const S0 = ((a >>> 2) | (a << 30)) ^ ((a >>> 13) | (a << 19)) ^ ((a >>> 22) | (a << 10))
			const maj = (a & bb) ^ (a & c) ^ (bb & c)
			const t2 = (S0 + maj) | 0
			hh = g
			g = f
			f = e
			e = (d + t1) | 0
			d = c
			c = bb
			bb = a
			a = (t1 + t2) | 0
		}
		h[0] = ((h[0] as number) + a) | 0
		h[1] = ((h[1] as number) + bb) | 0
		h[2] = ((h[2] as number) + c) | 0
		h[3] = ((h[3] as number) + d) | 0
		h[4] = ((h[4] as number) + e) | 0
		h[5] = ((h[5] as number) + f) | 0
		h[6] = ((h[6] as number) + g) | 0
		h[7] = ((h[7] as number) + hh) | 0
	}
}
