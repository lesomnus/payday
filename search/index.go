package search

import (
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
	// DefaultIndexEvery is how long it waits, with nothing in the queue,
	// before it looks again: about how long a write takes to be found by a
	// search when nothing else puts it in the index sooner.
	DefaultIndexEvery = time.Second

	// DefaultIndexBatch is how many lines of the queue one pass takes.
	DefaultIndexBatch = 256

	// DefaultIndexRetry is how long it waits after the first pass that failed;
	// each one after waits twice as long, up to [indexRetryMost].
	DefaultIndexRetry = time.Second

	// DefaultIndexGrace is how long a line whose row was removed stays in the
	// queue after it was written, and is done again whenever the loop reads
	// the queue from its head: longer than any write of a document can be on
	// its way to an engine. A write is bounded by [indexWriteMost] here and
	// by [DefaultFreshWait] in [Fresh] -- each its context's deadline, which
	// an adapter's own request timeout bounds where it does not heed one --
	// so five minutes is a minute's write three times over and some. See
	// [Indexer.Reindex] for what it is for.
	DefaultIndexGrace = 5 * time.Minute

	// indexRetryMost is the longest it waits between two passes that fail,
	// and how often it says, while they do, that they still do. Not a knob:
	// an index a minute behind its engine coming back is what a deployment
	// is promised, and a longer wait would be a setting that makes it later.
	indexRetryMost = time.Minute

	// indexChunk is how many rows it reads at once, and how many writes it
	// hands an engine at once.
	indexChunk = 500

	// indexBehind is how old the oldest line it has not yet done may be
	// before the log says the index is behind, and how often it says so
	// again while it is; and how often it says, while it leaves lines in the
	// queue, that it does.
	indexBehind = time.Minute

	// indexRewind is how often the loop reads the queue from its head again,
	// rather than on from the last line it read: a line it left is looked at
	// again -- a newer build's, which this one may have become, or one whose
	// row could not be written by itself -- and a removal's line is done
	// again and, past [Indexer.Grace], taken out. It is also how often the
	// loop asks the engine whether it still has an index.
	indexRewind = time.Minute

	// indexLeftLong is how long a line may have been left before saying so
	// is an error rather than a warning: a newer build's line during a
	// deploy is left for a moment and is no one's to act on, and one left
	// this long is.
	indexLeftLong = 10 * time.Minute

	// indexWriteMost is the longest the loop waits on one call to the
	// engine: what bounds how long a write of its is on its way, which the
	// grace is longer than.
	indexWriteMost = time.Minute

	// indexProbe is how many lines, after a batch the engine did not take,
	// are tried one at a time before the engine is taken to be down: one of
	// them taken says the batch held a line nothing will take, and none of
	// them, an engine that takes nothing. Few, so that an engine that is down
	// is not asked a batch's worth of single writes each pass.
	indexProbe = 4
)

