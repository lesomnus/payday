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

// The defaults of an [Indexer]'s knobs, and the one that is not a knob.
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

	// indexRetryMost is the longest it waits between two passes that fail,
	// and how often it says, while they do, that they still do. Not a knob:
	// an index a minute behind its engine coming back is what a deployment
	// is promised, and a longer wait would be a setting that makes it later.
	indexRetryMost = time.Minute

	// indexChunk is how many rows it reads at once, and how many writes it
	// hands an engine at once.
	indexChunk = 500

	// indexBehind is how old the oldest line may be before the log says the
	// index is behind, and how often it says so again while it is.
	indexBehind = time.Minute
)

// Indexer is the loop that keeps an engine's index in step with the database
// (payday#379): it takes the oldest lines of the [Queue], makes again the
// document of each row they name from the row as it is now ([Rows]), writes
// those to the [Engine] -- a put for a row that is there, a removal for one
// that is gone or erased -- and only then takes the lines out. It is a
// `spin.Spinner` called [IndexerName], which a lease runs in one process of a
// deployment.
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
// the row holds when the line is taken: so lines taken out of order, twice, or
// by two loops at once -- a lease changing hands -- write what the database
// says, and a value taken out of a row is taken out of its document. Many
// lines of one row in a batch are one read. A pass that fails takes nothing
// out of the queue, and the next one makes the same documents again, which
// the versions make safe; see the package comment.
//
// # A whole tenant
//
// A line that says a tenant was taken out of the deployment whole is every
// document of it removed, which an engine does only if it is a
// [TenantRemover]: its rows are gone, and nothing is left to name them by. With
// an engine that is not one, the line is said in the log as an error -- the
// tenant's documents stay, answering nothing a search can read back, until the
// index is made again -- and taken out, so that a line nothing can ever do
// does not hold up the rest. A line that says a tenant was put back is every
// row of it, of every type, read a page at a time in the order of their keys
// and written again.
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
// # Making the index again
//
// Before its first pass, a loop with a [Indexer.Shape] asks the engine what its
// index was made for, and when there is none, or it was made for another
// shape, makes it again from the rows ([Indexer.Reindex]) -- as a deployment
// that has just named an engine, or a build that searches a field more,
// starts. Its passes wait until that is done: the lines written meanwhile are
// done after, into the new index. A search answers from the old index until
// the new one is swapped in, and with none, Unavailable. A reindex that fails
// is tried again as a pass that failed is, after the same back-off; an engine
// that cannot make its index again ([Reindexer]) is said once in the log, and
// the loop keeps the index it has.
//
// # When it looks
//
// Every [Indexer.Every] with nothing in the queue, and at once after a pass
// that took a whole batch. Nothing wakes it sooner: what a call wrote is put in
// the index before the call answers by [Fresh], and a loop that also listened
// for each write would be a second way of doing that.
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

	// Now is the clock: what a row with no version of its own is versioned
	// by, and what a removal is versioned past. Nil is [time.Now].
	Now func() time.Time

	// Log is what it says what it does in -- the process's, which carries
	// its telemetry -- and nil is [slog.Default]. Handed over rather than
	// read off the context, as every core package's is: this one is linked
	// into adapters' modules through `resource`, and a logging library
	// imported here would be in each of theirs.
	Log *slog.Logger

	// Shape is what this build makes an index for: [ShapeOf] of the app's
	// `pd.SearchNames`. The loop compares it, as it starts, with what the
	// engine's index was made for, and makes the index again when they
	// differ or there is none ([Indexer.Reindex]); a reindex records it with
	// the index it makes. Empty is a loop that never makes the index again by
	// itself, and an indexer that cannot be asked to.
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
	if _, ok := x.Engine.(TenantRemover); !ok {
		l.WarnContext(ctx, "search: the engine cannot take out a tenant's documents at once; "+
			"a tenant taken out of the deployment whole keeps its documents until the index is made again",
			slog.String("engine", fmt.Sprintf("%T", x.Engine)))
	}
	if _, ok := x.Engine.(Reindexer); !ok && x.Shape != "" {
		l.WarnContext(ctx, "search: the engine cannot make its index again; "+
			"an index of another shape, or none, stays as it is until it is made with the engine's own tools",
			slog.String("engine", fmt.Sprintf("%T", x.Engine)))
	}

	every := cmp.Or(x.Every, DefaultIndexEvery)
	first := cmp.Or(x.Retry, DefaultIndexRetry)

	var (
		down    time.Time     // when the passes began to fail; zero while they do not
		said    time.Time     // when that was last said
		backoff time.Duration // the next wait after a failure
		behind  time.Time     // when the index was last said to be behind; zero once it is not
		made    bool          // the index is of this build's shape, or is not asked about
	)
	for {
		var (
			n   int
			err error
		)
		if !made {
			err = x.ensure(ctx)
			made = err == nil
		}
		if made {
			n, err = x.Pass(ctx)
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
			if n >= x.batch() {
				wait = 0
			}
			behind = x.sayBehind(ctx, now, behind, n >= x.batch())
		}

		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-t.C:
		}
	}
}

