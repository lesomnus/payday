package search

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/lesomnus/payday/pdid"
)

// IndexerName is what an [Indexer] is called: in the log, and by the lease
// that runs it in one process of a deployment.
const IndexerName = "payday.search.index"

// The defaults of an [Indexer]'s knobs, and the ones that are not knobs.
const (
	// DefaultIndexEvery is how long it waits, with nothing due in the queue,
	// before it looks again: about how long a write takes to be found by a
	// search when nothing else puts it in the index sooner.
	DefaultIndexEvery = time.Second

	// DefaultIndexBatch is how many lines of the queue one pass takes.
	DefaultIndexBatch = 256

	// DefaultIndexRetry is how long it waits after the first pass that failed;
	// each one after waits twice as long, up to [indexRetryMost].
	DefaultIndexRetry = time.Second

	// DefaultIndexGrace is how long after a removal was written -- a row's,
	// or a whole tenant's -- it is written once more and its line taken out:
	// longer than any write of a document can be on its way to an engine. A
	// write is bounded by [indexWriteMost] here and by [DefaultFreshWait] in
	// [Fresh] -- each its context's deadline, which an adapter's own request
	// timeout bounds where it does not heed one -- so five minutes is a
	// minute's write five times over. See [Indexer.Reindex] for what it is
	// for.
	DefaultIndexGrace = 5 * time.Minute

	// indexRetryMost is the longest it waits between two passes that fail,
	// and how often it says, while they do, that they still do. Not a knob:
	// an index a minute behind its engine coming back is what a deployment
	// is promised, and a longer wait would be a setting that makes it later.
	indexRetryMost = time.Minute

	// indexChunk is how many rows it reads at once, and how many writes it
	// hands an engine at once.
	indexChunk = 500

	// indexSay is how often the loop says what the queue holds while it is
	// worth saying: lines due and older than this, lines put off.
	indexSay = time.Minute

	// indexCheck is how often the loop asks the engine whether it has an
	// index of this build's shape, and reads the line saying a server runs
	// with no engine ([Unkept]).
	indexCheck = time.Minute

	// indexPutOffLong is how old the oldest line put off for failing may be
	// before saying so is an error rather than a warning: a newer build's
	// line during a deploy is put off for a moment and is no one's to act
	// on, and one put off this long is.
	indexPutOffLong = 10 * time.Minute

	// indexWriteMost is the longest the loop waits on one call to the
	// engine: what bounds how long a write of its is on its way, which the
	// grace is twice as long as at least.
	indexWriteMost = time.Minute

	// indexProbe is how many rows, after a batch the engine did not take,
	// are tried one at a time with none taken before the engine is taken to
	// be down: one of them taken says the batch held a row nothing will
	// take, and none of them, an engine that takes nothing. Few, so that an
	// engine that is down is not asked a batch's worth of single writes each
	// pass. And how many rows in a row may fail by themselves, once one was
	// taken, before the pass takes it that the engine went down meanwhile.
	indexProbe = 4

	// indexHeld is what a line tried in a pass the engine took nothing of is
	// put off by, uncounted: long enough that the next pass tries other lines
	// first -- which is what keeps a few rows the engine refuses at the head
	// from being all a pass ever tries -- and short enough that, the engine
	// back, it is written within the minute a deployment is promised.
	indexHeld = 15 * time.Second

	// indexHeldRemoval is what a removal tried in a pass the engine took
	// nothing of is put off by, uncounted: twice the minute a write may be on
	// its way, which is the least grace there is. Its write may have landed
	// or not; either way the one after this wait is a second write in every
	// sense the grace has one -- after anything on its way when the line was
	// read, and not while a new index is filled -- and so the last. A removal
	// put off fifteen seconds and then written once would not be.
	indexHeldRemoval = 2 * indexWriteMost

	// indexFailFirst is what a line that failed by itself is put off by the
	// first time; each time after, twice as long, up to [indexFailMost].
	// Seconds, so that a row refused while an engine was restarting is
	// written moments later; minutes at the most, so that one refused for
	// good costs a write every few minutes and no more.
	indexFailFirst = 2 * time.Second
	indexFailMost  = 5 * time.Minute

	// indexUnknownWait is what a line this build cannot do -- a kind it does
	// not know, a whole tenant its engine can neither remove nor make an
	// index without -- is put off by, a time: looked at again each minute,
	// for a build or an operator that can.
	indexUnknownWait = time.Minute

	// indexFillWait is what a removal's line due its second write is put off
	// by the first time it finds a new index being filled: the second write
	// is to land on the index that answers after the swap, which is not there
	// yet. Each time after, twice as long, up to [indexFillWaitMost]: a fill
	// that stopped part way is beside the index until an operator's reindex
	// removes it, and lines looked at every ten seconds for that long would
	// be most of every pass.
	indexFillWait     = 10 * time.Second
	indexFillWaitMost = time.Minute

	// indexFillLong is how long another index may have been seen beside the
	// one that answers, while this process fills none, before the loop says
	// at ERROR, once a minute, that second writes wait on it: past what a
	// reindex of most deployments takes, and short enough that a fill that
	// stopped part way -- a process that died after Begin -- is not left
	// unsaid for long.
	indexFillLong = 10 * time.Minute
)

