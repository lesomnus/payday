package valid_test

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/protobuf-orm/ent/dialect"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/valid"
	"github.com/lesomnus/payday/version"
)

// marking is an app's migration, as far as the store's mark goes: the table,
// as ent makes it on each database, and one of the app's own with a row an
// earlier format wrote. As often as it runs.
func marking(t *testing.T, db *sql.DB, d string) func(ctx context.Context) error {
	t.Helper()

	id, at := "uuid", "datetime"
	if d == dialect.Postgres {
		at = "timestamptz"
	}

	return func(ctx context.Context) error {
		for _, q := range []string{
			`CREATE TABLE IF NOT EXISTS storemark (id ` + id + ` NOT NULL PRIMARY KEY, format bigint NOT NULL, app text NOT NULL,
				payday text NOT NULL, date_migrated ` + at + ` NULL, date_created ` + at + ` NULL)`,
			`CREATE TABLE IF NOT EXISTS robot (size bigint NOT NULL)`,
		} {
			if _, err := db.ExecContext(ctx, q); err != nil {
				return err
			}
		}

		return nil
	}
}

// says is the one row a store says of itself.
type says struct {
	format            int
	app, payday       string
	migrated, created time.Time
}

func said(t *testing.T, db *sql.DB) says {
	t.Helper()
	x := require.New(t)

	n := 0
	x.NoError(db.QueryRowContext(t.Context(), `SELECT count(*) FROM storemark`).Scan(&n))
	x.Equal(1, n, "one row to a store")

	v := says{}
	x.NoError(db.QueryRowContext(t.Context(), `SELECT format, app, payday, date_migrated, date_created FROM storemark`).
		Scan(&v.format, &v.app, &v.payday, &v.migrated, &v.created))

	return v
}

