package searchopensearch_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/resource"
	"github.com/lesomnus/payday/search"
)

// What one OpenSearch document cannot hold, and what the adapter does at each
// limit: refuses the row, saying which and why, so that the loop puts it off
// and `search status` counts it, rather than index part of it.

func entries(d search.Doc, n int) search.Doc {
	for i := range n {
		d.Lines = append(d.Lines, search.Line{Field: 7, Key: fmt.Sprintf("k%05d", i), Text: fmt.Sprintf("v%05d", i)})
	}
	return d
}

// TestARowOfMoreMapEntriesThanADocumentHoldsIsRefused: ten thousand entries
// are a document, found by the last of them; one more is refused by the
// adapter, before anything of the call is written, in a sentence that names
// the row and the limit -- and the rows beside it are written once it is not
// among them, as the loop writes them when it tries a refused batch again row
// by row.
func TestARowOfMoreMapEntriesThanADocumentHoldsIsRefused(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	e := made(t, deployment(t, "nest"), "s")
	tn := pdid.New(tenantDomain)

	most := pdid.New(robotDomain)
	x.NoError(e.Write(ctx, []search.Op{search.Put(entries(doc(most, tn, at(1), name("most")), 10_000))}))
	k := robots(7)
	k.Keys = []string{"k09999"}
	cs, _, err := e.Find(ctx, search.Query{Text: "v09999", Mode: search.Exact, Kinds: []search.Kind{k}, Limit: 10})
	x.NoError(err)
	x.Equal([]search.Candidate{{Type: "robot", ID: most}}, cs, "ten thousand entries are one document, the last found")

	tooMany, beside := pdid.New(robotDomain), pdid.New(robotDomain)
	ops := []search.Op{
		search.Put(doc(beside, tn, at(1), name("beside"))),
		search.Put(entries(doc(tooMany, tn, at(1), name("toomany")), 10_001)),
	}
	err = e.Write(ctx, ops)
	x.ErrorContains(err, "robot "+tooMany.String()+" has 10001 map entries")
	x.ErrorContains(err, "index.mapping.nested_objects.limit")
	x.Empty(find(t, e, "beside"), "nothing of the call is written")

	x.NoError(e.Write(ctx, ops[:1]))
	x.Equal([]pdid.Id{beside}, find(t, e, "beside"))
}

// TestATypeOfMoreFieldsThanAnIndexMapsIsRefused: an index maps at most a
// thousand fields (`index.mapping.total_fields.limit`), and each string field
// a row has is five of them -- the words and `.head`, `.gram`, `.prefix`,
// `.plain` -- beside six of every index's own, so a type has room for 198. A
// row with a field past that is refused by the cluster, an error that says so,
// and nothing of it is written; which the loop puts off as a row that fails by
// itself, as it would every row of the type with such a field.
func TestATypeOfMoreFieldsThanAnIndexMapsIsRefused(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	e := made(t, deployment(t, "fields"), "s")
	tn := pdid.New(tenantDomain)
	wide := func(n int) search.Doc {
		d := doc(pdid.New(robotDomain), tn, at(1))
		for f := range n {
			d.Lines = append(d.Lines, search.Line{Field: int32(100 + f), Text: "wide"})
		}
		return d
	}
	x.NoError(e.Write(ctx, []search.Op{search.Put(wide(198))}))
	err := e.Write(ctx, []search.Op{search.Put(wide(199))})
	x.ErrorContains(err, "Limit of total fields [1000]")
	x.ErrorContains(err, "1 of 1 writes refused")
}

// TestAMapKeyLongerThanATermIsRefused: a key is kept whole, to be filtered on,
// and Lucene keeps no term longer than 32,766 bytes; a row with such a key is
// refused by the cluster, an error that says so.
func TestAMapKeyLongerThanATermIsRefused(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	e := made(t, deployment(t, "key"), "s")
	d := doc(pdid.New(robotDomain), pdid.New(tenantDomain), at(1))
	d.Lines = append(d.Lines, search.Line{Field: 7, Key: strings.Repeat("k", 32_767), Text: "v"})
	err := e.Write(ctx, []search.Op{search.Put(d)})
	x.ErrorContains(err, "immense term")
}

