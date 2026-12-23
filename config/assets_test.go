package config_test

import (
	"bytes"
	"database/sql"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/lesomnus/flob"
	"github.com/lesomnus/xli/cfg"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/asset"
	"github.com/lesomnus/payday/config"
	_ "github.com/lesomnus/payday/config/dbpgx"
	_ "github.com/lesomnus/payday/config/dbsqlite3"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdtest"
)

// TestNoDirectoryIsNoFiles: nothing named is no store and no error, and what
// the rest of the block says is still read.
func TestNoDirectoryIsNoFiles(t *testing.T) {
	s, err := config.AssetsConfig{}.Store()
	require.NoError(t, err)
	require.Nil(t, s)

	_, err = config.AssetsConfig{RedirectTTL: -time.Hour}.Store()
	require.ErrorContains(t, err, "assets.redirect_ttl")
}

// TestTheKeysOfTheWaitingAreRefused: `hold` and `every` said how long an
// upload waited for a row and how often the waiting were erased, and nothing
// waits any more. A file that still says either is refused as the loader
// refuses any key nothing reads, rather than taken as though it meant
// something: a deployment that wrote `hold: 1h` expected files to go.
func TestTheKeysOfTheWaitingAreRefused(t *testing.T) {
	for _, key := range []string{"hold: 24h", "every: 1h"} {
		var c struct {
			Assets config.AssetsConfig `yaml:"assets"`
		}
		p := write(t, t.TempDir(), "acme.yaml", "assets:\n  dir: /tmp/x\n  "+key+"\n")
		_, err := cfg.New("acme", &c).Load(p, nil)
		require.ErrorContains(t, err, strings.Split(key, ":")[0])
		require.ErrorContains(t, err, "nothing reads this key")
	}

	var c struct {
		Assets config.AssetsConfig `yaml:"assets"`
	}
	p := write(t, t.TempDir(), "acme.yaml", "assets:\n  dir: /tmp/x\n  redirect_ttl: 2m\n  upload_ttl: 3m\n  upload_through_server: true\n")
	_, err := cfg.New("acme", &c).Load(p, nil)
	require.NoError(t, err)
	require.Equal(t, 2*time.Minute, c.Assets.RedirectTTL)
	require.Equal(t, 3*time.Minute, c.Assets.UploadTTL)
	require.True(t, c.Assets.UploadThroughServer)
}

func TestAssetsAreADirectory(t *testing.T) {
	x := require.New(t)

	s, err := config.AssetsConfig{Dir: t.TempDir(), Path: "/files/", MaxUploadSize: 4}.Store()
	x.NoError(err)
	x.Equal("/files/", s.Path())
	x.EqualValues(4, s.UploadLimit())

	tenant := pdid.New(pdid.Domain(1))
	a, created, err := s.Upload(t.Context(), tenant, bytes.NewReader([]byte("four")))
	x.NoError(err)
	x.True(created)
	x.Equal(string(flob.DigestFromBytes([]byte("four"))), a.GetRef().GetDigest())

	s, err = config.AssetsConfig{Dir: t.TempDir()}.Store()
	x.NoError(err)
	x.Equal("/assets/", s.Path())
	x.EqualValues(64<<20, s.UploadLimit())
}

// TestAssetsElsewhereAreHandedIn: the block's limits on a store the app
// names, which is how a page keeps its files in memory with nothing written
// in a file that could do the same to a deployment.
func TestAssetsElsewhereAreHandedIn(t *testing.T) {
	s, err := config.AssetsConfig{MaxUploadSize: 2}.On(flob.NewMemStores())
	require.NoError(t, err)
	require.EqualValues(t, 2, s.UploadLimit())
}

func TestAssetsRefuseWhatIsNotAnswer(t *testing.T) {
	for name, c := range map[string]config.AssetsConfig{
		"assets.max_upload_size":   {MaxUploadSize: -1},
		"assets.max_embedded_size": {MaxEmbeddedSize: -1},
		"assets.redirect_ttl":      {RedirectTTL: -1},
		"assets.upload_ttl":        {UploadTTL: -1},
		"assets: asset: path":      {Path: "assets"},
	} {
		c.Dir = t.TempDir()
		_, err := c.Store()
		require.ErrorContains(t, err, name)
	}
}

// inDatabase is a store with `database: true` on a database of the test's
// own -- PostgreSQL when `PDTEST_POSTGRES` names one -- with its tables made,
// and the database, to open it again on.
func inDatabase(t *testing.T, c config.AssetsConfig) (*asset.Store, *sql.DB, string) {
	t.Helper()
	x := require.New(t)

	drv, dsn := pdtest.DB(t)
	db, dialect, err := config.DbConfig{Driver: drv, Dsn: dsn}.Open(t.Context())
	x.NoError(err)
	t.Cleanup(func() { db.Close() })

	c.Database = true
	s, err := c.In(db, dialect)
	x.NoError(err)
	x.NoError(s.Init(t.Context()))

	return s, db, dialect
}

