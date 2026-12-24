package search

import (
	"context"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/lesomnus/payday/pdid"
)

// Engine is a search engine: it keeps the documents it is written and answers
// a query with the rows that may match it. payday's OpenSearch adapter
// implements it, in a module of its own, so that what the adapter needs is not
// in payday's `go.mod`, and so does `pdtest`'s engine for tests. An app may hold
// one and call Find; it is not for an app to implement, and what is asked of an
// engine may change in any release. See the package comment.
//
// It gets no methods beyond these two. An ability more -- filling a new index
// and swapping it in, saying how an index stands -- is an interface of its
// own, which the adapter implements beside this one and payday finds by
// asserting for it; see the package comment.
//
// It is called from many goroutines at once, and is safe for that.
type Engine interface {
	// Write applies `ops` in order. A put or a removal older than what the
	// engine holds of its row, a put's or a removal's, is dropped, and that is
	// not an error; neither is removing a row it holds nothing of.
	//
	// An error means some may not have been applied. The caller writes them
	// again, which their versions make safe: what was applied already is
	// applied again, or dropped as no newer.
	//
	// It writes to every index the engine keeps for the deployment: the one
	// that answers, and one being filled beside it ([Reindexer]), read as it
	// begins. With none at all it writes nothing, and that is not an error:
	// the index made later is filled from the rows.
	Write(ctx context.Context, ops []Op) error

	// Find answers the rows of `q` its text may match, in the engine's order,
	// at most q.Limit of them, and whether there were more past those. It
	// answers no count of the rest.
	//
	// A candidate is the engine's word, which a caller reads back before it
	// shows anything. Still, a candidate it answers is one of its documents that `q`'s
	// conditions let through: an engine that cannot hold a condition fails
	// rather than ignore it.
	//
	// The line at [IDField] it compares as [Line.Match] does, and so not at
	// all with a query that is fewer than [MinIDQuery] letters after
	// [IDQuery], in every mode and whether or not the kind names only that
	// field: a kind left with nothing to match matches no row, never every
	// row. The unspecified mode is the engine's word, which a caller shows as
	// it is, so an engine that matched a short run of an identifier's digits
	// there would show the rows the rule keeps out.
	//
	// An error means it could not say, and is never "no candidates": the
	// search fails, Unavailable, and nothing is answered from what came back.
	// An engine with no index to answer from yet answers [ErrNoIndex].
	Find(ctx context.Context, q Query) (hits []Candidate, more bool, err error)
}

// Doc is what an engine holds of one row: what a search matches, and what a
// search is narrowed by. It holds only the values a search can match, folded,
// and is never shown -- the rows are read back from the database -- so what
// is folded away is not lost.
type Doc struct {
	// Type is what the row's entity is called to an engine: the name
	// `pd.RelationNames` gives its type, which is its table's -- `robot` for
	// `app.Robot`. Lower-case letters and digits, and unique in an app.
	Type string

	// ID is the row's identifier, and with Type what the document is found by.
	ID pdid.Id

	// Tenant is the tenant the row is in: the one its wall narrows it by,
	// the tenant's own identifier for a row of the tenant entity, and
	// [pdid.Nil] for a row of an entity that is in none (`global`), which a
	// query reaches only where it says every tenant.
	Tenant pdid.Id

	// Version orders two documents of one row: the later the state the row
	// was read in, the later the version -- the row's own `date_updated`. See
	// [Op], and the package comment for what it is of each row.
	Version time.Time

	// Lines are the values a search can match, a line each: a field's, or
	// one entry's of a map field. A value that is empty has no line.
	Lines []Line
}

// Line is one value of a document.
type Line struct {
	// Field is the number of the field in the entity's message. Renaming a
	// field leaves its number, and so leaves an index right.
	Field int32

	// Key is the entry's key, for a line of a `map<string, string>` field
	// such as `labels`, as it is written in the row: not folded, as a key is
	// named by what it is. Empty for a line of any other field.
	Key string

	// Text is the value, folded ([Fold]); for the line at [IDField], [ID] of
	// the document's identifier.
	Text string
}

