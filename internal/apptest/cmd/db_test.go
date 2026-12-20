package cmd_test

import (
	"os"
	"testing"

	"github.com/lesomnus/flob"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/pdtest"

	"github.com/lesomnus/payday/internal/apptest/cmd"
)

// dbOf is the database one test runs on.
//
// SQLite unless `PDTEST_POSTGRES` names another; see [pdtest.DB]. It is here
// rather than written out at each site because the point of the variable is
// that the **whole** suite moves, and a site that kept its own SQLite would be
// the one that never ran against the real thing.
func dbOf(t *testing.T) config.DbConfig {
	t.Helper()

	drv, dsn := pdtest.DB(t)

	return config.DbConfig{Driver: drv, Dsn: dsn}
}

// assetsIn is the variable that moves the files of every test that does not
// say where they go -- [buildFrom]'s memory, [filing]'s directory, the store
// [keeping416] reads -- into the app's database, `assets.database: true`:
//
//	PDTEST_ASSETS=database go test ./cmd/
//	PDTEST_ASSETS=database ./scripts/with-postgres.sh go test -C internal/apptest ./cmd/
//
// What [dbOf] is to the database, and for its reason: the suite that holds the
// claim, the sweep and the erasing to what they promise is the one that should
// run on each store an app can name, and a copy of it for the one store would
// be the copy that stops being kept. Unset, a test keeps them where it always
// did. On each database, scripts/test-app.sh uses the attribute below to run
// every test that made this choice again, including callers through helpers.
const assetsIn = "PDTEST_ASSETS"

// assetsInDatabase is whether this run keeps the files in the app's database.
// Any other value is a mistake in the run, and said, rather than a run that
// believes it tried the database and did not.
func assetsInDatabase(t *testing.T) bool {
	t.Helper()

	switch v := os.Getenv(assetsIn); v {
	case "":
		t.Attr(assetsIn, "default")
		return false
	case "database":
		t.Attr(assetsIn, v)
		return true
	default:
		t.Fatalf("%s=%q: the one store it names is `database`", assetsIn, v)
		return false
	}
}

// sqlStoresOf is a second handle on the tables `assets.database` keeps the
// files of `s` in, for a test that reads them under the app.
func sqlStoresOf(t *testing.T, s *cmd.Server) flob.Stores {
	t.Helper()

	d := flob.SqlSqlite
	if s.Dialect == config.DialectPostgres {
		d = flob.SqlPostgres
	}
	stores, err := flob.NewSqlStores(flob.SqlConfig{DB: s.Db, Dialect: d})
	require.NoError(t, err)

	return stores
}
