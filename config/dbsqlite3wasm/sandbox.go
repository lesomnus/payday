package dbsqlite3wasm

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// SandboxDir is the environment variable payday sets when the page starts
// its sandbox's server (payday#437): the one variable payday itself hands a
// server, and the one every server honours.
//
// It is not all a server may be started with. A page hands its server values
// of its own beside it (`start({ env })` in `@lesomnus/payday/sandbox`) --
// callers, seed rows, policy, whatever that server takes at start -- and
// those are between the page and its server. Names starting with
// `PAYDAY_SANDBOX_` are payday's: `start` refuses a page's `env` that sets
// one, and lays payday's own over the page's in any case: a page that set
// this one would point two generations at one database, and a name payday
// adds later must not be one a page is already using for something else.
//
// Absent or empty, the server keeps everything in memory: a fresh database
// at every start, which is a sandbox per tab. Set, it is a directory in the
// origin's private file system (OPFS), and the server keeps its database
// under it and seeds that database only while it is empty -- which is what a
// sandbox the tabs share and a reload does not lose needs.
//
// The page owns the directory -- payday's half of it, not the page's own
// code: it names one per generation of data, and a reset or a module built
// from another schema is a new directory rather than a database somebody has
// to clear. The server owns what is inside it. So a server that is not this
// one -- Paydirt, the same server in Rust -- reads the same variable for its
// database, whatever else its page hands it.
const SandboxDir = "PAYDAY_SANDBOX_DIR"

// SandboxDsn is the database of a sandbox: in memory for an empty dir, and
// otherwise one file under dir, in OPFS.
//
// In memory it is exactly what a sandbox always was. The leading slash is
// load-bearing: `file:sandbox` is a *relative* name to the memdb VFS, and a
// relative name is resolved per connection, so the second connection in the
// pool opens an empty database of its own -- and the first thing it is asked
// is the read that resolves the caller, which the page then refuses with
// `could not say who is calling`.
//
// Kept, it is `vfs=opfs` and not `opfs-sahpool`. The tab that runs the server
// changes, and the worker the last one started can still be alive when the
// next opens the file: `opfs` lets two workers open one file in turn, and
// `opfs-sahpool` holds its handles for as long as its worker lives, so the
// second is refused at once. `opfs` needs cross-origin isolation, which a
// sandbox needs anyway for its `SharedArrayBuffer`.
//
// A dir with `?` or `#` in it is refused rather than escaped: the driver
// reads everything after a `?` as parameters, and a page that named such a
// directory and found its database somewhere else would have no way to tell.
func SandboxDsn(dir string) (string, error) {
	if dir == "" {
		return "file:/sandbox?vfs=memdb", nil
	}
	if strings.ContainsAny(dir, "?#") {
		return "", fmt.Errorf("%s=%q: a directory with ? or # in it is not one a SQLite URI can name", SandboxDir, dir)
	}

	return "file:" + strings.TrimSuffix(dir, "/") + "/sandbox.db?vfs=opfs", nil
}

// Empty reports whether db has no table in it yet: whether a sandbox's server
// is the first on this database, and so has the schema and the first rows to
// put into it.
//
// Asked once, before either is made, and the answer used for both. A database
// with the schema and none of the rows is not a state this has to read: the
// page starts a new generation -- a new, empty directory -- over a database no
// server ever came up on, which is what a tab closed in the middle of seeding
// leaves.
func Empty(ctx context.Context, db *sql.DB) (bool, error) {
	var n int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type = 'table'").Scan(&n); err != nil {
		return false, fmt.Errorf("ask whether the sandbox's database is empty: %w", err)
	}

	return n == 0, nil
}