func sizeOf(t *testing.T, db *sql.DB) int {
	t.Helper()

	n := 0
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT size FROM robot`).Scan(&n))

	return n
}

// TestAMigrationMarksTheStore: a new store says, once it is migrated, which
// app it is, this payday's format, which payday and when; and migrated again,
// the payday and when move, and nothing else does.
func TestAMigrationMarksTheStore(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	db, d := open(t)

	x.NoError(valid.Migrate(ctx, db, d, "fleet", marking(t, db, d)))
	first := said(t, db)
	x.Equal(version.Store, first.format)
	x.Equal("fleet", first.app)
	x.Equal("(devel)", first.payday, "payday's own test links no released payday")
	x.WithinDuration(time.Now(), first.created, time.Minute)
	x.True(first.created.Equal(first.migrated))
	x.NoError(valid.Store(ctx, db, d, "fleet"))

	// As an earlier payday of the same format left it.
	exec(t, db, `UPDATE storemark SET payday = 'v0.2.0'`)
	time.Sleep(time.Millisecond)

	x.NoError(valid.Migrate(ctx, db, d, "fleet", marking(t, db, d)))
	again := said(t, db)
	x.Equal("(devel)", again.payday)
	x.True(again.migrated.After(first.migrated))
	x.True(again.created.Equal(first.created), "when it was first marked stays")
	x.Equal(first.format, again.format)
	x.Equal(first.app, again.app)
}

// TestAStoreOfALowerFormatIsMovedOnce: the steps from its number to this
// build's run in order, each once, and the store says the new number; served
// before that, it is refused; and migrated again, no step runs.
func TestAStoreOfALowerFormatIsMovedOnce(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	db, d := open(t)

	x.NoError(valid.MigrateAt(ctx, db, d, "fleet", 1, nil, marking(t, db, d)))
	exec(t, db, `INSERT INTO robot (size) VALUES (5)`)

	ran := []int{}
	steps := map[int]valid.Step{
		1: func(ctx context.Context, tx *sql.Tx, _ string) error {
			ran = append(ran, 1)
			_, err := tx.ExecContext(ctx, `UPDATE robot SET size = size * 10`)
			return err
		},
		2: func(ctx context.Context, tx *sql.Tx, _ string) error {
			ran = append(ran, 2)
			_, err := tx.ExecContext(ctx, `UPDATE robot SET size = size + 1`)
			return err
		},
	}

	err := valid.StoreAt(ctx, db, d, "fleet", 3)
	x.ErrorIs(err, valid.ErrNotMigrated)
	x.ErrorContains(err, "its format is 1, and this build's (payday (devel)) is 3")
	x.ErrorContains(err, "`db.migrate: true`")
	t.Log(err)

	x.NoError(valid.MigrateAt(ctx, db, d, "fleet", 3, steps, marking(t, db, d)))
	x.Equal([]int{1, 2}, ran)
	x.Equal(51, sizeOf(t, db))
	x.Equal(3, said(t, db).format)
	x.NoError(valid.StoreAt(ctx, db, d, "fleet", 3))

	x.NoError(valid.MigrateAt(ctx, db, d, "fleet", 3, steps, marking(t, db, d)))
	x.Equal([]int{1, 2}, ran, "a step ran on a store it had moved already")
	x.Equal(51, sizeOf(t, db))
}

// TestAStepThatFailsLeavesTheStoreAsItWas: what the steps wrote goes with the
// number they were to write, so the next migration starts from the same store.
func TestAStepThatFailsLeavesTheStoreAsItWas(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	db, d := open(t)

	x.NoError(valid.MigrateAt(ctx, db, d, "fleet", 1, nil, marking(t, db, d)))
	exec(t, db, `INSERT INTO robot (size) VALUES (5)`)
	was := said(t, db)

	stopped := errors.New("stopped")
	grow := func(ctx context.Context, tx *sql.Tx, _ string) error {
		_, err := tx.ExecContext(ctx, `UPDATE robot SET size = size * 10`)
		return err
	}
	err := valid.MigrateAt(ctx, db, d, "fleet", 3, map[int]valid.Step{
		1: grow,
		2: func(context.Context, *sql.Tx, string) error { return stopped },
	}, marking(t, db, d))
	x.ErrorIs(err, stopped)
	x.ErrorContains(err, "from format 2 to 3")
	x.Equal(5, sizeOf(t, db))
	x.Equal(was, said(t, db))

	// And a number nothing leaves is refused the same way.
	err = valid.MigrateAt(ctx, db, d, "fleet", 3, map[int]valid.Step{1: grow}, marking(t, db, d))
	x.ErrorContains(err, "no step that moves a store from format 2 to 3")
	x.Equal(5, sizeOf(t, db))
	x.Equal(was, said(t, db))
}

// TestTwoProcessesMoveAStoreOnce: two that migrate as they start, at once, on
// a store of a lower format: one runs the step, and the other finds it done.
// And two at once on a new store leave one row.
func TestTwoProcessesMoveAStoreOnce(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	db, d := open(t)

	x.NoError(marking(t, db, d)(ctx))
	exec(t, db, `INSERT INTO robot (size) VALUES (5)`)

	steps := map[int]valid.Step{1: func(ctx context.Context, tx *sql.Tx, _ string) error {
		_, err := tx.ExecContext(ctx, `UPDATE robot SET size = size * 10`)
		return err
	}}
	both := func(format int) {
		// Both past the check before the migration before either writes --
		// where both can be: on PostgreSQL the second waits for the first.
		ready := sync.WaitGroup{}
		ready.Add(2)
		errs := make(chan error, 2)
		for range 2 {
			go func() {
				errs <- valid.MigrateAt(ctx, db, d, "fleet", format, steps, func(context.Context) error {
					if d == dialect.Postgres {
						return nil
					}
					ready.Done()
					ready.Wait()
					return nil
				})
			}()
		}
		x.NoError(<-errs)
		x.NoError(<-errs)
	}

	both(1)
	x.Equal(1, said(t, db).format)
	x.Equal(5, sizeOf(t, db))

	both(2)
	x.Equal(2, said(t, db).format)
	x.Equal(50, sizeOf(t, db))
}

// TestAStoreANewerPaydayWroteIsRefused: by a migration, before it touches a
// table, and by a server; naming both numbers and the payday to run.
func TestAStoreANewerPaydayWroteIsRefused(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	db, d := open(t)

	x.NoError(valid.Migrate(ctx, db, d, "fleet", marking(t, db, d)))
	exec(t, db, `UPDATE storemark SET format = 7, payday = 'v0.9.0'`)
	was := said(t, db)

	for name, err := range map[string]error{
		"migrate": valid.Migrate(ctx, db, d, "fleet", func(context.Context) error {
			t.Error("the migration ran")
			return nil
		}),
		"serve": valid.Store(ctx, db, d, "fleet"),
	} {
		x.ErrorIs(err, valid.ErrNewerStore, name)
		x.ErrorContains(err, "a newer payday wrote this store: its format is 7, last migrated by payday v0.9.0, "+
			"and this build (payday (devel)) knows none past 1", name)
	}
	t.Log(valid.Store(ctx, db, d, "fleet"))
	x.Equal(was, said(t, db))
}

// TestAnotherAppsStoreIsRefused: by both, and by its name whatever its format.
func TestAnotherAppsStoreIsRefused(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	db, d := open(t)

	x.NoError(valid.Migrate(ctx, db, d, "roster", marking(t, db, d)))
	exec(t, db, `UPDATE storemark SET format = 7`)

	for name, err := range map[string]error{
		"migrate": valid.Migrate(ctx, db, d, "fleet", func(context.Context) error {
			t.Error("the migration ran")
			return nil
		}),
		"serve": valid.Store(ctx, db, d, "fleet"),
	} {
		x.ErrorIs(err, valid.ErrOtherApp, name)
		x.ErrorContains(err, `it says it is "roster"'s, and this app is "fleet"`, name)
	}
	t.Log(valid.Store(ctx, db, d, "fleet"))
}

