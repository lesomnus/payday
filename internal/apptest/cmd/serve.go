package cmd

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/lesomnus/otx/log"
	"github.com/protobuf-orm/ent/dialect"
	entsql "github.com/protobuf-orm/ent/dialect/sql"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/tap"

	"github.com/lesomnus/payday/access"
	"github.com/lesomnus/payday/asset"
	"github.com/lesomnus/payday/audit"
	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/entitle"
	"github.com/lesomnus/payday/gate"
	"github.com/lesomnus/payday/grpcx"
	"github.com/lesomnus/payday/meter"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/resource"
	"github.com/lesomnus/payday/search"
	"github.com/lesomnus/payday/trail"
	"github.com/lesomnus/payday/watch"
	"github.com/lesomnus/payday/web"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/internal/ent"
	"github.com/lesomnus/payday/internal/apptest/server/bare"
	"github.com/lesomnus/payday/internal/apptest/server/core"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// Server is a built app: the database it runs on and the two stacks it answers
// through.
type Server struct {
	Db  *sql.DB
	Ent *ent.Client

	// Drv is what the client was built on, kept because a transaction is begun
	// on a driver and a `*ent.Client` does not hand out the one it holds: what
	// a migration runs on, and what an RPC of the app's own that writes several
	// rows as one puts a stack onto (`enttx.Rebind`).
	Drv dialect.Driver

	// Dialect is what that driver speaks, which `Open` worked out and nothing
	// else can. It is kept because the guard below needs it, and re-deriving it
	// from the configuration would be a second answer to a question already
	// answered.
	Dialect string

	// Watch is what a change is published to once the call that made it has
	// answered. The broker is named rather than defaulted: the one that
	// publishes in this process is right for one replica and **silently wrong**
	// for two, since a subscriber on one never hears about a write on another.
	Watch *watch.Watch

	// Walled is what a caller reaches, and Ungated is what the deployment does
	// its own work through -- putting the first tenant there, working out who
	// is calling. Neither is a privilege anybody holds: the second is a server
	// instance somebody was handed, so going around the wall is a line of
	// wiring a reader can find rather than a rule that opens up whenever
	// nobody is asking.
	Walled  app.Server
	Ungated app.Server

	// Auth is how a credential is read, and nothing here is [auth.Plain].
	//
	// It is set after [Build] rather than being one of its arguments, because
	// what reads a credential is often built from what [Build] made -- a
	// session handler needs a store, and a store is a table in this database.
	Auth auth.Handler

	// Public is which methods are served to a caller with no credential: the
	// one value the authentication interceptor ([Server.Grpc], and the
	// sandbox's chain) and the guard ([Server.Resources]) are both given.
	// [Build] sets it to [auth.PublicDefault] -- health and reflection, which
	// say nothing of what is in here -- and nil is no method at all.
	//
	// Both, because a method is dispatched and read under two names. The
	// interceptor decides a caller with no credential of the method gRPC
	// dispatched, and the guard of each read a cross-type RPC makes inside it
	// -- each row a `ResourceService/Watch` sends, by its type's Get; each
	// type a `ResourceService/Search` reads, by its List -- which no
	// interceptor saw. Making `/payday.ResourceService/Watch` public says so
	// of the stream; a row of a type is then sent to nobody only where its
	// Get is named here too. Handed to each as a value of its own, the two
	// would come to disagree: the stream answering nobody what no call would,
	// or a stream opened to nobody and never sent anything.
	Public auth.Public

	// Accounts says which credentials name an **account** rather than a holder
	// (payday#184): one of an identity provider's directory, which signs in
	// once and is a member of every tenant it has a holder in. Such a call is
	// served as its membership of the tenant it names in [TenantHeader], or its
	// only one, and `HolderService.Memberships` as the account itself; see
	// `pd.AccountResolver`.
	//
	// Nil is none, which is what this app is until a deployment says what its
	// sessions are: payday keeps none, so which credentials name accounts is
	// the app's to say -- a session minted for an account, a token an identity
	// provider issued. Every credential is then a holder's, as before.
	Accounts func(auth.Identity) bool

	// Policy is what a caller may do and which tenants they may see, and nil is
	// the answer payday gives on its own: their own tenant and nothing more.
	//
	// A field beside [Server.Auth] because they are the pair -- who is calling,
	// and what that means here -- and because the two places it has to be
	// installed are not one place. `gate.Interceptor` covers the calls gRPC
	// dispatches; `c.Server.Guard` covers the rows a Watch sends, each read for
	// its subscriber as the Get of its kind would be, which gRPC never
	// dispatched and would otherwise be authorised as the stream rather than
	// as themselves.
	//
	// It is what a second binary is built from. A deployment that wants an
	// operator's path serves this app again with a policy that answers
	// differently, on an address only an operator can reach, rather than
	// putting a rule in here that says some row is special; see
	// `docs/tenancy.md`.
	Policy gate.Policy

	// Contents is what the trail keeps of each kind's writes, as the recorder
	// was given it (`audit.content`, `audit.digest.key`): what a write made
	// beneath the servers on purpose is put on the trail with -- the past's
	// redaction of a reason, `pd.Record` -- so that its digest is the one a
	// check of the rows makes again.
	Contents audit.Contents

	// Access is the access record's writer (payday#111): what a read's row
	// waits in to be written with the others of its second, and what writes a
	// download's at once. Its loop is in [Server.Spin], and each process runs
	// its own, since what it holds is in this one's memory.
	Access *access.Writer

	// Entitlements is this app's copy of what each tenant is entitled to
	// (payday#185), kept by Follower when the deployment names a source of
	// grants (`grants.addr`). A write that a limit decides reads it in its
	// own transaction: `entitle.Limit(ctx, pd.Entitlements(drv), key)`.
	Entitlements entitle.Copy
	Follower     *entitle.Follower

	// Meters reads what each tenant holds that this app would be paid by
	// (payday#186): every tenant, at midnight UTC and as the process starts,
	// and one tenant when the app asks -- which an app that destroys tenants
	// does first. Its loop is in [Server.Spin], and a lease runs it in one
	// process of the deployment.
	Meters *meter.Reader

	// Downloads are the methods that hand personal data out to be kept
	// somewhere else, which say what for or are refused; see
	// `access.Config.Downloads`. Which they are is the app's to know: this
	// one has none of its own, and a test names one.
	Downloads []string

	// Searcher is this app's search as the deployment's `search` block makes
	// it (payday#379): the engine it names, or none, and everything decided
	// from that one value -- whether a write is queued, the loop that keeps
	// the index ([pd.Searcher.Index]) or the one that says a server runs with
	// none, what puts a call's writes in the index before it answers
	// ([pd.Searcher.Fresh], which a test that wants them found only after a
	// pass sets to nil before [Server.Grpc]), and what a search asks. Set by
	// [Build] alone: an engine handed to a built server would reach the search
	// and not the queue's switch or the loop.
	*pd.Searcher

	// Assets is where the files rows refer to are kept (payday#410), and nil
	// when the `assets` block names nowhere -- which this app's schema, with
	// files in it, does not build without. The gate claims each file a write
	// through [Server.Walled] sets (payday#413); a write of the app's own that
	// does not pass the gate -- through [Server.Ungated], or a layer's through
	// `s.Next()` -- hands the request's `payday.Asset` to its Claim, with the
	// tenant of the row. [Server.Http] serves the uploads and downloads.
	Assets *asset.Store

	// FileTenants is which tenants' files a caller may name in a path
	// (`asset.WithTenantRule`), and nil is what payday does on its own: the
	// tenant in the path is compared with nothing, and the chain alone admits.
	// [Server.Files] hands it to the handler, so the HTTP listener and the
	// sandbox's bridge hold the same one.
	//
	// A field and not a line in [Server.Files], which is where an app that has
	// decided writes it, because this app is tried both ways: its flows that
	// name another tenant's namespace on purpose are what payday does without
	// a rule, and a test sets one to show what it does with one.
	FileTenants asset.TenantRule

	// Spin is whatever this deployment has to run besides answering requests.
	// It is a slice rather than a method because a server with nothing to run
	// should write nothing at all; see `payday/spin`.
	Spin []any

	// grants is the connection to the source of grants, closed with the
	// server.
	grants *grpc.ClientConn

	// unary is the unary half of the chain [Server.Grpc] built last, which
	// [Server.Http] runs an upload and a download through: the same
	// interceptors and not a second chain made of the same parts, which would
	// be a second limiter with buckets of its own.
	unary grpc.UnaryServerInterceptor
}

