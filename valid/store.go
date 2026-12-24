package valid

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/protobuf-orm/ent/dialect"

	"github.com/lesomnus/payday/version"
)

// ErrNewerStore is a store whose format is higher than this build knows.
var ErrNewerStore = errors.New("a newer payday wrote this store")

// ErrOtherApp is a store that says it belongs to another app.
var ErrOtherApp = errors.New("this store is another app's")

// ErrNotMigrated is a store this payday has not migrated: one that says
// nothing of itself, or whose format is lower than this build's.
var ErrNotMigrated = errors.New("this store is not migrated to this build's payday")

// marks is the table of payday's `StoreMark`, as ent names it.
const marks = "storemark"

// markId is the key of the one row of it: an identifier of its domain, 253,
// that no minter makes, since its time is the epoch. The same in every store,
// which is what keeps the row one -- two processes that migrate a new store at
// once insert the same key.
const markId = "00000000-0000-8000-80fd-000000000001"

// steps are what moves a store from one format to the next, by the format it
// moves from: `steps[1]` makes a store of format 1 one of format 2.
//
// Whoever raises `version.Store` adds the one from the number before here, and
// `TestEachFormatHasTheStepThatLeavesIt` refuses the raise without it. An
// entry stays for as long as a store of its number may be upgraded.
var steps = map[int]step{}

// step rewrites what a store holds from one format into the next.
//
// It runs once for a store, after the migration, so every table is in this
// build's shape, and in the transaction that writes the new format: it is done
// and said, or neither, on both databases. It writes with `tx` and nothing
// else. `d` is the dialect, by ent's name for it.
type step func(ctx context.Context, tx *sql.Tx, d string) error

// Migrate runs `do`, an app's migration, on a store that is this app's to
// migrate, and writes on the store that this payday migrated it.
//
// `app` is the app's `pd.App`. `do` is all of what the app does to bring the
// tables into shape: the renames, [Indexes], [Columns] and `Create`, or the
// `Apply` of its migration files. The order around it is why it is handed over
// rather than called beside this:
//
//   - Before it, a store that says a higher format than this build knows is
//     refused with [ErrNewerStore], and one that says another app with
//     [ErrOtherApp], so neither has a table added to it. One that says nothing
//     is a new store, or one no payday has marked, and goes on.
//   - After it, once the row's table is there, one transaction writes the row:
//     the first time, with this build's format; from then on, the payday and
//     when. On a store of a lower format it runs the step that leaves each
//     format in between, in order, and then writes this build's.
//
// # Two processes at once
//
// On PostgreSQL one lock is held from before the row is read until after it is
// written, so of two processes that start together and both migrate, the second
// waits, for as long as `ctx` lets it, and finds everything done. The lock is a
// session's: it does not hold through a pooler in transaction mode, and a
// `do` that calls Migrate again on the same database waits for itself.
//
// SQLite is not locked. Its one lock is the whole database's, and `do`, which
// writes on connections of its own, would wait for whoever held it. Of two
// processes that migrate one new file at the same moment, one usually fails:
// `Create` looks before its transaction and finds, inside it, a table the other
// has made since. What it began is rolled back, the other's migration stands,
// and started again it finds everything done. A file is one process's to
// migrate, so that is a limit and not a thing to build a lock for.
//
// A step that fails leaves the format as it was and the tables in this build's
// shape, and the next migration runs the steps again.
//
// On anything but PostgreSQL and SQLite it runs `do` and nothing else.
func Migrate(ctx context.Context, db *sql.DB, d string, app string, do func(ctx context.Context) error) error {
	return migrate(ctx, db, d, app, version.Store, steps, do)
}

func migrate(ctx context.Context, db *sql.DB, d string, app string, format int, steps map[int]step, do func(ctx context.Context) error) error {
	if d != dialect.Postgres && d != dialect.SQLite {
		return do(ctx)
	}

	if d == dialect.Postgres {
		unlock, err := lock(ctx, db)
		if err != nil {
			return err
		}
		defer unlock()
	}

	v, err := readMark(ctx, db, d)
	if err != nil {
		return err
	}
	if v != nil {
		if err := v.refuse(app, format); err != nil {
			return err
		}
	}

	if err := do(ctx); err != nil {
		return err
	}

	ok, err := marked(ctx, db, d)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("the migration made no table `%s`, where a store says which payday migrated it: generate the app again "+
			"with this payday (go tool pd gen), and where it migrates with files, plan the one that makes the table", marks)
	}

	if err := writeMark(ctx, db, d, app, format, steps); err != nil {
		return fmt.Errorf("mark the store as migrated: %w", err)
	}

	return nil
}

// Store refuses to serve `db` when what it says of itself is not this build's:
// with [ErrNewerStore] when a newer payday wrote it, with [ErrOtherApp] when it
// is another app's, and with [ErrNotMigrated] when its format is lower than
// this build's or it says nothing at all.
//
// `app` is the app's `pd.App`. It is asked by a server that does not migrate
// ([Ready] asks it with the rest), and before `entschema.Check`: of another app's database, the shape check
// says that every table of this app's is missing, which is true and not what
// is wrong. It writes nothing.
//
// On anything but PostgreSQL and SQLite it answers nil.
func Store(ctx context.Context, db *sql.DB, d string, app string) error {
	return store(ctx, db, d, app, version.Store)
}

