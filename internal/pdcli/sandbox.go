package pdcli

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/template"
)

// The sandbox half of the template, embedded separately from the rest.
//
// Separately because `pd new` must not write it. The sandbox is only worth
// having to somebody who is building the page as well, and it is not free to
// the rest: `wasm/main.go` imports `github.com/lesomnus/grpc-dgram`, which
// becomes a **direct** requirement of the app -- a module payday itself does
// not depend on. A backend-only app should not acquire one by scaffolding.
//
// `pd new` writes `ts/` to everybody and that is not the same imposition: an
// unused directory costs nothing, and an unused module requirement is in
// `go.mod`, in the sums, and in every audit of what this app depends on.
//
//go:embed all:template-sandbox
var sandboxTree embed.FS

// DirWasm is the second entry point: the app, built for a platform with no file
// system, no listener and no network.
const DirWasm = "wasm"

// DgramFloor is the oldest `@lesomnus/grpc-dgram` a sandbox's page may have:
// the first whose worker knows doors, and the one `@lesomnus/payday` at
// [PageFloor] asks for. On an older one `box.dev` is served by the `app` door,
// which refuses the panel's edits, and a refusal arrives without its details,
// so `violations` and `reasonOf` find nothing in a sandbox.
//
// Every version from here on also says in its `package.json` that
// `@lesomnus/grpc-dgram/wasm/worker` has side effects, which 0.1.2 did not:
// importing that module is what makes the worker serve, and a `vite build` that
// drops the import leaves a page waiting at "starting the server" for good. The
// template's `vite.config.ts` has no plugin that keeps it because of this floor.
//
// `pd doctor` checks for it; it is not in [Floors], which are held to the page
// `pd new` writes, and that page has no sandbox.
const DgramFloor = "0.1.4"

// PageFloor is the `@lesomnus/payday` the steps of `pd sandbox init` install,
// and the oldest a sandbox's page is held to. What `ts/src/sandbox-page.tsx`
// draws its wait and its corner with, `@lesomnus/payday/react/sandbox`, is
// there from 0.1.14; the sandbox's page is the app's page, though, and that one
// has a floor in [Floors], so this is no lower: the step sets the range in the
// app's package.json, and a lower one would take the page below it.
const PageFloor = "0.2.0"

// Sandbox is `pd sandbox init` -- the files an app needs to run itself in a
// page, written once and then the app's.
//
// # Why it is `init` and not `add`
//
// There is one of these. `pd entity add` is `add` because an app has many
// entities and each is a separate thing to name; a second sandbox is not a
// thing to have, and a verb that suggested otherwise would be inviting a
// question with no answer.
type Sandbox struct {
	Layout Layout

	// Deny is what else [Sandbox.Build] refuses to link, beside [engines]: an
	// import path each, where `...` is any part of one, as `go list` has it.
	Deny []string

	// Out is the directory [Sandbox.Build] writes into, as the working
	// directory names it, or empty for the app's `ts/public`.
	Out string
}

// ErrSandbox is a working copy this cannot be written into.
type ErrSandbox struct {
	// What is wrong, and Fix is what to do about it when there is such a thing.
	What string
	Fix  string
}

func (e ErrSandbox) Error() string {
	if e.Fix == "" {
		return e.What
	}

	return e.What + "\n\n    " + strings.ReplaceAll(e.Fix, "\n", "\n    ")
}

