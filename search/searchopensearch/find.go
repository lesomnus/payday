package searchopensearch

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/lesomnus/payday/search"
)

// Find answers what `q` may match, from the generation that answers and never
// from one being filled: one search of `P-_answering`, which only that
// generation's indexes carry, and [search.ErrNoIndex] when no index carries it.
//
// # Every condition is a filter
//
// Each kind is a clause of its own -- its type, its tenants (`terms`), its
// readable rows (`ids`), and a text query over the fields it names alone --
// and a document is answered when one clause holds it. The tenants and the
// rows are filters and are never scored; a Set that lets every identifier
// through is no filter, and one that lets none through leaves its kind out, as
// do no fields named. Keys narrow a map's entries inside a nested query, so a
// key and the value it holds are one entry's. Tombstones are filtered out.
//
// What is answered is identifiers alone (`_source: false`), the limit and one
// more to say whether there were more, nothing counted (`track_total_hits:
// false`), and one hit of a row however many kinds hold it (`collapse`). A
// limit past what the cluster answers one search -- [resultWindow] -- is
// answered as far as that, and counts to say whether there were more.
//
// # The order
//
// Every way a text can match is a constant score -- a tier, and within it the
// field's weight -- and a document scores its best. Within one score, the
// order of identifiers. Nothing in the score is a term's statistics: BM25's
// are counted across the whole index, every tenant's documents in it, so a
// score that used them would let the order of a caller's own results say
// something of documents the caller cannot read. What is lost is "a rarer
// word counts for more" -- `GPU 서버` ranks a match of both words over either,
// but not `GPU서버` over `웹서버` because `GPU` is rarer -- and that is the
// trade: an order that is the same whoever else is in the index.
//
// The tiers, best first: the whole value equal; every word; the value begun
// with what was typed; a word begun with it; some of the words, unless
// [Config.EveryWord] leaves them out; every word with a letter wrong; a
// fragment of the value. The weights, by the header's places: `alias` and
// `name` (4, 5) most, a field of the app's own next, and `desc` and `labels`
// (6, 7) least -- and `desc`, long text, is matched by its
// words alone, not by fragments, prefixes or a letter wrong. The identifier is
// matched as [search.Line.Match] matches it, after [search.IDQuery], and not at
// all by a query of fewer than [search.MinIDQuery] letters. Not
// configurable: what an app would tune is the order, which reads every
// candidate back and could order them itself.
//
// # Exact, Prefix and Contains
//
// A literal mode answers every row whose line [search.Match] matches, and may
// answer more, which payday reads back and drops. A line is indexed whole (its
// first 1024 UTF-16 units: `head`) for Exact and Prefix, and as every pair of
// adjacent letters (`gram`) for Contains, which a phrase of the query's pairs
// finds wherever the query is in the line. A query of one letter is matched
// by prefix only, as Match matches it. Nothing in a query is syntax: `%`,
// `_`, `*`, `?`, quotes, backslashes and dashes are letters like any other.
func (e *Engine) Find(ctx context.Context, q search.Query) ([]search.Candidate, bool, error) {
	if q.Limit < 0 {
		return nil, false, fmt.Errorf("searchopensearch: a limit of %d", q.Limit)
	}
	body, err := e.query(q)
	if err != nil {
		return nil, false, err
	}

	var v struct {
		Hits struct {
			// Counted only past the window, and then to the window and
			// one: `value` stops there.
			Total *struct {
				Value int `json:"value"`
			} `json:"total"`
			Hits []struct {
				Index string `json:"_index"`
				Id    string `json:"_id"`
			} `json:"hits"`
		} `json:"hits"`
	}
	if err := e.c.call(ctx, "POST", "/"+url.PathEscape(e.answering())+"/_search", body, &v); err != nil {
		if isStatus(err, 404) && isType(err, "index_not_found_exception") {
			return nil, false, fmt.Errorf("%w: %w", search.ErrNoIndex, err)
		}
		return nil, false, err
	}

	head := e.prefix + "-"
	out := make([]search.Candidate, 0, len(v.Hits.Hits))
	for _, h := range v.Hits.Hits {
		rest, _ := strings.CutPrefix(h.Index, head)
		typ, _, ok := cutLast(rest, "-")
		id, ok2 := idOf(h.Id)
		if !ok || !ok2 {
			return nil, false, fmt.Errorf("searchopensearch: answered %s of %s, which this adapter does not write", h.Id, h.Index)
		}
		out = append(out, search.Candidate{Type: typ, ID: id})
	}
	if q.Limit >= e.window {
		// Asked for the window and counted to one past it (see query):
		// what came is every candidate the cluster answers, and there were
		// more when more than the window matched. The count is of
		// documents before `collapse` makes them one a row, which differ
		// only for a row with a document in two types' indexes.
		t := v.Hits.Total
		if t == nil {
			return nil, false, errors.New("searchopensearch: a search past the result window was answered with no count")
		}
		return out, t.Value > e.window, nil
	}
	more := len(out) > q.Limit
	if more {
		out = out[:q.Limit]
	}
	return out, more, nil
}

