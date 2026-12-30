package pdcmd_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lesomnus/xli"
	"github.com/lesomnus/xli/flg"
	"github.com/lesomnus/xli/xlitest"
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
	t     *testing.T
	is    *oidctest.Issuer
	login string
	token string
	made  int

	// change is made to each [pdcmd.Login] before it is used.
	change func(*pdcmd.Login)
}

func newWidget(t *testing.T) *widget {
	t.Setenv(tokenEnv, "")
	is := oidctest.New(t)
	is.SignInAs("alice")
	is.Register(oidctest.Client{Id: "widget-cli", Audiences: []string{"widget"}})
	dir := filepath.Join(t.TempDir(), "widget")
	return &widget{t: t, is: is, login: filepath.Join(dir, "login.json"), token: filepath.Join(dir, "token")}
}

func (w *widget) of(context.Context) (*pdcmd.Login, error) {
	w.made++
	t, err := authoidc.NewTerminal(authoidc.TerminalConfig{Issuer: w.is.URL, ClientId: "widget-cli", Audience: "widget", File: w.login})
	if err != nil {
		return nil, err
	}
	l := &pdcmd.Login{Terminal: t, TokenFile: w.token, Env: tokenEnv}
	if w.change != nil {
		w.change(l)
	}
	return l, nil
}

func (w *widget) newLogin() *pdcmd.Login {
	v, err := w.of(w.t.Context())
	require.NoError(w.t, err)
	return v
}

// run is one process: a command tree is run once.
func (w *widget) run(stdin string, args ...string) xlitest.Result {
	app := &xli.Command{Name: "widget", Commands: xli.Commands{
		pdcmd.NewCmdLogin(w.of), pdcmd.NewCmdLogout(w.of), pdcmd.NewCmdLoginStatus(w.of),
	}}
	return xlitest.Harness{Cmd: app, Ctx: w.t.Context(), Stdin: stdin}.Run(w.t, args...)
}

// signIn is a sign-in through the issuer, approved at its first poll.
func (w *widget) signIn() {
	w.is.ApproveAfter(1)
	require.NoError(w.t, w.run("", "login", "--device").Err)
	w.is.ApproveAfter(0)
}

func (w *widget) keepToken(v string) {
	require.NoError(w.t, pdcmd.WriteSecretFile(w.token, []byte(v)))
}

// object is stdout as the one JSON object it has to be.
func (w *widget) object(got xlitest.Result) map[string]any {
	w.t.Helper()
	var v map[string]any
	require.NoError(w.t, json.Unmarshal([]byte(got.Stdout), &v), "%q", got.Stdout)
	require.Equal(w.t, 1, strings.Count(got.Stdout, "\n"), "one line")
	return v
}

func sent(t *testing.T, c credentials.PerRPCCredentials) string {
	md, err := c.GetRequestMetadata(t.Context())
	require.NoError(t, err)
	return strings.TrimPrefix(md[auth.Header], auth.BearerScheme+" ")
}

// TestLoginAndLogoutKeepAndForgetTheSignIn: `login` signs in and keeps it,
// telling the person what to do on stderr and printing no token anywhere;
// `logout` forgets it here and revokes it at the issuer, and says when there
// was nothing to forget.
func TestLoginAndLogoutKeepAndForgetTheSignIn(t *testing.T) {
	x := require.New(t)
	w := newWidget(t)
	w.is.ApproveAfter(1)

	got := w.run("", "login", "--device")
	x.NoError(got.Err)
	x.Equal("signed in\n", got.Stdout)
	x.Len(w.is.DeviceAuthorizations(), 1)
	x.Contains(got.Stderr, w.is.URL, "the person is shown where to approve the code")
	x.Contains(got.Stderr, "approve the code")
	b, err := os.ReadFile(w.login)
	x.NoError(err)
	x.Contains(string(b), "access_token")

	tokens := []string{}
	for _, r := range w.is.TokenRequests() {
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

	got = w.run("", "logout")
	x.NoError(got.Err)
	x.Equal("signed out\n", got.Stdout)
	x.NoFileExists(w.login)
	x.NotEmpty(w.is.Revocations())

	got = w.run("", "logout")
	x.NoError(got.Err)
	x.Equal("not signed in\n", got.Stdout)
	x.Equal(3, w.made, "the terminal is made when a command runs, after the app read its configuration")
}

func TestLogoutSaysWhatItDid(t *testing.T) {
	x := require.New(t)
	w := newWidget(t)

	// A kept token is forgotten, and nobody is there to be told.
	w.keepToken("kept")
	got := w.run("", "logout")
	x.NoError(got.Err)
	x.Equal("signed out\n", got.Stdout)
	x.NoFileExists(w.token)

	// The issuer is down.
	w.signIn()
	w.is.Intercept(func(rw http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/revoke" {
			return false
		}
		rw.WriteHeader(http.StatusServiceUnavailable)
		return true
	})
	got = w.run("", "logout")
	x.NoError(got.Err)
	x.Equal("signed out here; the issuer was not told, and the sign-in lasts there until it expires\n", got.Stdout)
	x.NoFileExists(w.login)

	// What is set in the environment is not this command's to take away.
	t.Setenv(tokenEnv, "from-env")
	got = w.run("", "logout")
	x.NoError(got.Err)
	x.Equal("not signed in\nWIDGET_TOKEN is still set, and the commands are still sent with it\n", got.Stdout)
}

