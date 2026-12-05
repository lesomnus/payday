package search

import (
	"context"
	"time"

	"github.com/lesomnus/payday/pdid"
)

// Queue is an app's search queue (payday#379): a line for each write of a row
// whose document is stale, written in that write's transaction, for what keeps
// an engine's index to take -- the oldest first, a batch at a time -- and take
// out once it has made the documents again. An app that declares one,
// `option (payday.app) = {search: {queue: 44}}`, has it generated as
// `pd.SearchQueue`; one that does not has none.
//
// It holds which rows, and nothing of them: a document is made from the row as
// it is when its line is taken, so lines taken out of order, or twice, make
// the same documents. And it holds only what was written while a deployment
// had something to take it -- one with no engine writes no line -- so it is
// never the history of the rows, and an index is made from the rows
// themselves, not from this. That a deployment runs, or ran, with no engine is
// said by one line of its own ([StaleEverything]).
//
// What the loop that takes it remembers of a line it could not take out yet --
// when the line is next due, and how many times it was put off for failing --
// is kept in the line ([Stale.Due], [Stale.Failed]), so that every process
// reads the same queue the same way and a lease changing hands loses nothing.
//
// Every time it holds or is compared with -- when a line is due, what it is
// put off until, the line a server with no engine keeps -- is on the
// database's clock ([Queue.Now]), and on no process's: what one process
// writes, another reads, and two processes' clocks are as far apart as they
// happen to be.
//
// It reads and writes the deployment's database with no wall: what takes it
// has no caller, and a line is about a row of any tenant.
type Queue interface {
	// Now is the database's clock, to the microsecond or as near as the
	// database keeps it: what every time below is on. A pass reads it once.
	Now(ctx context.Context) (time.Time, error)

	// Due answers at most `n` lines due at `now`, in the order of their keys,
	// of two kinds, each given half of `n` whatever the other holds: lines never
	// looked at, the least keys of them; and lines put off whose time has
	// come, the earliest time first. What one kind has too few of to take
	// its half, the other takes, and so does the one left over from an odd
	// `n`, the kind with more due taking it ([DueSplit]). So a line never
	// looked at is not held up by lines put off -- however many are due again
	// at once -- and a line put off is not held up by lines written after it,
	// however fast they come. The line saying the deployment runs with no
	// engine ([StaleEverything]) is never among them. A line written is due
	// at once, wherever its key sorts: a write that committed after a
	// later-keyed one was read is read all the same.
	Due(ctx context.Context, now time.Time, n int) ([]Stale, error)

	// OfKind answers every line of kind `k`, due or not, by key: what a line
	// about a whole tenant is held to (the lines of the same tenant before
	// it), and what a reindex covers. Lines about a whole tenant are few.
	OfKind(ctx context.Context, k StaleKind) ([]Stale, error)

	// PutOff makes the lines of `ids` due at `until` rather than now, and
	// does to each one's count what `why` says. A line already taken out is
	// not an error.
	PutOff(ctx context.Context, ids []pdid.Id, until time.Time, why PutOffFor) error

	// Remove takes out the lines of `ids`, and answers how many there were. A
	// line already taken out is not an error: two takers that read the same
	// line remove it once between them.
	Remove(ctx context.Context, ids []pdid.Id) (int, error)

	// Count is what [Indexer.Behind] says of the queue at `now`; see
	// [QueueCount]. The line saying the deployment runs with no engine is
	// [QueueCount.Unkept] and counted nowhere else.
	Count(ctx context.Context, now time.Time) (QueueCount, error)

	// Mark writes the line saying the deployment runs with no engine at its
	// one key, the least of the queue's domain, with the database's now
	// ([Queue.Now]) as its time; or, if it is there, moves its time forward
	// to that -- never back. One line however many processes write it at
	// once: the database keeps the key to one row. See [Unkept].
	Mark(ctx context.Context) error

	// Marked answers the time of the line saying the deployment runs with no
	// engine, and whether there is one.
	Marked(ctx context.Context) (time.Time, bool, error)

	// Unmark takes out the line saying the deployment runs with no engine if
	// its time is still no later than `at` -- the time [Queue.Marked] read
	// before the index was made again -- and answers whether it did. A server
	// with no engine that kept it since has moved its time past `at`, and it
	// stays.
	Unmark(ctx context.Context, at time.Time) (bool, error)
}

// DueSplit is how many of `fresh` lines never looked at and of `again` lines
// put off and due again a read of `n` takes ([Queue.Due]): half of `n` each,
// what one has too few of to take its half to the other, and the one left
// over from an odd `n` to whichever has more, lines never looked at on a tie.
//
// So, with a batch of two or more, a line never looked at with k such lines
// before it is read within k/(n/2)+1 reads, whatever is put off; and a line
// put off and due, with k due no later than it, within as many, whatever is
// written. Rejected: lines never looked at first, which is what keeps new
// writes quick and what leaves a line put off -- a removal's second write --
// waiting for as long as writes come faster than a batch a pass; and the least
// keys of both, the rule this replaced, under which lines due again and again
// -- removals waiting for a fill -- made every batch and a write after them
// was never read. A batch of one has no half to give, and is the kind with
// more due.
func DueSplit(fresh, again, n int) (int, int) {
	n = max(n, 0)
	f, a := min(fresh, n/2), min(again, n/2)
	if fresh >= again {
		f = min(fresh, n-a)
		a = min(again, n-f)
	} else {
		a = min(again, n-f)
		f = min(fresh, n-a)
	}
	return f, a
}

