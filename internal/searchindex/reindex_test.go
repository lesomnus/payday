package searchindex_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/search"
)

// Making an index again (payday#379): a new index filled from the rows beside
// the one that answers, and swapped in; what the loop does by itself as it
// starts; status and removal -- against the rig's rows and pdtest's engine,
// which models both indexes. The test app holds the same against its own
// database.

// aliases is what the documents of `vs` say, a line each.
func aliases(vs []search.Doc) []string {
	out := []string{}
	for _, d := range vs {
		out = append(out, texts(d)...)
	}
	return out
}

func anything(t *testing.T, e search.Engine) error {
	t.Helper()
	_, _, err := e.Find(t.Context(), search.Query{Text: "a", Kinds: []search.Kind{{Type: "robot", Tenants: search.Every(), Readable: search.Every(), Fields: []int32{4}}}, Limit: 10})
	return err
}

// TestReindexFillsANewIndexAndSwapsItIn: every row that is there, as it is
// now; none of what the old index held that the rows do not say; the shape
// recorded; and how many of each type it wrote.
func TestReindexFillsANewIndexAndSwapsItIn(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	g.x.Shape = "s1"
	tenant := pdid.New(2)
	live, erased, gone := pdid.New(7), pdid.New(7), pdid.New(7)
	x.NoError(g.e.Write(g.ctx, []search.Op{
		search.Put(robot(live, tenant, "old", t0)),
		search.Put(robot(erased, tenant, "erased", t0)),
		search.Put(robot(gone, tenant, "gone", t0)),
	}))
	g.r.set(search.Row{Doc: robot(live, tenant, "arm", t0.Add(time.Hour))})
	g.r.set(search.Row{Doc: search.Doc{Type: "robot", ID: erased, Version: t0}, Erased: t0.Add(time.Minute)})

	got, err := g.x.Reindex(g.ctx)
	x.NoError(err)
	x.Equal("s1", got.Shape)
	x.Equal(map[string]int{"robot": 1, "joint": 0}, got.Docs)
	x.Equal([]string{"arm"}, aliases(g.e.Docs()), "the rows as they are, and nothing the old index held besides")
	st, err := g.e.IndexState(g.ctx)
	x.NoError(err)
	x.Equal(search.IndexState{Exists: true, Shape: "s1"}, st)
	x.Contains(g.said(), "INFO search: made the index again and swapped it in")
}

// TestWhileItFillsTheOldIndexAnswersAndWritesReachTheNew: between two pages, a
// search answers from the old index; a row the fill has read and then changed,
// one it has read and then removed, and one written before it reached its
// page, written by a pass, are in the new index as they are after the swap;
// and a put of an erased row, read before it was erased and landing late, is
// not, since the fill wrote the row's removal.
func TestWhileItFillsTheOldIndexAnswersAndWritesReachTheNew(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	g.x.Shape = "s1"
	tenant := pdid.New(2)
	changed, removed, stale, erased := pdid.New(7), pdid.New(7), pdid.New(7), pdid.New(7)
	g.r.set(search.Row{Doc: search.Doc{Type: "robot", ID: erased, Version: t0}, Erased: t0})
	x.NoError(g.e.Write(g.ctx, []search.Op{search.Put(robot(stale, tenant, "stale", t0))}))
	g.r.set(search.Row{Doc: robot(changed, tenant, "before", t0)})
	g.r.set(search.Row{Doc: robot(removed, tenant, "removed", t0)})
	joint := pdid.New(8)

	// Page 1 is the robots, page 2 the joints: between them, the robots have
	// been read into the new index and the joints not yet.
	g.r.onPage = func(page int) error {
		if page != 2 {
			return nil
		}
		x.NoError(anything(t, g.e), "a search is answered while the new index fills")
		x.Equal([]string{"stale"}, aliases(g.e.Docs()), "by the old one")
		filling, ok := g.e.Filling()
		x.True(ok)
		x.ElementsMatch([]string{"before", "removed"}, aliases(filling))
		x.NoError(g.e.Write(g.ctx, []search.Op{search.Put(robot(erased, tenant, "late", t0.Add(-time.Hour)))}))

		g.r.set(search.Row{Doc: robot(changed, tenant, "after", t0.Add(time.Hour))})
		g.q.put(search.StaleRow, "robot", changed, g.c.Now())
		g.r.gone(removed)
		g.q.put(search.StaleRow, "robot", removed, g.c.Now())
		g.r.set(search.Row{Doc: search.Doc{Type: "joint", ID: joint, Tenant: tenant, Version: t0, Lines: []search.Line{{Field: 4, Text: "elbow"}}}})
		g.q.put(search.StaleRow, "joint", joint, g.c.Now())
		g.c.move(time.Second)
		g.pass(t)

		filling, _ = g.e.Filling()
		x.ElementsMatch([]string{"after", "elbow"}, aliases(filling), "a pass during the fill reaches the new index")
		x.ElementsMatch([]string{"stale", "late", "after", "elbow"}, aliases(g.e.Docs()), "and the old")
		return nil
	}

	_, err := g.x.Reindex(g.ctx)
	x.NoError(err)
	x.ElementsMatch([]string{"after", "elbow"}, aliases(g.e.Docs()))
	_, ok := g.e.Filling()
	x.False(ok)
}