func TestACallIsSentWithTheVariableThenTheTokenThenTheLogin(t *testing.T) {
	x := require.New(t)
	w := newWidget(t)
	l := w.newLogin()
	_, err := l.Token(t.Context())
	x.ErrorIs(err, authoidc.ErrNotSignedIn)
	_, err = l.Credentials().GetRequestMetadata(t.Context())
	x.ErrorIs(err, authoidc.ErrNotSignedIn)
	x.True(l.Credentials().RequireTransportSecurity())

	w.signIn()
	issued := sent(t, l.Credentials())
	x.True(strings.HasPrefix(issued, "eyJ"))

	w.keepToken("  kept\n")
	x.Equal("kept", sent(t, l.Credentials()))

	t.Setenv(tokenEnv, " from-env\n")
	x.Equal("from-env", sent(t, l.Credentials()))

	// Blank is not set, in the variable and in the file.
	t.Setenv(tokenEnv, "  ")
	x.Equal("kept", sent(t, l.Credentials()))
	w.keepToken(" \n")
	x.Equal(issued, sent(t, l.Credentials()))

	// A token others may read is not passed over for the login.
	w.keepToken("kept")
	x.NoError(os.Chmod(w.token, 0o644))
	_, err = l.Token(t.Context())
	x.ErrorContains(err, "read by others")
	x.NotErrorIs(err, authoidc.ErrNotSignedIn)

	// An app with neither an issuer nor a token.
	_, err = (&pdcmd.Login{}).Token(t.Context())
	x.ErrorIs(err, authoidc.ErrNotSignedIn)
}

func TestLoginKeepsATokenFromStandardInput(t *testing.T) {
	x := require.New(t)
	w := newWidget(t)
	got := w.run("  pasted-token\r\n", "login", "--with-token")
	x.NoError(got.Err)
	x.Equal("signed in\n", got.Stdout)
	x.Empty(got.Stderr)
	x.Equal("pasted-token", sent(t, w.newLogin().Credentials()))
	st, err := os.Stat(w.token)
	x.NoError(err)
	x.Equal(os.FileMode(0o600), st.Mode().Perm())
	x.NoError(os.Remove(w.token))

	// As long as it may be, and a byte longer.
	got = w.run(strings.Repeat("a", 16<<10), "login", "--with-token")
	x.NoError(got.Err)
	x.Len(sent(t, w.newLogin().Credentials()), 16<<10)
	x.NoError(os.Remove(w.token))

	for name, in := range map[string]string{
		"empty":        "",
		"blank":        " \n\t\n",
		"too long":     strings.Repeat("a", 16<<10+1),
		"two lines":    "sekret\nsekret",
		"with Bearer":  "Bearer sekret",
		"control text": "sek\x1bret",
	} {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)
			got := w.run(in, "login", "--with-token")
			x.Error(got.Err)
			x.Equal(2, pdcmd.ExitCode(got.Err))
			x.NotContains(got.Err.Error(), "ret", "the token is not said back")
			x.Empty(got.Stdout)
			x.NoFileExists(w.token)
		})
	}
}

