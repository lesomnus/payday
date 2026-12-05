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
// It reads and writes the deployment's database with no wall: what takes it
// has no caller, and a line is about a row of any tenant.
type Queue interface {
	// Due answers at most `n` lines due at `now` -- never put off, or put off
	// until `now` or before -- the least keys first; the line saying the
	// deployment runs with no engine ([StaleEverything]) is never among them.
	// A line written is due at once, wherever its key sorts: a write that
	// committed after a later-keyed one was read is read all the same.
	Due(ctx context.Context, now time.Time, n int) ([]Stale, error)

	// OfKind answers every line of kind `k`, due or not, by key: what a line
	// about a whole tenant is held to (the lines of the same tenant before
	// it), and what a reindex covers. Lines about a whole tenant are few.
	OfKind(ctx context.Context, k StaleKind) ([]Stale, error)

	// PutOff makes the lines of `ids` due at `until` rather than now. With
	// `failed`, each one's count of times put off for failing goes up by one;
	// without, it is set back to none -- a line put off with none is one
	// waiting for its second write ([Indexer]). A line already taken out is
	// not an error.
	PutOff(ctx context.Context, ids []pdid.Id, until time.Time, failed bool) error

	// Remove takes out the lines of `ids`, and answers how many there were. A
	// line already taken out is not an error: two takers that read the same
	// line remove it once between them.
	Remove(ctx context.Context, ids []pdid.Id) (int, error)

	// Count is what [Indexer.Behind] says of the queue at `now`; see
	// [QueueCount]. The line saying the deployment runs with no engine is
	// [QueueCount.Unkept] and counted nowhere else.
	Count(ctx context.Context, now time.Time) (QueueCount, error)

	// Mark writes the line saying the deployment runs with no engine at its
	// one key, the least of the queue's domain, with `at` as its time; or,
	// if it is there, moves its time forward to `at` -- never back. One line
	// however many processes write it at once: the database keeps the key to
	// one row. See [Unkept].
	Mark(ctx context.Context, at time.Time) error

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

	// Waiting is how many lines are put off with no failure: a removal's line
	// waiting for its second write ([Indexer.Grace]), or for a fill to end.
	Waiting int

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

	// Due is when the line was put off until, on the clock of the loop that
	// put it off, and zero for a line never put off.
	Due time.Time

	// Failed is how many times the line was put off for failing. A line put
	// off with none (Due set) is waiting for its second write.
	Failed int
}

// second says the line was put off with no failure: what it asks was done
// once, and is to be done again now.
func (v Stale) second() bool { return !v.Due.IsZero() && v.Failed == 0 }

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
