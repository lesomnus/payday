// Package serve answers on an app's listeners, and stops them when it is told
// to, within a time that is known.
//
// An app makes its gRPC server with [Stop.NewServer], hands it to [Stop.Serve]
// with its listeners and whatever answers HTTP in front of it, runs its loops
// beside that with [Stop.Beside], and on its way out gives back what it was
// built on with [Stop.Close] and sends its last telemetry with
// [Stop.Telemetry]. `pd new` writes an app that does, in `cmd/serve.go`,
// `cli/serve.go` and `cli/telemetry.go`.
//
// # What a stop is
//
// A stop begins when the context [Stop.Serve] was given ends -- or, where the
// app says a [Stop.Drain], that long after, in which everything is still
// answered and [Ready] says to send it no more. It goes in this order:
//
//  1. No new call is taken. Every gRPC listener closes, and a call on a gRPC
//     connection that is open already is refused `Unavailable`. A request an
//     HTTP listener had taken by then goes through.
//  2. What is being answered is let end, for [ShutdownGrace] from the moment
//     the stop began, however many listeners there are. The HTTP servers in
//     front of a gRPC server are drained first and the gRPC server after them,
//     because `GracefulStop` cuts a call that came through HTTP at once, where
//     it lets one made over gRPC finish.
//  3. What is still open is cut: every stream, since a `Watch` ends only when
//     its client hangs up. What was cut has [CutGrace] to end, and a handler
//     that does not look at its context is not waited for past it.
//  4. The access record is written once more, with what was read while the
//     server drained, in [LastWrite].
//  5. [Stop.Serve] returns: within [Stop.Limit] of being told, whatever is
//     open. The loops are told as the stop begins and have as long.
//  6. What the server was built on is given back, in [CloseGrace], and the
//     telemetry's last batch is sent, in [TelemetryGrace].
//
// With nothing open each part is over as soon as it is done, and nothing is
// waited out.
//
// # Why the parts are what they are
//
// The number that decides them is somebody else's: `docker stop` waits ten
// seconds and kills, and Kubernetes thirty. The parts come to nine and a half
// ([Stop.Total]). A process that is killed part way does not get to say what it
// lost, so making one longer is taking it from another -- or telling whatever
// stops the process to wait longer.
//
// # What stays the app's
//
// Which layers are stacked, which instance has the wall on it, and which
// interceptors a call goes through in which order: this package is handed
// servers that are made, and nothing it does is about who may call them. So is
// what is listened on, and with which certificate.
//
// # Why a package of its own
//
// It stops gRPC servers and HTTP servers as one thing, and what is beside it
// each knows one half: `grpcx` is what a call goes through, and serves a page's
// sandbox that has no listener at all; `web` is a handler; `spin` runs loops,
// and says nothing of what answers callers; `config` is what a file says.
package serve

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"github.com/lesomnus/otx/log"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/tap"

	"github.com/lesomnus/payday/access"
)

// The parts of a stop, where a [Stop] does not say otherwise.
const (
	// ShutdownGrace is how long a stop waits, from the moment it begins, for
	// the calls that are already being answered. There has to be one because a
	// stream never ends on its own: a server that waited for every call would
	// wait on one open page until whoever stopped it killed it.
	ShutdownGrace = 5 * time.Second

	// CutGrace is how long what was cut has to end. Whatever looks at its
	// context has at once, and puts what a stream last read on the access
	// record as it goes; what does not is not waited for any longer than this.
	CutGrace = time.Second

	// LastWrite is how long the access record's last write may take, which is
	// a statement or two where the database answers, and all of it where the
	// database does not.
	LastWrite = 2 * time.Second

	// CloseGrace is how long giving back what the server was built on may
	// take: the broker's connections and the pool's. Where the other end
	// answers it is a few round trips; where it does not, the broker alone
	// waits five seconds to say goodbye, and by then there is nothing left to
	// write.
	CloseGrace = 500 * time.Millisecond

	// TelemetryGrace is how long what was logged, traced and measured last may
	// take to be sent. A collector that does not answer costs the last batch,
	// and not the exit.
	//
	// That is with the exporter's queue, which is the default. With it turned
	// off there is no last batch: each line waits on the collector as it is
	// written, for the exporter's `timeout`, and nothing here bounds that.
	TelemetryGrace = time.Second
)

