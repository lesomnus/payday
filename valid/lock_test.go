package valid_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/protobuf-orm/ent/dialect"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/valid"
)

// keeper is a database that has PostgreSQL's advisory lock and nothing else:
// one lock, held by a session and let go of by it or with its connection. It is
// what shows on any machine how the lock is asked for and given back; that
// PostgreSQL does the same is the tests below it.
type keeper struct {
	mu      sync.Mutex
	holder  *session
	open    int
	asked   int
	failing string // what a statement that names it is answered with an error
	pooled  bool   // a session is not the one that asked, by the time it lets go
}

type session struct{ k *keeper }

func (k *keeper) Connect(context.Context) (driver.Conn, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.open++

	return &session{k}, nil
}

func (k *keeper) Driver() driver.Driver { return nil }

func (k *keeper) seen() (held bool, open int, asked int) {
	k.mu.Lock()
	defer k.mu.Unlock()

	return k.holder != nil, k.open, k.asked
}

func (s *session) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not here") }
func (s *session) Begin() (driver.Tx, error)           { return nil, errors.New("not here") }

func (s *session) Close() error {
	s.k.mu.Lock()
	defer s.k.mu.Unlock()
	s.k.open--
	if s.k.holder == s {
		s.k.holder = nil
	}

	return nil
}

func (s *session) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	s.k.mu.Lock()
	defer s.k.mu.Unlock()
	if s.k.failing != "" && strings.Contains(q, s.k.failing) {
		return nil, errors.New("failed")
	}

	ok := false
	switch {
	case strings.Contains(q, "pg_try_advisory_lock("):
		s.k.asked++
		if ok = s.k.holder == nil || s.k.holder == s; ok {
			s.k.holder = s
		}
	case strings.Contains(q, "pg_advisory_unlock("):
		if ok = s.k.holder == s && !s.k.pooled; ok {
			s.k.holder = nil
		}
	default:
		return nil, errors.New("not here: " + q)
	}

	return &one{v: ok}, nil
}

// one is a row of one column.
type one struct {
	v    bool
	done bool
}

func (r *one) Columns() []string { return []string{"ok"} }
func (r *one) Close() error      { return nil }
func (r *one) Next(vs []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done, vs[0] = true, r.v

	return nil
}

func keeping(t *testing.T) (*keeper, *sql.DB) {
	t.Helper()

	k := &keeper{}
	db := sql.OpenDB(k)
	t.Cleanup(func() { db.Close() })

	return k, db
}

// TestTheLockIsOneMigrationsAtATime: a second asks until the first lets go,
// says once that it waits, and keeps no connection while it does.
func TestTheLockIsOneMigrationsAtATime(t *testing.T) {
	x := require.New(t)
	k, db := keeping(t)
	ctx, said := logged(t)

	unlock, err := valid.Lock(ctx, db)
	x.NoError(err)
	x.Equal(1, db.Stats().InUse)

	second := make(chan error, 1)
	go func() {
		unlock, err := valid.Lock(ctx, db)
		if err == nil {
			unlock()
		}
		second <- err
	}()
	x.Eventually(func() bool { _, _, n := k.seen(); return n >= 3 && db.Stats().InUse == 1 }, 10*time.Second, time.Millisecond)
	select {
	case err := <-second:
		t.Fatalf("taken while it was held: %v", err)
	default:
	}

	unlock()
	x.NoError(<-second)
	held, _, _ := k.seen()
	x.False(held)
	x.Zero(db.Stats().InUse)

	vs := said()
	x.Len(vs, 1)
	x.Contains(vs[0]["msg"], "another process is migrating this database")
}

// TestAWaitForTheLockEndsWithItsContext, and says what it was waiting for.
func TestAWaitForTheLockEndsWithItsContext(t *testing.T) {
	x := require.New(t)
	k, db := keeping(t)

	unlock, err := valid.Lock(t.Context(), db)
	x.NoError(err)
	defer unlock()

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, err = valid.Lock(ctx, db)
	x.ErrorIs(err, context.DeadlineExceeded)
	x.ErrorContains(err, "another process that is migrating this database")
	held, _, _ := k.seen()
	x.True(held, "the first has it still")
}

// TestTheLockLeavesThePoolWhatItHad: of a pool limited to one connection the
// lock's own would be that one, and the migration would wait for it for ever.
func TestTheLockLeavesThePoolWhatItHad(t *testing.T) {
	for _, limit := range []int{0, 1, 3} {
		x := require.New(t)
		_, db := keeping(t)
		db.SetMaxOpenConns(limit)

		unlock, err := valid.Lock(t.Context(), db)
		x.NoError(err)

		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		conns := []*sql.Conn{}
		for range max(limit, 1) {
			conn, err := db.Conn(ctx)
			x.NoError(err, "as many as it had, limited to %d", limit)
			conns = append(conns, conn)
		}
		cancel()
		for _, conn := range conns {
			x.NoError(conn.Close())
		}

		unlock()
		x.Equal(limit, db.Stats().MaxOpenConnections)
	}
}

