package valid

import (
	"context"
	"database/sql"
)

// Step is [step], for a test to register one of its own.
type Step = step

// Steps are the steps this payday has.
var Steps = steps

// Lock is [lock].
var Lock = lock

// MigrateAt is [Migrate] as a payday whose format is `format` and whose steps
// are `vs` runs it.
func MigrateAt(ctx context.Context, db *sql.DB, d string, app string, format int, vs map[int]Step, do func(ctx context.Context) error) error {
	return migrate(ctx, db, d, app, format, vs, do)
}

// StoreAt is [Store] as a payday whose format is `format` asks it.
func StoreAt(ctx context.Context, db *sql.DB, d string, app string, format int) error {
	return store(ctx, db, d, app, format)
}
