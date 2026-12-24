package search

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/lesomnus/payday/pdid"
)

// ReindexName is what a reindex holds on [Indexer.Lease] while it runs, so
// that one runs at a time in a deployment: the loop's own as it starts, and
// one an operator asked for, in whichever processes they are.
const ReindexName = "payday.search.reindex"

// ErrNoIndex is what an engine's Find answers, wrapped or not, while it has no
// index to answer from: a deployment that has just named it, before the first
// reindex has swapped one in. A search then fails, Unavailable, as it does for
// any error of the engine's -- it does not answer that nothing matched, and it
// does not fall back to the search with no engine.
var ErrNoIndex = errors.New("search: the engine has no index yet")

// ErrUnsupported is what is answered when an engine is asked for an ability it
// does not implement: making its index again ([Reindexer]), or removing its
// indexes ([IndexRemover]).
var ErrUnsupported = errors.New("search: the engine cannot do this")

// Reindexer is an [Engine] that can make its index again beside the one that
// answers, and swap it in at once (payday#379): how a deployment that has just
// named an engine gets an index, how a build whose documents are of another
// shape gets one of its own, and how an index lost or gone wrong is made
// right. The adapter implements it beside Engine, and payday finds it by
// asserting for it; an engine that does not is never made again by payday,
// which refuses to with [ErrUnsupported].
//
// What an adapter guarantees, each of which the argument on [Indexer.Reindex]
// for "no write is missing from the new index" stands on:
//
//   - Begin makes a new, empty index beside the one that answers -- removing
//     any other that is beside it, one a fill which stopped part way left, in
//     this process or another, or one another fill is still filling -- records
//     `shape` with it, and answers once it exists. From then until it is
//     swapped in or abandoned, every [Engine.Write] that begins after Begin
//     answered, in any process of the deployment, reaches it as well as the
//     index that answers: the set of indexes written to is read by each Write
//     as it begins, and not kept from before. A removal written to it is
//     remembered by it, as by the one that answers.
//   - [IndexState] answers in about the time a write takes: the loop asks it
//     as it starts, once a minute after to see that an index of its shape is
//     there, and in a pass that has a removal's line due its second write, to
//     put that write off while a new index is filled, whichever process fills
//     it.
//   - Find answers from the index that answers, never from one being filled.
//   - [Fill.Write] writes to the new index alone, with the versions an Engine
//     keeps: the newer of two writes of a row stays, whichever lands last.
//   - [Fill.Swap] makes the new index the one that answers in one step -- a
//     search answers from the old one or from the new one, never from
//     neither -- and then removes the old one. An error means the old one
//     still answers.
//   - [Fill.Abandon] removes the new index; the old one answers as before.
//   - Swap and Abandon act on the Fill's own index and on no other. A Fill
//     whose index another Begin removed answers an error to Write and to
//     Swap, and its Abandon removes nothing: two fills at once -- where no
//     lease keeps them apart -- are work wasted, the first failing when the
//     second begins, and never one fill swapping in, or removing, the
//     other's index.
//   - A write -- [Engine.Write], [TenantRemover.RemoveTenant] -- lands within
//     a minute of when it began, or not at all: payday hands each a context
//     with that deadline ([Fresh] one of two seconds), and an adapter that
//     does not heed one bounds its requests by a timeout of its own that is
//     no longer. A removal's second write is [Indexer.Grace] after its first,
//     and the grace is never shorter than twice that minute.
//
// One fill runs at a time, which [Indexer.Reindex] keeps where a lease is
// named; an adapter need not, beyond the above.
type Reindexer interface {
	// IndexState is the index that answers, and whether another is beside it.
	IndexState(ctx context.Context) (IndexState, error)

	// Begin starts a new, empty index made for `shape`, beside the one that
	// answers; see above.
	Begin(ctx context.Context, shape string) (Fill, error)
}

// Fill is a new index being filled: [Reindexer.Begin]'s.
type Fill interface {
	// Write applies `ops` to the new index only, as [Engine.Write] does.
	Write(ctx context.Context, ops []Op) error

	// Swap makes the new index the one that answers, at once, and removes
	// the one that did. Nothing is called on the Fill after it.
	Swap(ctx context.Context) error

	// Abandon removes the new index, and the one that answered goes on
	// answering. Nothing is called on the Fill after it.
	Abandon(ctx context.Context) error
}