func store(ctx context.Context, db *sql.DB, d string, app string, format int) error {
	if d != dialect.Postgres && d != dialect.SQLite {
		return nil
	}

	v, err := readMark(ctx, db, d)
	if err != nil {
		return err
	}
	if v == nil {
		return fmt.Errorf("%w: nothing in it says which payday wrote it (no row in `%s`). %s", ErrNotMigrated, marks, migrateFirst)
	}
	if err := v.refuse(app, format); err != nil {
		return err
	}
	if v.format < format {
		return fmt.Errorf("%w: its format is %d, and this build's (payday %s) is %d. %s", ErrNotMigrated, v.format, payday(), format, migrateFirst)
	}

	return nil
}

// migrateFirst is what an operator does about [ErrNotMigrated].
const migrateFirst = "Migrate it before serving: `init` on a new store, `serve` with `db.migrate: true`, or the app's own command that migrates (`migrate`, where `pd new` wrote it)"

// mark is what a store says of itself, less when.
type mark struct {
	format int
	app    string
	payday string
}

// refuse is what neither a migration nor a server goes past.
//
// The app first: another app's format is no number of this one's to compare.
func (v *mark) refuse(app string, format int) error {
	if v.app != app {
		return fmt.Errorf("%w: it says it is %q's, and this app is %q. Look at which database `db.dsn` names", ErrOtherApp, v.app, app)
	}
	if v.format > format {
		return fmt.Errorf("%w: its format is %d, last migrated by payday %s, and this build (payday %s) knows none past %d. "+
			"Run a build with that payday or a later one", ErrNewerStore, v.format, v.payday, payday(), format)
	}

	return nil
}

// payday is the payday this binary links, and "(devel)" where that cannot be
// said, as `pd gen` writes it.
func payday() string {
	if v, ok := version.Of(version.Module); ok {
		return v
	}

	return "(devel)"
}

// readMark is what `db` says of itself, and nil when it says nothing: it has
// no table of marks, or no row in it.
func readMark(ctx context.Context, db *sql.DB, d string) (*mark, error) {
	ok, err := marked(ctx, db, d)
	if err != nil || !ok {
		return nil, err
	}

	v := &mark{}
	switch err := db.QueryRowContext(ctx, bound(d, `SELECT format, app, payday FROM `+marks+` WHERE id = ?`), markId).
		Scan(&v.format, &v.app, &v.payday); {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("read which payday wrote the store: %w", err)
	}

	return v, nil
}

// marked says `db` has the table of marks, in the schema the migration works
// in.
func marked(ctx context.Context, db *sql.DB, d string) (bool, error) {
	q := `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?`
	if d == dialect.Postgres {
		q = `SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = current_schema() AND c.relkind IN ('r', 'p') AND c.relname = ?`
	}

	n := 0
	if err := db.QueryRowContext(ctx, bound(d, q), marks).Scan(&n); err != nil {
		return false, fmt.Errorf("look for the table that says which payday wrote the store: %w", err)
	}

	return n > 0, nil
}

// writeMark writes the row, and runs the steps to it.
//
// The first statement is a write, whichever it turns out to be: it takes the
// lock -- of the key on PostgreSQL, of the database on SQLite -- that makes a
// second process wait, and what the second reads after is what the first
// committed.
func writeMark(ctx context.Context, db *sql.DB, d string, app string, format int, steps map[int]step) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// As every time payday writes is: UTC, and cut to what PostgreSQL keeps.
	now := time.Now().UTC().Truncate(time.Microsecond)

	r, err := tx.ExecContext(ctx, bound(d, `INSERT INTO `+marks+` (id, format, app, payday, date_migrated, date_created)
		VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT (id) DO NOTHING`), markId, format, app, payday(), now, now)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n == 1 {
		return tx.Commit()
	}

	// The row was there. What it says is asked again, under the lock: another
	// process may have migrated the store since.
	v := &mark{}
	if err := tx.QueryRowContext(ctx, bound(d, `UPDATE `+marks+` SET date_migrated = ? WHERE id = ? RETURNING format, app, payday`), now, markId).
		Scan(&v.format, &v.app, &v.payday); err != nil {
		return err
	}
	if err := v.refuse(app, format); err != nil {
		return err
	}

	for at := v.format; at < format; at++ {
		f, ok := steps[at]
		if !ok {
			return fmt.Errorf("this payday has no step that moves a store from format %d to %d", at, at+1)
		}
		if err := f(ctx, tx, d); err != nil {
			return fmt.Errorf("move the store from format %d to %d: %w", at, at+1, err)
		}
	}

	if _, err := tx.ExecContext(ctx, bound(d, `UPDATE `+marks+` SET format = ?, payday = ? WHERE id = ?`), format, payday(), markId); err != nil {
		return err
	}

	return tx.Commit()
}

// bound is `q` with its `?` as `d` takes them: numbered, on PostgreSQL.
func bound(d string, q string) string {
	if d != dialect.Postgres {
		return q
	}

	b := &strings.Builder{}
	n := 0
	for _, c := range q {
		if c != '?' {
			b.WriteRune(c)
			continue
		}
		n++
		fmt.Fprintf(b, "$%d", n)
	}

	return b.String()
}