// Indexer is the loop that keeps an engine's index in step with the database
// (payday#379): it reads the lines of the [Queue] that are due, the oldest
// first, makes again the document of each row they name from the row as it is
// now ([Rows]), writes those to the [Engine] -- a put for a row that is there,
// a removal for one that is gone or erased -- and then takes each line out or
// puts it off. It is a `spin.Spinner` called [IndexerName], which a lease runs
// in one process of a deployment.
//
//	s.Spin = append(s.Spin, search.Indexer{
//		Queue:  pd.SearchQueue(client),
//		Rows:   pd.SearchRows(client),
//		Engine: engine,
//	})
//
// # From the rows as they are now
//
// A line says which row and nothing of it, and a document is made from what
// the row holds when the line is done: so lines done out of order, twice, or
// by two loops at once -- a lease changing hands -- write what the database
// says, and a value taken out of a row is taken out of its document. Many
// lines of one row in a batch are one read. A line not yet taken out is done
// again, which the versions make safe; see the package comment.
//
// # What it remembers is in the queue
//
// The loop keeps no position in the queue and no list of what it tried: what
// it must remember of a line it could not take out yet is in the line -- when
// it is next due ([Stale.Due]), and how many times it was put off for failing
// ([Stale.Failed]) -- and it reads the lines that are due ([Queue.Due]): half
// a batch of lines never looked at, the least keys first, and half of lines
// put off whose time has come, the earliest first, either taking what the
// other leaves. So neither kind waits on the other: a write after a burst of
// removals due again, or after lines waiting for a fill, is read in the next
// pass, and a removal due its second write is read within a pass or a few
// however fast new lines come. A line is due as it is written, wherever its key
// sorts; so a write that committed after a later-keyed one was read is read
// by the next pass all the same, a lease changing hands loses nothing, and an
// operator's [Indexer.Pass] beside a running loop has nothing to fall behind.
//
// Every time a line is due at, put off until or compared with is the
// database's ([Queue.Now]), read once a pass: a lease handed to a process
// whose clock is ahead, or behind, puts nothing off by more or less than it
// says. What it still takes from its own clock ([Indexer.Now]) is the version
// of a row that has none, and how often it does and says things.
//
// # What becomes of a line
//
//   - A row that is there: its document is written, and the line taken out.
//     Always -- while a new index is filled too: a write reaches every live
//     index, and the versions order it against the fill's own writes -- and
//     whatever else is due, since lines never looked at have half of every
//     batch.
//   - A row that is gone or erased, and a tenant taken out of the deployment
//     whole: the removal is written now, and the line put off by
//     [Indexer.Grace]. When it is due again, the removal is written once more
//     and the line taken out -- unless a new index is being filled
//     ([IndexState.Filling], asked only then), when it is put off ten seconds
//     the first time and twice as long each time after, up to a minute, and
//     counted below none ([Stale.Failed]). Each removal is written twice, and
//     the second lands on whatever index answers after anything on its way
//     when the first was written; [Indexer.Reindex] says why that is enough.
//     A row put back meanwhile is a put the second time, and its line taken
//     out. A fill that stopped part way -- a process that died after Begin --
//     holds every second write until an operator's `search reindex` removes
//     what it left; the loop says so at ERROR once a minute after ten.
//   - A tenant put back: every row of it written again, and the line taken
//     out -- unless an older line taking the same tenant out is still in the
//     queue, waiting for its second write, which would take out again what
//     was put back. Then it is put off until that one is due, and done again
//     right after it, as many times as that one is put off, and once more a
//     minute after it was taken out, past any second write of it another
//     process -- an operator's pass beside the loop -- had on its way.
//   - A row whose document cannot be made, or is refused by the engine in a
//     pass in which it takes another write: put off by a wait of its own,
//     from two seconds and doubling with each time to five minutes, and
//     counted. It is no longer due, so the rows behind it go on at once.
//   - A line of a kind this build does not know -- a newer build's, during a
//     deploy: put off a minute at a time, and counted. A line of a type this
//     build does not search: taken out, and said.
//   - A tenant taken out, on an engine that cannot remove a tenant: on one
//     that can make its index again ([Reindexer]), the line waits its grace,
//     and then one reindex is every such line written before its Begin, all
//     taken out together after the swap -- the new index is made from the
//     rows, and those tenants have none. On one that can do neither, the
//     line is put off a minute at a time, counted, and said as an error each
//     time.
//
// So a burst of N rows erased is N/[Indexer.Batch] passes as they are read and
// as many again a grace later: each line is read twice, and nothing is read
// again and again while it waits. Lines written behind the burst are read in
// the passes right after its first, not after the grace.
//
// # When the engine does not answer
//
// A pass that fails -- an engine that does not answer, a database that
// blinked -- is followed by a wait that doubles, from [Indexer.Retry] up to a
// minute, and the queue keeps its lines: a write to the database succeeds as
// it did, and its line waits. The log says so when it begins, once a minute
// while it lasts, and when the engine takes a write again -- not when a pass
// merely finds nothing due. Nothing here gives up: an index that is behind is
// not a reason to stop answering requests, and [Indexer.Spin] answers an
// error only for a loop that was built without its parts.
//
// A batch the engine did not take is tried again a row at a time -- the rows
// put off the fewest times for failing first, then those never looked at, then
// those due the longest -- until the engine takes one. Its taking one is the
// only word there is that it is up, and so a row is counted as failing by
// itself only in a pass in which the engine took another write; the rows
// tried before then are counted as it does, and the rest of the batch is
// written in halves, a half it does not take in halves again, each row that
// fails alone put off at once. When the first four are not taken, the engine
// is taken to be down: the pass fails, and the four are held, not counted --
// a put fifteen seconds, so that the next pass tries other rows first and the
// engine back is written to within the minute; a removal two minutes, after
// which its next write is a second one (see [Indexer.Reindex]). So an engine
// that is down costs a pass a batch and four single writes, its outage leaves
// no row put off for having been tried during it, and a few rows it refuses
// at the head hold up nothing behind them -- though in a pass with nothing
// else to write, a row it refuses by itself looks like an engine down, and is
// counted only once a pass writes something besides it.
//
// # What it says
//
// Once a minute, from the queue ([Indexer.Behind]): that the index is behind,
// when the oldest line due was written more than a minute ago; that lines are
// put off, while any are, naming the oldest's kind, type and count -- as an
// error once it was written more than ten minutes ago.
//
// # Making the index again
//
// Before its first pass, and every minute after, a loop with a [Indexer.Shape]
// asks the engine what its index was made for, and when there is none -- one
// removed under it ([Indexer.RemoveIndexes]) included -- or it was made for
// another shape, makes it again from the rows ([Indexer.Reindex]), as a
// deployment that has just named an engine, or a build that searches a field
// more, starts. Its passes wait until that is done. A search answers from the
// old index until the new one is swapped in, and with none, Unavailable. A
// reindex that fails is tried again as a pass that failed is, after the same
// back-off; an engine that cannot make its index again ([Reindexer]) is said
// once in the log, and the loop keeps the index it has.
//
// It reads, at the same times, the line a server with no engine keeps
// ([Unkept]). Kept within the last few minutes: such a server is running now,
// and what it writes is not queued -- an index made now would be behind again
// at once, and the line taken out would be the only word of it lost -- so the
// loop leaves it, makes nothing for it, and says at ERROR once a minute that a
// replica runs with no engine named. Not kept for that long: the last such
// server is gone, and the loop makes the index again, then takes the line out
// only if its time is still the one it read before, so that a server with no
// engine that started meanwhile is not lost. An engine that cannot make its
// index again leaves it, counted, and said at ERROR each minute.
//
// # When it looks
//
// Every [Indexer.Every] with nothing due, and at once after a pass that read a
// whole batch. Nothing wakes it sooner: what a call wrote is put in the index
// before the call answers by [Fresh], and a loop that also listened for each
// write would be a second way of doing that.
type Indexer struct {
	// Queue is what it takes: `pd.SearchQueue(client)`.
	Queue Queue

	// Rows is the rows as they are now: `pd.SearchRows(client)`.
	Rows Rows

	// Engine is what it writes to.
	Engine Engine

	// Every is how long it waits with nothing due before it looks again;
	// zero is [DefaultIndexEvery].
	Every time.Duration

	// Batch is how many lines one pass takes; zero is [DefaultIndexBatch].
	Batch int

	// Retry is how long it waits after a pass that failed, doubled after
	// each one after it up to a minute; zero is [DefaultIndexRetry].
	Retry time.Duration

	// Grace is how long after a removal was written it is written once more
	// and its line taken out, measured on the database's clock from when the
	// pass that wrote it read its line: longer than any write of a document
	// can be on its way to the engine.
	// Zero is [DefaultIndexGrace]. One shorter than twice the minute the loop
	// waits on a call to the engine is refused: the second write would not be
	// after everything that could undo the first.
	Grace time.Duration

	// Now is this process's clock: what a row with no version of its own is
	// versioned by, what the removal of a row that is gone is versioned past,
	// and how often the loop looks at its index and says what the queue
	// holds. Nil is [time.Now]. It is not what a line is due at or put off
	// until, nor what the grace or the freshness of the line a server with no
	// engine keeps is measured on: those are the database's ([Queue.Now]),
	// one clock for every process.
	Now func() time.Time

	// Log is what it says what it does in -- the process's, which carries
	// its telemetry -- and nil is [slog.Default]. Handed over rather than
	// read off the context, as every core package's is: this one is linked
	// into adapters' modules through `resource`, and a logging library
	// imported here would be in each of theirs.
	Log *slog.Logger

	// Shape is what this build makes an index for: [ShapeOf] of the app's
	// `pd.SearchNames`. The loop compares it, as it starts and every minute
	// after, with what the engine's index was made for, and makes the index
	// again when they differ or there is none ([Indexer.Reindex]); a reindex
	// records it with the index it makes. Empty is a loop that never makes
	// the index again by itself, and an indexer that cannot be asked to.
	Shape string

	// Lease keeps two reindexes apart across the processes of a deployment
	// ([ReindexName]): the deployment's, as `spin.lease` names it. Nil keeps
	// them apart only within this process.
	Lease Lease
}

