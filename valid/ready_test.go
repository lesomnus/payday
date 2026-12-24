package valid_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/protobuf-orm/ent/dialect"
	entsql "github.com/protobuf-orm/ent/dialect/sql"
	entschema "github.com/protobuf-orm/ent/dialect/sql/schema"
	entfield "github.com/protobuf-orm/ent/schema/field"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/valid"
)

// cells is a schema of one table, and what makes it.
func cells(db *sql.DB, d string) ([]*entschema.Table, func(ctx context.Context) error) {
	id := &entschema.Column{Name: "id", Type: entfield.TypeInt64}
	alias := &entschema.Column{Name: "alias", Type: entfield.TypeString}
	tables := []*entschema.Table{{
		Name:       "cell",
		Columns:    []*entschema.Column{id, alias},
		PrimaryKey: []*entschema.Column{id},
		Indexes:    []*entschema.Index{{Name: "cell_alias", Unique: true, Columns: []*entschema.Column{alias}}},
	}}

	return tables, func(ctx context.Context) error {
		m, err := entschema.NewMigrate(entsql.OpenDB(d, db))
		if err != nil {
			return err
		}

		return m.Create(ctx, tables...)
	}
}

// TestReadyIsEveryCheck: each thing a server is not to start on is refused
// with the error of the check that finds it, the mark before the shape and the
// shape before the columns.
func TestReadyIsEveryCheck(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	db, d := open(t)
	tables, create := cells(db, d)
	ready := func() error {
		warnings, err := valid.Ready(ctx, db, d, "fleet", tables)
		x.Empty(warnings)
		return err
	}

	x.ErrorIs(ready(), valid.ErrNotMigrated)

	x.NoError(valid.Migrate(ctx, db, d, "fleet", marking(t, db, d)))
	x.ErrorIs(ready(), entschema.ErrDrift)

	x.NoError(create(ctx))
	x.NoError(ready())

	exec(t, db, `ALTER TABLE cell ADD COLUMN kept text NOT NULL`)
	x.ErrorIs(ready(), valid.ErrUnknownRequired)

	exec(t, db, `UPDATE storemark SET app = 'roster'`)
	x.ErrorIs(ready(), valid.ErrOtherApp)
}

// TestReadyWarnsOfAnIndexThatIsNotValid: a server serves over one.
func TestReadyWarnsOfAnIndexThatIsNotValid(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	db := postgres(t)
	tables, create := cells(db, dialect.Postgres)

	x.NoError(valid.Migrate(ctx, db, dialect.Postgres, "fleet", func(ctx context.Context) error {
		if err := marking(t, db, dialect.Postgres)(ctx); err != nil {
			return err
		}

		return create(ctx)
	}))
	exec(t, db, `DROP INDEX cell_alias`, `INSERT INTO cell (id, alias) VALUES (1, 'a'), (2, 'a')`)
	_, err := db.ExecContext(ctx, `CREATE UNIQUE INDEX CONCURRENTLY cell_alias ON cell (alias)`)
	x.Error(err, "two rows are equal")

	warnings, err := valid.Ready(ctx, db, dialect.Postgres, "fleet", tables)
	x.NoError(err)
	x.Len(warnings, 1)
	x.ErrorIs(warnings[0], valid.ErrInvalid)
}
