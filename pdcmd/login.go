package pdcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/lesomnus/xli"
	"github.com/lesomnus/xli/flg"
	"golang.org/x/term"
	"google.golang.org/grpc/credentials"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/auth/authoidc"
)

// Login is how an app's command line is signed in, and what its commands are
// sent as.
//
// It is one shape for every app, so that a person who has signed in to one
// knows how to sign in to the next: `login` through the issuer, `login
// --with-token` with a token made elsewhere, a variable for automation. An app
// says which of them it has by what it fills.
//
// # What a call is sent with
//
// The variable, then the kept token, then the issuer's login. The variable is
// first because whoever set it for one command meant that command. The other
// two are never both there after a `login` that succeeded, since each takes
// the other away: a token under a sign-in, or a sign-in under a token, is a
// person who believes they are somebody they are not.
type Login struct {
	// Terminal is the sign-in through the app's issuer. Nil is an app with
	// none: its `login` takes a token alone.
	Terminal *authoidc.Terminal

	// TokenFile is where `login --with-token` keeps what it is given. Empty is
	// a command line that keeps none. See [DefaultTokenFile].
	TokenFile string

	// Env names the environment variable a token is read from ahead of
	// anything kept, `WIDGET_TOKEN` for an app named widget. Empty reads none,
	// and a variable that is blank is one that is not set.
	Env string

	// Who asks the app's server who a credential is, and answers what to call
	// them. Optional.
	//
	// With it a sign-in is done when the server has taken it, and undone when
	// it has not: an issuer signs in everybody it knows, which is more people
	// than the app does, and a pasted token may be half of one. The credential
	// is the one to ask with, and not [Login.Credentials], which may still be
	// somebody else.
	Who func(ctx context.Context, cred credentials.PerRPCCredentials) (string, error)
}

// LoginOf is the app's [Login], made when a command runs -- after its
// configuration is read, which is where the issuer and the client are.
//
// The context carries the command that is running ([xli.From]). An app's
// `login` has words of its own -- which server, which of several connections --
// and it appends them to the command [NewCmdLogin] answers; this is where they
// are read. xli puts no command in a context itself, so without it such a flag
// would be taken on the line and read by nobody: a sign-in to the server the
// person did not name.
type LoginOf func(ctx context.Context) (*Login, error)

// DefaultTokenFile is `<user config dir>/<app>/token`, beside the login file
// [authoidc.DefaultLoginFile] names.
func DefaultTokenFile(app string) (string, error) {
	f, err := authoidc.DefaultLoginFile(app)
	if err != nil {
		return "", err
	}

	return filepath.Join(filepath.Dir(f), "token"), nil
}

// Where a credential is from, as `status --json` says it.
const (
	fromEnv    = "env"
	fromToken  = "token"
	fromIssuer = "issuer"
)

// held is the token of the variable or of the token file, and which it was.
// Neither is [fromIssuer]: whether there is a login there, the terminal says.
func (l *Login) held() (from, token string, err error) {
	if v := l.env(); v != "" {
		return fromEnv, v, nil
	}
	if l.TokenFile != "" {
		b, err := ReadSecretFile(l.TokenFile)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			// Not "not signed in": somebody is, and going on to the issuer's
			// login would be going on as another.
			return "", "", fmt.Errorf("the kept token: %w; remove it and sign in again", err)
		default:
			if v := strings.TrimSpace(string(b)); v != "" {
				return fromToken, v, nil
			}
		}
	}

	return fromIssuer, "", nil
}

func (l *Login) env() string {
	if l.Env == "" {
		return ""
	}

	return strings.TrimSpace(os.Getenv(l.Env))
}

// Token is the bearer token to present: the variable's, the kept one, or the
// issuer login's, renewed as [authoidc.Terminal.Token] renews it.
// [authoidc.ErrNotSignedIn] when there is none of them.
func (l *Login) Token(ctx context.Context) (string, error) {
	from, v, err := l.held()
	switch {
	case err != nil:
		return "", err
	case from != fromIssuer:
		return v, nil
	case l.Terminal == nil:
		return "", authoidc.ErrNotSignedIn
	}

	return l.Terminal.Token(ctx)
}

// Credentials are [Login.Token] on every call, over transport security only,
// as [authoidc.Terminal.Credentials] are.
func (l *Login) Credentials() credentials.PerRPCCredentials { return bearerOf(l.Token) }

type bearerOf func(ctx context.Context) (string, error)