// TestAStoreThatSaysNothingIsNotServed: with no table, as before this payday,
// and with the table and no row, as a shape brought up beside `Migrate`.
func TestAStoreThatSaysNothingIsNotServed(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	db, d := open(t)

	err := valid.Store(ctx, db, d, "fleet")
	x.ErrorIs(err, valid.ErrNotMigrated)
	t.Log(err)

	x.NoError(marking(t, db, d)(ctx))
	x.ErrorIs(valid.Store(ctx, db, d, "fleet"), valid.ErrNotMigrated)

	x.NoError(valid.Migrate(ctx, db, d, "fleet", marking(t, db, d)))
	x.NoError(valid.Store(ctx, db, d, "fleet"))
}

// TestAMigrationThatMakesNoTableOfMarksIsSaid: an app generated before the
// table was, or whose files do not make it yet.
func TestAMigrationThatMakesNoTableOfMarksIsSaid(t *testing.T) {
	x := require.New(t)
	db, d := open(t)

	err := valid.Migrate(t.Context(), db, d, "fleet", func(context.Context) error { return nil })
	x.ErrorContains(err, "the migration made no table `storemark`")
	x.ErrorContains(err, "go tool pd gen")

	// And one that failed is answered as it failed.
	failed := errors.New("failed")
	x.ErrorIs(valid.Migrate(t.Context(), db, d, "fleet", func(context.Context) error { return failed }), failed)
}

// TestEachFormatHasTheStepThatLeavesIt: raising `version.Store` comes with the
// step from the number before.
func TestEachFormatHasTheStepThatLeavesIt(t *testing.T) {
	x := require.New(t)

	for n := 1; n < version.Store; n++ {
		x.Contains(valid.Steps, n, "version.Store is %d, and no step in valid/store.go moves a store from format %d to %d", version.Store, n, n+1)
	}
	x.Len(valid.Steps, version.Store-1, "a step from a format no store has")
}
