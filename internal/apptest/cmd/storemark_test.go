package cmd_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"ariga.io/atlas/sql/migrate"
	entschema "github.com/protobuf-orm/ent/dialect/sql/schema"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/valid"
	"github.com/lesomnus/payday/version"

	"github.com/lesomnus/payday/internal/apptest/cli"
	"github.com/lesomnus/payday/internal/apptest/cmd"
	entmigrate "github.com/lesomnus/payday/internal/apptest/internal/ent/migrate"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// TestAStoreSaysWhichPaydayMigratedIt: the table is the schema's, made by the
// app's migration, and `cli.Migrate` and `serve` are what write and read its
// row -- the statements of `valid` against the table ent makes, and each
// refusal where an operator meets it.
func TestAStoreSaysWhichPaydayMigratedIt(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	c := cmd.Config{
		Db:     dbOf(t),
		Watch:  config.WatchConfig{Broker: config.BrokerMemory},
		Assets: config.AssetsConfig{Dir: t.TempDir()},
	}

	s, err := cmd.Build(ctx, c)
	x.NoError(err)
	t.Cleanup(func() { s.Close() })

	// The shape and nothing else, as an app migrates that does not call
	// `valid.Migrate`.
	x.NoError(entmigrate.NewSchema(s.Drv).Create(ctx))
	err, _ = serving(t, c, 10*time.Second)
	x.ErrorIs(err, valid.ErrNotMigrated)

	x.NoError(cli.Migrate(ctx, s))
	first, err := s.Ent.StoreMark.Query().Only(ctx)
	x.NoError(err)
	x.Equal(pd.StoreMarkDomain, pdid.Id(first.Id).Domain())
	x.EqualValues(version.Store, first.Format)
	x.Equal(pd.App, first.App)
	x.WithinDuration(time.Now(), first.DateCreated, time.Minute, "read back as the app's client reads a time")

	x.NoError(cli.Migrate(ctx, s))
	again, err := s.Ent.StoreMark.Query().Only(ctx)
	x.NoError(err)
	x.True(first.DateCreated.Equal(again.DateCreated))
	x.True(again.DateMigrated.After(first.DateMigrated))

	err, ran := serving(t, c, time.Second)
	x.GreaterOrEqual(ran, time.Second, "it served until it was stopped: %v", err)

	migrating := c
	migrating.Db.Migrate = true
	for name, tc := range map[string]struct {
		set  string
		want error
	}{
		"a newer payday's": {`UPDATE storemark SET format = 7, payday = 'v0.9.0'`, valid.ErrNewerStore},
		"another app's":    {`UPDATE storemark SET format = 1, app = 'roster'`, valid.ErrOtherApp},
	} {
		execAll(t, s.Db, tc.set)
		err, _ = serving(t, c, 10*time.Second)
		x.ErrorIs(err, tc.want, name)
		err, _ = serving(t, migrating, 10*time.Second)
		x.ErrorIs(err, tc.want, name)
		x.ErrorIs(cli.Migrate(ctx, s), tc.want, name)
		execAll(t, s.Db, `UPDATE storemark SET format = 1, app = 'app'`)
	}
}

// TestAnAppThatMigratesWithFilesMarksItsStore: the table arrives in the files
// as every other does, and the row does not: it is written by `valid.Migrate`
// around `Apply`, as docs/guide/server.md §7 says. Files applied without it
// leave a store that is not served.
func TestAnAppThatMigratesWithFilesMarksItsStore(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()

	dev, d := databaseOf(t, "dev")
	db, _ := databaseOf(t, "store")

	dir, err := migrate.NewLocalDir(t.TempDir())
	x.NoError(err)
	m := entschema.Migrations{Dir: dir, Dialect: d, Tables: entmigrate.Tables}
	files, err := m.Plan(ctx, dev, "first")
	x.NoError(err)
	x.Len(files, 1)
	x.Contains(string(files[0].Bytes()), "storemark")
	x.NotContains(string(files[0].Bytes()), "INSERT")

	_, err = m.Apply(ctx, db, d)
	x.NoError(err)
	x.NoError(entschema.Check(ctx, db, d, entmigrate.Tables))
	x.ErrorIs(valid.Store(ctx, db, d, pd.App), valid.ErrNotMigrated)

	// With nothing left to apply, and so on every start after.
	for range 2 {
		x.NoError(valid.Migrate(ctx, db, d, pd.App, func(ctx context.Context) error {
			_, err := m.Apply(ctx, db, d)
			return err
		}))
		x.NoError(valid.Store(ctx, db, d, pd.App))
	}
}

// databaseOf is a database of the test's own and nobody else's in it, opened.
// [dbOf] is a schema on PostgreSQL, beside other tests', and the migration
// files are planned on and applied to a database that has to be empty.
func databaseOf(t *testing.T, name string) (*sql.DB, string) {
	t.Helper()
	x := require.New(t)
	ctx := t.Context()

	c := dbOf(t)
	if c.Driver == "pgx" {
		name = fmt.Sprintf("payday_files_%s_%d", name, os.Getpid())
		admin, _, err := c.Open(ctx)
		x.NoError(err)
		execAll(t, admin, `DROP DATABASE IF EXISTS `+name, `CREATE DATABASE `+name)

		// After the database itself is closed, which is cleaned up first.
		t.Cleanup(func() {
			defer admin.Close()
			_, err := admin.ExecContext(context.Background(), `DROP DATABASE `+name)
			x.NoError(err)
		})

		u, err := url.Parse(c.Dsn)
		x.NoError(err)
		q := u.Query()
		q.Del("search_path")
		u.Path, u.RawQuery = "/"+name, q.Encode()
		c.Dsn = u.String()
	}

	db, d, err := c.Open(ctx)
	x.NoError(err)
	t.Cleanup(func() { db.Close() })

	return db, d
}
