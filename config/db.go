package config

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/lesomnus/z"
)

// The SQL dialects a driver may speak.
//
// They are the names ent and Atlas know them by, written out here rather than
// taken from `github.com/protobuf-orm/ent/dialect` so that nothing in payday depends on ent --
// see [DbConfig.Open] for why that matters. They are strings on a wire between
// three libraries that already agree on them, so writing them down costs a
// constant and buys a package boundary.
const (
	DialectMySql    = "mysql"
	DialectPostgres = "postgres"
	DialectSQLite   = "sqlite3"
)

type DbConfig struct {
	// Driver is the name of the database/sql driver to open the connection
	// with, e.g. "sqlite3" or "pgx". A driver is registered by a package that
	// imports it -- `config/dbpgx` and `config/dbsqlite3` are the two that come
	// with payday -- and an unknown name is reported along with the ones the
	// app actually linked in.
	Driver string `yaml:"driver"`

	// Dialect is the SQL dialect spoken to the database, one of [DialectMySql],
	// [DialectPostgres] or [DialectSQLite]. It is derived from Driver if it is
	// empty, which works for every driver registered with [RegisterDriver]. A
	// name that is none of them, and that no registered driver speaks, is
	// refused.
	Dialect string `yaml:"dialect"`

	// Dsn is the data source name given to the driver, e.g.
	// "postgres://user:password@host:5432/database?sslmode=disable" or
	// "file:data.db?_pragma=foreign_keys(1)".
	Dsn string `yaml:"dsn"`

	// MaxOpenConns limits the number of open connections to the database.
	// Zero means unlimited.
	MaxOpenConns int `yaml:"max_open_conns"`
	// MaxIdleConns limits the number of idle connections in the pool. Zero
	// leaves the default of `database/sql`.
	MaxIdleConns int `yaml:"max_idle_conns"`

	// Migrate has the app bring the schema up to date as it starts, rather
	// than a migration run against the database before it. It is convenient
	// while developing and it is not what production wants: the process that
	// serves requests is not the one that should be deciding to alter a table.
	//
	// It is a switch between two behaviours and not between one and nothing.
	// Off -- the default -- the app looks at the database before it serves and
	// refuses one that is not the shape its schema describes; see
	// [schema.Check]. So the answer to leaving this alone is a server
	// that does not start, rather than one that starts and fails per request in
	// whichever handler first touches the column that moved.
	//
	// Which means turning it on is a decision about who may alter tables, and
	// the check does not run behind it: an operator who said the serving
	// process may do that is not then argued with.
	Migrate bool `yaml:"migrate"`
}

// Validate refuses what this block cannot do as it was told.
func (c DbConfig) Validate() error {
	if v := c.Dialect; v != "" {
		known := slices.AppendSeq([]string{DialectMySql, DialectPostgres, DialectSQLite}, maps.Values(dialects))
		if !slices.Contains(known, v) {
			slices.Sort(known)
			return fmt.Errorf("dialect: %q is not one there is; say one of %s, or leave it out for the driver's own",
				v, strings.Join(slices.Compact(known), ", "))
		}
	}

	return first(
		negative("max_open_conns", c.MaxOpenConns, "no limit"),
		negative("max_idle_conns", c.MaxIdleConns, "the default of database/sql"),
	)
}

// dialects holds the Sql dialect each known database/sql driver speaks.
var dialects = map[string]string{}

