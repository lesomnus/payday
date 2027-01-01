package pdcli_test

import (
	"encoding/json"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/mod/semver"

	"github.com/lesomnus/payday/internal/pdcli"
)

// TestTheSandboxIsNotWrittenByNew, which is the whole reason it is a command.
//
// `wasm/main.go` makes `github.com/lesomnus/grpc-dgram` a direct requirement of
// the app -- a module payday itself does not depend on -- so an app that is
// only a server must not acquire one by scaffolding. This is the assertion that
// keeps the two apart, since the cost of getting it wrong is invisible: the
// tree still builds.
func TestTheSandboxIsNotWrittenByNew(t *testing.T) {
	x := require.New(t)

	dir := filepath.Join(t.TempDir(), "app")
	x.NoError((pdcli.New{Dir: dir, Module: "github.com/acme/thing"}).Write())

	_, err := os.Stat(filepath.Join(dir, "wasm"))
	x.True(os.IsNotExist(err), "pd new wrote a sandbox")

	for _, v := range []string{"src/sandbox.ts", "src/sandbox-server.ts", "src/sandbox-worker.ts", "src/sandbox-page.tsx"} {
		_, err := os.Stat(filepath.Join(dir, "ts", v))
		x.True(os.IsNotExist(err), "pd new wrote %s", v)
	}
}

// scaffold is what `pd new` writes, discovered.
//
// A whole app rather than the two files [Discover] needs, because that is what
// `pd sandbox init` runs on and half of what it does is about the rest of it --
// whether there is a `cmd` to build on, and what `ts/vite.config.ts` says.
func scaffold(t *testing.T, x *require.Assertions) (string, pdcli.Layout) {
	t.Helper()

	dir := filepath.Join(t.TempDir(), "app")
	x.NoError((pdcli.New{Dir: dir, Module: "github.com/acme/thing"}).Write())

	l, err := pdcli.Discover(dir)
	x.NoError(err)

	return dir, l
}

// TestAnAppWithNoCmdIsRefused.
//
// The sandbox is this app's own `cmd` package with a different transport under
// it, so an app that moved or removed it has nothing for this to build on.
// Refused with the reason rather than written and left to fail at `go build`,
// where the message is about an import path and does not say what to do.
func TestAnAppWithNoCmdIsRefused(t *testing.T) {
	x := require.New(t)

	dir, l := scaffold(t, x)
	x.NoError(os.RemoveAll(filepath.Join(dir, "cmd")))

	_, err := (pdcli.Sandbox{Layout: l}).Init()
	x.ErrorContains(err, "cmd.Build")

	// And nothing was written, so a refusal leaves the working copy as it was.
	_, err = os.Stat(filepath.Join(dir, "wasm"))
	x.True(os.IsNotExist(err))
}

