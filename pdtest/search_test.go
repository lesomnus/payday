package pdtest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/search"
)

// The SearchEngine is held here to what it says of itself: honest, to the
// contract on search.Engine, until it is told to lie or to fail.

const (
	nameField   int32 = 5
	descField   int32 = 6
	labelsField int32 = 7
)

var t0 = time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)

// doc is a robot of `tenant` named `name`, at version `v` seconds past t0.
func doc(id, tenant pdid.Id, name string, v int) search.Doc {
	return search.Doc{
		Type: "robot", ID: id, Tenant: tenant, Version: t0.Add(time.Duration(v) * time.Second),
		Lines: []search.Line{{Field: nameField, Text: search.Fold(name)}},
	}
}

func written(t *testing.T, e *SearchEngine, ds ...search.Doc) {
	t.Helper()
	ops := []search.Op{}
	for _, d := range ds {
		ops = append(ops, search.Put(d))
	}
	require.NoError(t, e.Write(t.Context(), ops))
}

func found(t *testing.T, e *SearchEngine, q search.Query) ([]search.Candidate, bool) {
	t.Helper()
	hits, more, err := e.Find(t.Context(), q)
	require.NoError(t, err)
	return hits, more
}

func robots(ids ...pdid.Id) []search.Candidate {
	out := []search.Candidate{}
	for _, v := range ids {
		out = append(out, search.Candidate{Type: "robot", ID: v})
	}
	return out
}

// open is a kind of robots that lets every tenant and every row through, in
// the name field.
func open() search.Kind {
	return search.Kind{Type: "robot", Tenants: search.Every(), Readable: search.Every(), Fields: []int32{nameField}}
}

func query(text string, ks ...search.Kind) search.Query {
	return search.Query{Text: search.Fold(text), Kinds: ks, Limit: 10}
}

