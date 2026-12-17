package pdcli_test

import (
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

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

	for _, v := range []string{"src/sandbox.ts", "src/sandbox-worker.ts"} {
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
	x.Contains(got, "drpc.UnaryInterceptor(unary)")
	x.Contains(got, "asset.SkipBridge(")
	x.Contains(got, "files.RegisterBridge(srv)")
	x.Contains(string(serve), "func (s *Server) Files(ctx context.Context, chain grpc.UnaryServerInterceptor) *asset.Handler")
	x.Contains(string(serve), "s.Files(ctx, s.unary).Mount(h.ServeMux)")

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

	_, err := (pdcli.Sandbox{Layout: l}).Init()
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