// TestTheSandboxIsGoThatParsesAndNamesThisApp.
//
// Parsed rather than compiled, for the reason
// [TestTheTemplateIsGoThatParses] gives: compiling it means a generation and a
// module graph. What is checked past parsing is the part a template gets wrong
// -- the import paths, which are the app's and not payday's.
// CI's fresh-app job generates and compiles the sandbox to check its APIs too.
func TestTheSandboxIsGoThatParsesAndNamesThisApp(t *testing.T) {
	x := require.New(t)

	dir, l := scaffold(t, x)

	steps, err := (pdcli.Sandbox{Layout: l}).Init()
	x.NoError(err)

	p := filepath.Join(dir, "wasm", "main.go")
	b, err := os.ReadFile(p)
	x.NoError(err)

	f, err := parser.ParseFile(token.NewFileSet(), p, b, parser.SkipObjectResolution)
	x.NoError(err)
	x.Equal("main", f.Name.Name)

	got := string(b)
	x.Contains(got, `app "github.com/acme/thing"`, "the generated messages")
	x.Contains(got, `"github.com/acme/thing/cmd"`, "the app's own wiring")
	x.NotContains(got, "apptest")

	// The tables, from the script and not from ent's migration engine, which
	// is 9 MB of Atlas in the page. CI's fresh-app job reads the whole graph.
	x.Contains(got, `"github.com/acme/thing/wasm/schema"`)
	x.Contains(got, "schema.Load(ctx, s.Db)")
	x.NotContains(got, "ent/migrate")
	x.NotContains(got, "payday/valid", "which imports the engine as well")
	for _, v := range []string{"schema.go", "schema_test.go"} {
		p := filepath.Join(dir, "wasm", "schema", v)
		_, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.SkipObjectResolution)
		x.NoError(err)
	}
	x.FileExists(filepath.Join(dir, "wasm", "schema", "schema.sql"), "embedded, so a build without it does not compile")
	x.Contains(strings.Join(steps, "\n"), "PDTEST_UPDATE=1 go test ./wasm/schema\n", "what writes the script")

	// The build tag, without which `go build ./...` compiles a main that names
	// a driver only wasm has.
	x.Contains(got, "//go:build js && wasm")

	// payday's ResourceService, assembled by the app's own `Resources` -- the
	// one its process serves, which `pd new` writes into cmd/serve.go -- and
	// what publishes a call's changes, without which every Watch the page
	// serves opens and then says nothing. Compiled by CI's fresh-app job.
	x.Contains(got, "s.Resources(ctx, c)")
	x.Contains(got, "pdpb.RegisterResourceServiceServer(srv, resources)")
	x.Contains(got, "s.Watch.Unary()")
	serve, err := os.ReadFile(filepath.Join(dir, "cmd", "serve.go"))
	x.NoError(err)
	x.Contains(string(serve), "func (s *Server) Resources(ctx context.Context, c Config) (*resource.Server, error)")

	// The files, to the page: the handler `serve.go` mounts, made by the one
	// method both use, through the chain the calls go through, and passed by
	// the stream interceptors. Without them a page's `AssetClient` given
	// `box.assets` is refused `unimplemented`.
	x.Contains(got, "files := s.Files(ctx, unary)")
	x.Contains(got, "door(unary)")
	x.Contains(got, "drpc.UnaryInterceptor(unary)")
	x.Contains(got, "asset.SkipBridge(")
	x.Contains(got, "files.RegisterBridge(srv)")
	x.Contains(string(serve), "func (s *Server) Files(ctx context.Context, chain grpc.UnaryServerInterceptor) *asset.Handler")
	x.Contains(string(serve), "s.Files(ctx, s.unary).Mount(h.ServeMux)")

	// The two doors: `box.dev` has what every call is asked, and
	// `box.transport` what the deployment closes as well.
	x.Contains(got, "append(slices.Clone(asked), grpcx.ClosedUnary(c.Server.Closed(pd.GeneralWrite)))")
	x.Contains(got, `gw.Door("dev", door(grpcx.ChainUnary(asked)))`)
	x.Contains(got, "gw.Serve(ctx, door(unary))")

	// And the two lines that must be in one file, in one file.
	w, err := os.ReadFile(filepath.Join(dir, "ts", "src", "sandbox-worker.ts"))
	x.NoError(err)
	x.Contains(string(w), "sqlite3-wasm-go")
	x.Contains(string(w), "@lesomnus/grpc-dgram/wasm/worker")

	// What is left to type. The wasm build is not run here for the reason
	// `pd new` does not run `go mod tidy`: it fetches a module and writes 65Mb.
	// It is a command, and what it does is TestABuildWritesWhatThePageRuns.
	joined := strings.Join(steps, "\n")
	x.Contains(joined, "go tool pd sandbox build .")
	x.NotContains(joined, "GOOS=js GOARCH=wasm go build", "the build is the command's, and written once")
	x.Contains(joined, "wasm_exec.js", "what the build puts beside the module, and why it is copied")
}

// TestTheSandboxIsNamedForItsApp: two apps' dev servers are one origin, and
// what a shared sandbox keeps there is under its name -- the lock, the channel,
// the record of the generation and the directory of the data -- so each app's
// says its own.
func TestTheSandboxIsNamedForItsApp(t *testing.T) {
	x := require.New(t)

	named := func(module string) string {
		dir := filepath.Join(t.TempDir(), "app")
		x.NoError((pdcli.New{Dir: dir, Module: module}).Write())
		_, err := (pdcli.Sandbox{Layout: must(pdcli.Discover(dir))}).Init()
		x.NoError(err)

		b, err := os.ReadFile(filepath.Join(dir, "ts", "src", "sandbox-server.ts"))
		x.NoError(err)
		x.NotContains(string(b), "{{")
		_, server, ok := strings.Cut(string(b), "export const server: Server = {\n")
		x.True(ok)
		server, _, _ = strings.Cut(server, "\n}\n")

		return server
	}

	x.Contains(named("github.com/acme/thing"), "\n\tname: 'thing',")
	x.Contains(named("github.com/acme/Other_App"), "\n\tname: 'other-app',")
}