// Build opens the database and stacks the servers.
//
// The two hooks are the whole of what payday puts in the write and read paths,
// and both come out of what the schema declared: [pd.Minter] stamps a new row
// with the domain of its entity and refuses one of another, [pd.Wall] narrows
// every read to the tenants the caller may see.
func Build(ctx context.Context, c Config) (*Server, error) {
	db, dialect, err := c.Db.Open(ctx)
	if err != nil {
		return nil, err
	}

	// The ent client is the app's to build, which is why config hands back a
	// *sql.DB and the dialect rather than a client: the client is generated
	// into this app from this app's schema, and payday has no name for it.
	drv := entsql.OpenDB(dialect, db)
	client := ent.NewClient(ent.Driver(drv))

	// The server that talks to the database, twice: once as it is, and once
	// with the wall on it.
	//
	// Two things are said to it rather than to the stack, and for the same
	// reason -- both are about the statement that runs. The trail is kept by
	// the servers that do the writing, since every RPC that changes anything
	// has to report itself from inside the transaction that changes it. The
	// wall is a predicate and a predicate belongs in the WHERE.
	b, err := c.Watch.Build(ctx, c.Db)
	if err != nil {
		db.Close()
		return nil, err
	}

	w := watch.New(b)
	ready := false
	defer func() {
		if !ready {
			_ = w.Close()
		}
	}()

	// Every write is told to these, in this order, inside the transaction that
	// makes it. The trail is required -- a write it could not account for is
	// undone -- and the rest say for themselves whether they are; see
	// `bare.Recorders`.
	//
	// It is one value rather than the option given three times because
	// `WithRecorder` refuses to be given twice: neither losing one nor quietly
	// appending in call order is a thing a framework should decide, so the order
	// is written here where it can be read against the comment explaining it.
	// What the trail keeps of each kind's writes is the deployment's to say,
	// `audit.content` -- read here, where the trail is wired, so that a
	// setting nobody handed over is not a setting that does nothing.
	content, err := c.Audit.Contents()
	if err != nil {
		db.Close()
		return nil, err
	}
	// The search, from the engine the deployment names (payday#379), and none
	// when it names none: one value, from which everything about an index is
	// decided -- whether a write is queued for it, which loop runs, and what
	// a search asks.
	//
	// Whether a write is queued is said on the content, which only a
	// deployment with an engine to drain the queue says yes to: one with none
	// would grow it by a line a write, for nobody. On the content because
	// every write beneath the servers is handed that too -- a restore through
	// `pd.Record`, a tenant through `pd.SearchTenantRestored` -- and one
	// answer for all of them is what keeps them from disagreeing. So it is
	// made before the recorders are.
	searcher, err := pd.NewSearcher(ctx, c.Search, client, &content)
	if err != nil {
		db.Close()
		return nil, err
	}
	// The access record's is last: what it writes at the commit is of the
	// data the call's writes wrote, so it is told of each and writes once.
	// The search queue's is before it, beside the trail's: required as the
	// trail is, since a write whose line was lost is a document left stale
	// with nothing to say so.
	rec := bare.Recorders{
		pd.Recorder(content),
		searcher.Recorder(),
		pd.ResourceRecorder(w, c.Watch.Outbox, nil, resource.RecorderOptions{}),
		pd.AccessRecorder(),
	}

	opts := []bare.Option{bare.WithMinter(pd.Minter()), bare.WithRecorder(rec)}

	sink, err := pd.NewSink(client, opts...)
	if err != nil {
		db.Close()
		return nil, err
	}

	walled, err := pd.NewSink(client, append(opts, bare.WithScope(pd.Wall()))...)
	if err != nil {
		db.Close()
		return nil, err
	}

	// The files rows refer to (payday#410), before the stack: the gate claims
	// each a write sets, and does not build without somewhere to claim it --
	// this app's schema has files. In a directory, or in this database's
	// tables (`assets.database`), whose tables are made with this app's, in
	// `cli.Migrate`. A test and the sandbox keep them in memory, which only
	// code says.
	var assets *asset.Store
	if c.AssetStores != nil {
		assets, err = c.Assets.On(c.AssetStores)
	} else {
		assets, err = c.Assets.In(db, dialect)
	}
	if err != nil {
		db.Close()
		return nil, err
	}

	// The stack a caller reaches. `pd.Gate` is outermost, so nothing behind it
	// asks again.
	//
	// `core` is innermost of the layers, so what this app wrote is decided by
	// the gate and narrowed by the wall like anything else, and the write it
	// issues goes to the servers below rather than back through them.
	//
	// What puts a `Move` on the trail is not this position -- it is
	// `bare.Change.Method`, which carries the RPC gRPC dispatched for the whole
	// request rather than the leg being written. So the trail answers "who
	// moved this robot" with `Move` and not with the `Patch` it turned into.
	//
	// `pd.InterceptBuild` sits directly beneath the gate, which is where a
	// diagnostic wants to be: the gate reads a tenant through the wall before
	// it admits an `Add`, so from here that read and the write it guards are
	// two calls with their own names rather than one `Add` on the wire. See
	// [Slow].
	//
	// No layer here clears a field declared `secret`: the gate puts that
	// layer beneath itself, so every layer listed reads a secret as stored
	// and nothing the gate answers carries one.
	stacked, err := app.Build(walled.WithWatch(w),
		core.Build(drv, content),
		pd.AuditBuild(),
		pd.InterceptBuild([]grpc.UnaryServerInterceptor{Slow(slowCall)}, nil),
		pd.GateBuild(pd.GateAssets(assets)))
	if err != nil {
		db.Close()
		return nil, err
	}

	// And the same servers with no wall and no gate, which is what the
	// deployment does its own work through. It is not a privilege anybody
	// holds: it is an instance somebody was handed, so going around the wall
	// is a line of wiring a reader can find rather than a rule that opens up
	// whenever nobody is asking.
	ungated, err := app.Build(sink.WithWatch(w), pd.AuditBuild())
	if err != nil {
		db.Close()
		return nil, err
	}

	s := &Server{Db: db, Ent: client, Drv: drv, Dialect: dialect, Watch: w, Walled: stacked, Ungated: ungated, Public: auth.PublicDefault, Contents: content, Assets: assets, Searcher: searcher}

	// The access record's reads are written a second at a time, by a loop of
	// each process's own that writes what it holds once more as it stops.
	s.Access = &access.Writer{Sink: pd.AccessSink(client)}
	s.Spin = append(s.Spin, s.Access)

	if c.Watch.Outbox && b != nil {
		// The loop that makes an event durable. It is not a layer and not a
		// method on any server -- `spin.Run` finds it in whatever is handed
		// over, which is what keeps a server that has no background work from
		// carrying an empty method saying so.
		s.Spin = append(s.Spin, pd.Drain(client, b, c.Watch.Every()))
	}

	// What each tenant holds, measured for a bill (payday#186). This app bills
	// nobody, so its readings are said in the log; one that is paid hands them
	// to the billing service's client, and that is the line that differs. The
	// schema's meters are measured on the client that answers requests here; a
	// deployment with a replica builds them on a client of that instead.
	s.Meters = &meter.Reader{
		Tenants: pd.MeterTenants(client),
		Meters:  pd.Meters(client),
		Sink:    loggedReadings{},
	}
	s.Spin = append(s.Spin, s.Meters)

	// Notifications kept for as long as the schema says and no longer
	// (payday#194): erased with their receipts by a loop a lease runs in one
	// process, each erasure on the trail with the deployment's content, and
	// the streams that showed one told once each batch commits.
	s.Spin = append(s.Spin, pd.NotificationExpirer(drv, w, content))

	// What each tenant is entitled to, copied from the source of grants
	// (payday#185) by a loop a lease runs in one process. Its writes go on
	// the trail with the deployment's content, so a check of the rows reads
	// them as it reads any kind. Without a source the copy is kept by
	// nothing, and answers what it holds.
	s.Entitlements = pd.EntitlementCopy(drv, content)
	if c.Grants.Addr != "" {
		creds, err := c.Grants.Tls.Credentials()
		if err != nil {
			db.Close()
			return nil, err
		}
		conn, err := grpc.NewClient(c.Grants.Addr, grpc.WithTransportCredentials(creds))
		if err != nil {
			db.Close()
			return nil, err
		}
		s.grants = conn

		s.Follower = &entitle.Follower{
			Source: pdpb.NewGrantServiceClient(conn),
			Copy:   s.Entitlements,
		}
		s.Spin = append(s.Spin, s.Follower)
	}

	// And the trail's retention, which is the one loop here that is a
	// **mechanism** rather than a tidy-up: nothing else applies a window, so an
	// outage of it is a deployment keeping records it said it would not.
	//
	// The policy is resolved and checked **here**, where a refusal stops the
	// process, rather than at the first pass a day later -- a `retain` with
	// nowhere to put what leaves it is a configuration that works and destroys
	// the evidence.
	p, err := c.Audit.Policy()
	if err != nil {
		db.Close()

		return nil, err
	}

	// And the turns a pass takes with whatever erases from the trail -- a
	// person forgotten, a tenant leaving -- on the deployment's lease
	// (`trail.Policy.Lease`), so that neither undoes the other. Its own, and
	// not the one the loops are run under: a loop's lease is which process
	// runs it, and the trail's turn is a lock any process takes for a moment.
	// A process that runs no loops (`none`) has nothing to take turns on.
	if c.Spin.Lease != "" && c.Spin.Lease != config.LeaseNone {
		if p.Lease, err = c.Spin.Build(ctx, c.Db); err != nil {
			db.Close()

			return nil, err
		}

	}

	// The search's loop: with an engine, what the queue says is stale made
	// again from the rows and written to the engine, by a loop a lease runs
	// in one process -- told the deployment's lease, which keeps a reindex an
	// operator asks for apart from the loop's own as it starts, in whichever
	// processes they are (`search.ReindexName`). With none, each process says
	// on the queue, once a minute for as long as it runs, that it writes no
	// line for what changes, so that a loop with an engine leaves its index
	// alone while any such process runs and makes it again once the last is
	// gone.
	s.Spin = append(s.Spin, s.Searcher.Loops(p.Lease)...)
	if p.On() {
		log.From(ctx).InfoContext(ctx, "trail: retention", "policy", p.String())

		s.Spin = append(s.Spin, trail.Sweep(pd.TrailStore(client), p))
	}

	ready = true
	return s, nil
}