// IndexState is what a [Reindexer] says of its index.
type IndexState struct {
	// Exists says an index answers. Without one, Find answers [ErrNoIndex].
	Exists bool

	// Shape is what the index that answers was made for, as Begin was told:
	// see [ShapeOf].
	Shape string

	// Filling says another index is beside it: one being filled, or one a
	// fill that stopped part way left, which the next Begin removes.
	Filling bool
}

// Counter is an [Engine] that can say how many documents of each type the
// index that answers holds: what a status shows beside the rows each type has
// in the database. Optional, as [Reindexer] is.
type Counter interface {
	// Count is how many documents of each type, as [Doc.Type] names it, the
	// index that answers holds; a type it holds none of may be left out.
	// [ErrNoIndex] with none.
	Count(ctx context.Context) (map[string]int, error)
}

// IndexRemover is an [Engine] that can remove every index this deployment made
// in it: how search is taken out of a deployment. What "this deployment's" is,
// is the adapter's to say -- the indexes under the prefix it was configured
// with, say -- and never another deployment's sharing the engine. Optional, as
// [Reindexer] is; without it, [Indexer.RemoveIndexes] refuses with
// [ErrUnsupported].
type IndexRemover interface {
	// RemoveIndexes removes every index this deployment made -- the one that
	// answers, one being filled, and any a fill left -- so that the engine
	// holds nothing of it after. Find then answers [ErrNoIndex]. Removing
	// none is not an error.
	RemoveIndexes(ctx context.Context) error
}

// docFormat is the version of what payday makes a document of: [Doc] and
// [Line], what is folded and how ([Fold]), and what a field's lines are. A
// change to any of them that leaves an index unable to answer as this build
// would -- another fold, another line for an identifier -- moves it, which
// moves every app's [ShapeOf] and makes every index again.
const docFormat = "1"

// ShapeOf is what an index made by this build is made for, as one value that
// is equal for two builds exactly when an index either made answers for the
// other: payday's document format, and each type an app's search finds, with
// how its tenant is found ([Name.Tenant]) and the number and kind of each
// field it is found by. What changes it -- a type or a field declared, or
// taken out, a type moved into a tenant or onto another path to it, or the
// format -- is a document an index made before holds wrong or not at all.
//
// What does not change it is what leaves an index right: a field's or an
// entity's name (an index keeps numbers), the order fields are declared in,
// and anything of what a search may ask that is not in a document.
//
// It is short and printable, for a status to show and an adapter to record
// with an index however it records things -- a name, a setting, a document of
// its own.
func ShapeOf(n Names) string {
	var b strings.Builder
	fmt.Fprintf(&b, "payday.search.doc/%s\n", docFormat)
	for _, typ := range n.Types() {
		v, _ := n.Of(typ)
		fs := slices.Clone(v.Fields)
		slices.SortFunc(fs, func(a, b Field) int { return int(a.Number) - int(b.Number) })
		fmt.Fprintf(&b, "%s", typ)
		if v.Tenant != "" {
			fmt.Fprintf(&b, " tenant(%s)", v.Tenant)
		}
		for _, f := range fs {
			kind := "text"
			switch {
			case f.ID:
				kind = "id"
			case f.Map:
				kind = "map"
			}
			fmt.Fprintf(&b, " %d:%s", f.Number, kind)
		}
		b.WriteString("\n")
	}
	sum := sha256.Sum256([]byte(b.String()))
	return docFormat + "-" + hex.EncodeToString(sum[:8])
}

// Reindexed is what a reindex did.
type Reindexed struct {
	// Shape is what the index it swapped in was made for.
	Shape string

	// Docs is how many documents it wrote of each type: one for each row
	// that is not erased.
	Docs map[string]int

	// Took is how long it took, the wait for another reindex left out.
	Took time.Duration
}

// reindexing keeps two reindexes of one process apart where there is no lease,
// and in front of it where there is one: a test, or a deployment of one
// process with none named.
var reindexing = make(chan struct{}, 1)

