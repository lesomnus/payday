package sandbox

import (
	"context"
	"errors"

	"google.golang.org/grpc"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/gate"
	"github.com/lesomnus/payday/grpcx"
	"github.com/lesomnus/payday/pdpb"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/cmd"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// Chain is what a call on the page's `app` door passes through: [DevChain], and
// then what the deployment closes, which for a sandbox that configures nothing
// is `Patch` and `Apply`. So a screen that works in the page works against the
// process, which closes them at the same place, last, once the caller and the
// policy have been asked.
func Chain(s *cmd.Server, c cmd.Config) grpcx.Chain {
	return DevChain(s).WithUnary(grpcx.ClosedUnary(c.Server.Closed(pd.GeneralWrite)))
}

// DevChain is what a call on the page's `dev` door passes through, in the order
// it passes: everything [Chain] asks, and nothing closed. It is for the
// developer panel, and a real server has no such door. What the schema closes
// is refused behind it all the same, by a layer of the stack (`pd.Closed`).
//
// Here rather than written out in `wasm/main.go`, which is where `pd sandbox
// init` writes it into an app, because that file compiles only for a page and
// so nothing but a browser ever runs it. A chain kept here is the one
// `serve_test.go` serves natively, and a line taken out of it is a test that
// fails rather than a page that is wrong in a way only somebody looking at it
// sees.
//
// The same three the process serves with, for the reasons each has there:
//
//   - Who is calling. `s.Walled` reads a frame and refuses a request that has
//     none, so a server registered without it answers "who is asking?" to
//     everything. `Plain` believes what the caller writes, which is what a
//     sandbox is -- there is nobody else in the page to lie to. What is served
//     to nobody is [cmd.Server.Public], the value [cmd.Server.Resources] tells
//     the guard, as the process's chain is.
//   - The gate, with the app's own policy: what a caller may do and which
//     tenants they see is the same question in the page as anywhere.
//   - What publishes a call's changes once it has answered. The recorder notes
//     each change into the call that made it, and this is what hands them to
//     the broker afterwards; without it a write in the page publishes nothing,
//     and every Watch here -- an entity's, and `ResourceService`'s -- opens,
//     says it is ready and then sends nothing, ever. That is the stream
//     `watch.ErrNoBroker` was made to stop: one that looks healthy and is
//     silent. The broker is the page's own memory, and one page is one
//     server, which is exactly what that broker is right for.
//
// What the process has and this does not: no access record, whose writer is a
// loop of [cmd.Server.Spin] and the page runs none of them; and no limiter and
// no deadline -- one person, one page.
func DevChain(s *cmd.Server) grpcx.Chain {
	r := cmd.Resolver(s.Ungated)

	return grpcx.Chain{}.
		WithUnary(auth.InterceptorUnary(pd.App, auth.Plain(), r, s.Public)).
		WithStream(auth.InterceptorStream(pd.App, auth.Plain(), r, s.Public)).
		With(gate.Interceptor(s.Policy)).
		With(s.Watch.Interceptor())
}

// Register puts on `r` what the page serves: every service of this app, and
// payday's `ResourceService` -- what changed, as a stream, and a search.
//
// `ResourceService` is [cmd.Server.Resources], the very assembly the process
// serves, so a row a search or a stream answers in the page is held to what it
// is held to there: the guard is `c.Server.Guard(s.Policy)`, the policy the
// gate above asks, told `s.Public`, what the chain above serves to nobody. Its search is given no engine, and a server handed one is
// refused: the page is always the search that reads each type's List, which is
// what a sandbox of a few hundred rows wants and the only one it can have --
// an engine is a service somewhere else, and a page that reached one would be
// a sandbox whose answers depend on what that holds. Its Watch serves no
// filter: the page links no language for one (`cli/filter.go`), and a filter
// is refused `Unimplemented` rather than ignored.
//
// `ctx` is the page's own, the one its telemetry was built into: what a search
// has to say goes to the logger it carries, which in a page is the browser's
// console.
func Register(ctx context.Context, r grpc.ServiceRegistrar, s *cmd.Server, c cmd.Config) error {
	if s.SearchEngine() != nil {
		return errors.New("the sandbox searches with no engine, and this server was given one")
	}

	app.RegisterServer(r, s.Walled)

	resources, err := s.Resources(ctx, c)
	if err != nil {
		return err
	}
	pdpb.RegisterResourceServiceServer(r, resources)

	return nil
}