// TestATypeOfMoreMapsThanAnIndexNestsIsRefused: every searched map field is a
// nested field of its type's index, `m<n>`, and an index holds at most fifty
// (`index.mapping.nested_fields.limit`) -- reached long before a thousand
// fields: fifty maps and a name are 361. A row with a 51st is refused by the cluster, an
// error that names the limit, and nothing of it is written.
func TestATypeOfMoreMapsThanAnIndexNestsIsRefused(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	e := made(t, deployment(t, "nested"), "s")
	tn := pdid.New(tenantDomain)
	maps := func(n int, text string) search.Doc {
		d := doc(pdid.New(robotDomain), tn, at(1), name(text))
		for f := range n {
			d.Lines = append(d.Lines, search.Line{Field: int32(100 + f), Key: "k", Text: "v"})
		}
		return d
	}
	fifty := maps(50, "fifty")
	x.NoError(e.Write(ctx, []search.Op{search.Put(fifty)}))
	x.Equal([]pdid.Id{fifty.ID}, find(t, e, "fifty"))

	err := e.Write(ctx, []search.Op{search.Put(maps(51, "more"))})
	x.ErrorContains(err, "Limit of nested fields [50]")
	x.ErrorContains(err, "1 of 1 writes refused")
	x.Empty(find(t, e, "more"))
}

// TestAQueryPaydayLetsThroughIsMatchedLiterally: payday refuses a query that
// folds to more than resource.MaxFoldedQuery bytes, before any engine is
// asked, so that a literal query it sends is never one this adapter refuses:
// one of exactly that many bytes, each a UTF-16 unit, is answered in each
// literal mode with every line it matches -- one equal to it, one that begins
// with it, one that holds it -- and a unit more is refused, as only a caller
// that is not payday sends.
func TestAQueryPaydayLetsThroughIsMatchedLiterally(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	e := made(t, deployment(t, "bound"), "s")
	tn := pdid.New(tenantDomain)

	q := strings.Repeat("ab", resource.MaxFoldedQuery/2)
	x.Len(q, resource.MaxFoldedQuery)
	equal, begins, holds := pdid.New(robotDomain), pdid.New(robotDomain), pdid.New(robotDomain)
	x.NoError(e.Write(ctx, []search.Op{
		search.Put(doc(equal, tn, at(1), name(q))),
		search.Put(doc(begins, tn, at(1), name(q+"z"))),
		search.Put(doc(holds, tn, at(1), name("z"+q))),
	}))

	for mode, want := range map[search.Mode][]pdid.Id{
		search.Exact:    {equal},
		search.Prefix:   {equal, begins},
		search.Contains: {equal, begins, holds},
	} {
		cs, _, err := e.Find(ctx, search.Query{Text: q, Mode: mode, Kinds: []search.Kind{robots(5)}, Limit: 10})
		x.NoError(err, "mode %d", mode)
		got := []pdid.Id{}
		for _, c := range cs {
			got = append(got, c.ID)
		}
		// Every row Match matches, and perhaps more, which payday reads back
		// and drops: the line that begins with it is whole as far as `head`
		// keeps, and so equal to it there.
		x.Subset(got, want, "mode %d", mode)
	}

	_, _, err := e.Find(ctx, search.Query{Text: q + "a", Mode: search.Exact, Kinds: []search.Kind{robots(5)}, Limit: 10})
	x.ErrorContains(err, "a query of 1025 UTF-16 units")
}

