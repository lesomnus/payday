package dbsqlite3wasm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/lesomnus/otx/log"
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

// SandboxFilesDir is the directory under [SandboxDir] a kept sandbox keeps its
// files in: flob's OPFS store, beside the database rather than in it.
//
// Under the generation's directory and nowhere else, because that directory
// is what a reset takes: the page removes the whole of it, so a row and its
// bytes are kept, reset and removed together, and a kept row never outlives
// its file -- which is what keeping the files in the database bought, without
// every upload written a chunk a statement into a SQLite that runs on one JS
// thread, between the page's calls. A directory of its own and not the
// generation's itself, because the store sweeps what it finds under its root
// as it opens: it leaves SQLite's `sandbox.db` and `sandbox.db-journal`
// alone, as names not of its layout, but whether a name a later SQLite adds
// is one of flob's (`LOCK`, `data`, `blob`, `refs`) is not a question anybody
// should have to ask.
const SandboxFilesDir = "files"

// sandboxFiles is the directory of a kept sandbox's files: see
// [SandboxFilesDir].
func sandboxFiles(dir string) string {
	return strings.TrimSuffix(dir, "/") + "/" + SandboxFilesDir
}

// Patience in taking the files' directory, which another server can hold: see
// [SandboxFiles]. The first wait is about what Chromium took to release a
// terminated worker's hold, and the bound is well past it -- what still holds
// it after that is a server that is running, and waiting longer for one is a
// page that shows nothing and says nothing.
const (
	takeFirst  = 5 * time.Millisecond
	takeMost   = 200 * time.Millisecond
	takeWithin = 2 * time.Second
)

// take is what `open` answers, tried again for a moment while what it says is
// `held`: up to `within` after the first attempt, waiting `first`, then twice
// as long each time since, up to `most`.
//
// Here and not in the store, because only the sandbox knows that the holder
// it waits for is a worker the page has just ended. `config`'s patience with
// a database coming up is the same shape and not the same thing: that waits
// for a server to start, this for one to stop.
func take[T any](ctx context.Context, what string, held error, first, most, within time.Duration, open func(context.Context) (T, error)) (T, error) {
	l := log.From(ctx)

	start := time.Now()
	wait := first
	for n := 1; ; n++ {
		v, err := open(ctx)
		if err == nil {
			if n > 1 {
				l.InfoContext(ctx, what+": taken",
					slog.Int("attempts", n), slog.Duration("after", time.Since(start)))
			}
			return v, nil
		}
		if !errors.Is(err, held) || ctx.Err() != nil {
			return v, err
		}

		after := time.Since(start)
		left := within - after
		if left <= 0 {
			return v, fmt.Errorf("%s: still held by another server after %s and %d attempts: %w", what, after.Round(time.Millisecond), n, err)
		}

		t := time.NewTimer(min(wait, left))
		select {
		case <-ctx.Done():
			t.Stop()
			return v, ctx.Err()
		case <-t.C:
		}
		wait = min(2*wait, most)
	}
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