func (x Indexer) SpinName() string { return IndexerName }

func (x Indexer) log() *slog.Logger {
	if x.Log == nil {
		return slog.Default()
	}
	return x.Log
}

func (x Indexer) now() time.Time {
	now := time.Now
	if x.Now != nil {
		now = x.Now
	}

	// Cut to the microsecond, as every time a row holds is: a removal is
	// versioned a microsecond past what it follows, which is the least a
	// version an engine keeps as an integer of microseconds can move by.
	return now().UTC().Truncate(time.Microsecond)
}

func (x Indexer) batch() int {
	if x.Batch <= 0 {
		return DefaultIndexBatch
	}
	return x.Batch
}

func (x Indexer) grace() time.Duration {
	if x.Grace <= 0 {
		return DefaultIndexGrace
	}
	return x.Grace
}

// reindexes says whether this indexer can make its engine's index again.
func (x Indexer) reindexes() bool {
	_, ok := x.Engine.(Reindexer)
	return ok && x.Shape != ""
}

// check refuses an indexer built without its parts, or with a grace too short
// to be one.
func (x Indexer) check() error {
	switch {
	case x.Queue == nil:
		return errors.New("search: an indexer has no queue to take: pd.SearchQueue(client)")
	case x.Rows == nil:
		return errors.New("search: an indexer has no rows to read: pd.SearchRows(client)")
	case x.Engine == nil:
		return errors.New("search: an indexer has no engine to write to")
	case x.Grace != 0 && x.Grace < 2*indexWriteMost:
		return fmt.Errorf("search: an indexer's Grace of %s is shorter than twice the %s it waits on a write to the engine, "+
			"so a removal's second write could land before a put it is to follow", x.Grace, indexWriteMost)
	}
	return nil
}

// failWait is what a line is put off by the `n`th time it fails by itself.
func failWait(n int) time.Duration { return doubled(indexFailFirst, indexFailMost, n) }

// fillWait is what a removal's line due its second write is put off by while a
// new index is filled, the `n`th time.
func fillWait(n int) time.Duration { return doubled(indexFillWait, indexFillWaitMost, n) }

// doubled is `first` doubled for each time after the first of `n`, up to
// `most`.
func doubled(first, most time.Duration, n int) time.Duration {
	d := first
	for i := 1; i < n && d < most; i++ {
		d *= 2
	}
	return min(d, most)
}

// Spin runs passes until ctx is done; see [Indexer] for when and for what it
// does with a failure. It answers an error only when it was built without a
// queue, rows or an engine, or with a grace too short -- which ends the
// process, since a deployment that named an engine and keeps no index of it is
// one nothing else would mention.
func (x Indexer) Spin(ctx context.Context) error {
	if err := x.check(); err != nil {
		return err
	}

	l := x.log()
	engine := slog.String("engine", fmt.Sprintf("%T", x.Engine))
	if _, ok := x.Engine.(TenantRemover); !ok {
		if x.reindexes() {
			l.WarnContext(ctx, "search: the engine cannot take out a tenant's documents at once; "+
				"a tenant taken out of the deployment whole is the index made again, once its line is older than the grace", engine)
		} else {
			l.ErrorContext(ctx, "search: the engine can neither take out a tenant's documents nor make its index again; "+
				"a tenant taken out of the deployment whole keeps its documents in the index, and its line in the queue, until an operator removes them", engine)
		}
	}
	if _, ok := x.Engine.(Reindexer); !ok && x.Shape != "" {
		l.WarnContext(ctx, "search: the engine cannot make its index again; "+
			"an index of another shape, or none, stays as it is until it is made with the engine's own tools", engine)
	}

	every := cmp.Or(x.Every, DefaultIndexEvery)
	first := cmp.Or(x.Retry, DefaultIndexRetry)

	s := &spun{}
	var (
		down    time.Time     // since when the engine has taken no write; zero while it does
		said    time.Time     // when that was last said
		backoff time.Duration // the next wait after a pass that fails
	)
	for {
		var (
			p   passed
			err error
		)
		if now := x.now(); s.checked.IsZero() || now.Sub(s.checked) >= indexCheck {
			if err = x.ensure(ctx, s); err == nil {
				s.checked = now
			}
		}
		if err == nil {
			p, err = x.pass(ctx)
		}
		if ctx.Err() != nil {
			return nil
		}

		// Kept current again when the engine took a write, and not when a pass
		// found nothing due: while the engine is down the lines it was tried
		// with are held a few seconds, and a pass in between reads nothing --
		// which says nothing of the engine.
		now := x.now()
		if p.wrote && !down.IsZero() {
			l.InfoContext(ctx, "search: the index is kept current again", slog.Duration("after", now.Sub(down)))
			down, backoff = time.Time{}, 0
		}
		wait := every
		switch {
		case err != nil:
			switch {
			case down.IsZero():
				down, said = now, now
				l.WarnContext(ctx, "search: the index is not kept current; what changed waits in the queue",
					slog.Any("err", err))
			case now.Sub(said) >= indexRetryMost:
				said = now
				l.WarnContext(ctx, "search: the index is still not kept current; what changed waits in the queue",
					slog.Duration("for", now.Sub(down)), slog.Any("err", err))
			}
			backoff = cmp.Or(backoff, first)
			wait, backoff = backoff, min(2*backoff, indexRetryMost)

		case down.IsZero():
			backoff = 0
			fallthrough
		default:
			if p.read >= x.batch() {
				wait = 0
			}
		}
		x.say(ctx, s, now)

		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-t.C:
		}
	}
}

