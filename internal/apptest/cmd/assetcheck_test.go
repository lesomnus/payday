package cmd_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/lesomnus/flob"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/internal/s3test"
	"github.com/lesomnus/payday/valid"

	"github.com/lesomnus/payday/internal/apptest/cli"
	"github.com/lesomnus/payday/internal/apptest/cmd"
	entmigrate "github.com/lesomnus/payday/internal/apptest/internal/ent/migrate"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// A process that serves without migrating asks whether the files' tables are
// there, after the app's own, and refuses to start on a database whose files
// nobody made a place for.

// serving is `serve` as the command line runs it, on `c` with nothing read
// from a file, for `d`: what it answered, and how long it ran. A server that
// started runs until `d` ends it; one refused answers at once.
func serving(t *testing.T, c cmd.Config, d time.Duration) (error, time.Duration) {
	t.Helper()

	c.Server.Addr = "127.0.0.1:0"
	c.Server.Http.Addr = "127.0.0.1:0"
	c.Spin.Lease = config.LeaseNone

	at := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), d)
	defer cancel()

	err := cli.Cmd(&c).Run(ctx, []string{"serve"})
	return err, time.Since(at)
}

// onlyTheApps is a database with this app's tables and none of the files':
// what a deployment that migrated on a build before `assets.database` has.
func onlyTheApps(t *testing.T, c cmd.Config) {
	t.Helper()
	x := require.New(t)

	s, err := cmd.Build(t.Context(), c)
	x.NoError(err)
	defer s.Close()
	x.NoError(valid.Migrate(t.Context(), s.Db, s.Dialect, pd.App, func(ctx context.Context) error {
		return entmigrate.NewSchema(s.Drv).Create(ctx)
	}))

	var n int
	x.Error(s.Db.QueryRowContext(t.Context(), `SELECT count(*) FROM flob_meta`).Scan(&n), "no table of the files'")
}

// TestAServerWhoseFilesHaveNoTablesDoesNotStart: `assets.database: true`
// without `db.migrate`, on a database with the app's tables and not the
// files', is refused as it starts -- naming the tables and what makes them --
// and the same database, migrated, serves.
func TestAServerWhoseFilesHaveNoTablesDoesNotStart(t *testing.T) {
	x := require.New(t)
	c := cmd.Config{
		Db:     dbOf(t),
		Watch:  config.WatchConfig{Broker: config.BrokerMemory},
		Assets: config.AssetsConfig{Database: true},
	}
	onlyTheApps(t, c)

	err, _ := serving(t, c, 10*time.Second)
	x.ErrorIs(err, flob.ErrSqlNotInitialized)
	x.ErrorContains(err, "flob_blob")
	x.ErrorContains(err, "flob_meta")
	x.ErrorContains(err, "`init`, or `serve` with `db.migrate: true`")

	s, err := cmd.Build(t.Context(), c)
	x.NoError(err)
	x.NoError(cli.Migrate(t.Context(), s))
	x.NoError(s.Assets.Check(t.Context()))
	x.NoError(s.Close())

	err, ran := serving(t, c, time.Second)
	x.False(errors.Is(err, flob.ErrSqlNotInitialized), "%v", err)
	x.GreaterOrEqual(ran, time.Second, "it served until it was stopped: %v", err)
}

// TestFilesElsewhereAreAskedNothing: a directory and memory have nothing to
// make, so a database without the files' tables is no refusal of theirs.
func TestFilesElsewhereAreAskedNothing(t *testing.T) {
	for name, c := range map[string]cmd.Config{
		"directory": {Assets: config.AssetsConfig{Dir: t.TempDir()}},
		"memory":    {AssetStores: flob.NewMemStores()},
	} {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)
			c.Db = dbOf(t)
			c.Watch = config.WatchConfig{Broker: config.BrokerMemory}
			onlyTheApps(t, c)

			s, err := cmd.Build(t.Context(), c)
			x.NoError(err)
			defer s.Close()
			x.NoError(s.Assets.Check(t.Context()))

			if c.AssetStores == nil {
				err, ran := serving(t, c, time.Second)
				x.GreaterOrEqual(ran, time.Second, "it served until it was stopped: %v", err)
			}
		})
	}
}

// TestAServerWhoseBucketSignsNoUploadDoesNotStart: a bucket that refuses what
// it is asked is found out as the server starts, whether or not the server
// migrates, unless the deployment takes the uploads itself; one that gives no
// answer is no reason not to start.
func TestAServerWhoseBucketSignsNoUploadDoesNotStart(t *testing.T) {
	for name, migrate := range map[string]bool{"migrating": true, "not migrating": false} {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)
			c := cmd.Config{
				Db:    dbOf(t),
				Watch: config.WatchConfig{Broker: config.BrokerMemory},

				AssetStores: s3test.Refusing(t, http.StatusForbidden),
			}
			onlyTheApps(t, c)
			c.Db.Migrate = migrate

			err, _ := serving(t, c, 10*time.Second)
			x.ErrorIs(err, flob.ErrPresignUnavailable)
			x.ErrorContains(err, "403 Forbidden")
			x.ErrorContains(err, "assets.upload_through_server: true")

			c.Assets.UploadThroughServer = true
			err, ran := serving(t, c, time.Second)
			x.GreaterOrEqual(ran, time.Second, "it served until it was stopped: %v", err)

			c.Assets.UploadThroughServer = false
			c.AssetStores = s3test.Refusing(t, http.StatusServiceUnavailable)
			err, ran = serving(t, c, time.Second)
			x.GreaterOrEqual(ran, time.Second, "it served until it was stopped: %v", err)
		})
	}
}
