// Package search is how payday compares what a person types with what a row
// holds, and the contract a search engine keeps for it.
//
// payday provides one engine, OpenSearch, through the adapter in
// `search/searchopensearch`. The adapter implements [Engine], two methods:
// it is handed documents, and it answers a query with the identifiers of rows
// that may match. Which rows are made into documents, which conditions a query
// carries, and reading the candidates back through the ordinary read path are
// payday's.
//
// [Engine] and the interfaces beside it are the seam between payday, that
// adapter and `pdtest`'s engine for tests. They are exported because the adapter
// is a module of its own, and are not an extension point for an app: what they
// ask of an engine may change in any release, with no entry in payday's
// docs/migrating.md. An app that holds the engine payday built and calls its
// Find from an RPC of its own is supported.
//
// # Folded
//
// Text is compared folded ([Fold]): Unicode NFKC, then lower case. A document
// is handed to an engine folded, a query is folded before it is sent, and
// [Match] compares folded text with a folded query -- so a person who types
// `abc` finds a name written in full-width `ＡＢＣ`, and `カメラ` finds the
// half-width `ｶﾒﾗ`. A Hangul name a Mac wrote decomposed (NFD) is found by the
// same name typed composed (NFC): NFKC composes both.
//
// What a normal form does not join stays apart. Hiragana and katakana are not
// one another (`ひらがな` is not `ヒラガナ`), and neither are simplified and
// traditional Chinese: that takes a dictionary, not a normal form. Lower case
// is Go's, letter by letter and for no language in particular:
//
//   - `ÉCOLE` is `école`, and `ΣΟΦΙΑ` is `σοφια` -- a capital sigma is
//     always the medial `σ`, so a word typed ending in `ς` does not find it.
//   - A ligature comes apart: `ﬁ` is `fi`.
//   - `ß` stays `ß` and `ẞ` becomes it; neither is `ss`. Case folding, which
//     would make them one, is not lower case.
//   - The Turkish dotless `ı` stays itself and is not `i`; both `I` and the
//     dotted capital `İ` are `i`, so a Turkish `ILIK` is `ilik` and not `ılık`.
//
// No stemming, no typo allowed, no words split out of a compound. Those are an
// engine's work, and an engine is handed text folded this way to do them on.
//
// # Matched
//
// [Match] is the one definition of "matches" there is: what a search with no
// engine answers by, what a caller holds an engine's candidates to, and what
// `pdtest`'s engine answers by. A query is matched in a [Mode] --
// [Exact], [Prefix] or [Contains] -- and a match has a [Degree]: the whole
// text, its start, or somewhere inside it.
//
// A query of one letter is matched by prefix only, in every mode but Exact: a
// letter found in the middle of every name is not a search anybody meant. A
// letter is a rune, so `의` is one letter and three bytes. An empty query
// matches nothing.
//
// # The identifier
//
// A row's identifier is compared as 32 hex digits with no dashes ([ID]), and a
// query is compared with one after its dashes and white space are taken out
// ([IDQuery]): a person pastes part of an identifier from a log, as it was
// written there or as they remember it, and `0190-ab12` finds an identifier
// written `…019-0ab12…` as well as one written `…0190ab12…`. A document's
// identifier is its line at [IDField], the number every payday entity keeps
// its key at, and [Line.Match] compares that line so.
//
// Only with a query of at least [MinIDQuery] letters once its dashes and white
// space are out: a shorter one matches no identifier, in every mode and
// whether or not the search named the field. A short run of digits is how a
// person looks for a number -- `0057` of `MOTOR-0057` -- and an identifier's
// digits are not random enough to miss it: see [MinIDQuery].
//
// # The engine
//
// What an engine is handed is a [Doc]: one row, by its type and identifier,
// with the tenant it is in, its version, and a line for each value a search
// can match -- a field's number, the key of a map's entry, and the folded
// text. Fields are numbers so that renaming one leaves an index right.
//
// A write carries a version, a removal too, and an engine never lets an older
// one replace what a newer one wrote: it drops it, which is not an error.
// Two reads of one row can write in the other order from the one they read
// in, and the one that saw the row last is the one that stays.
//
// A [Query] says, for each type it searches ([Kind]), which tenants and which
// rows of it may match, and in which fields. The engine knows nothing of who
// is asking: whoever asks it narrows the query first, and reads every
// candidate back through the ordinary read path after, which is what decides
// what is shown. So an engine that answers a row the caller may not read
// shows it to nobody; one that leaves a row out does hide it.
//
// The zero value of every condition is nothing, never everything. A [Set] is
// every tenant, or every row, only when it says so ([Every]), as
// `frame.Narrow` and `relation.Lister` say it beside a list. A Kind with no
// tenants set, no readable rows set or no fields named matches no row: a
// condition forgotten closes a search rather than opening it.
//
// An engine answers candidates in its own order, at most the limit, and
// whether there were more. It never counts: a count of matches includes rows
// the caller may not read, and says how many there are.
//
// An error is never "no candidates". An engine that cannot answer says so, and
// a search that cannot ask its engine fails, Unavailable; it does not fall
// back to a slower answer, nor to an empty one.
//
// # Keeping an index
//
// A write to the database and a write to an engine cannot be one transaction,
// so a write puts a line on the app's [Queue] in its own, and an [Indexer]
// takes the lines, reads each row they name as it is now ([Rows]), and writes
// its document or its removal. The document is the row's state, not what the
// write changed: lines taken twice, late, or by two loops at once -- a lease
// changing hands -- make the documents the database says.
//
// A call's own writes are written sooner, before it answers, by [Fresh]: the
// same documents of the same rows, which the loop writes again when it takes
// their lines. And an index is made again whole -- a new one filled from the
// rows beside the one that answers, and swapped in at once -- by
// [Indexer.Reindex], which the loop does by itself when the engine has no
// index or one of another shape ([ShapeOf]).
//
// # What an engine may do besides
//
// An engine is two methods. What it can do more, it says by implementing an
// interface of its own beside [Engine], which payday asserts for:
//
//   - [TenantRemover]: every document of a tenant taken out at once.
//   - [Reindexer]: a new index begun beside the one that answers, filled
//     ([Fill]) and swapped in; and what the index that answers was made for.
//   - [Counter]: how many documents of each type the index holds.
//   - [IndexRemover]: every index the deployment made, removed.
//
// Each comes with what an adapter guarantees in its documentation. An engine
// without one is used without it: what needs it is refused with
// [ErrUnsupported], or said in the log, and nothing else changes.
//
// # Versions
//
// What makes that safe is the version each write carries, which is decided so
// that a document made from an older read never replaces one made from a
// newer, whichever reaches the engine last:
//
//   - A put is versioned by the row's own state: its version field,
//     `date_updated`, which every write of the row stamps -- Add, Patch,
//     Apply, a soft Erase, and a write of the app's own through the sink. The
//     same state is the same version wherever it is read, and a later state a
//     later one: a write stamps past the version the row holds, whatever its
//     clock says, so a version never goes back. A clock read when the row is
//     read would not do: two
//     processes' clocks disagree, and of two reads one of an older state can
//     take its time after one of a newer state takes its own.
//   - The removal of a row erased softly is versioned by the row's own state
//     too, which an erased row still has: a microsecond past its version or
//     when it was erased, whichever is later -- and past nothing else. So a
//     put of any state before the erase, landing after it, is dropped; and a
//     row put back after, which stamps its version anew, is put past it,
//     whatever the clock of the process that read it erased said. Versioned
//     by that clock instead, a removal read while the row was being put back,
//     or by a process whose clock runs ahead, would be newer than the put of
//     the row put back, which would never be found again.
//   - The removal of a row that is gone -- erased hard, or removed beneath
//     the servers -- has no state to be versioned by. It is a microsecond
//     past the latest line about it and the time after it was read: past any
//     put of the row, read before it went. Its identifier is never written
//     again, so nothing legitimate follows it.
//   - Of two writes of one version the later is kept. One version is one
//     state, so the same batch written twice, or two loops writing one row,
//     leave what that state says.
//
// What that does not cover, each said here so that it is found:
//
//   - An entity with no version field is versioned by when the row was read,
//     on the clock of the process that read it, and the removal of such a row
//     erased softly past that and its line, as a gone row's is. Two reads in
//     one process are in order. Two in two processes whose clocks are `d`
//     apart -- a lease changing hands -- may leave the older if they were
//     less than `d` apart, a removal included: such a row put back within `d`
//     of its removal may stay removed. The row's next write, read more than
//     `d` later, puts it right, and so does making the index again. A search
//     reads every candidate back, so a stale document finds a row by what it
//     held and shows it as it is.
//   - A row that comes back after its document was removed -- written again
//     beneath the servers and put on the trail with `pd.Record` -- is put at
//     the version it carries. If that is not past the removal -- a row put
//     back with the version it had, or stamped by a writer whose clock is
//     behind the one that erased it -- an engine that still remembers the
//     removal drops it: a row put back is stamped with a new version, as any
//     write is, or it is found again only after its next write. A tenant put
//     back whole is not this case: the line that took its documents out took
//     out what the engine remembered of them ([TenantRemover]).
//   - A write beneath the servers that changes what a search finds and not
//     the row's version -- a migration that rewrites a column -- is a document
//     of the version the one before it had, which the later write replaces;
//     two loops reading either side of it may keep the older.
//
// # Rules for what comes later
//
// Engine gets no more methods. The adapter is a module of its own, which an app
// may hold at another version than payday's, and a method added would break that
// build. A new ability is an interface of its own, as the four above are, which
// the adapter implements beside Engine and payday finds by asserting for it.
// Fields may be added to Doc, Line, Op, Query and Kind.
package search