// RegisterDriver records that the driver named `driver` speaks `dialect`, so
// that a configuration only has to name the driver.
//
// A driver is a package that has to be linked in whether anything opens a
// connection with it or not, which is why payday does not import any: an app
// that runs on PostgreSQL would otherwise carry a SQLite engine compiled to
// Wasm in its binary, and one that runs on SQLite would carry a PostgreSQL
// client. So each registration is a package of its own -- see `config/dbpgx`
// and `config/dbsqlite3` -- and an app blank imports the ones it uses:
//
//	import _ "github.com/lesomnus/payday/config/dbpgx"
//
// Another database is another such package, anywhere at all, doing the same two
// lines from its init.
//
// # Where the app writes it
//
// In a file the js build does not compile -- `pd new` writes `cmd/driver.go`
// for it -- and not beside the app's configuration. A blank import is a
// property of the package, and an app's sandbox imports that package to build
// the same server the process builds, so a driver named next to `Config` is
// linked into the page as well. The page opens `config/dbsqlite3wasm`, which
// is SQLite in a Worker; the engine it would carry instead is SQLite on wazero,
// which is wasm inside wasm and 15 MB of what a browser has to download.
//
// Nothing reports it. The sandbox works, the driver is never opened, and the
// only symptom is the size of the module.
func RegisterDriver(driver string, dialect string) {
	dialects[driver] = dialect
}

// dsnDefaults holds the DSN parameters each driver wants set when a
// configuration does not set them.
var dsnDefaults = map[string]map[string]string{}

// RegisterDsnDefault records a parameter [DbConfig.Open] adds to a DSN opened
// with `driver` that does not name it.
//
// It is the registration for a default that cannot be written once for a
// dialect, because the drivers that speak it do not spell it the same. The
// integer time format is the one payday needs: `sqlite3` says
// `_timefmt=unixepoch_nano` and `sqlite3-wasm` says
// `_time_integer_format=unix_nano`, and each is a parameter the other rejects
// -- sqlite3-wasm refuses a DSN with a parameter it does not know, so a
// default written for both is a page that does not open. `_txlock` is not here
// for the opposite reason: every SQLite driver spells it that way, so
// [DbConfig.Open] sets it for the dialect.
//
// Only a DSN with a scheme is touched, and a parameter already in it is kept.
func RegisterDsnDefault(driver string, key string, value string) {
	q, ok := dsnDefaults[driver]
	if !ok {
		q = map[string]string{}
		dsnDefaults[driver] = q
	}

	q[key] = value
}

// dsnPragmas holds the PRAGMAs each driver wants asked for when a configuration
// does not ask for them, by name.
var dsnPragmas = map[string]map[string]string{}

// RegisterDsnPragma records a `_pragma=name(value)` [DbConfig.Open] adds to a
// DSN opened with `driver` that asks for no PRAGMA called `name`.
//
// It is [RegisterDsnDefault] for the one parameter a DSN says more than once.
// `_pragma` is a list -- `?_pragma=foreign_keys(1)&_pragma=journal_mode(wal)`
// -- so "set unless the key is there" would set nothing: the key is in nearly
// every DSN, for some PRAGMA that has nothing to do with this one. What is
// asked is whether this PRAGMA is.
//
// It goes in ahead of the DSN's own, after an encryption key if there is one.
// That is the order the driver documents, and the reason for it is the PRAGMA
// this exists for: a busy timeout is what lets the ones after it wait for a
// lock rather than fail on it.
//
// Only a DSN with a scheme is touched, and a PRAGMA already in it is kept,
// however it is spelled: `busy_timeout(10000)`, `BUSY_TIMEOUT = 10000`.
func RegisterDsnPragma(driver string, name string, value string) {
	q, ok := dsnPragmas[driver]
	if !ok {
		q = map[string]string{}
		dsnPragmas[driver] = q
	}

	q[strings.ToLower(name)] = value
}

// pragmaName is the name a `_pragma` value asks for: `busy_timeout` of
// `busy_timeout(10000)` and of ` BUSY_TIMEOUT = 10000`.
func pragmaName(v string) string {
	if i := strings.IndexAny(v, "(="); i >= 0 {
		v = v[:i]
	}

	return strings.ToLower(strings.TrimSpace(v))
}

// keyPragmas are the PRAGMAs that have to come before every other one, since
// nothing can be read from an encrypted database until it has its key.
var keyPragmas = map[string]bool{"key": true, "hexkey": true, "textkey": true}

