package searchopensearch_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/pdid"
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