// TestAFillThatFailsLeavesTheOldIndexAnswering: a page the database could not
// read, a write to the new index or a swap the engine refused, and a panic:
// the new index is abandoned, the old one answers what it did, and the next
// reindex succeeds.
func TestAFillThatFailsLeavesTheOldIndexAnswering(t *testing.T) {
	for _, how := range []struct {
		what string
		fail func(g *rig)
	}{
		{"the database", func(g *rig) {
			g.r.onPage = func(page int) error {
				if page == 2 {
					return errors.New("connection reset")
				}
				return nil
			}
		}},
		{"the engine's write", func(g *rig) {
			n := 0
			g.e.OnFill().Before(func(context.Context) error {
				if n++; n == 2 {
					return errors.New("disk full")
				}
				return nil
			})
		}},
		{"the swap", func(g *rig) {
			n := 0
			g.e.OnFill().Before(func(context.Context) error {
				if n++; n == 3 {
					return errors.New("alias busy")
				}
				return nil
			})
		}},
		{"a panic", func(g *rig) {
			n := 0
			g.e.OnFill().Before(func(context.Context) error {
				if n++; n == 2 {
					panic("arm")
				}
				return nil
			})
		}},
	} {
		t.Run(how.what, func(t *testing.T) {
			x := require.New(t)
			g := newRig(t)
			g.x.Shape = "s1"
			tenant, id := pdid.New(2), pdid.New(7)
			x.NoError(g.e.Write(g.ctx, []search.Op{search.Put(robot(id, tenant, "old", t0))}))
			g.r.set(search.Row{Doc: robot(id, tenant, "new", t0.Add(time.Hour))})
			how.fail(g)

			_, err := g.x.Reindex(g.ctx)
			x.Error(err)
			x.Equal([]string{"old"}, aliases(g.e.Docs()))
			_, filling := g.e.Filling()
			x.False(filling, "nothing half-made is left")
			st, err := g.e.IndexState(g.ctx)
			x.NoError(err)
			x.Equal("", st.Shape)

			g.r.onPage = nil
			g.e.OnFill().Heal()
			_, err = g.x.Reindex(g.ctx)
			x.NoError(err)
			x.Equal([]string{"new"}, aliases(g.e.Docs()))
		})
	}
}

// spun runs the loop until `until` holds, and stops it.
func spun(t *testing.T, g *rig, until func() bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(g.ctx)
	ended := make(chan error, 1)
	go func() { ended <- g.x.Spin(ctx) }()
	require.Eventually(t, until, 10*time.Second, time.Millisecond)
	cancel()
	require.NoError(t, <-ended)
}

