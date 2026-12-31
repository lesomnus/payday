package authoidc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/gofrs/flock"

	"github.com/lesomnus/payday/internal/secretfile"
)

// login is what the login file holds: the issuer's answer, and whom it is
// from, so that a file written for another issuer or client is no login for
// this one.
type login struct {
	Issuer       string    `json:"issuer"`
	ClientId     string    `json:"client_id"`
	AccessToken  string    `json:"access_token"`
	TokenType    string    `json:"token_type,omitempty"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	IdToken      string    `json:"id_token,omitempty"`
	Expiry       time.Time `json:"expiry,omitzero"`

	// Device is the [pending] request this login came of, and stays through
	// renewals: it is how a command that finds the request gone knows whether
	// another one finished it or it was turned away.
	Device string `json:"device,omitempty"`
}

// ErrNotSignedIn is a terminal with no login, or one whose login ended: the
// file is not there, is for another issuer, or the issuer would not renew it.
var ErrNotSignedIn = errors.New("authoidc: not signed in; sign in again")

// loginFile is the file a terminal's login is kept in, and the lock beside it.
//
// # What it is held to
//
// The file is 0600 in a directory of its own that is 0700: it holds a refresh
// token, which is the person for as long as the issuer lets it be renewed.
// Both are set on every write rather than only when made, since a file or a
// directory that was there already keeps whatever mode it had.
//
// It is written whole or not at all: into a file beside it, synced, and
// renamed over it. A command that is stopped half way through a write, or two
// that write at once, leave the old login or the new one and never half of
// each.
//
// # The lock
//
// A refresh token is spent when it is used, and an issuer that sees one used
// twice ends every token of the sign-in -- which is two commands run at once,
// each finding the access token stale and each renewing it with the token in
// the file. So renewing is done holding `<file>.lock`, an advisory lock on a
// file of its own, and starts by reading the file again: the command that
// waited finds what the first one wrote, and renews nothing.
type loginFile struct {
	path string
}

func (f loginFile) lock(ctx context.Context) (func(), error) {
	if err := f.dir(); err != nil {
		return nil, err
	}
	l := f.flock()
	ok, err := l.TryLockContext(ctx, lockRetry)
	if err != nil {
		return nil, fmt.Errorf("authoidc: the login file's lock: %w", err)
	}
	if !ok {
		return nil, fmt.Errorf("authoidc: the login file's lock: %w", ctx.Err())
	}

	return func() { _ = l.Unlock() }, nil
}

// lockRetry is how long one who finds the lock held waits to try it again.
const lockRetry = 50 * time.Millisecond

func (f loginFile) flock() *flock.Flock {
	return flock.New(f.path+".lock", flock.SetPermissions(0o600))
}

// tryLock is lock without the wait: nil and no error when another holds it.
func (f loginFile) tryLock() (func(), error) {
	if err := f.dir(); err != nil {
		return nil, err
	}
	l := f.flock()
	ok, err := l.TryLock()
	if err != nil {
		return nil, fmt.Errorf("authoidc: the login file's lock: %w", err)
	}
	if !ok {
		return nil, nil
	}

	return func() { _ = l.Unlock() }, nil
}

func (f loginFile) dir() error {
	d := filepath.Dir(f.path)
	if err := os.MkdirAll(d, 0o700); err != nil {
		return fmt.Errorf("authoidc: the login file's directory: %w", err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(d, 0o700); err != nil {
			return fmt.Errorf("authoidc: the login file's directory: %w", err)
		}
	}

	return nil
}

// writable tries the same directory a write will use before a browser is
// opened. Leave the login and lock alone while the person signs in.
func (f loginFile) writable() error {
	if err := f.dir(); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(f.path), filepath.Base(f.path)+".*")
	if err == nil {
		err = errors.Join(tmp.Close(), os.Remove(tmp.Name()))
	}
	if err != nil {
		return fmt.Errorf("authoidc: the login file's directory: %w", err)
	}
	return nil
}

// read is the login in the file, or [ErrNotSignedIn]. A file others can read,
// or one that is not a regular file, is refused; see [secretfile.Read].
func (f loginFile) read() (login, error) {
	b, err := secretfile.Read(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		return login{}, ErrNotSignedIn
	}
	if err != nil {
		return login{}, fmt.Errorf("authoidc: the login file: %w; remove it and sign in again", err)
	}
	var v login
	if json.Unmarshal(b, &v) != nil {
		// Not the error's text: it may quote what it could not read.
		return login{}, fmt.Errorf("authoidc: the login file %s does not read; sign in again", f.path)
	}

	return v, nil
}

func (f loginFile) write(v login) error {
	if err := f.dir(); err != nil {
		return err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := secretfile.Write(f.path, b); err != nil {
		return fmt.Errorf("authoidc: the login file: %w", err)
	}

	return nil
}

func (f loginFile) remove() error {
	if err := os.Remove(f.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("authoidc: the login file: %w", err)
	}

	return nil
}