// spun is what one [Indexer.Spin] keeps between its passes: only when it last
// did and said things. What it knows of the lines is in the queue.
type spun struct {
	checked time.Time // when the engine's index and the line a server with no engine keeps were last read
	said    time.Time // when the queue was last said
	behind  bool      // the index was last said to be behind
	fillAt  time.Time // since when an index has been seen beside the one that answers, on the database's clock; zero while none is
}

// say says in the log, once every [indexSay], what the queue holds that is
// worth saying: that the index is behind -- the oldest line due was written
// more than that ago -- and once that it is not any more; and that lines are
// put off, while any are, naming the oldest's kind, type and count, as an error
// once it was written more than [indexPutOffLong] ago. All of it read from the
// queue, so it says what any process's [Indexer.Behind] would.
func (x Indexer) say(ctx context.Context, s *spun, at time.Time) {
	if !s.said.IsZero() && at.Sub(s.said) < indexSay {
		return
	}
	now, err := x.Queue.Now(ctx)
	if err != nil {
		// What could not be read is said by the next pass that fails.
		return
	}
	c, err := x.Queue.Count(ctx, now)
	if err != nil {
		return
	}
	s.said = at

	l := x.log()
	switch age := age(c.Oldest.At, now); {
	case c.Due > 0 && age >= indexSay:
		s.behind = true
		l.WarnContext(ctx, "search: the index is behind the database", slog.Int("lines", c.Due), slog.Duration("oldest", age))
	case s.behind:
		s.behind = false
		l.InfoContext(ctx, "search: the index has caught up with the database")
	}

	if c.PutOff == 0 {
		return
	}
	v := c.PutOffOldest
	age := age(v.At, now)
	attrs := []any{slog.Int("lines", c.PutOff), slog.String("kind", v.Kind.String()), slog.Int("kind_number", int(v.Kind)),
		slog.String("type", v.Type), slog.Int("failed", v.Failed), slog.Int("most", c.PutOffMost),
		slog.Duration("oldest", age), slog.String("line", v.Id.String())}
	const putOff = "search: lines are put off in the queue: rows whose documents could not be made or were refused by themselves, " +
		"kinds this build does not know, or what the engine cannot do"
	if age >= indexPutOffLong {
		l.ErrorContext(ctx, putOff, attrs...)
		return
	}
	l.WarnContext(ctx, putOff, attrs...)
}

// Behind is how far an index is behind the database: what is in the queue, by
// what the loop does with it.
type Behind struct {
	// Due is how many lines are due now -- written and not yet done, or put
	// off and due again -- and Oldest when the oldest of them was written;
	// zero with none. What the loop says "behind" of.
	Due    int
	Oldest time.Time

	// PutOff is how many lines are put off for failing -- a row whose
	// document could not be made or was refused by itself while the engine
	// took others, a kind this build does not know, a line the engine cannot
	// do -- and not yet due again; PutOffOldest is when the oldest of them
	// was written, and PutOffMost the most times any of them was put off.
	PutOff       int
	PutOffOldest time.Time
	PutOffMost   int

	// Waiting is how many lines are a removal written once and waiting for
	// its second write ([Indexer.Grace]) -- and, for a few seconds, lines
	// tried in a pass the engine took nothing of, which the queue does not
	// tell apart from them.
	Waiting int

	// WaitingOnFill is how many lines are a removal's second write put off
	// because a new index is being filled: a reindex running, or one that
	// stopped part way, which holds them until `search reindex` removes it.
	WaitingOnFill int

	// Unkept is the last time a server with no engine said it was running
	// ([Unkept]), and zero when none has since an index was last made again
	// for it.
	Unkept time.Time
}

// Age is how old the oldest line due is at `now`: zero with none.
func (b Behind) Age(now time.Time) time.Duration { return age(b.Oldest, now) }

// PutOffAge is how old the oldest line put off for failing is at `now`: zero
// with none.
func (b Behind) PutOffAge(now time.Time) time.Duration { return age(b.PutOffOldest, now) }

func age(t, now time.Time) time.Duration {
	if t.IsZero() {
		return 0
	}
	return max(now.Sub(t), 0)
}

// Behind is how far the index is behind the database now, read from the
// queue at the database's now: so every process says the same. No wall.
func (x Indexer) Behind(ctx context.Context) (Behind, error) {
	now, err := x.Queue.Now(ctx)
	if err != nil {
		return Behind{}, err
	}
	c, err := x.Queue.Count(ctx, now)
	if err != nil {
		return Behind{}, err
	}
	return Behind{
		Due: c.Due, Oldest: c.Oldest.At,
		PutOff: c.PutOff, PutOffOldest: c.PutOffOldest.At, PutOffMost: c.PutOffMost,
		Waiting: c.Waiting, WaitingOnFill: c.WaitingOnFill,
		Unkept: c.Unkept,
	}, nil
}

