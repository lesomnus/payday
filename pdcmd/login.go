package pdcmd

import (
	"context"

	"github.com/lesomnus/xli"
	"github.com/lesomnus/xli/flg"

	"github.com/lesomnus/payday/auth/authoidc"
)

// TerminalOf is the app's sign-in for this command line, made when a command
// runs -- after its configuration is read, which is where the issuer and the
// client are.
type TerminalOf func(ctx context.Context) (*authoidc.Terminal, error)

// NewCmdLogin is `<app> login`: a sign-in through the issuer, kept in the
// login file for the commands after it. See [authoidc.Terminal].
//
// With a browser on this machine it opens one and waits on loopback; with
// `--device`, or where [authoidc.Headless] says there is no browser to open,
// it shows a code to approve anywhere. What the person is told goes to
// stderr, and nothing the sign-in carries is printed anywhere: a login that
// scrolled past in a terminal is a login in its history.
//
// The commands that reach the deployment carry it with
// [authoidc.Terminal.Credentials], on the connection the app's [Connector]
// makes.
func NewCmdLogin(of TerminalOf) *xli.Command {
	return &xli.Command{
		Name:  "login",
		Brief: "sign in through the issuer",

		Flags: flg.Flags{
			&flg.Switch{Name: "device", Brief: "approve a code in a browser elsewhere, as over SSH"},
			&flg.Switch{Name: "no-browser", Brief: "print the address to open, and open nothing"},
		},

		Handler: xli.OnRun(func(ctx context.Context, cmd *xli.Command, next xli.Next) error {
			t, err := of(ctx)
			if err != nil {
				return err
			}
			device, _ := flg.Find[bool](cmd, "device")
			noBrowser, _ := flg.Find[bool](cmd, "no-browser")
			if err := t.Login(ctx, authoidc.LoginOptions{
				Out:       cmd.ErrWriter,
				Device:    device || authoidc.Headless(),
				NoBrowser: noBrowser,
			}); err != nil {
				return err
			}
			cmd.Println("signed in")

			return next(ctx)
		}),
	}
}

// NewCmdLogout is `<app> logout`: the login file is removed, and its tokens
// are revoked at the issuer.
//
// The file goes first and whatever the issuer says, so a logout is never
// undone by an issuer that is down. Whether the issuer took the revocation is
// said, since a refresh token it did not take is still good there until it
// expires.
func NewCmdLogout(of TerminalOf) *xli.Command {
	return &xli.Command{
		Name:  "logout",
		Brief: "sign out, here and at the issuer",

		Handler: xli.OnRun(func(ctx context.Context, cmd *xli.Command, next xli.Next) error {
			t, err := of(ctx)
			if err != nil {
				return err
			}
			revoked, err := t.Logout(ctx)
			if err != nil {
				return err
			}
			if revoked {
				cmd.Println("signed out")
			} else {
				cmd.Println("signed out here; the issuer was not told, and the sign-in lasts there until it expires")
			}

			return next(ctx)
		}),
	}
}