import (
	"encoding/hex"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/lesomnus/payday/pdid"
)

// Fold is text as it is compared: NFKC, then lower case. See the package
// comment for what that makes one and what it leaves apart.
//
// NFKC rather than NFC, which is what keeps full-width and half-width letters
// one: a Japanese or Korean keyboard types either, and a name is not a
// different name for it. What NFKC also does -- `①` is `1`, `ﬁ` is `fi` -- is
// what a person searching means as well.
func Fold(s string) string { return strings.ToLower(norm.NFKC.String(s)) }

// Mode is how a query is matched.
type Mode int

const (
	// Unspecified, the zero value, is whatever an engine thinks best: words,
	// parts of words, a letter mistyped. [Match], which has no words, reads it
	// as [Contains].
	Unspecified Mode = iota

	// Exact is the whole text and nothing else.
	Exact

	// Prefix is the text's start.
	Prefix

	// Contains is anywhere in the text -- its start too, and only its start
	// for a query of one letter.
	Contains
)

// Degree is how well a text matched a query, better being greater: an equal
// text is a better answer than one that starts with the query, which is a
// better one than one that holds it somewhere inside.
type Degree int

const (
	// Missed is no match.
	Missed Degree = iota

	// Contained is the query inside the text, not at its start.
	Contained

	// Prefixed is the query at the text's start, and not the whole of it.
	Prefixed

	// Equal is the query the whole text.
	Equal
)