// Stop is how an app stops: how long each part of it may take. The zero value
// is payday's, and a part left at zero is the constant of its name, but for
// Drain, which is none.
//
// It is one value an app keeps and calls everything here on, so that no two
// parts are bounded by different ideas of it.
type Stop struct {
	// Drain is how long the server goes on as it was once it is told to stop,
	// new calls and the loops with it, while [Ready] answers 503: the time
	// whatever sends it calls needs to notice and send them elsewhere. Without
	// it the listeners close at the signal, and a call sent before that was
	// noticed is refused.
	//
	// Zero, which is none, where it is not said. It is for a deployment of more
	// than one process behind something that probes them, and a time that
	// something decides: how often it asks, by how many failures it goes. It is
	// in [Stop.Limit] and [Stop.Total], so whoever sends the signal has to wait
	// that much longer.
	//
	// It ends early when there is nothing left to go on with: a gRPC listener
	// fails, or the last HTTP one does, or a loop does ([Stop.Beside]).
	Drain time.Duration

	ShutdownGrace  time.Duration
	CutGrace       time.Duration
	LastWrite      time.Duration
	CloseGrace     time.Duration
	TelemetryGrace time.Duration
}

// full is `s` with the parts it does not say filled in.
func (s Stop) full() Stop {
	or := func(v *time.Duration, d time.Duration) {
		if *v <= 0 {
			*v = d
		}
	}
	or(&s.ShutdownGrace, ShutdownGrace)
	or(&s.CutGrace, CutGrace)
	or(&s.LastWrite, LastWrite)
	or(&s.CloseGrace, CloseGrace)
	or(&s.TelemetryGrace, TelemetryGrace)
	s.Drain = max(s.Drain, 0)

	return s
}

// Limit is the longest [Stop.Serve] takes to return once it is told to stop,
// with everything open that can be and a database that answers nothing. The
// loops are over within it too ([Stop.Beside]).
func (s Stop) Limit() time.Duration {
	s = s.full()
	return s.Drain + s.ShutdownGrace + s.CutGrace + s.LastWrite
}

// Total is the longest the whole of a stop takes, from the signal to the exit:
// what has to be under the time whoever sends the signal waits before it kills.
func (s Stop) Total() time.Duration {
	s = s.full()
	return s.Limit() + s.CloseGrace + s.TelemetryGrace
}

// made is what is known of a gRPC server [Stop.NewServer] made.
type made struct {
	grace time.Duration

	// serving is what the server is served under, and nil until it is. The
	// context itself and not a flag set as it ends: a call that comes right
	// after the stop has begun is refused whether or not anything has run yet
	// to set one.
	serving atomic.Pointer[context.Context]
}

// servers are the gRPC servers [Stop.NewServer] made, by a pointer that does
// not keep them. It is how [Stop.Serve] knows one that was made without what a
// stop needs: gRPC does not say what options a server was given.
var servers sync.Map // of weak.Pointer[grpc.Server] to *made

// NewServer is [grpc.NewServer] with what a stop needs built in, which cannot
// be given to a server that is made already. [Stop.Serve] refuses to serve one
// made without it.
//
// Two options are added to `opts`:
//
//   - The tap that refuses a new call once the stop has begun
//     ([grpc.InTapHandle]). gRPC takes one, and panics here if `opts` has
//     another.
//   - How long a connection has to finish connecting, its TLS handshake with
//     it: [Stop.ShutdownGrace] and not gRPC's two minutes
//     ([grpc.ConnectionTimeout], which overrides one in `opts`). Both of gRPC's
//     stops wait for a connection that has said nothing yet before they do
//     anything else; this way one accepted before the stop has said something,
//     or is closed, by the time the grace is over. It holds all the while the
//     server is up.
func (s Stop) NewServer(opts ...grpc.ServerOption) *grpc.Server {
	m := &made{grace: s.full().ShutdownGrace}
	g := grpc.NewServer(append(slices.Clone(opts), grpc.InTapHandle(m.refuse), grpc.ConnectionTimeout(m.grace))...)

	p := weak.Make(g)
	servers.Store(p, m)
	runtime.AddCleanup(g, func(p weak.Pointer[grpc.Server]) { servers.Delete(p) }, p)

	return g
}

