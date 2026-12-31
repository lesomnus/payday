package pdcmd

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"google.golang.org/grpc/credentials"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/auth/authoidc"
)

// SignIn is a sign-in that is kept on this machine and renews itself.
//
// [authoidc.Terminal] is one, through an OIDC issuer. An identity store that
// signs a terminal in some other way -- with a key of its own, say -- is
// another, and stands in the same place.
type SignIn interface {
	// Token is the bearer token to present, renewed first when it has to be,
	// and an error that is [authoidc.ErrNotSignedIn] when nobody is signed in.
	// An error that is [authoidc.ErrIssuerUnavailable] is a token that could
	// not be had just now -- whatever renews it did not answer -- and may be
	// had if asked again: the call fails `Unavailable`, and `watch --retry`
	// goes on. Any other is final. It is asked for at every call, and by
	// several at once.
	Token(ctx context.Context) (string, error)

	// Logout forgets the sign-in here and ends it where it was made. revoked
	// says whether it was ended there; what is an error is a sign-in that is
	// still here. With nobody signed in it does nothing, and is no error.
	Logout(ctx context.Context) (revoked bool, err error)
}

var _ SignIn = (*authoidc.Terminal)(nil)

// Login is what an app's command line is signed in with, and what its commands
// are sent as.
//
// It asks the person nothing and tells them nothing. The commands that do --
// `login`, `logout`, `status`, by whatever names -- are the app's, or its
// identity store's, and are written over this: [Login.Source] is what is in
// force, [Login.KeepToken] keeps a token made elsewhere, [Login.UseSignIn]
// follows a sign-in that succeeded, and [Login.DropToken] forgets the kept
// token.
//
// # What a call is sent with
//
// The variable, then the kept token, then the sign-in. The variable is first
// because whoever set it for one command meant that command. Each of the first
// two is held to what [ParseToken] takes, and one that is there and is not a
// token is an error: it is not passed over for the next, which would be going
// on as somebody the command was not meant to be. The other two are
// not both to be there, since a token under a sign-in, or a sign-in under a
// token, is a person who believes they are somebody they are not. So
// [Login.KeepToken] ends the sign-in, and whoever signs a person in calls
// [Login.UseSignIn] once it is done.
type Login struct {
	// SignIn is how a person signs in to the app. Nil is an app with no such
	// way: its commands are sent with a token alone. A nil *authoidc.Terminal
	// put here is not nil, so leave the field out instead.
	SignIn SignIn

	// TokenFile is where [Login.KeepToken] keeps what it is given. Empty is a
	// command line that keeps none. See [DefaultTokenFile].
	TokenFile string

	// Env names the environment variable a token is read from ahead of
	// anything kept, `WIDGET_TOKEN` for an app named widget. Empty reads none,
	// and a variable that is blank is one that is not set.
	Env string
}

// DefaultTokenFile is `<user config dir>/<app>/token`, beside the login file
// [authoidc.DefaultLoginFile] names.
func DefaultTokenFile(app string) (string, error) {
	f, err := authoidc.DefaultLoginFile(app)
	if err != nil {
		return "", err
	}

	return filepath.Join(filepath.Dir(f), "token"), nil
}

// Source is which of a [Login]'s three a call is sent with.
type Source string

const (
	SourceNone   Source = ""        // no variable, no kept token, and no [Login.SignIn] to ask
	SourceEnv    Source = "env"     // the variable [Login.Env] names
	SourceToken  Source = "token"   // the token in [Login.TokenFile]
	SourceSignIn Source = "sign-in" // [Login.SignIn]
)

// Source is what a call would be sent with now.
//
// [SourceSignIn] is that neither of the other two is there, and not that
// somebody is signed in: the sign-in says that itself, and nobody is asked
// here. An error is a variable that holds what is not a token, or a kept token
// that is not one or cannot be read safely, which every call fails with too.
func (l *Login) Source() (Source, error) {
	v, _, err := l.held()
	return v, err
}

// held is [Login.Source], and the token when it is the variable's or the kept
// one.
func (l *Login) held() (from Source, token string, err error) {
	if v := l.env(); v != "" {
		v, err := ParseToken(v)
		if err != nil {
			// Not what is kept: whoever set it meant it. The value is not
			// said back, since it may be most of a token.
			return SourceNone, "", fmt.Errorf("%s: %w", l.Env, err)
		}
		return SourceEnv, v, nil
	}
	if l.TokenFile != "" {
		b, err := ReadSecretFile(l.TokenFile)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			// Not "not signed in": somebody is, and going on to the sign-in
			// would be going on as another.
			return SourceNone, "", fmt.Errorf("the kept token: %w; remove it and sign in again", err)
		default:
			if v := strings.TrimSpace(string(b)); v != "" {
				// A file edited by hand is no safer to send than one others
				// may read.
				if v, err = ParseToken(v); err != nil {
					return SourceNone, "", fmt.Errorf("the kept token: %w; remove it and sign in again", err)
				}
				return SourceToken, v, nil
			}
		}
	}
	if l.SignIn == nil {
		return SourceNone, "", nil
	}

	return SourceSignIn, "", nil
}