// SearchEngine is the engine the deployment named in [Config.Search], and nil
// for none: what a search asks, whose index [pd.Searcher.Index] keeps.
func (s *Server) SearchEngine() search.Engine { return s.Searcher.Engine() }

func (s *Server) Close() error {
	if s.grants != nil {
		s.grants.Close()
	}

	return errors.Join(s.Watch.Close(), s.Db.Close())
}

// CloseWithin is [Server.Close] for a process on its way out: for [CloseGrace]
// at most, after which what has not been given back is the process's exit to
// take.
func (s *Server) CloseWithin(ctx context.Context) {
	done := make(chan error, 1)
	go func() { done <- s.Close() }()

	// The stop has ended `ctx`, and what is said here is said all the same.
	after := context.WithoutCancel(ctx)
	select {
	case err := <-done:
		if err != nil {
			log.From(after).WarnContext(after, "stopping: what the server was built on was not all given back", slog.Any("err", err))
		}
	case <-time.After(CloseGrace):
		log.From(after).WarnContext(after, "stopping: what the server was built on is not given back yet, and is not waited for", slog.Duration("within", CloseGrace))
	}
}

// loggedReadings is the meters' sink of an app that bills nobody: each
// reading, said in the log at debug.
type loggedReadings struct{}

func (loggedReadings) Send(ctx context.Context, rs []meter.Reading) error {
	for _, r := range rs {
		log.From(ctx).DebugContext(ctx, "meter: a reading",
			"tenant", r.Tenant, "meter", r.Meter, "measured_at", r.MeasuredAt, "value", r.Value, "unit", r.Unit)
	}

	return nil
}

