package config

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/lesomnus/flob"

	"github.com/lesomnus/payday/asset"
)

// AssetsConfig is where the files rows refer to are kept, and how much of one
// is taken (payday#410). See the `asset` package, and the guide,
// `docs/guide/files.md`.
//
//	assets:
//	  dir: /var/lib/app/assets      # or `database: true`, and no `dir`
//	  path: /assets/                # where they are served, on server.http
//	  max_upload_size: 67108864     # 64 MiB
//	  max_embedded_size: 65536      # 64 KiB
//	  redirect_ttl: 5m              # a download URL a bucket signed is good for
//	  upload_ttl: 5m                # an upload URL a bucket signed is good for
//	  upload_through_server: false  # true: where a bucket signs no upload, take it here
//
// # Nothing named is no files
//
// Neither `dir` nor `database` is a deployment that keeps none, and that is
// the default because it is the only one that does not decide where
// somebody's files go. Nothing is served at `path`, and a claim has nowhere to
// look. Both is refused: a deployment that wrote the two meant one of them,
// and which is not a thing to guess.
//
// `dir` is a flob store on the disk, a namespace per tenant.
//
// # What it does not say
//
// Anything of files nothing refers to: payday keeps them. The store's own
// reclaim, or a bucket's lifecycle rules, is the operator's to run, and the
// reclaim takes only bytes no namespace holds -- an upload straight to a
// bucket that no row claimed, what an erasure left; a file in a tenant's
// namespace, uploaded through the server or let go of by its row, stays
// there until the app erases it ([asset.Store.Erase]). The keys
// that said how long an upload waited for a row and how often the waiting
// were erased, `hold` and `every`, are gone with the waiting; a file that
// still writes either is refused as any key nothing reads is.
//
// # In the app's database
//
// `database: true` keeps the same namespaces in tables beside the app's own,
// in the database `db:` names: flob's SQL store, its tables made where the
// app's are ([asset.Store.Init]). It is for small files -- an avatar, a logo,
// a manual -- in an app that has a database and no disk to promise: one thing
// to deploy and to back up, a snapshot that holds the rows and their files
// from the same moment, no volume, and every replica of a PostgreSQL
// deployment reading the same files.
//
// What it costs is the database's: the bytes are in its backups, its
// replication and its WAL, and count toward each; an upload is written a chunk
// a statement, and a file read a chunk a query. `max_upload_size` is the
// largest file the tables take as well as the largest upload -- one number,
// so that the two cannot disagree. A file erased leaves its bytes until a
// reclaim of the store takes them, as on every store that can share them.
//
// Files anywhere else flob reaches --
// S3 among them, or memory, for a page that is the whole server -- are handed
// in by the app, with the rest of this block as it was written:
// [AssetsConfig.On]. There is no `memory` to write here: a store in memory is
// one whose files are gone when the process is, and a deployment that wrote
// it by mistake would find out from the first restart.
type AssetsConfig struct {
	// Dir is the directory the files are kept in. Empty, with Database false,
	// keeps none.
	Dir string `yaml:"dir"`

	// Database keeps the files in the app's own database, the one `db:`
	// names, in tables of their own beside the app's. Not with Dir.
	Database bool `yaml:"database"`

	// Path is where the files are served on the second listener
	// (`server.http`), and so the start of the URL of each: a path that
	// begins and ends with `/`. Empty is [asset.DefaultPath], `/assets/`.
	Path string `yaml:"path"`

	// MaxUploadSize is the most one upload may be, in bytes. Zero is
	// [asset.DefaultUploadLimit], 64 MiB.
	MaxUploadSize int64 `yaml:"max_upload_size"`

	// MaxEmbeddedSize is the most a file sent inside a call, as `embedded`,
	// may be, in bytes. Zero is [asset.DefaultEmbeddedLimit], 64 KiB.
	//
	// Small on purpose, and to be kept so: a large one is files uploaded
	// through an RPC again, held whole in memory and a third larger as a
	// page's JSON, which is the door the upload exists to close.
	MaxEmbeddedSize int64 `yaml:"max_embedded_size"`

	// RedirectTTL is how long a URL a store signs for a download is good
	// for, on a store that signs them -- S3's -- whose downloads are
	// answered with a redirect to one. Zero is [asset.DefaultRedirectTTL],
	// five minutes. Whoever holds the URL until then downloads the file, so
	// it is kept short: it need only outlast the redirect.
	RedirectTTL time.Duration `yaml:"redirect_ttl"`

	// UploadTTL is how long a URL a store signs for an upload is good for,
	// on a store that signs them -- S3's -- where a client asked where to
	// send a file is answered with one, and sends the bytes straight to the
	// bucket. Zero is [asset.DefaultUploadTTL], five minutes. Whoever holds
	// the URL until then can send those bytes and no others, so it is kept
	// short: the client asks with the digest in hand and sends at once.
	UploadTTL time.Duration `yaml:"upload_ttl"`

	// UploadThroughServer has files uploaded through this server where the
	// store can sign an upload and does not: a bucket whose credential may not
	// be asked, or that does not hold bytes to their digest, and one that did
	// not answer. False, the default, refuses the upload, and refuses to start
	// on a bucket that says it will not: what is a bucket for is that the
	// bytes do not pass through here, and a server that takes them after all
	// needs room for each one whole in its temporary directory. It says
	// nothing to a store that cannot sign, a directory or a database, whose
	// uploads are always the server's.
	UploadThroughServer bool `yaml:"upload_through_server"`
}