// TestThePageIsToldItsServerInOneFile: what names the worker, the module and
// the Go runtime's script is the descriptor, `start({ server })` is given it,
// and no other file of the page knows which implementation it starts
// (docs/conformance.md, section 2).
func TestThePageIsToldItsServerInOneFile(t *testing.T) {
	x := require.New(t)

	dir, l := scaffold(t, x)
	_, err := (pdcli.Sandbox{Layout: l}).Init()
	x.NoError(err)
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, "ts", "src", name))
		x.NoError(err)

		return statements(string(b))
	}

	server := read("sandbox-server.ts")
	x.Contains(server, "import worker from './sandbox-worker.ts?worker&url'")
	x.NotContains(server, "worker: new URL(", "an asset to vite build, and not a worker")
	x.Contains(server, "\nworker,\n")
	x.Contains(server, "url: import.meta.env.BASE_URL + 'app.wasm',")
	x.Contains(server, "wasmExec: import.meta.env.BASE_URL + 'wasm_exec.js',")

	opts := read("sandbox.ts")
	x.Contains(opts, "import { server } from './sandbox-server.js'")
	x.Contains(opts, "export const opts: Opts = {\nserver,\nmode: SHARED ? 'shared' : 'tab',\n}\n")

	for _, name := range []string{"sandbox.ts", "sandbox-page.tsx", "main.tsx"} {
		got := read(name)
		x.NotContains(got, "app.wasm", name)
		x.NotContains(got, "wasm_exec", name)
		x.NotContains(got, "sandbox-worker", name)
	}
}

// TestASecondSandboxIsRefused. There is one of these, which is why the verb is
// `init`, and what is already there is somebody's.
func TestASecondSandboxIsRefused(t *testing.T) {
	x := require.New(t)

	_, l := scaffold(t, x)

	_, err := (pdcli.Sandbox{Layout: l}).Init()
	x.NoError(err)

	_, err = (pdcli.Sandbox{Layout: l}).Init()
	x.ErrorContains(err, "already there")
}

// TestTheSchemaIsWrittenIntoASandboxThatHasNone: `--schema` writes the files
// `init` would, where a sandbox from before them is, and nothing else of it.
func TestTheSchemaIsWrittenIntoASandboxThatHasNone(t *testing.T) {
	x := require.New(t)

	dir, l := scaffold(t, x)
	run := func(args ...string) (string, error) {
		var out strings.Builder
		c := pdcli.NewCmdRoot()
		c.Writer, c.ErrWriter = &out, io.Discard
		err := c.Run(t.Context(), append(append([]string{"sandbox", "init"}, args...), l.Root))
		return out.String(), err
	}

	// An app with no sandbox is refused, or what is left would be taken for one.
	_, err := run("--schema")
	x.ErrorContains(err, "has no sandbox")
	x.NoDirExists(filepath.Join(dir, "wasm"))

	_, err = run()
	x.NoError(err)

	schema := filepath.Join(dir, "wasm", "schema")
	files := func() map[string]string {
		vs := map[string]string{}
		es, err := os.ReadDir(schema)
		x.NoError(err)
		for _, e := range es {
			b, err := os.ReadFile(filepath.Join(schema, e.Name()))
			x.NoError(err)
			vs[e.Name()] = string(b)
		}
		return vs
	}
	want := files()
	x.Len(want, 3)

	x.NoError(os.RemoveAll(schema))
	standIn(t, x, dir, "func main() {}\n")
	x.NoError(os.Remove(filepath.Join(dir, "ts", "src", "sandbox.ts")))

	out, err := run("--schema")
	x.NoError(err)
	x.Equal(want, files())
	x.Contains(out, "PDTEST_UPDATE=1 go test ./wasm/schema\n", "what writes the script")
	x.Contains(out, "github.com/acme/thing/wasm/schema", "what main.go is to import")

	// The rest is the app's.
	b, err := os.ReadFile(filepath.Join(dir, "wasm", "main.go"))
	x.NoError(err)
	x.Contains(string(b), "func main() {}")
	x.NoFileExists(filepath.Join(dir, "ts", "src", "sandbox.ts"))

	// And a script that is there is not written over.
	_, err = run("--schema")
	x.ErrorContains(err, "already there")
}