func (f bearerOf) GetRequestMetadata(ctx context.Context, _ ...string) (map[string]string, error) {
	v, err := f(ctx)
	if err != nil {
		return nil, err
	}

	return map[string]string{auth.Header: auth.BearerScheme + " " + v}, nil
}

func (bearerOf) RequireTransportSecurity() bool { return true }

// who asks the server who cred is; "" when the app has no way to ask.
func (l *Login) who(ctx context.Context, cred credentials.PerRPCCredentials) (string, error) {
	if l.Who == nil {
		return "", nil
	}
	v, err := l.Who(ctx, cred)
	if err != nil {
		return "", err
	}

	// It is a name somebody chose, on its way to a terminal: nothing in it
	// moves the cursor or reorders the line.
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, v), nil
}

// signOut ends the issuer's login, for a sign-in that did not come to be or
// that another took the place of. It is done though the command was
// interrupted: what it undoes was kept a moment ago.
func (l *Login) signOut(ctx context.Context) error {
	if l.Terminal == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*authoidc.IssuerTimeout)
	defer cancel()
	_, err := l.Terminal.Logout(ctx)

	return err
}

// dropToken removes the kept token, and says whether there was one.
func (l *Login) dropToken() (bool, error) {
	if l.TokenFile == "" {
		return false, nil
	}
	err := os.Remove(l.TokenFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("the kept token: %w", err)
	}

	return true, nil
}

// exitError is an error that says what the process exits with; see [ExitCode].
type exitError struct {
	error
	code int
}

func (e exitError) ExitCode() int { return e.code }
func (e exitError) Unwrap() error { return e.error }

// loginResult is what `login --json` prints, and statusResult what `status
// --json` does. The names are a contract with whoever reads them.
type loginResult struct {
	Status                  string `json:"status"`
	VerificationUri         string `json:"verificationUri,omitempty"`
	VerificationUriComplete string `json:"verificationUriComplete,omitempty"`
	UserCode                string `json:"userCode,omitempty"`
	ExpiresAt               string `json:"expiresAt,omitempty"`
	Account                 string `json:"account,omitempty"`
	Error                   string `json:"error,omitempty"`
}

type statusResult struct {
	Status    string `json:"status"`
	Source    string `json:"source,omitempty"`
	Account   string `json:"account,omitempty"`
	Issuer    string `json:"issuer,omitempty"`
	ExpiresAt string `json:"expiresAt,omitempty"`
	Renews    *bool  `json:"renews,omitempty"`
	Error     string `json:"error,omitempty"`
}

func printJson(cmd *xli.Command, v any) error {
	e := json.NewEncoder(cmd.Writer)
	e.SetEscapeHTML(false) // the address has `&` in it, and is read by people too

	return e.Encode(v)
}

// tokenLimit is the most `--with-token` reads.
const tokenLimit = 16 << 10

// NewCmdLogin is `<app> login`: a sign-in kept for the commands after it.
//
// With no flag it is through the issuer. With a browser on this machine it
// opens one and waits on loopback; with `--device`, or where
// [authoidc.Headless] says there is no browser to open, it shows a code to
// approve anywhere. See [authoidc.Terminal]. `--no-wait` and `--wait` are the
// device sign-in in two runs, for an agent, whose person sees what a command
// said once it has ended. `--with-token` takes a token made elsewhere, on
// standard input.
//
// What the person is told to do goes to stderr and what came of it to stdout,
// and nothing the sign-in carries is printed anywhere: a login that scrolled
// past in a terminal is a login in its history. For the same reason the token
// is not a flag's value, which is in the shell's history and in `ps`.
func NewCmdLogin(of LoginOf) *xli.Command {
	return &xli.Command{
		Name:  "login",
		Brief: "sign in, through the issuer or with a token",

		Flags: flg.Flags{
			&flg.Switch{Name: "device", Brief: "approve a code in a browser elsewhere, as over SSH"},
			&flg.Switch{Name: "no-browser", Brief: "print the address to open, and open nothing"},
			&flg.Switch{Name: "no-wait", Brief: "begin a sign-in to approve elsewhere, and end without waiting for it"},
			&flg.Int{Name: "wait", Brief: "wait this many seconds for a sign-in to be approved elsewhere, and exit 7 if it is not"},
			&flg.Switch{Name: "with-token", Brief: "read a token made elsewhere from standard input, and keep it"},
			&flg.Switch{Name: "json", Brief: "print what came of it as one JSON object"},
		},

		Handler: xli.OnRun(func(ctx context.Context, cmd *xli.Command, next xli.Next) error {
			ctx = xli.Into(ctx, cmd)
			res, err := login(ctx, cmd, of)
			if asJson, _ := flg.Find[bool](cmd, "json"); asJson {
				if err != nil && res.Status == "" {
					res = loginResult{Status: "failed", Error: err.Error()}
				}
				err = errors.Join(err, printJson(cmd, res))
			} else if err == nil && res.Status == "signed_in" {
				if res.Account != "" {
					cmd.Println("signed in as " + res.Account)
				} else {
					cmd.Println("signed in")
				}
			}
			if err != nil {
				return err
			}

			return next(ctx)
		}),
	}
}

