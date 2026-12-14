package pdcmd_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lesomnus/xli"
	"github.com/lesomnus/xli/xlitest"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/auth/authoidc"
	"github.com/lesomnus/payday/auth/authoidc/oidctest"
	"github.com/lesomnus/payday/pdcmd"
)

// TestLoginAndLogoutKeepAndForgetTheSignIn: `login` signs in and keeps it,
// telling the person what to do on stderr and printing no token anywhere;
// `logout` forgets it here and revokes it at the issuer, and says when the
// issuer was not told.
func TestLoginAndLogoutKeepAndForgetTheSignIn(t *testing.T) {
	x := require.New(t)
	is := oidctest.New(t)
	is.SignInAs("alice")
	is.ApproveAfter(1)
	is.Register(oidctest.Client{Id: "widget-cli", Audiences: []string{"widget"}})
	file := filepath.Join(t.TempDir(), "widget", "login.json")

	made := 0
	of := func(context.Context) (*authoidc.Terminal, error) {
		made++
		return authoidc.NewTerminal(authoidc.TerminalConfig{Issuer: is.URL, ClientId: "widget-cli", Audience: "widget", File: file})
	}
	// A command tree is one process's: each run is a fresh one.
	run := func(args ...string) xlitest.Result {
		app := &xli.Command{Name: "widget", Commands: xli.Commands{pdcmd.NewCmdLogin(of), pdcmd.NewCmdLogout(of)}}
		return xlitest.Harness{Cmd: app, Ctx: t.Context()}.Run(t, args...)
	}

	got := run("login", "--device")
	x.NoError(got.Err)
	x.Equal("signed in\n", got.Stdout)
	x.Len(is.DeviceAuthorizations(), 1)
	x.Contains(got.Stderr, is.URL, "the person is shown where to approve the code")
	x.Contains(got.Stderr, "approve the code")
	b, err := os.ReadFile(file)
	x.NoError(err)
	x.Contains(string(b), "access_token")

	tokens := []string{}
	for _, r := range is.TokenRequests() {
		if d := r.Form.Get("device_code"); d != "" {
			tokens = append(tokens, d)
		}
	}
	x.NotEmpty(tokens)
	for _, out := range []string{got.Stdout, got.Stderr} {
		x.NotContains(out, "eyJ", "no token is printed")
		for _, d := range tokens {
			x.NotContains(out, d)
		}
	}

	got = run("logout")
	x.NoError(got.Err)
	x.Equal("signed out\n", got.Stdout)
	x.NoFileExists(file)
	x.NotEmpty(is.Revocations())

	got = run("logout")
	x.NoError(got.Err)
	x.True(strings.HasPrefix(got.Stdout, "signed out here;"), "%q %q", got.Stdout, got.Stderr)
	x.Equal(3, made, "the terminal is made when a command runs, after the app read its configuration")
}
