package dbsqlite3wasm_test

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/lesomnus/sqlite3-wasm/driver"
	"github.com/stretchr/testify/require"

	_ "github.com/lesomnus/payday/config/dbsqlite3"
	"github.com/lesomnus/payday/config/dbsqlite3wasm"
)

// TestASandboxIsInMemoryUnlessItIsGivenADirectory: the page's one variable,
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
