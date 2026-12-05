// Package searchcontract is what `search` asks of an engine, as tests any
// engine can be put through: one test for each thing the contract on
// [search.Engine] and on the abilities beside it says an adapter guarantees,
// named for it.
//
// `pdtest`'s engine is the contract stated as code, and an adapter is the
// contract kept by something else; the two are run through the same tests
// (`internal/searchindex` runs the fake, an adapter's module runs itself), so
// that where they disagree one of them is wrong and a test says which. A
// behaviour the fake models and no test here holds an adapter to is a
// behaviour the two may differ in unseen.
//
// A package with no tests of its own, and not `pdtest`, because an adapter's
// module imports it from its tests: what this imports is in that module's
// `go.sum`, and `pdtest` would bring payday's database drivers there.
package searchcontract

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/search"
)

// Engine is an engine with every ability `search` asks for.
type Engine interface {
	search.Engine
	search.Reindexer
	search.Counter
	search.IndexRemover
	search.TenantRemover
}

// Subject is an engine to put through the tests.
type Subject struct {
	// New is an engine of the deployment `name`, for the test `t`: two calls
	// with one name are two processes of one deployment, one index between
	// them; two names are two deployments on one engine. A name is
	// lower-case letters and dashes, and one may begin with another and a
	// dash -- `one` and `one-two` -- which is a deployment the first must
	// never reach.
	New func(t *testing.T, name string) Engine
}

// Run puts `s` through every test.
func Run(t *testing.T, s Subject) {
	for _, c := range []struct {
		name string
		test func(t *testing.T, s Subject)
	}{
		{"WriteWithNoIndexWritesNothing", writeWithNoIndexWritesNothing},
		{"FindWithNoIndexAnswersErrNoIndex", findWithNoIndexAnswersErrNoIndex},
		{"WriteAppliesOpsInOrder", writeAppliesOpsInOrder},
		{"AnOlderWriteNeverReplacesANewer", anOlderWriteNeverReplacesANewer},
		{"OfTwoWritesOfOneVersionTheLaterIsKept", ofTwoWritesOfOneVersionTheLaterIsKept},
		{"ARemovalIsRemembered", aRemovalIsRemembered},
		{"RemovingWhatIsNotThereIsNoError", removingWhatIsNotThereIsNoError},
		{"WriteReachesEveryLiveIndex", writeReachesEveryLiveIndex},
		{"WriteFromEveryProcessReachesAFillBegunInAnother", writeFromEveryProcessReachesAFillBegunInAnother},
		{"FindNeverAnswersFromAnIndexBeingFilled", findNeverAnswersFromAnIndexBeingFilled},
		{"TheNewIndexRemembersRemovals", theNewIndexRemembersRemovals},
		{"IndexStateSaysWhatAnswersAndWhatIsBeside", indexStateSaysWhatAnswersAndWhatIsBeside},
		{"BeginRemovesWhatAnEarlierFillLeft", beginRemovesWhatAnEarlierFillLeft},
		{"SwapPutsTheNewInPlaceOfTheOld", swapPutsTheNewInPlaceOfTheOld},
		{"AbandonRemovesTheNewAndTheOldAnswers", abandonRemovesTheNewAndTheOldAnswers},
		{"FindHoldsEveryTenantsCondition", findHoldsEveryTenantsCondition},
		{"FindHoldsEveryReadableCondition", findHoldsEveryReadableCondition},
		{"FindSearchesOnlyTheNamedFields", findSearchesOnlyTheNamedFields},
		{"FindSearchesOnlyTheNamedKeys", findSearchesOnlyTheNamedKeys},
		{"FindHoldsTheLimitAcrossKindsAndSaysWhetherThereWereMore", findHoldsTheLimitAcrossKindsAndSaysWhetherThereWereMore},
		{"FindAnswersARowOnceHoweverManyKindsLetItThrough", findAnswersARowOnceHoweverManyKindsLetItThrough},
		{"FindMatchesTheIdentifierAfterIDQuery", findMatchesTheIdentifierAfterIDQuery},
		{"LiteralModesAnswerASupersetOfMatch", literalModesAnswerASupersetOfMatch},
		{"CountCountsTheIndexThatAnswers", countCountsTheIndexThatAnswers},
		{"RemoveIndexesRemovesThisDeploymentsAndNoOthers", removeIndexesRemovesThisDeploymentsAndNoOthers},
		{"RemoveTenantTakesOutEveryDocumentAndRemovalOfIt", removeTenantTakesOutEveryDocumentAndRemovalOfIt},
	} {
		t.Run(c.name, func(t *testing.T) { c.test(t, s) })
	}
}

// The domains the tests' identifiers are minted in; any will do.
const (
	robotDomain   pdid.Domain = 91
	machineDomain pdid.Domain = 92
	tenantDomain  pdid.Domain = 93
)