// PutOffFor is why a line is put off, which says what [Queue.PutOff] does to
// its count ([Stale.Failed]).
type PutOffFor int

const (
	// PutOffSecond is a removal written once, waiting for its second write
	// ([Indexer.Grace]): its count is set back to none.
	PutOffSecond PutOffFor = iota + 1

	// PutOffFailed is a line that failed by itself: its count goes up by
	// one, from none if it counted waits for a fill.
	PutOffFailed

	// PutOffFill is a removal due its second write while a new index is
	// filled: its count goes down by one, so that it counts, below none, the
	// times it waited.
	PutOffFill

	// PutOffHeld is a line tried in a pass the engine took nothing of, which
	// says nothing of the line: its count is left as it is.
	PutOffHeld
)

// QueueCount is what a [Queue] holds at a moment, by what the loop does with
// it.
type QueueCount struct {
	// Due is how many lines are due, and Oldest the oldest of them by key:
	// what the loop takes next. A line due is behind.
	Due    int
	Oldest Stale

	// PutOff is how many lines are put off for failing -- a row whose
	// document could not be made or was refused by itself, a kind this build
	// does not know, a line its engine cannot do -- and not yet due again.
	// PutOffOldest is the oldest of them by key, and PutOffMost the most
	// times any of them was put off.
	PutOff       int
	PutOffOldest Stale
	PutOffMost   int

	// Waiting is how many lines are put off with no failure and not yet due
	// again: a removal's line waiting for its second write ([Indexer.Grace]),
	// and for a few seconds a line tried in a pass the engine took nothing of
	// -- which the queue cannot tell apart.
	Waiting int

	// WaitingOnFill is how many lines are a removal's due its second write
	// and put off, not yet due again, because a new index is being filled:
	// what a fill that stopped part way holds up until it is removed.
	WaitingOnFill int

	// Unkept is the time of the line saying the deployment runs with no
	// engine ([Queue.Mark]), and zero with none.
	Unkept time.Time
}

// Stale is one line of a [Queue].
type Stale struct {
	// Id is the line's own key, which [Queue.Remove] is handed back.
	Id pdid.Id

	// Kind is what the line asks.
	Kind StaleKind

	// Type is the type of the row's document, as [Name.Type] says it, and
	// empty on a line about a whole tenant.
	Type string

	// Object is the row, or the tenant of a line about a whole one.
	Object pdid.Id

	// At is when the line was written, on its writer's clock.
	At time.Time

	// Due is when the line was put off until, on the database's clock
	// ([Queue.Now]), and zero for a line never put off.
	Due time.Time

	// Failed is how many times the line was put off for failing. A line put
	// off with none (Due set) is waiting for its second write; with fewer
	// than none, its second write was due and has waited that many times for
	// a new index to be filled ([PutOffFill]).
	Failed int
}

// second says the line was put off with no failure: what it asks was done
// once, or tried while the engine took nothing, and is to be done again now.
func (v Stale) second() bool { return !v.Due.IsZero() && v.Failed <= 0 }

// failures is how many times the line was put off for failing, waits for a
// fill not counted.
func (v Stale) failures() int { return max(v.Failed, 0) }

// StaleKind is what a line of a [Queue] asks. The zero value is a kind this
// build does not know, which a taker leaves for a build that does rather than
// guess at.
type StaleKind int

const (
	// StaleRow is the document of one row, made again from the row as it is:
	// one that is gone, or erased, is a document taken out.
	StaleRow StaleKind = iota + 1

	// StaleTenantErased is every document of a tenant removed: the tenant was
	// taken out of the deployment, its rows with it, beneath the servers.
	StaleTenantErased

	// StaleTenantRestored is every document of a tenant made again from its
	// rows: the tenant was put back into the deployment beneath the servers.
	StaleTenantRestored

	// StaleEverything is every document made again, from every row: the
	// deployment runs, or ran, with this queue and with no engine named, so
	// no line is written for what changes meanwhile, and an index made before
	// then holds rows written since as they were, rows erased since included.
	// Each server built with no engine keeps it ([Unkept]); a loop with an
	// engine makes the index again once nobody has kept it for some minutes,
	// and takes it out after ([Indexer]).
	StaleEverything
)

func (k StaleKind) String() string {
	switch k {
	case StaleRow:
		return "row"
	case StaleTenantErased:
		return "tenant erased"
	case StaleTenantRestored:
		return "tenant restored"
	case StaleEverything:
		return "everything"
	}

	return "unknown"
}