// refuse refuses a new call on a gRPC connection once the stop has begun. A
// connection that is open by then could go on making them until the gRPC server
// itself is stopped, which is after the HTTP servers in front of it have
// drained.
//
// A call an [http.Server] is serving goes through: that listener had taken it
// before it stopped taking any, and answers what it took. gRPC asks a tap of
// such a call since 1.86, and before that asked it only of a call on a
// connection of its own.
func (m *made) refuse(ctx context.Context, _ *tap.Info) (context.Context, error) {
	if serving := m.serving.Load(); serving != nil && (*serving).Err() != nil && ctx.Value(http.ServerContextKey) == nil {
		return nil, status.Error(codes.Unavailable, "the server is stopping")
	}

	return ctx, nil
}

// Plane is one gRPC server and everything that reaches it. An app has one, or
// one for each set of callers it keeps apart -- its tenants on one address and
// its operators on another. A door that is HTTP alone is a plane as well, of
// Http and no Grpc.
type Plane struct {
	// Grpc is the server, made by [Stop.NewServer]. Nil is a plane whose Http
	// answers by itself. What the grace cuts there has [Stop.CutGrace] to end,
	// as a gRPC call that is cut has.
	Grpc *grpc.Server

	// On are the listeners Grpc answers on. None is right for a server that is
	// reached through Http alone.
	On []net.Listener

	// Http are the servers whose handlers call into Grpc, as `web.New`'s does.
	// They are drained before Grpc is stopped. A handler that calls Grpc as a
	// client of it, over a connection, is refused once the stop has begun, as
	// any client's new call is.
	Http []Http

	// Access is what the plane's reads wait in to be put on the access record,
	// written once more when nothing answers any longer: its own loop writes
	// for the last time as the stop begins, which is too early for a call that
	// is answered while the server drains. Nil where there is none, and planes
	// that share one name the same.
	Access *access.Writer
}

// Http is an HTTP server and the listeners it answers on: over TLS when the
// server has a TLSConfig, whose certificate is in it already, and in plain text
// when it has none.
//
// A connection a handler has taken over (`Hijack`, which a WebSocket does) is no
// longer the server's: a stop neither closes it nor counts it as open.
type Http struct {
	Server *http.Server
	On     []net.Listener
}

// Serve answers on every listener of `planes` until `ctx` is done, then stops
// them as the package says, and has returned within [Stop.Limit] of that. A
// stop asked for is no failure, and is answered nil. With a [Stop.Drain], what
// ends `ctx` begins that, and the listeners close when it is over.
//
// A gRPC listener that fails stops the rest the same way, and is what Serve
// answers with. An HTTP one that fails is said in the log, and the rest goes on,
// for as long as there is a rest: with no gRPC listener, the last HTTP one to
// fail is what Serve answers with.
//
// The listeners are Serve's from here on: they are closed when it returns, also
// when it refuses to begin. It refuses a gRPC server [Stop.NewServer] did not
// make, or made to be stopped with another grace.
func (s Stop) Serve(ctx context.Context, planes ...Plane) error {
	s = s.full()

	// Ended by the stop that was asked for, or below by a listener that failed:
	// both stop the same way. With a drain it is not ended by `ctx` but by
	// [Stop.wait], so that whatever asks it goes on taking calls until then.
	under := ctx
	if s.Drain > 0 {
		under = context.WithoutCancel(ctx)
	}
	serving, end := context.WithCancel(under)
	defer end()

	if err := s.take(serving, planes); err != nil {
		for _, p := range planes {
			closeAll(p.On)
			for _, h := range p.Http {
				closeAll(h.On)
			}
		}

		return err
	}

	// What is done once a stop has begun is done under a context the stop did
	// not end, what is logged too: an exporter that sends a record as it is
	// made, and not in a batch, refuses one it is handed with a done context.
	after := context.WithoutCancel(ctx)

	if s.Drain > 0 {
		go func() {
			defer end()
			s.wait(ctx, serving)
		}()
	}

	busy := watched(planes)

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-serving.Done()

		// Said before the grace begins, and not inside it: a line that has to
		// wait on its collector, as each does with the telemetry's queue off,
		// takes nothing from what is being answered.
		log.From(after).InfoContext(after, "stopping: what is being answered is waited for", slog.Duration("grace", s.ShutdownGrace))

		if !s.drain(after, planes, busy) {
			// No warning: it cannot tell a stream that was always going to be
			// cut, which a page's `Watch` is at every stop, from a call that
			// should have been answered, and a warning that is written every
			// time is one nobody reads.
			log.From(after).InfoContext(after, "stopping: the grace ran out, and what was still open was cut", slog.Duration("grace", s.ShutdownGrace))
		}
	}()

	// Beside this and not in it: once a stop has begun, gRPC's `Serve` returns
	// when its `Stop` has. That closes every connection in turn, and one over
	// TLS is given five seconds to be told so.
	n, web := 0, 0
	for _, p := range planes {
		n += len(p.On)
		for _, h := range p.Http {
			web += len(h.On)
		}
	}
	fell, lost := make(chan error, n), make(chan error, web)
	for _, p := range planes {
		for _, h := range p.Http {
			h.serve(after, lost)
		}
		for _, l := range p.On {
			go func() { fell <- p.Grpc.Serve(l) }()
		}
	}

	var err error
	for answering := true; answering; {
		select {
		case err = <-fell:
			answering = false
			if ctx.Err() != nil && serving.Err() == nil {
				// While it drained. The stop was asked for and is no failure
				// to answer with, so this is where it is said.
				log.From(after).ErrorContext(after, "stopping: a gRPC listener failed, and the drain ends", slog.Any("err", err))
			}
		case v := <-lost:
			// The rest goes on, where there is a rest: a process that answers
			// nobody and does not end is one nothing starts again.
			web--
			if n+web == 0 {
				err, answering = v, false
			}
		case <-serving.Done():
			answering = false
		}
	}
	asked := ctx.Err() != nil
	end()

	// What was being answered ends first, and what it read is written after it.
	<-stopped
	s.record(after, planes)

	if asked {
		// What gRPC said is that its listener was closed, which is the stop
		// itself.
		return nil
	}

	return err
}

