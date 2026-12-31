package pdcmd_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/auth/authoidc"
	"github.com/lesomnus/payday/auth/authoidc/oidctest"
	"github.com/lesomnus/payday/pdcmd"
)

const tokenEnv = "WIDGET_TOKEN"

// widget is an app's command line, its issuer, and the files it keeps.
type widget struct {
	*pdcmd.Login
	t        *testing.T
	is       *oidctest.Issuer
	terminal *authoidc.Terminal
	file     string
}

func newWidget(t *testing.T) *widget {
	t.Setenv(tokenEnv, "")
	is := oidctest.New(t)
	is.SignInAs("alice")
	is.Register(oidctest.Client{Id: "widget-cli", Audiences: []string{"widget"}})
	dir := filepath.Join(t.TempDir(), "widget")
	file := filepath.Join(dir, "login.json")
	terminal, err := authoidc.NewTerminal(authoidc.TerminalConfig{Issuer: is.URL, ClientId: "widget-cli", Audience: "widget", File: file})
	require.NoError(t, err)

	return &widget{
		Login:    &pdcmd.Login{SignIn: terminal, TokenFile: filepath.Join(dir, "token"), Env: tokenEnv},
		t:        t,
		is:       is,
		terminal: terminal,
		file:     file,
	}
}

// signIn is a sign-in through the issuer, approved at its first poll.
func (w *widget) signIn() {
	w.is.ApproveAfter(1)
	require.NoError(w.t, w.terminal.Login(w.t.Context(), authoidc.LoginOptions{Device: true}))
	w.is.ApproveAfter(0)
}

func (w *widget) writeToken(v string) {
	require.NoError(w.t, pdcmd.WriteSecretFile(w.TokenFile, []byte(v)))
}

func (w *widget) from() pdcmd.Source {
	w.t.Helper()
	v, err := w.Source()
	require.NoError(w.t, err)
	return v
}

func sent(t *testing.T, c credentials.PerRPCCredentials) string {
	t.Helper()
	md, err := c.GetRequestMetadata(t.Context())
	require.NoError(t, err)
	return strings.TrimPrefix(md[auth.Header], auth.BearerScheme+" ")
}

func TestACallIsSentWithTheVariableThenTheTokenThenTheSignIn(t *testing.T) {
	x := require.New(t)
	w := newWidget(t)
	_, err := w.Token(t.Context())
	x.ErrorIs(err, authoidc.ErrNotSignedIn)
	_, err = w.Credentials().GetRequestMetadata(t.Context())
	x.ErrorIs(err, authoidc.ErrNotSignedIn)
	x.True(w.Credentials().RequireTransportSecurity())
	x.Equal(pdcmd.SourceSignIn, w.from(), "whether anybody is signed in there is the sign-in's to say")

	w.signIn()
	issued := sent(t, w.Credentials())
	x.True(strings.HasPrefix(issued, "eyJ"))
	x.Equal(pdcmd.SourceSignIn, w.from())

	w.writeToken("  kept\n")
	x.Equal("kept", sent(t, w.Credentials()))
	x.Equal(pdcmd.SourceToken, w.from())

	t.Setenv(tokenEnv, " from-env\n")
	x.Equal("from-env", sent(t, w.Credentials()))
	x.Equal(pdcmd.SourceEnv, w.from())

	// Blank is not set, in the variable and in the file.
	t.Setenv(tokenEnv, "  ")
	x.Equal("kept", sent(t, w.Credentials()))
	x.Equal(pdcmd.SourceToken, w.from())
	w.writeToken(" \n")
	x.Equal(issued, sent(t, w.Credentials()))
	x.Equal(pdcmd.SourceSignIn, w.from())
}

// A token others may read is not passed over for the sign-in, which may be
// somebody else.
func TestATokenThatCannotBeReadSafelyIsRefused(t *testing.T) {
	x := require.New(t)
	w := newWidget(t)
	w.signIn()
	w.writeToken("kept")
	x.NoError(os.Chmod(w.TokenFile, 0o644))

	_, err := w.Token(t.Context())
	x.ErrorContains(err, "read by others")
	x.NotErrorIs(err, authoidc.ErrNotSignedIn)
	_, err = w.Source()
	x.ErrorContains(err, "read by others")

	// The variable is ahead of it, and dropping it is the way out.
	t.Setenv(tokenEnv, "from-env")
	x.Equal("from-env", sent(t, w.Credentials()))
	t.Setenv(tokenEnv, "")
	was, err := w.DropToken()
	x.NoError(err)
	x.True(was)
	x.True(strings.HasPrefix(sent(t, w.Credentials()), "eyJ"))
}