// Indexer is the loop that keeps an engine's index in step with the database
// (payday#379): it reads the oldest lines of the [Queue], makes again the
// document of each row they name from the row as it is now ([Rows]), writes
// those to the [Engine] -- a put for a row that is there, a removal for one
// that is gone or erased -- and then takes out the lines whose work nothing
// can undo any more. It is a `spin.Spinner` called [IndexerName], which a
// lease runs in one process of a deployment.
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
// lines of one row in a batch are one read. A pass that fails takes nothing
// out of the queue, and the next one makes the same documents again, which
// the versions make safe; see the package comment.
//
// # When a line is taken out
//
// A line is done when its document, or its removal, was written; it is taken
// out when nothing already on its way can undo that:
//
//   - A line whose row was put is taken out once it is done -- unless the
//     engine is filling a new index ([IndexState.Filling], asked as each pass
//     begins, or this process is the one filling it), or has none at all, in
//     which case it is done and kept.
//   - A line whose row was removed -- gone, or erased -- and a line that took
//     a whole tenant out, are kept until they are older than [Indexer.Grace]
//     as well, and done again each time the loop reads them: a put of the row
//     read before it was removed may still be on its way, to an index begun
//     meanwhile that never saw the removal.
//   - A line that put a tenant back is kept as long as an older line that
//     took it out is: that one is done again first each time it is read, and
//     this one after it.
//   - Every line still in the queue is done again after an index is swapped
//     in -- the loop reads the queue from its head again -- against the index
//     that now answers. [Indexer.Reindex] says why that closes what a fill
//     could otherwise bring back.
//
// # Lines it leaves
//
// The loop reads on from the last line it read, and so past lines it leaves
// in the queue rather than read them again each pass: a line of a kind this
// build does not know (a newer build wrote it, during a deploy), one its
// engine cannot do (a tenant taken out whole, by an engine that can neither
// remove a tenant nor make its index again; what an engine missed, by one
// that cannot make its index again), and a row whose document could not be
// read or written by itself while the others in its batch could. It reads
// the queue from its head again every minute, after a swap, and as it
// starts, so a line left is looked at again. While lines are left, the log
// says so once a minute, as an error for a line the engine cannot do and for
// one left longer than ten minutes; [Indexer.Behind] counts them.
//
// # A whole tenant
//
// A line that says a tenant was taken out of the deployment whole is every
// document of it removed: by the engine at once, if it is a [TenantRemover];
// otherwise, if it can make its index again ([Reindexer]), by doing so once
// the line is older than the grace -- the new index is made from the rows,
// and the tenant has none; and otherwise the line is left, and said. A line
// that says a tenant was put back is every row of it, of every type, read a
// page at a time in the order of their keys and written again.
//
// Lines are done in the order they were written, a run of rows at a time and
// each tenant's line on its own, so a tenant taken out and put back in one
// batch ends put back.
//
// # When the engine does not answer
//
// A pass that fails -- an engine that does not answer, a database that
// blinked -- is followed by a wait that doubles, from [Indexer.Retry] up to a
// minute, and the queue keeps every line: a write to the database succeeds as
// it did, and its line waits. The log says so when it begins, once a minute
// while it lasts, and when it is over. Nothing here gives up: an index that
// is behind is not a reason to stop answering requests, and [Indexer.Spin]
// answers an error only for a loop that was built without its parts.
//
// A batch the engine did not take is tried again a row at a time: when one is
// taken, the engine is up and the rows it did not take are left; when the
// first few are not, the engine is taken to be down. So an engine that is down
// costs a pass a batch and a few single writes, and a row the engine refuses
// holds up nothing behind it -- unless every row tried by itself was refused,
// where nothing tells them from an engine that takes nothing.
//
// # Making the index again
//
// Before its first pass, and every minute after, a loop with a [Indexer.Shape]
// asks the engine what its index was made for, and when there is none -- one
// removed under it ([Indexer.RemoveIndexes]) included -- or it was made for
// another shape, or the queue holds a line saying the deployment ran with no
// engine ([StaleEverything]), makes it again from the rows ([Indexer.Reindex])
// -- as a deployment that has just named an engine, or a build that searches
// a field more, starts. Its passes wait until that is done: the lines written
// meanwhile are done after, into the new index. A search answers from the old
// index until the new one is swapped in, and with none, Unavailable. A
// reindex that fails is tried again as a pass that failed is, after the same
// back-off; an engine that cannot make its index again ([Reindexer]) is said
// once in the log, and the loop keeps the index it has.
//
// # When it looks
//
// Every [Indexer.Every] with nothing in the queue, and at once after a pass
// that read a whole batch. Nothing wakes it sooner: what a call wrote is put
// in the index before the call answers by [Fresh], and a loop that also
// listened for each write would be a second way of doing that.
type Indexer struct {
	// Queue is what it takes: `pd.SearchQueue(client)`.
	Queue Queue

	// Rows is the rows as they are now: `pd.SearchRows(client)`.
	Rows Rows

	// Engine is what it writes to.
	Engine Engine

	// Every is how long it waits with nothing in the queue before it looks
	// again; zero is [DefaultIndexEvery].
	Every time.Duration

	// Batch is how many lines one pass takes; zero is [DefaultIndexBatch].
	Batch int

	// Retry is how long it waits after a pass that failed, doubled after
	// each one after it up to a minute; zero is [DefaultIndexRetry].
	Retry time.Duration

	// Grace is how long a line whose row was removed, or whose tenant was,
	// stays in the queue after it was written, done again each time it is
	// read: longer than any write of a document can be on its way to the
	// engine. Zero is [DefaultIndexGrace]. Measured on [Indexer.Now] against
	// when the line was written, on its writer's clock.
	Grace time.Duration

	// Now is the clock: what a row with no version of its own is versioned
	// by, what the removal of a row that is gone is versioned past, and what
	// a line's age is measured on. Nil is [time.Now].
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

// leaves says whether this indexer leaves every line of kind `k` in the queue:
// one this build does not know, or one its engine cannot do.
func (x Indexer) leaves(k StaleKind) bool {
	switch k {
	case StaleRow, StaleTenantRestored:
		return false
	case StaleTenantErased:
		_, ok := x.Engine.(TenantRemover)
		return !ok && !x.reindexes()
	case StaleEverything:
		return !x.reindexes()
	}
	return true
}

// Spin runs passes until ctx is done; see [Indexer] for when and for what it
// does with a failure. It answers an error only when it was built without a
// queue, rows or an engine -- which ends the process, since a deployment that
// named an engine and keeps no index of it is one nothing else would mention.
func (x Indexer) Spin(ctx context.Context) error {
	switch {
	case x.Queue == nil:
		return errors.New("search: an indexer has no queue to take: pd.SearchQueue(client)")
	case x.Rows == nil:
		return errors.New("search: an indexer has no rows to read: pd.SearchRows(client)")
	case x.Engine == nil:
		return errors.New("search: an indexer has no engine to write to")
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

	c := newCursor(x.now())
	var (
		down    time.Time     // when the passes began to fail; zero while they do not
		said    time.Time     // when that was last said
		backoff time.Duration // the next wait after a failure
		behind  time.Time     // when the index was last said to be behind; zero once it is not
		made    bool          // the index is there and of this build's shape, or is not asked about
	)
	for {
		var (
			read int
			err  error
		)
		if now := x.now(); now.Sub(c.rewound) >= indexRewind {
			// And so the engine is asked again whether it has an index.
			c.rewind(now)
			made = false
		}
		if !made {
			err = x.ensure(ctx)
			made = err == nil
		}
		if made {
			read, _, err = x.pass(ctx, c)
			if c.noIndex {
				made = false
			}
		}
		if ctx.Err() != nil {
			return nil
		}

		now := x.now()
		wait := every
		switch {
		case err != nil:
			switch {
			case down.IsZero():
				down, said, backoff = now, now, first
				l.WarnContext(ctx, "search: the index is not kept current; what changed waits in the queue",
					slog.Any("err", err))
			case now.Sub(said) >= indexRetryMost:
				said = now
				l.WarnContext(ctx, "search: the index is still not kept current; what changed waits in the queue",
					slog.Duration("for", now.Sub(down)), slog.Any("err", err))
			}
			wait, backoff = backoff, min(2*backoff, indexRetryMost)

		default:
			if !down.IsZero() {
				l.InfoContext(ctx, "search: the index is kept current again", slog.Duration("after", now.Sub(down)))
				down = time.Time{}
			}
			if read >= x.batch() {
				wait = 0
			}
			behind = x.sayBehind(ctx, c, now, behind, read >= x.batch())
		}
		x.sayLeft(ctx, c, now)
		x.sayFilling(ctx, c, now)

		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-t.C:
		}
	}
}

// cursor is where a loop has read the queue to, and what it knows of the
// lines it read: kept between the passes of one [Indexer.Spin], and new for
// each [Indexer.Pass].
type cursor struct {
	after   pdid.Id   // the last line read; [pdid.Nil] for the head
	rewound time.Time // when it was last set back to the head
	swaps   uint64    // [swaps] as it last saw it

	filling bool      // the last pass found an index being filled
	fillAt  time.Time // since when; zero while none is
	noIndex bool      // the last pass found the engine with no index

	// tried is the lines whose rows were not taken by themselves in an
	// earlier pass, which are tried by themselves last.
	tried map[pdid.Id]bool

	// left is the lines left since it was last set back to the head, and
	// why: what the log says once a minute.
	left map[pdid.Id]left

	// erased is the tenants a line taking them out was done and kept for
	// since it was last set back to the head: a line putting one back is
	// kept while one is, since the older line is done again before it each
	// time the queue is read from its head, and would otherwise take out
	// again what was put back.
	erased map[pdid.Id]bool

	saidLeft time.Time // when lines left were last said
	saidFill time.Time // when an index being filled was last said
}

// left is a line left in the queue, and why.
type left struct {
	line Stale
	why  string

	// cannot says the engine cannot do it, which an operator acts on: said
	// as an error at once.
	cannot bool
}

// Why lines are left, as the log says it.
const (
	leftKind   = "search: lines of a kind this build does not know are left in the queue, for a build that does"
	leftRow    = "search: lines whose rows could not be written by themselves, while others could, are left in the queue"
	leftTenant = "search: a tenant was taken out of the deployment whole, and the engine can neither take out its documents " +
		"nor make its index again: its documents stay in the index, and its line in the queue, until an operator removes them"
	leftEverything = "search: the deployment ran with no engine named, and the engine cannot make its index again: " +
		"what changed meanwhile is not in the index, and the line saying so stays in the queue until an operator makes it again"
)

func newCursor(now time.Time) *cursor {
	c := &cursor{swaps: swaps.Load()}
	c.rewind(now)
	return c
}

// rewind sets the cursor back to the head of the queue, where it reads every
// line again, the ones it left included.
func (c *cursor) rewind(now time.Time) {
	c.after, c.rewound = pdid.Nil, now
	c.tried, c.left, c.erased = map[pdid.Id]bool{}, map[pdid.Id]left{}, map[pdid.Id]bool{}
}

func (c *cursor) leave(v Stale, why string, cannot bool) {
	c.left[v.Id] = left{line: v, why: why, cannot: cannot}
}

// sayBehind says in the log, at most once every [indexBehind], that the
// oldest line the loop has not yet read is older than that, and once that it
// is not any more. Lines it read and kept -- a removal within its grace -- and
// lines it left are not behind: they are said otherwise. It asks the queue
// only while a pass reads a whole batch, or after it said so, so that a queue
// that keeps up costs nothing to watch. It answers when it last said the
// index was behind, and zero once it is not.
func (x Indexer) sayBehind(ctx context.Context, c *cursor, now, said time.Time, full bool) time.Time {
	switch {
	case !full && said.IsZero():
		return said
	case !said.IsZero() && now.Sub(said) < indexBehind:
		return said
	}

	vs, err := x.Queue.Oldest(ctx, c.after, 1)
	if err != nil {
		// A pass just went through; what could not be read is said by the
		// next pass that fails.
		return said
	}
	l := x.log()
	age := time.Duration(0)
	if len(vs) > 0 {
		age = max(now.Sub(vs[0].At), 0)
	}
	if age < indexBehind {
		if !said.IsZero() {
			l.InfoContext(ctx, "search: the index has caught up with the database")
		}
		return time.Time{}
	}
	attrs := []any{slog.Duration("oldest", age)}
	if b, err := x.Behind(ctx); err == nil {
		attrs = append(attrs, slog.Int("lines", b.Lines))
	}
	l.WarnContext(ctx, "search: the index is behind the database", attrs...)
	return now
}

// sayLeft says in the log, once every [indexBehind] while it lasts, which
// lines the loop has left in the queue and why: for each reason, how many,
// and the oldest's kind, type and age -- as an error when the engine cannot
// do them or the oldest was left longer than [indexLeftLong], and as a
// warning otherwise.
func (x Indexer) sayLeft(ctx context.Context, c *cursor, now time.Time) {
	if len(c.left) == 0 || (!c.saidLeft.IsZero() && now.Sub(c.saidLeft) < indexBehind) {
		return
	}
	c.saidLeft = now

	type reason struct {
		n      int
		oldest Stale
		cannot bool
	}
	by := map[string]*reason{}
	for _, v := range c.left {
		r, ok := by[v.why]
		if !ok {
			r = &reason{oldest: v.line, cannot: v.cannot}
			by[v.why] = r
		}
		r.n++
		if v.line.At.Before(r.oldest.At) {
			r.oldest = v.line
		}
	}
	l := x.log()
	for _, why := range slices.Sorted(maps.Keys(by)) {
		r := by[why]
		age := max(now.Sub(r.oldest.At), 0)
		attrs := []any{slog.Int("lines", r.n), slog.String("kind", r.oldest.Kind.String()), slog.Int("kind_number", int(r.oldest.Kind)),
			slog.String("type", r.oldest.Type), slog.Duration("oldest", age), slog.String("line", r.oldest.Id.String())}
		if r.cannot || age >= indexLeftLong {
			l.ErrorContext(ctx, why, attrs...)
			continue
		}
		l.WarnContext(ctx, why, attrs...)
	}
}

// sayFilling says in the log, once every [indexBehind] while it lasts, that
// another index has been beside the one that answers for more than that, and
// lines are kept in the queue meanwhile: a reindex that runs long, or one that
// stopped part way and left its index, which only the next reindex removes.
func (x Indexer) sayFilling(ctx context.Context, c *cursor, now time.Time) {
	switch {
	case c.fillAt.IsZero(), now.Sub(c.fillAt) < indexBehind:
		return
	case !c.saidFill.IsZero() && now.Sub(c.saidFill) < indexBehind:
		return
	}
	c.saidFill = now
	x.log().WarnContext(ctx, "search: another index is beside the one that answers, and lines are done and kept in the queue "+
		"until it is swapped in or removed; if no reindex is running, one stopped part way, and the next reindex removes what it left",
		slog.Duration("for", now.Sub(c.fillAt)))
}

// Behind is how far an index is behind the database: what is in the queue.
type Behind struct {
	// Lines is how many lines the queue holds that this build does: waiting
	// to be, or done and kept -- a removal's, for [Indexer.Grace] after it
	// was written; any, while another index is being filled.
	Lines int

	// Oldest is when the oldest of them was written; zero with none.
	Oldest time.Time

	// Left is how many lines the queue holds that this build leaves: of a
	// kind it does not know, or one its engine cannot do. A line whose row
	// could not be written by itself is left by the loop and said in its
	// log, and counted with Lines here: nothing but the loop's own attempt
	// says it.
	Left int

	// LeftOldest is when the oldest of those was written; zero with none.
	LeftOldest time.Time
}

// Age is how old the oldest line this build does is at `now`: zero with none.
func (b Behind) Age(now time.Time) time.Duration { return age(b.Oldest, now) }

// LeftAge is how old the oldest line this build leaves is at `now`: zero with
// none.
func (b Behind) LeftAge(now time.Time) time.Duration { return age(b.LeftOldest, now) }

func age(t, now time.Time) time.Duration {
	if t.IsZero() {
		return 0
	}
	return max(now.Sub(t), 0)
}

// Behind is how far the index is behind the database now: how many lines the
// queue holds and when the oldest was written, those this build does apart
// from those it leaves. No wall.
func (x Indexer) Behind(ctx context.Context) (Behind, error) {
	counts, err := x.Queue.Count(ctx)
	if err != nil {
		return Behind{}, err
	}

	b := Behind{}
	for k, v := range counts {
		if v.Lines == 0 {
			continue
		}
		if x.leaves(k) {
			b.Left += v.Lines
			if b.LeftOldest.IsZero() || v.Oldest.Before(b.LeftOldest) {
				b.LeftOldest = v.Oldest
			}
			continue
		}
		b.Lines += v.Lines
		if b.Oldest.IsZero() || v.Oldest.Before(b.Oldest) {
			b.Oldest = v.Oldest
		}
	}
	return b, nil
}

// Pass does the oldest batch of the queue once, from its head, and answers how
// many lines it took out; see [Indexer] for which those are. One that fails
// takes none out, and answers why.
//
// A line of a type it does not search is taken out and said -- a type a build
// no longer declares a search on has no document to make, and one a newer
// build added is the index's to be made again with. A line it leaves is said
// in the log. The loop does not call this: it reads on from where its last
// pass stopped.
func (x Indexer) Pass(ctx context.Context) (int, error) {
	c := newCursor(x.now())
	_, n, err := x.pass(ctx, c)
	x.sayLeft(ctx, c, x.now())
	return n, err
}

// pass does the batch of the queue after `c`, and answers how many lines it
// read and how many of them it took out; `c` is moved past what it read.
func (x Indexer) pass(ctx context.Context, c *cursor) (int, int, error) {
	if n := swaps.Load(); n != c.swaps {
		// An index was swapped in by this process: every line still in the
		// queue is done again, against it.
		c.swaps = n
		c.rewind(x.now())
	}

	lines, err := x.Queue.Oldest(ctx, c.after, x.batch())
	if err != nil {
		return 0, 0, fmt.Errorf("search: the queue: %w", err)
	}
	if len(lines) == 0 {
		if c.after.IsZero() {
			return 0, 0, nil
		}
		// Read to the end. Whatever it kept behind it waits for the grace,
		// or for a swap in another process, which is asked about below.
		head, err := x.Queue.Oldest(ctx, pdid.Nil, 1)
		if err != nil {
			return 0, 0, fmt.Errorf("search: the queue: %w", err)
		}
		if len(head) == 0 {
			c.after = pdid.Nil
			return 0, 0, nil
		}
	}

	// The queue is read first, and the rows after it, and the indexes to
	// write to are read last, by the engine's Write as it begins (see
	// [Reindexer]): so a fill that began before the rows were read is written
	// to by this pass, and one that began after reads every row this pass is
	// about for itself. Read the other way round -- the indexes kept from
	// before the rows -- a fill that began between the two would miss this
	// batch's writes. See [Indexer.Reindex].
	//
	// Whether a fill is running is asked before the rows are read, and holds
	// for the whole pass: a fill begun after that reads the rows after this
	// pass read the queue, and a removal's line is kept for its grace anyway.
	from := c.after
	hold, err := x.holding(ctx, c)
	if err != nil {
		return 0, 0, err
	}
	if c.after != from || len(lines) == 0 {
		lines, err = x.Queue.Oldest(ctx, c.after, x.batch())
		if err != nil {
			return 0, 0, fmt.Errorf("search: the queue: %w", err)
		}
		if len(lines) == 0 {
			return 0, 0, nil
		}
	}

	l := x.log()
	known := map[string]bool{}
	for _, t := range x.Rows.Types() {
		known[t] = true
	}

	now := x.now()
	grace := x.grace()
	take := make([]pdid.Id, 0, len(lines))
	done := func(v Stale, removal bool) bool {
		switch {
		case hold:
		case removal && now.Sub(v.At) < grace:
		default:
			take = append(take, v.Id)
			return true
		}
		return false
	}

	run := []Stale{}
	flush := func() error {
		if len(run) == 0 {
			return nil
		}
		removed, failed, err := x.rows(ctx, c, run)
		if err != nil {
			return err
		}
		for _, v := range run {
			if !failed[v.Id] {
				done(v, removed[rowKey{v.Type, v.Object}])
			}
		}
		run = run[:0]
		return nil
	}
	reindexed := false
	for _, v := range lines {
		switch v.Kind {
		case StaleRow:
			if !known[v.Type] {
				l.WarnContext(ctx, "search: a line of a type this build does not search; taken out",
					slog.String("type", v.Type), slog.String("row", v.Object.String()))
				take = append(take, v.Id)
				continue
			}
			run = append(run, v)

		case StaleTenantErased, StaleTenantRestored, StaleEverything:
			if err := flush(); err != nil {
				return 0, 0, err
			}
			ok, removal, err := x.whole(ctx, c, v, now, hold, &reindexed)
			switch {
			case err != nil:
				return 0, 0, err
			case !ok:
			case v.Kind == StaleTenantErased && removal:
				if done(v, true) {
					delete(c.erased, v.Object)
					break
				}
				// Done again each time it is read until it is taken out: a
				// line putting the tenant back after it is kept as long, so
				// that it is done again after it each time.
				c.erased[v.Object] = true
			case v.Kind == StaleTenantRestored && c.erased[v.Object]:
				// An older line taking the tenant out is still in the queue,
				// and is done again before this one each time the queue is
				// read from its head; which is younger than this, and so
				// within its grace as long as that one is.
				done(v, true)
			default:
				done(v, removal)
			}

		default:
			c.leave(v, leftKind, false)
		}
	}
	if err := flush(); err != nil {
		return 0, 0, err
	}

	if len(take) > 0 {
		if _, err := x.Queue.Remove(ctx, take); err != nil {
			// Written, and not taken out: the next pass writes the same again.
			return 0, 0, fmt.Errorf("search: take %d lines out of the queue: %w", len(take), err)
		}
	}
	c.after = lines[len(lines)-1].Id
	return len(lines), len(take), nil
}

// holding asks the engine, when it can say, whether lines may be taken out
// now: not while it fills a new index -- whichever process fills it -- nor
// while it has none. A fill that ended since the last pass -- swapped in, or
// abandoned -- sets `c` back to the head of the queue, so every line still in
// it is done again against the index that answers now.
func (x Indexer) holding(ctx context.Context, c *cursor) (bool, error) {
	// This process filling, or removing its indexes.
	hold := len(reindexing) > 0

	r, ok := x.Engine.(Reindexer)
	if !ok {
		return hold, nil
	}
	var st IndexState
	if err := guard(func() (err error) { st, err = r.IndexState(ctx); return err }); err != nil {
		return false, fmt.Errorf("search: what index the engine has: %w", err)
	}

	now := x.now()
	if c.filling && !st.Filling {
		c.rewind(now)
	}
	c.filling, c.noIndex = st.Filling, !st.Exists
	switch {
	case !st.Filling:
		c.fillAt, c.saidFill = time.Time{}, time.Time{}
	case c.fillAt.IsZero():
		c.fillAt = now
	}
	return hold || st.Filling || !st.Exists, nil
}

// rows does a run of lines of rows: [Indexer.Refresh] of all of them, and when
// that fails, of each row by itself, so that one row whose document cannot be
// read or written does not hold up the rest. It answers which rows were
// removed, and which lines it left.
func (x Indexer) rows(ctx context.Context, c *cursor, run []Stale) (map[rowKey]bool, map[pdid.Id]bool, error) {
	removed, err := x.refresh(ctx, run)
	if err == nil {
		return removed, nil, nil
	}

	// A row at a time, the ones that were not taken by themselves before
	// last: so an engine that is up and refuses a few rows reaches one it
	// takes in the first few tries.
	byRow := map[rowKey][]Stale{}
	order := []rowKey{}
	for _, v := range run {
		k := rowKey{v.Type, v.Object}
		if _, ok := byRow[k]; !ok {
			order = append(order, k)
		}
		byRow[k] = append(byRow[k], v)
	}
	tried := func(k rowKey) bool { return c.tried[byRow[k][0].Id] }
	slices.SortStableFunc(order, func(a, b rowKey) int {
		switch ta, tb := tried(a), tried(b); {
		case ta == tb:
			return 0
		case tb:
			return -1
		}
		return 1
	})

	removed = map[rowKey]bool{}
	failed := []rowKey{}
	taken := false
	for _, k := range order {
		r, rerr := x.refresh(ctx, byRow[k])
		if rerr != nil {
			failed = append(failed, k)
			for _, v := range byRow[k] {
				c.tried[v.Id] = true
			}
			if !taken && len(failed) >= indexProbe {
				return nil, nil, err
			}
			continue
		}
		taken = true
		maps.Copy(removed, r)
	}
	if !taken {
		return nil, nil, err
	}

	out := map[pdid.Id]bool{}
	for _, k := range failed {
		for _, v := range byRow[k] {
			out[v.Id] = true
			c.leave(v, leftRow, false)
		}
	}
	return removed, out, nil
}

// whole does a line about a whole tenant, or about every document. It answers
// whether the line is done, and whether what was done was a removal.
func (x Indexer) whole(ctx context.Context, c *cursor, v Stale, now time.Time, hold bool, reindexed *bool) (bool, bool, error) {
	reindex := func() (bool, error) {
		if *reindexed {
			return true, nil
		}
		if hold {
			// Another fill runs: this one waits for it, rather than wait on
			// it here -- in this process, it may be the very fill whose page
			// this pass is called between.
			return false, nil
		}
		if _, err := x.Reindex(ctx); err != nil {
			return false, err
		}
		*reindexed = true
		return true, nil
	}

	switch v.Kind {
	case StaleTenantRestored:
		return true, false, x.tenant(ctx, v)

	case StaleTenantErased:
		if r, ok := x.Engine.(TenantRemover); ok {
			err := x.call(ctx, func(ctx context.Context) error { return r.RemoveTenant(ctx, v.Object) })
			if err != nil {
				return false, false, fmt.Errorf("search: take out the documents of tenant %s: %w", v.Object, err)
			}
			return true, true, nil
		}
		if !x.reindexes() {
			c.leave(v, leftTenant, true)
			return false, false, nil
		}
		if now.Sub(v.At) < x.grace() {
			// Made again once nothing read before the tenant went can be
			// on its way to the new index, and not before.
			return false, false, nil
		}
		ok, err := reindex()
		return ok, false, err

	case StaleEverything:
		if !x.reindexes() {
			c.leave(v, leftEverything, true)
			return false, false, nil
		}
		ok, err := reindex()
		return ok, false, err
	}
	return false, false, nil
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

// refresh is [Indexer.Refresh], and answers which rows it removed.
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
				return nil, fmt.Errorf("search: read %d rows of %s: %w", len(ids), typ, err)
			}
			after := x.now()

			found := map[pdid.Id]bool{}
			ops := make([]Op, 0, len(ids))
			for _, r := range rows {
				found[r.Doc.ID] = true
				o := op(r, read, at[rowKey{typ, r.Doc.ID}], after)
				ops = append(ops, o)
				if o.Remove {
					removed[rowKey{typ, r.Doc.ID}] = true
				}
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
				return nil, err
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

// guard is `f`, with a panic answered as an error. An adapter is somebody
// else's code, and one that panics on a write is an engine that did not take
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