// Init writes the sandbox and answers with what is left to type.
//
// What it will not do is edit a file somebody else wrote. `ts/vite.config.ts`
// and `ts/src/main.tsx` are the two files here that `pd new` wrote, and each is
// replaced only when it is still byte-for-byte what `pd new` left -- otherwise
// what to change is reported for the app to do, which is the same rule `pd gen`
// holds to about hand-written Go.
func (s Sandbox) Init() ([]string, error) {
	l := s.Layout

	// The sandbox is the app's `cmd` package with a different transport under
	// it, so an app that moved or removed it has nothing for this to build on.
	// Refused with the reason rather than written and left to fail at `go
	// build`, where the message is about an import path.
	if _, err := os.Stat(l.Path("cmd")); err != nil {
		return nil, ErrSandbox{
			What: fmt.Sprintf("%s builds on cmd.Build, cmd.Config and cmd.Resolver, and there is no %s",
				DirWasm, l.Rel("cmd")),
			Fix: "the sandbox is this app's own server on a message port; there is nothing to serve without them",
		}
	}

	// Refused rather than merged, the same way `pd new` refuses a directory
	// that is not empty: what is there is somebody's, and a sandbox that has
	// been edited is the likeliest thing to be there.
	if _, err := os.Stat(l.Path(DirWasm)); err == nil {
		return nil, ErrSandbox{
			What: fmt.Sprintf("%s is already there, so this app has a sandbox", l.Rel(DirWasm)),
			Fix:  fmt.Sprintf("delete %s to have it written again", l.Rel(DirWasm)),
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}

	// The vite configuration is decided before anything is written, so that a
	// working copy this cannot finish is one nothing was written into.
	vite, viteWhy, err := s.vite()
	if err != nil {
		return nil, err
	}
	page, pageWhy, err := s.page()
	if err != nil {
		return nil, err
	}
	ignore, ignoreWhy, err := s.ignore()
	if err != nil {
		return nil, err
	}

	if err := s.write("template-sandbox", func(rel string) bool {
		return (rel != "ts/vite.config.ts" || vite) && (rel != "ts/.gitignore" || ignore)
	}); err != nil {
		return nil, err
	}

	if page != nil {
		if err := os.WriteFile(l.Path("ts", "src", "main.tsx"), page, 0o644); err != nil {
			return nil, err
		}
	}

	vs := s.steps(viteWhy)
	if pageWhy != "" {
		vs = append(vs, "", "# "+strings.ReplaceAll(pageWhy, "\n", "\n# "))
	}
	if ignoreWhy != "" {
		vs = append(vs, "", "# "+strings.ReplaceAll(ignoreWhy, "\n", "\n# "))
	}

	return vs, nil
}

// InitSchema is `pd sandbox init --schema`: [DirSchema] alone, into an app
// whose sandbox was written before there was one, and what is left to type.
//
// `wasm/main.go` is the app's and is not edited: the line that loads the
// script is said. Without one it is refused, since what it would leave is a
// `wasm/` that [Sandbox.Init] takes for a sandbox.
func (s Sandbox) InitSchema() ([]string, error) {
	l := s.Layout

	if _, err := os.Stat(l.Path(DirWasm, "main.go")); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}

		return nil, ErrSandbox{
			What: fmt.Sprintf("%s is not there, so this app has no sandbox to give a schema", l.Rel(DirWasm, "main.go")),
			Fix:  "`pd sandbox init` without --schema writes the whole of one",
		}
	}
	if _, err := os.Stat(l.Path(DirSchema)); err == nil {
		return nil, ErrSandbox{
			What: fmt.Sprintf("%s is already there", l.Rel(DirSchema)),
			Fix:  fmt.Sprintf("delete %s to have it written again", l.Rel(DirSchema)),
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}

	if err := s.write("template-sandbox/"+DirSchema, func(string) bool { return true }); err != nil {
		return nil, err
	}

	return []string{
		"go mod tidy",
		"",
		"# the tables, as a script. Again after every change to the schema; `go test",
		"# ./...` fails until it is.",
		writeSchema,
		"",
		"# then, in " + l.Rel(DirWasm, "main.go") + ", import " + l.Module + "/" + DirSchema + " in place of",
		"# " + l.Module + "/" + DirEnt + "/migrate, and make the tables with",
		"#",
		"#     schema.Load(ctx, s.Db)",
		"go tool pd sandbox build .",
	}, nil
}

// DirSchema is the sandbox's tables, as one SQL script and what loads it.
const DirSchema = DirWasm + "/schema"

// writeSchema is what writes the script from the app's schema.
const writeSchema = "PDTEST_UPDATE=1 go test ./" + DirSchema

// write writes the files under `root` of [sandboxTree] that `keep` says, each
// where the app has it.
func (s Sandbox) write(root string, keep func(rel string) bool) error {
	l := s.Layout
	data := struct{ Module, Pkg, Name string }{
		Module: l.Module,
		Pkg:    l.Pkg,
		Name:   name(l.Module),
	}

	return fs.WalkDir(sandboxTree, root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}

		rel := strings.TrimPrefix(p, "template-sandbox/")
		if !keep(rel) {
			return nil
		}

		b, err := sandboxTree.ReadFile(p)
		if err != nil {
			return err
		}

		if strings.HasSuffix(rel, ".tmpl") {
			t, err := template.New(rel).Parse(string(b))
			if err != nil {
				return fmt.Errorf("%s: %w", rel, err)
			}

			sb := &strings.Builder{}
			if err := t.Execute(sb, data); err != nil {
				return fmt.Errorf("%s: %w", rel, err)
			}

			b = []byte(sb.String())
			rel = strings.TrimSuffix(rel, ".tmpl")
		}

		out := l.Path(filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return err
		}

		return os.WriteFile(out, b, 0o644)
	})
}