// TestAViteConfigSomebodyEditedIsLeftAlone.
//
// The one file here that already exists is the app's, and payday does not edit
// what a person wrote. Replaced when it is still exactly what `pd new` left,
// reported otherwise -- and the report has to carry both settings, because a
// page missing either fails in a way that does not name it.
func TestAViteConfigSomebodyEditedIsLeftAlone(t *testing.T) {
	x := require.New(t)

	dir, l := scaffold(t, x)

	p := filepath.Join(dir, "ts", "vite.config.ts")
	mine := "// mine\nexport default {}\n"
	x.NoError(os.WriteFile(p, []byte(mine), 0o644))

	steps, err := (pdcli.Sandbox{Layout: l}).Init()
	x.NoError(err)

	b, err := os.ReadFile(p)
	x.NoError(err)
	x.Equal(mine, string(b), "somebody's configuration was overwritten")

	joined := strings.Join(steps, "\n")
	x.Contains(joined, "optimizeDeps")
	x.Contains(joined, "Cross-Origin-Embedder-Policy")
	// Two, and no plugin for grpc-dgram's worker module: at the floor
	// installed the package says it has side effects, which is what a `vite
	// build` needs, and asks nothing of somebody's configuration.
	x.NotContains(joined, "dgramWorker")
	x.NotContains(joined, "worker: {")
	x.Contains(joined, "npm install @lesomnus/grpc-dgram@^"+pdcli.DgramFloor+" ")

	// And the rest was still written: a working copy this could not finish is
	// not one it half-finished.
	_, err = os.Stat(filepath.Join(dir, "wasm", "main.go"))
	x.NoError(err)
}

// TestAnUntouchedViteConfigIsReplaced, which is the other half of the same
// rule and the case nearly every app is in.
func TestAnUntouchedViteConfigIsReplaced(t *testing.T) {
	x := require.New(t)

	dir, l := scaffold(t, x)

	steps, err := (pdcli.Sandbox{Layout: l}).Init()
	x.NoError(err)

	b, err := os.ReadFile(filepath.Join(dir, "ts", "vite.config.ts"))
	x.NoError(err)
	x.Contains(string(b), "optimizeDeps")
	x.Contains(string(b), "Cross-Origin-Opener-Policy")

	// The page still builds: what was there before is still there.
	x.Contains(string(b), "@vitejs/plugin-react")

	// And a demo build compresses. `pd doctor` does not check for this -- a
	// missing compression is a bigger download and not a failure that hides
	// its cause -- so this is the only thing that would notice it going.
	x.Contains(string(b), "brotli()")

	// And a build with the variable set runs. The worker's own build keeps
	// grpc-dgram's worker module because the package at the floor says it has
	// side effects, so no plugin here says it. CI's fresh-app job builds it and
	// looks. Its other half is how sandbox-server.ts names the worker.
	x.NotContains(string(b), "dgramWorker")
	x.Contains(strings.Join(steps, "\n"), "npm install @lesomnus/grpc-dgram@^"+pdcli.DgramFloor+" ")

	// The floor is the one the page package has for it, so what the step
	// installs side by side resolves.
	pkg, err := os.ReadFile(filepath.Join("..", "..", "ts", "package.json"))
	x.NoError(err)
	var page struct {
		PeerDependencies map[string]string `json:"peerDependencies"`
	}
	x.NoError(json.Unmarshal(pkg, &page))
	x.Equal("^"+pdcli.DgramFloor, page.PeerDependencies["@lesomnus/grpc-dgram"])
}

// TestWhatASandboxBuildWritesIsIgnored, by git itself where there is one: the
// two files `pd sandbox build` writes, and the file a person keeps the mode in.
// `pd new` writes no rule for them, since an app with no sandbox has none of
// them.
func TestWhatASandboxBuildWritesIsIgnored(t *testing.T) {
	x := require.New(t)

	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git to ask")
	}

	dir, l := scaffold(t, x)
	run := func(args ...string) string {
		cmd := exec.CommandContext(t.Context(), git, args...)
		cmd.Dir = dir
		b, err := cmd.CombinedOutput()
		x.NoError(err, "%s", b)

		return string(b)
	}
	run("init", "-q")

	steps, err := (pdcli.Sandbox{Layout: l}).Init()
	x.NoError(err)
	x.NotContains(strings.Join(steps, "\n"), ".gitignore", "nothing is left to add")

	x.NoError(os.MkdirAll(filepath.Join(dir, "ts", "public"), 0o755))
	for _, v := range []string{"public/app.wasm", "public/wasm_exec.js", ".env.development.local", "public/logo.svg"} {
		x.NoError(os.WriteFile(filepath.Join(dir, "ts", v), nil, 0o644))
	}

	got := run("status", "--porcelain", "--untracked-files=all")
	x.NotContains(got, "app.wasm")
	x.NotContains(got, "wasm_exec.js")
	x.NotContains(got, ".env")
	x.Contains(got, "ts/public/logo.svg", "what the app puts in public/ is tracked")
	x.Contains(got, "ts/.gitignore")
}