// resultWindow is the most hits one search of this adapter's indexes may
// reach: `from + size`, from always 0 here, may be no more than the index's
// `index.max_result_window`, which index.json leaves at OpenSearch's default.
// A search past it is refused whole -- "Result window is too large" -- so a
// limit of it or more is asked for this many, counted to one past it, and
// answered with what came: at most this many candidates, and `more` when more
// than this many matched. A caller that wants them all reads them some other
// way; payday's own searches read a thousand at most
// (`resource.DefaultCandidates`).
//
// An index whose window an operator lowered is not this adapter's to see:
// a search past that window is the cluster's error, answered as it is --
// `400 search_phase_execution_exception: all shards failed`, its cause "Result
// window is too large" -- and the search Unavailable. Reading the setting
// back to ask within it would be a request more for every search, for a
// setting the indexes this adapter makes do not have.
const resultWindow = 10_000

// query is the body of the search [Engine.Find] sends.
func (e *Engine) query(q search.Query) (map[string]any, error) {
	clauses := []any{}
	for _, k := range q.Kinds {
		c, err := e.clause(k, q)
		if err != nil {
			return nil, err
		}
		if c != nil {
			clauses = append(clauses, c)
		}
	}

	var query any = map[string]any{"match_none": map[string]any{}}
	if len(clauses) > 0 {
		query = map[string]any{"bool": map[string]any{
			"must_not":             []any{removed()},
			"should":               clauses,
			"minimum_should_match": 1,
		}}
	}
	// The limit and one more, to say whether there were more; or, at the
	// window, the window and a count to one past it, which says the same.
	// Neither `collapse` nor the sort brings the bound nearer: the window
	// bounds `size`, which with collapse is rows answered, and the sort is
	// of a score and a keyword every document has.
	var size int
	var total any = false
	if q.Limit >= e.window {
		size, total = e.window, e.window+1
	} else {
		size = q.Limit + 1
	}
	return map[string]any{
		"size":             size,
		"_source":          false,
		"track_total_hits": total,
		"query":            query,
		"collapse":         map[string]any{"field": "k"},
		"sort":             []any{map[string]any{"_score": "desc"}, map[string]any{"k": "asc"}},
	}, nil
}

// clause is the query of one kind, or nil when it lets nothing through.
func (e *Engine) clause(k search.Kind, q search.Query) (map[string]any, error) {
	if !typeName.MatchString(k.Type) || len(k.Fields) == 0 {
		return nil, nil
	}
	filter := []any{term("type", k.Type)}
	if !k.Tenants.All {
		if len(k.Tenants.IDs) == 0 {
			return nil, nil
		}
		vs := make([]string, len(k.Tenants.IDs))
		for i, v := range k.Tenants.IDs {
			vs[i] = search.ID(v)
		}
		filter = append(filter, map[string]any{"terms": map[string]any{"tenant": vs}})
	}
	if !k.Readable.All {
		if len(k.Readable.IDs) == 0 {
			return nil, nil
		}
		vs := make([]string, len(k.Readable.IDs))
		for i, v := range k.Readable.IDs {
			vs[i] = search.ID(v)
		}
		filter = append(filter, map[string]any{"ids": map[string]any{"values": vs}})
	}

	text := []any{}
	seen := map[int32]bool{}
	for _, f := range k.Fields {
		if seen[f] || f <= 0 {
			continue
		}
		seen[f] = true
		vs, err := e.fieldQueries(f, k.Keys, q)
		if err != nil {
			return nil, err
		}
		text = append(text, vs...)
	}
	if len(text) == 0 {
		return nil, nil
	}
	return map[string]any{"bool": map[string]any{
		"filter": filter,
		"must":   []any{map[string]any{"dis_max": map[string]any{"queries": text, "tie_breaker": 0}}},
	}}, nil
}