// The fields of a document here: the identifier, a name, long text and a map.
const (
	fieldName   int32 = 5
	fieldDesc   int32 = 6
	fieldLabels int32 = 7
)

var t0 = time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)

// at is a version `n` microseconds past t0.
func at(n int) time.Time { return t0.Add(time.Duration(n) * time.Microsecond) }

func newTenant() pdid.Id { return pdid.New(tenantDomain) }

// row is a document of `typ` in `tenant`, of version `v`, named `name`.
func row(typ string, id, tenant pdid.Id, v time.Time, name string) search.Doc {
	return search.Doc{
		Type: typ, ID: id, Tenant: tenant, Version: v,
		Lines: []search.Line{{Field: search.IDField, Text: search.ID(id)}, {Field: fieldName, Text: name}},
	}
}

// fresh is `New(t, name)` with an index made for `shape` and nothing in it.
func fresh(t *testing.T, s Subject, name, shape string) Engine {
	t.Helper()
	e := s.New(t, name)
	made(t, e, shape)
	return e
}

// made removes every index `e` has and makes one for `shape`.
func made(t *testing.T, e Engine, shape string) {
	t.Helper()
	x := require.New(t)
	x.NoError(e.RemoveIndexes(t.Context()))
	f, err := e.Begin(t.Context(), shape)
	x.NoError(err)
	x.NoError(f.Swap(t.Context()))
}

// every is a kind of `typ` that lets every row through, matched in the name.
func every(typ string) search.Kind {
	return search.Kind{Type: typ, Tenants: search.Every(), Readable: search.Every(), Fields: []int32{fieldName}}
}

// named is the rows of `kinds` whose name is `name`, as identifiers.
func named(t *testing.T, e search.Engine, name string, kinds ...search.Kind) []pdid.Id {
	t.Helper()
	cs, more, err := e.Find(t.Context(), search.Query{Text: name, Mode: search.Exact, Kinds: kinds, Limit: 1000})
	require.NoError(t, err)
	require.False(t, more)
	return ids(cs)
}

func ids(cs []search.Candidate) []pdid.Id {
	out := make([]pdid.Id, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.ID)
	}
	slices.SortFunc(out, func(a, b pdid.Id) int { return slices.Compare(a[:], b[:]) })
	return out
}

func sorted(vs ...pdid.Id) []pdid.Id {
	vs = slices.Clone(vs)
	slices.SortFunc(vs, func(a, b pdid.Id) int { return slices.Compare(a[:], b[:]) })
	if vs == nil {
		vs = []pdid.Id{}
	}
	return vs
}

func write(t *testing.T, w interface {
	Write(context.Context, []search.Op) error
}, ops ...search.Op) {
	t.Helper()
	require.NoError(t, w.Write(t.Context(), ops))
}

// Engine.Write: "With none at all it writes nothing, and that is not an
// error."
func writeWithNoIndexWritesNothing(t *testing.T, s Subject) {
	x := require.New(t)
	e := s.New(t, "one")
	x.NoError(e.RemoveIndexes(t.Context()))
	id := pdid.New(robotDomain)
	write(t, e, search.Put(row("robot", id, newTenant(), at(1), "nowhere")))

	f, err := e.Begin(t.Context(), "s")
	x.NoError(err)
	x.NoError(f.Swap(t.Context()))
	x.Empty(named(t, e, "nowhere", every("robot")), "the put before any index was kept nowhere")
	n, err := e.Count(t.Context())
	x.NoError(err)
	x.Zero(n["robot"])
}

// Engine.Find: "An engine with no index to answer from yet answers
// ErrNoIndex", and Count as well.
func findWithNoIndexAnswersErrNoIndex(t *testing.T, s Subject) {
	x := require.New(t)
	e := s.New(t, "one")
	x.NoError(e.RemoveIndexes(t.Context()))
	_, _, err := e.Find(t.Context(), search.Query{Text: "a", Kinds: []search.Kind{every("robot")}, Limit: 1})
	x.ErrorIs(err, search.ErrNoIndex)
	_, err = e.Count(t.Context())
	x.ErrorIs(err, search.ErrNoIndex)

	// And a fill begun is not an index that answers.
	f, err := e.Begin(t.Context(), "s")
	x.NoError(err)
	_, _, err = e.Find(t.Context(), search.Query{Text: "a", Kinds: []search.Kind{every("robot")}, Limit: 1})
	x.ErrorIs(err, search.ErrNoIndex)
	x.NoError(f.Swap(t.Context()))
	_, _, err = e.Find(t.Context(), search.Query{Text: "a", Kinds: []search.Kind{every("robot")}, Limit: 1})
	x.NoError(err)
}