// login is what the command does, without how it is printed. A result with an
// error beside it is a sign-in still pending.
func login(ctx context.Context, cmd *xli.Command, of LoginOf) (loginResult, error) {
	no := loginResult{}
	usage := func(format string, vs ...any) error {
		return &xli.UsageError{Cmd: cmd, Err: fmt.Errorf(format, vs...)}
	}
	on := func(name string) bool {
		v, _ := flg.Find[bool](cmd, name)
		return v
	}

	// Here rather than in [xli.Command.Exclusive], which refuses before this
	// runs: `--json` answers these too.
	seconds := 0
	waits := flg.VisitP(cmd, "wait", &seconds)
	if waits && seconds <= 0 {
		return no, usage("--wait: a number of seconds over 0")
	}
	if waits && on("no-wait") {
		return no, usage("%w: --wait, --no-wait", xli.ErrFlagConflict)
	}
	withToken := on("with-token")
	if withToken {
		for _, name := range []string{"device", "no-browser", "no-wait", "wait", "json"} {
			if on(name) || name == "wait" && waits {
				return no, usage("%w: --with-token, --%s", xli.ErrFlagConflict, name)
			}
		}
	}

	l, err := of(ctx)
	if err != nil {
		return no, err
	}
	switch {
	case l.env() != "":
		return no, usage("the commands are sent with the token in %s, whoever signs in here; unset it to sign in", l.Env)
	case withToken && l.TokenFile == "":
		return no, usage("--with-token: this command line keeps no token")
	case withToken:
		return l.loginWithToken(ctx, cmd, usage)
	case l.Terminal == nil && l.TokenFile == "":
		return no, usage("this command line has nothing to sign in with")
	case l.Terminal == nil:
		return no, usage("this command line signs in with --with-token")
	}

	if !waits && !on("no-wait") {
		if err := l.Terminal.Login(ctx, authoidc.LoginOptions{
			Out:       cmd.ErrWriter,
			Device:    on("device") || authoidc.Headless(),
			NoBrowser: on("no-browser"),
		}); err != nil {
			return no, err
		}

		return l.issuerSignedIn(ctx)
	}

	d, err := l.Terminal.Begin(ctx)
	if err != nil {
		return no, err
	}
	pending := loginResult{
		Status:                  "pending",
		VerificationUri:         d.VerificationUri,
		VerificationUriComplete: d.VerificationUriComplete,
		UserCode:                d.UserCode,
		ExpiresAt:               d.Expires.UTC().Format(time.RFC3339),
	}
	if d.Fresh || !waits {
		to := d.VerificationUriComplete
		if to == "" {
			to = d.VerificationUri
		}
		fmt.Fprintf(cmd.ErrWriter, "Open this address in a browser, anywhere:\n\n  %s\n\nand approve the code %s\n\n", to, d.UserCode)
	}
	if !waits {
		path := (&xli.UsageError{Cmd: cmd}).Path()
		fmt.Fprintf(cmd.ErrWriter, "Then finish it with:\n\n  %s --wait 60\n\n", path)
		return pending, nil
	}

	// No code lives a day, and a number of seconds past what a Duration holds
	// would be a time in the past.
	wait := time.Duration(min(seconds, 24*60*60)) * time.Second
	switch err := l.Terminal.Finish(ctx, time.Now().Add(wait)); {
	case errors.Is(err, authoidc.ErrLoginPending):
		return pending, exitError{fmt.Errorf("the sign-in is still pending, until %s: %w", d.Expires.Local().Format(time.TimeOnly), err), 7}
	case err != nil:
		return no, err
	}

	return l.issuerSignedIn(ctx)
}