// TestAnIgnoreFileSomebodyWroteIsLeftAlone, and what to add to it is said.
func TestAnIgnoreFileSomebodyWroteIsLeftAlone(t *testing.T) {
	x := require.New(t)

	dir, l := scaffold(t, x)

	p := filepath.Join(dir, "ts", ".gitignore")
	mine := "/coverage\n"
	x.NoError(os.WriteFile(p, []byte(mine), 0o644))

	steps, err := (pdcli.Sandbox{Layout: l}).Init()
	x.NoError(err)

	b, err := os.ReadFile(p)
	x.NoError(err)
	x.Equal(mine, string(b), "somebody's ignore rules were overwritten")

	joined := strings.Join(steps, "\n")
	x.Contains(joined, "/public/app.wasm")
	x.Contains(joined, "/public/wasm_exec.js")
	x.Contains(joined, "/.env*.local")
}

// The line of `ts/src/main.tsx` that picks how the page reaches the app, as
// `pd new` writes it and as `pd sandbox init` leaves it. Written out here
// rather than read off the package, so that a change to either is a change
// this test is changed for.
const (
	pageDirect  = "const backend: Promise<Backend> = Promise.resolve(direct)"
	pageSandbox = "const backend: Promise<Backend> = import.meta.env.VITE_PAYDAY_SANDBOX ? import('./sandbox-page.js').then((m) => m.sandboxed()) : Promise.resolve(direct)"
)

// TestAnUntouchedPageIsWiredToTheSandbox: after `pd new` and `pd sandbox
// init`, the page reaches the app through the sandbox when it is served with
// the variable set, behind payday's screen and overlay, and nothing else about
// `main.tsx` changed -- it is what `pd new` wrote with one line different.
//
// That the branch is dropped from a build for a real server is the bundler's,
// and is CI's fresh-app job: it builds the page both ways.
func TestAnUntouchedPageIsWiredToTheSandbox(t *testing.T) {
	x := require.New(t)

	dir, l := scaffold(t, x)
	p := filepath.Join(dir, "ts", "src", "main.tsx")
	was, err := os.ReadFile(p)
	x.NoError(err)
	x.Equal(1, strings.Count(string(was), pageDirect), "the line `pd sandbox init` changes is not in what `pd new` writes, once")

	steps, err := (pdcli.Sandbox{Layout: l}).Init()
	x.NoError(err)

	got, err := os.ReadFile(p)
	x.NoError(err)
	x.Equal(strings.Replace(string(was), pageDirect, pageSandbox, 1), string(got))

	// The rest of the wiring, and the UI it draws with: payday's, so the app
	// writes none -- and no OPFS or cross-tab code of its own either.
	b, err := os.ReadFile(filepath.Join(dir, "ts", "src", "sandbox-page.tsx"))
	x.NoError(err)
	page := string(b)
	x.Contains(page, "from '@lesomnus/payday/react/sandbox'")
	x.Contains(page, "<SandboxScreen opts={opts}>")
	x.Contains(page, "<SandboxOverlay sandbox={box}")
	x.Contains(page, "export function sandboxed(): Promise<Backend>")
	x.NotContains(page, "getDirectory", "the page's own OPFS code")
	x.NotContains(page, "BroadcastChannel", "the page's own cross-tab code")

	// The store's mirror is named for the generation, so a reset's old rows
	// are not what a reload draws.
	x.Contains(page, "store: (identity) => `${identity}@${box.state.generation ?? ''}`")

	// The page's own calls are on the door a real server has, and the panel's
	// edits on the other; and the panel is drawn where the store is.
	x.Contains(page, "transport: (who) => withHeaders(box.transport, ")
	x.Contains(page, "dev={withHeaders(box.dev, ")
	x.Equal(1, strings.Count(page, "box.transport,"))
	x.Contains(string(got), "<Page who={who} files={files} onSignOut={out} />\n				{b.panel?.(who)}\n			</Provider>")

	// One place goes to the root on a new generation, and the page uses it.
	b, err = os.ReadFile(filepath.Join(dir, "ts", "src", "sandbox.ts"))
	x.NoError(err)
	x.Equal(1, strings.Count(string(b), "location."), "sandbox.ts moves the page in more than one place")
	x.Contains(string(b), "location.replace(import.meta.env.BASE_URL)")
	x.Contains(page, "useEffect(() => follow(box), [box])")
	x.NotContains(page, "location.")
	x.NotContains(page, "onGeneration", "a second place that acts on a new generation")

	// And how to see it, which is the variable, kept where a build does not read it.
	joined := strings.Join(steps, "\n")
	x.Contains(joined, "VITE_PAYDAY_SANDBOX=tab > ts/.env.development.local")
	x.Contains(joined, "@lesomnus/payday@^"+pdcli.PageFloor)
	for _, f := range pdcli.Floors {
		if f.Name == "@lesomnus/payday" {
			x.GreaterOrEqual(semver.Compare("v"+pdcli.PageFloor, "v"+f.Minimum), 0, "the step takes the page below its floor, %s", f.Minimum)
		}
	}
	x.NotContains(joined, "onProgress", "the advice from before payday drew the wait")
	x.NotContains(joined, "main.tsx", "a page that was replaced is not one to change")
}

