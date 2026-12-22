package pdcli_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdcli"
)

const stopsItself = "this app stops its servers itself"

// TestAnAppThatStopsItsServersItselfIsTold: whichever way it does, once, with
// where; and not for what only looks like it.
func TestAnAppThatStopsItsServersItselfIsTold(t *testing.T) {
	for _, tc := range []struct {
		name string
		file string
		body string
		at   []string
	}{
		{"with a graceful stop alone", "cmd/serve.go", `package cmd

import "context"

func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	g, err := s.Grpc(ctx)
	if err != nil {
		return err
	}
	go func() {
		<-ctx.Done()
		g.GracefulStop()
	}()

	return g.Serve(l)
}
`, []string{"cmd/serve.go:12 (`GracefulStop`)"}},
		{"with a hard one, outside cmd", "internal/server/server.go", `package server

import (
	"context"

	rpc "google.golang.org/grpc"
)

func run(ctx context.Context, l net.Listener) error {
	g := rpc.NewServer()
	go func() { <-ctx.Done(); g.Stop() }()

	return g.Serve(l)
}
`, []string{"internal/server/server.go:11 (`Stop`)"}},
		{"both of its servers", "cmd/shutdown.go", `package cmd

import (
	"context"
	"net/http"

	"google.golang.org/grpc"
)

func shutdown(ctx context.Context, g *grpc.Server, srv *http.Server) {
	if srv.Shutdown(ctx) != nil {
		srv.Close()
	}
	g.GracefulStop()
}
`, []string{"cmd/shutdown.go:11 (`Shutdown`)", "cmd/shutdown.go:12 (`Close`)", "cmd/shutdown.go:14 (`GracefulStop`)"}},
		{"one in a field", "cmd/serve.go", `package cmd

import (
	"net/http"

	"google.golang.org/grpc"
)

type Front struct {
	Grpc *grpc.Server
	web  *http.Server
}

func (f *Front) stop() {
	f.web.Close()
	f.Grpc.Stop()
}
`, []string{"cmd/serve.go:15 (`Close`)", "cmd/serve.go:16 (`Stop`)"}},

		{"a ticker, and a server of something else", "cmd/serve.go", `package cmd

import (
	"time"

	"google.golang.org/grpc"
)

func tick(g *grpc.Server, other *Other) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	defer other.Close()
	other.Shutdown(nil)
	http.Stop()
}
`, nil},
		{"a login's page, which serves nothing of the app", "cli/login.go", `package cli

import (
	"context"
	"net/http"
)

func login(ctx context.Context) {
	srv := &http.Server{}
	defer srv.Shutdown(ctx)
}
`, nil},
		{"a test's server", "cmd/serve_test.go", `package cmd

import "google.golang.org/grpc"

func stop(g *grpc.Server) { g.GracefulStop() }
`, nil},
		{"a package that stops through payday", "cmd/serve.go", `package cmd

import (
	"google.golang.org/grpc"

	"github.com/lesomnus/payday/serve"
)

var Stop serve.Stop

func other(g *grpc.Server) { g.Stop() }
`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)

			root := app(t, "github.com/acme/thing")
			p := filepath.Join(root, filepath.FromSlash(tc.file))
			x.NoError(os.MkdirAll(filepath.Dir(p), 0o755))
			x.NoError(os.WriteFile(p, []byte(tc.body), 0o644))

			said := found(t, must(pdcli.Discover(root)))
			if tc.at == nil {
				x.NotContains(said, stopsItself)
				return
			}
			for _, at := range tc.at {
				x.Contains(said, at)
			}
			x.Contains(said, "Stop.NewServer(os...)", "the fix is what to type")
		})
	}
}