// What is not a token is not sent, and not passed over for what is behind it:
// whoever set the variable meant it, and whoever edited the file meant
// something.
func TestWhatIsNotATokenIsNotSent(t *testing.T) {
	x := require.New(t)
	w := newWidget(t)
	w.signIn()
	w.writeToken("kept")

	t.Setenv(tokenEnv, "Bearer sekret")
	_, err := w.Token(t.Context())
	x.ErrorContains(err, tokenEnv)
	x.NotContains(err.Error(), "sek", "the value is not said back")
	x.NotErrorIs(err, authoidc.ErrNotSignedIn)
	_, err = w.Credentials().GetRequestMetadata(t.Context())
	x.ErrorContains(err, tokenEnv)
	_, err = w.Source()
	x.ErrorContains(err, tokenEnv)

	t.Setenv(tokenEnv, "")
	w.writeToken("sekret\nsekret\n")
	_, err = w.Token(t.Context())
	x.ErrorContains(err, "the kept token")
	x.NotContains(err.Error(), "sek")
	x.NotErrorIs(err, authoidc.ErrNotSignedIn)
	_, err = w.Source()
	x.ErrorContains(err, "the kept token")
}

func TestALoginWithNoWayInIsNotSignedIn(t *testing.T) {
	x := require.New(t)
	l := &pdcmd.Login{}
	_, err := l.Token(t.Context())
	x.ErrorIs(err, authoidc.ErrNotSignedIn)
	from, err := l.Source()
	x.NoError(err)
	x.Equal(pdcmd.SourceNone, from)
	x.ErrorContains(l.KeepToken(t.Context(), "pasted"), "keeps no token")
	was, err := l.DropToken()
	x.NoError(err)
	x.False(was)

	// A token alone is a way in.
	l.TokenFile = filepath.Join(t.TempDir(), "token")
	x.NoError(l.KeepToken(t.Context(), "pasted"))
	x.Equal("pasted", sent(t, l.Credentials()))
}

// storeKey is a sign-in that is no [authoidc.Terminal]: a key an identity store
// made for this terminal.
type storeKey struct {
	key     string
	stuck   error
	away    error
	logouts int
}

func (s *storeKey) Token(context.Context) (string, error) {
	if s.away != nil {
		return "", s.away
	}
	if s.key == "" {
		return "", authoidc.ErrNotSignedIn
	}
	return s.key, nil
}

func (s *storeKey) Logout(ctx context.Context) (bool, error) {
	s.logouts++
	if err := errors.Join(ctx.Err(), s.stuck); err != nil {
		return false, err
	}
	s.key = ""
	return true, nil
}

func TestASignInNeedNotBeAnIssuers(t *testing.T) {
	x := require.New(t)
	t.Setenv(tokenEnv, "")
	key := &storeKey{key: "store-key"}
	l := &pdcmd.Login{SignIn: key, TokenFile: filepath.Join(t.TempDir(), "token"), Env: tokenEnv}
	x.Equal("store-key", sent(t, l.Credentials()))

	// A command that was interrupted once the token was kept still ends the
	// sign-in: the two are not left there together.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	x.NoError(l.KeepToken(ctx, "pasted"))
	x.Equal(1, key.logouts)
	x.Equal("pasted", sent(t, l.Credentials()))
	_, err := l.DropToken()
	x.NoError(err)
	_, err = l.Token(t.Context())
	x.ErrorIs(err, authoidc.ErrNotSignedIn)

	// One that could not be removed is said.
	key.key, key.stuck = "store-key", errors.New("stuck")
	x.ErrorIs(l.KeepToken(t.Context(), "pasted"), key.stuck)
}