// Engine.Write: "Write applies `ops` in order."
func writeAppliesOpsInOrder(t *testing.T, s Subject) {
	x := require.New(t)
	e := fresh(t, s, "one", "s")
	id, tn := pdid.New(robotDomain), newTenant()
	write(t, e,
		search.Put(row("robot", id, tn, at(1), "first")),
		search.Remove("robot", id, at(2)),
		search.Put(row("robot", id, tn, at(3), "third")),
	)
	x.Empty(named(t, e, "first", every("robot")))
	x.Equal(sorted(id), named(t, e, "third", every("robot")))
}

// Engine.Write: "A put or a removal older than what the engine holds of its
// row ... is dropped, and that is not an error."
func anOlderWriteNeverReplacesANewer(t *testing.T, s Subject) {
	x := require.New(t)
	e := fresh(t, s, "one", "s")
	id, tn := pdid.New(robotDomain), newTenant()
	write(t, e, search.Put(row("robot", id, tn, at(2), "newer")))
	write(t, e, search.Put(row("robot", id, tn, at(1), "older")))
	x.Empty(named(t, e, "older", every("robot")))
	x.Equal(sorted(id), named(t, e, "newer", every("robot")))

	write(t, e, search.Remove("robot", id, at(1)))
	x.Equal(sorted(id), named(t, e, "newer", every("robot")), "an older removal is dropped too")
}

// Op: "Of two writes of one version the later is kept."
func ofTwoWritesOfOneVersionTheLaterIsKept(t *testing.T, s Subject) {
	x := require.New(t)
	e := fresh(t, s, "one", "s")
	id, tn := pdid.New(robotDomain), newTenant()
	write(t, e, search.Put(row("robot", id, tn, at(5), "earlier")))
	write(t, e, search.Put(row("robot", id, tn, at(5), "later")))
	x.Empty(named(t, e, "earlier", every("robot")))
	x.Equal(sorted(id), named(t, e, "later", every("robot")))
}

// Op: "An engine remembers a removal's version at least as long as an older
// put of the row can still be on its way." A put older than a removal is
// dropped, however long after the removal it lands; a newer one puts the row
// back.
func aRemovalIsRemembered(t *testing.T, s Subject) {
	x := require.New(t)
	e := fresh(t, s, "one", "s")
	id, tn := pdid.New(robotDomain), newTenant()
	write(t, e, search.Put(row("robot", id, tn, at(1), "kept")))
	write(t, e, search.Remove("robot", id, at(3)))
	x.Empty(named(t, e, "kept", every("robot")))

	write(t, e, search.Put(row("robot", id, tn, at(2), "late")))
	x.Empty(named(t, e, "late", every("robot")), "a put older than the removal does not bring the row back")

	write(t, e, search.Put(row("robot", id, tn, at(4), "back")))
	x.Equal(sorted(id), named(t, e, "back", every("robot")))
}

// Engine.Write: "neither is removing a row it holds nothing of."
func removingWhatIsNotThereIsNoError(t *testing.T, s Subject) {
	x := require.New(t)
	e := fresh(t, s, "one", "s")
	id := pdid.New(robotDomain)
	write(t, e, search.Remove("robot", id, at(1)))
	write(t, e, search.Remove("never", pdid.New(robotDomain), at(1)))
	n, err := e.Count(t.Context())
	x.NoError(err)
	x.Zero(n["robot"], "a removal is not a document")
}

// Engine.Write: "It writes to every index the engine keeps for the
// deployment: the one that answers, and one being filled beside it."
func writeReachesEveryLiveIndex(t *testing.T, s Subject) {
	x := require.New(t)
	e := fresh(t, s, "one", "s1")
	tn := newTenant()
	before, during, filled := pdid.New(robotDomain), pdid.New(robotDomain), pdid.New(robotDomain)
	write(t, e, search.Put(row("robot", before, tn, at(1), "w")))

	f, err := e.Begin(t.Context(), "s2")
	x.NoError(err)
	write(t, e, search.Put(row("robot", during, tn, at(1), "w")))
	write(t, f, search.Put(row("robot", filled, tn, at(1), "w")))
	x.Equal(sorted(before, during), named(t, e, "w", every("robot")), "the old answers, written to by Write")

	x.NoError(f.Swap(t.Context()))
	x.Equal(sorted(during, filled), named(t, e, "w", every("robot")), "the new answers, written to by Write and by the fill")
}