// ignore reports whether `ts/.gitignore` may be written, and what to say when
// it may not.
//
// It is here and not in what `pd new` writes, because everything it names is
// the sandbox's: an app that has none never has the files, and one that grew
// a sandbox later gets the rules with it. In `ts/` and not in `ts/public/`,
// which Vite copies into every build as it is, dotfiles included. `pd new`
// writes no `ts/.gitignore`, so one that is there is the app's own.
func (s Sandbox) ignore() (bool, string, error) {
	have, err := os.ReadFile(s.Layout.Path("ts", ".gitignore"))
	if os.IsNotExist(err) {
		return true, "", nil
	}
	if err != nil {
		return false, "", err
	}

	want, err := sandboxTree.ReadFile("template-sandbox/ts/.gitignore")
	if err != nil {
		return false, "", err
	}
	if bytes.Equal(bytes.TrimSpace(have), bytes.TrimSpace(want)) {
		return true, "", nil
	}

	return false, fmt.Sprintf("%s is this app's own, so it was left alone. Add:\n\n%s",
		s.Layout.Rel("ts", ".gitignore"), strings.TrimSpace(string(want))), nil
}

// The line of `ts/src/main.tsx` that says how the page reaches the app, as `pd
// new` writes it and as a page with a sandbox has it. The second is the whole
// of the wiring `main.tsx` carries: `ts/src/sandbox-page.tsx` is the rest, and
// it is behind a dynamic `import()` on a variable Vite writes into the build as
// a constant, so a build for a real server drops the branch and carries none
// of the sandbox -- not the page's half, not the runtime, not the wasm glue.
//
// `import.meta.env.VITE_PAYDAY_SANDBOX` and not `import.meta.env['...']`, which
// the rest of the page writes: Vite replaces the property read and not the
// index, and a branch on an index is one the bundler cannot drop. Built with
// the index, a page for a real server carries a 90 kB chunk of sandbox it
// never loads; measured on an app `pd new` wrote, with Vite 8.4.
//
// One variable and not two. `VITE_PAYDAY_SANDBOX` was already the mode
// `sandbox.ts` reads, `shared` or a server per tab; set at all, it is now also
// what puts the page on the sandbox, so `tab` is the sandbox with a server per
// tab. A second variable for "is this a sandbox" would have a combination
// that means nothing: a mode, and no sandbox.
const (
	pageDirect  = "const backend: Promise<Backend> = Promise.resolve(direct)"
	pageSandbox = "const backend: Promise<Backend> = import.meta.env.VITE_PAYDAY_SANDBOX ? import('./sandbox-page.js').then((m) => m.sandboxed()) : Promise.resolve(direct)"
)

// page is the `ts/src/main.tsx` to write, or nil and what to say instead.
//
// The rule is [Sandbox.vite]'s: replaced when it is still exactly what `pd
// new` wrote, and left alone otherwise. What is said then is the one line, and
// where it goes in a page `pd new` wrote: a page that has changed around it
// has decided something, and the line is all that differs.
func (s Sandbox) page() ([]byte, string, error) {
	p := s.Layout.Path("ts", "src", "main.tsx")

	have, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		// No page at all, or one somewhere else: nothing to replace, and
		// nothing to write a page into.
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}

	b, err := tree.ReadFile("template/ts/src/main.tsx.tmpl")
	if err != nil {
		return nil, "", err
	}
	t, err := template.New("main.tsx").Parse(string(b))
	if err != nil {
		return nil, "", err
	}
	was := &strings.Builder{}
	if err := t.Execute(was, struct{ Module, Name, Env string }{Name: name(s.Layout.Module)}); err != nil {
		return nil, "", err
	}

	if bytes.Equal(bytes.TrimSpace(have), bytes.TrimSpace([]byte(was.String()))) {
		return []byte(strings.Replace(was.String(), pageDirect, pageSandbox, 1)), "", nil
	}

	return nil, fmt.Sprintf(`%s is not what `+"`pd new`"+` wrote, so it was left alone. Where it says how
the page reaches the app -- in what `+"`pd new`"+` writes, the last line but one --
make it:

    %s

src/sandbox-page.tsx is the rest: payday's loading screen and corner overlay,
and the transport, the file client's address, the store's name and the developer
panel a page on the sandbox has. The panel is drawn where main.tsx says
`+"`{b.panel?.(who)}`"+`, inside its Provider. A main.tsx with no `+"`Backend`"+`, or
with no `+"`panel`"+` in it, is from before one of them; see docs/migrating.md.`,
		s.Layout.Rel("ts", "src", "main.tsx"), pageSandbox), nil
}

