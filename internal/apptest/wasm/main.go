//go:build js && wasm

// Command wasm is this app served from inside the page it serves.
//
// It is the same server the process runs: the same generated services, the same
// stack, the same wall generated from the same schema. Two things differ, and
// both are one line -- the database is SQLite in a Web Worker instead of a file
// or a socket, and calls arrive over a message port instead of HTTP/2.
//
// What that buys is why it exists at all. Somebody working on the front end
// does not start a backend and does not migrate anything. A sandbox of a tab's
// own is a new server and a new database at every reload, with nothing left
// over; one the tabs share keeps its database between visits, and the page
// starts it again when asked (`reset()`) or when the module is rebuilt --
// which the page decides, and tells this program in `PAYDAY_SANDBOX_DIR`, the
// one variable payday sets in its environment. Whatever else the page hands
// it (`start({ env })`) is the page's own configuration of its server, which
// this file as written does not read; a name starting `PAYDAY_SANDBOX_` is
// never one of those.
//
//	GOOS=js GOARCH=wasm go build -tags grpcnotrace -o web/app.wasm ./wasm
//
// The tag is gRPC's own, and what it drops is `golang.org/x/net/trace` -- an
// in-process ring buffer of recent RPCs, served at `/debug/requests` by a
// handler an app has to register. Three things make it dead weight here: it is
// off unless `grpc.EnableTracing` is set, nothing in this repository registers
// that handler, and the sandbox serves with `grpc-dgram` rather than
// `grpc.Server`, so the code is never on the path at all. It renders its page
// with `html/template`, which is most of the 1.4 MB the tag saves.
//
// It is very nearly what `pd sandbox init` writes, and deliberately so: the
// template's copy is compiled in CI's fresh-app job, after generation and
// dependency setup. A change to the shared wiring belongs in both files.
//
// # Why this is a second entry point and not a flag
//
// Nothing in payday's runtime is allowed to assume a file system, a listener or
// a network, and this file is what makes that a fact rather than an intention:
// it is built for a platform where none of the three exist. `cmd` is the other
// entry point, and the two assemble the same parts differently -- which is the
// whole reason the wiring is left visible in an app rather than hidden behind a
// Serve(cfg).
package main

import (
	"context"
	"log"
	"os"

	drpc "github.com/lesomnus/grpc-dgram"
	"github.com/lesomnus/grpc-dgram/transport/jsport"

	"github.com/lesomnus/otx/otxgrpc"
	"github.com/lesomnus/payday/asset"
	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/grpcx"

	// SQLite in a worker of its own. The other driver runs the engine on
	// wazero, which is a wasm runtime written in Go, so here it would be wasm
	// inside wasm.
	"github.com/lesomnus/payday/config/dbsqlite3wasm"

	"github.com/lesomnus/payday/internal/apptest/cmd"
	"github.com/lesomnus/payday/internal/apptest/sandbox"
)