// hold answers once this is the one reindex running, and how to stop being.
func (x Indexer) hold(ctx context.Context) (context.Context, func(), error) {
	select {
	case reindexing <- struct{}{}:
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	if x.Lease == nil {
		return ctx, func() { <-reindexing }, nil
	}
	held, release, err := x.Lease.Hold(ctx, ReindexName)
	if err != nil {
		<-reindexing
		return nil, nil, fmt.Errorf("search: hold %s: %w", ReindexName, err)
	}
	return held, func() { release(); <-reindexing }, nil
}

// Lease is what keeps the reindexes of a deployment's processes apart: a
// `spin.Lease`, which it is the shape of, here so that `search` imports
// nothing of `spin` into every adapter's module.
type Lease interface {
	Hold(ctx context.Context, name string) (held context.Context, release func(), err error)
}

// Reindex makes the engine's index again from the rows, and answers once it
// has swapped it in: a new, empty index begun beside the one that answers
// ([Reindexer]), every row of every type written into it, a page at a time in
// the order of their keys, and swapped in at once. A search answers from the
// old index until then, and never from neither.
//
// The rows are read as a pass reads them, with no wall, and written at the
// versions a pass writes them at: a put at the row's version, an erased row's
// removal past it. So a row the loop writes while the fill does ends as
// whichever of the two read it later saw it.
//
// # No write is missing from the new index
//
// The new index is written to by the fill and, from the moment Begin answers,
// by every [Engine.Write] of anybody -- a pass, [Fresh] -- that begins after
// that, as the adapter guarantees. Take any committed write of a row:
//
//   - If whoever writes its document reads the row after Begin answered,
//     its Write begins after too, and reaches the new index.
//   - If it read the row before, the fill reads the row after -- every page
//     is read after Begin answered -- and so reads that state or a later one,
//     and writes it to the new index itself.
//   - If its Write failed, its line is still in the queue, and the pass that
//     takes it again reads the row after Begin; and a line is only taken out
//     after its write succeeded.
//
// The versions make the order these land in not matter. A row erased during
// the fill is erased by a removal that is read after its erasure, and so, by
// the first case or the second, either reaches the new index or is read as
// erased by the fill, which writes an erased row's removal. Which is why a
// pass reads the queue first and leaves the indexes to its engine's Write,
// which reads them last.
//
// # Nothing removed comes back
//
// A fill writes what it read, and what it read may be gone by the time it
// writes it: a page of a tenant's rows read, the tenant taken out whole and
// its documents removed, then the page written to the new index. And a put
// read before a row was erased hard, whose Write begins after Begin, puts the
// row in the new index after its removal was written to the old one only; the
// fill, having no row to read, writes nothing to take it out. Either would be
// a document of something erased -- personal fields included -- in the index
// that answers after the swap, and nothing would ever remove it.
//
// Neither stays, because every removal -- a row's that is gone or erased, a
// whole tenant's -- is written twice: once when its line is read, and once
// more when it is due again, [Indexer.Grace] later on the database's clock,
// and only then while no new index is being filled ([IndexState.Filling], or
// this process filling); while one is, the second write is put off, for
// longer each time up to a minute, until it is not. So the second write lands
// on the index that answers after any swap that was under way, and after
// anything that was on its way when the line was read. A removal whose first
// write the engine did not take, in a pass it took nothing of, is put off by
// twice the minute below, the least grace there is, and its next write is the
// second in both of those senses. That rests on exactly this:
//
//   - A write lands within a minute of when it began, or not at all: the
//     loop's calls to the engine carry that deadline, [Fresh]'s two seconds,
//     and an adapter that heeds none bounds its requests by a timeout of its
//     own ([Reindexer]). The grace is at least twice that, and the loop
//     refuses a shorter one.
//   - A write begins as soon as what it writes was read. A put read before a
//     row was removed began before the removal's line was read, which is
//     after the removal committed; so it has landed by the time the second
//     write is written, a grace later. The grace is measured on one clock,
//     the database's, from the moment the pass that wrote the first read its
//     lines: so no two processes' clocks being apart shortens it.
//   - A fill that outlasts the grace is still running when the second write
//     is due, and the second write waits for it to end.
//
// So the tenant's page the fill wrote back is taken out by the tenant's
// second removal, after the swap; and the hard-erased row's put that reached
// the new index is overwritten by the row's second removal, versioned past
// it. Writing a removal twice is safe by the versions, and a tenant removed
// twice is removed.
//
// What could still go wrong, and when: a put whose write began long after its
// read -- a process stopped between the two for longer than the grace and
// resumed -- or an adapter that heeds no deadline and has no timeout of its
// own lands after the second write, and stays until the row's next write or
// the next reindex. A search reads every candidate back, so such a document
// shows nothing; [Indexer.Status] shows a type whose documents outnumber its
// rows, which is what to look for, and `search reindex` what to do.
//
// # One at a time
//
// It holds [ReindexName] on [Indexer.Lease] while it runs, and waits for it:
// the loop's own reindex as it starts and one an operator asked for take turns
// across the processes the lease holds across, and two in one process take
// turns without it. With no lease and two processes, two fills at once are
// work wasted: the second's Begin removes the first's index, the first fails
// and abandons nothing of the second's, and the second swaps in an index
// whole.
//
// # When it fails
//
// A fill that fails -- the database, the engine, a panic of the adapter's --
// abandons the new index, and the old one goes on answering; nothing half-made
// is left, unless the abandon fails too, which is said in the log and which
// the next Begin removes. The loop's own is tried again after its back-off.
//
// An engine that is no [Reindexer], and an indexer with no [Indexer.Shape],
// are refused: the first with [ErrUnsupported].
func (x Indexer) Reindex(ctx context.Context) (Reindexed, error) {
	switch {
	case x.Rows == nil:
		return Reindexed{}, errors.New("search: an indexer has no rows to read: pd.SearchRows(client)")
	case x.Engine == nil:
		return Reindexed{}, errors.New("search: an indexer has no engine to write to")
	case x.Shape == "":
		return Reindexed{}, errors.New("search: an indexer has no Shape to make an index for: search.ShapeOf(pd.SearchNames)")
	}
	r, ok := x.Engine.(Reindexer)
	if !ok {
		return Reindexed{}, fmt.Errorf("%w: %T makes no index beside the one that answers (it is no search.Reindexer); "+
			"the loop keeps the index it has current from the queue", ErrUnsupported, x.Engine)
	}

	ctx, release, err := x.hold(ctx)
	if err != nil {
		return Reindexed{}, err
	}
	defer release()

	began := time.Now()
	l := x.log()
	var f Fill
	if err := guard(func() (err error) { f, err = r.Begin(ctx, x.Shape); return err }); err != nil {
		return Reindexed{}, fmt.Errorf("search: begin a new index: %w", err)
	}
	if f == nil {
		return Reindexed{}, fmt.Errorf("search: %T began no index, and answered no error", x.Engine)
	}

	out := Reindexed{Shape: x.Shape, Docs: map[string]int{}}
	if err := x.fill(ctx, f, out.Docs); err != nil {
		x.abandon(ctx, f)
		return out, err
	}
	if err := guard(func() error { return f.Swap(ctx) }); err != nil {
		x.abandon(ctx, f)
		return out, fmt.Errorf("search: swap the new index in: %w", err)
	}
	out.Took = time.Since(began)

	attrs := []any{slog.String("shape", x.Shape), slog.Duration("took", out.Took)}
	for _, typ := range slices.Sorted(maps.Keys(out.Docs)) {
		attrs = append(attrs, slog.Int(typ, out.Docs[typ]))
	}
	l.InfoContext(ctx, "search: made the index again and swapped it in", attrs...)
	return out, nil
}

// fill writes every row of every type into `f`, and counts the documents.
func (x Indexer) fill(ctx context.Context, f Fill, docs map[string]int) error {
	for _, typ := range x.Rows.Types() {
		docs[typ] = 0
		after := pdid.Nil
		for {
			read := x.now()
			rows, err := x.Rows.All(ctx, typ, after, indexChunk)
			if err != nil {
				return fmt.Errorf("search: read the rows of %s after %s: %w", typ, after, err)
			}
			now := x.now()

			ops := make([]Op, len(rows))
			for i, r := range rows {
				// An erased row's removal, so that a put of it read before it
				// was erased and landing here after does not stay.
				ops[i] = op(r, read, time.Time{}, now)
				if r.Erased.IsZero() {
					docs[typ]++
				}
			}
			if len(ops) > 0 {
				if err := guard(func() error { return f.Write(ctx, ops) }); err != nil {
					return fmt.Errorf("search: write %d documents of %s to the new index: %w", len(ops), typ, err)
				}
			}
			if len(rows) < indexChunk {
				break
			}
			after = rows[len(rows)-1].Doc.ID
		}
	}
	return nil
}

// abandon removes a new index that will not be swapped in, on a context of its
// own: the one it was filled on may be what ended.
func (x Indexer) abandon(ctx context.Context, f Fill) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := guard(func() error { return f.Abandon(ctx) }); err != nil {
		x.log().ErrorContext(ctx, "search: a new index that was not swapped in could not be removed; the next reindex removes it",
			slog.Any("err", err))
	}
}