// Grpc builds the server every call arrives at.
//
// The chain is payday's and the order is this app's to read: what records a
// call is outside everything, then the recovery, then the deadline a call that
// named none is given, then how often one caller may ask, then what is closed
// to callers entirely.
//
// It is separate from [Server.Serve] so that a test can travel exactly this
// and answer on a listener that is a channel; see pdtest.
func (s *Server) Grpc(ctx context.Context, c Config, opts ...grpc.ServerOption) (*grpc.Server, error) {
	// Who is calling comes first, since everything after it reads the frame.
	// `Plain` believes what the caller writes, which is right for a sandbox
	// and for tests and is not something to serve where anyone can reach it.
	//
	// [Server.Auth] replaces it, which is how a deployment reads something
	// else -- a certificate, a token, a session cookie. It is a field rather
	// than a configuration setting for the reason payday suggests two
	// deployments rather than a flag: a mistake in a YAML file must not be able
	// to turn authentication off.
	h := s.Auth
	if h == nil {
		h = auth.Plain()
	}

	//
	// And a credential that names an account is served as one of its
	// memberships, or as the account for the methods that are its own; any
	// other is a holder's, resolved as it always was. See [Server.Accounts].
	r := pd.AccountResolver(s.Ent, TenantHeader, s.Accounts, Resolver(s.Ungated))

	// What a call wrote is put in the search engine's index before it answers,
	// inside the gate -- only a call that ran wrote anything -- and inside the
	// watch's, so that a subscriber told of a write who searches for it at once
	// finds it too.
	chain := grpcx.Serving(ctx, grpcx.WithDeadline(c.Server.CallTimeout())).
		WithUnary(auth.InterceptorUnary(pd.App, h, r, s.Public)).
		WithStream(auth.InterceptorStream(pd.App, h, r, s.Public)).
		WithUnary(grpcx.LimitUnary(c.Server.Limiter(), gate.ByTenant(), pd.Cost)).
		With(s.accessed().Interceptor()).
		With(gate.Interceptor(s.Policy)).
		With(s.Watch.Interceptor()).
		WithUnary(s.Searcher.Unary()...).
		WithUnary(grpcx.ClosedUnary(c.Server.Closed()))
	s.unary = grpcx.ChainUnary(chain.Unary)

	// A certificate that cannot be read is a server that must not start, which
	// is why this answers with an error at all: `GrpcOptions` reads the files
	// `server.tls` names, and a deployment that configured one and got a
	// plaintext listener would not find out until somebody looked at a capture.
	vs, err := c.Server.GrpcOptions()
	if err != nil {
		return nil, err
	}

	os := append(opts, chain.ServerOptions()...)
	os = append(os, vs...)

	g := grpc.NewServer(os...)
	app.RegisterServer(g, s.Walled)

	resources, err := s.Resources(ctx, c)
	if err != nil {
		return nil, err
	}
	pdpb.RegisterResourceServiceServer(g, resources)

	return g, nil
}