// Drivers lists the registered drivers in lexical order.
func Drivers() []string {
	return slices.Sorted(maps.Keys(dialects))
}

// DriverFor names a registered driver that speaks the given dialect, which is
// how a command that works on one kind of database only, such as `migrate`,
// finds what to open it with. The first one in lexical order is taken if more
// than one speaks it.
func DriverFor(dialect string) (string, bool) {
	for _, v := range Drivers() {
		if dialects[v] == dialect {
			return v, true
		}
	}

	return "", false
}

// Speaks answers which SQL this database speaks: [DbConfig.Dialect] when it was
// given, and otherwise what the driver was registered as speaking.
//
// Exported because a broker that rides the app's database is handed this config
// and has to know whether it can -- `LISTEN` is PostgreSQL's, and a deployment
// on SQLite needs a broker that is not the database. See [RegisterBroker].
func (c DbConfig) Speaks() (string, error) {
	if c.Dialect != "" {
		return c.Dialect, nil
	}

	v, ok := dialects[c.Driver]
	if !ok {
		return "", fmt.Errorf("unknown driver %q: it must be one of %v, or db.dialect must be given", c.Driver, Drivers())
	}

	return v, nil
}

// Open connects to the database and answers with the connection and the
// dialect it speaks.
//
// The template this came from answered with an `*ent.Client`, and this cannot:
// the client is generated into the app, from the app's own schema, and payday
// has no name for that type. Nor should it -- an app is free to be built on
// something other than ent, and a framework that returned one would have
// decided that for it.
//
// So the two things a client is made of are what comes back, and the app puts
// them together where the rest of its wiring is:
//
//	db, dialect, err := c.Db.Open(ctx)
//	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect, db)))
//
// The dialect is answered as well as the connection because it is not on the
// connection: `database/sql` knows the driver's name and nothing about what it
// speaks, and the migrations, which are SQL and not ent, need to be told.
//
// # It waits a moment for a database it cannot reach yet
//
// It pings before it answers, so that a deployment pointed at a database that
// is not there finds out at start, in the process that could not start, rather
// than at its first request. A ping that reached nothing -- refused, reset,
// timed out, a resolver that could not be asked, or PostgreSQL still starting
// -- is tried again for up to ten seconds first, each attempt said in the log
// `ctx` carries, because a database that cannot be reached for the first
// second of a pod's life is the ordinary case where a network policy is
// enforced (#192). Anything the database answered is returned at once: a wrong
// password, a database that does not exist, a certificate, a name that resolves
// to nothing, and every SQLite error. Why those numbers, and why they are
// constants and not settings, is written beside them (`reachWithin`).
//
// That is the first contact only. The connections `database/sql` makes after
// it are made as they always were, so a server that loses its database is told
// so by the statement that finds out.
//
// The caller owns the connection and must close it.
func (c DbConfig) Open(ctx context.Context) (*sql.DB, string, error) {
	if err := c.Validate(); err != nil {
		return nil, "", fmt.Errorf("db.%w", err)
	}

	dialect, err := c.Speaks()
	if err != nil {
		return nil, "", err
	}

	db, err := sql.Open(c.Driver, withDsnDefaults(c.Driver, writesImmediately(dialect, c.Dsn)))
	if err != nil {
		return nil, "", z.Err(err, "open")
	}
	if c.MaxOpenConns > 0 {
		db.SetMaxOpenConns(c.MaxOpenConns)
	}
	if c.MaxIdleConns > 0 {
		db.SetMaxIdleConns(c.MaxIdleConns)
	}

	// `sql.Open` connects to nothing, so this is the first contact, and the
	// one place the database is waited for.
	if err := reach(ctx, "db", db.PingContext); err != nil {
		db.Close()
		return nil, "", z.Err(err, "ping")
	}

	return db, dialect, nil
}