// TestALimitPastTheResultWindowIsAnswered: a limit of OpenSearch's result
// window (`index.max_result_window`, ten thousand), and one far past it, are
// answered with every row that matches and no more, rather than refused whole
// by the cluster ("Result window is too large") -- the window is what is
// asked for, and counted to one past it.
func TestALimitPastTheResultWindowIsAnswered(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	e, r := recording(t)
	tn := pdid.New(tenantDomain)
	rows := []pdid.Id{pdid.New(robotDomain), pdid.New(robotDomain), pdid.New(robotDomain)}
	for _, id := range rows {
		x.NoError(e.Write(ctx, []search.Op{search.Put(doc(id, tn, at(1), name("windowed")))}))
	}
	r.take()

	for _, limit := range []int{10_000, 10_001, math.MaxInt} {
		cs, more, err := e.Find(ctx, search.Query{Text: "windowed", Kinds: []search.Kind{robots()}, Limit: limit})
		x.NoError(err, "limit %d", limit)
		x.False(more, "limit %d", limit)
		x.Len(cs, len(rows), "limit %d", limit)

		reqs := r.take()
		x.Len(reqs, 1)
		var body struct {
			Size           int `json:"size"`
			TrackTotalHits int `json:"track_total_hits"`
		}
		x.NoError(json.Unmarshal(reqs[0].Body, &body))
		x.Equal(10_000, body.Size, "limit %d", limit)
		x.Equal(10_001, body.TrackTotalHits, "limit %d", limit)
	}
}

// TestAWindowOfMatchesSaysWhetherThereWereMore: with a window of ten -- an
// index made with a window that short, and an engine asking no more of it --
// ten rows matching a limit of ten or more are answered whole and no more
// said; an eleventh is said, and the ten are the first ten. A limit below the
// window is the limit and one, as always.
func TestAWindowOfMatchesSaysWhetherThereWereMore(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	e := deployment(t, "window")
	e.Window(10)
	made(t, e, "s")
	tn := pdid.New(tenantDomain)
	rows := []pdid.Id{}
	put := func() {
		id := pdid.New(robotDomain)
		rows = append(rows, id)
		x.NoError(e.Write(ctx, []search.Op{search.Put(doc(id, tn, at(1), name("windowed")))}))
	}
	findIt := func(limit int) ([]pdid.Id, bool) {
		cs, more, err := e.Find(ctx, search.Query{Text: "windowed", Kinds: []search.Kind{robots()}, Limit: limit})
		x.NoError(err, "limit %d", limit)
		out := []pdid.Id{}
		for _, c := range cs {
			out = append(out, c.ID)
		}
		return out, more
	}
	for range 10 {
		put()
	}
	slices.SortFunc(rows, func(a, b pdid.Id) int { return strings.Compare(search.ID(a), search.ID(b)) })
	for _, limit := range []int{10, 11, 1000} {
		got, more := findIt(limit)
		x.Equal(rows, got, "limit %d", limit)
		x.False(more, "limit %d", limit)
	}

	put()
	slices.SortFunc(rows, func(a, b pdid.Id) int { return strings.Compare(search.ID(a), search.ID(b)) })
	for _, limit := range []int{10, 11, 1000} {
		got, more := findIt(limit)
		x.Equal(rows[:10], got, "limit %d", limit)
		x.True(more, "limit %d", limit)
	}
	got, more := findIt(5)
	x.Equal(rows[:5], got)
	x.True(more)
}

// TestAnIndexWhoseWindowWasLoweredRefusesASearchPastIt: an index whose
// window is shorter than OpenSearch's default -- an operator's setting, which
// this adapter does not read -- refuses a search past it, and the search is
// the cluster's error, not an answer cut short: a 400 whose outer type is
// `search_phase_execution_exception`, "all shards failed" -- "Result window
// is too large" is its cause, deeper in the answer than the adapter reads.
func TestAnIndexWhoseWindowWasLoweredRefusesASearchPastIt(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	e := deployment(t, "lowered")
	e.IndexWindow(10)
	made(t, e, "s")
	x.NoError(e.Write(ctx, []search.Op{search.Put(doc(pdid.New(robotDomain), pdid.New(tenantDomain), at(1), name("windowed")))}))

	cs, _, err := e.Find(ctx, search.Query{Text: "windowed", Kinds: []search.Kind{robots()}, Limit: 9})
	x.NoError(err)
	x.Len(cs, 1)
	_, _, err = e.Find(ctx, search.Query{Text: "windowed", Kinds: []search.Kind{robots()}, Limit: 10})
	x.ErrorContains(err, "400 search_phase_execution_exception")
	x.False(errors.Is(err, search.ErrNoIndex))
}