// A sign-in of any kind says that its token could not be had just now, and the
// call is one to try again.
func TestASignInThatCouldNotBeAskedIsTriedAgain(t *testing.T) {
	x := require.New(t)
	t.Setenv(tokenEnv, "")
	key := &storeKey{}
	l := &pdcmd.Login{SignIn: key, Env: tokenEnv}

	_, err := l.Credentials().GetRequestMetadata(t.Context())
	x.ErrorIs(err, authoidc.ErrNotSignedIn)
	x.Equal(codes.Unauthenticated, status.Code(err))
	x.EqualError(err, "not signed in; sign in again")

	key.away = fmt.Errorf("%w: the store", authoidc.ErrIssuerUnavailable)
	_, err = l.Credentials().GetRequestMetadata(t.Context())
	x.Equal(codes.Unavailable, status.Code(err))
}

func TestAKeptTokenTakesThePlaceOfTheSignIn(t *testing.T) {
	x := require.New(t)
	w := newWidget(t)
	w.signIn()
	x.NoError(w.KeepToken(t.Context(), "  pasted\r\n"))
	x.Equal("pasted", sent(t, w.Credentials()))
	x.NoFileExists(w.file)
	x.NotEmpty(w.is.Revocations())
	st, err := os.Stat(w.TokenFile)
	x.NoError(err)
	x.Equal(os.FileMode(0o600), st.Mode().Perm())

	// The issuer that will not hear of it is no failure of the token's.
	w.signIn()
	w.is.Intercept(func(rw http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/revoke" {
			return false
		}
		rw.WriteHeader(http.StatusServiceUnavailable)
		return true
	})
	x.NoError(w.KeepToken(t.Context(), "another"))
	x.Equal("another", sent(t, w.Credentials()))
	x.NoFileExists(w.file)

	was, err := w.DropToken()
	x.NoError(err)
	x.True(was)
	x.NoFileExists(w.TokenFile)
	was, err = w.DropToken()
	x.NoError(err)
	x.False(was)
}

// A sign-in that succeeded is what the commands are sent with after it, and not
// a token kept before.
func TestASignInTakesThePlaceOfTheKeptToken(t *testing.T) {
	x := require.New(t)
	w := newWidget(t)
	w.writeToken("kept")
	w.signIn()
	x.Equal("kept", sent(t, w.Credentials()), "until the command that signed in says so")

	ahead, err := w.UseSignIn()
	x.NoError(err)
	x.False(ahead)
	x.NoFileExists(w.TokenFile)
	x.True(strings.HasPrefix(sent(t, w.Credentials()), "eyJ"))
	x.Equal(pdcmd.SourceSignIn, w.from())

	// The variable is still ahead of it, and the person is to be told.
	w.writeToken("kept")
	t.Setenv(tokenEnv, "from-env")
	ahead, err = w.UseSignIn()
	x.NoError(err)
	x.True(ahead)
	x.NoFileExists(w.TokenFile)
	x.Equal("from-env", sent(t, w.Credentials()))

	ahead, err = (&pdcmd.Login{}).UseSignIn()
	x.NoError(err)
	x.False(ahead)
}

func TestWhatIsNotATokenIsNotKept(t *testing.T) {
	for name, in := range map[string]string{
		"empty":        "",
		"blank":        " \n\t\n",
		"two lines":    "sekret\nsekret",
		"with Bearer":  "Bearer sekret",
		"control text": "sek\x1bret",
		"not ASCII":    "sekrét",
	} {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)
			w := newWidget(t)
			w.signIn()
			err := w.KeepToken(t.Context(), in)
			x.Error(err)
			x.NotContains(err.Error(), "sek", "the token is not said back")
			_, perr := pdcmd.ParseToken(in)
			x.Equal(err, perr, "a command that asks first is told the same")
			x.NoFileExists(w.TokenFile)
			x.FileExists(w.file, "and nobody is signed out for it")
		})
	}
}

func TestTheTokenIsKeptBesideTheLogin(t *testing.T) {
	x := require.New(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	login, err := authoidc.DefaultLoginFile("widget")
	x.NoError(err)
	token, err := pdcmd.DefaultTokenFile("widget")
	x.NoError(err)
	x.Equal(filepath.Join(filepath.Dir(login), "token"), token)
}