// Reindexer: "every Engine.Write that begins after Begin answered, in any
// process of the deployment, reaches it." Two processes write; a third began
// the fill.
func writeFromEveryProcessReachesAFillBegunInAnother(t *testing.T, s Subject) {
	x := require.New(t)
	one := fresh(t, s, "one", "s1")
	two, three := s.New(t, "one"), s.New(t, "one")
	tn := newTenant()

	// Each has written before, so that whatever a process could keep of the
	// indexes it wrote to, it has.
	write(t, one, search.Put(row("robot", pdid.New(robotDomain), tn, at(1), "warm")))
	write(t, two, search.Put(row("robot", pdid.New(robotDomain), tn, at(1), "warm")))

	f, err := three.Begin(t.Context(), "s2")
	x.NoError(err)
	a, b := pdid.New(robotDomain), pdid.New(robotDomain)
	m := pdid.New(machineDomain)
	write(t, one, search.Put(row("robot", a, tn, at(1), "p")))
	write(t, two, search.Put(row("robot", b, tn, at(1), "p")), search.Put(row("machine", m, tn, at(1), "p")))
	x.NoError(f.Swap(t.Context()))

	x.Equal(sorted(a, b), named(t, one, "p", every("robot")))
	x.Equal(sorted(m), named(t, two, "p", every("machine")), "a type the answering index had none of")
	x.Empty(named(t, three, "warm", every("robot")), "what was written before Begin is the fill's to write")
}

// Reindexer: "Find answers from the index that answers, never from one being
// filled."
func findNeverAnswersFromAnIndexBeingFilled(t *testing.T, s Subject) {
	x := require.New(t)
	e := fresh(t, s, "one", "s1")
	f, err := e.Begin(t.Context(), "s2")
	x.NoError(err)
	id := pdid.New(robotDomain)
	write(t, f, search.Put(row("robot", id, newTenant(), at(1), "filled")))
	x.Empty(named(t, e, "filled", every("robot")))
	n, err := e.Count(t.Context())
	x.NoError(err)
	x.Zero(n["robot"], "nor counts it")
	x.NoError(f.Swap(t.Context()))
	x.Equal(sorted(id), named(t, e, "filled", every("robot")))
}

// Reindexer: "A removal written to it is remembered by it, as by the one that
// answers." A removal written while the fill runs, and a put of the fill's
// read before it and landing after.
func theNewIndexRemembersRemovals(t *testing.T, s Subject) {
	x := require.New(t)
	e := fresh(t, s, "one", "s1")
	id, tn := pdid.New(robotDomain), newTenant()
	write(t, e, search.Put(row("robot", id, tn, at(1), "gone")))
	f, err := e.Begin(t.Context(), "s2")
	x.NoError(err)
	write(t, e, search.Remove("robot", id, at(3)))
	write(t, f, search.Put(row("robot", id, tn, at(2), "gone")))
	x.NoError(f.Swap(t.Context()))
	x.Empty(named(t, e, "gone", every("robot")))
}

// IndexState: Exists, Shape and Filling as a reindex goes.
func indexStateSaysWhatAnswersAndWhatIsBeside(t *testing.T, s Subject) {
	x := require.New(t)
	ctx := t.Context()
	e := s.New(t, "one")
	x.NoError(e.RemoveIndexes(ctx))
	state := func() search.IndexState {
		t.Helper()
		st, err := e.IndexState(ctx)
		x.NoError(err)
		return st
	}
	x.Equal(search.IndexState{}, state())

	f, err := e.Begin(ctx, "1-aaaa")
	x.NoError(err)
	x.Equal(search.IndexState{Filling: true}, state())
	x.NoError(f.Swap(ctx))
	x.Equal(search.IndexState{Exists: true, Shape: "1-aaaa"}, state())

	f, err = e.Begin(ctx, "1-bbbb")
	x.NoError(err)
	x.Equal(search.IndexState{Exists: true, Shape: "1-aaaa", Filling: true}, state())
	x.NoError(f.Abandon(ctx))
	x.Equal(search.IndexState{Exists: true, Shape: "1-aaaa"}, state())

	f, err = e.Begin(ctx, "1-cccc")
	x.NoError(err)
	x.NoError(f.Swap(ctx))
	x.Equal(search.IndexState{Exists: true, Shape: "1-cccc"}, state())
}

// Reindexer: Begin removes "any that a fill which stopped part way left beside
// it, in this process or another".
func beginRemovesWhatAnEarlierFillLeft(t *testing.T, s Subject) {
	x := require.New(t)
	ctx := t.Context()
	e := fresh(t, s, "one", "s1")
	left := pdid.New(robotDomain)
	f1, err := s.New(t, "one").Begin(ctx, "s2")
	x.NoError(err)
	write(t, f1, search.Put(row("robot", left, newTenant(), at(1), "left")))

	f2, err := e.Begin(ctx, "s3")
	x.NoError(err)
	x.Error(f1.Write(ctx, []search.Op{search.Put(row("robot", pdid.New(robotDomain), newTenant(), at(1), "left"))}),
		"the earlier fill's index is gone")
	x.NoError(f2.Swap(ctx))
	x.Empty(named(t, e, "left", every("robot")))
	st, err := e.IndexState(ctx)
	x.NoError(err)
	x.Equal(search.IndexState{Exists: true, Shape: "s3"}, st)
}

