// Package secretfile keeps a secret in a file of the person who runs the
// command: what `authoidc` keeps a login with, and `pdcmd` exports.
package secretfile

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
)

// Limit is the most [Read] reads: more than any credential.
const Limit = 1 << 20

// Write puts b in the file at path, readable by its owner alone, whole or not
// at all: into a file beside it, synced, and renamed over it. So a mode or a
// link that was at the path is gone with what was there.
//
// A directory that is not there is made, 0700. One that is there keeps its
// mode: it may hold more than this file.
func Write(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*")
	if err != nil {
		return err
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
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	done = true
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}

	return nil
}

// Read is what the file at path holds. One that is not there is an
// [io/fs.ErrNotExist].
//
// A file others can read is refused: it is a secret somebody else may hold a
// copy of. So is anything but a regular file; a link at the path is somebody's
// choice of what this reads. The file is opened once, and what is checked is
// the file opened, not a second look at the path, which could be another file
// by then.
func Read(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|oNoFollow, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a file", path)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s may be read by others than you", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, Limit+1))
	if err != nil {
		return nil, err
	}
	if len(b) > Limit {
		return nil, fmt.Errorf("%s is over 1 MiB, which no secret is", path)
	}

	return b, nil
}
