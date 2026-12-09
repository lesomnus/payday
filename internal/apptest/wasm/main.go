//go:build js && wasm

// Command wasm is this app served from inside the page it serves.
//
// It is the same server the process runs: the same generated services, the same
// stack, the same wall generated from the same schema. Two things differ, and
// both are one line -- the database is SQLite in a Web Worker instead of a file
// or a socket, and calls arrive over a message port instead of HTTP/2.
//
// What that buys is why it exists at all. A browser reload restarts the whole
// server: new instance, new database, nothing left over. Somebody working on
// the front end does not start a backend, does not migrate anything, and does
// not have to remember what state they left it in.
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

	"github.com/lesomnus/flob"
	drpc "github.com/lesomnus/grpc-dgram"
	"github.com/lesomnus/grpc-dgram/transport/jsport"

	"github.com/lesomnus/otx/otxgrpc"
	"github.com/lesomnus/payday/config"

	// SQLite in a worker of its own. The other driver runs the engine on
	// wazero, which is a wasm runtime written in Go, so here it would be wasm
	// inside wasm.
	_ "github.com/lesomnus/payday/config/dbsqlite3wasm"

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

	// Held in memory rather than in OPFS, which is the decision that makes a
	// reload a fresh server. A sandbox that remembered would be a sandbox
	// somebody has to clear.
	c := cmd.Config{
		Db: config.DbConfig{
			Driver: "sqlite3-wasm",

			// The leading slash is load-bearing. `file:sandbox` is a *relative*
			// name to the memdb VFS, and a relative name is resolved per
			// connection: the second one in the pool opens its own empty
			// database, and the first thing it is asked is the read that
			// resolves the caller. So the page answers `could not say who is
			// calling` for a tenant that plainly exists, on a call that is
			// identical to the one beside it that worked.
			Dsn: "file:/sandbox?vfs=memdb",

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

		// The files rows refer to, in memory as the database is, and handed in
		// here because no file could say it: a deployment that wrote `memory`
		// would lose its files at its first restart. This app's schema has
		// files, and its gate does not build without a store to claim them
		// in (payday#413). There is no listener in a page, so nothing is
		// uploaded to it: a file is written `embedded`, inside the call.
		AssetStores: flob.NewMemStores(),
	}
	s, err := cmd.Build(ctx, c)
	if err != nil {
		log.Fatal(err)
	}
	defer s.Close()

	// The schema and the first rows, in one statement, from a script generated
	// by `sandbox`. Neither is created here, and both used to be.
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
	if err := sandbox.Load(ctx, s.Db); err != nil {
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
	chain := sandbox.Chain(s)
	srv := drpc.NewServer(gw,
		// The request log, which is the line per call in the console. It is
		// the same handler `grpcx` puts on the process's server; what differs
		// is that a message port has no `grpc.ServerOption`, so it is named
		// here rather than through `grpcx.ServerOptions`.
		drpc.WithStatsHandler(otxgrpc.NewServerLogger(o)),

		drpc.ChainUnaryInterceptor(chain.Unary...),
		drpc.ChainStreamInterceptor(chain.Stream...),
	)

	// The app's services and payday's ResourceService, as the process
	// assembles the second -- a search here is the one with no engine.
	if err := sandbox.Register(ctx, srv, s, c); err != nil {
		log.Fatal(err)
	}

	// Publishing the entry point is the readiness signal, so nothing may be
	// published before the registration above is done -- and it blocks, because
	// a main that returns takes the instance down and the page sees its calls
	// start failing.
	log.Fatal(gw.Serve(ctx, srv))
}