// Fill.Swap: "makes the new index the one that answers ... and then removes
// the old one."
func swapPutsTheNewInPlaceOfTheOld(t *testing.T, s Subject) {
	x := require.New(t)
	ctx := t.Context()
	e := fresh(t, s, "one", "s1")
	old := pdid.New(robotDomain)
	write(t, e, search.Put(row("robot", old, newTenant(), at(1), "old")))
	f, err := e.Begin(ctx, "s2")
	x.NoError(err)
	x.Equal(sorted(old), named(t, e, "old", every("robot")))
	x.NoError(f.Swap(ctx))
	x.Empty(named(t, e, "old", every("robot")), "the new one answers, and it was not filled with the old row")
	st, err := e.IndexState(ctx)
	x.NoError(err)
	x.False(st.Filling, "and the old one is gone")
}

// Fill.Abandon: "removes the new index; the old one answers as before."
func abandonRemovesTheNewAndTheOldAnswers(t *testing.T, s Subject) {
	x := require.New(t)
	ctx := t.Context()
	e := fresh(t, s, "one", "s1")
	old, filled := pdid.New(robotDomain), pdid.New(robotDomain)
	write(t, e, search.Put(row("robot", old, newTenant(), at(1), "a")))
	f, err := e.Begin(ctx, "s2")
	x.NoError(err)
	write(t, f, search.Put(row("robot", filled, newTenant(), at(1), "a")))
	x.NoError(f.Abandon(ctx))
	x.Equal(sorted(old), named(t, e, "a", every("robot")))
	st, err := e.IndexState(ctx)
	x.NoError(err)
	x.Equal(search.IndexState{Exists: true, Shape: "s1"}, st)
}

// Kind.Tenants: a filter, of the zero Set nothing, of Every every tenant and
// rows in none, of Only those listed -- pdid.Nil among them, which is rows in
// none.
func findHoldsEveryTenantsCondition(t *testing.T, s Subject) {
	x := require.New(t)
	e := fresh(t, s, "one", "s")
	ta, tb := newTenant(), newTenant()
	a, b, none := pdid.New(robotDomain), pdid.New(robotDomain), pdid.New(robotDomain)
	write(t, e,
		search.Put(row("robot", a, ta, at(1), "t")),
		search.Put(row("robot", b, tb, at(1), "t")),
		search.Put(row("robot", none, pdid.Nil, at(1), "t")),
	)
	with := func(set search.Set) []pdid.Id {
		k := every("robot")
		k.Tenants = set
		return named(t, e, "t", k)
	}
	x.Empty(with(search.Set{}), "the zero Set lets nothing through")
	x.Empty(with(search.Only()), "nor does a Set of none")
	x.Equal(sorted(a, b, none), with(search.Every()))
	x.Equal(sorted(a), with(search.Only(ta)))
	x.Equal(sorted(a, b), with(search.Only(ta, tb)))
	x.Equal(sorted(none), with(search.Only(pdid.Nil)))
	x.Empty(with(search.Only(newTenant())))
}

// Kind.Readable: a filter, and the zero Set nothing.
func findHoldsEveryReadableCondition(t *testing.T, s Subject) {
	x := require.New(t)
	e := fresh(t, s, "one", "s")
	tn := newTenant()
	a, b, c := pdid.New(robotDomain), pdid.New(robotDomain), pdid.New(robotDomain)
	write(t, e,
		search.Put(row("robot", a, tn, at(1), "r")),
		search.Put(row("robot", b, tn, at(1), "r")),
		search.Put(row("robot", c, tn, at(1), "r")),
	)
	with := func(set search.Set) []pdid.Id {
		k := every("robot")
		k.Readable = set
		return named(t, e, "r", k)
	}
	x.Empty(with(search.Set{}))
	x.Empty(with(search.Only()))
	x.Equal(sorted(a, b, c), with(search.Every()))
	x.Equal(sorted(a, c), with(search.Only(a, c, pdid.New(robotDomain))))
}

// Kind.Fields: "a line of a field not here is not [matched]. None named, none
// is matched."
func findSearchesOnlyTheNamedFields(t *testing.T, s Subject) {
	x := require.New(t)
	e := fresh(t, s, "one", "s")
	tn := newTenant()
	inName, inDesc := pdid.New(robotDomain), pdid.New(robotDomain)
	d := row("robot", inDesc, tn, at(1), "other")
	d.Lines = append(d.Lines, search.Line{Field: fieldDesc, Text: "field"})
	write(t, e, search.Put(row("robot", inName, tn, at(1), "field")), search.Put(d))
	with := func(fs ...int32) []pdid.Id {
		k := every("robot")
		k.Fields = fs
		return named(t, e, "field", k)
	}
	x.Empty(with())
	x.Equal(sorted(inName), with(fieldName))
	x.Equal(sorted(inDesc), with(fieldDesc))
	x.Equal(sorted(inName, inDesc), with(fieldName, fieldDesc))
	x.Empty(with(8), "a field no document has")
}