// vite reports whether `ts/vite.config.ts` may be replaced, and what to say
// when it may not.
//
// The rule is the one thing that makes this safe to do at all: the file is
// replaced when it is still exactly what `pd new` wrote, and left alone
// otherwise. An app that has touched it has decided something, and string
// surgery on somebody's configuration is not a thing to do quietly.
func (s Sandbox) vite() (bool, string, error) {
	p := s.Layout.Path("ts", "vite.config.ts")

	have, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		// No page at all. The file is written, and whatever is missing around
		// it is the app's to fill in.
		return true, "", nil
	}
	if err != nil {
		return false, "", err
	}

	was, err := tree.ReadFile("template/ts/vite.config.ts")
	if err != nil {
		return false, "", err
	}

	if bytes.Equal(bytes.TrimSpace(have), bytes.TrimSpace(was)) {
		return true, "", nil
	}

	return false, fmt.Sprintf(`%s is not what `+"`pd new`"+` wrote, so it was left alone. Add both:

    optimizeDeps: { exclude: ['@lesomnus/grpc-dgram'] },
    server: {
        headers: {
            'Cross-Origin-Opener-Policy': 'same-origin',
            'Cross-Origin-Embedder-Policy': 'require-corp',
        },
    },

The first is because pre-bundling rewrites the module into `+"`.vite/deps/`"+`,
where the worker Url it builds resolves to nothing. The second is because
SQLite in a Worker needs a SharedArrayBuffer, which does not exist without
cross-origin isolation. `+"`pd doctor`"+` checks for both.`, s.Layout.Rel("ts", "vite.config.ts")), nil
}

// steps is what to type once the files are there.
//
// The build is not run here for the reason [New.Setup] is a flag: it fetches a
// module and writes 65Mb, and `pd sandbox init` should be able to write a tree
// without doing either. It is a command of its own, [Sandbox.Build], so that
// what is typed after this is typed again after every change.
func (s Sandbox) steps(viteWhy string) []string {
	vs := []string{
		// npm 0.1.x speaks the current Go metadata wire format. Upgrade both
		// peers together when that format changes.
		"go get github.com/lesomnus/grpc-dgram@latest",
		// The new wasm entry point also imports payday's SQLite wasm driver;
		// its transitive dependencies may not be in the app's sums yet.
		"go mod tidy",
		"",
		"# the sandbox's tables, as a script in wasm/schema/schema.sql: a page links",
		"# no migration engine. Again after every change to the schema; `go test",
		"# ./...` fails until it is.",
		writeSchema,
		"",
		"cd ts && npm install @lesomnus/grpc-dgram@^" + DgramFloor + " sqlite3-wasm-go @lesomnus/payday@^" + PageFloor + " && cd ..",
		"",
		"# the module, in ts/public/app.wasm, and beside it wasm_exec.js: the JS",
		"# half of the Go runtime, which is version-coupled to the compiler that",
		"# builds the module -- so it is copied and never vendored. Again after",
		"# every change to the Go, and after every toolchain bump.",
		"go tool pd sandbox build .",
		"",

		// How to see it, which is the one thing about the wiring the page
		// cannot say for itself: nothing on the screen of a page against a
		// server says the sandbox is one variable away. The wait and the
		// corner are drawn, by payday, so there is nothing left to draw.
		"# the page on the sandbox, behind payday's loading screen and its corner",
		"# overlay: a server per tab, or `shared` for one every tab uses, kept in",
		"# the browser. In .env.development.local, which `vite build` does not",
		"# read, so a build for a real server stays one; a demo build is",
		"# `VITE_PAYDAY_SANDBOX=shared npm run build`, served with the two",
		"# Cross-Origin headers vite.config.ts gives the dev server.",
		"echo VITE_PAYDAY_SANDBOX=tab > ts/.env.development.local",
		"cd ts && npm run dev",
	}

	if viteWhy != "" {
		vs = append(vs, "", "# "+strings.ReplaceAll(viteWhy, "\n", "\n# "))
	}

	return vs
}