func (m Mode) String() string {
	switch m {
	case Unspecified:
		return "unspecified"
	case Exact:
		return "exact"
	case Prefix:
		return "prefix"
	case Contains:
		return "contains"
	}
	return fmt.Sprintf("Mode(%d)", int(m))
}

func (d Degree) String() string {
	switch d {
	case Missed:
		return "missed"
	case Contained:
		return "contained"
	case Prefixed:
		return "prefixed"
	case Equal:
		return "equal"
	}
	return fmt.Sprintf("Degree(%d)", int(d))
}

// Match is how well a folded `text` matches a folded `query` in `mode`. Neither
// is folded here: a text and a query folded once are what an engine is handed
// too, and folding again on every comparison would be a second definition
// waiting to drift from the first.
//
// An empty query matches nothing, and a query of one letter (one rune) only a
// text it starts, in every mode but [Exact]. A Mode that is none of the four
// matches nothing: a value a newer caller sent, read as one of these, could be
// read as a wider one.
func Match(mode Mode, text, query string) Degree {
	switch mode {
	case Unspecified, Exact, Prefix, Contains:
	default:
		return Missed
	}
	switch {
	case query == "":
		return Missed
	case text == query:
		return Equal
	case mode == Exact:
		return Missed
	case strings.HasPrefix(text, query):
		return Prefixed
	case mode == Prefix || utf8.RuneCountInString(query) < 2:
		return Missed
	case strings.Contains(text, query):
		return Contained
	}
	return Missed
}

