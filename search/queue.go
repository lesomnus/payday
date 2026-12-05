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
// themselves, not from this. What a deployment that ran with no engine
// missed is said by one line of its own ([StaleEverything]).
//
// It reads and writes the deployment's database with no wall: what takes it
// has no caller, and a line is about a row of any tenant.
type Queue interface {
	// Oldest answers at most `n` lines whose keys come after `after`, the
	// oldest first -- [pdid.Nil] for the head of the queue. The keys order
	// the queue: lines made in one moment come in one order, the same each
	// time, and a taker that keeps the last key it read reads on past lines
	// it left ([Indexer]).
	Oldest(ctx context.Context, after pdid.Id, n int) ([]Stale, error)

	// Remove takes out the lines of `ids`, and answers how many there were. A
	// line already taken out is not an error: two takers that read the same
	// line remove it once between them.
	Remove(ctx context.Context, ids []pdid.Id) (int, error)

	// Count is how many lines there are of each kind, and when the oldest of
	// each was written: what [Indexer.Behind] says of the queue. A line of a
	// kind this build does not know is counted under the zero kind.
	Count(ctx context.Context) (map[StaleKind]StaleCount, error)
}

// StaleCount is how many lines of one kind a [Queue] holds.
type StaleCount struct {
	Lines int

	// Oldest is when the oldest of them was written.
	Oldest time.Time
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

	// At is when the line was written.
	At time.Time
}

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
	// deployment ran, with this queue, and with no engine named, so no line
	// was written for what changed meanwhile, and an index made before then
	// holds rows written since as they were, rows erased since included. A
	// server built with no engine writes it once (`pd.SearchUnkept`); one
	// built with one makes the index again before anything else, and takes
	// it out after.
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
