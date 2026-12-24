package valid

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"log/slog"
	"time"

	"github.com/lesomnus/otx/log"
)

// The lock one migration of a PostgreSQL database holds against another:
// `pg_try_advisory_lock(int, int)` with "pdmg" and 0, the same in every app.
//
// The two-key form is a space of its own, which PostgreSQL never confuses with
// `pg_advisory_lock(bigint)` -- the one ent's `Migrations.Apply` takes, inside
// this one -- and the first key is not the one `spinpg` keeps its leases
// under. An advisory lock is the database's and not a schema's, so two
// deployments in two schemas of one database take turns too: they wait for no
// reason but the wait, once each. Who holds it:
//
//	SELECT a.pid, a.client_addr, a.backend_start
//	FROM pg_locks l JOIN pg_stat_activity a USING (pid)
//	WHERE l.locktype = 'advisory' AND l.classid = 1885629799 AND l.objid = 0 AND l.objsubid = 2;
const (
	lockSpace int32 = 0x70646d67
	lockKey   int32 = 0
)

const (
	// lockRetry is how long a migration that finds another at work waits
	// before it asks again.
	lockRetry = 200 * time.Millisecond

	// unlockWithin is how long letting go may take before the connection is
	// closed instead, which lets go as well.
	unlockWithin = 10 * time.Second
)

// lock waits until no other process is migrating `db`, a PostgreSQL database,
// and answers with what lets the next one begin.
//
// It is the session's lock, so a process that dies holding it lets it go with
// its connection. It is asked for again and again, for as long as `ctx` lets
// it, and never waited for inside `pg_advisory_lock`: a statement that waits
// holds a snapshot, and the `CREATE INDEX CONCURRENTLY` of the migration it
// waits for would wait for that in turn. Between two asks the connection goes
// back to the pool, so a migration that waits keeps none.
//
// The one that holds the lock keeps its connection until the end, and the pool
// is let open one more meanwhile: under `db.max_open_conns: 1` the migration
// would otherwise wait for the connection its own lock is on, and never say so.
// Under the lock, so that two migrations of one pool do not each take the
// other's limit for the pool's.
func lock(ctx context.Context, db *sql.DB) (func(), error) {
	for said := false; ; {
		conn, err := tryLock(ctx, db)
		if err != nil {
			return nil, fmt.Errorf("ask for the lock one migration of a database holds: %w", err)
		}
		if conn != nil {
			limit := db.Stats().MaxOpenConnections
			if limit > 0 {
				db.SetMaxOpenConns(limit + 1)
			}

			return func() {
				if limit > 0 {
					db.SetMaxOpenConns(limit)
				}
				unlock(ctx, conn)
			}, nil
		}

		if !said {
			said = true
			log.From(ctx).InfoContext(ctx, "valid: another process is migrating this database; waiting for it")
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("wait for another process that is migrating this database: %w", ctx.Err())
		case <-time.After(lockRetry):
		}
	}
}

// tryLock is the connection that holds the lock now, and nil while another
// does.
func tryLock(ctx context.Context, db *sql.DB) (*sql.Conn, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}

	ok := false
	if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1, $2)`, lockSpace, lockKey).Scan(&ok); err != nil {
		// The database may have given it before the answer was lost.
		drop(conn)
		return nil, err
	}
	if !ok {
		return nil, conn.Close()
	}

	return conn, nil
}

// unlock lets go of the lock `conn` holds, whatever became of `ctx`.
//
// That it was not held any more is said and not failed: the migration is done
// by now, and what went wrong is that another could have run beside it.
func unlock(ctx context.Context, conn *sql.Conn) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), unlockWithin)
	defer cancel()

	ok := false
	err := conn.QueryRowContext(ctx, `SELECT pg_advisory_unlock($1, $2)`, lockSpace, lockKey).Scan(&ok)
	if err == nil && ok {
		conn.Close()
		return
	}

	// Back in the pool, a session that still held it would hold it for as
	// long as the pool kept the connection.
	drop(conn)
	log.From(ctx).WarnContext(ctx, "valid: the lock on the migration was gone before it was let go, so another process may have migrated beside this one: "+
		"its connection was lost, or `db.dsn` goes through a pooler in transaction mode, where a migration needs an address that reaches the database directly",
		slog.Any("err", err))
}

// drop closes `conn` for good, and does not give it back to the pool.
func drop(conn *sql.Conn) {
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	_ = conn.Close()
}
