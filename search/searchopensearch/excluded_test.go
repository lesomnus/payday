package searchopensearch_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/search"
	"github.com/lesomnus/payday/search/searchopensearch"
)

// What a caller is answered says nothing of the documents its query excludes:
// another tenant's, rows it may not read, rows removed. The conditions are
// filters, and the order is made of constant scores (see Find), so what is
// left to hold is OpenSearch's own: a query that expands a word into the
// terms near it -- a letter wrong, a prefix -- expands it over the terms of
// the whole index, and one that keeps only some of them keeps the ones the
// whole index has most of.

// near is every word one edit -- a letter put in, taken out or changed --
// from `w`, of the letters of `alphabet`, but `w` and `skip`.
func near(w, skip, alphabet string) []string {
	rs := []rune(w)
	seen := map[string]bool{w: true, skip: true}
	out := []string{}
	add := func(v []rune) {
		s := string(v)
		if !seen[s] && s != "" {
			seen[s] = true
			out = append(out, s)
		}
	}
	for i := 0; i <= len(rs); i++ {
		for _, c := range alphabet {
			add(slices.Concat(rs[:i], []rune{c}, rs[i:]))
			if i < len(rs) {
				add(slices.Concat(rs[:i], []rune{c}, rs[i+1:]))
			}
		}
		if i < len(rs) {
			add(slices.Concat(rs[:i], rs[i+1:]))
		}
	}
	return out
}

const (
	latin  = "0123456789abcdefghijklmnopqrstuvwxyz"
	hangul = "가나다라마바사아자차카타파하서버의자회실민수김주"
)

// TestATypoFindsTheSameWhateverOtherTenantsWrote: a row of one tenant found
// by a letter wrong is found so still once another tenant has written every
// word a letter from the query. OpenSearch keeps fifty of the terms a fuzzy
// word expands to by default, chosen across the index; another tenant's
// fifty-odd words one letter from `abcd` were all it kept, and the caller's
// `abce` was not found.
func TestATypoFindsTheSameWhateverOtherTenantsWrote(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	e := made(t, deployment(t, "fz"), "s")
	mine, theirs := pdid.New(tenantDomain), pdid.New(tenantDomain)
	row := pdid.New(robotDomain)
	x.NoError(e.Write(ctx, []search.Op{search.Put(doc(row, mine, at(1), name("abce")))}))
	kind := search.Kind{Type: "robot", Tenants: search.Only(mine), Readable: search.Every(), Fields: []int32{5}}
	q := search.Query{Text: "abcd", Kinds: []search.Kind{kind}, Limit: 10}
	before, _, err := e.Find(ctx, q)
	x.NoError(err)
	x.Equal([]search.Candidate{{Type: "robot", ID: row}}, before, "the caller's row is found by a letter wrong")

	words := near("abcd", "abce", latin)
	ops := []search.Op{}
	for part := range slices.Chunk(words, 20) {
		ops = append(ops, search.Put(doc(pdid.New(robotDomain), theirs, at(1), name(strings.Join(part, " ")))))
	}
	x.NoError(e.Write(ctx, ops))
	after, _, err := e.Find(ctx, q)
	x.NoError(err)
	x.Equal(before, after, "%d words of another tenant one letter from %q", len(words), q.Text)
}

