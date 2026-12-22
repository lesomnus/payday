package search

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"google.golang.org/grpc"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdid"
)

// The defaults of [Fresh]'s knobs.
const (
	// DefaultFreshWait is the longest a call's answer waits on the engine for
	// the documents of what the call wrote: loft's bound, which a person who
	// saved something does not notice and an engine that is down costs each
	// call at most.
	DefaultFreshWait = 2 * time.Second

	// DefaultFreshMost is the most rows one call has indexed before it
	// answers: one read of each type and one write to the engine, which is
	// what a call that saves a form writes many times over. A call that
	// writes more -- an import -- leaves all of them to the loop.
	DefaultFreshMost = indexChunk
)

// Fresh puts the documents of the rows a call wrote into the engine before the
// call answers (payday#379): a person who saves a row and searches for it at
// once finds it, rather than a second later when the [Indexer]'s loop gets to
// its line. It is a unary interceptor, [Fresh.Unary].
//
//	chain = chain.WithUnary(search.Fresh{Indexer: *s.Index}.Unary())
//
// # What a call wrote
//
// Each row the generated recorder puts a line on the queue for, it also notes
// into the call ([Note]), in the same place and for the same rows; so does
// `pd.Record` beneath the servers, when it is called inside a call. The
// interceptor puts something to note into in the context and reads it once
// the handler has returned. Without the interceptor nothing is noted: there is
// nowhere to.
//
// It then does with those rows what a pass does with their lines --
// [Indexer.Refresh]: each row read as it is now, after the handler returned
// and so after its transaction committed, and its document or its removal
// written at the versions the package comment gives. Read again rather than
// taken from what the write held, so that a write noted and then rolled back
// -- a transaction of the app's own whose error the handler caught -- is
// written as what the database holds, which is not what was rolled back.
//
// # Never the call's failure
//
// It is the sooner of two ways and not the only one. The queue's lines stay
// where they are, and the loop takes them as it would have: what this wrote,
// it writes again at the same versions, which an engine drops or applies to
// the same end; what this could not write, it writes. So the answer waits at
// most [Fresh.Wait] -- or the call's own deadline, if that is sooner -- and
// an engine that fails, does not answer in time or panics is said in the log
// and dropped: the call answers what its handler answered, and on time.
//
// Nothing is indexed for a call that failed: its handler's transaction was
// rolled back, or belongs to somebody else who has not committed it. Nor for
// a call that wrote more than [Fresh.Most] rows, which the loop does; nor for
// a stream, which has no one moment at which what it wrote is done.
//
// # Its lines are not taken out
//
// Taking out the queue's lines of what it wrote would save the loop a read and
// a write per row, and is not done: the recorder would have to hand over each
// line's key, the call would wait on a second statement, and a line taken out
// on the word of a write the engine said it applied -- to the index that
// answers, while a new one is filled ([Reindexer]) -- is a row the new one
// may never hear of. A line the loop takes again costs one read.
type Fresh struct {
	// Indexer is whose Rows and Engine it reads and writes, and whose Log it
	// says what it dropped in: the loop's own, `*s.Index`.
	Indexer Indexer

	// Wait is the longest a call's answer waits on the engine; zero is
	// [DefaultFreshWait].
	Wait time.Duration

	// Most is the most rows a call may have written for them to be indexed
	// before it answers; zero is [DefaultFreshMost].
	Most int
}

func (f Fresh) wait() time.Duration {
	if f.Wait <= 0 {
		return DefaultFreshWait
	}
	return f.Wait
}

func (f Fresh) most() int {
	if f.Most <= 0 {
		return DefaultFreshMost
	}
	return f.Most
}