// take refuses what could not be stopped as promised, before anything is
// served, and otherwise has each gRPC server refuse new calls once `serving`
// has ended.
func (s Stop) take(serving context.Context, planes []Plane) error {
	if len(planes) == 0 {
		return errors.New("serve: nothing to serve: no plane is given")
	}

	for i, p := range planes {
		if p.Grpc == nil && len(p.On) > 0 {
			return fmt.Errorf("serve: plane %d has listeners On and no gRPC server to answer on them", i)
		}
		if p.Grpc == nil && len(p.Http) == 0 {
			return fmt.Errorf("serve: plane %d has neither a gRPC server nor an HTTP one", i)
		}
		if len(p.On) == 0 && len(p.Http) == 0 {
			return fmt.Errorf("serve: plane %d has no listener", i)
		}
		for _, h := range p.Http {
			if h.Server == nil || len(h.On) == 0 {
				return fmt.Errorf("serve: plane %d has an HTTP server with no listener, or a listener with no server", i)
			}
		}

		if p.Grpc == nil {
			continue
		}

		v, ok := servers.Load(weak.Make(p.Grpc))
		if !ok {
			return fmt.Errorf("serve: plane %d has a gRPC server that would go on taking calls once it is told to stop: make it with serve.Stop's NewServer, where it is made with grpc.NewServer", i)
		}
		m := v.(*made)
		if m.grace != s.ShutdownGrace {
			return fmt.Errorf("serve: plane %d has a gRPC server made to stop within %s, and is served to stop within %s: call NewServer and Serve on one serve.Stop", i, m.grace, s.ShutdownGrace)
		}
		if !m.serving.CompareAndSwap(nil, &serving) {
			return fmt.Errorf("serve: plane %d has a gRPC server that is served already, or was", i)
		}
	}

	return nil
}

// serve answers on each of the listeners until the server is shut down. One that
// fails is said in the log, and to `lost`, which has room for each of them.
func (h Http) serve(ctx context.Context, lost chan<- error) {
	// Read once, before any of them: serving makes a server that had no
	// TLSConfig one.
	secure := h.Server.TLSConfig != nil
	for _, l := range h.On {
		go func() {
			var err error
			if secure {
				// ServeTLS installs HTTP/2 ALPN as well as wrapping the
				// listener. The pair is in TLSConfig, so no paths are needed.
				err = h.Server.ServeTLS(l, "", "")
			} else {
				err = h.Server.Serve(l)
			}
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.From(ctx).ErrorContext(ctx, "http", slog.String("addr", l.Addr().String()), slog.Any("err", err))
				lost <- err
			}
		}()
	}
}

func closeAll(ls []net.Listener) {
	for _, l := range ls {
		_ = l.Close()
	}
}