// TestASearchEngineAnswersWhatItHolds: each condition of a query, alone, held;
// and the order, better degree first.
func TestASearchEngineAnswersWhatItHolds(t *testing.T) {
	acme, other := pdid.New(cellDomain), pdid.New(cellDomain)
	arm, chair, farm, leg := pdid.New(robotDomain), pdid.New(robotDomain), pdid.New(robotDomain), pdid.New(robotDomain)
	e := NewSearchEngine(t)
	// Written in an order that is none of the answers'.
	written(t, e, doc(farm, acme, "Farm", 1), doc(leg, acme, "Leg", 1), doc(chair, acme, "ARMCHAIR", 1), doc(arm, acme, "Arm", 1))

	t.Run("the better degree first", func(t *testing.T) {
		hits, more := found(t, e, query("arm", open()))
		require.Equal(t, robots(arm, chair, farm), hits)
		require.False(t, more)
	})
	t.Run("of one degree, by identifier", func(t *testing.T) {
		hits, _ := found(t, e, query("ar", open())) // arm and armchair a prefix, farm inside
		require.Equal(t, robots(arm, chair, farm), hits)
		hits, _ = found(t, e, search.Query{Text: "", Kinds: []search.Kind{open()}, Limit: 10})
		require.Empty(t, hits, "an empty query matched")
	})
	t.Run("in a mode", func(t *testing.T) {
		q := query("arm", open())
		q.Mode = search.Exact
		hits, _ := found(t, e, q)
		require.Equal(t, robots(arm), hits)
		q.Mode = search.Prefix
		hits, _ = found(t, e, q)
		require.Equal(t, robots(arm, chair), hits)
		hits, _ = found(t, e, query("r", open()))
		require.Empty(t, hits, "one letter matched in the middle")
	})

	t.Run("tenants", func(t *testing.T) {
		e := NewSearchEngine(t)
		mine, theirs, global := pdid.New(robotDomain), pdid.New(robotDomain), pdid.New(robotDomain)
		written(t, e, doc(mine, acme, "arm", 1), doc(theirs, other, "arm", 1), doc(global, pdid.Nil, "arm", 1))
		k := open()
		k.Tenants = search.Only(acme)
		hits, _ := found(t, e, query("arm", k))
		require.Equal(t, robots(mine), hits)
		k.Tenants = search.Set{}
		hits, _ = found(t, e, query("arm", k))
		require.Empty(t, hits, "no tenants set let rows through")
		k.Tenants = search.Only()
		hits, _ = found(t, e, query("arm", k))
		require.Empty(t, hits)
		k.Tenants = search.Every()
		hits, _ = found(t, e, query("arm", k))
		require.ElementsMatch(t, robots(mine, theirs, global), hits, "a row in no tenant is reached by every tenant")
	})
	t.Run("readable rows", func(t *testing.T) {
		k := open()
		k.Readable = search.Only(chair, leg)
		hits, _ := found(t, e, query("arm", k))
		require.Equal(t, robots(chair), hits)
		k.Readable = search.Set{}
		hits, _ = found(t, e, query("arm", k))
		require.Empty(t, hits, "no readable rows set let rows through")
	})
	t.Run("types", func(t *testing.T) {
		e := NewSearchEngine(t)
		robot, cell := pdid.New(robotDomain), pdid.New(cellDomain)
		c := doc(cell, acme, "arm", 1)
		c.Type = "cell"
		written(t, e, doc(robot, acme, "armchair", 1), c)
		cells := open()
		cells.Type = "cell"
		hits, _ := found(t, e, query("arm", open()))
		require.Equal(t, robots(robot), hits)
		hits, _ = found(t, e, query("arm", open(), cells))
		require.Equal(t, []search.Candidate{{Type: "cell", ID: cell}, {Type: "robot", ID: robot}}, hits)
		hits, _ = found(t, e, query("arm"))
		require.Empty(t, hits, "a query of no kinds matched")
		hits, _ = found(t, e, query("arm", open(), open()))
		require.Equal(t, robots(robot), hits, "a row of a type named twice was answered twice")
	})
	t.Run("of one degree, by the kinds' order", func(t *testing.T) {
		e := NewSearchEngine(t)
		robot, cell := pdid.New(robotDomain), pdid.New(cellDomain)
		c := doc(cell, acme, "arm", 1)
		c.Type = "cell"
		written(t, e, doc(robot, acme, "arm", 1), c)
		cells := open()
		cells.Type = "cell"
		hits, _ := found(t, e, query("arm", cells, open()))
		require.Equal(t, []search.Candidate{{Type: "cell", ID: cell}, {Type: "robot", ID: robot}}, hits)
		hits, _ = found(t, e, query("arm", open(), cells))
		require.Equal(t, []search.Candidate{{Type: "robot", ID: robot}, {Type: "cell", ID: cell}}, hits)
	})

	t.Run("fields", func(t *testing.T) {
		e := NewSearchEngine(t)
		d := doc(arm, acme, "Unit", 1)
		d.Lines = append(d.Lines, search.Line{Field: descField, Text: search.Fold("An arm")})
		written(t, e, d)
		k := open()
		hits, _ := found(t, e, query("arm", k))
		require.Empty(t, hits, "a field not named matched")
		k.Fields = []int32{nameField, descField}
		hits, _ = found(t, e, query("arm", k))
		require.Equal(t, robots(arm), hits)
		k.Fields = nil
		hits, _ = found(t, e, query("unit", k))
		require.Empty(t, hits, "no fields named matched")
	})
	t.Run("keys", func(t *testing.T) {
		e := NewSearchEngine(t)
		d := doc(arm, acme, "Unit", 1)
		d.Lines = append(d.Lines,
			search.Line{Field: labelsField, Key: "cad/file", Text: search.Fold("Cover.step")},
			search.Line{Field: labelsField, Key: "color", Text: search.Fold("Coral")})
		written(t, e, d)
		k := open()
		k.Fields = []int32{nameField, labelsField}
		hits, _ := found(t, e, query("co", k))
		require.Equal(t, robots(arm), hits, "no keys named is every key")
		k.Keys = []string{"cad/file"}
		hits, _ = found(t, e, query("cover", k))
		require.Equal(t, robots(arm), hits)
		hits, _ = found(t, e, query("coral", k))
		require.Empty(t, hits, "a key not named matched")
		hits, _ = found(t, e, query("unit", k))
		require.Equal(t, robots(arm), hits, "the keys narrowed a field that is no map")
	})
	t.Run("the identifier", func(t *testing.T) {
		e := NewSearchEngine(t)
		id := pdid.MustParse("0199c3f4-2a10-8abc-8acb-9f2e1c4d5b6a")
		d := doc(id, acme, "Unit", 1)
		d.Lines = append(d.Lines, search.Line{Field: search.IDField, Text: search.ID(id)})
		written(t, e, d)
		k := open()
		hits, _ := found(t, e, query("2A10-8abc", k))
		require.Empty(t, hits, "the identifier matched where it was not named")
		k.Fields = []int32{search.IDField}
		hits, _ = found(t, e, query("2A10-8abc", k))
		require.Equal(t, []search.Candidate{{Type: "robot", ID: id}}, hits)
		hits, _ = found(t, e, query("1c4d 5b6a", k))
		require.Equal(t, []search.Candidate{{Type: "robot", ID: id}}, hits)
	})

	t.Run("the limit", func(t *testing.T) {
		q := query("arm", open())
		for _, tt := range []struct {
			limit int
			want  []search.Candidate
			more  bool
		}{
			{0, robots(), true},
			{1, robots(arm), true},
			{2, robots(arm, chair), true},
			{3, robots(arm, chair, farm), false},
			{4, robots(arm, chair, farm), false},
		} {
			q.Limit = tt.limit
			hits, more := found(t, e, q)
			require.Equal(t, tt.want, hits, "limit %d", tt.limit)
			require.Equal(t, tt.more, more, "limit %d", tt.limit)
		}
		hits, more := found(t, e, search.Query{Text: "leg", Kinds: []search.Kind{open()}})
		require.Empty(t, hits)
		require.True(t, more, "a limit of zero did not say there were any")
	})
}