// Match is how well this line matches a folded `query` in `mode`: [Match], of
// [IDQuery] of the query for the line at [IDField] -- and [Missed] there, in
// every mode, when that is fewer than [MinIDQuery] letters.
//
// The one place the identifier's line is compared, so that what is said of it
// is said once: a search with no engine, the read back of a literal mode and
// `pdtest`'s engine all come here, and an engine compares the line as this
// does.
func (l Line) Match(mode Mode, query string) Degree {
	if l.Field == IDField {
		query = IDQuery(query)
		if utf8.RuneCountInString(query) < MinIDQuery {
			return Missed
		}
	}
	return Match(mode, l.Text, query)
}

// Op is one write: a document put, or a row's document taken out. Make one
// with [Put] or [Remove].
//
// Both carry the version of the row they were made from, and an engine keeps,
// of a row, what the newest version wrote. A document is made from what a
// read saw, and two reads of one row -- a write and a rebuild, or two
// processes for a moment around a failover -- may reach an engine in the
// other order from the one they read in; the versions make whichever comes
// last leave what the later read saw. A removal is versioned past every
// document it follows, so a put from before it does not bring the row back.
// Of two writes of one version the later is kept, as OpenSearch's
// `external_gte` keeps it, so a write made again is no conflict.
//
// An engine remembers a removal's version at least as long as an older put of
// the row can still be on its way, or a late put brings a removed row back.
type Op struct {
	// Doc is the document to put; for a removal, only its Type, ID and
	// Version are read.
	Doc Doc

	// Remove says take the row's document out.
	Remove bool
}

// Put is the write that puts `d`.
func Put(d Doc) Op { return Op{Doc: d} }

// Remove is the write that takes out the document of row `id` of `typ`, at
// `version`.
func Remove(typ string, id pdid.Id, version time.Time) Op {
	return Op{Doc: Doc{Type: typ, ID: id, Version: version}, Remove: true}
}

// Set is the identifiers a condition lets through: every one, or those it
// lists.
//
// The zero Set lets none through, and so does one that lists none. Every
// identifier is a Set that says so, All -- the shape `frame.Narrow` and
// `relation.Lister` answer in, a list beside a flag -- so that the open
// answer and the closed one are never the same value. A nil list read as
// "any" would make a condition somebody forgot to set the widest there is.
type Set struct {
	// All lets every identifier through; IDs is then not read.
	All bool

	// IDs are the identifiers it lets through when All is false.
	IDs []pdid.Id
}

// Every is the Set of every identifier.
func Every() Set { return Set{All: true} }

// Only is the Set of `ids` and no other; of none, it is the Set of nothing.
func Only(ids ...pdid.Id) Set { return Set{IDs: slices.Clone(ids)} }

// Has is whether `id` is let through.
func (s Set) Has(id pdid.Id) bool { return s.All || slices.Contains(s.IDs, id) }

// Query is what a search asks an engine.
type Query struct {
	// Text is what was typed, folded ([Fold]).
	Text string

	// Mode is how it is matched. [Exact], [Prefix] and [Contains] are as
	// [Match] answers them; [Unspecified] is what the engine thinks best.
	Mode Mode

	// Kinds are the types searched, each with what of it may match. A type
	// that is not here is not searched; a Query with none matches nothing.
	// A row a type named twice lets through is one candidate.
	Kinds []Kind

	// Limit is the most candidates answered. Zero answers none, and says
	// only whether there were any.
	Limit int
}

// Kind is one type a [Query] searches, and which of its rows and lines may
// match. Each condition's zero value lets nothing through.
type Kind struct {
	// Type is the type searched, as [Doc.Type] names it.
	Type string

	// Tenants are the tenants whose rows may match: the caller's, as the wall
	// would narrow a read of the type, or [Every] for a type with no wall --
	// one that is in no tenant -- or a caller the wall does not narrow.
	Tenants Set

	// Readable are the rows the caller may read, by identifier: what a
	// relationship engine lists of the type, or [Every] where none decides it.
	Readable Set

	// Fields are the numbers of the fields matched; a line of a field not
	// here is not. None named, none is matched. [IDField] names the
	// identifier, which a query shorter than [MinIDQuery] does not match.
	Fields []int32

	// Keys are the keys of a map field's entries that are matched, as
	// [Line.Key] holds them. None named is every key: a key is not a
	// permission, and which fields are searched at all is said by Fields.
	Keys []string
}

// Candidate is a row an engine answers: one that may match, to be read back.
type Candidate struct {
	Type string
	ID   pdid.Id
}