// issuerSignedIn is what follows the issuer's sign-in: the server is asked,
// and a kept token gives way to it.
func (l *Login) issuerSignedIn(ctx context.Context) (loginResult, error) {
	name, err := l.who(ctx, l.Terminal.Credentials())
	if err != nil {
		return loginResult{}, errors.Join(notTaken(err), l.signOut(ctx))
	}
	// A token left here would be what the commands are sent with.
	if _, err := l.dropToken(); err != nil {
		return loginResult{}, errors.Join(err, l.signOut(ctx))
	}

	return loginResult{Status: "signed_in", Account: name}, nil
}

func (l *Login) loginWithToken(ctx context.Context, cmd *xli.Command, usage func(string, ...any) error) (loginResult, error) {
	no := loginResult{}
	b, err := readToken(ctx, cmd)
	if err != nil {
		return no, err
	}
	if len(b) > tokenLimit {
		return no, usage("--with-token: over %d KiB, which no token is", tokenLimit>>10)
	}
	token := string(bytes.TrimSpace(b))
	if token == "" {
		return no, usage("--with-token: standard input is empty; the token goes there")
	}
	// What a header can carry, and one word: a line of a file with more in it
	// than the token, or `Bearer` before it, is refused here rather than by
	// each command after. The error does not quote it.
	if strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r >= 0x7f }) {
		return no, usage("--with-token: standard input is not one token and nothing else")
	}

	name, err := l.who(ctx, bearerOf(func(context.Context) (string, error) { return token, nil }))
	if err != nil {
		return no, notTaken(err)
	}
	if err := WriteSecretFile(l.TokenFile, []byte(token+"\n")); err != nil {
		return no, fmt.Errorf("the token could not be kept: %w", err)
	}
	// The issuer that did not take the revocation is no failure of this
	// sign-in; a login that is still here is.
	if err := l.signOut(ctx); err != nil {
		return no, fmt.Errorf("the token is kept, and the sign-in before it could not be removed: %w", err)
	}

	return loginResult{Status: "signed_in", Account: name}, nil
}

func notTaken(err error) error { return fmt.Errorf("the server did not take the sign-in: %w", err) }

// readToken is standard input, to one byte past [tokenLimit]. Typed at a
// terminal it is asked for and not echoed.
func readToken(ctx context.Context, cmd *xli.Command) ([]byte, error) {
	read := func() ([]byte, error) { return io.ReadAll(io.LimitReader(cmd.ReadCloser, tokenLimit+1)) }

	if f, ok := cmd.ReadCloser.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		fd := int(f.Fd())
		was, err := term.GetState(fd)
		if err != nil {
			return nil, err
		}
		fmt.Fprint(cmd.ErrWriter, "Token: ")
		defer func() {
			// The read below is left where it is when the person interrupts
			// it, and with it a terminal that does not echo.
			_ = term.Restore(fd, was)
			fmt.Fprintln(cmd.ErrWriter)
		}()
		read = func() ([]byte, error) {
			b, err := term.ReadPassword(fd)
			if err == nil && len(b) >= 4095 {
				// Linux hands over no more of a typed line than this and drops
				// the rest, so what was pasted may not be all of it.
				return nil, errors.New("--with-token: a token this long does not go through a terminal; give it on a pipe")
			}
			return b, err
		}
	}

	// A read of standard input does not end because the command was
	// interrupted, so it is not waited for past that.
	type result struct {
		b   []byte
		err error
	}
	got := make(chan result, 1)
	go func() {
		b, err := read()
		got <- result{b, err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-got:
		if r.err != nil {
			return nil, fmt.Errorf("the token could not be read: %w", r.err)
		}
		return r.b, nil
	}
}