func TestLoginRefusesWhatItCannotBeAsked(t *testing.T) {
	for _, args := range [][]string{
		{"--with-token", "--device"},
		{"--with-token", "--no-browser"},
		{"--with-token", "--no-wait"},
		{"--with-token", "--wait", "5"},
		{"--with-token", "--json"},
		{"--no-wait", "--wait", "5"},
		{"--wait", "0"},
		{"--wait", "-1"},
		{"--wait", "soon"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			x := require.New(t)
			w := newWidget(t)
			got := w.run("pasted", append([]string{"login"}, args...)...)
			x.Error(got.Err)
			x.Equal(2, pdcmd.ExitCode(got.Err), "%v", got.Err)
			x.Zero(w.made, "before the app is asked for anything")
			x.NoFileExists(w.token)
		})
	}

	for name, c := range map[string]struct {
		change func(*pdcmd.Login)
		args   []string
		says   string
	}{
		"no issuer":            {func(l *pdcmd.Login) { l.Terminal = nil }, nil, "--with-token"},
		"no issuer, in two":    {func(l *pdcmd.Login) { l.Terminal = nil }, []string{"--no-wait"}, "--with-token"},
		"no token file":        {func(l *pdcmd.Login) { l.TokenFile = "" }, []string{"--with-token"}, "keeps no token"},
		"neither":              {func(l *pdcmd.Login) { *l = pdcmd.Login{} }, nil, "nothing to sign in with"},
		"the variable":         {func(*pdcmd.Login) { t.Setenv(tokenEnv, "from-env") }, nil, tokenEnv},
		"the variable, pasted": {func(*pdcmd.Login) { t.Setenv(tokenEnv, "from-env") }, []string{"--with-token"}, tokenEnv},
	} {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)
			w := newWidget(t)
			w.change = c.change
			got := w.run("pasted", append([]string{"login"}, c.args...)...)
			x.ErrorContains(got.Err, c.says)
			x.NotContains(got.Err.Error(), "from-env")
			x.Equal(2, pdcmd.ExitCode(got.Err))
			x.Empty(w.is.DeviceAuthorizations())
			x.NoFileExists(w.token)
		})
	}
}

func TestOneSignInTakesThePlaceOfTheOther(t *testing.T) {
	x := require.New(t)
	w := newWidget(t)
	w.signIn()
	x.NoError(w.run("pasted", "login", "--with-token").Err)
	x.NoFileExists(w.login)
	x.FileExists(w.token)
	x.NotEmpty(w.is.Revocations())

	w.signIn()
	x.FileExists(w.login)
	x.NoFileExists(w.token)

	// The issuer that will not hear of it is no failure of the token's.
	w.is.Intercept(func(rw http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/revoke" {
			rw.WriteHeader(http.StatusServiceUnavailable)
			return true
		}
		return false
	})
	x.NoError(w.run("pasted", "login", "--with-token").Err)
	x.NoFileExists(w.login)

	// A sign-in that did not come to be takes no one's place.
	w.is.Intercept(nil)
	w.is.Fault(oidctest.Deny)
	x.Error(w.run("", "login", "--device").Err)
	x.FileExists(w.token)
}

func TestASignInIsDoneWhenTheServerTookIt(t *testing.T) {
	x := require.New(t)
	w := newWidget(t)
	var asked []string
	var refuse error
	w.change = func(l *pdcmd.Login) {
		l.Who = func(ctx context.Context, c credentials.PerRPCCredentials) (string, error) {
			asked = append(asked, sent(t, c))
			return "ali\x1bce", refuse
		}
	}

	// Taken. The kept token is still there when the server is asked, and is
	// not whom it is asked about.
	w.keepToken("kept")
	w.is.ApproveAfter(1)
	got := w.run("", "login", "--device")
	x.NoError(got.Err)
	x.Equal("signed in as alice\n", got.Stdout, "and nothing in the name moves the cursor")
	x.True(strings.HasPrefix(asked[0], "eyJ"))

	got = w.run("pasted", "login", "--with-token")
	x.NoError(got.Err)
	x.Equal("signed in as alice\n", got.Stdout)
	x.Equal("pasted", asked[1])

	// Not taken: a pasted token is not kept, and leaves what was.
	refuse = status.Error(codes.PermissionDenied, "nobody here")
	got = w.run("another", "login", "--with-token")
	x.ErrorContains(got.Err, "the server did not take the sign-in")
	x.Equal(4, pdcmd.ExitCode(got.Err))
	x.Equal("pasted", sent(t, w.newLogin().Credentials()))

	// An issuer's sign-in is signed out again.
	revoked := len(w.is.Revocations())
	got = w.run("", "login", "--device")
	x.ErrorContains(got.Err, "the server did not take the sign-in")
	x.Equal(4, pdcmd.ExitCode(got.Err))
	x.Empty(got.Stdout)
	x.NoFileExists(w.login)
	x.Greater(len(w.is.Revocations()), revoked)
	x.FileExists(w.token)

	refuse = status.Error(codes.Unavailable, "down")
	x.Equal(7, pdcmd.ExitCode(w.run("another", "login", "--with-token").Err))
}