// sayBehind says in the log, at most once every [indexBehind], that the
// oldest line of the queue is older than that, and once that it is not any
// more. It asks the queue only while a pass takes a whole batch, or after it
// said so, so that a queue that keeps up costs nothing to watch. It answers
// when it last said the index was behind, and zero once it is not.
func (x Indexer) sayBehind(ctx context.Context, now, said time.Time, full bool) time.Time {
	switch {
	case !full && said.IsZero():
		return said
	case !said.IsZero() && now.Sub(said) < indexBehind:
		return said
	}

	b, err := x.Behind(ctx)
	if err != nil {
		// A pass just went through; what could not be counted is said by
		// the next pass that fails.
		return said
	}
	l := x.log()
	age := b.Age(now)
	if age < indexBehind {
		if !said.IsZero() {
			l.InfoContext(ctx, "search: the index has caught up with the database", slog.Int("lines", b.Lines))
		}
		return time.Time{}
	}
	l.WarnContext(ctx, "search: the index is behind the database",
		slog.Int("lines", b.Lines), slog.Duration("oldest", age))
	return now
}

// Behind is how far an index is behind the database: what is in the queue.
type Behind struct {
	// Lines is how many lines the queue holds.
	Lines int

	// Oldest is when the oldest of them was written; zero with none.
	Oldest time.Time
}

// Age is how old the oldest line is at `now`: zero with none.
func (b Behind) Age(now time.Time) time.Duration {
	if b.Oldest.IsZero() {
		return 0
	}
	return max(now.Sub(b.Oldest), 0)
}

// Behind is how far the index is behind the database now: how many lines the
// queue holds, and when the oldest was written. Two statements, and no wall.
func (x Indexer) Behind(ctx context.Context) (Behind, error) {
	n, err := x.Queue.Len(ctx)
	if err != nil {
		return Behind{}, err
	}
	vs, err := x.Queue.Oldest(ctx, 1)
	if err != nil {
		return Behind{}, err
	}

	b := Behind{Lines: n}
	if len(vs) > 0 {
		b.Oldest = vs[0].At
	}
	return b, nil
}