// Built is what [Sandbox.Build] wrote, as the working directory names it.
type Built struct {
	// Exec is `wasm_exec.js`, and Module the app compiled for the page, Size
	// bytes of it.
	Exec   string
	Module string
	Size   int64
}

// Build is `pd sandbox build`: what the page runs, built where it asks for it
// -- the toolchain's `wasm_exec.js` copied into `ts/public/`, and the app's
// [DirWasm] entry point compiled for `js/wasm` to `ts/public/app.wasm`.
//
// Both go into [Sandbox.Out] instead when it is set, which is for a page that
// is not this app's: one that starts this app's sandbox beside another's, whose
// `ts/public` has an `app.wasm` already. A directory and not a file, since the
// two are one build and the second app's `wasm_exec.js` may be another Go's.
//
// What it would link is looked at first ([Sandbox.links]), and a sandbox that
// carries an engine of a process is not built. It is a command because a tool that starts the
// page itself runs an install step and then the dev server, and two lines
// with a `$(...)` in them are a script every app wrote for itself, or did
// not.
//
// The compiler's output is passed on as it is, to stdout and stderr, and a
// build that fails is its exit status: what an install step is read by.
//
// # Which go
//
// The one the app's directory resolves, so both are run there: the `go` on
// PATH defers to the app's `toolchain` line, and the `wasm_exec.js` copied has
// to be the one of the compiler that built the module -- which is the whole
// of what `pd doctor` checks of it.
func (s Sandbox) Build(ctx context.Context, stdout io.Writer, stderr io.Writer) (Built, error) {
	l := s.Layout

	if _, err := os.Stat(l.Path(DirWasm, "main.go")); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return Built{}, err
		}

		init := "go tool pd sandbox init"
		if r := l.Rel(); r != "." {
			init += " " + r
		}

		return Built{}, ErrSandbox{
			What: fmt.Sprintf("%s is not there, so this app has no sandbox to build", l.Rel(DirWasm, "main.go")),
			Fix:  init + " writes one",
		}
	}

	if err := s.links(ctx, stderr); err != nil {
		return Built{}, err
	}

	dir := l.Path("ts", "public")
	out := Built{
		Exec:   l.Rel("ts", "public", "wasm_exec.js"),
		Module: l.Rel("ts", "public", "app.wasm"),
	}
	if s.Out != "" {
		// Absolute, because the compiler is run in the app's directory and
		// this was said in another.
		v, err := filepath.Abs(s.Out)
		if err != nil {
			return Built{}, err
		}

		dir = v
		out.Exec = filepath.ToSlash(filepath.Join(s.Out, "wasm_exec.js"))
		out.Module = filepath.ToSlash(filepath.Join(s.Out, "app.wasm"))
	}

	env := exec.CommandContext(ctx, "go", "env", "GOROOT")
	env.Dir = l.Root
	env.Stderr = stderr
	root, err := env.Output()
	if err != nil {
		return Built{}, fmt.Errorf("go env GOROOT: %w", err)
	}

	b, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(root)), "lib", "wasm", "wasm_exec.js"))
	if err != nil {
		return Built{}, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Built{}, err
	}
	if err := os.WriteFile(filepath.Join(dir, "wasm_exec.js"), b, 0o644); err != nil {
		return Built{}, err
	}

	// `grpcnotrace` is gRPC's own tag, and it drops `golang.org/x/net/trace`
	// -- a ring buffer of recent RPCs, served at `/debug/requests` by a
	// handler an app registers itself. It is off unless `grpc.EnableTracing`
	// is set, nothing here registers that handler, and a sandbox serves with
	// `grpc-dgram` rather than `grpc.Server` -- so the code is never reached.
	// It renders its page with `html/template`, which is most of the 1.4 MB
	// it costs.
	build := exec.CommandContext(ctx, "go", "build", "-tags", sandboxTags,
		"-o", filepath.Join(dir, "app.wasm"), "./"+DirWasm)
	build.Dir = l.Root
	build.Env = append(os.Environ(), "GOOS=js", "GOARCH=wasm")
	build.Stdout = stdout
	build.Stderr = stderr
	if err := build.Run(); err != nil {
		return Built{}, goFailed("go build", err)
	}

	fi, err := os.Stat(filepath.Join(dir, "app.wasm"))
	if err != nil {
		return Built{}, err
	}
	out.Size = fi.Size()

	return out, nil
}

