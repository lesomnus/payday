package pdcmd_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/pdcmd"
)

func TestASecretFileIsItsOwners(t *testing.T) {
	x := require.New(t)
	dir := t.TempDir()
	x.NoError(os.Chmod(dir, 0o755))
	p := filepath.Join(dir, "widget", "token")

	_, err := pdcmd.ReadSecretFile(p)
	x.ErrorIs(err, fs.ErrNotExist)

	mode := func(p string) os.FileMode {
		st, err := os.Lstat(p)
		x.NoError(err)

		return st.Mode()
	}

	x.NoError(pdcmd.WriteSecretFile(p, []byte("one")))
	x.Equal(os.FileMode(0o600), mode(p))
	x.Equal(os.FileMode(0o700), mode(filepath.Dir(p)).Perm())
	b, err := pdcmd.ReadSecretFile(p)
	x.NoError(err)
	x.Equal("one", string(b))

	// Opened to others since, it is refused, and is the owner's again once
	// written.
	x.NoError(os.Chmod(p, 0o640))
	_, err = pdcmd.ReadSecretFile(p)
	x.ErrorContains(err, "may be read by others")
	x.NoError(pdcmd.WriteSecretFile(p, []byte("two")))
	x.Equal(os.FileMode(0o600), mode(p))

	// A link is not followed, either way.
	to := filepath.Join(dir, "to")
	x.NoError(os.Rename(p, to))
	x.NoError(os.Symlink(to, p))
	_, err = pdcmd.ReadSecretFile(p)
	x.Error(err)
	x.NoError(pdcmd.WriteSecretFile(p, []byte("three")))
	x.True(mode(p).IsRegular())
	b, err = os.ReadFile(to)
	x.NoError(err)
	x.Equal("two", string(b))

	x.NoError(pdcmd.WriteSecretFile(p, make([]byte, 1<<20+1)))
	_, err = pdcmd.ReadSecretFile(p)
	x.ErrorContains(err, "over 1 MiB")

	// Nothing is left beside it, by a write that failed either; and a
	// directory that was there keeps its mode.
	x.NoError(os.Mkdir(filepath.Join(dir, "taken"), 0o755))
	x.Error(pdcmd.WriteSecretFile(filepath.Join(dir, "taken"), []byte("four")))
	es, err := os.ReadDir(dir)
	x.NoError(err)
	x.Len(es, 3)
	x.Equal(os.FileMode(0o755), mode(dir).Perm())
}
