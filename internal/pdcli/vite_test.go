package pdcli_test

import (
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdcli"
)

// probe is a script run beside a page's `vite.config.ts`, with Vite's own
// API: what the configuration resolves to, or a dev server started on it.
//
// Vite's and not a reading of the file, because what a tool meets is what Vite
// makes of it -- `--port` over the file, and a port in use moved past or not.
const probe = `import net from 'node:net'
import { createServer, resolveConfig } from 'vite'

const [what, arg] = process.argv.slice(2)
const quiet = { logLevel: 'silent', optimizeDeps: { noDiscovery: true, include: [] } }

switch (what) {
case 'resolve': {
	const inline = arg === undefined ? {} : { server: { port: Number(arg) } }
	const c = await resolveConfig({ ...quiet, ...inline }, 'serve')
	console.log(JSON.stringify({ port: c.server.port ?? 0, strict: c.server.strictPort ?? false }))
	break
}
case 'listen': {
	const s = await createServer(quiet)
	await s.listen()
	// Asked at the address it bound, which is whichever of 127.0.0.1 and ::1
	// "localhost" came to first.
	const { address, family, port } = s.httpServer.address()
	const res = await fetch('http://' + (family === 'IPv6' ? '[' + address + ']' : address) + ':' + port + '/')
	console.log(JSON.stringify({ port, status: res.status }))
	await s.close()
	break
}
case 'taken': {
	const n = net.createServer()
	await new Promise((ok) => n.listen(Number(process.env.PORT), 'localhost', ok))
	const s = await createServer(quiet)
	try {
		await s.listen()
		console.log(JSON.stringify({ port: s.httpServer.address().port }))
		await s.close()
	} catch (err) {
		console.log(JSON.stringify({ refused: String(err && err.message) }))
	}
	n.close()
	break
}
}
process.exit(0)
`

// vitePage is the `ts/` of an app with Vite to run its configuration: the test
// app's page's, which is the Vite payday's pages are tried on. Skipped, saying
// so, where that page has nothing installed.
//
// `@vitejs/plugin-react` is a plugin that does nothing here. The test app's
// page does not install it, and what is asked of the configuration is its
// server, which the plugin has no part in.
func vitePage(t *testing.T, x *require.Assertions, dir string) string {
	t.Helper()

	modules, err := filepath.Abs(filepath.Join("..", "apptest", "ts", "node_modules"))
	x.NoError(err)
	if _, err := os.Stat(filepath.Join(modules, "vite", "package.json")); err != nil {
		t.Skip("the test app's page has no vite installed, so no configuration is loaded here: npm ci --prefix internal/apptest/ts")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not on PATH")
	}

	ts := filepath.Join(dir, "ts")
	nm := filepath.Join(ts, "node_modules")
	x.NoError(os.MkdirAll(filepath.Join(nm, "@vitejs", "plugin-react"), 0o755))
	x.NoError(os.Symlink(filepath.Join(modules, "vite"), filepath.Join(nm, "vite")))
	x.NoError(os.WriteFile(filepath.Join(nm, "@vitejs", "plugin-react", "package.json"),
		[]byte(`{"name": "@vitejs/plugin-react", "type": "module", "exports": "./index.js"}`+"\n"), 0o644))
	x.NoError(os.WriteFile(filepath.Join(nm, "@vitejs", "plugin-react", "index.js"),
		[]byte("export default function react() { return { name: 'react' } }\n"), 0o644))
	x.NoError(os.WriteFile(filepath.Join(ts, "probe.mjs"), []byte(probe), 0o644))

	return ts
}

// viteRun is the probe asked `args` in `ts` under `env`: what it printed, or what
// it said as it failed.
func viteRun(t *testing.T, ts string, env []string, args ...string) (map[string]any, string, error) {
	t.Helper()

	c := exec.CommandContext(t.Context(), "node", append([]string{"probe.mjs"}, args...)...)
	c.Dir = ts
	c.Env = append(withoutEnv(os.Environ(), "PORT"), env...)

	var stderr strings.Builder
	c.Stderr = &stderr
	out, err := c.Output()
	if err != nil {
		return nil, stderr.String(), err
	}

	v := map[string]any{}
	if err := json.Unmarshal(out, &v); err != nil {
		return nil, string(out) + stderr.String(), err
	}

	return v, stderr.String(), nil
}

