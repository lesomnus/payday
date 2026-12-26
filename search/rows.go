package search

import (
	"context"
	"time"

	"github.com/lesomnus/payday/pdid"
)

// Rows is an app's rows as they are now, read for what keeps an engine's index
// (payday#379): the documents of the rows a line of the [Queue] names, and of
// every row of a tenant. An app that keeps a queue has it generated as
// `pd.SearchRows`; one that does not has none.
//
// It reads with no caller and no wall. What keeps an index is not a person,
// and a line is about a row of any tenant: a read narrowed to somebody would
// leave out exactly the rows nobody it was narrowed to could see, and their
// documents stale. What a caller is shown is decided after, when a search reads
// every candidate back through that caller's own reads; a document is never
// shown.
//
// So a document is the row as stored: every field the entity declares it is
// found by, a `personal` one included -- the index is a store that holds
// personal data, as the trail is -- and a `secret` one never, since no search
// may declare one.
type Rows interface {
	// Types is every type a document is made of, as [Doc.Type] names it, in
	// order.
	Types() []string

	// Read answers the rows of type `typ` that `ids` name, as they are now: one
	// for each that is there, an erased one included, in no order of its own.
	// An identifier with no row -- one erased hard, or never written -- is not
	// answered. A type it does not know is an error.
	Read(ctx context.Context, typ string, ids []pdid.Id) ([]Row, error)

	// Tenant answers at most `n` rows of type `typ` in `tenant`, erased ones
	// included, in the order of their keys, from the first key after `after`
	// -- [pdid.Nil] for the first page. A type that is in no tenant, `global`,
	// answers none. A type it does not know is an error.
	Tenant(ctx context.Context, typ string, tenant pdid.Id, after pdid.Id, n int) ([]Row, error)

	// All answers at most `n` rows of type `typ`, of every tenant and of none,
	// erased ones included, in the order of their keys, from the first key
	// after `after` -- [pdid.Nil] for the first page: what a reindex fills a
	// new index from. A type it does not know is an error.
	All(ctx context.Context, typ string, after pdid.Id, n int) ([]Row, error)

	// Count is how many rows of type `typ` there are that are not erased:
	// how many documents of it an index that is current holds. A type it
	// does not know is an error.
	Count(ctx context.Context, typ string) (int, error)
}

// Row is one row as [Rows] reads it now.
type Row struct {
	// Doc is the row's document. Its Version is the row's own version -- the
	// field that every write stamps, `date_updated` -- or zero for an entity
	// that has none, which whatever writes it decides; see the package
	// comment.
	//
	// Of an erased row only its Type, ID and Version are read: it has no
	// document, and is taken out.
	Doc Doc

	// Erased is when the row was erased, for one erased softly -- stamped and
	// kept, and answered by no List or Get -- and zero for one that is not.
	Erased time.Time
}

// TenantRemover is an [Engine] that can take out every document of a tenant at
// once: what a line saying a tenant was taken out of the deployment whole
// ([StaleTenantErased]) asks, whose rows are gone and cannot be named one by
// one. The adapter implements it beside Engine, and what keeps the index finds
// it by asserting for it. Without it, the index is made again instead, if the
// engine can ([Reindexer]); and if it cannot, the line is put off in the
// queue a minute at a time and said in the log as an error until an operator
// acts.
//
// It reaches every index the deployment has live -- the one that answers and
// one being filled beside it ([Reindexer.Begin]) -- and chooses them as it
// begins, as [Engine.Write] does: a tenant taken out during a fill is taken
// out of the new index too. A page of the tenant's rows the fill read before
// and writes after is taken out by the second RemoveTenant, which waits for
// the fill to end; see [Indexer.Reindex].
//
// What it takes out it forgets, the removals it held of the tenant's rows
// included: a tenant put back from its export ([StaleTenantRestored]) is
// written again at whatever versions its rows carry, which are older than
// anything removed since. A put of the tenant's that was on its way as it was
// removed may still land after; the loop takes the tenant out once more a
// grace later ([Indexer.Grace]), which takes it out.
type TenantRemover interface {
	// RemoveTenant takes out every document whose [Doc.Tenant] is `tenant`.
	// A tenant it holds nothing of is not an error. An error means some may
	// be left; it is asked again.
	RemoveTenant(ctx context.Context, tenant pdid.Id) error
}
