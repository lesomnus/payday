// Package sandbox is the database the page starts with, already made, and
// what the page serves on it: the chain a call passes through ([Chain]) and
// the services behind it ([Register]), here so that a test can serve them
// natively -- `wasm/main.go` compiles only for a page.
//
// It is one SQL script: the schema every table of this app needs, and the rows
// `sandbox_test.go` produced by running the real server against a real SQLite
// and writing down what came out. The page executes it and has an app.
//
// # Why a script and not `Schema.Create`
//
// Because `Schema.Create` is ent's migration engine, and ent's migration engine
// is Atlas -- which brings its own diff planner, all three of its SQL dialects,
// and the HCL parser those import for a schema language nothing here writes.
// Measured, that is 10.6 MB of what a browser has to download to see the
// sandbox, spent deciding what to do to a database that does not exist yet.
//
// There is nothing for a migration to decide here. The page's database is
// new, or it is one this build made -- the page starts a new, empty one for a
// module with another validator than the one that made the data -- so what
// the page wants is not "bring this in line" but "be this", once.
//
// # And why the rows are here too
//
// The page used to seed itself: a tenant, somebody in it, and 200 more so that
// a table has to be scrolled. Through the server, correctly -- the trail and
// the outbox have to see those writes, and a row put in behind the stack is a
// row the sandbox is lying about.
//
// That is 202 round trips to a SQLite in another Worker before the first frame,
// and the answer is the same every time. So they are made once, here, by the
// same stack through the same server -- and what the page does is one `EXEC`.
//
// # What keeps it true
//
// `TestTheScriptIsThisSchema`. The rows are a fixture and nothing compares
// them, but the schema is checked against what ent would create today, so a
// change to an entity fails here rather than in a browser:
//
//	PDTEST_UPDATE=1 go test -C internal/apptest ./sandbox/
//
// writes it again.
package sandbox

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"

	"github.com/lesomnus/payday/config/dbsqlite3wasm"

	"github.com/lesomnus/payday/internal/apptest/cmd"
)

// Script is the schema and the rows, as SQL.
//
// Exported because what a sandbox is made of is worth being able to print. What
// `pd sandbox init` writes into a new app is the schema half of it, in
// `wasm/schema`; the first rows there are written through the server.
//
//go:embed sandbox.sql
var Script string

// Load puts the sandbox's database into db.
//
// One `ExecContext` and not a statement at a time: the driver's EXEC loops the
// multi-statement tail itself, so this is a single round trip to the Worker for
// the whole script. Statement by statement it would be one per row, which is
// the cost this package exists to avoid.
func Load(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, Script); err != nil {
		return fmt.Errorf("execute the sandbox script: %w", err)
	}

	return nil
}

// Prepare makes s's database the page's: the script, into a database that is
// empty, and the files' tables, where its files are kept in the database
// (`assets.database`) -- flob's, made on every start as `cli.Migrate` makes
// them, and a no-op once they are there. `wasm/main.go` keeps them in a store
// that has no tables, in memory or in the generation's directory, and asks
// nothing of it here.
//
// Empty is every database in memory, and a kept one the first time a server
// starts on it. Asked once, before anything is made: a second start on a kept
// database finds the tables and loads nothing, and the script, which creates
// them, would refuse to. A database with some of the script in it is not a
// state this reads -- the script is one transaction, and the page starts a new
// generation over data no server came up on.
//
// Here rather than in `wasm/main.go` so that a test runs it natively, which
// nothing can do with that file.
func Prepare(ctx context.Context, s *cmd.Server) error {
	empty, err := dbsqlite3wasm.Empty(ctx, s.Db)
	if err != nil {
		return err
	}
	if empty {
		if err := Load(ctx, s.Db); err != nil {
			return err
		}
	}
	if s.Assets != nil {
		if err := s.Assets.Init(ctx); err != nil {
			return err
		}
	}

	return nil
}
