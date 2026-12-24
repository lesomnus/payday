package cli

import (
	"context"

	"github.com/lesomnus/xli"
	entsql "github.com/protobuf-orm/ent/dialect/sql"

	"github.com/lesomnus/payday/internal/apptest/cmd"
)

// NewCmdMigrate is `<app> migrate`: [Migrate], and nothing served.
//
// It is what runs before a server that may not alter tables (`db.migrate`
// off): an init container, or somebody at a terminal. It opens the database
// and not the rest of what `cmd.Build` does, so it needs none of the keys,
// the broker or the directories a server is given.
func NewCmdMigrate(c *cmd.Config) *xli.Command {
	return &xli.Command{
		Name:  "migrate",
		Brief: "bring the database into this build's shape",

		Handler: xli.OnRun(func(ctx context.Context, self *xli.Command, next xli.Next) error {
			// For the log: a migration says there that it waits for another.
			ctx, done, err := Telemetry(ctx, c)
			if err != nil {
				return err
			}
			defer done()

			db, dialect, err := c.Db.Open(ctx)
			if err != nil {
				return err
			}
			defer db.Close()

			s := &cmd.Server{Db: db, Drv: entsql.OpenDB(dialect, db), Dialect: dialect}
			if c.Assets.Database {
				// The files' tables, which are in this database too.
				if s.Assets, err = c.Assets.In(db, dialect); err != nil {
					return err
				}
			}
			if err := Migrate(ctx, s); err != nil {
				return err
			}

			self.Printf("the database is in this build's shape\n")

			return nil
		}),
	}
}