// Pass does the batch of lines due once, as the loop does, and answers how
// many lines it took out; see [Indexer] for which those are and what becomes
// of the rest. One that fails answers why, having taken out or put off what
// it got to.
//
// What the loop does besides -- making the index again, reading the line a
// server with no engine keeps -- it does not do.
func (x Indexer) Pass(ctx context.Context) (int, error) {
	if err := x.check(); err != nil {
		return 0, err
	}
	p, err := x.pass(ctx)
	return p.taken, err
}

// passed is what one pass did.
type passed struct {
	read  int  // lines it read
	taken int  // lines it took out
	wrote bool // the engine took a write of it
}

// fate is what a pass decided for a line: taken out, or put off until, for
// why.
type fate struct {
	taken bool
	until time.Time
	why   PutOffFor
}

// turn is one pass's batch, and what it decided for each line, which it
// writes to the queue as it ends -- but for a row that failed by itself,
// which is put off at once.
type turn struct {
	x Indexer

	// now is the database's clock as the pass read its lines ([Queue.Now]):
	// what every line it puts off is put off from, the grace included, which
	// is measured from when a removal's line was read.
	now time.Time

	fates map[pdid.Id]fate
	order []pdid.Id

	// failed is the lines put off for failing: written to the queue at
	// once, and only recorded here.
	failed map[pdid.Id]bool

	// wrote says the engine took a write in this pass: the only word there
	// is that it is up, and so that a line that failed did so by itself.
	wrote bool

	// tried is the lines that failed while the engine had taken nothing in
	// this pass: counted as failing once it takes something, and held, not
	// counted, if it never does.
	tried []held

	// misses is how many rows in a row failed by themselves since the engine
	// last took a write in this pass.
	misses int

	// filling is whether a new index is being filled, asked once a pass and
	// only when a removal's line is due a second time; nil until then.
	filling *bool

	// erased is every line taking a tenant out, read once a pass and only
	// when a line putting one back is done; nil until then.
	erased []Stale

	reindexed bool
}

// held is a line that failed while the engine had taken nothing, and whether
// what it writes is a removal -- or could be: a row that could not be read is.
type held struct {
	v       Stale
	removal bool
}

func (t *turn) decide(v Stale, f fate) {
	if _, ok := t.fates[v.Id]; !ok {
		t.order = append(t.order, v.Id)
	}
	t.fates[v.Id] = f
}

func (t *turn) take(v Stale) { t.decide(v, fate{taken: true}) }

func (t *turn) putOff(v Stale, until time.Time, why PutOffFor) {
	t.decide(v, fate{until: until, why: why})
}

// second puts `v`, a removal written once, off by the grace.
func (t *turn) second(v Stale) { t.putOff(v, t.now.Add(t.x.grace()), PutOffSecond) }

// waitFill puts `v`, a removal due its second write, off while a new index is
// filled: longer each time it is.
func (t *turn) waitFill(v Stale) {
	t.putOff(v, t.now.Add(fillWait(1-min(v.Failed, 0))), PutOffFill)
}

// took is the engine taking a write of this pass: the lines that failed
// before it did are counted now, each having failed by itself.
func (t *turn) took(ctx context.Context) error {
	t.wrote, t.misses = true, 0
	if len(t.tried) == 0 {
		return nil
	}
	vs := make([]Stale, len(t.tried))
	for i, h := range t.tried {
		vs[i] = h.v
	}
	t.tried = nil
	return t.fail(ctx, vs...)
}

// missed is `vs` failing: counted at once if the engine took a write in this
// pass, and kept to be held or counted once it is known whether it does.
func (t *turn) missed(ctx context.Context, removal bool, vs ...Stale) error {
	if t.wrote {
		return t.fail(ctx, vs...)
	}
	for _, v := range vs {
		t.tried = append(t.tried, held{v, removal})
		t.decide(v, fate{})
	}
	return nil
}

// fail puts `vs` off for failing, in the queue at once: a row that failed by
// itself is never what the next pass, or the next try in this one, tries
// first.
func (t *turn) fail(ctx context.Context, vs ...Stale) error {
	return t.failFor(ctx, func(v Stale) time.Duration { return failWait(v.failures() + 1) }, vs...)
}

// failFor is [turn.fail], each of `vs` put off by `wait` of it.
func (t *turn) failFor(ctx context.Context, wait func(Stale) time.Duration, vs ...Stale) error {
	by := map[time.Time][]pdid.Id{}
	for _, v := range vs {
		until := t.now.Add(wait(v))
		by[until] = append(by[until], v.Id)
		t.decide(v, fate{until: until, why: PutOffFailed})
		t.failed[v.Id] = true
	}
	for _, until := range slices.SortedFunc(maps.Keys(by), time.Time.Compare) {
		if err := t.x.Queue.PutOff(ctx, by[until], until, PutOffFailed); err != nil {
			return fmt.Errorf("search: put off %d lines that failed: %w", len(by[until]), err)
		}
	}
	return nil
}

// minute is what a line this build cannot do is put off by, each time.
func minute(Stale) time.Duration { return indexUnknownWait }

// done says the pass decided something for `v` already: a line a reindex in
// it covered.
func (t *turn) done(v Stale) bool {
	_, ok := t.fates[v.Id]
	return ok
}

// isFilling is whether a new index is being filled: by this process, or --
// asked of the engine once a pass -- by any.
func (t *turn) isFilling(ctx context.Context) (bool, error) {
	if t.filling != nil {
		return *t.filling, nil
	}
	filling := len(reindexing) > 0
	if r, ok := t.x.Engine.(Reindexer); ok && !filling {
		var st IndexState
		if err := guard(func() (err error) { st, err = r.IndexState(ctx); return err }); err != nil {
			return false, fmt.Errorf("search: what index the engine has: %w", err)
		}
		filling = st.Filling
	}
	t.filling = &filling
	return filling, nil
}

