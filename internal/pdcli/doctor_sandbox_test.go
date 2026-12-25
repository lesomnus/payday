package pdcli_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdcli"
)

// found is what `pd doctor` said, joined, so a test can ask whether a thing was
// reported without caring which finding carried it.
func found(t *testing.T, l pdcli.Layout) string {
	t.Helper()

	vs := pdcli.Doctor(t.Context(), l)

	b := &strings.Builder{}
	for _, v := range vs {
		b.WriteString(v.String())
		b.WriteString("\n")
	}

	return b.String()
}

// sandboxed is an app with a sandbox in it, and `wasm_exec.js` where the page
// serves it -- which is the state `pd sandbox init` plus its printed steps
// leave behind.
func sandboxed(t *testing.T, x *require.Assertions) (string, pdcli.Layout) {
	t.Helper()

	dir, l := scaffold(t, x)

	_, err := (pdcli.Sandbox{Layout: l}).Init()
	x.NoError(err)

	out, err := exec.CommandContext(t.Context(), "go", "env", "GOROOT").Output()
	x.NoError(err)

	b, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(out)), "lib", "wasm", "wasm_exec.js"))
	x.NoError(err)

	x.NoError(os.MkdirAll(filepath.Join(dir, "ts", "public"), 0o755))
	x.NoError(os.WriteFile(filepath.Join(dir, "ts", "public", "wasm_exec.js"), b, 0o644))

	return dir, l
}

// TestAnAppWithNoSandboxIsNotAskedAboutOne, which is most apps.
//
// The checks below are about files that only exist for a sandbox, and reporting
// them to somebody who never asked for one would be `pd doctor` telling every
// backend app that it is missing something it does not want.
func TestAnAppWithNoSandboxIsNotAskedAboutOne(t *testing.T) {
	x := require.New(t)

	_, l := scaffold(t, x)

	got := found(t, l)
	x.NotContains(got, "wasm_exec.js")
	x.NotContains(got, "sandbox-worker")
	x.NotContains(got, "Cross-Origin")
}

// TestASandboxThatWasWrittenIsClean, which is the assertion that makes the five
// below mean anything: a fresh `pd sandbox init` reports nothing, so what they
// report is what was broken and not a check that always fires.
func TestASandboxThatWasWrittenIsClean(t *testing.T) {
	x := require.New(t)

	_, l := sandboxed(t, x)

	got := found(t, l)
	x.NotContains(got, "wasm_exec.js")
	x.NotContains(got, "sandbox-worker")
	x.NotContains(got, "Cross-Origin")
	x.NotContains(got, "pre-bundled")
	x.NotContains(got, "grpc-dgram")
}

// TestASandboxOnThePluginIsClean: `payday()` of `@lesomnus/payday/vite` sets
// the headers and the exclusion, so a config with neither written out is whole.
func TestASandboxOnThePluginIsClean(t *testing.T) {
	x := require.New(t)
	dir, l := sandboxed(t, x)

	x.NoError(os.WriteFile(filepath.Join(dir, "ts", "vite.config.ts"), []byte(`import react from '@vitejs/plugin-react'
import { payday } from '@lesomnus/payday/vite'
import { defineConfig } from 'vite'

export default defineConfig({ plugins: [react(), payday()] })
`), 0o644))

	got := found(t, l)
	x.NotContains(got, "Cross-Origin")
	x.NotContains(got, "pre-bundled")
}

// TestASandboxStartedThroughAServerIsClean: the worker is named in a file of
// its own, `sandbox-server.ts`, and `sandbox.ts` names the server. What is asked
// is still the worker's, wherever it is imported from.
func TestASandboxStartedThroughAServerIsClean(t *testing.T) {
	x := require.New(t)
	dir, l := sandboxed(t, x)

	x.NoError(os.WriteFile(filepath.Join(dir, "ts", "src", "sandbox-server.ts"), []byte(`import type { Server } from '@lesomnus/payday/sandbox'
import worker from './sandbox-worker.ts?worker&url'

export const server: Server = { name: 'fleet', worker, url: '/app.wasm' }
`), 0o644))
	x.NoError(os.WriteFile(filepath.Join(dir, "ts", "src", "sandbox.ts"), []byte(`import { start } from '@lesomnus/payday/sandbox'
import { server } from './sandbox-server.js'

export const box = await start({ server })
`), 0o644))

	got := found(t, l)
	x.NotContains(got, "sandbox")
	x.NotContains(got, "realm")
	x.NotContains(got, "grpc-dgram")

	// And the check is not loosened by it.
	x.NoError(os.Remove(filepath.Join(dir, "ts", "src", "sandbox-worker.ts")))
	x.Contains(found(t, l), "is not there to run it")
}