func TestLoginInTwoRuns(t *testing.T) {
	x := require.New(t)
	w := newWidget(t)

	got := w.run("", "login", "--no-wait")
	x.NoError(got.Err)
	x.Empty(got.Stdout)
	x.Contains(got.Stderr, w.is.URL+"/device?user_code=")
	x.Contains(got.Stderr, "widget login --wait")
	x.Zero(w.is.Polls())

	// Again, and it is the same one, said again.
	again := w.run("", "login", "--no-wait")
	x.NoError(again.Err)
	x.Equal(got.Stderr, again.Stderr)
	x.Len(w.is.DeviceAuthorizations(), 1)

	// Nobody approved it yet.
	got = w.run("", "login", "--wait", "1")
	x.ErrorIs(got.Err, authoidc.ErrLoginPending)
	x.Equal(7, pdcmd.ExitCode(got.Err))
	x.Empty(got.Stdout)
	x.Empty(got.Stderr, "it was said where by the run that began it")

	x.True(w.is.Approve(""))
	got = w.run("", "login", "--wait", "5")
	x.NoError(got.Err)
	x.Equal("signed in\n", got.Stdout)
	x.Len(w.is.DeviceAuthorizations(), 1)

	// One that begins it says where, and does not wait past what it was told.
	began := time.Now()
	got = w.run("", "login", "--wait", "1")
	x.Equal(7, pdcmd.ExitCode(got.Err))
	x.Contains(got.Stderr, "approve the code")
	x.Less(time.Since(began), 10*time.Second)
	x.Len(w.is.DeviceAuthorizations(), 2)
}

func TestLoginSaysWhatCameOfItAsOneObject(t *testing.T) {
	x := require.New(t)
	w := newWidget(t)
	w.change = func(l *pdcmd.Login) {
		l.Who = func(context.Context, credentials.PerRPCCredentials) (string, error) { return "alice", nil }
	}

	got := w.run("", "login", "--no-wait", "--json")
	x.NoError(got.Err)
	v := w.object(got)
	x.Equal("pending", v["status"])
	x.Equal(w.is.URL+"/device", v["verificationUri"])
	x.Contains(v["verificationUriComplete"], v["userCode"])
	at, err := time.Parse(time.RFC3339, v["expiresAt"].(string))
	x.NoError(err)
	x.WithinDuration(time.Now().Add(10*time.Minute), at, time.Minute)
	x.Len(v, 5)
	x.Contains(got.Stderr, "approve the code")

	got = w.run("", "login", "--wait", "1", "--json")
	x.Equal(7, pdcmd.ExitCode(got.Err))
	x.Equal(v, w.object(got), "the same sign-in, still pending")

	x.True(w.is.Approve(""))
	got = w.run("", "login", "--wait", "5", "--json")
	x.NoError(got.Err)
	x.Equal(map[string]any{"status": "signed_in", "account": "alice"}, w.object(got))

	for name, c := range map[string]struct {
		change func(*testing.T)
		args   []string
		code   int
	}{
		"turned away":  {func(*testing.T) { w.is.Fault(oidctest.Deny) }, []string{"--wait", "5"}, 1},
		"a wrong line": {func(*testing.T) {}, []string{"--with-token"}, 2},
		"the variable": {func(t *testing.T) { t.Setenv(tokenEnv, "from-env") }, nil, 2},
	} {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)
			c.change(t)
			got := w.run("", append([]string{"login", "--json"}, c.args...)...)
			x.Error(got.Err)
			x.Equal(c.code, pdcmd.ExitCode(got.Err))
			v := w.object(got)
			x.Equal("failed", v["status"])
			x.Equal(got.Err.Error(), v["error"])
			x.Len(v, 2)
		})
	}
}

