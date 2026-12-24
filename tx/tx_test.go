package tx_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/protobuf-orm/ent/dialect"
	entsql "github.com/protobuf-orm/ent/dialect/sql"
	"github.com/protobuf-orm/protoc-gen-orm-ent/runtime/enttx"
	"github.com/stretchr/testify/require"

	_ "github.com/lesomnus/payday/config/dbsqlite3"
	"github.com/lesomnus/payday/tx"
)

// server is the least a stack can be: something that writes, and that can be
// put on another driver.
type server interface {
	Add(ctx context.Context, name string) error
}

type rows struct{ drv dialect.Driver }

func (s rows) Add(ctx context.Context, name string) error {
	return s.drv.Exec(ctx, "INSERT INTO t (name) VALUES (?)", []any{name}, nil)
}

func (s rows) WithDriver(drv dialect.Driver) (server, error) { return rows{drv}, nil }

// fixed is a server that cannot be rebound.
type fixed struct{ rows }

func (fixed) WithDriver() {}

// open is a database with a table, and a second whose rows have to name one of
// the first by the time of the commit and not before.
func open(t *testing.T) (dialect.Driver, func() []string) {
	t.Helper()
	x := require.New(t)

	db, err := sql.Open("sqlite3", "file:"+t.TempDir()+"/t.db?_pragma=foreign_keys(1)")
	x.NoError(err)
	t.Cleanup(func() { db.Close() })
	_, err = db.Exec(`
		CREATE TABLE t (name TEXT PRIMARY KEY);
		CREATE TABLE u (t TEXT REFERENCES t (name) DEFERRABLE INITIALLY DEFERRED);
	`)
	x.NoError(err)

	return entsql.OpenDB(dialect.SQLite, db), func() []string {
		vs := []string{}
		rs, err := db.Query("SELECT name FROM t ORDER BY name")
		x.NoError(err)
		defer rs.Close()
		for rs.Next() {
			var v string
			x.NoError(rs.Scan(&v))
			vs = append(vs, v)
		}
		x.NoError(rs.Err())

		return vs
	}
}

func TestDo(t *testing.T) {
	t.Run("commits what f wrote, through the server and through the driver", func(t *testing.T) {
		x := require.New(t)
		drv, names := open(t)

		x.NoError(tx.Do(t.Context(), drv, server(rows{drv}), func(s server, drv dialect.Driver) error {
			x.True(dialect.InTx(drv))
			if err := s.Add(t.Context(), "a"); err != nil {
				return err
			}

			return rows{drv}.Add(t.Context(), "b")
		}))
		x.Equal([]string{"a", "b"}, names())
	})
	t.Run("an error rolls back, and is the one answered", func(t *testing.T) {
		x := require.New(t)
		drv, names := open(t)

		no := errors.New("no")
		err := tx.Do(t.Context(), drv, server(rows{drv}), func(s server, _ dialect.Driver) error {
			x.NoError(s.Add(t.Context(), "a"))
			return no
		})
		x.Equal(no, err)
		x.Empty(names())
	})
	t.Run("a panic rolls back, and goes on", func(t *testing.T) {
		x := require.New(t)
		drv, names := open(t)

		x.PanicsWithValue("no", func() {
			_ = tx.Do(t.Context(), drv, server(rows{drv}), func(s server, _ dialect.Driver) error {
				x.NoError(s.Add(t.Context(), "a"))
				panic("no")
			})
		})
		x.Empty(names())

		// And the connection is free to write with.
		x.NoError(rows{drv}.Add(t.Context(), "b"))
	})
	t.Run("a commit that fails is an error", func(t *testing.T) {
		x := require.New(t)
		drv, names := open(t)

		held := false
		err := tx.Do(t.Context(), drv, server(rows{drv}), func(s server, drv dialect.Driver) error {
			x.NoError(s.Add(t.Context(), "a"))
			x.NoError(drv.Exec(t.Context(), "INSERT INTO u (t) VALUES ('nobody')", []any{}, nil))
			held = true
			return nil
		})
		x.True(held, "every statement held, so what failed is the commit")
		x.ErrorContains(err, "FOREIGN KEY")
		x.Empty(names())
	})
	t.Run("a server that cannot be rebound is refused before f", func(t *testing.T) {
		x := require.New(t)
		drv, _ := open(t)

		err := tx.Do(t.Context(), drv, server(fixed{rows{drv}}), func(server, dialect.Driver) error {
			t.Error("f was called with a server outside the transaction")
			return nil
		})
		x.ErrorIs(err, enttx.ErrNotBindable)
	})
}

// TestDoInsideATransactionJoinsIt: the inner commit ends nothing, so what the
// inner one wrote falls with the outer one, and holds with it.
func TestDoInsideATransactionJoinsIt(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want []string
	}{
		{"and falls with it", errors.New("no"), []string{}},
		{"and holds with it", nil, []string{"inner", "outer"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)
			drv, names := open(t)

			err := tx.Do(t.Context(), drv, server(rows{drv}), func(s server, drv dialect.Driver) error {
				x.NoError(s.Add(t.Context(), "outer"))
				x.NoError(tx.Do(t.Context(), drv, s, func(s server, _ dialect.Driver) error {
					return s.Add(t.Context(), "inner")
				}))

				return tc.err
			})
			x.Equal(tc.err, err)
			x.Equal(tc.want, names())
		})
	}
}