// IDField is the number of the field a document's identifier line is at: the
// key's, `bytes id = 1`, which every payday entity holds there. A line at it
// holds [ID] of the document's identifier and is compared with [IDQuery] of a
// query.
//
// A number rather than a flag on the line, so that a search narrowed to the
// identifier names it as it names every other field -- by number -- and an
// engine that maps fields to its own names maps this one as the identifier
// because of the number it is at.
const IDField int32 = 1

// ID is an identifier as it is compared: its 32 lower-case hex digits, with
// no dashes.
//
// Without dashes because where the dashes fall is not something a person who
// copied eight digits from a log knows, and an engine splitting text into
// words splits at them: a fragment across a dash would find nothing.
func ID(id pdid.Id) string { return hex.EncodeToString(id[:]) }

// IDQuery is a folded query as it is compared with an [ID]: its dashes and
// white space taken out. Upper-case hex was made lower by [Fold] already.
//
// What is left is matched as any query is, so `0190-ab12` finds an identifier
// that holds `0190ab12` anywhere -- when it is [MinIDQuery] letters or more.
func IDQuery(folded string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || unicode.IsSpace(r) {
			return -1
		}
		return r
	}, folded)
}

// MinIDQuery is the fewest letters (runes) [IDQuery] of a query has for the
// identifier's line to be compared with it at all. A shorter one matches no
// identifier, in every mode -- [Exact] could not anyway, an identifier being
// 32 -- and whether or not a search named [IDField].
//
// Eight, because an identifier's digits are not random. Its first twelve are
// the millisecond it was made, so rows made in one stretch of 65 seconds share
// their first eight digits (17.5 minutes, seven; 4.7 hours, six); the
// thirteenth is always `8`, the version; and the 19th and 20th are the domain,
// the same in every row of a type. A short run of digits does not find a row
// in thousands by chance, as it would among random identifiers -- it finds
// every row made in the same stretch of time, or every row of a type. What a
// person copies from a log to find a row by its identifier is long; what they
// type to find a number, `0057` of `MOTOR-0057`, is short; eight is where the
// two part. Eight digits away from the leading time match a given identifier
// by chance about six times in a thousand million (25 places, 16⁸ values).
//
// Counted after the dashes and white space are out, so `2a10-8abc` is eight
// and ` 0057 - 26 ` is six. Counted in letters and not hex digits: a query
// with a letter that is no hex digit matches no identifier already.
//
// The same rule whether or not the field was named, rather than comparing a
// short query when a caller asked for `id` alone: what a query finds would
// otherwise depend on how it was asked, an engine and the search with none
// could differ by who named what, and a short prefix of a time-ordered
// identifier is no way to name a row anyway. Not a setting, for the first of
// those reasons: an engine holds to the number payday compares by, and two
// numbers are two answers to one query.
const MinIDQuery = 8