// Store is the store this block names, in `dir`, and nil for none: for an app
// that has no database to keep files in. One that has uses [AssetsConfig.In],
// which reads `database` as well.
//
// Read where the process comes up, as every block is, so that a path that is
// not one or a size below zero stops it there rather than at the first
// upload.
func (c AssetsConfig) Store() (*asset.Store, error) {
	if c.Database {
		return nil, errors.New("assets.database: the files are kept in the app's database, and this app opened the store with no database to keep them in")
	}

	return c.In(nil, "")
}

// In is the store this block names, given the app's database and the dialect
// it speaks -- what [DbConfig.Open] answers: in `dir`, in that database when
// `database` says so, and nil for neither.
//
// It is how an app's wiring opens its files without knowing what they are
// kept in. With `database: true` the tables are not made here: [In] runs in
// every process the app starts, and a deployment whose serving process may
// not create a table is one that migrates beforehand. They are made with the
// app's own, by [asset.Store.Init] where the app migrates.
func (c AssetsConfig) In(db *sql.DB, dialect string) (*asset.Store, error) {
	switch {
	case c.Dir != "" && c.Database:
		return nil, fmt.Errorf("assets.dir and assets.database: the files are kept in %s or in the app's database, and not both", c.Dir)
	case c.Database:
		return c.inDatabase(db, dialect)
	case c.Dir != "":
		return c.On(flob.NewOsStores(c.Dir))
	}

	if err := c.check(); err != nil {
		return nil, err
	}

	return nil, nil
}

// inDatabase is the store of `database: true`: flob's tables, under their
// default prefix, `flob_`. One prefix, and not one to write here, because the
// tables are the app's as its own are: two apps that kept files in one set of
// them would be two apps on one directory, each one's erasures reaching the
// other's files. Two apps on one PostgreSQL server
// are two databases, or two schemas, and so two sets of tables already.
func (c AssetsConfig) inDatabase(db *sql.DB, dialect string) (*asset.Store, error) {
	if err := c.check(); err != nil {
		return nil, err
	}
	if db == nil {
		return nil, errors.New("assets.database: the files are kept in the app's database, and the store was opened with none")
	}

	var d flob.SqlDialect
	switch dialect {
	case DialectPostgres:
		d = flob.SqlPostgres
	case DialectSQLite:
		d = flob.SqlSqlite
	default:
		return nil, fmt.Errorf("assets.database: files are kept in PostgreSQL or SQLite, and this database speaks %q", dialect)
	}

	// The upload's limit is the table's: a second number would be a file
	// that is uploaded and then refused, or a limit that is not the one said.
	limit := c.MaxUploadSize
	if limit == 0 {
		limit = asset.DefaultUploadLimit
	}

	stores, err := flob.NewSqlStores(flob.SqlConfig{DB: db, Dialect: d, MaxBlobSize: limit})
	if err != nil {
		return nil, fmt.Errorf("assets.database: %w", err)
	}

	return c.On(stores)
}

// On is a store on `stores` with what the rest of this block says, and
// whatever `dir` and `database` say: what an app hands its files to when they
// are kept somewhere this block cannot name -- a bucket, or memory, for a page
// that is the whole server.
func (c AssetsConfig) On(stores flob.Stores) (*asset.Store, error) {
	if err := c.check(); err != nil {
		return nil, err
	}

	s, err := asset.New(stores, asset.Options{
		Path:          c.Path,
		UploadLimit:   c.MaxUploadSize,
		EmbeddedLimit: c.MaxEmbeddedSize,
		RedirectTTL:   c.RedirectTTL,
		UploadTTL:     c.UploadTTL,

		UploadThroughServer: c.UploadThroughServer,
	})
	if err != nil {
		return nil, fmt.Errorf("assets: %w", err)
	}

	return s, nil
}

// check refuses what is below zero, which [asset.New] would read as its
// default: a deployment that wrote `-1` meant something, and it was not 64
// MiB.
func (c AssetsConfig) check() error {
	switch {
	case c.MaxUploadSize < 0:
		return fmt.Errorf("assets.max_upload_size: %d is less than nothing; zero is the default, %d", c.MaxUploadSize, asset.DefaultUploadLimit)
	case c.MaxEmbeddedSize < 0:
		return fmt.Errorf("assets.max_embedded_size: %d is less than nothing; zero is the default, %d", c.MaxEmbeddedSize, asset.DefaultEmbeddedLimit)
	case c.RedirectTTL < 0:
		return fmt.Errorf("assets.redirect_ttl: %s is less than nothing; zero is the default, %s", c.RedirectTTL, asset.DefaultRedirectTTL)
	case c.UploadTTL < 0:
		return fmt.Errorf("assets.upload_ttl: %s is less than nothing; zero is the default, %s", c.UploadTTL, asset.DefaultUploadTTL)
	}

	return nil
}