// Kind.Keys: "Keys are the keys of a map field's entries that are matched ...
// None named is every key." Keys and values with what a query language would
// read as syntax, matched as they are.
func findSearchesOnlyTheNamedKeys(t *testing.T, s Subject) {
	x := require.New(t)
	e := fresh(t, s, "one", "s")
	tn := newTenant()
	a, b := pdid.New(robotDomain), pdid.New(robotDomain)
	da := row("robot", a, tn, at(1), "a")
	da.Lines = append(da.Lines,
		search.Line{Field: fieldLabels, Key: "cad/file", Text: "cover 100%_x"},
		search.Line{Field: fieldLabels, Key: `k"%_*?\-`, Text: "plain"},
	)
	db := row("robot", b, tn, at(1), "b")
	db.Lines = append(db.Lines, search.Line{Field: fieldLabels, Key: "owner", Text: "cover 100%_x"})
	write(t, e, search.Put(da), search.Put(db))
	with := func(text string, keys ...string) []pdid.Id {
		k := every("robot")
		k.Fields, k.Keys = []int32{fieldLabels}, keys
		return named(t, e, text, k)
	}
	x.Equal(sorted(a, b), with("cover 100%_x"))
	x.Equal(sorted(a), with("cover 100%_x", "cad/file"))
	x.Equal(sorted(b), with("cover 100%_x", "owner"))
	x.Empty(with("cover 100%_x", "cad/*"), "a key is a name, not a pattern")
	x.Empty(with("plain", "cad/file"), "a key and the value it holds are one entry's")
	x.Equal(sorted(a), with("plain", `k"%_*?\-`))
	x.Empty(with("cover 100%_x", "nobody"))
}

// Engine.Find: "at most q.Limit of them, and whether there were more past
// those"; a Limit of zero says only whether there were any.
func findHoldsTheLimitAcrossKindsAndSaysWhetherThereWereMore(t *testing.T, s Subject) {
	x := require.New(t)
	e := fresh(t, s, "one", "s")
	tn := newTenant()
	for range 3 {
		write(t, e, search.Put(row("robot", pdid.New(robotDomain), tn, at(1), "many")))
	}
	for range 2 {
		write(t, e, search.Put(row("machine", pdid.New(machineDomain), tn, at(1), "many")))
	}
	kinds := []search.Kind{every("robot"), every("machine")}
	for _, c := range []struct {
		limit int
		n     int
		more  bool
	}{{0, 0, true}, {1, 1, true}, {3, 3, true}, {4, 4, true}, {5, 5, false}, {6, 5, false}} {
		cs, more, err := e.Find(t.Context(), search.Query{Text: "many", Mode: search.Exact, Kinds: kinds, Limit: c.limit})
		x.NoError(err)
		x.Len(cs, c.n, "limit %d", c.limit)
		x.Equal(c.more, more, "limit %d", c.limit)
	}
	cs, more, err := e.Find(t.Context(), search.Query{Text: "nothing", Mode: search.Exact, Kinds: kinds, Limit: 0})
	x.NoError(err)
	x.Empty(cs)
	x.False(more)
	cs, more, err = e.Find(t.Context(), search.Query{Text: "many", Mode: search.Exact, Limit: 10})
	x.NoError(err)
	x.Empty(cs, "a query with no kinds matches nothing")
	x.False(more)
}

// Query.Kinds: "A row a type named twice lets through is one candidate."
func findAnswersARowOnceHoweverManyKindsLetItThrough(t *testing.T, s Subject) {
	x := require.New(t)
	e := fresh(t, s, "one", "s")
	tn := newTenant()
	a, b := pdid.New(robotDomain), pdid.New(robotDomain)
	write(t, e, search.Put(row("robot", a, tn, at(1), "twice")), search.Put(row("robot", b, tn, at(1), "twice")))
	k1, k2 := every("robot"), every("robot")
	k2.Readable = search.Only(a)
	cs, more, err := e.Find(t.Context(), search.Query{Text: "twice", Mode: search.Exact, Kinds: []search.Kind{k1, k2}, Limit: 10})
	x.NoError(err)
	x.False(more)
	x.Equal(sorted(a, b), ids(cs))
	cs, more, err = e.Find(t.Context(), search.Query{Text: "twice", Mode: search.Exact, Kinds: []search.Kind{k1, k2}, Limit: 2})
	x.NoError(err)
	x.False(more, "the row two kinds let through is counted once against the limit")
	x.Len(cs, 2)
}