// ensure is what the loop does as it starts, before its first pass, and every
// minute after: it makes the index again when there is none, or none of this
// build's shape, or the line a server with no engine keeps ([Unkept]) has not
// been kept for some minutes -- and takes that line out after, if its time is
// still the one read before; and it says, at ERROR, a line kept recently, or
// one the engine cannot make its index again for. An indexer with no Shape or
// an engine that cannot is left the index it has.
func (x Indexer) ensure(ctx context.Context, s *spun) error {
	l := x.log()
	mark, marked, err := x.Queue.Marked(ctx)
	if err != nil {
		return fmt.Errorf("search: the queue: %w", err)
	}
	// The line's time and the now it is read against are both the
	// database's: a mark is as old as the database says, whatever this
	// process's clock or the clock of the server that kept it.
	now, err := x.Queue.Now(ctx)
	if err != nil {
		return fmt.Errorf("search: the queue's clock: %w", err)
	}
	running := marked && now.Sub(mark) < unkeptStale
	if running {
		// Left, and not made again for: an index made now would miss what
		// that server writes next, and the line taken out would be the only
		// word of it lost.
		l.ErrorContext(ctx, "search: a replica is running with no search engine named; what it writes is not indexed, "+
			"and the index is made again once no such replica has said it runs for a few minutes",
			slog.Time("said", mark))
	}

	r, ok := x.Engine.(Reindexer)
	if !ok || x.Shape == "" {
		if marked && !running {
			l.ErrorContext(ctx, "search: the deployment ran with no engine named, and the engine cannot make its index again: "+
				"what changed meanwhile is not in the index, and the line saying so stays in the queue until an operator makes it again",
				slog.Time("said", mark))
		}
		return nil
	}
	var st IndexState
	if err := guard(func() (err error) { st, err = r.IndexState(ctx); return err }); err != nil {
		return fmt.Errorf("search: what index the engine has: %w", err)
	}
	x.sayFilling(ctx, s, now, st.Filling)

	missed := marked && !running
	if st.Exists && st.Shape == x.Shape && !missed {
		return nil
	}
	switch {
	case !st.Exists:
		l.InfoContext(ctx, "search: the engine has no index; making one from the rows, and a search is Unavailable until it is swapped in",
			slog.String("shape", x.Shape))
	case st.Shape != x.Shape:
		l.InfoContext(ctx, "search: the index is of another shape; making it again from the rows, and the old one answers until then",
			slog.String("index", st.Shape), slog.String("shape", x.Shape))
	default:
		l.WarnContext(ctx, "search: the deployment ran with no engine named, and the index missed what was written meanwhile; "+
			"making it again from the rows, and the old one answers until then",
			slog.Time("said", mark))
	}
	if _, err := x.Reindex(ctx); err != nil {
		return err
	}
	if !missed {
		return nil
	}
	gone, err := x.Queue.Unmark(ctx, mark)
	if err != nil {
		return fmt.Errorf("search: take the line saying the deployment ran with no engine out of the queue: %w", err)
	}
	if !gone {
		l.WarnContext(ctx, "search: a server with no engine named said it runs while the index was made again; the line saying so is left")
	}
	return nil
}