// TestAPageSomebodyEditedIsLeftAlone, and is told the one line.
func TestAPageSomebodyEditedIsLeftAlone(t *testing.T) {
	x := require.New(t)

	dir, l := scaffold(t, x)

	p := filepath.Join(dir, "ts", "src", "main.tsx")
	was, err := os.ReadFile(p)
	x.NoError(err)
	mine := strings.Replace(string(was), "void boot()", "// mine\nvoid boot()", 1)
	x.NotEqual(string(was), mine)
	x.NoError(os.WriteFile(p, []byte(mine), 0o644))

	steps, err := (pdcli.Sandbox{Layout: l}).Init()
	x.NoError(err)

	b, err := os.ReadFile(p)
	x.NoError(err)
	x.Equal(mine, string(b), "somebody's page was overwritten")

	joined := strings.Join(steps, "\n")
	x.Contains(joined, "ts/src/main.tsx is not what `pd new` wrote")
	x.Contains(joined, pageSandbox)
	x.Contains(joined, "docs/migrating.md", "where a page from before `Backend` is told what to do")

	// And the rest was still written.
	_, err = os.Stat(filepath.Join(dir, "ts", "src", "sandbox-page.tsx"))
	x.NoError(err)
}

// TestTheSearchGuideIsWhatIsWritten: the Go of docs/guide/search.md § 10, each
// block where it says it is -- what `Server.Resources` ends with in an app `pd
// new` wrote, what it becomes once the app declares a search (the test app's
// own, which every search test runs, with its engine where the guide has
// none), and what a sandbox adds, which `pd sandbox init` writes.
//
// The guide is how an app that was written before finds the lines, and a line
// it names that the templates no longer write is a line nobody can find.
func TestTheSearchGuideIsWhatIsWritten(t *testing.T) {
	x := require.New(t)

	guide, err := os.ReadFile(filepath.Join("..", "..", "docs", "guide", "search.md"))
	x.NoError(err)
	_, section, ok := strings.Cut(string(guide), "\n## 10. Serving it, and the sandbox\n")
	x.True(ok, "the guide has no section on serving it")
	section, _, _ = strings.Cut(section, "\n## ")

	blocks := []string{}
	for _, b := range strings.Split(section, "\n```")[1:] {
		lang, body, ok := strings.Cut(b, "\n")
		if ok && lang == "go" {
			blocks = append(blocks, statements(body))
		}
	}
	x.Len(blocks, 4, "Go blocks in the section")

	dir, l := scaffold(t, x)
	_, err = (pdcli.Sandbox{Layout: l}).Init()
	x.NoError(err)
	read := func(p ...string) string {
		b, err := os.ReadFile(filepath.Join(p...))
		x.NoError(err)
		return statements(string(b))
	}

	x.Contains(read(dir, "cmd", "serve.go"), blocks[0], "what a new app's Resources ends with")
	// What it becomes for an app that declares a search and keeps no queue:
	// no app here is one -- the test app keeps a queue, and its lines are
	// § 12's searcher (TestTheQueueGuideIsWhatIsWritten) -- so what is held
	// is that it is what the generated Searcher.Search does with an engine.
	x.Contains(blocks[1], "searching, err := pd.Search(s.Walled, guard, nil)")
	x.Contains(blocks[1], "searching.Log = log.From(ctx)")
	x.Contains(blocks[1], "resource.WithSearch(searching))")
	x.Contains(read(dir, "wasm", "main.go"), blocks[2], "the sandbox's interceptor")
	x.Contains(read(dir, "wasm", "main.go"), blocks[3], "the sandbox's service")
}