// TestASearchEngineKeepsTheNewestWrite: an older put or removal is dropped,
// not refused; one of the same version is kept; a removal keeps an older put
// from bringing the row back.
func TestASearchEngineKeepsTheNewestWrite(t *testing.T) {
	e := NewSearchEngine(t)
	acme, id := pdid.New(cellDomain), pdid.New(robotDomain)
	name := func() string {
		d, ok := e.Doc("robot", id)
		if !ok {
			return ""
		}
		return d.Lines[0].Text
	}

	written(t, e, doc(id, acme, "two", 2))
	written(t, e, doc(id, acme, "one", 1))
	require.Equal(t, "two", name(), "an older put replaced a newer one")
	written(t, e, doc(id, acme, "two again", 2))
	require.Equal(t, "two again", name(), "a put of the same version was dropped")

	require.NoError(t, e.Write(t.Context(), []search.Op{search.Remove("robot", id, t0.Add(1*time.Second))}))
	require.Equal(t, "two again", name(), "an older removal took a newer put out")
	require.NoError(t, e.Write(t.Context(), []search.Op{search.Remove("robot", id, t0.Add(3*time.Second))}))
	require.Empty(t, name())
	written(t, e, doc(id, acme, "two", 2))
	require.Empty(t, name(), "a put older than a removal brought the row back")
	hits, _ := found(t, e, query("two", open()))
	require.Empty(t, hits)
	hits, _ = found(t, e.IgnoreText(), query("two", open()))
	require.Empty(t, hits, "a removed row was answered, even by a liar")
	e.Honest()
	written(t, e, doc(id, acme, "four", 4))
	require.Equal(t, "four", name())

	// In order, within one write.
	require.NoError(t, e.Write(t.Context(), []search.Op{
		search.Put(doc(id, acme, "six", 6)),
		search.Remove("robot", id, t0.Add(5*time.Second)),
		search.Put(doc(id, acme, "five", 5)),
	}))
	require.Equal(t, "six", name())

	require.NoError(t, e.Write(t.Context(), []search.Op{search.Remove("robot", pdid.New(robotDomain), t0)}), "removing a row it held nothing of")
	require.NoError(t, e.Write(t.Context(), nil))
	require.Len(t, e.Docs(), 1)

	e.Clear()
	require.Empty(t, e.Docs())
	written(t, e, doc(id, acme, "one", 1))
	require.Equal(t, "one", name(), "a cleared engine remembered a version")
}

