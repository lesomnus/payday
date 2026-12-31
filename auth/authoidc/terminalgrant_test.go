package authoidc_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/auth/authoidc"
	"github.com/lesomnus/payday/auth/authoidc/oidctest"
)

// Exercise the same issuer response after both kinds of code exchange. A
// device clock advances immediately, keeping these tests off the real timer.
func grantPaths(t *testing.T, test func(*testing.T, *term, *authoidc.Terminal, bool)) {
	for _, device := range []bool{false, true} {
		t.Run(map[bool]string{false: "loopback", true: "device"}[device], func(t *testing.T) {
			tm := newTerm(t)
			tm.is.ApproveAfter(1)
			terminal, _ := tm.deviceTerminal(authoidc.WithReplacedLoginRevoked())
			test(t, tm, terminal, device)
		})
	}
}

func TestTerminalChecksTheLoginDirectoryBeforeOpeningTheBrowser(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)
	x.NoError(os.WriteFile(filepath.Dir(tm.file), []byte("file"), 0o600))
	x.ErrorContains(tm.login(tm.terminal()), "directory")
	x.Empty(tm.is.Authorizations())
	x.Empty(tm.is.TokenRequests())
	x.Empty(tm.out.String())
}

func TestTerminalRevokesANewGrantItCouldNotStore(t *testing.T) {
	grantPaths(t, func(t *testing.T, tm *term, terminal *authoidc.Terminal, device bool) {
		x := require.New(t)
		x.NoError(os.MkdirAll(tm.file, 0o700)) // the directory exists but rename cannot replace it
		err := terminal.Login(t.Context(), authoidc.LoginOptions{Device: device})
		x.ErrorContains(err, "login file")
		x.NotErrorIs(err, authoidc.ErrRevocationUnconfirmed)
		x.NotErrorIs(err, authoidc.ErrLoginKept)
		if device {
			x.ErrorIs(err, authoidc.ErrDeviceCodeSpent)
		}
		x.Len(tm.is.TokenRequests(), 1)
		revoked := tm.is.Revocations()
		x.Len(revoked, 2)
		x.Equal("refresh_token", revoked[0].Get("token_type_hint"))
		x.Equal("access_token", revoked[1].Get("token_type_hint"))
		for _, v := range revoked {
			x.Equal(cliClient, v.Get("client_id"))
			x.NotEmpty(v.Get("token"))
			x.NotContains(err.Error(), v.Get("token"))
		}
		x.NoFileExists(tm.pendingFile())
	})
}

func TestTerminalReportsBothTheLockAndTheCleanupFailure(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)
	var attempts atomic.Int32
	tm.is.Intercept(func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/revoke" {
			return false
		}
		attempts.Add(1)
		http.Error(w, "do not print this body", http.StatusServiceUnavailable)
		return true
	})
	// Prevent taking the lock only after the browser has opened.
	terminal := tm.terminal(authoidc.WithBrowser(func(u string) error {
		x.NoError(os.Mkdir(tm.file+".lock", 0o700))
		return tm.browser(u)
	}))
	err := tm.login(terminal)
	x.ErrorContains(err, "login file's lock")
	x.ErrorIs(err, authoidc.ErrRevocationUnconfirmed)
	x.NotContains(err.Error(), "print this body")
	x.Equal(int32(2), attempts.Load())
	x.NoFileExists(tm.file)
}

func TestTerminalLeavesAStoredLoginWhenThePendingFileCannotBeRemoved(t *testing.T) {
	grantPaths(t, func(t *testing.T, tm *term, terminal *authoidc.Terminal, device bool) {
		x := require.New(t)
		// The request has been read already when the ID token arrives.
		tm.is.Intercept(func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/keys" {
				if (device && os.Remove(tm.pendingFile()) != nil) ||
					os.Mkdir(tm.pendingFile(), 0o700) != nil ||
					os.WriteFile(filepath.Join(tm.pendingFile(), "entry"), nil, 0o600) != nil {
					w.WriteHeader(http.StatusInternalServerError)
					return true
				}
			}
			return false
		})
		err := terminal.Login(t.Context(), authoidc.LoginOptions{Device: device})
		x.ErrorContains(err, "pending sign-in")
		x.ErrorIs(err, authoidc.ErrLoginKept)
		x.NotErrorIs(err, authoidc.ErrDeviceCodeSpent)
		if !device {
			body, _, status := tm.shown()
			x.Equal(http.StatusOK, status)
			x.Contains(body, "Signed in.")
		}
		var fileError *os.PathError
		x.ErrorAs(err, &fileError)
		st, err := terminal.State()
		x.NoError(err)
		x.Equal("alice", st.Subject)
		x.Empty(tm.is.Revocations())
	})
}

func TestTerminalRetriesTheSigningKeysWithoutSpendingAnotherCode(t *testing.T) {
	grantPaths(t, func(t *testing.T, tm *term, terminal *authoidc.Terminal, device bool) {
		x := require.New(t)
		var keys atomic.Int32
		tm.is.Intercept(func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/keys" || keys.Add(1) > 1 {
				return false
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			return true
		})
		login := func() error { return terminal.Login(t.Context(), authoidc.LoginOptions{Device: device}) }
		x.NoError(login())
		x.Len(tm.is.TokenRequests(), 1)
		x.Equal(int32(2), keys.Load())
		x.Empty(tm.is.Revocations())
		x.Equal(authoidc.ReplacementNone, terminal.Replacement())
		x.NoError(login())
		x.Equal(int32(2), keys.Load(), "the key set is kept")
		x.Equal(authoidc.ReplacementRevoked, terminal.Replacement())
	})
}