// statements is Go with each line's indentation, and every comment line and
// blank line, taken out: what a block in a guide and the file it is from both
// say, whatever either explains around it.
func statements(s string) string {
	out := []string{}
	for _, v := range strings.Split(s, "\n") {
		v = strings.TrimSpace(v)
		if v == "" || strings.HasPrefix(v, "//") {
			continue
		}
		out = append(out, v)
	}
	return strings.Join(out, "\n")
}

// standIn is a `wasm/main.go` that compiles in an app nobody has generated.
//
// The one `pd sandbox init` writes imports the app's generated packages and
// `github.com/lesomnus/grpc-dgram`, so compiling it means a generation and a
// module fetched -- CI's fresh-app job does both, and builds it with `pd sandbox
// build`. What a test here holds is what the command does around the
// compiler: which compiler, which files, where, and what it says.
func standIn(t *testing.T, x *require.Assertions, dir string, src string) {
	t.Helper()

	x.NoError(os.WriteFile(filepath.Join(dir, "wasm", "main.go"), []byte("//go:build js && wasm\n\npackage main\n\n"+src), 0o644))
}

// TestABuildWritesWhatThePageRuns: both files, where the page asks for them,
// and the toolchain's `wasm_exec.js` byte for byte -- so `pd doctor` has
// nothing to say of it.
func TestABuildWritesWhatThePageRuns(t *testing.T) {
	x := require.New(t)

	dir, l := scaffold(t, x)
	_, err := (pdcli.Sandbox{Layout: l}).Init()
	x.NoError(err)
	standIn(t, x, dir, "func main() {}\n")

	// The tag, because a sandbox built without it carries `x/net/trace` and
	// the `html/template` it renders `/debug/requests` with -- 1.4 MB for a
	// handler nothing registers, in a page that serves with `grpc-dgram` and
	// never reaches `grpc.Server` at all. Nothing else would report it: the
	// module works either way and the only symptom is its size. So a file
	// that compiles only without it.
	x.NoError(os.WriteFile(filepath.Join(dir, "wasm", "traced.go"),
		[]byte("//go:build js && wasm && !grpcnotrace\n\npackage main\n\nvar _ = builtWithoutTheTag\n"), 0o644))

	var out, errOut strings.Builder
	got, err := (pdcli.Sandbox{Layout: l}).Build(t.Context(), &out, &errOut)
	x.NoError(err, "%s", errOut.String())

	goroot, err := exec.CommandContext(t.Context(), "go", "env", "GOROOT").Output()
	x.NoError(err)
	want, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(goroot)), "lib", "wasm", "wasm_exec.js"))
	x.NoError(err)
	have, err := os.ReadFile(filepath.Join(dir, "ts", "public", "wasm_exec.js"))
	x.NoError(err)
	x.Equal(want, have, "wasm_exec.js is not the toolchain's")

	// A module, and one built for the page: what the browser compiles starts
	// with WebAssembly's magic.
	b, err := os.ReadFile(filepath.Join(dir, "ts", "public", "app.wasm"))
	x.NoError(err)
	x.Equal([]byte("\x00asm"), b[:4])

	x.Equal(filepath.ToSlash(filepath.Join("ts", "public", "wasm_exec.js")), got.Exec)
	x.Equal(filepath.ToSlash(filepath.Join("ts", "public", "app.wasm")), got.Module)
	x.Equal(int64(len(b)), got.Size)

	x.NotContains(found(t, l), "wasm_exec.js")
}

// TestABuildGoesWhereItIsSent: both files into the directory named, which is
// made and is the working directory's to name, and nothing in the app's own.
func TestABuildGoesWhereItIsSent(t *testing.T) {
	x := require.New(t)

	dir, l := scaffold(t, x)
	_, err := (pdcli.Sandbox{Layout: l}).Init()
	x.NoError(err)
	standIn(t, x, dir, "func main() {}\n")

	page := t.TempDir()
	t.Chdir(page)

	var out, errOut strings.Builder
	got, err := (pdcli.Sandbox{Layout: l, Out: "public/fleet"}).Build(t.Context(), &out, &errOut)
	x.NoError(err, "%s", errOut.String())
	x.Equal("public/fleet/wasm_exec.js", got.Exec)
	x.Equal("public/fleet/app.wasm", got.Module)

	fi, err := os.Stat(filepath.Join(page, "public", "fleet", "app.wasm"))
	x.NoError(err)
	x.Equal(fi.Size(), got.Size)
	x.FileExists(filepath.Join(page, "public", "fleet", "wasm_exec.js"))

	x.NoFileExists(filepath.Join(dir, "ts", "public", "app.wasm"))
	x.NoFileExists(filepath.Join(dir, "ts", "public", "wasm_exec.js"))
}