// TestASearchEngineLiesAsItIsTold: each lie answers what an honest engine
// would not, and Honest takes it back.
func TestASearchEngineLiesAsItIsTold(t *testing.T) {
	acme, other := pdid.New(cellDomain), pdid.New(cellDomain)
	mine, theirs, hidden, leg := pdid.New(robotDomain), pdid.New(robotDomain), pdid.New(robotDomain), pdid.New(robotDomain)
	nowhere := pdid.New(robotDomain)

	k := open()
	k.Tenants = search.Only(acme)
	k.Readable = search.Only(mine, theirs, leg)
	q := query("arm", k)
	honest := robots(mine)

	for _, tt := range []struct {
		name string
		told func(*SearchEngine)
		want []search.Candidate
		more bool
	}{
		{"a row that is nowhere", func(e *SearchEngine) { e.Invent(search.Candidate{Type: "robot", ID: nowhere}) }, robots(nowhere, mine), false},
		{"rows of every tenant", func(e *SearchEngine) { e.IgnoreTenants() }, robots(mine, theirs), false},
		{"rows the caller may not read", func(e *SearchEngine) { e.IgnoreReadable() }, robots(mine, hidden), false},
		{"rows that do not match", func(e *SearchEngine) { e.IgnoreText() }, robots(mine, leg), false},
		{"more when there are none", func(e *SearchEngine) { e.FlipMore() }, honest, true},
		{"its own answer", func(e *SearchEngine) {
			e.FindWith(func(q search.Query) ([]search.Candidate, bool) { return robots(theirs, hidden), true })
		}, robots(theirs, hidden), true},
		{"two at once", func(e *SearchEngine) { e.IgnoreTenants().IgnoreReadable() }, robots(mine, theirs, hidden), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := NewSearchEngine(t)
			written(t, e, doc(mine, acme, "arm", 1), doc(theirs, other, "arm", 1), doc(hidden, acme, "arm", 1), doc(leg, acme, "leg", 1))
			tt.told(e)
			hits, more := found(t, e, q)
			require.ElementsMatch(t, tt.want, hits)
			require.Equal(t, tt.more, more)

			e.Honest()
			hits, more = found(t, e, q)
			require.Equal(t, honest, hits)
			require.False(t, more)
		})
	}

	t.Run("none when there are more", func(t *testing.T) {
		e := NewSearchEngine(t).FlipMore()
		written(t, e, doc(mine, acme, "arm", 1), doc(hidden, acme, "arm", 1))
		hits, more := found(t, e, search.Query{Text: "arm", Kinds: []search.Kind{open()}, Limit: 1})
		require.Len(t, hits, 1)
		require.False(t, more)
	})
	t.Run("more than the limit", func(t *testing.T) {
		e := NewSearchEngine(t).IgnoreLimit()
		written(t, e, doc(mine, acme, "arm", 1), doc(hidden, acme, "arm", 1))
		hits, more := found(t, e, search.Query{Text: "arm", Kinds: []search.Kind{open()}, Limit: 1})
		require.Len(t, hits, 2)
		require.False(t, more)
		e.Honest()
		hits, more = found(t, e, search.Query{Text: "arm", Kinds: []search.Kind{open()}, Limit: 1})
		require.Len(t, hits, 1)
		require.True(t, more)
	})
}