// The identifier's line is matched after IDQuery: the first eight digits,
// the last six, with the dashes a log writes.
func findMatchesTheIdentifierAfterIDQuery(t *testing.T, s Subject) {
	x := require.New(t)
	e := fresh(t, s, "one", "s")
	id := pdid.New(robotDomain)
	write(t, e, search.Put(row("robot", id, newTenant(), at(1), "id")))
	k := every("robot")
	k.Fields = []int32{search.IDField}
	full := id.String()
	for _, c := range []struct {
		text string
		mode search.Mode
	}{
		{full[:8], search.Prefix},
		{full[:8], search.Contains},
		{full[len(full)-6:], search.Contains},
		{full[4:13], search.Contains}, // across a dash
		{full, search.Exact},
		{search.ID(id), search.Exact},
		{full[len(full)-6:], search.Unspecified},
	} {
		cs, _, err := e.Find(t.Context(), search.Query{Text: c.text, Mode: c.mode, Kinds: []search.Kind{k}, Limit: 10})
		x.NoError(err)
		x.Equal(sorted(id), ids(cs), "%s %q", c.mode, c.text)
	}
	cs, _, err := e.Find(t.Context(), search.Query{Text: full[len(full)-6:], Mode: search.Prefix, Kinds: []search.Kind{k}, Limit: 10})
	x.NoError(err)
	x.Empty(cs)
}

// Query.Mode: "Exact, Prefix and Contains are as Match answers them": every
// row Match matches is a candidate, over text of every kind an awkward one --
// Hangul, full-width forms folded, punctuation, what a query language would
// read as syntax, one letter and none.
func literalModesAnswerASupersetOfMatch(t *testing.T, s Subject) {
	x := require.New(t)
	e := fresh(t, s, "one", "s")
	r := rand.New(rand.NewPCG(380, 5))
	texts, queries := Corpus(r, 240, 80)

	tn := newTenant()
	type line struct {
		id   pdid.Id
		text string
	}
	lines := []line{}
	ops := []search.Op{}
	for _, v := range texts {
		id := pdid.New(robotDomain)
		lines = append(lines, line{id, v})
		ops = append(ops, search.Put(row("robot", id, tn, at(1), v)))
	}
	for part := range slices.Chunk(ops, 100) {
		write(t, e, part...)
	}

	for _, q := range queries {
		for _, mode := range []search.Mode{search.Exact, search.Prefix, search.Contains} {
			want := []pdid.Id{}
			for _, l := range lines {
				if search.Match(mode, l.text, q) != search.Missed {
					want = append(want, l.id)
				}
			}
			cs, more, err := e.Find(t.Context(), search.Query{Text: q, Mode: mode, Kinds: []search.Kind{every("robot")}, Limit: len(lines) + 1})
			x.NoError(err, "%s %q", mode, q)
			x.False(more)
			got := ids(cs)
			missed := []string{}
			for _, id := range want {
				if _, ok := slices.BinarySearchFunc(got, id, func(a, b pdid.Id) int { return slices.Compare(a[:], b[:]) }); !ok {
					for _, l := range lines {
						if l.id == id {
							missed = append(missed, fmt.Sprintf("%q", l.text))
						}
					}
				}
			}
			x.Empty(missed, "%s %q left out lines Match matches", mode, q)
		}
	}
}

// Corpus is `n` folded texts and `m` folded queries drawn from them and from
// nothing, of the letters a literal match is most likely to get wrong. The
// same `r` makes the same corpus.
func Corpus(r *rand.Rand, n, m int) (texts, queries []string) {
	alphabet := []string{
		"a", "b", "c", "x", "0", "1", "9",
		"회", "의", "실", "자", "서", "버", "김", "민", "수",
		"ａ", "Ｂ", "１", "ｶ", "ﾒ", "ﾗ", "Ⅻ", "①", "ﬁ", "É", "Σ", "ß", "İ",
		"%", "_", "*", "?", "\"", "'", "\\", "-", "/", ".", ",", ":", "(", ")", "[", "]", "+", "&", "|", "!", "^", "~", "#", "@", "=",
		" ", "  ", "\t", "😀", "é", "한",
	}
	word := func(k int) string {
		var b strings.Builder
		for range k {
			b.WriteString(alphabet[r.IntN(len(alphabet))])
		}
		return search.Fold(b.String())
	}
	seen := map[string]bool{}
	for len(texts) < n {
		v := word(1 + r.IntN(12))
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		texts = append(texts, v)
	}
	for len(queries) < m {
		var q string
		switch r.IntN(4) {
		case 0:
			q = word(1 + r.IntN(4))
		default:
			// A piece of a text, which is what finds something.
			rs := []rune(texts[r.IntN(len(texts))])
			i := r.IntN(len(rs))
			j := i + 1 + r.IntN(len(rs)-i)
			q = string(rs[i:j])
		}
		if q == "" || search.Fold(q) != q {
			continue
		}
		queries = append(queries, q)
	}
	return texts, queries
}