// TestABuildThatFailsSaysWhyAndFails. The compiler's own words, on the stream
// it was given, and an exit status that is not 0 -- which is all an install
// step is read by.
func TestABuildThatFailsSaysWhyAndFails(t *testing.T) {
	x := require.New(t)

	dir, l := scaffold(t, x)
	_, err := (pdcli.Sandbox{Layout: l}).Init()
	x.NoError(err)
	standIn(t, x, dir, "func main() { undefinedHere() }\n")

	var out, errOut strings.Builder
	_, err = (pdcli.Sandbox{Layout: l}).Build(t.Context(), &out, &errOut)
	x.Error(err)
	x.Contains(errOut.String(), "undefinedHere")

	_, err = os.Stat(filepath.Join(dir, "ts", "public", "app.wasm"))
	x.True(os.IsNotExist(err), "a failed build left a module")
}

// TestAnAppWithNoSandboxIsNotBuilt, and is told where one comes from.
func TestAnAppWithNoSandboxIsNotBuilt(t *testing.T) {
	x := require.New(t)

	dir, l := scaffold(t, x)

	var out, errOut strings.Builder
	_, err := (pdcli.Sandbox{Layout: l}).Build(t.Context(), &out, &errOut)
	x.ErrorContains(err, "pd sandbox init")

	_, err = os.Stat(filepath.Join(dir, "ts", "public"))
	x.True(os.IsNotExist(err), "a refusal wrote something")
}

// linking is a sandbox whose main imports `via`, a package of the app, and
// `via` the migration package of an app that was generated.
func linking(t *testing.T, x *require.Assertions) (string, pdcli.Layout) {
	t.Helper()

	dir, l := scaffold(t, x)
	_, err := (pdcli.Sandbox{Layout: l}).Init()
	x.NoError(err)
	standIn(t, x, dir, "import _ \"github.com/acme/thing/via\"\n\nfunc main() {}\n")

	for p, src := range map[string]string{
		"via/via.go":                      "package via\n\nimport _ \"github.com/acme/thing/internal/ent/migrate\"\n",
		"internal/ent/migrate/migrate.go": "package migrate\n",
	} {
		p = filepath.Join(dir, filepath.FromSlash(p))
		x.NoError(os.MkdirAll(filepath.Dir(p), 0o755))
		x.NoError(os.WriteFile(p, []byte(src), 0o644))
	}

	return dir, l
}

// TestASandboxThatLinksTheMigrationIsNotBuilt, and is told which import brings
// it. The page would work, and be 9 MB of Atlas larger, which nothing else says.
func TestASandboxThatLinksTheMigrationIsNotBuilt(t *testing.T) {
	x := require.New(t)
	dir, l := linking(t, x)

	var out, errOut strings.Builder
	_, err := (pdcli.Sandbox{Layout: l}).Build(t.Context(), &out, &errOut)
	x.ErrorContains(err, strings.Join([]string{
		"github.com/acme/thing/wasm",
		"github.com/acme/thing/via",
		"github.com/acme/thing/internal/ent/migrate",
	}, "\n      -> "))

	_, err = os.Stat(filepath.Join(dir, "ts", "public"))
	x.True(os.IsNotExist(err), "a refusal wrote something")
}

// TestASandboxIsNotBuiltOverWhatTheAppDenies: `--deny`, as often as it is
// given, and in the patterns `go list` takes.
func TestASandboxIsNotBuiltOverWhatTheAppDenies(t *testing.T) {
	x := require.New(t)
	dir, l := linking(t, x)
	x.NoError(os.WriteFile(filepath.Join(dir, "via", "via.go"), []byte("package via\n\nimport _ \"text/template/parse\"\n"), 0o644))

	run := func(args ...string) error {
		c := pdcli.NewCmdRoot()
		c.Writer, c.ErrWriter = io.Discard, io.Discard
		return c.Run(t.Context(), append(append([]string{"sandbox", "build"}, args...), l.Root))
	}

	x.NoError(run())
	x.NoError(run("--deny", "text/template", "--deny", "github.com/acme"))
	for _, v := range []string{"text/template/parse", "text/template/...", "text/...", "github.com/acme/thing/via/...", ".../parse"} {
		x.ErrorContains(run("--deny", "example.com/none", "--deny", v), "-> github.com/acme/thing/via", v)
	}
}