// sayFilling says in the log, once a minute while it lasts, that another index
// has been beside the one that answers for more than a minute, and removals
// wait for it to end: a reindex that runs long, or one that stopped part way
// and left its index, which only the next reindex removes. Past
// [indexFillLong], with this process filling none, it says so at ERROR, with
// what to do.
//
// It does not make the index again by itself: with no lease across processes
// it cannot know that no fill is running in another, and its Begin would
// remove that one's index under it. An operator can know.
func (x Indexer) sayFilling(ctx context.Context, s *spun, now time.Time, filling bool) {
	switch {
	case !filling:
		s.fillAt = time.Time{}
		return
	case s.fillAt.IsZero():
		s.fillAt = now
		return
	case now.Sub(s.fillAt) < indexCheck:
		return
	}
	l, beside := x.log(), slog.Duration("for", now.Sub(s.fillAt))
	if now.Sub(s.fillAt) >= indexFillLong && len(reindexing) == 0 {
		l.ErrorContext(ctx, "search: another index has been beside the one that answers for minutes, and this process is not filling it: "+
			"the second write of each removal waits on it. If no reindex is running in any process, one stopped part way; "+
			"`search reindex` makes the index again, and its Begin removes what that one left", beside)
		return
	}
	l.WarnContext(ctx, "search: another index is beside the one that answers, and the second write of each removal waits "+
		"until it is swapped in or removed; if no reindex is running, one stopped part way, and the next reindex removes what it left",
		beside)
}