// flush writes to the queue what the pass decided and has not written yet,
// and answers how many lines it took out. The lines that failed in a pass the
// engine took nothing of are held: not counted, for nothing says they are what
// is wrong.
func (t *turn) flush(ctx context.Context) (int, error) {
	for _, h := range t.tried {
		wait := indexHeld
		if h.removal {
			wait = indexHeldRemoval
		}
		t.putOff(h.v, t.now.Add(wait), PutOffHeld)
	}
	t.tried = nil

	type off struct {
		until time.Time
		why   PutOffFor
	}
	take := []pdid.Id{}
	offs := map[off][]pdid.Id{}
	for _, id := range t.order {
		switch f := t.fates[id]; {
		case t.failed[id]:
		case f.taken:
			take = append(take, id)
		default:
			k := off{f.until, f.why}
			offs[k] = append(offs[k], id)
		}
	}
	keys := slices.SortedFunc(maps.Keys(offs), func(a, b off) int { return cmp.Or(a.until.Compare(b.until), cmp.Compare(a.why, b.why)) })
	for _, k := range keys {
		if err := t.x.Queue.PutOff(ctx, offs[k], k.until, k.why); err != nil {
			return 0, fmt.Errorf("search: put off %d lines: %w", len(offs[k]), err)
		}
	}
	if len(take) == 0 {
		return 0, nil
	}
	if _, err := t.x.Queue.Remove(ctx, take); err != nil {
		// Written, and not taken out: the next pass writes the same again.
		return 0, fmt.Errorf("search: take %d lines out of the queue: %w", len(take), err)
	}
	return len(take), nil
}

// pass does the batch of lines due now, on the database's clock.
func (x Indexer) pass(ctx context.Context) (passed, error) {
	now, err := x.Queue.Now(ctx)
	if err != nil {
		return passed{}, fmt.Errorf("search: the queue's clock: %w", err)
	}
	lines, err := x.Queue.Due(ctx, now, x.batch())
	if err != nil {
		return passed{}, fmt.Errorf("search: the queue: %w", err)
	}
	if len(lines) == 0 {
		return passed{}, nil
	}

	t := &turn{x: x, now: now, fates: map[pdid.Id]fate{}, failed: map[pdid.Id]bool{}}
	err = x.do(ctx, t, lines)

	// What it got to is written, a pass that failed part way included: a
	// removal written and not put off would be written once more as a first,
	// which is safe and a grace later than need be.
	n, ferr := t.flush(ctx)
	if err == nil {
		err = ferr
	}
	return passed{read: len(lines), taken: n, wrote: t.wrote}, err
}

// do decides what becomes of each of `lines`, in the order of their keys: a
// run of rows at a time, and each line about a whole tenant by itself, so a
// tenant taken out and put back in one batch ends put back.
func (x Indexer) do(ctx context.Context, t *turn, lines []Stale) error {
	l := x.log()
	known := map[string]bool{}
	for _, typ := range x.Rows.Types() {
		known[typ] = true
	}

	run := []Stale{}
	flush := func() error {
		if len(run) == 0 {
			return nil
		}
		err := x.rows(ctx, t, run)
		run = run[:0]
		return err
	}
	for _, v := range lines {
		if t.done(v) {
			continue
		}
		switch v.Kind {
		case StaleRow:
			if !known[v.Type] {
				l.WarnContext(ctx, "search: a line of a type this build does not search; taken out",
					slog.String("type", v.Type), slog.String("row", v.Object.String()))
				t.take(v)
				continue
			}
			run = append(run, v)

		case StaleTenantErased, StaleTenantRestored:
			if err := flush(); err != nil {
				return err
			}
			if err := x.whole(ctx, t, v); err != nil {
				return err
			}

		case StaleEverything:
			// Never due ([Queue.Due]); its time is a server's word, and is
			// not the loop's to move.

		default:
			// A newer build's: looked at again each minute, for when this
			// one is that build.
			if err := t.failFor(ctx, minute, v); err != nil {
				return err
			}
		}
	}
	return flush()
}

// row decides what becomes of a line of a row whose document, or removal,
// was just written.
func (x Indexer) row(ctx context.Context, t *turn, v Stale, removal bool) error {
	switch {
	case !removal:
		t.take(v)
	case v.second():
		filling, err := t.isFilling(ctx)
		if err != nil {
			return err
		}
		if filling {
			t.waitFill(v)
			return nil
		}
		t.take(v)
	default:
		t.second(v)
	}
	return nil
}

// rows does a run of lines of rows: [Indexer.Refresh] of all of them, and when
// that fails, of each row by itself until one is taken, and then of halves, so
// that a row whose document cannot be read or written does not hold up the
// rest.
func (x Indexer) rows(ctx context.Context, t *turn, run []Stale) error {
	// A removal's line due its second write, while a new index is filled, is
	// not written now: it is to land on the index that answers after.
	if slices.ContainsFunc(run, Stale.second) {
		filling, err := t.isFilling(ctx)
		if err != nil {
			return err
		}
		if filling {
			kept := run[:0:0]
			for _, v := range run {
				if v.second() {
					t.waitFill(v)
					continue
				}
				kept = append(kept, v)
			}
			run = kept
		}
	}
	if len(run) == 0 {
		return nil
	}

	removed, err := x.refresh(ctx, run)
	if err == nil {
		if err := t.took(ctx); err != nil {
			return err
		}
		return x.decided(ctx, t, run, removed)
	}
	return x.alone(ctx, t, run, err)
}

// decided decides what becomes of each of `lines`, written.
func (x Indexer) decided(ctx context.Context, t *turn, lines []Stale, removed map[rowKey]bool) error {
	for _, v := range lines {
		if err := x.row(ctx, t, v, removed[rowKey{v.Type, v.Object}]); err != nil {
			return err
		}
	}
	return nil
}

// alone does a run the engine did not take as one write. Until the engine
// takes something in this pass it is asked one row at a time -- the rows put
// off the fewest times for failing first, then the ones never put off, then
// the ones due the longest -- for its taking one is the only word that it is
// up; when [indexProbe] of them in a row are not taken, it is taken to be
// down, and the pass fails. Once it has taken one, the rest are written in
// halves, and a half it does not take in halves again: so one row it refuses
// in a run of n costs about 2*log2(n) writes rather than n.
func (x Indexer) alone(ctx context.Context, t *turn, run []Stale, err error) error {
	byRow := map[rowKey][]Stale{}
	order := []rowKey{}
	for _, v := range run {
		k := rowKey{v.Type, v.Object}
		if _, ok := byRow[k]; !ok {
			order = append(order, k)
		}
		byRow[k] = append(byRow[k], v)
	}
	first := func(k rowKey) Stale {
		v := byRow[k][0]
		for _, w := range byRow[k][1:] {
			v.Failed = min(v.Failed, w.Failed)
			if v.Due.IsZero() || (!w.Due.IsZero() && w.Due.Before(v.Due)) {
				v.Due = w.Due
			}
		}
		return v
	}
	slices.SortStableFunc(order, func(a, b rowKey) int {
		va, vb := first(a), first(b)
		return cmp.Or(
			cmp.Compare(va.failures(), vb.failures()),
			cmp.Compare(putOff(va), putOff(vb)),
			va.Due.Compare(vb.Due),
		)
	})

	for i, k := range order {
		if t.wrote {
			return x.halves(ctx, t, order[i:], byRow)
		}
		r, rerr := x.refresh(ctx, byRow[k])
		if rerr == nil {
			if err := t.took(ctx); err != nil {
				return err
			}
			if err := x.decided(ctx, t, byRow[k], r); err != nil {
				return err
			}
			continue
		}
		removal, read := r[k]
		if err := t.missed(ctx, removal || !read, byRow[k]...); err != nil {
			return err
		}
		if t.misses++; t.misses >= indexProbe {
			return err
		}
	}
	if !t.wrote {
		return err
	}
	return nil
}