func TestTerminalDistinguishesAKeyOutageFromARefusedToken(t *testing.T) {
	for _, outcome := range []string{"down", "canceled", "invalid"} {
		t.Run(outcome, func(t *testing.T) {
			grantPaths(t, func(t *testing.T, tm *term, terminal *authoidc.Terminal, device bool) {
				x := require.New(t)
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				if outcome == "invalid" {
					tm.is.Fault(oidctest.UnknownKey)
				}
				var keys atomic.Int32
				tm.is.Intercept(func(w http.ResponseWriter, r *http.Request) bool {
					if r.URL.Path != "/keys" {
						return false
					}
					keys.Add(1)
					if outcome == "invalid" {
						return false
					}
					if outcome == "canceled" {
						stop()
					}
					http.Error(w, "private signing service message", http.StatusServiceUnavailable)
					return true
				})
				err := terminal.Login(ctx, authoidc.LoginOptions{Device: device})
				x.Error(err)
				x.NotErrorIs(err, authoidc.ErrLoginPending)
				x.NotErrorIs(err, authoidc.ErrRevocationUnconfirmed)
				x.NotContains(err.Error(), "private signing service message")
				switch outcome {
				case "down":
					x.ErrorIs(err, authoidc.ErrIssuerUnavailable)
					x.Equal(int32(2), keys.Load())
				case "canceled":
					x.ErrorIs(err, context.Canceled)
					x.Equal(int32(1), keys.Load())
				case "invalid":
					x.NotErrorIs(err, authoidc.ErrIssuerUnavailable)
					x.ErrorContains(err, "does not verify")
					x.Equal(int32(1), keys.Load())
				}
				x.Len(tm.is.Revocations(), 2)
				x.NoFileExists(tm.file)
				if device {
					x.ErrorIs(err, authoidc.ErrDeviceCodeSpent)
					x.ErrorContains(err, "Begin a new sign-in")
					x.NoFileExists(tm.pendingFile())
					x.ErrorContains(tm.terminal().Finish(t.Context(), time.Time{}), "no device sign-in")
				}
				x.Len(tm.is.TokenRequests(), 1)
			})
		})
	}
}

func TestTerminalLeavesAnUnrotatedRefreshGrantAlone(t *testing.T) {
	for _, rotated := range []bool{true, false} {
		t.Run(fmt.Sprintf("rotated=%v", rotated), func(t *testing.T) {
			x := require.New(t)
			tm := newTerm(t)
			tm.is.Lifetime(30 * time.Second)
			tm.is.KeepRefreshToken(!rotated)
			terminal := tm.terminal()
			x.NoError(tm.login(terminal))
			before := tm.kept()
			// After the terminal has read the original file, put a directory in
			// the way of its rename. Keep the fixture wholly within the test.
			tm.is.Intercept(func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != "/token" {
					return false
				}
				if os.Rename(tm.file, tm.file+".previous") != nil || os.Mkdir(tm.file, 0o700) != nil {
					w.WriteHeader(http.StatusInternalServerError)
					return true
				}
				return false
			})
			_, err := terminal.Token(t.Context())
			x.ErrorContains(err, "login file")
			x.FileExists(tm.file + ".previous")
			if !rotated {
				x.Empty(tm.is.Revocations())
				x.ErrorIs(err, authoidc.ErrRevocationUnconfirmed)
				return
			}
			x.NotErrorIs(err, authoidc.ErrRevocationUnconfirmed)
			x.Len(tm.is.Revocations(), 2)
			for _, r := range tm.is.Revocations() {
				x.NotEqual(before["refresh_token"], r.Get("token"))
				x.NotEqual(before["access_token"], r.Get("token"))
			}
		})
	}
}

func TestTerminalSaysWhenThePreviousLoginMayStillWork(t *testing.T) {
	grantPaths(t, func(t *testing.T, tm *term, terminal *authoidc.Terminal, device bool) {
		x := require.New(t)
		x.NoError(tm.login(terminal))
		tm.is.Intercept(func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/revoke" {
				return false
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			return true
		})
		tm.is.SignInAs("bob")
		x.NoError(terminal.Login(t.Context(), authoidc.LoginOptions{Device: device}))
		x.Equal(authoidc.ReplacementUnconfirmed, terminal.Replacement())
		st, err := terminal.State()
		x.NoError(err)
		x.Equal("bob", st.Subject)
		x.Equal(authoidc.ReplacementNone, tm.terminal().Replacement())
	})
}

func TestTerminalSaysWhenAnotherRegistrationWasSkipped(t *testing.T) {
	for _, different := range []string{"issuer", "client"} {
		t.Run(different, func(t *testing.T) {
			x := require.New(t)
			tm := newTerm(t)
			x.NoError(tm.login(tm.terminal()))
			c := tm.config()
			previous := tm.is
			if different == "issuer" {
				other := newTerm(t)
				tm.is, c.Issuer = other.is, other.is.URL
			} else {
				c.ClientId = "other"
				tm.is.Register(oidctest.Client{Id: c.ClientId, Redirects: []string{"http://127.0.0.1/callback", "http://[::1]/callback"}, Audiences: []string{resource}})
			}
			next, err := authoidc.NewTerminal(c, authoidc.WithBrowser(tm.browser), authoidc.WithReplacedLoginRevoked())
			x.NoError(err)
			x.NoError(tm.login(next))
			x.Equal(authoidc.ReplacementSkipped, next.Replacement())
			x.Empty(previous.Revocations())
			x.Empty(tm.is.Revocations())
		})
	}
}
