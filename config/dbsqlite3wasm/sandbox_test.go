package dbsqlite3wasm_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/lesomnus/flob"
	"github.com/lesomnus/sqlite3-wasm/driver"
	"github.com/stretchr/testify/require"

	_ "github.com/lesomnus/payday/config/dbsqlite3"
	"github.com/lesomnus/payday/config/dbsqlite3wasm"
)

// TestASandboxIsInMemoryUnlessItIsGivenADirectory: payday's one variable,
// read the way the driver will read the DSN it becomes.
func TestASandboxIsInMemoryUnlessItIsGivenADirectory(t *testing.T) {
	x := require.New(t)

	// Unset is what a sandbox always was, byte for byte: a tab's own.
	dsn, err := dbsqlite3wasm.SandboxDsn("")
	x.NoError(err)
	x.Equal("file:/sandbox?vfs=memdb", dsn)

	cfg, err := driver.ParseDSN(dsn)
	x.NoError(err)
	x.True(cfg.Memory)

	// Set, a file under it in OPFS, by the VFS two workers can open in turn.
	for _, dir := range []string{"/payday-sandbox/payday/0123abcd", "/payday-sandbox/payday/0123abcd/"} {
		dsn, err = dbsqlite3wasm.SandboxDsn(dir)
		x.NoError(err)
		x.Equal("file:/payday-sandbox/payday/0123abcd/sandbox.db?vfs=opfs", dsn)

		cfg, err = driver.ParseDSN(dsn + "&_txlock=immediate&_time_integer_format=unix_nano")
		x.NoError(err)
		x.Equal("opfs", cfg.VFS)
		x.False(cfg.Memory)
	}

	// A directory a URI cannot name is refused rather than opened somewhere
	// else.
	_, err = dbsqlite3wasm.SandboxDsn("/payday-sandbox/a?b")
	x.ErrorContains(err, dbsqlite3wasm.SandboxDir)
}

// TestEmptyIsATableless: what decides whether a sandbox's server seeds.
func TestEmptyIsATableless(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()

	db, err := sql.Open("sqlite3", "file:"+filepath.Join(t.TempDir(), "x.db"))
	x.NoError(err)
	defer db.Close()

	empty, err := dbsqlite3wasm.Empty(ctx, db)
	x.NoError(err)
	x.True(empty)

	_, err = db.ExecContext(ctx, "CREATE TABLE tenant (id integer)")
	x.NoError(err)

	empty, err = dbsqlite3wasm.Empty(ctx, db)
	x.NoError(err)
	x.False(empty)
}

// TestASandboxKeepsItsFilesInTheGenerationsDirectory: the files go under the
// directory the page removes on a reset, beside the database and not in it.
// That the page takes that directory with everything in it is the browser
// test's; this is the name.
func TestASandboxKeepsItsFilesInTheGenerationsDirectory(t *testing.T) {
	x := require.New(t)

	for _, dir := range []string{"/payday-sandbox/payday/0123abcd", "/payday-sandbox/payday/0123abcd/"} {
		x.Equal("/payday-sandbox/payday/0123abcd/files", dbsqlite3wasm.FilesDirOf(dir))
	}

	// In memory without one, here as in a browser.
	s, err := dbsqlite3wasm.SandboxFiles(t.Context(), "")
	x.NoError(err)
	x.IsType(&flob.MemStores{}, s)

	// With one, only a browser has it, and off js/wasm that is said rather
	// than answered with memory, which would be files a kept row outlives.
	_, err = dbsqlite3wasm.SandboxFiles(t.Context(), "/payday-sandbox/payday/0123abcd")
	x.ErrorContains(err, dbsqlite3wasm.SandboxDir)
}

// TestTakingTheFilesWaitsForTheLastServerToLetGo: the store's directory is
// one opener's at a time, and the opener before is usually a worker the page
// has just terminated, whose hold the browser lets go of a moment later.
// What is held is tried again, for a bound; nothing else is.
func TestTakingTheFilesWaitsForTheLastServerToLetGo(t *testing.T) {
	held := errors.New("held")
	const first, most, within = time.Millisecond, 4 * time.Millisecond, 100 * time.Millisecond

	t.Run("held a moment", func(t *testing.T) {
		x := require.New(t)

		n := 0
		v, err := dbsqlite3wasm.Take(t.Context(), "files", held, first, most, within, func(context.Context) (int, error) {
			n++
			if n < 4 {
				return 0, fmt.Errorf("opfs: %w", held)
			}
			return 7, nil
		})
		x.NoError(err)
		x.Equal(7, v)
		x.Equal(4, n)
	})

	t.Run("held throughout", func(t *testing.T) {
		x := require.New(t)

		n := 0
		start := time.Now()
		_, err := dbsqlite3wasm.Take(t.Context(), "files", held, first, most, within, func(context.Context) (int, error) {
			n++
			return 0, held
		})
		x.ErrorIs(err, held)
		x.ErrorContains(err, "still held by another server")
		x.GreaterOrEqual(time.Since(start), within)
		x.Less(time.Since(start), 10*within)
		x.Greater(n, 3)
	})

	t.Run("anything else", func(t *testing.T) {
		x := require.New(t)

		other := errors.New("quota")
		n := 0
		_, err := dbsqlite3wasm.Take(t.Context(), "files", held, first, most, within, func(context.Context) (int, error) {
			n++
			return 0, other
		})
		x.ErrorIs(err, other)
		x.Equal(1, n)
	})
}