// TestTheFiveWaysASandboxGoesQuietlyWrong.
//
// Every one of these compiles, links and serves. What each produces is a
// failure that does not name its cause -- which is the only test for whether it
// belongs in `pd doctor` at all.
func TestTheFiveWaysASandboxGoesQuietlyWrong(t *testing.T) {
	t.Run("no cross-origin isolation", func(t *testing.T) {
		x := require.New(t)
		dir, l := sandboxed(t, x)

		// The configuration `pd new` writes, put back: it is a perfectly good
		// vite config and it is missing both settings.
		x.NoError(os.WriteFile(filepath.Join(dir, "ts", "vite.config.ts"),
			[]byte("import { defineConfig } from 'vite'\n\nexport default defineConfig({})\n"), 0o644))

		got := found(t, l)
		x.Contains(got, "SharedArrayBuffer does not exist")
		x.Contains(got, "Cross-Origin-Embedder-Policy")
	})

	t.Run("pre-bundled", func(t *testing.T) {
		x := require.New(t)
		dir, l := sandboxed(t, x)

		// The headers kept, the exclusion dropped -- which is the half that is
		// easy to lose, since the page works until the worker starts.
		x.NoError(os.WriteFile(filepath.Join(dir, "ts", "vite.config.ts"), []byte(
			`export default { server: { headers: { 'Cross-Origin-Embedder-Policy': 'require-corp' } } }`), 0o644))

		got := found(t, l)
		x.Contains(got, ".vite/deps/")
		x.Contains(got, "optimizeDeps")
	})

	t.Run("neither, where the plugin that sets both is only spoken of", func(t *testing.T) {
		x := require.New(t)
		dir, l := sandboxed(t, x)

		x.NoError(os.WriteFile(filepath.Join(dir, "ts", "vite.config.ts"), []byte(
			"// Take `payday()` of '@lesomnus/payday/vite' some day.\nexport default {}\n"), 0o644))

		got := found(t, l)
		x.Contains(got, "SharedArrayBuffer does not exist")
		x.Contains(got, ".vite/deps/")
	})

	t.Run("the worker split in two", func(t *testing.T) {
		x := require.New(t)
		dir, l := sandboxed(t, x)

		// Only one of the two imports, which is what moving the driver to the
		// page looks like from here.
		x.NoError(os.WriteFile(filepath.Join(dir, "ts", "src", "sandbox-worker.ts"),
			[]byte("import '@lesomnus/grpc-dgram/wasm/worker'\n"), 0o644))

		got := found(t, l)
		x.Contains(got, "one realm")
	})

	t.Run("a grpc-dgram whose worker a build drops", func(t *testing.T) {
		x := require.New(t)
		dir, l := sandboxed(t, x)

		// 0.1.2 says its worker module has no side effects: a `vite build` of
		// the page never serves. Declared and not installed: read at the
		// lowest the range admits.
		p := filepath.Join(dir, "ts", "package.json")
		b, err := os.ReadFile(p)
		x.NoError(err)
		b = []byte(strings.Replace(string(b), `"dependencies": {`, `"dependencies": {
		"@lesomnus/grpc-dgram": "^0.1.2",`, 1))
		x.NoError(os.WriteFile(p, b, 0o644))

		got := found(t, l)
		x.Contains(got, "@lesomnus/grpc-dgram 0.1.2")
		x.Contains(got, "no side effects")
		x.Contains(got, "starting the server")
		x.Contains(got, "npm install @lesomnus/grpc-dgram@^"+pdcli.DgramFloor)

		// And the floor is not reported of a page at it.
		x.NoError(os.WriteFile(p, []byte(strings.Replace(string(b), "^0.1.2", "^"+pdcli.DgramFloor, 1)), 0o644))
		x.NotContains(found(t, l), "grpc-dgram")
	})

	t.Run("a wasm_exec.js from another toolchain", func(t *testing.T) {
		x := require.New(t)
		dir, l := sandboxed(t, x)

		p := filepath.Join(dir, "ts", "public", "wasm_exec.js")
		b, err := os.ReadFile(p)
		x.NoError(err)

		// One byte, which is all it takes: the file carries no version, so
		// nothing but the bytes says whether it is the right one.
		x.NoError(os.WriteFile(p, append(b, '\n'), 0o644))

		got := found(t, l)
		x.Contains(got, "not the one this Go ships")
		x.Contains(got, "go tool pd sandbox build")
	})

	t.Run("no wasm_exec.js at all", func(t *testing.T) {
		x := require.New(t)
		dir, l := sandboxed(t, x)

		x.NoError(os.Remove(filepath.Join(dir, "ts", "public", "wasm_exec.js")))

		got := found(t, l)
		x.Contains(got, "is not there")
		x.Contains(got, "go tool pd sandbox build")
	})
}

