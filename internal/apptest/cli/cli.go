// Package cli is this app's command line, and what only a process does.
//
// `cmd` is the wiring both entry points share -- `Build` is there, and the
// sandbox calls it to stand up the same server the process stands up. This
// package is everything on the other side of that: parsing arguments, the
// database engine a process opens, the language its Watch filters are
// evaluated in, and deciding what to do about the shape of a database that was
// already there.
//
// # Why a package and not a build tag
//
// Because the linker follows imports, and a blank import or a migration engine
// named in `cmd` is linked into the page whether the page can use it or not.
// Measured on this app: the wazero SQLite engine was 15 MB of the sandbox
// module and Atlas, which `entschema.Check` and `Schema.Create` reach, another
// 10.5 MB -- 26 MB of a 72 MB download, to answer questions a page never asks.
// CEL, which payday's generated code once brought into `cmd` through
// `payday/resource`, was another 10 MB (payday#163).
//
// Both were first fixed with `//go:build !js`, which worked and was wrong: a
// tag refuses to compile what would compile, and says nothing about why. What
// is actually true is that a process and a page need different things, and a
// package boundary is how Go says that. Nothing here is excluded from a build;
// the sandbox simply does not import it.
package cli

import (
	"context"
	"log/slog"
	"net"
	"slices"
	"time"

	"github.com/lesomnus/otx"
	"github.com/lesomnus/otx/log"
	"github.com/lesomnus/xli"
	"github.com/lesomnus/xli/cfg"
	"github.com/lesomnus/xli/flg"
	entschema "github.com/protobuf-orm/ent/dialect/sql/schema"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/pdcmd"
	"github.com/lesomnus/payday/rename"
	"github.com/lesomnus/payday/spin"
	"github.com/lesomnus/payday/valid"

	"github.com/lesomnus/payday/internal/apptest/cmd"
	entmigrate "github.com/lesomnus/payday/internal/apptest/internal/ent/migrate"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// Cmd is this app's own command line: what payday and xli supply, plus
// whatever the app has of its own.
//
// `config`, `config env` and `version` are the commands that run against a
// **deployment** rather than against a checkout, and every one of them needs
// something only the app can hand over. `config env` is the clearest: listing
// the variables a deployment can set means walking this struct, and the struct
// is the app's. `version` is payday's; the two `config` are xli's, beside what
// reads the configuration.
//
// `serve` is not among them and will not be. It is the one command whose body
// is the stack -- which layers, in which order, with the wall on which server
// -- and that is the most important thing a reader of an app can see.
func Cmd(c *cmd.Config) *xli.Command {
	l := cfg.New(cmd.Name, c)

	// `version` needs no configuration, and is what somebody runs to ask a
	// deployment whose configuration is wrong what build it is.
	version := pdcmd.NewCmdVersion()

	return &xli.Command{
		Name:  cmd.Name,
		Brief: "the app payday is tried against",

		Flags: flg.Flags{cfg.ConfigFlag()},

		Commands: []*xli.Command{
			version,
			cfg.NewCmdConfig(l),
			NewCmdServe(c),
			NewCmdSearch(c),
		},

		Handler: xli.Chain(cfg.Load(l, version), xli.RequireSubcommand()),
	}
}

// NewCmdServe is `<app> serve`.
//
// It is the app's own and not payday's, for the reason at the top of
// `cmd/config.go`: the body of this command is the stack, and a framework that
// supplied it would be hiding the one thing a reader of an app most needs to
// see.
func NewCmdServe(c *cmd.Config) *xli.Command {
	return &xli.Command{
		Name:  "serve",
		Brief: "answer requests",

		Handler: xli.OnRun(func(ctx context.Context, _ *xli.Command, next xli.Next) error {
			// Telemetry first, because everything after it logs. What
			// `Build` answers with is a context carrying the providers, and
			// what reads them is `grpcx` -- so a server built on a context
			// this did not touch traces and logs into providers that discard.
			ctx, done, err := Telemetry(ctx, c)
			if err != nil {
				return err
			}
			defer done()

			s, err := cmd.Build(ctx, *c)
			if err != nil {
				return err
			}
			defer s.CloseWithin(ctx)

			// The database, before anything is served on it.
			//
			// payday owns some of this app's schema, so a field added to a
			// holder there arrives in `internal/ent` the next time this app
			// generates -- and nothing about that is loud. It compiles, the
			// tests pass against a database the tests just created, and the
			// first sign of trouble is a column that is not there in the one
			// handler that reads it.
			//
			// So one of the two happens here, and which one is the operator's
			// to say. `db.migrate: true` hands the serving process the right to
			// alter tables, which is right for development and is a thing to
			// decide on purpose; anything else and the shapes have to agree
			// already.
			if c.Db.Migrate {
				if err := Migrate(ctx, s); err != nil {
					return err
				}
			} else if err := valid.Store(ctx, s.Db, s.Dialect, pd.App); err != nil {
				// What the store says of itself, before its shape: whose it is,
				// and which payday migrated it. Of another app's database the
				// shape says only that every table is missing.
				return err
			} else if err := entschema.Check(ctx, s.Db, s.Dialect, entmigrate.Tables); err != nil {
				return err
			} else if err := valid.Columns(ctx, s.Db, s.Dialect, entmigrate.Tables); err != nil {
				// A column nothing writes that takes no row without a value
				// is refused, where an invalid index below is served over: it
				// is not a cost to every write but the end of every write to
				// its table, and a server that starts on it fails in whichever
				// handler writes there first.
				return err
			} else if err := s.Assets.Check(ctx); err != nil {
				// And the files' tables, where they are kept in this database
				// (`assets.database`): made by the migration as this app's
				// are, and asked after them, so that a database that is not
				// this build's at all is told so first. Refused, as a missing
				// column is: served, the first upload would be what found out.
				return err
			} else if err := valid.Indexes(ctx, s.Db, s.Dialect, entmigrate.Tables); err != nil {
				// An index PostgreSQL left invalid is said, and served over.
				// It costs every write and the reads that wanted it, which is
				// a thing to fix and not a reason to stop serving: refused
				// here, the next restart would be an outage until somebody
				// had built it again. Migrating is what refuses it.
				log.From(ctx).WarnContext(ctx, "db: serving over an index PostgreSQL left invalid", slog.Any("err", err))
			}

			l, err := net.Listen("tcp", c.Server.ListenAddr())
			if err != nil {
				return err
			}

			log.From(ctx).InfoContext(ctx, "grpc", slog.String("addr", l.Addr().String()))

			// Which process of the deployment runs the loops only one of them
			// may -- the sweeps, the outbox drain -- named rather than defaulted
			// for the reason the broker is: the default would be right for one
			// replica and silently wrong for two. Built on this command's
			// context, so that what it says later -- a hold lost with its
			// connection -- is in this process's log.
			lease, err := c.Spin.Build(ctx, c.Db)
			if err != nil {
				return err
			}

			// The background work and the server, together: whichever stops
			// first stops the other, and both within what `cmd` says a stop
			// takes.
			return cmd.Beside(ctx,
				func(ctx context.Context) error {
					return spin.Run(ctx, slices.Values(s.Spin), spin.WithLease(lease))
				},
				func(ctx context.Context) error { return s.Serve(ctx, *c, l) },
			)
		}),
	}
}

// Migrate brings the database s runs on into the shape this app's schema says.
//
// It is here rather than on `cmd.Server` because this is the call that links
// the migration engine, and `cmd` is what the sandbox imports. The page does
// not migrate: it executes a script that is already the answer, which is what
// `sandbox` is for.
//
// The tables, columns and indexes an earlier build made under another name
// are moved to this build's first: a migration finds each by name and drops
// none. A table it does not find -- an entity's the schema renamed
// (`formerly`) -- it makes again, empty, and the rows stay in the old one; a
// column it adds, empty, beside the old one -- every row written before then
// reads as never having had a value, and on SQLite a table whose index names
// the column is made again without the old one at all -- and an index it
// makes again, from every row, beside the old one. The tables go first, since
// a column and an index are looked for on their table by the name it has now.
// See `rename`.
//
// And for the same reason an index this build declares that PostgreSQL left
// invalid -- a build of it `CONCURRENTLY` that did not finish -- is refused
// before anything is made: found by its name, it would be taken for made, and
// read by nothing from then on. So is a column an earlier build declared and
// this one does not, where it takes no row without a value: left where it is,
// it refuses every row written to its table after. See `valid`.
//
// The files' tables are made here too, where the files are kept in this
// database (`assets.database`): at the moment this app's are, and by the
// process that may make them, which is not every one that serves.
//
// All of it runs inside `valid.Migrate`, which refuses a store a newer payday
// wrote, or another app's, before anything is touched, and writes on the store
// that this payday migrated it once everything is in place.
func Migrate(ctx context.Context, s *cmd.Server) error {
	return valid.Migrate(ctx, s.Db, s.Dialect, pd.App, func(ctx context.Context) error { return migrate(ctx, s) })
}

// migrate is what [Migrate] does to the tables.
func migrate(ctx context.Context, s *cmd.Server) error {
	if err := rename.Tables(ctx, s.Db, s.Dialect, pd.TableRenames); err != nil {
		return err
	}
	if err := rename.Columns(ctx, s.Db, s.Dialect, pd.ColumnRenames); err != nil {
		return err
	}
	if err := rename.Indexes(ctx, s.Db, s.Dialect, pd.IndexRenames); err != nil {
		return err
	}
	if err := valid.Indexes(ctx, s.Db, s.Dialect, entmigrate.Tables); err != nil {
		return err
	}
	if err := valid.Columns(ctx, s.Db, s.Dialect, entmigrate.Tables); err != nil {
		return err
	}

	if err := entmigrate.NewSchema(s.Drv).Create(ctx); err != nil {
		return err
	}
	if s.Assets != nil {
		return s.Assets.Init(ctx)
	}

	return nil
}

// Telemetry builds what this app's `otel:` describes and puts it on the
// context, answering with that context and what shuts it down.
//
// It is written here rather than done by payday, and that is the same decision
// `cmd/serve.go` makes about the stack: the order is load-bearing and belongs
// where it can be read. `Build` answers with a **new context**, and everything
// that logs, traces or measures reads the providers off it -- so this has to
// happen before `cmd.Build`, and a reader has to be able to see that it does.
//
// What it costs to leave out is silence. `grpcx` puts a request logger on every
// server from `otx.From(ctx)`, and `otx.From` answers a context carrying
// nothing with the OpenTelemetry globals, which discard. The app serves, the
// calls succeed, and there is no log. `grpcx` says so once on stderr now, which
// is the only place left that still works.
func Telemetry(ctx context.Context, c *cmd.Config) (context.Context, func(), error) {
	ctx, o, err := c.Otel.Build(ctx, config.Service{
		Name: cmd.Name,

		// The Go package instruments are created from. Without it an
		// instrument is attributed to whichever library happened to make it,
		// and a dashboard groups by the name of a dependency.
		Scope: "github.com/lesomnus/payday/internal/apptest",
	})
	if err != nil {
		return nil, nil, err
	}

	if err := o.Start(ctx); err != nil {
		return nil, nil, err
	}

	// Shutdown and not ForceFlush: shutting the providers down is what flushes
	// the last batch, and a process that exits without it loses whatever that
	// batch held.
	return ctx, func() { stopTelemetry(ctx, o) }, nil
}

// TelemetryGrace is how long what was logged, traced and measured last may take
// to be sent once everything else has stopped. A second, because it comes after
// `cmd.ShutdownLimit` and `cmd.CloseGrace`, and `docker stop` waits ten for all
// of it: a collector that does not answer costs the last batch, and not the exit.
//
// That is with the exporter's queue, which is the default. With it turned off
// there is no last batch: each line waits on the collector as it is written, for
// the exporter's `timeout`, and nothing here bounds that.
const TelemetryGrace = time.Second

// stopTelemetry sends what `o` still holds and shuts it down.
//
// Not with `ctx` as it is: a process that is told to stop is told by that
// context ending, so by now it is done, and an exporter handed a context that is
// done gives up what it was holding -- which is everything said about the stop.
func stopTelemetry(ctx context.Context, o *otx.Otx) {
	last, cancel := context.WithTimeout(context.WithoutCancel(ctx), TelemetryGrace)
	defer cancel()
	o.Shutdown(last)
}
