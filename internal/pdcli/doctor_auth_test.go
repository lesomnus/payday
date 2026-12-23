package pdcli_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/goccy/go-yaml"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdcli"
)

const fallsBack = "this app falls back to `auth.Plain()`"

// TestAnAppThatFallsBackToPlainIsTold: with where, however it spells it; and not
// one that says `Plain` on purpose, or falls back to something else.
func TestAnAppThatFallsBackToPlainIsTold(t *testing.T) {
	for _, tc := range []struct {
		name string
		file string
		body string
		at   string
	}{
		{"as `pd new` wrote it", "cmd/serve.go", `package cmd

import "github.com/lesomnus/payday/auth"

func (s *Server) Grpc() {
	h := s.Auth
	if h == nil {
		h = auth.Plain()
	}
}
`, "cmd/serve.go:8"},
		{"on the field, under another name", "internal/server/server.go", `package server

import pdauth "github.com/lesomnus/payday/auth"

func (s *Server) Grpc() {
	if nil == s.Auth {
		s.Auth = pdauth.Plain()
	}
}
`, "internal/server/server.go:7"},

		{"one that says it", "cli/serve.go", `package cli

import "github.com/lesomnus/payday/auth"

func serve(s *Server) {
	s.Auth = auth.Plain()
	if s.Policy == nil {
		s.Policy = policy()
	}
}
`, ""},
		{"one that asks of something else", "cmd/serve.go", `package cmd

import "github.com/lesomnus/payday/auth"

func (s *Server) Grpc(dev *Dev) {
	if dev == nil {
		return
	}
	s.Auth = auth.Plain()
}
`, ""},
		{"a test's", "cmd/serve_test.go", `package cmd

import "github.com/lesomnus/payday/auth"

func grpc(s *Server) {
	if s.Auth == nil {
		s.Auth = auth.Plain()
	}
}
`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)

			root := app(t, "github.com/acme/thing")
			p := filepath.Join(root, filepath.FromSlash(tc.file))
			x.NoError(os.MkdirAll(filepath.Dir(p), 0o755))
			x.NoError(os.WriteFile(p, []byte(tc.body), 0o644))

			said := found(t, must(pdcli.Discover(root)))
			if tc.at == "" {
				x.NotContains(said, fallsBack)
				return
			}
			x.Contains(said, fallsBack)
			x.Contains(said, tc.at)
			x.Contains(said, "return nil, auth.ErrNoHandler", "the fix is what to type")
		})
	}
}

// TestWhatPdNewWritesSaysItBelievesItsCallers: `Plain` is a line of the app's
// own with its warning over it, nothing falls back to it, and the addresses are
// this machine's alone for as long as it is there.
func TestWhatPdNewWritesSaysItBelievesItsCallers(t *testing.T) {
	x := require.New(t)

	dir := filepath.Join(t.TempDir(), "app")
	x.NoError((pdcli.New{Dir: dir, Module: "github.com/acme/thing"}).Write())
	read := func(p string) string {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
		x.NoError(err)

		return string(b)
	}

	x.Regexp(`(?s)\*\*Development only\.\*\*.{0,900}\n\t+s\.Auth = auth\.Plain\(\)\n`, read("cli/serve.go"))
	serve := read("cmd/serve.go")
	x.NotContains(serve, "= auth.Plain()")
	x.Contains(serve, "return nil, auth.ErrNoHandler")

	var c struct {
		Server struct {
			Addr string
			Http struct{ Addr string }
		}
	}
	names, err := filepath.Glob(filepath.Join(dir, "*.yaml"))
	x.NoError(err)
	for _, p := range names {
		b, err := os.ReadFile(p)
		x.NoError(err)
		if c.Server.Addr == "" {
			_ = yaml.Unmarshal(b, &c)
		}
	}
	x.Equal("127.0.0.1:50051", c.Server.Addr)
	x.Equal("127.0.0.1:8080", c.Server.Http.Addr)
}