// TestTheLoopMakesTheIndexByItself: an index of this build's shape is left as
// it is; one of another shape, or none, is made again before the first pass,
// and with none a search is Unavailable until it is; a reindex that fails is
// tried again.
func TestTheLoopMakesTheIndexByItself(t *testing.T) {
	tenant := pdid.New(2)
	t.Run("of this shape", func(t *testing.T) {
		x := require.New(t)
		g := newRig(t)
		g.x.Shape = "s1"
		g.e.Made("s1")
		id := pdid.New(7)
		g.r.set(search.Row{Doc: robot(id, tenant, "arm", t0)})
		g.q.put(search.StaleRow, "robot", id, t0)
		spun(t, g, func() bool { return len(g.q.left()) == 0 })
		x.Zero(g.e.Begun())
	})

	t.Run("of another shape", func(t *testing.T) {
		x := require.New(t)
		g := newRig(t)
		g.x.Shape = "s2"
		g.e.Made("s1")
		id := pdid.New(7)
		g.r.set(search.Row{Doc: robot(id, tenant, "arm", t0)})
		spun(t, g, func() bool { return len(g.e.Docs()) == 1 })
		x.Equal(1, g.e.Begun())
		st, err := g.e.IndexState(g.ctx)
		x.NoError(err)
		x.Equal("s2", st.Shape)
		x.Contains(g.said(), "INFO search: the index is of another shape; making it again from the rows, and the old one answers until then")
	})

	t.Run("none, and a fill that fails first", func(t *testing.T) {
		x := require.New(t)
		g := newRig(t)
		g.x.Shape = "s1"
		x.NoError(g.e.RemoveIndexes(g.ctx))
		x.ErrorIs(anything(t, g.e), search.ErrNoIndex, "no index: an error, and not that nothing matched")
		id := pdid.New(7)
		g.r.set(search.Row{Doc: robot(id, tenant, "arm", t0)})
		g.e.OnFill().Fail(errors.New("connection refused"))

		ctx, cancel := context.WithCancel(g.ctx)
		ended := make(chan error, 1)
		go func() { ended <- g.x.Spin(ctx) }()
		x.Eventually(func() bool { return g.e.Begun() == 0 && countSaid(g, "not kept current") > 0 }, 10*time.Second, time.Millisecond)
		x.ErrorIs(anything(t, g.e), search.ErrNoIndex)
		g.e.OnFill().Heal()
		x.Eventually(func() bool { return anything(t, g.e) == nil }, 10*time.Second, time.Millisecond)
		x.Equal([]string{"arm"}, aliases(g.e.Docs()))
		cancel()
		x.NoError(<-ended)
	})
}

// TestAnEngineWithoutTheAbilities: a reindex and a removal are refused, saying
// why; the loop runs, and says once that it cannot make the index again; the
// status says what it can.
func TestAnEngineWithoutTheAbilities(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	g.x.Shape = "s1"
	g.x.Engine = struct{ search.Engine }{g.e}
	id := pdid.New(7)
	g.r.set(search.Row{Doc: robot(id, pdid.New(2), "arm", t0)})
	g.q.put(search.StaleRow, "robot", id, t0)

	_, err := g.x.Reindex(g.ctx)
	x.ErrorIs(err, search.ErrUnsupported)
	x.ErrorContains(err, "it is no search.Reindexer")
	err = g.x.RemoveIndexes(g.ctx)
	x.ErrorIs(err, search.ErrUnsupported)
	x.ErrorContains(err, "it is no search.IndexRemover")
	x.Zero(g.e.Begun())

	s, err := g.x.Status(g.ctx)
	x.NoError(err)
	x.False(s.Known)
	x.False(s.Reindexing())
	x.Equal([]search.TypeStatus{{Type: "robot", Rows: 1}, {Type: "joint"}}, s.Types)
	x.Equal(1, s.Behind.Lines)

	spun(t, g, func() bool { return len(g.q.left()) == 0 })
	x.Equal(1, countSaid(g, "the engine cannot make its index again"))
	x.Zero(g.e.Begun())
}

// lease is a search.Lease that records what it was asked to hold.
type lease struct {
	mu   sync.Mutex
	held []string
}

func (l *lease) Hold(ctx context.Context, name string) (context.Context, func(), error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.held = append(l.held, name)
	return ctx, func() {}, nil
}