// Unary is the interceptor. It goes inside every interceptor that refuses a
// call -- the gate, a limit -- so that what it waits on is only ever a call
// that ran, and inside `watch`'s, so that a subscriber told of a write and
// searching for it at once finds it too.
func (f Fresh) Unary() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		w := &written{most: f.most()}
		res, err := handler(context.WithValue(ctx, writtenKey{}, w), req)
		if err != nil {
			return res, err
		}

		lines, over := w.taken()
		if over {
			f.Indexer.log().DebugContext(ctx, "search: a call wrote more rows than are indexed before it answers; the loop indexes them",
				slog.String("method", info.FullMethod), slog.Int("most", f.most()))
			return res, nil
		}
		if len(lines) == 0 {
			return res, nil
		}

		if err := f.refresh(ctx, lines); err != nil {
			f.Indexer.log().WarnContext(ctx, "search: what a call wrote waits for the loop",
				slog.String("method", info.FullMethod), slog.Int("rows", len(lines)), slog.Any("err", err))
		}
		return res, nil
	}
}

// refresh writes the documents of `lines`, and answers when they are written
// or when it has waited as long as it may, whichever is sooner.
//
// On a goroutine of its own, as `resource`'s search asks an engine, so that an
// adapter that does not heed its context is not waited on past the bound; it
// is left to finish, and its context is cancelled. Detached from the call's
// cancellation: the write committed, and a caller who hung up is not a reason
// to leave the index behind it -- but not from its deadline, past which an
// answer is no use to anybody.
func (f Fresh) refresh(ctx context.Context, lines []Stale) error {
	wait := f.wait()
	if dl, ok := ctx.Deadline(); ok {
		wait = min(wait, time.Until(dl))
	}
	if wait <= 0 {
		return context.DeadlineExceeded
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), wait)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		defer func() {
			if v := recover(); v != nil {
				done <- fmt.Errorf("search: refreshing what a call wrote panicked: %v", v)
			}
		}()
		done <- f.Indexer.Refresh(ctx, lines)
	}()

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return fmt.Errorf("search: the engine did not answer in %s: %w", wait, ctx.Err())
	}
}

// Note says that the call `ctx` is of wrote the rows `ids` of type `typ`, for
// [Fresh] to index before the call answers. It is what the generated recorder
// calls as it puts their lines on the queue, and `pd.Record` too; outside a
// call [Fresh] intercepts it does nothing.
func Note(ctx context.Context, typ string, ids ...pdid.Id) {
	w, ok := ctx.Value(writtenKey{}).(*written)
	if !ok {
		return
	}
	w.add(typ, ids, time.Now().UTC().Truncate(time.Microsecond))
}

type writtenKey struct{}

// What a call wrote is one app's as its frame is: another app's servers in
// the same process read a context of this app's call with none
// ([frame.For]), and this app's index is not asked for their rows.
func init() { frame.OfTheCall(writtenKey{}) }

// written is the rows one call wrote, as [Note] was told of them.
//
// Guarded, because nothing promises a handler writes from one goroutine; and
// bounded, because a call that writes a million rows has them all in the queue
// already and none of them indexed here: past `most` it keeps only that it was
// past.
type written struct {
	mu    sync.Mutex
	most  int
	seen  map[writtenRow]bool
	lines []Stale
	over  bool
}

type writtenRow struct {
	typ string
	id  pdid.Id
}

func (w *written) add(typ string, ids []pdid.Id, at time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.over {
		return
	}
	if w.seen == nil {
		w.seen = map[writtenRow]bool{}
	}
	for _, id := range ids {
		k := writtenRow{typ, id}
		if w.seen[k] {
			// Its latest line is what a removal is versioned past.
			for i := range w.lines {
				if w.lines[i].Type == typ && w.lines[i].Object == id {
					w.lines[i].At = later(w.lines[i].At, at)
				}
			}
			continue
		}
		if len(w.lines) >= w.most {
			w.over, w.lines, w.seen = true, nil, nil
			return
		}
		w.seen[k] = true
		w.lines = append(w.lines, Stale{Kind: StaleRow, Type: typ, Object: id, At: at})
	}
}

// taken is what was noted, and whether it was more than may be indexed; it
// leaves nothing behind.
func (w *written) taken() ([]Stale, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	vs, over := w.lines, w.over
	w.lines, w.seen = nil, nil
	return vs, over
}