// Resources is payday's ResourceService as this app serves it: what changed,
// as a stream, and the rows a search finds, each held to what a call to read
// it would be.
//
// A method of its own, apart from [Server.Grpc], because the sandbox serves the
// same service with none of the chain around it, and assembling it twice would
// be two answers to which rows a caller is shown.
//
// `ctx` is the server's, as [Server.Grpc] is handed it, and what a search has
// to say of its engine is said to the logger it carries.
func (s *Server) Resources(ctx context.Context, c Config) (*resource.Server, error) {
	// What changed, as a stream, and each row of it held to what a call to
	// read it would be: the guard is read off the configuration the chain of
	// [Server.Grpc] is built from rather than written out again, which is the only way
	// the two stay in step. The scope, and the relations when the walled sink
	// has a Guard, are the sink's own, for the same reason: the projector is
	// made from the sink Walled is stacked on, found through the stack itself
	// rather than kept beside it, so a sink given a Guard inline where the
	// stack is built is the one the stream asks.
	//
	// Its Watch evaluates a filter because `cli/filter.go` links the language,
	// and not because of anything here: this package is the sandbox's too, and
	// a language named in it is linked into the page.
	walled, ok := app.Find[pd.Sink](s.Walled)
	if !ok {
		// Its rows would be streamed held to nothing this can find, so nothing
		// is served. Either a layer hides what is behind it -- it is not an
		// `app.Middleware` -- or what the stack stands on is not a `pd.Sink`
		// value: a pointer to one is another type, and is not found.
		return nil, errors.New("the resource stream needs the walled sink Walled is stacked on, and found none: every layer must have a Next (embed app.Overlay), and the stack must stand on a pd.Sink value, not a pointer to one")
	}
	if walled.Store.Scope == nil {
		// The stream is narrowed by the sink's scope, and one with none would
		// send every tenant's rows to anybody the method guard lets in. This
		// asks whether there is a scope at all, not whether it is the wall:
		// a sink given relations and never the wall has the relations' scope,
		// and passes -- its own reads are as unwalled as its stream.
		return nil, errors.New("the resource stream needs the walled sink, and Walled stands on a sink with no scope at all: build it with bare.WithScope(pd.Wall())")
	}
	// The guard each type a search reads is held to is the stream's: the
	// method it is read by, as the chain would hold a call to it. Told the
	// public set the chain's authentication is, from the same field, so that
	// a read made for a caller with no credential is held to what a call
	// would be; and handed to the server as well as the projector, so that a
	// stream it could send nothing is refused as it opens.
	guard := c.Server.Guard(s.Policy)
	guard.Public = s.Public

	// And a search, read through the very stack a caller reaches -- not the
	// sink, and not a second stack made for it -- so that what a List hides,
	// a search does not find. With no engine it reads each type's List itself;
	// with one, it asks the engine [Build] made from the configuration.
	searched, err := s.Searcher.Search(ctx, s.Walled, guard)
	if err != nil {
		return nil, err
	}

	return pd.Resources(s.Watch, walled.ResourceProjector(guard), resource.WithGuard(guard), searched)
}

