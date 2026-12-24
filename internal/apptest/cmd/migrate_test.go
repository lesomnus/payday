package cmd_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/lesomnus/flob"
	"github.com/protobuf-orm/ent/dialect"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/valid"

	"github.com/lesomnus/payday/internal/apptest/cli"
	"github.com/lesomnus/payday/internal/apptest/cmd"
)

// TestMigrateNeedsTheDatabaseAndNothingElse: `migrate` on a configuration no
// server is built from -- it names no broker, and a trail's archive with no key
// -- makes what a server that does not migrate then starts on, the files'
// tables with it.
func TestMigrateNeedsTheDatabaseAndNothingElse(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	c := cmd.Config{Db: dbOf(t), Assets: config.AssetsConfig{Database: true}}

	serves := c
	serves.Watch.Broker = config.BrokerMemory
	err, _ := serving(t, serves, 10*time.Second)
	x.ErrorIs(err, valid.ErrNotMigrated)

	c.Audit.Archive = filepath.Join(t.TempDir(), "audit")
	_, err = cmd.Build(ctx, c)
	x.Error(err)
	x.NoError(cli.Cmd(&c).Run(ctx, []string{"migrate"}))
	x.NoError(cli.Cmd(&c).Run(ctx, []string{"migrate"}), "and as often as it is run")

	err, ran := serving(t, serves, time.Second)
	x.GreaterOrEqual(ran, time.Second, "it served until it was stopped: %v", err)
}

// TestTwoServersThatStartTogetherBothMigrate: two processes on one new
// database, each with `db.migrate: true`. Without the lock `valid.Migrate`
// takes, the second fails on a table the first has just made.
func TestTwoServersThatStartTogetherBothMigrate(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	db := dbOf(t)

	errs := make(chan error, 2)
	for range 2 {
		s, err := cmd.Build(ctx, cmd.Config{Db: db, Watch: config.WatchConfig{Broker: config.BrokerMemory}, AssetStores: flob.NewMemStores()})
		x.NoError(err)
		t.Cleanup(func() { s.Close() })
		if s.Dialect != dialect.Postgres {
			t.Skipf("only PostgreSQL is locked; set %s", pdtest.Postgres)
		}
		go func() { errs <- cli.Migrate(ctx, s) }()
	}
	x.NoError(<-errs)
	x.NoError(<-errs)
}