// The tiers of [Engine.Find], better being greater. A literal mode uses the
// three [search.Degree] has: Equal, Begun and Fragment.
const (
	tierFragment = 1 + iota
	tierTypo
	// tierSomeWords is a value holding some of the words of what was typed,
	// any one of them: a `match` with OpenSearch's default `or`. nori makes
	// pieces of one typed word -- `개발팀` is `개발` and `팀`, `kb-1` is `kb`
	// and `1` -- so this finds a row by one piece, which a ranked handful
	// can afford, last, and a list cannot; [Config.EveryWord] leaves it out.
	tierSomeWords
	tierWordBegun
	tierBegun
	tierEveryWord
	tierEqual
)

// weight is a field's, by its place in the header.
func weight(f int32) int {
	switch f {
	case 4, 5:
		return 3
	case 6, 7:
		return 1
	}
	return 2
}

// longText is the field the header keeps long text at, `desc`, which is
// matched by its words alone in the unspecified mode.
const longText int32 = 6

// headUnits is how many UTF-16 units of a line `head` keeps; see index.json.
const headUnits = 1024

// fieldQueries is how the text of `q` matches field `f`: a constant score for
// each tier, of the field's string and of its map's entries under `keys`.
func (e *Engine) fieldQueries(f int32, keys []string, q search.Query) ([]any, error) {
	w := weight(f)
	if f == search.IDField {
		// No clause at all for a query too short to be compared with an
		// identifier, as [search.Line.Match] compares none: a kind that
		// names only the identifier is then left out of the query
		// ([clause]), and a query left with no kind is `match_none`. What
		// stood in its place and matched every document would be the
		// opposite of the rule; FindComparesNoIdentifierWithAShortQuery
		// asks the cluster which it is. The index is as it was; only what
		// is asked of it changed.
		idq := search.IDQuery(q.Text)
		if utf8.RuneCountInString(idq) < search.MinIDQuery {
			return nil, nil
		}
		return literal("id", "id", "id.gram", idq, q.Mode, w)
	}

	str, err := e.textQueries(stringField(f), f, q, w)
	if err != nil || len(str) == 0 {
		return str, err
	}

	// A field's entries if it is a map, which an index that has seen none
	// does not know the path of: `ignore_unmapped`, so that a field that is
	// a string in this type asks nothing of a path that is not there.
	path := mapField(f)
	inner, err := e.textQueries(path+".t", f, q, w)
	if err != nil {
		return nil, err
	}
	b := map[string]any{"must": []any{map[string]any{"dis_max": map[string]any{"queries": inner, "tie_breaker": 0}}}}
	if len(keys) > 0 {
		b["filter"] = []any{map[string]any{"terms": map[string]any{path + ".k": keys}}}
	}
	return append(str, map[string]any{"nested": map[string]any{
		"path":            path,
		"query":           map[string]any{"bool": b},
		"score_mode":      "max",
		"ignore_unmapped": true,
	}}), nil
}

