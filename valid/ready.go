package valid

import (
	"context"
	"database/sql"
	"errors"

	entschema "github.com/protobuf-orm/ent/dialect/sql/schema"
)

// Ready is what a server that does not migrate asks of `db` before it serves,
// in one call: a check payday adds later is made by every app that calls this,
// with the version that brings it.
//
// `app` is the app's `pd.App` and `tables` its `entmigrate.Tables`. In order,
// and the first that refuses is the error:
//
//   - [Store]: whose store it is, and which payday migrated it. First, since
//     of another app's database the shape says only that every table is
//     missing.
//   - `entschema.Check`: that no table, column or index the schema declares is
//     missing.
//   - [Columns]: that no column nothing writes refuses every row of its table.
//     Refused, since a server that starts on one fails in whichever handler
//     writes there first.
//   - [Indexes]: an index PostgreSQL left invalid, which is a warning and no
//     error; see the package's "A server that serves over one".
//
// The warnings are what to say in the log and serve over. It writes nothing.
// What is the app's own to ask -- `Assets.Check`, a table made beside the
// schema -- it asks after this.
//
// It adds nothing to a sandbox, which links this package for [Migrate] and
// does not call this: the import of ent's migration package is there already,
// for the tables' type, and what only `entschema.Check` reaches the linker
// leaves out.
func Ready(ctx context.Context, db *sql.DB, d string, app string, tables []*entschema.Table) (warnings []error, err error) {
	if err := Store(ctx, db, d, app); err != nil {
		return nil, err
	}
	if err := entschema.Check(ctx, db, d, tables); err != nil {
		return nil, err
	}
	if err := Columns(ctx, db, d, tables); err != nil {
		return nil, err
	}

	switch err := Indexes(ctx, db, d, tables); {
	case errors.Is(err, ErrInvalid):
		warnings = append(warnings, err)
	case err != nil:
		return nil, err
	}

	return warnings, nil
}