// Status is how an index stands: what [Indexer.Status] answers.
type Status struct {
	// Shape is what this build makes an index for ([Indexer.Shape]).
	Shape string

	// Index is what the engine says of its index, when it can: Known is
	// false for an engine that is no [Reindexer].
	Index IndexState
	Known bool

	// Types are each type's rows and documents, in the order of the types.
	Types []TypeStatus

	// Behind is what the queue holds ([Indexer.Behind]).
	Behind Behind
}

// TypeStatus is one type's line of a [Status].
type TypeStatus struct {
	Type string

	// Rows is how many rows of it the database holds that are not erased:
	// how many documents an index that is current holds.
	Rows int

	// Docs is how many documents of it the index that answers holds, when
	// the engine can say ([Counter]) and has an index: Counted says so.
	Docs    int
	Counted bool
}

// Reindexing says a reindex is running: another index is beside the one that
// answers. It may be one a fill that stopped left, which the next reindex
// removes; the engine cannot tell the two apart, and neither can this.
func (s Status) Reindexing() bool { return s.Known && s.Index.Filling }

// Status is how the index stands now: for each type, the rows the database
// holds and the documents the index does, if the engine can say; the shape of
// the index that answers and of this build; the queue; and whether another
// index is being filled. What the engine cannot say is left out and said so.
//
// It writes nothing. An error is the database's or the engine's, which it
// answers rather than a status that says less than it seems to.
func (x Indexer) Status(ctx context.Context) (Status, error) {
	switch {
	case x.Queue == nil:
		return Status{}, errors.New("search: an indexer has no queue to take: pd.SearchQueue(client)")
	case x.Rows == nil:
		return Status{}, errors.New("search: an indexer has no rows to read: pd.SearchRows(client)")
	case x.Engine == nil:
		return Status{}, errors.New("search: an indexer has no engine to write to")
	}

	s := Status{Shape: x.Shape}
	b, err := x.Behind(ctx)
	if err != nil {
		return s, fmt.Errorf("search: the queue: %w", err)
	}
	s.Behind = b

	if r, ok := x.Engine.(Reindexer); ok {
		if err := guard(func() (err error) { s.Index, err = r.IndexState(ctx); return err }); err != nil {
			return s, fmt.Errorf("search: what index the engine has: %w", err)
		}
		s.Known = true
	}
	var docs map[string]int
	counted := false
	if c, ok := x.Engine.(Counter); ok && (!s.Known || s.Index.Exists) {
		err := guard(func() (err error) { docs, err = c.Count(ctx); return err })
		switch {
		case errors.Is(err, ErrNoIndex):
		case err != nil:
			return s, fmt.Errorf("search: how many documents the engine holds: %w", err)
		default:
			counted = true
		}
	}

	for _, typ := range x.Rows.Types() {
		n, err := x.Rows.Count(ctx, typ)
		if err != nil {
			return s, fmt.Errorf("search: count the rows of %s: %w", typ, err)
		}
		s.Types = append(s.Types, TypeStatus{Type: typ, Rows: n, Docs: docs[typ], Counted: counted})
	}
	return s, nil
}

// RemoveIndexes removes every index this deployment made in its engine
// ([IndexRemover]): what takes search out of a deployment, after which the
// deployment names no engine. Refused with [ErrUnsupported] for an engine that
// cannot. It holds [ReindexName] as a reindex does, so that it does not remove
// an index a reindex is filling and leave the reindex to swap in nothing.
//
// A loop still running with the engine named finds the index gone within a
// minute and makes it again from the rows, which every line it took out
// meanwhile is in; a search answers Unavailable until it is swapped in.
func (x Indexer) RemoveIndexes(ctx context.Context) error {
	if x.Engine == nil {
		return errors.New("search: an indexer has no engine to write to")
	}
	r, ok := x.Engine.(IndexRemover)
	if !ok {
		return fmt.Errorf("%w: %T cannot say which of its indexes are this deployment's (it is no search.IndexRemover); "+
			"remove them with the engine's own tools", ErrUnsupported, x.Engine)
	}

	ctx, release, err := x.hold(ctx)
	if err != nil {
		return err
	}
	defer release()

	if err := guard(func() error { return r.RemoveIndexes(ctx) }); err != nil {
		return fmt.Errorf("search: remove the indexes: %w", err)
	}
	x.log().InfoContext(ctx, "search: removed every index this deployment made in its engine")
	return nil
}