// TestOneReindexAtATime: a second reindex waits for the first to be swapped
// in before it begins, and both hold the lease's name for a reindex.
func TestOneReindexAtATime(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	g.x.Shape = "s1"
	l := &lease{}
	g.x.Lease = l
	g.r.set(search.Row{Doc: robot(pdid.New(7), pdid.New(2), "arm", t0)})

	in, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	g.r.onPage = func(page int) error {
		if page == 1 {
			once.Do(func() { close(in) })
			<-release
		}
		return nil
	}

	first := make(chan error, 1)
	go func() { _, err := g.x.Reindex(g.ctx); first <- err }()
	<-in
	second := make(chan error, 1)
	go func() { _, err := g.x.Reindex(g.ctx); second <- err }()
	time.Sleep(50 * time.Millisecond)
	x.Equal(1, g.e.Begun(), "the second has not begun")

	close(release)
	x.NoError(<-first)
	x.NoError(<-second)
	x.Equal(2, g.e.Begun())
	x.Equal([]string{search.ReindexName, search.ReindexName}, l.held)
}

// TestStatus: the rows and documents of each type, the shapes, the queue, and
// whether a reindex is running; and after the indexes are removed, none.
func TestStatus(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	g.x.Shape = "s1"
	tenant := pdid.New(2)
	for _, alias := range []string{"arm", "lift"} {
		g.r.set(search.Row{Doc: robot(pdid.New(7), tenant, alias, t0)})
	}
	g.r.set(search.Row{Doc: search.Doc{Type: "robot", ID: pdid.New(7), Version: t0}, Erased: t0})
	_, err := g.x.Reindex(g.ctx)
	x.NoError(err)
	g.r.set(search.Row{Doc: robot(pdid.New(7), tenant, "new", t0)})
	g.q.put(search.StaleRow, "robot", pdid.New(7), t0)

	s, err := g.x.Status(g.ctx)
	x.NoError(err)
	x.Equal("s1", s.Shape)
	x.True(s.Known)
	x.Equal(search.IndexState{Exists: true, Shape: "s1"}, s.Index)
	x.Equal([]search.TypeStatus{{Type: "robot", Rows: 3, Docs: 2, Counted: true}, {Type: "joint", Counted: true}}, s.Types)
	x.Equal(search.Behind{Lines: 1, Oldest: t0}, s.Behind)
	x.False(s.Reindexing())

	g.r.onPage = func(int) error {
		s, err := g.x.Status(g.ctx)
		x.NoError(err)
		x.True(s.Reindexing(), "while a new index fills")
		return nil
	}
	_, err = g.x.Reindex(g.ctx)
	x.NoError(err)

	x.NoError(g.x.RemoveIndexes(g.ctx))
	x.ErrorIs(anything(t, g.e), search.ErrNoIndex)
	s, err = g.x.Status(g.ctx)
	x.NoError(err)
	x.False(s.Index.Exists)
	x.False(s.Types[0].Counted)
}

// TestShapeOf: one more field, another kind of field, one type more, or a type
// whose tenant is found another way -- moved into a tenant, or onto another
// path to it -- is another shape; names and the order fields are declared in
// are not.
func TestShapeOf(t *testing.T) {
	x := require.New(t)
	of := func(vs ...search.Name) string { return search.ShapeOf(search.NewNames(vs...)) }
	id := search.Field{Number: 1, Name: "id", ID: true}
	alias := search.Field{Number: 4, Name: "alias"}
	labels := search.Field{Number: 5, Name: "labels", Map: true}
	robot := search.Name{Type: "robot", Entity: "app.Robot", Tenant: "column 2", Fields: []search.Field{id, alias}}

	base := of(robot)
	x.Regexp(`^1-[0-9a-f]{16}$`, base)
	x.Equal(base, of(robot))

	renamed := robot
	renamed.Entity = "app.Machine"
	renamed.Fields = []search.Field{alias, {Number: 1, Name: "key", ID: true}}
	x.Equal(base, of(renamed), "names and order leave an index right")

	more := robot
	more.Fields = []search.Field{id, alias, labels}
	asMap := robot
	asMap.Fields = []search.Field{id, {Number: 4, Name: "alias", Map: true}}
	global := robot
	global.Tenant = "none"
	through := robot
	through.Tenant = "via 3>5"
	shapes := []string{base, of(more), of(asMap), of(robot, search.Name{Type: "joint", Entity: "app.Joint", Fields: []search.Field{alias}}),
		of(global), of(through)}
	slices.Sort(shapes)
	x.Len(slices.Compact(shapes), 6, "each is a shape of its own")
}