func TestStatusSaysHowItIsSignedIn(t *testing.T) {
	x := require.New(t)
	w := newWidget(t)

	got := w.run("", "status")
	x.ErrorIs(got.Err, authoidc.ErrNotSignedIn)
	x.ErrorContains(got.Err, "not signed in")
	x.Equal(4, pdcmd.ExitCode(got.Err))
	got = w.run("", "status", "--json")
	x.Equal(4, pdcmd.ExitCode(got.Err))
	x.Equal(map[string]any{"status": "signed_out"}, w.object(got))

	w.signIn()
	got = w.run("", "status")
	x.NoError(got.Err)
	x.Contains(got.Stdout, "signed in through "+w.is.URL+", as its client widget-cli")
	x.Contains(got.Stdout, "the access token ends at ")
	x.Contains(got.Stdout, "renews itself")
	x.NotContains(got.Stdout, "eyJ")
	got = w.run("", "status", "--json")
	x.NoError(got.Err)
	v := w.object(got)
	_, err := time.Parse(time.RFC3339, v["expiresAt"].(string))
	x.NoError(err)
	delete(v, "expiresAt")
	x.Equal(map[string]any{"status": "signed_in", "source": "issuer", "issuer": w.is.URL, "renews": true}, v)

	w.keepToken("kept-sekret")
	got = w.run("", "status")
	x.NoError(got.Err)
	x.Equal("signed in with the token kept in "+w.token+"\n", got.Stdout)
	x.Equal(map[string]any{"status": "signed_in", "source": "token"}, w.object(w.run("", "status", "--json")))

	t.Setenv(tokenEnv, "env-sekret")
	got = w.run("", "status")
	x.NoError(got.Err)
	x.Equal("signed in with the token in WIDGET_TOKEN\n", got.Stdout)
	x.Equal(map[string]any{"status": "signed_in", "source": "env"}, w.object(w.run("", "status", "--json")))

	// With somebody to ask.
	var refuse error
	w.change = func(l *pdcmd.Login) {
		l.Who = func(ctx context.Context, c credentials.PerRPCCredentials) (string, error) {
			return sent(t, c)[:3] + "'s", refuse
		}
	}
	got = w.run("", "status")
	x.NoError(got.Err)
	x.Contains(got.Stdout, "the server knows it as env's\n")
	x.Equal("env's", w.object(w.run("", "status", "--json"))["account"])

	refuse = status.Error(codes.Unauthenticated, "who?")
	got = w.run("", "status")
	x.ErrorContains(got.Err, "the server did not take")
	x.Equal(4, pdcmd.ExitCode(got.Err))
	x.Contains(got.Stdout, "WIDGET_TOKEN")
	got = w.run("", "status", "--json")
	x.Equal(4, pdcmd.ExitCode(got.Err))
	x.Equal("failed", w.object(got)["status"])
	refuse = status.Error(codes.Unavailable, "down")
	x.Equal(7, pdcmd.ExitCode(w.run("", "status").Err))
}

// A login that ended and is not to be renewed is one no command is sent with.
func TestStatusOfALoginThatEndedIsSignedOut(t *testing.T) {
	x := require.New(t)
	w := newWidget(t)
	w.is.Lifetime(30 * time.Second) // inside the margin from the start
	w.signIn()
	b, err := os.ReadFile(w.login)
	x.NoError(err)

	var v map[string]any
	x.NoError(json.Unmarshal(b, &v))
	delete(v, "refresh_token")
	short, err := json.Marshal(v)
	x.NoError(err)
	x.NoError(os.WriteFile(w.login, short, 0o600))
	x.Equal(4, pdcmd.ExitCode(w.run("", "status").Err))

	// Nor one the issuer will not renew, which is found by asking it.
	v["refresh_token"] = "no-such-token"
	spent, err := json.Marshal(v)
	x.NoError(err)
	x.NoError(os.WriteFile(w.login, spent, 0o600))
	x.NoError(w.run("", "status").Err)
	w.change = func(l *pdcmd.Login) {
		l.Who = func(context.Context, credentials.PerRPCCredentials) (string, error) {
			return "", errors.New("asked")
		}
	}
	got := w.run("", "status", "--json")
	x.Equal(4, pdcmd.ExitCode(got.Err))
	x.Equal(map[string]any{"status": "signed_out"}, w.object(got))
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

// TestTheLoginIsMadeWithTheRunningCommandInHand: an app's `login` has words of
// its own -- which server -- appended to the command pdcmd answers, and reads
// them where it makes its [pdcmd.Login]. xli puts no command in a context, so
// each of the three hands its own over; without that the flag is taken on the
// line and read as empty, and the person is signed in to a server they did not
// name.
func TestTheLoginIsMadeWithTheRunningCommandInHand(t *testing.T) {
	stop := errors.New("made, and that is all this asks")
	for _, name := range []string{"login", "logout", "status"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(tokenEnv, "")
			read := "never asked"
			of := func(ctx context.Context) (*pdcmd.Login, error) {
				read, _ = flg.Find[string](xli.From(ctx), "server")
				return nil, stop
			}
			var cmd *xli.Command
			switch name {
			case "login":
				cmd = pdcmd.NewCmdLogin(of)
			case "logout":
				cmd = pdcmd.NewCmdLogout(of)
			case "status":
				cmd = pdcmd.NewCmdLoginStatus(of)
			}
			cmd.Flags = append(cmd.Flags, &flg.String{Name: "server"})

			app := &xli.Command{Name: "widget", Commands: xli.Commands{cmd}}
			got := xlitest.Harness{Cmd: app, Ctx: t.Context()}.Run(t, name, "--server", "https://widget.example.com")
			require.ErrorIs(t, got.Err, stop)
			require.Equal(t, "https://widget.example.com", read)
		})
	}
}