// TestASearchEngineFailsAsItIsTold: an error, a panic, a delay and a hold,
// each of both methods or of one, never an answer, and each taken away. A
// write that failed applied nothing; what was handed was recorded all the
// same.
func TestASearchEngineFailsAsItIsTold(t *testing.T) {
	down := errors.New("down")
	acme, id := pdid.New(cellDomain), pdid.New(robotDomain)
	put := []search.Op{search.Put(doc(id, acme, "arm", 1))}
	q := query("arm", open())

	call := func(t *testing.T, f func(context.Context) error) (err error, panicked any) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		defer cancel()
		defer func() { panicked = recover() }()
		return f(ctx), nil
	}
	write := func(e *SearchEngine) func(context.Context) error {
		return func(ctx context.Context) error { return e.Write(ctx, put) }
	}
	find := func(e *SearchEngine) func(context.Context) error {
		return func(ctx context.Context) error {
			hits, more, err := e.Find(ctx, q)
			if err != nil {
				require.Nil(t, hits)
				require.False(t, more)
			}
			return err
		}
	}

	for _, tt := range []struct {
		name  string
		told  func(*SearchEngine)
		err   error
		panic bool
	}{
		{"an error", func(e *SearchEngine) { e.Fail(down) }, down, false},
		{"a panic", func(e *SearchEngine) { e.Panic("down") }, nil, true},
		{"a delay", func(e *SearchEngine) { e.Delay(time.Minute) }, context.DeadlineExceeded, false},
		{"held", func(e *SearchEngine) {
			e.Before(func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })
		}, context.DeadlineExceeded, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := NewSearchEngine(t)
			tt.told(e)
			for _, f := range []func(context.Context) error{write(e), find(e)} {
				err, p := call(t, f)
				if tt.panic {
					require.Equal(t, "down", p)
				} else {
					require.ErrorIs(t, err, tt.err)
				}
			}
			require.Len(t, e.Ops(), 1, "a failed write was not recorded")
			require.Len(t, e.Queries(), 1, "a failed find was not recorded")
			require.Empty(t, e.Docs(), "a failed write was applied")

			e.Heal()
			require.NoError(t, e.Write(t.Context(), put))
			hits, _ := found(t, e, q)
			require.Equal(t, robots(id), hits)
		})
	}

	t.Run("a delay shorter than the deadline", func(t *testing.T) {
		e := NewSearchEngine(t).Delay(time.Millisecond)
		err, _ := call(t, write(e))
		require.NoError(t, err)
	})

	t.Run("writes only", func(t *testing.T) {
		e := NewSearchEngine(t)
		written(t, e, doc(id, acme, "arm", 1))
		e.OnWrite().Fail(down)
		require.ErrorIs(t, e.Write(t.Context(), []search.Op{search.Put(doc(id, acme, "leg", 2))}), down)
		hits, _ := found(t, e, q)
		require.Equal(t, robots(id), hits, "a find failed, or the failed write was applied")
		e.OnWrite().Heal()
		require.NoError(t, e.Write(t.Context(), []search.Op{search.Put(doc(id, acme, "leg", 2))}))
		hits, _ = found(t, e, q)
		require.Empty(t, hits)
	})
	t.Run("finds only", func(t *testing.T) {
		e := NewSearchEngine(t)
		e.OnFind().Delay(time.Minute)
		require.NoError(t, e.Write(t.Context(), put))
		err, _ := call(t, find(e))
		require.ErrorIs(t, err, context.DeadlineExceeded)
		e.OnFind().Heal()
		hits, _ := found(t, e, q)
		require.Equal(t, robots(id), hits)
	})
	t.Run("a failure is not a lie", func(t *testing.T) {
		e := NewSearchEngine(t).Fail(down).IgnoreTenants()
		e.Honest()
		_, _, err := e.Find(t.Context(), q)
		require.ErrorIs(t, err, down, "Honest healed")
		e.Heal()
		e.IgnoreTenants()
		e.Heal()
		k := open()
		k.Tenants = search.Set{}
		written(t, e, doc(id, acme, "arm", 1))
		hits, _ := found(t, e, query("arm", k))
		require.Equal(t, robots(id), hits, "Heal took a lie back")
	})
}

