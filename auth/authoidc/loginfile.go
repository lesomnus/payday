package authoidc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/gofrs/flock"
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
	l := flock.New(f.path+".lock", flock.SetPermissions(0o600))
	ok, err := l.TryLockContext(ctx, 50*time.Millisecond)
	if err != nil {
		return nil, fmt.Errorf("authoidc: the login file's lock: %w", err)
	}
	if !ok {
		return nil, fmt.Errorf("authoidc: the login file's lock: %w", ctx.Err())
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

// read is the login in the file, or [ErrNotSignedIn].
//
// A file others can read is not read: it is a login somebody else may hold a
// copy of, and the person who signs in again gets one nobody else has. Nor is
// anything but a regular file -- a link at the path is somebody's choice of
// what this reads. The file is opened once, and what is checked is the file
// opened, not a second look at the path, which could be another file by then.
func (f loginFile) read() (login, error) {
	fd, err := os.OpenFile(f.path, os.O_RDONLY|oNoFollow, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return login{}, ErrNotSignedIn
	}
	if err != nil {
		return login{}, fmt.Errorf("authoidc: the login file %s: %w", f.path, err)
	}
	defer fd.Close()

	st, err := fd.Stat()
	if err != nil {
		return login{}, fmt.Errorf("authoidc: the login file: %w", err)
	}
	if !st.Mode().IsRegular() {
		return login{}, fmt.Errorf("authoidc: the login file %s is not a file; remove it and sign in again", f.path)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm()&0o077 != 0 {
		return login{}, fmt.Errorf("authoidc: the login file %s may be read by others than you; remove it and sign in again", f.path)
	}
	b, err := io.ReadAll(io.LimitReader(fd, loginFileLimit+1))
	if err != nil {
		return login{}, fmt.Errorf("authoidc: the login file: %w", err)
	}
	var v login
	if len(b) > loginFileLimit || json.Unmarshal(b, &v) != nil {
		// Not the error's text: it may quote what it could not read.
		return login{}, fmt.Errorf("authoidc: the login file %s does not read; sign in again", f.path)
	}

	return v, nil
}

// loginFileLimit is more than any login: three tokens of a few KiB each.
const loginFileLimit = 1 << 20

func (f loginFile) write(v login) error {
	if err := f.dir(); err != nil {
		return err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(f.path), filepath.Base(f.path)+".*")
	if err != nil {
		return fmt.Errorf("authoidc: the login file: %w", err)
	}
	done := false
	defer func() {
		if !done {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	// CreateTemp makes it 0600 already; said, so that it does not rest on that.
	if err := tmp.Chmod(0o600); err != nil && runtime.GOOS != "windows" {
		return fmt.Errorf("authoidc: the login file: %w", err)
	}
	if _, err := tmp.Write(b); err != nil {
		return fmt.Errorf("authoidc: the login file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("authoidc: the login file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("authoidc: the login file: %w", err)
	}
	if err := os.Rename(tmp.Name(), f.path); err != nil {
		return fmt.Errorf("authoidc: the login file: %w", err)
	}
	done = true
	if d, err := os.Open(filepath.Dir(f.path)); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}

	return nil
}

func (f loginFile) remove() error {
	if err := os.Remove(f.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("authoidc: the login file: %w", err)
	}

	return nil
}
