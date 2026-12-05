package search

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// UnkeptName is what an [Unkept] is called in the log and by `spin`.
const UnkeptName = "payday.search.unkept"

const (
	// unkeptEvery is how often a server with no engine says, on the queue,
	// that it is still running.
	unkeptEvery = time.Minute

	// unkeptStale is how long the line saying so may go unkept before a loop
	// with an engine takes it that no server with no engine runs any more: a
	// few of [unkeptEvery], so that a beat or two missed to a slow database is
	// not read as the last server gone. Both ends of it are the database's
	// clock -- the time written, and the now it is read against -- so no
	// process's clock moves it.
	unkeptStale = 3 * unkeptEvery
)

// Unkept is what a server that keeps a search queue and names no engine runs
// for as long as it runs (payday#379): as it starts, and once a minute after,
// it writes the line saying the deployment runs with no engine
// ([StaleEverything], [Queue.Mark]) -- or, if it is there, moves its time to
// now. The line's time is the last moment a server with no engine said it was
// running, on the database's clock: a server whose own clock is minutes
// behind, or ahead, writes the same time as one whose clock is right, and the
// loop that reads it judges it by the same clock. Rejected: the server's own
// clock, which is how it was -- one running behind looked gone while it was
// alive, and the index was made again every minute it ran; one that once
// wrote from a clock ahead kept the line looking kept long after it was gone.
//
//	if engine == nil {
//		s.Spin = append(s.Spin, search.Unkept{Queue: pd.SearchQueue(client), Log: log.From(ctx)})
//	}
//
// Such a server writes no line for what it changes, so an index an engine
// made before -- if one ever did -- misses it. A loop with an engine that
// finds the line kept recently ([Indexer]) leaves it, does not make its index
// again for it, and says at ERROR once a minute that a replica runs with no
// engine: an index made now would be behind again at once, and the line taken
// out would be the only word of it lost. Once nobody has kept it for some
// minutes it makes the index again, and takes the line out only if its time
// is still the one it read before.
//
// So it is a loop and not a line written once as a server starts: in a rolling
// deploy to no engine, a loop of the old build still running would take a
// line written once for a reason to make its index again, and take it out --
// and the deployment would then run with no engine and nothing to say so.
//
// Each process runs its own ([Unkept.SpinEverywhere]): every replica with no
// engine is one whose writes are not queued, and a lease would have the line
// kept by one of them while another went on. A command that writes the
// database and runs no loops -- an operator's, with no server running -- is
// covered only by a line a server left standing; see the guide.
type Unkept struct {
	// Queue is where the line is written: `pd.SearchQueue(client)`.
	Queue Queue

	// Log is what it says a write that failed in; nil is [slog.Default].
	Log *slog.Logger
}

func (u Unkept) SpinName() string { return UnkeptName }

// SpinEverywhere says each process runs its own: see [Unkept].
func (u Unkept) SpinEverywhere() {}

// Spin keeps the line until ctx is done. A write that fails is said in the
// log and tried again at the next beat; it answers an error only when it was
// built without a queue.
func (u Unkept) Spin(ctx context.Context) error {
	if u.Queue == nil {
		return errors.New("search: what says the deployment runs with no engine has no queue to say it in: pd.SearchQueue(client)")
	}
	l := u.Log
	if l == nil {
		l = slog.Default()
	}

	failing := false
	t := time.NewTicker(unkeptEvery)
	defer t.Stop()
	for {
		switch err := u.Queue.Mark(ctx); {
		case ctx.Err() != nil:
			return nil
		case err != nil && !failing:
			failing = true
			l.WarnContext(ctx, "search: could not say on the queue that this server runs with no engine; "+
				"a loop with an engine may take it that none does", slog.Any("err", err))
		case err == nil && failing:
			failing = false
			l.InfoContext(ctx, "search: said on the queue again that this server runs with no engine")
		}

		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}
