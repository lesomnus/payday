import { defineConfig } from 'vitest/config'

/**
 * `react` and `react-dom` are resolved from **here**, once.
 *
 * `@lesomnus/payday` is a directory link in this repository rather than an
 * install, and a linked package resolves its own imports from its own
 * directory -- which has no React, because React there would be a *second*
 * copy: two context registries, and a `Provider` written against one is
 * invisible to a tree rendered by the other. Deduping says which copy.
 *
 * It is a link artifact and not a thing an app has to do. Installed from the
 * registry, `react` is an optional peer dependency and npm puts one copy where
 * both find it.
 */
export default defineConfig({
	resolve: { dedupe: ['react', 'react-dom'] },

	test: {
		// `@protobuf-orm/runtime` is in the linked package's own `node_modules`,
		// and vitest leaves what is in one to Node, which dedupes nothing and
		// looks for React from there. Inlined, its hooks get the one above.
		server: { deps: { inline: ['@protobuf-orm/runtime'] } },

		// The Go server the two server-backed files send bytes to, built once
		// before any worker starts rather than by each of them under a
		// deadline. See `src/testsrv.ts`.
		globalSetup: ['./src/testsrv.ts'],
	},
})