// TestATypoOfTenThousandNearTermsIsAnAnswer: every term near a word is taken
// rather than fifty, and ten thousand of them two letters from a word of
// seven -- another tenant's -- are an answer, the caller's row in it, and not
// an error: a rewrite to every term is a filter over their documents, not a
// clause each, which `indices.query.bool.max_clause_count` would refuse.
func TestATypoOfTenThousandNearTermsIsAnAnswer(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	e := made(t, deployment(t, "fz"), "s")
	mine, theirs := pdid.New(tenantDomain), pdid.New(tenantDomain)
	row := pdid.New(robotDomain)
	x.NoError(e.Write(ctx, []search.Op{search.Put(doc(row, mine, at(1), name("abxdefh")))}))

	seen := map[string]bool{"abcdefg": true, "abxdefh": true}
	words := []string{}
	for _, w := range near("abcdefg", "", latin) {
		for _, v := range near(w, "", latin) {
			if len(words) < 10_000 && !seen[v] {
				seen[v] = true
				words = append(words, v)
			}
		}
	}
	x.Len(words, 10_000)
	ops := []search.Op{}
	for part := range slices.Chunk(words, 100) {
		ops = append(ops, search.Put(doc(pdid.New(robotDomain), theirs, at(1), name(strings.Join(part, " ")))))
	}
	for part := range slices.Chunk(ops, 50) {
		x.NoError(e.Write(ctx, part))
	}

	kind := search.Kind{Type: "robot", Tenants: search.Only(mine), Readable: search.Every(), Fields: []int32{5}}
	start := time.Now()
	cs, _, err := e.Find(ctx, search.Query{Text: "abcdefg", Kinds: []search.Kind{kind}, Limit: 10})
	x.NoError(err)
	t.Logf("a word two letters from ten thousand terms is answered in %s", time.Since(start))
	x.Equal([]search.Candidate{{Type: "robot", ID: row}}, cs)

	every := kind
	every.Tenants = search.Every()
	cs, more, err := e.Find(ctx, search.Query{Text: "abcdefg", Kinds: []search.Kind{every}, Limit: 200})
	x.NoError(err)
	x.False(more)
	x.Len(cs, 1+len(ops), "and every row of every tenant holding a term near it is found as well")
}

// TestTheAnswerIsTheSameWhateverTheConditionsExclude: two deployments that
// hold the same rows of a caller's, one of them beside hundreds of terms near
// each word asked for -- in another tenant's rows, in rows of the caller's
// tenant it may not read, in rows removed, in another type -- answer every
// query in every mode with the same candidates, in the same order, and say
// the same of whether there were more.
func TestTheAnswerIsTheSameWhateverTheConditionsExclude(t *testing.T) {
	theAnswerIsTheSame(t)
}

// TestTheAnswerIsTheSameWhateverTheConditionsExcludeFindingByEveryWord: the
// same, with [searchopensearch.Config.EveryWord] set.
func TestTheAnswerIsTheSameWhateverTheConditionsExcludeFindingByEveryWord(t *testing.T) {
	theAnswerIsTheSame(t, findingByEveryWord)
}

// TestTheAnswerIsTheSameWhateverTheConditionsExcludeRefreshingAtOnce: the
// same, with [searchopensearch.Config.ForceRefresh] set.
func TestTheAnswerIsTheSameWhateverTheConditionsExcludeRefreshingAtOnce(t *testing.T) {
	theAnswerIsTheSame(t, refreshingAtOnce)
}