func main() {
	ctx := context.Background()

	// Telemetry, before anything that logs.
	//
	// It is three calls and an app writes them itself -- see `cli.Telemetry`,
	// which is the same three on the other side. What they buy here is the
	// server's own log, in the browser's console, one line per call: `pretty`
	// defaults to the `console` output on Wasm, which is `mkot`'s writer
	// turning what a terminal would paint into what a console reads.
	//
	// Nothing is configured, because there is no file here to configure it
	// with and the defaults are what a sandbox wants.
	ctx, o, err := (&config.OtelConfig{}).Build(ctx, config.Service{
		Name:  cmd.Name,
		Scope: "github.com/lesomnus/payday/internal/apptest",
	})
	if err != nil {
		log.Fatal(err)
	}
	defer o.Shutdown(ctx)

	if err := o.Start(ctx); err != nil {
		log.Fatal(err)
	}

	// In memory, or kept in the origin's private file system: the page says
	// which, with the one variable payday starts this program with. It used
	// to be memory and nothing else, on the grounds that a sandbox that
	// remembered would be a sandbox somebody has to clear. The page clears it
	// now: it names a directory per generation of data, and `reset()` -- or a
	// module with a validator other than the one that made the data -- is a
	// new directory and an empty database, never a delete somebody has to
	// remember. See `dbsqlite3wasm.SandboxDir`.
	dir := os.Getenv(dbsqlite3wasm.SandboxDir)
	dsn, err := dbsqlite3wasm.SandboxDsn(dir)
	if err != nil {
		log.Fatal(err)
	}

	c := cmd.Config{
		Db: config.DbConfig{
			Driver: "sqlite3-wasm",

			// The leading slash in the memory one is load-bearing, and
			// `SandboxDsn` says why: without it the second connection in the
			// pool opens an empty database of its own, and the first thing it
			// is asked is the read that resolves the caller. So the page
			// answers `could not say who is calling` for a tenant that plainly
			// exists, on a call that is identical to the one beside it that
			// worked.
			Dsn: dsn,

			// One connection, because there is one of it.
			//
			// The engine is a single JS thread in a worker, so a second
			// connection buys no parallelism and costs the lock: this build has
			// no WAL, so a writer excludes everyone and the loser is told
			// SQLITE_BUSY. Waiting is not on offer either -- the driver's busy
			// handler would sleep on the very thread that has to deliver the
			// other connection's COMMIT, which is why it rejects `_busy_timeout`
			// outright. Measured here: eight concurrent adds, three landed.
			MaxOpenConns: 1,
		},

		// Named, because payday refuses a deployment that leaves it unsaid --
		// `memory` is right for one replica and silently wrong for two, so the
		// answer has to be written rather than defaulted. Here it is right by
		// construction: there is exactly one of this server and it is inside
		// the page.
		//
		// It was missing until this file was first loaded in a browser, and
		// nothing said so before then: the refusal happens at Build, which
		// nothing in CI reached -- `GOOS=js GOARCH=wasm go build` compiles a
		// main that is never run.
		Watch: config.WatchConfig{Broker: config.BrokerMemory},
	}

	// The files rows refer to, kept where the rows are. This app's schema has
	// files, and its gate does not build without a store to claim them in
	// (payday#413). There is no listener in a page; the page reaches the same
	// handler over the bridge below instead.
	//
	// In memory beside a database in memory, handed in because no file could
	// say it: a deployment that wrote `memory` would lose its files at its
	// first restart. Beside a kept one, flob's store in the origin's private
	// file system, in a directory of its own inside the generation's
	// (`dbsqlite3wasm.SandboxFiles`): the page removes that directory whole,
	// so a row and its bytes are kept, reset and removed together, and a kept
	// row never outlives its file -- which memory beside a kept database would
	// make the normal case after every reload.
	//
	// They were in the database (`assets.database`) until flob had a store for
	// that directory, which did the same job at a price: every upload a chunk
	// a statement and every download a chunk a query, through the one
	// connection the page's calls wait on, to a SQLite in another worker.
	//
	// The directory is one server's at a time. This waits a moment for the
	// last leader's worker to let go of it, and fails the start with the
	// reason if it does not.
	c.AssetStores, err = dbsqlite3wasm.SandboxFiles(ctx, dir)
	if err != nil {
		log.Fatal(err)
	}

	s, err := cmd.Build(ctx, c)
	if err != nil {
		log.Fatal(err)
	}
	defer s.Close()

	// The schema and the first rows, in one statement, from a script generated
	// by `sandbox` -- into a database that is empty, which in memory is every
	// one and kept is the first start of a generation; and the files' tables,
	// where the files are kept in tables, which here they are not.
	// `sandbox.Prepare` says how that is decided. Neither the schema nor the
	// rows are created here, and both used to be.
	//
	// The schema was `s.Ent.Schema.Create`, which is a migration engine asked to
	// bring a database that does not exist into line with a schema -- correct,
	// and it linked Atlas and an HCL parser into the page to decide something
	// that has one answer. The rows were 202 calls through this server to a
	// SQLite in another Worker, before the first frame, arriving at the same
	// database every time.
	//
	// Both still happen. They happen in `sandbox_test.go`, on this stack,
	// through this server -- the trail sees the writes, so what the page starts
	// with is a database somebody could have arrived at by using the app -- and
	// what is left here is executing what came out.
	//
	// A kept database made by another build is not a thing this has to read:
	// the page keeps, beside each generation, the validator of the module that
	// made it, and starts a new generation -- a new, empty directory -- for a
	// module with another. There is no migration in a page.
	if err := sandbox.Prepare(ctx, s); err != nil {
		log.Fatal(err)
	}

	// A server that is not gRPC's, taking the same services. That it can be
	// handed them at all is one widened signature upstream: RegisterServer
	// takes a grpc.ServiceRegistrar rather than a *grpc.Server.
	gw := jsport.NewGateway()

	// The interceptors the process serves with that a page has use for, because
	// the stack behind them is the same stack: `s.Walled` reads a frame and
	// refuses a request that has none, so a server registered without them
	// answers "who is asking?" to everything. `sandbox.Chain` says which and
	// why.
	//
	// This was missing until the page was first loaded in a browser, and it is
	// the sharpest of the three things that were: the sandbox compiled, linked,
	// started, and refused every call it was given. The chain is in `sandbox`
	// rather than here so that a test serves it natively, which nothing can do
	// with this file; `pd sandbox init` writes the same lines into an app's
	// own main.
	chain := sandbox.Chain(s, c)

	// The files, to the page: the handler the process mounts at
	// `assets.path`, served over the connection the calls take, since a page
	// has no listener. Each request on it is a call of
	// `/payday.AssetService/Upload` or `/Download` through the unary chain, as
	// over HTTP; the stream that carries it passes the stream interceptors by
	// (`asset.SkipBridge`), as the connection an HTTP request arrives on is
	// asked nothing either. Without it, a page's `AssetClient` given
	// `box.assets` is refused `unimplemented`, and says why.
	files := s.Files(ctx, grpcx.ChainUnary(chain.Unary))

	// One door of the server: the same services on the same `s`, so the same
	// data, behind the chain it is given.
	door := func(chain grpcx.Chain) *drpc.Server {
		srv := drpc.NewServer(gw,
			// The request log, which is the line per call in the console. It is
			// the same handler `grpcx` puts on the process's server; what differs
			// is that a message port has no `grpc.ServerOption`, so it is named
			// here rather than through `grpcx.ServerOptions`.
			drpc.WithStatsHandler(otxgrpc.NewServerLogger(o)),

			drpc.ChainUnaryInterceptor(chain.Unary...),
			drpc.ChainStreamInterceptor(asset.SkipBridge(chain.Stream...)...),
		)

		// The app's services and payday's ResourceService, as the process
		// assembles the second -- a search here is the one with no engine.
		if err := sandbox.Register(ctx, srv, s, c); err != nil {
			log.Fatal(err)
		}
		if files != nil {
			files.RegisterBridge(srv)
		}
		return srv
	}

	// Two of them (docs/conformance.md, "Doors"). The unnamed one is the app's,
	// `box.transport` in the page, and serves what the process serves. `dev` is
	// `box.dev`, with `Patch` and `Apply` open, for the developer panel.
	app := door(chain)
	gw.Door("dev", door(sandbox.DevChain(s)))

	// Publishing the entry point is the readiness signal, so nothing may be
	// published before the registration above is done -- and it blocks, because
	// a main that returns takes the instance down and the page sees its calls
	// start failing.
	log.Fatal(gw.Serve(ctx, app))
}