// NewCmdLogout is `<app> logout`: the kept token and the login file are
// removed, and the login's tokens are revoked at the issuer.
//
// The files go first and whatever the issuer says, so a logout is never
// undone by an issuer that is down. Whether the issuer took the revocation is
// said, since a refresh token it did not take is still good there until it
// expires. A token made elsewhere is only forgotten: it is whoever made it
// that ends it.
func NewCmdLogout(of LoginOf) *xli.Command {
	return &xli.Command{
		Name:  "logout",
		Brief: "sign out, here and at the issuer",

		Handler: xli.OnRun(func(ctx context.Context, cmd *xli.Command, next xli.Next) error {
			ctx = xli.Into(ctx, cmd)
			l, err := of(ctx)
			if err != nil {
				return err
			}

			// Each is tried though the other failed.
			was, terr := l.dropToken()
			told := true
			var lerr error
			if l.Terminal != nil {
				// Logout says no more than whether the issuer was told, which
				// it was not either when there was nothing to tell it.
				_, serr := l.Terminal.State()
				var revoked bool
				revoked, lerr = l.Terminal.Logout(ctx)
				if !errors.Is(serr, authoidc.ErrNotSignedIn) {
					was, told = true, revoked
				}
			}
			if err := errors.Join(terr, lerr); err != nil {
				return err
			}

			switch {
			case !was:
				cmd.Println("not signed in")
			case told:
				cmd.Println("signed out")
			default:
				cmd.Println("signed out here; the issuer was not told, and the sign-in lasts there until it expires")
			}
			if l.env() != "" {
				cmd.Printf("%s is still set, and the commands are still sent with it\n", l.Env)
			}

			return next(ctx)
		}),
	}
}

// NewCmdLoginStatus is `<app> status`: how this command line is signed in, and
// as whom where the app can ask. It never prints a token.
//
// It exits 4 when nobody is signed in, which is what a command would exit with
// that was refused for it.
func NewCmdLoginStatus(of LoginOf) *xli.Command {
	return &xli.Command{
		Name:  "status",
		Brief: "say how this command line is signed in",

		Flags: flg.Flags{
			&flg.Switch{Name: "json", Brief: "print it as one JSON object"},
		},

		Handler: xli.OnRun(func(ctx context.Context, cmd *xli.Command, next xli.Next) error {
			ctx = xli.Into(ctx, cmd)
			asJson, _ := flg.Find[bool](cmd, "json")
			res, said, err := loginStatus(ctx, of)
			if asJson {
				err = errors.Join(err, printJson(cmd, res))
			} else {
				for _, v := range said {
					cmd.Println(v)
				}
			}
			if err != nil {
				return err
			}

			return next(ctx)
		}),
	}
}

// loginStatus is what `status` found, for a program and for a person.
func loginStatus(ctx context.Context, of LoginOf) (res statusResult, said []string, err error) {
	failed := func(err error) (statusResult, []string, error) {
		return statusResult{Status: "failed", Source: res.Source, Error: err.Error()}, said, err
	}
	signedOut := func() (statusResult, []string, error) {
		return statusResult{Status: "signed_out"}, nil, exitError{authoidc.ErrNotSignedIn, 4}
	}

	l, err := of(ctx)
	if err != nil {
		return failed(err)
	}
	from, _, err := l.held()
	if err != nil {
		return failed(err)
	}
	res = statusResult{Status: "signed_in", Source: from}
	switch from {
	case fromEnv:
		said = append(said, "signed in with the token in "+l.Env)
	case fromToken:
		said = append(said, "signed in with the token kept in "+l.TokenFile)
	case fromIssuer:
		if l.Terminal == nil {
			return signedOut()
		}
		if l.Who != nil {
			// Renewed first, if it has to be: what the issuer would not renew
			// is a sign-in that ended, and not one the server refused.
			if _, err := l.Terminal.Token(ctx); errors.Is(err, authoidc.ErrNotSignedIn) {
				return signedOut()
			} else if err != nil {
				return failed(err)
			}
		}
		st, err := l.Terminal.State()
		if errors.Is(err, authoidc.ErrNotSignedIn) {
			return signedOut()
		} else if err != nil {
			return failed(err)
		}
		// Past its end and not to be renewed, it is what no command is sent with.
		if !st.Renews && !st.Expiry.IsZero() && !time.Now().Add(authoidc.RefreshMargin).Before(st.Expiry) {
			return signedOut()
		}
		res.Issuer, res.Renews = st.Issuer, &st.Renews
		said = append(said, fmt.Sprintf("signed in through %s, as its client %s", st.Issuer, st.ClientId))
		end := "the issuer gave the access token no end"
		if !st.Expiry.IsZero() {
			res.ExpiresAt = st.Expiry.UTC().Format(time.RFC3339)
			end = "the access token ends at " + st.Expiry.Local().Format(time.RFC3339)
		}
		if st.Renews {
			end += ", and renews itself"
		} else {
			end += ", and is not renewed"
		}
		said = append(said, end)
	}

	name, err := l.who(ctx, l.Credentials())
	if err != nil {
		return failed(notTaken(err))
	}
	if name != "" {
		res.Account = name
		said = append(said, "the server knows it as "+name)
	}

	return res, said, nil
}