func theAnswerIsTheSame(t *testing.T, opts ...func(*searchopensearch.Config)) {
	x := require.New(t)
	ctx := t.Context()
	alone := made(t, deployment(t, "alone", opts...), "s")
	crowded := made(t, deployment(t, "crowded", opts...), "s")
	mine, theirs := pdid.New(tenantDomain), pdid.New(tenantDomain)
	r := rand.New(rand.NewPCG(380, 1))

	words := []string{"pump", "pumpkin", "squash", "garden", "gardener", "robotarm", "widget", "서버", "의자", "회의실", "민수"}
	pick := func() string { return words[r.IntN(len(words))] }

	// The caller's rows, in both: names of a word or two, some a letter
	// off, long text, labels under two keys.
	ops := []search.Op{}
	readable := []pdid.Id{}
	for i := range 40 {
		id := pdid.New(robotDomain)
		readable = append(readable, id)
		n := pick()
		if i%3 == 0 {
			n += " " + pick()
		}
		if i%5 == 0 {
			alt := latin
			if strings.ContainsAny(n, hangul) {
				alt = hangul
			}
			n = near(n, "", alt)[r.IntN(20)]
		}
		d := doc(id, mine, at(1), name(n), desc("a "+pick()+" for the "+pick()))
		d.Lines = append(d.Lines, search.Line{Field: 7, Key: fmt.Sprintf("k%d", i%2), Text: search.Fold(pick())})
		ops = append(ops, search.Put(d))
	}
	x.NoError(alone.Write(ctx, ops))
	x.NoError(crowded.Write(ctx, ops))

	// What is asked: each word, a letter off, its start, a piece of it, and
	// two words.
	queries := []string{}
	for _, w := range words {
		rs := []rune(w)
		alt := latin
		if strings.ContainsAny(w, hangul) {
			alt = hangul
		}
		ns := near(w, "", alt)
		queries = append(queries, w, ns[r.IntN(len(ns))], ns[r.IntN(len(ns))], string(rs[:min(len(rs), 2)]))
		if len(rs) > 3 {
			queries = append(queries, string(rs[:3]), string(rs[1:len(rs)-1]))
		}
	}
	for range 6 {
		queries = append(queries, pick()+" "+pick())
	}

	// What only the crowded one holds, every document of it one the
	// conditions exclude: for each word asked, the words a letter from it
	// and words that begin with it.
	excluded := []string{}
	for _, q := range queries {
		if strings.Contains(q, " ") {
			continue
		}
		alt := latin
		if strings.ContainsAny(q, hangul) {
			alt = hangul
		}
		excluded = append(excluded, near(q, "", alt)...)
		for i, c := range alt {
			excluded = append(excluded, q+string(c), q+string(c)+string([]rune(alt)[(i*7)%len([]rune(alt))]))
		}
	}
	t.Logf("%d queries; %d excluded words beside them", len(queries), len(excluded))
	others := []search.Op{}
	removed := []search.Op{}
	for part := range slices.Chunk(excluded, 60) {
		text := strings.Join(part, " ")
		label := search.Line{Field: 7, Key: "k1", Text: search.Fold(text)}
		theirsDoc := doc(pdid.New(robotDomain), theirs, at(1), name(text), desc(text))
		theirsDoc.Lines = append(theirsDoc.Lines, label)
		unreadable := doc(pdid.New(robotDomain), mine, at(1), name(text), alias(text))
		unreadable.Lines = append(unreadable.Lines, label)
		gone := doc(pdid.New(robotDomain), mine, at(1), name(text))
		machine := doc(pdid.New(robotDomain), mine, at(1), name(text))
		machine.Type = "machine"
		others = append(others, search.Put(theirsDoc), search.Put(unreadable), search.Put(gone), search.Put(machine))
		removed = append(removed, search.Remove("robot", gone.ID, at(2)))
	}
	for part := range slices.Chunk(others, 200) {
		x.NoError(crowded.Write(ctx, part))
	}
	for part := range slices.Chunk(removed, 200) {
		x.NoError(crowded.Write(ctx, part))
	}

	all := search.Kind{Type: "robot", Tenants: search.Only(mine), Readable: search.Only(readable...), Fields: []int32{search.IDField, 4, 5, 6, 7}}
	keyed := search.Kind{Type: "robot", Tenants: search.Only(mine), Readable: search.Only(readable...), Fields: []int32{7}, Keys: []string{"k1"}}
	answered, compared := 0, 0
	for _, q := range queries {
		for _, mode := range []search.Mode{search.Unspecified, search.Exact, search.Prefix, search.Contains} {
			for _, kinds := range [][]search.Kind{{all}, {keyed, all}} {
				for _, limit := range []int{3, 50} {
					query := search.Query{Text: search.Fold(q), Mode: mode, Kinds: kinds, Limit: limit}
					a, aMore, err := alone.Find(ctx, query)
					x.NoError(err)
					b, bMore, err := crowded.Find(ctx, query)
					x.NoError(err)
					x.Equal(a, b, "%s %q, %d kinds, limit %d", mode, q, len(kinds), limit)
					x.Equal(aMore, bMore, "%s %q, %d kinds, limit %d", mode, q, len(kinds), limit)
					compared++
					if len(a) > 0 {
						answered++
					}
				}
			}
		}
	}
	t.Logf("%d answers compared, %d of them not empty", compared, answered)
	x.Greater(answered, compared/4, "what was compared was mostly answers, not nothing against nothing")
}
