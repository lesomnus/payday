package pdcli_test

import (
	"bufio"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdcli"
)

// TestAnAppIsStoppedByEitherSignal: an app told to stop with SIGTERM, which is
// what `docker stop` and every orchestrator send, begins the stop Ctrl-C
// begins, and exits 0 when it is over.
//
// The process is the template's own `main`, built and signalled. What it calls
// is stood in for: the `cli` and `cmd` of a whole app do not compile until it
// has been generated, which takes the network and minutes, so CI's `new` job is
// where that is stopped, and here `cli` is a command that waits for its context
// and says so, and payday is the one function `main` calls when that fails. What is between the signal and that context is all `main`'s.
func TestAnAppIsStoppedByEitherSignal(t *testing.T) {
	x := require.New(t)

	app := filepath.Join(t.TempDir(), "app")
	x.NoError((pdcli.New{Dir: app, Module: "github.com/acme/thing"}).Write())

	dir := t.TempDir()
	write := func(p string, b string) {
		p = filepath.Join(dir, p)
		x.NoError(os.MkdirAll(filepath.Dir(p), 0o755))
		x.NoError(os.WriteFile(p, []byte(b), 0o644))
	}
	main, err := os.ReadFile(filepath.Join(app, "cmd", "thing", "main.go"))
	x.NoError(err)
	write("cmd/thing/main.go", string(main))
	write("go.mod", "module github.com/acme/thing\n\ngo 1.27\n\n"+
		"require github.com/lesomnus/payday v0.0.0\n\nreplace github.com/lesomnus/payday => ./payday\n")
	write("payday/go.mod", "module github.com/lesomnus/payday\n\ngo 1.27\n")
	write("payday/pdcmd/exit.go", "package pdcmd\n\nfunc ExitCode(error) int { return 1 }\n")
	write("cmd/config.go", "package cmd\n\ntype Config struct{}\n")
	write("cli/cli.go", `package cli

import (
	"context"
	"fmt"

	"github.com/acme/thing/cmd"
)

type command struct{}

func Cmd(*cmd.Config) (command, error) { return command{}, nil }

func (command) Run(ctx context.Context, _ []string) error {
	fmt.Println("serving")
	<-ctx.Done()
	fmt.Println("stopped")

	return nil
}
`)

	bin := filepath.Join(dir, "thing")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "./cmd/thing")
	build.Dir = dir
	build.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	b, err := build.CombinedOutput()
	x.NoError(err, "%s", b)

	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			x := require.New(t)

			p := exec.CommandContext(t.Context(), bin)
			out, err := p.StdoutPipe()
			x.NoError(err)
			x.NoError(p.Start())
			timer := time.AfterFunc(30*time.Second, func() { _ = p.Process.Kill() })
			defer timer.Stop()

			r := bufio.NewReader(out)
			line, err := r.ReadString('\n')
			x.NoError(err)
			x.Equal("serving\n", line)

			x.NoError(p.Process.Signal(sig))
			rest, err := io.ReadAll(r)
			x.NoError(err)
			x.NoError(p.Wait(), "the signal ended the process, and not its own stop")
			x.Equal("stopped\n", string(rest))
		})
	}
}

// TestTheTemplateAndTheTestAppStopThroughServe: what `pd new` writes and the
// app payday is tried against both make their gRPC server, serve, run their
// loops, close and flush their telemetry through `payday/serve`, and neither
// stops anything itself.
//
// What a stop does is shown in that package, and that it is what these two do
// is shown on the test app (`internal/apptest/cmd/stop_test.go`) and, of what
// `pd new` writes, by CI's `new` job. Each call is asked for by name because
// leaving one out compiles: `defer s.Close()` is a close with no bound, and
// `errgroup` runs loops beside a server as well.
func TestTheTemplateAndTheTestAppStopThroughServe(t *testing.T) {
	x := require.New(t)

	dir := filepath.Join(t.TempDir(), "app")
	x.NoError((pdcli.New{Dir: dir, Module: "github.com/acme/thing"}).Write())
	tried := filepath.Join("..", "apptest")

	// The body of a function, by its name, without its comments.
	read := func(p string, name string) string {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
		x.NoError(err)
		for _, d := range f.Decls {
			if d, ok := d.(*ast.FuncDecl); ok && d.Name.Name == name {
				b := &strings.Builder{}
				x.NoError(printer.Fprint(b, fset, d.Body))

				return b.String()
			}
		}
		x.FailNow("no such function", "%s in %s", name, p)

		return ""
	}

	for _, v := range []struct {
		app  string
		file string
		in   string
		says []string
	}{
		{dir, "cmd/serve.go", "Grpc", []string{"g := Stop.NewServer(os...)"}},
		{dir, "cmd/serve.go", "Serve", []string{"return Stop.Serve(ctx, serve.Plane{", "Http: h", "Access: s.Access"}},
		{dir, "cli/serve.go", "NewCmdServe", []string{"defer cmd.Stop.Close(ctx, s.Close)", "return cmd.Stop.Beside(ctx,"}},
		{dir, "cli/cli.go", "Cmd", []string{"observed(c, version, conf)"}},
		{dir, "cli/telemetry.go", "observed", []string{"Telemetry(ctx, c)", "defer done()"}},
		{dir, "cli/telemetry.go", "Telemetry", []string{"cmd.Stop.Telemetry(ctx, o)"}},

		{tried, "cmd/serve.go", "Grpc", []string{"g := Stop.NewServer(os...)"}},
		{tried, "cmd/serve.go", "Serve", []string{"return Stop.Serve(ctx, serve.Plane{", "Http: h", "Access: s.Access"}},
		{tried, "cli/cli.go", "NewCmdServe", []string{"defer cmd.Stop.Close(ctx, s.Close)", "return cmd.Stop.Beside(ctx,"}},
		{tried, "cli/cli.go", "Cmd", []string{"observed(c, version, conf)"}},
		{tried, "cli/cli.go", "observed", []string{"Telemetry(ctx, c)", "defer done()"}},
		{tried, "cli/cli.go", "Telemetry", []string{"cmd.Stop.Telemetry(ctx, o)"}},
	} {
		p := filepath.Join(v.app, filepath.FromSlash(v.file))
		body := read(p, v.in)
		for _, say := range v.says {
			x.Contains(body, say, "%s: %s stops another way", p, v.in)
		}
	}

	for _, app := range []string{dir, tried} {
		x.NotContains(found(t, must(pdcli.Discover(app))), stopsItself)
	}
}