// env is the variable's value, trimmed; empty when there is none.
func (l *Login) env() string {
	if l.Env == "" {
		return ""
	}

	return strings.TrimSpace(os.Getenv(l.Env))
}

// Token is the bearer token to present: the variable's, the kept one, or the
// sign-in's, renewed as [SignIn] renews it. [authoidc.ErrNotSignedIn] when
// there is none of them, and the error [Login.Source] answers when the variable
// or the kept token is there and is not to be sent.
func (l *Login) Token(ctx context.Context) (string, error) {
	from, v, err := l.held()
	switch {
	case err != nil:
		return "", err
	case from == SourceNone:
		return "", authoidc.ErrNotSignedIn
	case from == SourceSignIn:
		return l.SignIn.Token(ctx)
	}

	return v, nil
}

// Credentials are [Login.Token] on every call, over transport security only,
// and fail as [authoidc.Terminal.Credentials] do.
func (l *Login) Credentials() credentials.PerRPCCredentials { return bearerOf(l.Token) }

type bearerOf func(ctx context.Context) (string, error)

func (f bearerOf) GetRequestMetadata(ctx context.Context, _ ...string) (map[string]string, error) {
	v, err := f(ctx)
	if err != nil {
		return nil, authoidc.CredentialsError(err)
	}

	return map[string]string{auth.Header: auth.BearerScheme + " " + v}, nil
}

func (bearerOf) RequireTransportSecurity() bool { return true }

// ParseToken is the token in s, which somebody pasted or piped in: the space
// around it is trimmed, and what is then not one word a header can carry is
// refused. The error does not quote it.
//
// [Login.KeepToken] does this itself. It is here for a command that asks the
// server who a token is before it keeps it.
func ParseToken(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", errors.New("the token is empty")
	}
	// A line of a file with more in it than the token, or `Bearer` before it,
	// is refused here rather than by each command after.
	if strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r >= 0x7f }) {
		return "", errors.New("what was given is not one token and nothing else")
	}

	return s, nil
}

// KeepToken keeps a token made elsewhere, such as an API key, for the commands
// after this one, and ends the sign-in it takes the place of.
//
// What [ParseToken] refuses is refused with nothing changed. Nobody is asked
// whether the token is good.
//
// The variable is still ahead of it: where [Login.Source] says [SourceEnv], the
// commands go on being sent with that.
func (l *Login) KeepToken(ctx context.Context, token string) error {
	if l.TokenFile == "" {
		return errors.New("this command line keeps no token")
	}
	token, err := ParseToken(token)
	if err != nil {
		return err
	}
	if err := WriteSecretFile(l.TokenFile, []byte(token+"\n")); err != nil {
		return fmt.Errorf("the token could not be kept: %w", err)
	}
	if l.SignIn == nil {
		return nil
	}

	// It is done though the command was interrupted: the token is kept
	// already. An issuer that did not take the revocation is no failure of
	// this; a sign-in that is still here is.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*authoidc.IssuerTimeout)
	defer cancel()
	if _, err := l.SignIn.Logout(ctx); err != nil {
		return fmt.Errorf("the token is kept, and the sign-in before it could not be removed: %w", err)
	}

	return nil
}

// DropToken forgets the kept token, and says whether there was one. The token
// is still good: it is whoever made it that ends it.
//
// It is half of signing out, [SignIn]'s Logout being the other. After a
// sign-in that succeeded it is [Login.UseSignIn] that does it.
func (l *Login) DropToken() (bool, error) {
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

// UseSignIn is what a command calls once its sign-in has succeeded: the kept
// token is forgotten, as [Login.DropToken] forgets it, so that the commands
// are sent as the person who just signed in and not with a token left from
// before.
//
// ahead says that the variable [Login.Env] names is set, and the commands go on
// being sent with it rather than with the sign-in: the person is to be told so.
// An error is a kept token that could not be removed, and is still what the
// commands are sent with.
func (l *Login) UseSignIn() (ahead bool, err error) {
	if _, err := l.DropToken(); err != nil {
		return false, err
	}

	return l.env() != "", nil
}
