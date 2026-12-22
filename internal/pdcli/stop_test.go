package pdcli_test

import (
	"bufio"
	"go/ast"
	"go/parser"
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
// and says so. What is between the signal and that context is all `main`'s.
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
	write("go.mod", "module github.com/acme/thing\n\ngo 1.27\n")
	write("cmd/config.go", "package cmd\n\ntype Config struct{}\n")
	write("cli/cli.go", `package cli

import (
	"context"
	"fmt"

	"github.com/acme/thing/cmd"
)

type command struct{}

func Cmd(*cmd.Config) command { return command{} }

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

// TestTheAppStopsAsTheTemplateDoes: what serves and stops in the app payday is
// tried against is the template's, to the letter.
//
// What a stop does is shown on that app (`internal/apptest/cmd/stop_test.go`,
// and `cli/telemetry_test.go` for what the telemetry sends last), since nothing
// here can run the template's own `serve.go`, and it is shown of what `pd new`
// writes only for as long as the two are one text. They are two files because
// each holds what is its own above this.
//
// And that the serve command goes through them: a bound nothing is held to is
// none, and `defer s.Close()` compiles as well.
func TestTheAppStopsAsTheTemplateDoes(t *testing.T) {
	x := require.New(t)

	dir := filepath.Join(t.TempDir(), "app")
	x.NoError((pdcli.New{Dir: dir, Module: "github.com/acme/thing"}).Write())

	// Each declaration with its comment, by name.
	read := func(p string) map[string]string {
		b, err := os.ReadFile(p)
		x.NoError(err)
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, p, b, parser.ParseComments)
		x.NoError(err)

		vs := map[string]string{}
		for _, d := range f.Decls {
			from, name := d.Pos(), ""
			switch d := d.(type) {
			case *ast.FuncDecl:
				name = d.Name.Name
				if d.Doc != nil {
					from = d.Doc.Pos()
				}
			case *ast.GenDecl:
				v, ok := d.Specs[0].(*ast.ValueSpec)
				if !ok {
					continue
				}
				name = v.Names[0].Name
				if d.Doc != nil {
					from = d.Doc.Pos()
				}
			}
			vs[name] = strings.TrimSpace(string(b[fset.Position(from).Offset:fset.Position(d.End()).Offset]))
		}

		return vs
	}

	for _, v := range []struct {
		written string
		tried   string
		names   []string
	}{
		{"cmd/serve.go", "cmd/serve.go", []string{"ShutdownGrace", "Serve", "refuseOnceStopped", "Beside", "stopGrpc", "serveHttp", "drainHttp", "CloseWithin"}},

		// Not `Telemetry` itself, which names the app it is in.
		{"cli/telemetry.go", "cli/cli.go", []string{"TelemetryGrace", "stopTelemetry"}},
	} {
		written := read(filepath.Join(dir, filepath.FromSlash(v.written)))
		tried := read(filepath.Join("..", "apptest", filepath.FromSlash(v.tried)))
		for _, name := range v.names {
			x.NotEmpty(written[name], "the template has no %s", name)
			x.Equal(written[name], tried[name], "%s is not the same in internal/apptest/%s", name, v.tried)
		}
	}

	for _, p := range []string{
		filepath.Join(dir, "cli", "serve.go"),
		filepath.Join("..", "apptest", "cli", "cli.go"),
	} {
		serve := read(p)["NewCmdServe"]
		for _, v := range []string{"defer done()", "defer s.CloseWithin(ctx)", "return cmd.Beside(ctx,"} {
			x.Contains(serve, v, "%s: the serve command stops another way", p)
		}
	}
}