// Counter: "how many documents of each type ... the index that answers
// holds"; a removal is not one.
func countCountsTheIndexThatAnswers(t *testing.T, s Subject) {
	x := require.New(t)
	e := fresh(t, s, "one", "s")
	tn := newTenant()
	r1, r2, r3 := pdid.New(robotDomain), pdid.New(robotDomain), pdid.New(robotDomain)
	write(t, e,
		search.Put(row("robot", r1, tn, at(1), "c")),
		search.Put(row("robot", r2, tn, at(1), "c")),
		search.Put(row("robot", r3, tn, at(1), "c")),
		search.Put(row("machine", pdid.New(machineDomain), tn, at(1), "c")),
		search.Remove("robot", r3, at(2)),
		search.Remove("robot", pdid.New(robotDomain), at(2)),
	)
	n, err := e.Count(t.Context())
	x.NoError(err)
	x.Equal(2, n["robot"])
	x.Equal(1, n["machine"])
}

// IndexRemover: "removes every index this deployment made ... Find then
// answers ErrNoIndex", and "never another deployment's sharing the engine" --
// one whose name begins with this one's among them.
func removeIndexesRemovesThisDeploymentsAndNoOthers(t *testing.T, s Subject) {
	x := require.New(t)
	ctx := t.Context()
	e := fresh(t, s, "one", "s1")
	other := fresh(t, s, "one-two", "s1")
	mine, theirs := pdid.New(robotDomain), pdid.New(robotDomain)
	write(t, e, search.Put(row("robot", mine, newTenant(), at(1), "x")))
	write(t, other, search.Put(row("robot", theirs, newTenant(), at(1), "x")))
	_, err := e.Begin(ctx, "s2")
	x.NoError(err)

	x.NoError(e.RemoveIndexes(ctx))
	_, _, err = e.Find(ctx, search.Query{Text: "x", Mode: search.Exact, Kinds: []search.Kind{every("robot")}, Limit: 1})
	x.ErrorIs(err, search.ErrNoIndex)
	st, err := e.IndexState(ctx)
	x.NoError(err)
	x.Equal(search.IndexState{}, st, "the fill's index is gone too")
	write(t, e, search.Put(row("robot", mine, newTenant(), at(2), "x")))
	x.NoError(e.RemoveIndexes(ctx), "removing none is not an error")

	x.Equal(sorted(theirs), named(t, other, "x", every("robot")), "the other deployment's index answers as it did")
	st, err = other.IndexState(ctx)
	x.NoError(err)
	x.Equal(search.IndexState{Exists: true, Shape: "s1"}, st)
}

// TenantRemover: "takes out every document whose Doc.Tenant is `tenant`", in
// every index, and "What it takes out it forgets, the removals it held of the
// tenant's rows included."
func removeTenantTakesOutEveryDocumentAndRemovalOfIt(t *testing.T, s Subject) {
	x := require.New(t)
	ctx := t.Context()
	e := fresh(t, s, "one", "s1")
	gone, kept := newTenant(), newTenant()
	a, b, removed := pdid.New(robotDomain), pdid.New(robotDomain), pdid.New(robotDomain)
	m := pdid.New(machineDomain)
	write(t, e,
		search.Put(row("robot", a, gone, at(1), "t")),
		search.Put(row("machine", m, gone, at(1), "t")),
		search.Put(row("robot", b, kept, at(1), "t")),
		search.Put(row("robot", removed, gone, at(1), "t")),
	)
	write(t, e, search.Remove("robot", removed, at(5)))

	f, err := e.Begin(ctx, "s2")
	x.NoError(err)
	filled := pdid.New(robotDomain)
	write(t, f,
		search.Put(row("robot", a, gone, at(1), "t")),
		search.Put(row("robot", b, kept, at(1), "t")),
		search.Put(row("robot", filled, gone, at(1), "t")),
	)

	x.NoError(e.RemoveTenant(ctx, gone))
	x.NoError(e.RemoveTenant(ctx, newTenant()), "a tenant it holds nothing of")
	x.Equal(sorted(b), named(t, e, "t", every("robot")))
	x.Empty(named(t, e, "t", every("machine")))

	// Put back at the versions its rows carry, older than the removal: the
	// removal was forgotten with the tenant.
	write(t, e, search.Put(row("robot", removed, gone, at(1), "back")))
	x.Equal(sorted(removed), named(t, e, "back", every("robot")))

	x.NoError(f.Swap(ctx))
	x.Equal(sorted(b), named(t, e, "t", every("robot")), "and from the index being filled")
}