// halves does `keys` as one write, and when the engine does not take it, each
// half of them so, down to a row that fails by itself, which is counted and
// put off at once. Only after the engine took a write in this pass: a row
// failing then is what is wrong, and not the engine -- unless [indexProbe] of
// them in a row fail, when the pass takes it that the engine went down
// meanwhile, and stops.
func (x Indexer) halves(ctx context.Context, t *turn, keys []rowKey, byRow map[rowKey][]Stale) error {
	lines := []Stale{}
	for _, k := range keys {
		lines = append(lines, byRow[k]...)
	}
	r, err := x.refresh(ctx, lines)
	if err == nil {
		if err := t.took(ctx); err != nil {
			return err
		}
		return x.decided(ctx, t, lines, r)
	}
	if len(keys) == 1 {
		if ferr := t.fail(ctx, lines...); ferr != nil {
			return ferr
		}
		if t.misses++; t.misses >= indexProbe {
			return err
		}
		return nil
	}
	mid := len(keys) / 2
	if err := x.halves(ctx, t, keys[:mid], byRow); err != nil {
		return err
	}
	return x.halves(ctx, t, keys[mid:], byRow)
}

// whole does a line about a whole tenant.
func (x Indexer) whole(ctx context.Context, t *turn, v Stale) error {
	switch v.Kind {
	case StaleTenantRestored:
		if err := x.tenant(ctx, v); err != nil {
			if ferr := t.missed(ctx, false, v); ferr != nil {
				return ferr
			}
			return err
		}
		if err := t.took(ctx); err != nil {
			return err
		}
		until, wait, err := x.heldBy(ctx, t, v)
		if err != nil {
			return err
		}
		if wait {
			t.putOff(v, until, PutOffSecond)
			return nil
		}
		t.take(v)
		return nil

	case StaleTenantErased:
		if r, ok := x.Engine.(TenantRemover); ok {
			if v.second() {
				filling, err := t.isFilling(ctx)
				if err != nil {
					return err
				}
				if filling {
					t.waitFill(v)
					return nil
				}
			}
			err := x.call(ctx, func(ctx context.Context) error { return r.RemoveTenant(ctx, v.Object) })
			if err != nil {
				if ferr := t.missed(ctx, true, v); ferr != nil {
					return ferr
				}
				return fmt.Errorf("search: take out the documents of tenant %s: %w", v.Object, err)
			}
			if err := t.took(ctx); err != nil {
				return err
			}
			if v.second() {
				t.take(v)
				return nil
			}
			t.second(v)
			return nil
		}

		if !x.reindexes() {
			if err := t.failFor(ctx, minute, v); err != nil {
				return err
			}
			x.log().ErrorContext(ctx, "search: a tenant was taken out of the deployment whole, and the engine can neither take out its documents "+
				"nor make its index again: its documents stay in the index, and its line in the queue, until an operator removes them",
				slog.String("tenant", v.Object.String()), slog.Int("failed", v.failures()+1), slog.Duration("oldest", age(v.At, t.now)))
			return nil
		}
		if !v.second() {
			// Made again once nothing read before the tenant went can be on
			// its way to the new index, and not before.
			t.second(v)
			return nil
		}
		filling, err := t.isFilling(ctx)
		if err != nil {
			return err
		}
		if filling {
			t.waitFill(v)
			return nil
		}
		if t.reindexed {
			t.putOff(v, t.now.Add(indexFillWait), PutOffSecond)
			return nil
		}
		return x.reindexErased(ctx, t)
	}
	return nil
}

// reindexErased makes the index again for the lines taking a tenant out, on an
// engine that cannot take one out by itself, and takes out every such line
// the new index is made without the tenant of: one put off for its grace at
// least [indexWriteMost] before the reindex began, which is every line read
// once before then. A put of such a tenant's row read before the line was
// written is on its way for at most that long, and so landed before Begin and
// not in the new index. The lines read later -- written meanwhile, or during
// the fill -- wait for the next. Both ends are the database's clock: a line's
// time, and the pass's now, which is no later than the reindex's Begin.
func (x Indexer) reindexErased(ctx context.Context, t *turn) error {
	vs, err := x.Queue.OfKind(ctx, StaleTenantErased)
	if err != nil {
		return fmt.Errorf("search: the queue: %w", err)
	}
	began := t.now
	covered := []Stale{}
	for _, v := range vs {
		if v.second() && !v.Due.Add(-x.grace()).After(began.Add(-indexWriteMost)) {
			covered = append(covered, v)
		}
	}
	if _, err := x.Reindex(ctx); err != nil {
		return err
	}
	t.reindexed = true
	if err := t.took(ctx); err != nil {
		return err
	}
	for _, v := range covered {
		t.take(v)
	}
	return nil
}

// heldBy says whether a line putting tenant v.Object back is to be done again
// after an older line taking the same tenant out that is still in the queue,
// and until when it is put off: when the latest such line is next due, as this
// pass left it. The older line's second write would otherwise take out again
// what this one put back. Due at the same time, the older comes first in a
// pass, by its key, and this one after it; and once more a minute after this
// pass took the older out, for a second write of it another process had on
// its way.
func (x Indexer) heldBy(ctx context.Context, t *turn, v Stale) (time.Time, bool, error) {
	if t.erased == nil {
		vs, err := x.Queue.OfKind(ctx, StaleTenantErased)
		if err != nil {
			return time.Time{}, false, fmt.Errorf("search: the queue: %w", err)
		}
		t.erased = vs
	}

	var until time.Time
	is := false
	for _, e := range t.erased {
		if e.Object != v.Object || bytes.Compare(e.Id[:], v.Id[:]) >= 0 {
			continue
		}
		due := e.Due
		if f, ok := t.fates[e.Id]; ok {
			due = f.until
			if f.taken {
				// Its second write was this pass's; another process may
				// have one of the same line on its way still -- an
				// operator's pass beside the loop -- which lands within
				// the minute a write may take.
				due = t.now.Add(indexWriteMost)
			}
		}
		is = true
		until = later(until, later(due, t.now))
	}
	return until, is, nil
}