// TestTheGoAskedIsTheOneTheAppResolves, wherever `pd doctor` is run from.
//
// Which go it is depends on the directory it is run in, by the `toolchain` line
// there, and `pd sandbox build` runs it in the app's. A doctor that asked in
// another would refuse the file that build has just written, and say to build.
// The go here answers with the directory it is run in, in place of two
// toolchains.
func TestTheGoAskedIsTheOneTheAppResolves(t *testing.T) {
	x := require.New(t)
	dir, l := sandboxed(t, x)

	bin := t.TempDir()
	real, err := exec.LookPath("go")
	x.NoError(err)
	x.NoError(os.WriteFile(filepath.Join(bin, "go"),
		[]byte("#!/bin/sh\nif [ \"$1 $2\" = 'env GOROOT' ]; then pwd; else exec '"+real+"' \"$@\"; fi\n"), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	x.NoError(os.MkdirAll(filepath.Join(dir, "lib", "wasm"), 0o755))
	for _, p := range []string{filepath.Join("lib", "wasm"), filepath.Join("ts", "public")} {
		x.NoError(os.WriteFile(filepath.Join(dir, p, "wasm_exec.js"), []byte("// the app's go\n"), 0o644))
	}
	x.NotContains(found(t, l), "wasm_exec.js")

	// And it is compared at all: against another file, it is reported.
	x.NoError(os.WriteFile(filepath.Join(dir, "lib", "wasm", "wasm_exec.js"), []byte("// another\n"), 0o644))
	x.Contains(found(t, l), "not the one this Go ships")
}

// TestTheWorkerIsTheFileThatImportsBothHalves, wherever it is.
//
// `pd sandbox init` writes ts/src/sandbox-worker.ts, and an app whose pages are
// somewhere else moves it with them: roster's is ts/lib/sandbox-worker.ts. A
// doctor that looked for the one path told such an app its worker was missing
// on every run, which is a finding nobody acts on and teaches them to skip the
// rest.
func TestTheWorkerIsTheFileThatImportsBothHalves(t *testing.T) {
	worker := filepath.Join("ts", "src", "sandbox-worker.ts")

	t.Run("kept beside the pages", func(t *testing.T) {
		x := require.New(t)
		dir, l := sandboxed(t, x)

		b, err := os.ReadFile(filepath.Join(dir, worker))
		x.NoError(err)
		x.NoError(os.Remove(filepath.Join(dir, worker)))
		x.NoError(os.MkdirAll(filepath.Join(dir, "ts", "lib"), 0o755))
		x.NoError(os.WriteFile(filepath.Join(dir, "ts", "lib", "sandbox-worker.ts"), b, 0o644))

		got := found(t, l)
		x.NotContains(got, "sandbox-worker")
		x.NotContains(got, "one realm")
	})

	t.Run("not there at all", func(t *testing.T) {
		x := require.New(t)
		dir, l := sandboxed(t, x)

		x.NoError(os.Remove(filepath.Join(dir, worker)))

		got := found(t, l)
		x.Contains(got, "is not there to run it")
		x.Contains(got, "ts/src/sandbox-worker.ts")
	})

	t.Run("in two files", func(t *testing.T) {
		x := require.New(t)
		dir, l := sandboxed(t, x)

		// The driver moved to the page, which is the mistake the worker's
		// own comment is about.
		x.NoError(os.WriteFile(filepath.Join(dir, worker),
			[]byte("import '@lesomnus/grpc-dgram/wasm/worker'\n"), 0o644))
		x.NoError(os.WriteFile(filepath.Join(dir, "ts", "src", "page.ts"),
			[]byte("import \"sqlite3-wasm-go\";\n"), 0o644))

		got := found(t, l)
		x.Contains(got, "ts/src/sandbox-worker.ts imports @lesomnus/grpc-dgram/wasm/worker and not sqlite3-wasm-go")
		x.Contains(got, "ts/src/page.ts imports sqlite3-wasm-go and not @lesomnus/grpc-dgram/wasm/worker")
		x.Contains(got, "one realm")
	})

	t.Run("named and not imported", func(t *testing.T) {
		x := require.New(t)
		dir, l := sandboxed(t, x)

		x.NoError(os.Remove(filepath.Join(dir, worker)))

		// A comment that names the driver's global, a config that names
		// both packages, and a dependency's own worker: none of them is a
		// file the page builds that imports them.
		x.NoError(os.WriteFile(filepath.Join(dir, "ts", "src", "notes.ts"), []byte(
			"// sqlite3-wasm: globalThis[\"sqlite3-wasm-go\"] is not installed\n"+
				"// import the sqlite3-wasm-go package from the same worker\n"), 0o644))
		x.NoError(os.WriteFile(filepath.Join(dir, "ts", "vite.config.ts"), []byte(
			"export default { optimizeDeps: { exclude: ['@lesomnus/grpc-dgram', 'sqlite3-wasm-go'] },\n"+
				"  server: { headers: { 'Cross-Origin-Embedder-Policy': 'require-corp' } } }\n"), 0o644))
		x.NoError(os.MkdirAll(filepath.Join(dir, "ts", "node_modules", "w"), 0o755))
		x.NoError(os.WriteFile(filepath.Join(dir, "ts", "node_modules", "w", "index.js"), []byte(
			"import 'sqlite3-wasm-go'\nimport '@lesomnus/grpc-dgram/wasm/worker'\n"), 0o644))

		got := found(t, l)
		x.Contains(got, "is not there to run it")
		x.NotContains(got, "one realm")
	})
}