// Http is what the second listener serves: `g` to a browser, the files at
// `assets.path` when there are any, and the app's own routes.
//
// A method of its own, apart from [Server.serveHttp], so that a test serves
// what a deployment serves rather than a mux of its own. Called after
// [Server.Grpc] made `g`, whose chain the files are served through.
func (s *Server) Http(ctx context.Context, c Config, g *grpc.Server) (*web.Mux, error) {
	h, err := web.New(c.Server, g)
	if err != nil {
		return nil, err
	}

	if s.Assets != nil {
		s.Files(ctx, s.unary).Mount(h.ServeMux)

		// A route of this app's own, served through the same chain as a
		// call of `HolderService/Get`; see [Server.portrait].
		h.Handle("GET /holders/{id}/portrait", s.portrait(ctx))
	}

	// Whatever this app serves over HTTP goes here, on the same mux and behind
	// the same cross-origin answer. A login endpoint is the case payday left a
	// seam for and cannot fill: `auth` reads a credential and does not issue
	// one, and issuing is an HTTP endpoint.
	//
	//	h.Handle("/login", login(s.Ungated))
	//
	// A route that answers for something the chain decides -- a row's file,
	// as an image a page puts in `<img src>` -- is served through it as a
	// call, with `payday/webcall`, rather than beside it, where the limiter,
	// the access record and the policy are not. Named as the RPC it is another
	// transport of, with that RPC's own handler as `next`, every rule about
	// the RPC holds for it (`docs/guide/server.md`):
	//
	//	door := webcall.New(ctx, s.unary)
	//	v, err := webcall.Call(door, w, r, app.HolderService_Get_FullMethodName, req, s.Walled.Holder().Get)
	//	if err != nil {
	//		webcall.Refuse(door.Context(r), w, app.HolderService_Get_FullMethodName, err)
	//		return
	//	}
	//
	// A gRPC path is `/<service>/<method>`, so an ordinary route cannot collide
	// with one -- and `ServeMux` panics rather than shadowing if one somehow
	// does.

	return h, nil
}

// Files is the handler of the files rows refer to, served through `chain`:
// what [Server.Http] mounts at `assets.path` with the chain of [Server.Grpc],
// and what the sandbox serves the page it runs in with the chain it serves
// calls with (`asset.Handler.RegisterBridge`). Nil where the app keeps no
// files.
//
// One method rather than the handler made in each, so that both are the same
// handler -- the aliases it resolves among it -- and an option added to one is
// not missing from the other.
func (s *Server) Files(ctx context.Context, chain grpc.UnaryServerInterceptor) *asset.Handler {
	if s.Assets == nil {
		return nil
	}

	return asset.NewHandler(ctx, s.Assets, chain,
		asset.WithAliases(tenantByAlias(s.Ungated)),
		asset.WithTenantRule(s.FileTenants),
	)
}

// tenantByAlias is the tenant `@alias` names in a file's path
// (`asset.WithAliases`): the app's own lookup of a tenant by its alias, and
// its identifier. Ungated, because the handler asks only for a call its chain
// admitted, and what it answers with is the identifier a URL the server
// writes holds anyway. NotFound is an alias of nobody, which the handler
// answers as it answers a file that is not there.
func tenantByAlias(s app.Server) func(context.Context, string) (pdid.Id, error) {
	return func(ctx context.Context, alias string) (pdid.Id, error) {
		v, err := s.Tenant().Get(ctx, app.TenantGetByAlias(alias))
		if err != nil {
			return pdid.Nil, err
		}

		return pdid.From(v.GetId())
	}
}

// accessed is what the access record's interceptor is told of this app: whose
// data a message carries, read off what its schema declared `personal`; where a
// call came from, which is the connection's here, since nothing stands in front
// of this app that it trusts; and which of its calls are downloads.
func (s *Server) accessed() access.Config {
	return access.Config{
		Subjects:  pd.Subjects,
		Refs:      pd.SubjectRefs,
		Address:   access.Peer,
		Downloads: s.Downloads,
		Writer:    s.Access,
	}
}