// putOff is 1 for a line put off before, and 0 for one never looked at.
func putOff(v Stale) int {
	if v.Due.IsZero() {
		return 0
	}
	return 1
}

// Refresh writes the documents of the rows `lines` name, made from the rows as
// they are now, as a pass does -- a read and a write for each type, a chunk at
// a time, at the versions the package comment gives -- and leaves the queue as
// it is. Only lines of [StaleRow] are read; a line's Id is not.
//
// It is what a pass does with a run of lines, and what writes the rows a call
// wrote before the call answers: a document written so and again by the pass
// that takes its line is the same document at the same version, or a later
// one.
func (x Indexer) Refresh(ctx context.Context, lines []Stale) error {
	_, err := x.refresh(ctx, lines)
	return err
}

type rowKey struct {
	typ string
	id  pdid.Id
}

// refresh is [Indexer.Refresh], and answers, of each row it read, whether what
// it wrote of it is a removal -- also when the write failed, for what holds a
// line tried while the engine took nothing to know whether it is a removal. A
// row whose read failed is not in it.
func (x Indexer) refresh(ctx context.Context, lines []Stale) (map[rowKey]bool, error) {
	removed := map[rowKey]bool{}
	if len(lines) == 0 {
		return removed, nil
	}

	// Many lines of one row are one read, and the removal of one that is gone
	// is versioned past the latest of them.
	at := map[rowKey]time.Time{}
	byType := map[string][]pdid.Id{}
	for _, v := range lines {
		if v.Kind != StaleRow {
			continue
		}
		k := rowKey{v.Type, v.Object}
		if t, ok := at[k]; ok {
			at[k] = later(t, v.At)
			continue
		}
		at[k] = v.At
		byType[v.Type] = append(byType[v.Type], v.Object)
	}

	for _, typ := range slices.Sorted(maps.Keys(byType)) {
		for ids := range slices.Chunk(byType[typ], indexChunk) {
			read := x.now()
			rows, err := x.Rows.Read(ctx, typ, ids)
			if err != nil {
				return removed, fmt.Errorf("search: read %d rows of %s: %w", len(ids), typ, err)
			}
			after := x.now()

			found := map[pdid.Id]bool{}
			ops := make([]Op, 0, len(ids))
			for _, r := range rows {
				found[r.Doc.ID] = true
				o := op(r, read, at[rowKey{typ, r.Doc.ID}], after)
				ops = append(ops, o)
				removed[rowKey{typ, r.Doc.ID}] = o.Remove
			}
			for _, id := range ids {
				if !found[id] {
					// Gone: nothing is left of it to be versioned by but when
					// it was said to be stale and now. Its identifier is never
					// written again, so nothing that follows it is a write it
					// could hide.
					ops = append(ops, Remove(typ, id, later(at[rowKey{typ, id}], after).Add(time.Microsecond)))
					removed[rowKey{typ, id}] = true
				}
			}
			if err := x.write(ctx, ops); err != nil {
				return removed, err
			}
		}
	}
	return removed, nil
}

// tenant writes again every row of the tenant a line says was put back.
func (x Indexer) tenant(ctx context.Context, v Stale) error {
	for _, typ := range x.Rows.Types() {
		after := pdid.Nil
		for {
			read := x.now()
			rows, err := x.Rows.Tenant(ctx, typ, v.Object, after, indexChunk)
			if err != nil {
				return fmt.Errorf("search: read the rows of %s in tenant %s: %w", typ, v.Object, err)
			}
			now := x.now()

			ops := make([]Op, len(rows))
			for i, r := range rows {
				ops[i] = op(r, read, v.At, now)
			}
			if err := x.write(ctx, ops); err != nil {
				return err
			}
			if len(rows) < indexChunk {
				break
			}
			after = rows[len(rows)-1].Doc.ID
		}
	}
	return nil
}

// op is the write that makes `r` what its index holds: its document, or its
// removal. `read` is when it was read, the version of a row with none of its
// own; `stale` is the latest line that named it, and `now` is after the read.
// See the package comment for why each is what it is.
//
// An erased row of an entity with a version is removed past its own state --
// a microsecond past its version or when it was erased, whichever is later --
// and past nothing else. Not past the clock, nor the line: a row put back
// after is stamped by its writer when it is, and a removal versioned by this
// process's clock, read after the restore committed or running ahead, would
// be newer than the put of the row put back, which would then never be found.
// The microsecond is so that a put of the row at its last version -- of an
// erase that did not stamp one -- is older than the removal, not tied with it.
func op(r Row, read, stale, now time.Time) Op {
	d := r.Doc
	if r.Erased.IsZero() {
		if d.Version.IsZero() {
			d.Version = read
		}
		return Put(d)
	}

	if !d.Version.IsZero() {
		return Remove(d.Type, d.ID, later(d.Version, r.Erased).Add(time.Microsecond))
	}
	// No version of its own: nothing but the clock to put it past a put of
	// the row, which was versioned by a clock too.
	return Remove(d.Type, d.ID, later(r.Erased, later(stale, now)).Add(time.Microsecond))
}

// write hands `ops` to the engine a chunk at a time. An engine that panics
// has failed, as one that answered an error has: the pass is done again.
func (x Indexer) write(ctx context.Context, ops []Op) error {
	for part := range slices.Chunk(ops, indexChunk) {
		if err := x.call(ctx, func(ctx context.Context) error { return x.Engine.Write(ctx, part) }); err != nil {
			return fmt.Errorf("search: write %d documents: %w", len(part), err)
		}
	}
	return nil
}

// call is one call to the engine that writes, bounded by [indexWriteMost] --
// what a removal's grace is longer than -- or ctx's deadline, if that is
// sooner, and guarded.
func (x Indexer) call(ctx context.Context, f func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, indexWriteMost)
	defer cancel()
	return guard(func() error { return f(ctx) })
}

// guard is `f`, with a panic answered as an error. The adapter is another
// module's code, and one that panics on a write is an engine that did not take
// it, not a reason to take down the process that answers requests.
func guard(f func() error) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("the engine panicked: %v", v)
		}
	}()
	return f()
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