// TestAssetsInTheDatabaseAreInItsTables: a file uploaded and claimed under
// `database: true` is a row of flob's tables, beside the app's, and is there
// for a store opened again on the same database -- which is what a restart
// is, and a second replica.
func TestAssetsInTheDatabaseAreInItsTables(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()

	s, db, dialect := inDatabase(t, config.AssetsConfig{MaxUploadSize: 1 << 20})
	x.EqualValues(1<<20, s.UploadLimit())

	tenant := pdid.New(pdid.Domain(1))
	content := []byte("a file kept beside the rows")
	a, created, err := s.Upload(ctx, tenant, bytes.NewReader(content))
	x.NoError(err)
	x.True(created)
	a, err = s.Claim(ctx, tenant, a)
	x.NoError(err)

	var n int
	x.NoError(db.QueryRowContext(ctx, `SELECT count(*) FROM flob_ref`).Scan(&n))
	x.Equal(1, n, "the upload's, which the claim found where it was")
	x.NoError(db.QueryRowContext(ctx, `SELECT count(*) FROM flob_blob`).Scan(&n))
	x.Equal(1, n, "one copy of the bytes")

	// Again, on the same database, as the next process would: the tables are
	// there, and Init finds them so.
	again, err := config.AssetsConfig{Database: true}.In(db, dialect)
	x.NoError(err)
	x.NoError(again.Init(ctx))

	r, size, _, err := again.Open(ctx, tenant, a.GetRef().GetDigest())
	x.NoError(err)
	defer r.Close()
	x.EqualValues(len(content), size)
	got, err := io.ReadAll(r)
	x.NoError(err)
	x.Equal(content, got)
}

// TestAssetsInTheDatabaseTakeNoMoreThanAnUpload: the tables' limit is the
// upload's, and a file past it is the upload's refusal, not a store failing
// -- read whole from a reader that says nothing of its length, as a call of
// Go's own does.
func TestAssetsInTheDatabaseTakeNoMoreThanAnUpload(t *testing.T) {
	x := require.New(t)

	s, _, _ := inDatabase(t, config.AssetsConfig{MaxUploadSize: 4})
	_, _, err := s.Upload(t.Context(), pdid.New(pdid.Domain(1)), bytes.NewReader([]byte("five!")))
	x.ErrorIs(err, asset.ErrTooLarge)
	x.Equal(codes.ResourceExhausted, status.Code(err))
}

// TestAssetsAreInOnePlace: a directory and the database both is refused,
// naming both, and `database` with no database to keep them in is refused
// rather than read as no files.
func TestAssetsAreInOnePlace(t *testing.T) {
	x := require.New(t)

	_, err := config.AssetsConfig{Dir: t.TempDir(), Database: true}.In(nil, config.DialectSQLite)
	x.ErrorContains(err, "assets.dir and assets.database")

	_, err = config.AssetsConfig{Database: true}.Store()
	x.ErrorContains(err, "assets.database")

	_, err = config.AssetsConfig{Database: true}.In(nil, config.DialectSQLite)
	x.ErrorContains(err, "assets.database")

	s, err := config.AssetsConfig{}.In(nil, "")
	x.NoError(err)
	x.Nil(s, "neither is no files")

	s, err = config.AssetsConfig{Dir: t.TempDir()}.In(nil, "")
	x.NoError(err)
	x.NoError(s.Init(t.Context()), "a directory has nothing to make")
}

// TestAssetsInTheDatabaseAreAskedForBeforeTheyAreMade: Check, which a process
// that does not migrate asks as it starts, is the files' tables not made
// before Init and nothing after; a directory and memory have none to ask
// for, and a store of none is asked nothing.
func TestAssetsInTheDatabaseAreAskedForBeforeTheyAreMade(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()

	drv, dsn := pdtest.DB(t)
	db, dialect, err := config.DbConfig{Driver: drv, Dsn: dsn}.Open(ctx)
	x.NoError(err)
	defer db.Close()

	s, err := config.AssetsConfig{Database: true}.In(db, dialect)
	x.NoError(err)
	err = s.Check(ctx)
	x.ErrorIs(err, flob.ErrSqlNotInitialized)
	x.ErrorContains(err, "db.migrate: true")

	x.NoError(s.Init(ctx))
	x.NoError(s.Check(ctx))

	s, err = config.AssetsConfig{Dir: t.TempDir()}.Store()
	x.NoError(err)
	x.NoError(s.Check(ctx))
	s, err = config.AssetsConfig{}.On(flob.NewMemStores())
	x.NoError(err)
	x.NoError(s.Check(ctx))

	var none *asset.Store
	x.NoError(none.Check(ctx))
}