// sandboxTags is what the module is built with, and so what its imports are
// read with. [Sandbox.Build] says what the tag is for.
const sandboxTags = "grpcnotrace"

// goFailed is what a `go` that did not do it is to whoever ran `pd`: its own
// exit status, since it has said why on the stderr it was given.
func goFailed(what string, err error) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.Exited() {
		return exitStatus(exit.ExitCode())
	}

	return fmt.Errorf("%s: %w", what, err)
}

// engines is what a process opens and a page cannot, written as
// [Sandbox.Deny] is: the migration engine, which the app's own
// `internal/ent/migrate` brings, and the databases payday has a driver of for a
// process. The page opens `config/dbsqlite3wasm`.
var engines = []string{
	"ariga.io/atlas/...",
	"github.com/lesomnus/payday/config/dbsqlite3",
	"github.com/ncruces/go-sqlite3/...",
	"github.com/lesomnus/payday/config/dbpgx",
	"github.com/jackc/pgx/...",
}

// links refuses a sandbox that would carry [engines] or what [Sandbox.Deny]
// names, saying which imports lead there.
//
// Nothing else would. An import is linked whether or not anything calls it, the
// page works with all of them, and what shows is a download that is megabytes
// larger. So the graph is read as the build is about to follow it: the same
// platform, the same tag.
//
// The graph, and not what the linker made of it: that is known only from a
// build with its dump.
func (s Sandbox) links(ctx context.Context, stderr io.Writer) error {
	l := s.Layout

	list := exec.CommandContext(ctx, "go", "list", "-tags", sandboxTags, "-deps",
		"-f", `{{.ImportPath}}{{range .Imports}} {{.}}{{end}}`, "./"+DirWasm)
	list.Dir = l.Root
	list.Env = append(os.Environ(), "GOOS=js", "GOARCH=wasm")
	list.Stderr = stderr
	b, err := list.Output()
	if err != nil {
		return goFailed("go list", err)
	}

	// The last is the package asked for: `-deps` lists one after everything it
	// imports.
	imports := map[string][]string{}
	root := ""
	for v := range strings.Lines(string(b)) {
		vs := strings.Fields(v)
		root = vs[0]
		imports[root] = vs[1:]
	}

	denied := []*regexp.Regexp{}
	for _, v := range slices.Concat(engines, []string{l.Module + "/" + DirEnt + "/migrate"}, s.Deny) {
		denied = append(denied, imported(v))
	}

	// Breadth first, so that the way to a package is a shortest one. What is
	// behind a denied package is not looked at: it is there because of it.
	from := map[string]string{root: ""}
	ways := []string{}
	for queue := []string{root}; len(queue) > 0; queue = queue[1:] {
		at := queue[0]
		if slices.ContainsFunc(denied, func(p *regexp.Regexp) bool { return p.MatchString(at) }) {
			way := []string{}
			for v := at; v != ""; v = from[v] {
				way = append(way, v)
			}
			slices.Reverse(way)
			ways = append(ways, strings.Join(way, "\n      -> "))
			continue
		}
		for _, v := range imports[at] {
			if _, ok := from[v]; !ok {
				from[v] = at
				queue = append(queue, v)
			}
		}
	}
	if len(ways) == 0 {
		return nil
	}

	return ErrSandbox{
		What: "the sandbox links what a page is not to carry, and was not built:\n\n    " + strings.Join(ways, "\n    "),
		Fix: "An import is linked whether anything calls it or not. Write it in a package only the\n" +
			"process imports, as cli/ is in what `pd new` writes; payday's docs/client.md says more.",
	}
}

// imported is a pattern of import paths as `go list` reads one: `...` is any
// text, and `a/...` is `a` as well.
func imported(pattern string) *regexp.Regexp {
	re := strings.ReplaceAll(regexp.QuoteMeta(pattern), `\.\.\.`, `.*`)
	if v, ok := strings.CutSuffix(re, `/.*`); ok {
		re = v + `(/.*)?`
	}

	return regexp.MustCompile(`^` + re + `$`)
}

// name is a module's last segment, folded the way [New] folds it.
func name(module string) string { return alias(path(module)) }
