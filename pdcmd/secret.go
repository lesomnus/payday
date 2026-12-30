package pdcmd

import "github.com/lesomnus/payday/internal/secretfile"

// WriteSecretFile keeps a credential in the file at path, for the commands after
// this one: a token, or a session the app's own sign-in answered.
//
// The file is 0600 and written whole or not at all, so that a command stopped
// half way, or two that write at once, leave what was there or what one of them
// wrote. A directory that is not there is made, 0700; one that is there keeps
// its mode.
//
// [NewCmdLogin] needs none of this from an app: it keeps what it signs in with
// itself, whether an issuer's login or a token it was given.
func WriteSecretFile(path string, b []byte) error { return secretfile.Write(path, b) }

// ReadSecretFile is what [WriteSecretFile] kept, and an [io/fs.ErrNotExist] when
// nothing was.
//
// A file others may read is refused rather than used, and so is a link or
// anything else that is not a regular file, and one over 1 MiB.
func ReadSecretFile(path string) ([]byte, error) { return secretfile.Read(path) }