func withoutEnv(env []string, name string) []string {
	out := []string{}
	for _, v := range env {
		if !strings.HasPrefix(v, name+"=") {
			out = append(out, v)
		}
	}

	return out
}

// freePort is a port nothing listens on, a moment ago.
func freePort(t *testing.T, x *require.Assertions) int {
	t.Helper()

	l, err := net.Listen("tcp", "localhost:0")
	x.NoError(err)
	defer l.Close()

	return l.Addr().(*net.TCPAddr).Port
}

// TestTheDevServerListensWherePortSays, of both configurations an app is
// written with: `pd new`'s, and `pd sandbox init`'s in its place.
//
// A tool that starts the page itself runs `npm run dev` with no terminal, says
// in `PORT` which port it will show, and shows what answers there. A dev
// server that does not hear it, or moves to the next port when that one is
// taken, is a frame on a port nothing answers on.
func TestTheDevServerListensWherePortSays(t *testing.T) {
	for _, sandbox := range []bool{false, true} {
		name := "pd new"
		if sandbox {
			name = "pd sandbox init"
		}

		t.Run(name, func(t *testing.T) {
			x := require.New(t)

			dir, l := scaffold(t, x)
			if sandbox {
				_, err := (pdcli.Sandbox{Layout: l}).Init()
				x.NoError(err)
			}
			ts := vitePage(t, x, dir)

			t.Run("there", func(t *testing.T) {
				x := require.New(t)
				p := freePort(t, x)

				v, stderr, err := viteRun(t, ts, []string{"PORT=" + strconv.Itoa(p)}, "listen")
				x.NoError(err, "%s", stderr)
				x.EqualValues(p, v["port"])
				x.EqualValues(200, v["status"])
			})

			t.Run("and nowhere else", func(t *testing.T) {
				x := require.New(t)
				p := freePort(t, x)

				v, stderr, err := viteRun(t, ts, []string{"PORT=" + strconv.Itoa(p)}, "taken")
				x.NoError(err, "%s", stderr)
				x.NotContains(v, "port", "a port in use was moved past")
				x.Contains(v["refused"], strconv.Itoa(p))
			})

			t.Run("not a port", func(t *testing.T) {
				x := require.New(t)

				for _, bad := range []string{"", "eighty", "80a", "0", "65536", "-1", "8080.5"} {
					_, stderr, err := viteRun(t, ts, []string{"PORT=" + bad}, "resolve")
					x.Error(err, "PORT=%q was taken", bad)
					x.Contains(stderr, "PORT", "PORT=%q was refused without naming it", bad)
				}
			})

			t.Run("a flag over it", func(t *testing.T) {
				x := require.New(t)

				v, stderr, err := viteRun(t, ts, []string{"PORT=4999"}, "resolve", "4998")
				x.NoError(err, "%s", stderr)
				x.EqualValues(4998, v["port"])
			})

			t.Run("not set", func(t *testing.T) {
				x := require.New(t)

				v, stderr, err := viteRun(t, ts, nil, "resolve")
				x.NoError(err, "%s", stderr)
				x.Contains([]any{0.0, 5173.0}, v["port"])
				x.Equal(false, v["strict"])
			})
		})
	}
}

// TestTheMigratingEntryIsWhatIsWritten: the function docs/migrating.md gives an
// app written before is the one both configurations carry, so the lines it
// adds are the lines a new app has.
func TestTheMigratingEntryIsWhatIsWritten(t *testing.T) {
	x := require.New(t)

	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "migrating.md"))
	x.NoError(err)
	_, entry, ok := strings.Cut(string(b), "\n## The dev server takes its port from `PORT`\n")
	x.True(ok, "docs/migrating.md has no entry for PORT")
	entry, _, _ = strings.Cut(entry, "\n## ")

	_, fn, ok := strings.Cut(entry, "\nfunction port()")
	x.True(ok, "the entry gives no function")
	fn, _, ok = strings.Cut(fn, "\n}\n")
	x.True(ok)
	fn = "function port()" + fn + "\n}\n"

	for _, p := range []string{
		filepath.Join("template", "ts", "vite.config.ts"),
		filepath.Join("template-sandbox", "ts", "vite.config.ts"),
	} {
		b, err := os.ReadFile(p)
		x.NoError(err)
		x.Contains(string(b), fn, p)
		x.Contains(string(b), "import { env } from 'node:process'", p)
		x.Contains(string(b), "...port()", p)
	}
}