// ShutdownGrace is how long a stop waits, from the moment the server is told
// to, for the calls it is already answering.
//
// There has to be one because a stream never ends on its own: a `Watch` runs
// until its client hangs up, so a server that waited for every call would wait
// on one open page until whoever stopped it killed it, and what it had left to
// do on its way out would not be done.
//
// Five seconds, and a constant rather than a setting, because the number that
// decides it is somebody else's: `docker stop` waits ten and kills, and
// Kubernetes thirty. A longer one is a grace nothing lives to use.
//
// It is the first of five parts, and `docker stop`'s ten are for all of them:
// the four here, and the telemetry's last batch after them (`TelemetryGrace` in
// `cli`). They come to nine and a half. A process that is killed part way does
// not get to say what it lost, so raising one is taking it from another.
const (
	ShutdownGrace = 5 * time.Second

	// CutGrace is how long what was cut has to end. Whatever looks at its
	// context has at once, and puts what a stream last read on the access
	// record as it goes; what does not is not waited for any longer than this.
	CutGrace = time.Second

	// LastWrite is how long the access record's last write may take, which is
	// a statement or two where the database answers, and all of it where the
	// database does not.
	LastWrite = 2 * time.Second

	// ShutdownLimit is the longest [Server.Serve] takes to return once it is
	// told to stop, with everything open that can be and a database that
	// answers nothing. The loops, which are told at the same moment, have as
	// long ([Beside]).
	ShutdownLimit = ShutdownGrace + CutGrace + LastWrite

	// CloseGrace is how long giving back what the server was built on may take
	// ([Server.CloseWithin]): the broker's connections and the pool's. Where
	// the other end answers it is a few round trips; where it does not, the
	// broker alone waits five seconds to say goodbye, and by then there is
	// nothing left to write.
	CloseGrace = 500 * time.Millisecond
)

// Serve answers on `l` until the context is done, and lets what it is
// answering end before it returns, for [ShutdownGrace] and no longer. It has
// returned within [ShutdownLimit] of being told to stop, whatever is open. A
// stop asked for is no failure, and is answered nil.
func (s *Server) Serve(ctx context.Context, c Config, l net.Listener) error {
	// Ended by the stop that was asked for, or below by a listener that failed:
	// both stop the same way.
	serving, end := context.WithCancel(ctx)
	defer end()

	// And what is done once it has begun is done under a context the stop did
	// not end, what is logged too: an exporter that sends a record as it is
	// made, and not in a batch, refuses one it is handed with a done context.
	after := context.WithoutCancel(ctx)

	g, err := s.Grpc(ctx, c,
		// No new call once a stop has begun, on a connection that was open.
		grpc.InTapHandle(refuseOnceStopped(serving)),
		// And a connection that has said nothing yet is waited for by both of
		// gRPC's stops, for two minutes where nothing says otherwise. One
		// accepted before the stop has said something, or is closed, by the
		// time the grace is over. It holds all the while the server is up: a
		// client has this long to finish connecting, its TLS handshake with it.
		grpc.ConnectionTimeout(ShutdownGrace),
	)
	if err != nil {
		return err
	}

	stopHttp, err := s.serveHttp(ctx, c, g)
	if err != nil {
		return err
	}

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-serving.Done()

		// Said before the grace begins, and not inside it: a line that has to
		// wait on its collector, as each does with the telemetry's queue off,
		// takes nothing from what is being answered.
		log.From(after).InfoContext(after, "stopping: what is being answered is waited for", slog.Duration("grace", ShutdownGrace))

		// One grace for everything there is to stop, counted from here.
		grace, cancel := context.WithTimeout(after, ShutdownGrace)
		defer cancel()

		// No new connection on either listener. The HTTP one is drained first,
		// because a page's call is answered by `g` and `GracefulStop` cuts such
		// a call at once, where it lets one made over gRPC finish.
		l.Close()
		answered := stopHttp(grace)
		answered = stopGrpc(grace, g) && answered
		if !answered {
			// No warning yet: it cannot tell a stream that was always going to
			// be cut, which a page's `Watch` is at every stop, from a call that
			// should have been answered, and a warning that is written every
			// time is one nobody reads.
			log.From(after).InfoContext(after, "stopping: the grace ran out, and what was still open was cut", slog.Duration("grace", ShutdownGrace))
		}
	}()

	// Beside this and not in it: once a stop has begun, gRPC's `Serve` returns
	// when its `Stop` has. That closes every connection in turn, and one over
	// TLS is given five seconds to be told so.
	fell := make(chan error, 1)
	go func() { fell <- g.Serve(l) }()
	select {
	case err = <-fell:
	case <-serving.Done():
	}
	asked := ctx.Err() != nil
	end()

	// What was being answered ends first, and what it read is written after
	// it -- the access record's own last write, as its loop stops, is too early
	// for a call that answers while the server drains.
	<-stopped
	last, cancel := context.WithTimeout(after, LastWrite)
	defer cancel()
	if err := s.Access.Flush(last); err != nil {
		log.From(after).ErrorContext(after, "access: the record waiting to be written was lost as the server stopped", "rows", s.Access.Pending(), "err", err)
	}

	if asked {
		// What `g.Serve` said is that its listener was closed, which is the
		// stop itself.
		return nil
	}

	return err
}