// TestASearchEngineKeepsWhatItWasHanded: every op and query, as handed, from
// many goroutines at once, until it is taken or reset -- copies, which the
// caller's changes after do not reach.
func TestASearchEngineKeepsWhatItWasHanded(t *testing.T) {
	e := NewSearchEngine(t)
	acme := pdid.New(cellDomain)

	const n = 16
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			require.NoError(t, e.Write(t.Context(), []search.Op{search.Put(doc(pdid.New(robotDomain), acme, "arm", 1))}))
			_, _, err := e.Find(t.Context(), query("arm", open()))
			require.NoError(t, err)
		})
	}
	wg.Wait()
	require.Len(t, e.Ops(), n)
	require.Len(t, e.Queries(), n)
	require.Len(t, e.Docs(), n)

	require.Len(t, e.TakeOps(), n)
	require.Empty(t, e.Ops())
	require.Len(t, e.Queries(), n, "taking the ops took the queries")
	require.Len(t, e.TakeQueries(), n)
	require.Empty(t, e.Queries())

	d := doc(pdid.New(robotDomain), acme, "arm", 1)
	ops := []search.Op{search.Put(d)}
	k := open()
	k.Fields = []int32{nameField}
	q := query("arm", k)
	require.NoError(t, e.Write(t.Context(), ops))
	_, _, err := e.Find(t.Context(), q)
	require.NoError(t, err)
	d.Lines[0].Text = "changed"
	q.Kinds[0].Fields[0] = descField
	require.Equal(t, "arm", e.Ops()[0].Doc.Lines[0].Text, "the op recorded is the caller's")
	require.Equal(t, nameField, e.Queries()[0].Kinds[0].Fields[0], "the query recorded is the caller's")
	kept, ok := e.Doc("robot", d.ID)
	require.True(t, ok)
	require.Equal(t, "arm", kept.Lines[0].Text, "the document held is the caller's")

	e.Reset()
	require.Empty(t, e.Ops())
	require.Empty(t, e.Queries())
	require.Len(t, e.Docs(), n+1, "a reset forgot what it holds")
}

// TestASearchEngineFailsATestThatMisusesIt: what the contract says no caller
// hands an engine fails the test, saying what, and is applied nowhere -- an
// error alone would reach a caller that retries it or answers Unavailable.
func TestASearchEngineFailsATestThatMisusesIt(t *testing.T) {
	acme, id := pdid.New(cellDomain), pdid.New(robotDomain)
	idLine := func(text string) search.Doc {
		d := doc(id, acme, "arm", 1)
		d.Lines = append(d.Lines, search.Line{Field: search.IDField, Text: text})
		return d
	}
	for _, tt := range []struct {
		name string
		op   search.Op
		says string
	}{
		{"no type", search.Put(search.Doc{ID: id}), "no type"},
		{"no identifier", search.Remove("robot", pdid.Nil, t0), "no identifier"},
		{"not folded", search.Put(search.Doc{Type: "robot", ID: id, Lines: []search.Line{{Field: nameField, Text: "Arm"}}}), "not folded"},
		{"no field", search.Put(search.Doc{Type: "robot", ID: id, Lines: []search.Line{{Text: "arm"}}}), "no field"},
		{"the identifier as written", search.Put(idLine(id.String())), "identifier's line"},
		{"another identifier", search.Put(idLine(search.ID(pdid.New(robotDomain)))), "identifier's line"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tb := &caught{TB: t}
			e := NewSearchEngine(tb)
			err := e.Write(t.Context(), []search.Op{search.Put(doc(pdid.New(robotDomain), acme, "fine", 1)), tt.op})
			require.ErrorIs(t, err, ErrSearchMisused)
			require.Len(t, tb.errs, 1, "the test was not failed")
			require.Contains(t, tb.errs[0], tt.says)
			require.Empty(t, e.Docs(), "a write with a misused op was applied in part")
		})
	}
	require.NoError(t, NewSearchEngine(t).Write(t.Context(), []search.Op{search.Put(idLine(search.ID(id)))}), "the identifier's line, right")

	for name, q := range map[string]search.Query{
		"a query not folded": {Text: "Arm", Kinds: []search.Kind{open()}, Limit: 1},
		"a limit below zero": {Text: "arm", Kinds: []search.Kind{open()}, Limit: -1},
	} {
		t.Run(name, func(t *testing.T) {
			tb := &caught{TB: t}
			_, _, err := NewSearchEngine(tb).Find(t.Context(), q)
			require.ErrorIs(t, err, ErrSearchMisused)
			require.Len(t, tb.errs, 1)
		})
	}

	// After its test it answers the error alone, rather than fail a test that
	// has ended, which panics.
	var e *SearchEngine
	t.Run("ended", func(t *testing.T) { e = NewSearchEngine(t) })
	_, _, err := e.Find(t.Context(), search.Query{Text: "Arm"})
	require.ErrorIs(t, err, ErrSearchMisused)
}