// textQueries is the tiers of a text field `name`, field `f` of an entity.
//
// # What documents a query excludes can change
//
// Nothing of what is answered, clause by clause. A clause is held to it when
// what it matches, or the score it gives, could depend on a document its
// kind's filters leave out -- another tenant's, a row the caller may not read,
// a tombstone, another type's -- which is what OpenSearch does wherever it
// expands one word into the terms the index holds and keeps some of them:
//
//	clause                         query                               depends on excluded documents?
//	type, tenants, rows, keys      term, terms, ids (filters)          no: exact terms, unscored
//	tombstones out                 must_not term removed               no
//	whole value (Equal)            term on .head                       no: one term
//	every word, some words         match on f<n> (and / or; some       no: a term per word, nothing expanded
//	                               words not with EveryWord)
//	begun (Begun, Prefix)          prefix on .head                     no: every term with the prefix, as one
//	                                                                   constant-score filter (the default
//	                                                                   rewrite; a prefix query has no
//	                                                                   max_expansions)
//	a word begun                   match on .prefix, keyword search    no: one term of the edge n-grams
//	a letter wrong                 match on .plain, fuzziness AUTO     no, with fuzzy_rewrite constant_score;
//	                                                                   YES by default, which kept 50 of
//	                                                                   the terms nearest the word, of the
//	                                                                   whole index's (max_expansions)
//	a fragment (Contains)          match_phrase of pairs on .gram      no: terms and their positions
//	the identifier                 term, prefix on id; phrase on       no, as the above
//	                               id.gram
//	a map's entries                nested, score_mode max,             no: a document's own entries; no
//	                               ignore_unmapped                     inner hits asked
//	a kind's tiers                 dis_max, tie_breaker 0, of          no: the best tier's boost; constant
//	                               constant_score                      scores, so no similarity and no term
//	                                                                   statistics in _score
//	kinds                          bool should, minimum 1              no: the sum of the caller's own
//	                                                                   kinds that hold a document
//	one hit per row, the order     collapse on k; sort _score, k       no: a document's own score and key
//	more, past the window          track_total_hits to the window      no: the documents the query matches,
//	                               and one                             every filter applied
//
// Expanded to every term rather than fifty, a letter wrong costs more: the
// field's terms are walked with an automaton of the word -- an excluded
// document's terms among them, which costs time and changes no answer -- and
// the documents of every term matched are a filter. Not a clause each:
// `indices.query.bool.max_clause_count` counts the query as it was built --
// kinds, fields, tiers, words -- and ten thousand terms two letters from a
// word are an answer in some tens of milliseconds, not an error another
// tenant's words could cause (TestATypoOfTenThousandNearTermsIsAnAnswer). AUTO
// allows no letter wrong in a word of one or two letters, one in three to
// five, two beyond; and a query is at most `resource.MaxQuery`, 256 bytes,
// as payday sends it, which is what bounds the words of one query. What the
// whole index still changes is how long a search takes, which says nothing a
// caller can tell from its own answer.
//
// `terms` takes at most `index.max_terms_count` values (65,536): a kind of
// more tenants than that is refused, which is the caller's own query and not
// anybody's documents. Not used, because each would expand over the whole
// index and keep some: `match_phrase_prefix` and `match_bool_prefix`
// (`max_expansions`), `fuzzy` and `wildcard` with a top-terms rewrite, and
// anything scored by similarity. Held, every mode at once, by
// TestTheAnswerIsTheSameWhateverTheConditionsExclude.
func (e *Engine) textQueries(name string, f int32, q search.Query, w int) ([]any, error) {
	if q.Mode != search.Unspecified {
		return literal(name, name+".head", name+".gram", q.Text, q.Mode, w)
	}
	if q.Text == "" {
		return nil, nil
	}

	out := []any{}
	if utf16Len(q.Text) <= headUnits {
		out = append(out, scored(tierEqual, w, term(name+".head", q.Text)))
	}
	out = append(out, scored(tierEveryWord, w, match(name, q.Text, map[string]any{"operator": "and"})))
	if !e.everyWord {
		out = append(out, scored(tierSomeWords, w, match(name, q.Text, nil)))
	}
	if f == longText {
		return out, nil
	}
	if utf16Len(q.Text) <= headUnits {
		out = append(out, scored(tierBegun, w, prefix(name+".head", q.Text)))
	}
	out = append(out,
		scored(tierWordBegun, w, match(name+".prefix", q.Text, nil)),
		// Every term a letter or two from each word, and not the fifty
		// OpenSearch would keep by default -- chosen from the terms of the
		// whole index, every tenant's: see above.
		scored(tierTypo, w, match(name+".plain", q.Text, map[string]any{"operator": "and", "fuzziness": "AUTO", "fuzzy_rewrite": "constant_score"})),
	)
	if utf8.RuneCountInString(q.Text) >= 2 {
		out = append(out, scored(tierFragment, w, phrase(name+".gram", q.Text)))
	}
	return out, nil
}