// refuseOnceStopped refuses a new call on a gRPC connection once `serving` has
// ended. A connection that is open when the stop begins could go on making them
// until the gRPC server itself is stopped, which is after the HTTP listener has
// drained.
//
// A call an [http.Server] is serving goes through: that listener had taken it
// before it stopped taking any, and answers what it took. gRPC asks a tap of
// such a call since 1.86, and before that asked it only of a call on a
// connection of its own.
func refuseOnceStopped(serving context.Context) tap.ServerInHandle {
	return func(ctx context.Context, _ *tap.Info) (context.Context, error) {
		if serving.Err() != nil && ctx.Value(http.ServerContextKey) == nil {
			return nil, status.Error(codes.Unavailable, "the server is stopping")
		}

		return ctx, nil
	}
}

// Beside runs an app's loops beside what answers its callers, and whichever
// stops first stops the other. A loop that keeps running under a server that is
// going down is a process that will not exit, and a server that goes on
// answering after its outbox drain has died is one that accepts writes it will
// never publish.
//
// A signal tells both at the same moment. A pass of a loop ends with its
// context, and gives its lease back, which a database that does not answer
// holds for seconds; so the loops have [ShutdownLimit] from the stop, as
// [Server.Serve] has. One that has not ended by then does not look at its
// context, and nothing can end it but the process going: it is said and not
// waited for.
func Beside(ctx context.Context, loops, serve func(ctx context.Context) error) error {
	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error { return serve(ctx) })
	g.Go(func() error {
		done := make(chan error, 1)
		go func() { done <- loops(ctx) }()

		select {
		case err := <-done:
			return err
		case <-ctx.Done():
		}
		select {
		case err := <-done:
			return err
		case <-time.After(ShutdownLimit):
			after := context.WithoutCancel(ctx)
			log.From(after).WarnContext(after, "stopping: a loop has not ended, and is not waited for", slog.Duration("within", ShutdownLimit))
			return nil
		}
	})

	return g.Wait()
}

// stopGrpc lets the calls `g` is answering end, and cuts what is still open
// when `grace` is over. It answers whether there was nothing left to cut.
//
// What is cut is waited for [CutGrace] longer, because it has something to say
// on its way out: a stream's last reads are put on the access record as it
// ends. No longer than that, because a handler that does not look at its
// context is one nothing can end, and the process is about to.
func stopGrpc(grace context.Context, g *grpc.Server) bool {
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.GracefulStop()
	}()

	select {
	case <-done:
		return true
	case <-grace.Done():
	}

	go g.Stop()
	select {
	case <-done:
	case <-time.After(CutGrace):
	}

	return false
}

// serveHttp is the second listener, for whatever cannot speak gRPC -- which is
// every browser. Nothing is opened unless the configuration named an address.
//
// It is the **same** `g`: a page reaches the handlers a gRPC client reaches,
// through the interceptors a gRPC client goes through, behind the same wall.
// There is no second stack here for a rule to be missing from.
//
// What it answers with stops the listener: no new connection is taken, what it
// is answering is answered, and what is still open when the context it is given
// is done is cut. That answers whether there was nothing left to cut.
func (s *Server) serveHttp(ctx context.Context, c Config, g *grpc.Server) (func(context.Context) bool, error) {
	if !c.Server.Http.Serves() {
		if s.Assets != nil {
			// Files kept and nowhere to send one or fetch one: every URL a
			// claim writes would be a dead link.
			return nil, errors.New("files are kept (`assets.dir`, `assets.database`, or the stores handed in as `AssetStores`), and server.http.addr names no listener to upload or download them on")
		}
		return func(context.Context) bool { return true }, nil
	}

	h, err := s.Http(ctx, c, g)
	if err != nil {
		return nil, err
	}

	// Resolve before opening the port: a broken certificate must fail startup,
	// and the browser port must enforce the same client CA as the gRPC port.
	tlsConfig, err := c.Server.Tls.Server()
	if err != nil {
		return nil, err
	}

	l, err := net.Listen("tcp", c.Server.Http.Addr)
	if err != nil {
		return nil, err
	}

	srv := &http.Server{Handler: h, TLSConfig: tlsConfig}
	go func() {
		var err error
		if tlsConfig != nil {
			// ServeTLS installs HTTP/2 ALPN as well as wrapping the listener.
			// The pair is already loaded into TLSConfig, so no paths are needed.
			err = srv.ServeTLS(l, "", "")
		} else {
			err = srv.Serve(l)
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.From(ctx).ErrorContext(ctx, "http", slog.Any("err", err))
		}
	}()

	log.From(ctx).InfoContext(ctx, "http", slog.String("addr", l.Addr().String()))

	return func(grace context.Context) bool { return drainHttp(grace, srv) }, nil
}

// drainHttp lets the calls `srv` is answering end, and cuts what is still open
// when `grace` is over. It answers whether there was nothing left to cut.
//
// Neither half is waited for past the grace: both close connections one after
// another, looking at no context as they do, and one over TLS is given five
// seconds to be told so. What a cut call was doing is `g`'s to wait for
// ([stopGrpc]).
func drainHttp(grace context.Context, srv *http.Server) bool {
	done := make(chan error, 1)
	go func() { done <- srv.Shutdown(grace) }()

	select {
	case err := <-done:
		if err == nil {
			return true
		}
	case <-grace.Done():
	}

	go srv.Close()

	return false
}