// Pass does the oldest batch of the queue once, and answers how many lines it
// took out. One that fails takes none out, and answers why.
//
// A line of a kind this build does not know is left for a build that does,
// and said in the log; a line of a type it does not search is taken out and
// said -- a type a build no longer declares a search on has no document to
// make, and one a newer build added is the index's to be made again with.
func (x Indexer) Pass(ctx context.Context) (int, error) {
	lines, err := x.Queue.Oldest(ctx, x.batch())
	if err != nil {
		return 0, fmt.Errorf("search: the queue: %w", err)
	}
	if len(lines) == 0 {
		return 0, nil
	}

	// The queue is read first, and the rows after it, and the indexes to
	// write to are read last, by the engine's Write as it begins (see
	// [Reindexer]): so a fill that began before the rows were read is written
	// to by this pass, and one that began after reads every row this pass is
	// about for itself. Read the other way round -- the indexes kept from
	// before the rows -- a fill that began between the two would miss this
	// batch's writes. See [Indexer.Reindex].

	l := x.log()
	known := map[string]bool{}
	for _, t := range x.Rows.Types() {
		known[t] = true
	}

	done := make([]pdid.Id, 0, len(lines))
	run := []Stale{}
	flush := func() error {
		err := x.Refresh(ctx, run)
		run = run[:0]
		return err
	}
	for _, v := range lines {
		switch v.Kind {
		case StaleRow:
			if !known[v.Type] {
				l.WarnContext(ctx, "search: a line of a type this build does not search; taken out",
					slog.String("type", v.Type), slog.String("row", v.Object.String()))
				done = append(done, v.Id)
				continue
			}
			run = append(run, v)
			done = append(done, v.Id)

		case StaleTenantErased, StaleTenantRestored:
			if err := flush(); err != nil {
				return 0, err
			}
			if err := x.tenant(ctx, v); err != nil {
				return 0, err
			}
			done = append(done, v.Id)

		default:
			l.WarnContext(ctx, "search: a line of a kind this build does not know; left for one that does",
				slog.String("line", v.Id.String()), slog.Int("kind", int(v.Kind)))
		}
	}
	if err := flush(); err != nil {
		return 0, err
	}

	if _, err := x.Queue.Remove(ctx, done); err != nil {
		// Written, and not taken out: the next pass writes the same again.
		return 0, fmt.Errorf("search: take %d lines out of the queue: %w", len(done), err)
	}
	return len(done), nil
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
	if len(lines) == 0 {
		return nil
	}

	// Many lines of one row are one read, and its removal is versioned past
	// the latest of them.
	type key struct {
		typ string
		id  pdid.Id
	}
	at := map[key]time.Time{}
	byType := map[string][]pdid.Id{}
	for _, v := range lines {
		if v.Kind != StaleRow {
			continue
		}
		k := key{v.Type, v.Object}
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
				return fmt.Errorf("search: read %d rows of %s: %w", len(ids), typ, err)
			}
			after := x.now()

			found := map[pdid.Id]bool{}
			ops := make([]Op, 0, len(ids))
			for _, r := range rows {
				found[r.Doc.ID] = true
				ops = append(ops, op(r, read, at[key{typ, r.Doc.ID}], after))
			}
			for _, id := range ids {
				if !found[id] {
					// Gone: nothing is left of it to be versioned by but when
					// it was said to be stale and now.
					ops = append(ops, Remove(typ, id, later(at[key{typ, id}], after).Add(time.Microsecond)))
				}
			}
			if err := x.write(ctx, ops); err != nil {
				return err
			}
		}
	}
	return nil
}

// tenant does a line about a whole tenant.
func (x Indexer) tenant(ctx context.Context, v Stale) error {
	if v.Kind == StaleTenantErased {
		r, ok := x.Engine.(TenantRemover)
		if !ok {
			x.log().ErrorContext(ctx, "search: a tenant was taken out of the deployment, and the engine cannot "+
				"take out its documents at once; they stay until the index is made again, and a search shows none of them",
				slog.String("tenant", v.Object.String()))
			return nil
		}
		if err := guard(func() error { return r.RemoveTenant(ctx, v.Object) }); err != nil {
			return fmt.Errorf("search: take out the documents of tenant %s: %w", v.Object, err)
		}
		return nil
	}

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
func op(r Row, read, stale, now time.Time) Op {
	d := r.Doc
	if r.Erased.IsZero() {
		if d.Version.IsZero() {
			d.Version = read
		}
		return Put(d)
	}

	v := later(later(d.Version, r.Erased), later(stale, now))
	return Remove(d.Type, d.ID, v.Add(time.Microsecond))
}

// write hands `ops` to the engine a chunk at a time. An engine that panics
// has failed, as one that answered an error has: the pass is done again.
func (x Indexer) write(ctx context.Context, ops []Op) error {
	for part := range slices.Chunk(ops, indexChunk) {
		if err := guard(func() error { return x.Engine.Write(ctx, part) }); err != nil {
			return fmt.Errorf("search: write %d documents: %w", len(part), err)
		}
	}
	return nil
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