// literal is the tiers of `mode` -- or of Contains, which [search.Match] reads
// Unspecified as -- of a field whose whole value is at `whole` and whose pairs
// of letters are at `gram`.
//
// The whole value is the first [headUnits] of it: a line that starts with a
// query that long has it there, and one equal to it is no longer. A longer
// query than that cannot be matched so, and is refused rather than answered
// with what may leave a match out. payday never sends one: it refuses a query
// that folds to more than 1024 bytes (`resource.MaxFoldedQuery`) before an
// engine is asked, and a UTF-16 unit is at least one byte of UTF-8. The bound
// on what was sent (`resource.MaxQuery`, 256 bytes) is not enough alone: NFKC
// makes some letters many, U+FDFA eighteen. So only a caller of the engine
// that is not payday meets the refusal. Answering such a query by its pairs of
// letters alone (`gram`, which holds the whole line) would find every line
// that holds it and so every one that equals or begins with it, at the cost
// of a phrase of a thousand terms for a query nobody makes -- left undone.
func literal(field, whole, gram, text string, mode search.Mode, w int) ([]any, error) {
	if text == "" {
		return nil, nil
	}
	if field != "id" && utf16Len(text) > headUnits {
		return nil, fmt.Errorf("searchopensearch: a query of %d UTF-16 units, longer than the %d a line is matched literally by", utf16Len(text), headUnits)
	}
	out := []any{scored(tierEqual, w, term(whole, text))}
	switch mode {
	case search.Exact:
		return out, nil
	case search.Prefix:
		return append(out, scored(tierBegun, w, prefix(whole, text))), nil
	case search.Contains, search.Unspecified:
		out = append(out, scored(tierBegun, w, prefix(whole, text)))
		if utf8.RuneCountInString(text) >= 2 {
			out = append(out, scored(tierFragment, w, phrase(gram, text)))
		}
		return out, nil
	}
	// A mode this build does not know matches nothing, as [search.Match]
	// says: read as one it knows, it could be read as a wider one.
	return nil, nil
}

func scored(tier, w int, q any) any {
	return map[string]any{"constant_score": map[string]any{"filter": q, "boost": tier*10 + w}}
}

func term(field, v string) any {
	return map[string]any{"term": map[string]any{field: map[string]any{"value": v}}}
}

func prefix(field, v string) any {
	return map[string]any{"prefix": map[string]any{field: map[string]any{"value": v}}}
}

func phrase(field, v string) any {
	return map[string]any{"match_phrase": map[string]any{field: map[string]any{"query": v}}}
}

func match(field, v string, opts map[string]any) any {
	m := map[string]any{"query": v}
	for k, x := range opts {
		m[k] = x
	}
	return map[string]any{"match": map[string]any{field: m}}
}

// removed is what a tombstone is.
func removed() any { return term("removed", "true") }

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// Analyze is the words the analyzer `analyzer` makes of `text`, as the
// generation that answers has it: how an operator sees why something is or is
// not found. `ko` is what a field's text is kept as, `ko_search` what a search
// of it asks; `prefix`, `gram` and `head` are the others index.json defines,
// and `standard` the one a letter wrong is looked for with. [search.ErrNoIndex]
// with no generation.
func (e *Engine) Analyze(ctx context.Context, analyzer, text string) ([]string, error) {
	s, err := e.list(ctx)
	if err != nil {
		return nil, err
	}
	a := s.answer()
	if a == nil {
		return nil, search.ErrNoIndex
	}
	var v struct {
		Tokens []struct {
			Token string `json:"token"`
		} `json:"tokens"`
	}
	in := map[string]string{"analyzer": analyzer, "text": text}
	if err := e.c.call(ctx, "POST", "/"+url.PathEscape(e.marker(a.gen))+"/_analyze", in, &v); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(v.Tokens))
	for _, t := range v.Tokens {
		out = append(out, t.Token)
	}
	return out, nil
}