// writesImmediately adds `_txlock=immediate` to a SQLite DSN that does not say,
// because the default loses writes to a lock error no timeout can cover.
//
// # What goes wrong without it
//
// SQLite takes one writer at a time, and `database/sql` begins a transaction
// with `BEGIN DEFERRED`: the read lock is taken at the first statement and the
// write lock is asked for later. Two of those overlapping is the ordinary case
// for a server -- two RPCs, each reading a row and then writing it -- and it is
// the one case SQLite **will not wait** for. Both connections hold a read lock
// and both want to promote; waiting could deadlock, so SQLITE_BUSY comes back
// immediately and the busy handler is never invoked. `busy_timeout` covers
// every other kind of contention and cannot cover this one.
//
// What that produces is a write that fails under load and only under load, in
// whichever RPC happened to overlap, saying `database is locked` about a
// database that is working perfectly.
//
// Measured, over 480 read-then-write transactions from 8 connections:
//
//	dsn                        failed
//	as given                      108
//	journal_mode(WAL)             310   -- WAL is for readers, not this
//	_txlock=immediate               0
//
// `BEGIN IMMEDIATE` takes the write lock up front, where there is no snapshot
// to protect and so nothing to deadlock: the second transaction waits its turn
// through `busy_timeout` like every other kind of contention. Transactions
// begun `ReadOnly` are unaffected -- the driver leaves those deferred, so reads
// still run concurrently with each other.
//
// # Why here and not in the documentation
//
// Because it is not a thing an operator can be expected to know. `foreign_keys`
// and `busy_timeout` are properties of the database that a DSN asks for and a
// deployment can reason about; this is a property of how Go's `database/sql`
// begins a transaction, and getting it wrong produces a failure that looks like
// a load problem. An app that wants the old behaviour says `_txlock=deferred`
// and gets it.
//
// Only `file:` DSNs are touched. A bare path is a filename to SQLite, not a
// URI, so a query string appended to one becomes part of the name.
func writesImmediately(dialect, dsn string) string {
	return sqliteDefault(dialect, dsn, "_txlock", "immediate")
}

// withDsnDefaults adds what the driver registered with [RegisterDsnDefault] and
// [RegisterDsnPragma] and the DSN does not already say.
//
// A DSN with no scheme is left alone for the reason a bare path is: it is a
// filename to SQLite rather than a URI, so a query string appended to one
// becomes part of the name.
func withDsnDefaults(driver, dsn string) string {
	defaults := dsnDefaults[driver]
	pragmas := dsnPragmas[driver]
	if len(defaults) == 0 && len(pragmas) == 0 {
		return dsn
	}

	u, err := url.Parse(dsn)
	if err != nil || u.Scheme == "" {
		return dsn
	}

	q := u.Query()
	changed := false
	for _, k := range slices.Sorted(maps.Keys(defaults)) {
		if q.Has(k) {
			continue
		}

		q.Set(k, defaults[k])
		changed = true
	}
	for _, name := range slices.Sorted(maps.Keys(pragmas)) {
		vs := q["_pragma"]
		if slices.ContainsFunc(vs, func(v string) bool { return pragmaName(v) == name }) {
			continue
		}

		at := 0
		for at < len(vs) && keyPragmas[pragmaName(vs[at])] {
			at++
		}

		q["_pragma"] = slices.Insert(slices.Clone(vs), at, name+"("+pragmas[name]+")")
		changed = true
	}
	if !changed {
		return dsn
	}

	u.RawQuery = q.Encode()

	return u.String()
}

// sqliteDefault sets `key` on a SQLite `file:` DSN that does not have it.
func sqliteDefault(dialect, dsn, key, value string) string {
	if dialect != DialectSQLite || !strings.HasPrefix(dsn, "file:") {
		return dsn
	}

	u, err := url.Parse(dsn)
	if err != nil {
		return dsn
	}

	q := u.Query()
	if q.Has(key) {
		return dsn
	}

	q.Set(key, value)
	u.RawQuery = q.Encode()

	return u.String()
}
