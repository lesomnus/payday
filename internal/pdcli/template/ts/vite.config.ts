import { env } from 'node:process'

import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

/**
 * The port is `PORT`, where it is set, and strictly.
 *
 * A tool that starts the page itself runs `npm run dev` with no terminal, says
 * in `PORT` which port it will show, and shows what answers there. Vite reads
 * no variable for it, and given a port that is in use it moves to the next
 * free one -- and either is a frame on a port nothing answers on, which says
 * nothing about why. So the port is that one, a start where it is taken fails,
 * and a value that is not a port is refused naming the variable rather than
 * handed on for Vite to make something of.
 *
 * Not set, this is nothing and the port is Vite's: 5173, or the next free one.
 * `--port` on the command line still wins over both, as Vite has it.
 */
function port(): { port: number; strictPort: true } | undefined {
	const v = env['PORT']
	if (v === undefined) return undefined

	const n = Number(v)
	if (!/^[0-9]+$/.test(v) || n < 1 || n > 65535) {
		throw new Error(`PORT is ${JSON.stringify(v)}, which is not a port: the dev server listens on the port PORT names, from 1 to 65535`)
	}

	return { port: n, strictPort: true }
}

/**
 * `npm run dev` serves this on 5173 and the app answers on 8080, which is two
 * origins -- so the server has to say the page may call it. That is the
 * `origins:` list under `server.http` in the app's configuration, and it is a
 * list rather than a wildcard on purpose.
 *
 * A deployment that serves `dist/` from the app itself is one origin and needs
 * none of it.
 */
export default defineConfig({
	plugins: [react()],
	server: { ...port() },
})
