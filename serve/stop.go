package serve

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lesomnus/otx/log"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc"

	"github.com/lesomnus/payday/access"
)

// wait answers when a server told to stop is to begin it: [Stop.Drain] after
// `ctx` ends, or sooner where a loop beside it has failed or `serving` has
// ended by a listener that did.
func (s Stop) wait(ctx, serving context.Context) {
	select {
	case <-ctx.Done():
	case <-serving.Done():
		return
	}

	fell, _ := ctx.Value(fellKey{}).(<-chan struct{})
	select {
	case <-fell:
		return
	default:
	}

	// Counted from before the line, as the loops' is: one that has to wait on its
	// collector would leave the server answering with no loop beside it.
	t := time.NewTimer(s.Drain)
	defer t.Stop()

	after := context.WithoutCancel(ctx)
	log.From(after).InfoContext(after, "stopping: draining, everything is still answered and nothing is ready", slog.Duration("drain", s.Drain))

	select {
	case <-t.C:
	case <-fell:
	case <-serving.Done():
	}
}

// fellKey is where [Stop.Beside] puts what is closed when a loop fails. The end
// of the context cannot say it: a signal ends it as well, and may have before
// the loop failed.
type fellKey struct{}

// drain stops every plane under one grace, counted from here. It answers
// whether everything was answered, with nothing left to cut.
func (s Stop) drain(ctx context.Context, planes []Plane) bool {
	grace, cancel := context.WithTimeout(ctx, s.ShutdownGrace)
	defer cancel()

	// No new connection on any of them, before anything is waited for. The
	// HTTP listeners are closed by their servers as each begins to drain.
	for _, p := range planes {
		closeAll(p.On)
	}

	// Beside each other: one plane's page has nothing to say to another's.
	var (
		cut atomic.Bool
		wg  sync.WaitGroup
	)
	for _, p := range planes {
		wg.Go(func() {
			var front sync.WaitGroup
			for _, h := range p.Http {
				front.Go(func() {
					if !drainHttp(grace, h.Server) {
						cut.Store(true)
					}
				})
			}
			front.Wait()

			if !s.stopGrpc(grace, p.Grpc) {
				cut.Store(true)
			}
		})
	}
	wg.Wait()

	return !cut.Load()
}

// stopGrpc lets the calls `g` is answering end, and cuts what is still open
// when `grace` is over. It answers whether there was nothing left to cut.
//
// What is cut is waited for [Stop.CutGrace] longer, because it has something to
// say on its way out: a stream's last reads are put on the access record as it
// ends. No longer than that, because a handler that does not look at its
// context is one nothing can end, and the process is about to.
func (s Stop) stopGrpc(grace context.Context, g *grpc.Server) bool {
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
	case <-time.After(s.CutGrace):
	}

	return false
}

// drainHttp lets the calls `srv` is answering end, and cuts what is still open
// when `grace` is over. It answers whether there was nothing left to cut.
//
// Neither half is waited for past the grace: both close connections one after
// another, looking at no context as they do, and one over TLS is given five
// seconds to be told so. What a cut call was doing is the gRPC server's to wait
// for ([Stop.stopGrpc]).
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

// record writes what waits to be put on the access record, for [Stop.LastWrite]
// in all, and says how much was lost where it could not be. Each writer beside
// the others, so that one plane's database that does not answer costs no other
// plane its rows.
func (s Stop) record(ctx context.Context, planes []Plane) {
	last, cancel := context.WithTimeout(ctx, s.LastWrite)
	defer cancel()

	var (
		ws []*access.Writer
		wg sync.WaitGroup
	)
	for _, p := range planes {
		w := p.Access
		if w == nil || slices.Contains(ws, w) {
			continue
		}
		ws = append(ws, w)
		wg.Go(func() {
			if err := w.Flush(last); err != nil {
				log.From(ctx).ErrorContext(ctx, "access: the record waiting to be written was lost as the server stopped", slog.Int("rows", w.Pending()), slog.Any("err", err))
			}
		})
	}
	wg.Wait()
}

// Beside runs an app's loops (`spin.Run`) beside what answers its callers
// ([Stop.Serve]), and either one that fails stops the other.
// A loop that keeps running under a server that is going down is a process that
// will not exit, and a server that goes on answering after its outbox drain has
// died is one that accepts writes it will never publish.
//
// A signal tells both at the same moment, but for a [Stop.Drain]: calls are
// still taken in it, and what they leave for a loop to do is done, so the loops
// are told when it is over. A loop that fails ends it, for the same reason.
//
// A pass of a loop ends with its context, and gives its lease back, which a
// database that does not answer holds for seconds; so the loops have until
// [Stop.Limit] from the signal, as Serve has. One that has not ended by then
// does not look at its context, and nothing can end it but the process going:
// it is said and not waited for.
func (s Stop) Beside(ctx context.Context, loops, serve func(ctx context.Context) error) error {
	s = s.full()

	signal := ctx
	fell, served := make(chan struct{}), make(chan struct{})
	g, ctx := errgroup.WithContext(context.WithValue(ctx, fellKey{}, (<-chan struct{})(fell)))
	g.Go(func() error {
		defer close(served)
		return serve(ctx)
	})
	g.Go(func() error {
		under, tell := ctx, func() {}
		if s.Drain > 0 {
			under, tell = context.WithCancel(context.WithoutCancel(ctx))
		}
		defer tell()

		done := make(chan error, 1)
		go func() {
			err := loops(under)
			if err != nil {
				// Before the group is told, and so before Serve is.
				close(fell)
			}
			done <- err
		}()

		select {
		case err := <-done:
			return err
		case <-ctx.Done():
		}
		// Told to stop, and not stopped by a server that failed: that one takes
		// no more calls.
		if s.Drain > 0 && signal.Err() != nil {
			select {
			case err := <-done:
				return err
			case <-served:
			case <-time.After(s.Drain):
			}
		}
		tell()

		left := s.Limit() - s.Drain
		select {
		case err := <-done:
			return err
		case <-time.After(left):
			after := context.WithoutCancel(ctx)
			log.From(after).WarnContext(after, "stopping: a loop has not ended, and is not waited for", slog.Duration("within", left))
			return nil
		}
	})

	return g.Wait()
}

// Close gives back what a server was built on, by calling the app's own
// `close`, for a process on its way out: for [Stop.CloseGrace] at most, after
// which what has not been given back is the process's exit to take.
func (s Stop) Close(ctx context.Context, close func() error) {
	s = s.full()

	done := make(chan error, 1)
	go func() { done <- close() }()

	// The stop has ended `ctx`, and what is said here is said all the same.
	after := context.WithoutCancel(ctx)
	select {
	case err := <-done:
		if err != nil {
			log.From(after).WarnContext(after, "stopping: what the server was built on was not all given back", slog.Any("err", err))
		}
	case <-time.After(s.CloseGrace):
		log.From(after).WarnContext(after, "stopping: what the server was built on is not given back yet, and is not waited for", slog.Duration("within", s.CloseGrace))
	}
}

// Telemetry sends what `o` still holds -- an `otx.Otx` -- and shuts it down,
// for [Stop.TelemetryGrace] at most. It is the last thing a process does.
//
// Not with `ctx` as it is: a process that is told to stop is told by that
// context ending, so by now it is done, and an exporter handed a context that
// is done gives up what it was holding -- which is everything said about the
// stop.
func (s Stop) Telemetry(ctx context.Context, o interface{ Shutdown(context.Context) error }) {
	last, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.full().TelemetryGrace)
	defer cancel()

	// What it answers with has nowhere left to be said.
	_ = o.Shutdown(last)
}
