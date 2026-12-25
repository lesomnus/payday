// Package tables is what the generated `pd.Tables` is a list of: every table an
// app's schema makes, payday's own among them, and whose its rows are.
//
// It is for code of an app's that has to decide for every table: a tenant
// purged, exported or restored. Such a list kept by hand is wrong from the day
// payday adds a table of its own; this one is written by `pd gen`, which
// already decides for each entity whether it is behind the wall.
//
//	for _, t := range pd.Tables { // children first; backwards, parents first
//		switch t.Of {
//		case tables.OfTenant: // the app's to remove, by the row's tenant
//		case tables.Global:   // no tenant's
//		case tables.OfPayday: // payday's to keep: trail.Policy.PurgeTenant
//		}
//	}
//
// # The order
//
// A table comes before every table it holds a foreign key to, so that rows are
// deleted in this order and written in the other. A key to its own table orders
// nothing: the rows of one tenant go in one statement, or parents last. Tables
// whose keys go round in a circle have no such order. They are beside each
// other or not, still before what they refer to outside the circle, and an app
// that has one clears a key of it first.
//
// # What it does not hold
//
// A table the app makes beside its schema -- with SQL of its own, or by another
// ent client -- is one `pd gen` never sees. Compare with the database, or list
// those by hand.
//
// It is a list and not an erase: how a row says its tenant (a column, or an edge
// to a row that does), what is kept, and what goes on the trail is the app's.
package tables

import "github.com/lesomnus/payday/pdid"

// Table is one table of an app's schema.
type Table struct {
	// Name is the table's, as the database has it.
	Name string

	// Domain is the domain of the entity whose rows it holds.
	Domain pdid.Domain

	// Of is whose its rows are.
	Of Of
}

// Of is whose the rows of a table are. The zero value is none of them.
type Of int

const (
	// OfTenant is a table whose rows are each a tenant's, as the wall has it: by
	// an edge, by a column, or by a path of edges to a row that has one. The
	// tenant's own table is one, and so are the tables of payday's whose rows
	// are the tenant's data: its holders, its past, its notifications and its
	// entitlements. A notification of an account has the zero identifier for its
	// tenant.
	OfTenant Of = iota + 1

	// Global is a table of the app's declared `global`: its rows are no
	// tenant's.
	Global

	// OfPayday is a table payday keeps its own records in, and that payday
	// alone removes rows from. A purge or an export of an app's passes over
	// it, one a later payday adds included.
	//
	// The rows of three name a tenant -- the trail (`audit`), the access record
	// (`access`) and the seals (`rowseal`) -- and go with it by
	// `trail.Policy.PurgeTenant`. The rest are the deployment's: the archive's
	// manifest (`archived`), what is owed an erasure (`owed`), the store's mark
	// (`storemark`), and two queues their loops empty, the outbox (`outbox`)
	// and the search queue (`searchstale`). A row of the outbox has a tenant_id
	// and is no exception: an app deletes none, since one deleted before it is
	// published is a change a subscriber may never be told of. The loop that
	// drains the queue deletes each once it is published.
	OfPayday
)