// TestALockThatCannotBeLetGoOfGoesWithItsConnection: left in the pool, the
// session would hold it for as long as the pool kept it. And one that was not
// held any more, which is what a pooler in transaction mode does, is said.
func TestALockThatCannotBeLetGoOfGoesWithItsConnection(t *testing.T) {
	for name, set := range map[string]func(k *keeper){
		"the statement fails": func(k *keeper) { k.failing = "pg_advisory_unlock" },
		"it is not held":      func(k *keeper) { k.pooled = true },
	} {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)
			k, db := keeping(t)
			ctx, said := logged(t)
			ctx, cancel := context.WithCancel(ctx)

			unlock, err := valid.Lock(ctx, db)
			x.NoError(err)
			set(k)
			cancel()
			unlock()

			held, open, _ := k.seen()
			x.False(held)
			x.Zero(open)
			vs := said()
			x.Len(vs, 1)
			x.Contains(vs[0]["msg"], "pooler in transaction mode")
		})
	}
}

// TestALockThatWasNotAnsweredIsNotKept: the database may have given it.
func TestALockThatWasNotAnsweredIsNotKept(t *testing.T) {
	x := require.New(t)
	k, db := keeping(t)
	k.failing = "pg_try_advisory_lock"

	_, err := valid.Lock(t.Context(), db)
	x.ErrorContains(err, "ask for the lock one migration of a database holds: failed")
	_, open, _ := k.seen()
	x.Zero(open)
}

// processes is `n` pools on one PostgreSQL schema of the test's own: a process
// each.
func processes(t *testing.T, n int) []*sql.DB {
	t.Helper()

	drv, dsn := pdtest.DB(t)
	if drv != "pgx" {
		t.Skipf("only PostgreSQL has the lock; set %s", pdtest.Postgres)
	}

	vs := make([]*sql.DB, n)
	for i := range vs {
		db, err := sql.Open(drv, dsn)
		require.NoError(t, err)
		t.Cleanup(func() { db.Close() })
		vs[i] = db
	}

	return vs
}

// TestTwoMigrationsAtOnceTakeTurns: each looks at the table and then changes
// it, as `Create` does. Beside each other both would find the column missing,
// and the second to add it would fail on a duplicate.
func TestTwoMigrationsAtOnceTakeTurns(t *testing.T) {
	x := require.New(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	dbs := processes(t, 2)

	at, added := atomic.Int32{}, atomic.Int32{}
	errs := make(chan error, len(dbs))
	for _, db := range dbs {
		mark := marking(t, db, dialect.Postgres)
		go func() {
			errs <- valid.Migrate(ctx, db, dialect.Postgres, "fleet", func(ctx context.Context) error {
				if at.Add(1) != 1 {
					return errors.New("another migration is running")
				}
				defer at.Add(-1)

				if err := mark(ctx); err != nil {
					return err
				}
				n := 0
				if err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns
					WHERE table_schema = current_schema() AND table_name = 'robot' AND column_name = 'serial'`).Scan(&n); err != nil {
					return err
				}
				time.Sleep(100 * time.Millisecond)
				if n > 0 {
					return nil
				}
				added.Add(1)
				_, err := db.ExecContext(ctx, `ALTER TABLE robot ADD COLUMN serial text NOT NULL`)

				return err
			})
		}()
	}
	for range dbs {
		x.NoError(<-errs)
	}
	x.EqualValues(1, added.Load())
	x.NoError(valid.Store(ctx, dbs[0], dialect.Postgres, "fleet"))
}

// TestAMigrationOnOneConnection: `db.max_open_conns: 1`, which the lock's own
// connection would use up; and the lock is let go of after, however it ended,
// so that another process migrates.
func TestAMigrationOnOneConnection(t *testing.T) {
	x := require.New(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	dbs := processes(t, 2)
	dbs[0].SetMaxOpenConns(1)

	stopped := errors.New("stopped")
	x.ErrorIs(valid.Migrate(ctx, dbs[0], dialect.Postgres, "fleet", func(context.Context) error { return stopped }), stopped)
	x.NoError(valid.Migrate(ctx, dbs[0], dialect.Postgres, "fleet", marking(t, dbs[0], dialect.Postgres)))
	x.Equal(1, dbs[0].Stats().MaxOpenConnections)
	x.NoError(valid.Migrate(ctx, dbs[1], dialect.Postgres, "fleet", marking(t, dbs[1], dialect.Postgres)))
}
