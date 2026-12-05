package searchindex_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/search"
)

// What the loop does with lines it cannot take out yet, or ever: it reads on
// past them, says them, counts them, and keeps a removal's line until nothing
// on its way can undo it (payday#379).

// TestLinesLeftAtTheHeadHoldUpNothing: a batch's worth of lines of a kind this
// build does not know at the head of the queue -- a newer build's, during a
// deploy -- and the row written after them is indexed all the same; they stay,
// are counted as left, and are said.
func TestLinesLeftAtTheHeadHoldUpNothing(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	g.x.Batch = 4
	for range 4 {
		g.q.put(search.StaleKind(9), "robot", pdid.New(7), t0)
	}
	id, tenant := pdid.New(7), pdid.New(2)
	g.r.set(search.Row{Doc: robot(id, tenant, "arm-01", t0)})
	g.q.put(search.StaleRow, "robot", id, t0)

	spun(t, g, func() bool { _, ok := g.e.Doc("robot", id); return ok })
	x.Len(g.q.left(), 4, "the lines it left, and none else")
	x.Equal(1, countSaid(g, "WARN search: lines of a kind this build does not know are left in the queue"), "said once a minute, and the clock did not move")
	b, err := g.x.Behind(g.ctx)
	x.NoError(err)
	x.Equal(search.Behind{Left: 4, LeftOldest: t0}, b)
}

// TestALineLeftLongIsAnError: while lines are left the loop says so once a
// minute -- a warning, and an error naming its kind and age once the oldest
// was left ten minutes -- and reads them again each minute.
func TestALineLeftLongIsAnError(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	g.q.put(search.StaleKind(9), "robot", pdid.New(7), t0)

	// Five seconds a reading of the clock.
	g.x.Now = func() time.Time { return g.c.move(5 * time.Second) }
	spun(t, g, func() bool { return countSaid(g, "ERROR search: lines of a kind") > 0 })

	warned := countSaid(g, "WARN search: lines of a kind")
	x.GreaterOrEqual(warned, 9, "a warning a minute, for the ten minutes before")
	x.LessOrEqual(warned, 11, "and not one a pass")
	x.Len(g.q.left(), 1)

	var line struct {
		Kind       string
		KindNumber int `json:"kind_number"`
		Oldest     int64
	}
	for _, l := range strings.Split(g.log.String(), "\n") {
		if strings.Contains(l, `"level":"ERROR"`) {
			x.NoError(json.Unmarshal([]byte(l), &line))
			break
		}
	}
	x.Equal("unknown", line.Kind)
	x.Equal(9, line.KindNumber)
	x.GreaterOrEqual(time.Duration(line.Oldest), 10*time.Minute)
}

// refusing is an engine that refuses any write that holds a document of one of
// its rows, and counts the writes it was handed.
type refusing struct {
	search.Engine
	mu     sync.Mutex
	rows   map[pdid.Id]bool
	all    bool
	writes int
}

func (r *refusing) Write(ctx context.Context, ops []search.Op) error {
	r.mu.Lock()
	r.writes++
	all := r.all
	r.mu.Unlock()
	if all {
		return errors.New("connection refused")
	}
	for _, op := range ops {
		if r.rows[op.Doc.ID] {
			return errors.New("mapper_parsing_exception")
		}
	}
	return r.Engine.Write(ctx, ops)
}

// TestOneRowDoesNotStopTheRest: a row whose read fails by itself, and one whose
// document the engine refuses while it takes others, are left in the queue and
// said; the rows around them are indexed and taken out. And an engine that
// takes nothing is asked a batch and a few single writes a pass, not a batch's
// worth of them, and the pass fails as it did.
func TestOneRowDoesNotStopTheRest(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	tenant := pdid.New(2)
	unread, refused := pdid.New(7), pdid.New(7)
	good := []pdid.Id{}
	for i := range 6 {
		id := pdid.New(7)
		switch i {
		case 1:
			id = unread
		case 4:
			id = refused
		default:
			good = append(good, id)
		}
		g.r.set(search.Row{Doc: robot(id, tenant, "arm", t0)})
		g.q.put(search.StaleRow, "robot", id, t0)
	}
	g.r.poison = map[pdid.Id]bool{unread: true}
	e := &refusing{Engine: g.e, rows: map[pdid.Id]bool{refused: true}}
	g.x.Engine = e

	x.Equal(4, g.pass(t))
	for _, id := range good {
		_, ok := g.e.Doc("robot", id)
		x.True(ok)
	}
	left := []pdid.Id{}
	for _, v := range g.q.left() {
		left = append(left, v.Object)
	}
	x.ElementsMatch([]pdid.Id{unread, refused}, left)
	x.Contains(g.said(), "WARN search: lines whose rows could not be written by themselves, while others could, are left in the queue")

	t.Run("an engine that takes nothing", func(t *testing.T) {
		x := require.New(t)
		g := newRig(t)
		e := &refusing{Engine: g.e, all: true}
		g.x.Engine = e
		for range 20 {
			id := pdid.New(7)
			g.r.set(search.Row{Doc: robot(id, tenant, "arm", t0)})
			g.q.put(search.StaleRow, "robot", id, t0)
		}
		_, err := g.x.Pass(g.ctx)
		x.ErrorContains(err, "connection refused")
		x.Len(g.q.left(), 20, "nothing taken out, and nothing left")
		x.Equal(1+4, e.writes, "the batch, and four rows by themselves")
	})
}

// TestARemovalIsVersionedByTheRowAlone: the removal of a row erased softly is
// past its version and its erasure and nothing else, so: a row put back after
// it is put past it, whatever the loop's clock says; a put of the row as it
// was before it was erased, landing after the removal, is dropped; and a row
// erased, put back and erased again ends removed.
func TestARemovalIsVersionedByTheRowAlone(t *testing.T) {
	tenant := pdid.New(2)
	erased := func(id pdid.Id, at time.Time) search.Row {
		return search.Row{Doc: search.Doc{Type: "robot", ID: id, Tenant: tenant, Version: at}, Erased: at}
	}

	t.Run("put back, under a loop whose clock runs ahead", func(t *testing.T) {
		x := require.New(t)
		g := newRig(t)
		id := pdid.New(7)
		g.c.move(time.Hour) // the loop's clock is an hour ahead of the writers'
		g.r.set(erased(id, t0))
		g.q.put(search.StaleRow, "robot", id, t0)
		g.pass(t)
		_, ok := g.e.Doc("robot", id)
		x.False(ok)

		g.r.set(search.Row{Doc: robot(id, tenant, "back", t0.Add(time.Second))})
		g.q.put(search.StaleRow, "robot", id, t0.Add(time.Second))
		g.pass(t)
		d, ok := g.e.Doc("robot", id)
		x.True(ok, "put back a second after it was erased, and found")
		x.Equal([]string{"back"}, texts(d))
	})

	t.Run("a put from before the erase, landing after the removal", func(t *testing.T) {
		x := require.New(t)
		g := newRig(t)
		id := pdid.New(7)
		before := robot(id, tenant, "before", t0)
		g.r.set(erased(id, t0.Add(time.Second)))
		g.q.put(search.StaleRow, "robot", id, t0.Add(time.Second))
		g.pass(t)
		x.NoError(g.e.Write(g.ctx, []search.Op{search.Put(before)}))
		_, ok := g.e.Doc("robot", id)
		x.False(ok, "dropped")

		// An erase that stamps no version of its own: the removal is still
		// past a put of the row at the version it kept.
		other := pdid.New(7)
		g.r.set(search.Row{Doc: search.Doc{Type: "robot", ID: other, Tenant: tenant, Version: t0}, Erased: t0.Add(time.Second)})
		g.q.put(search.StaleRow, "robot", other, t0.Add(time.Second))
		g.pass(t)
		x.NoError(g.e.Write(g.ctx, []search.Op{search.Put(robot(other, tenant, "before", t0))}))
		_, ok = g.e.Doc("robot", other)
		x.False(ok, "a put at the version the erase left is older than the removal, not tied with it")
	})

	t.Run("erased, put back, erased again", func(t *testing.T) {
		x := require.New(t)
		g := newRig(t)
		id := pdid.New(7)
		g.r.set(erased(id, t0))
		g.q.put(search.StaleRow, "robot", id, t0)
		g.pass(t)
		g.r.set(search.Row{Doc: robot(id, tenant, "back", t0.Add(time.Second))})
		g.q.put(search.StaleRow, "robot", id, t0.Add(time.Second))
		g.pass(t)
		_, ok := g.e.Doc("robot", id)
		x.True(ok)
		g.r.set(erased(id, t0.Add(2*time.Second)))
		g.q.put(search.StaleRow, "robot", id, t0.Add(2*time.Second))
		g.pass(t)
		_, ok = g.e.Doc("robot", id)
		x.False(ok)
	})
}

// TestNothingIsTakenOutWhileAFillRuns: a pass while a new index is filled
// writes what it reads -- to both indexes -- and takes no line out, a put's
// included; after the swap, the next pass does them again and takes them out.
func TestNothingIsTakenOutWhileAFillRuns(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	g.x.Shape = "s1"
	tenant, id := pdid.New(2), pdid.New(7)
	g.r.onPage = func(page int) error {
		if page != 1 {
			return nil
		}
		g.r.set(search.Row{Doc: robot(id, tenant, "arm", t0)})
		g.q.put(search.StaleRow, "robot", id, t0)
		x.Zero(g.pass(t), "done, and kept")
		filling, _ := g.e.Filling()
		x.Equal([]string{"arm"}, aliases(filling))
		return nil
	}
	_, err := g.x.Reindex(g.ctx)
	x.NoError(err)
	x.Len(g.q.left(), 1)
	x.Equal(1, g.pass(t))
	x.Empty(g.q.left())
}

// TestAPutOnItsWayAcrossBeginIsRemovedAfterTheSwap: a put read before its row
// was erased hard, whose write begins after a new index was begun, lands in
// that index after the row's removal was written to the old one only; the
// removal's line, kept for its grace, is done again after the swap, and the
// document goes.
func TestAPutOnItsWayAcrossBeginIsRemovedAfterTheSwap(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	g.x.Shape = "s1"
	g.e.Made("s1")
	tenant, id := pdid.New(2), pdid.New(7)
	g.r.set(search.Row{Doc: robot(id, tenant, "gone", t0)})
	g.q.put(search.StaleRow, "robot", id, t0)

	held, release := make(chan struct{}), make(chan struct{})
	slow := g.x
	slow.Engine = holding{Engine: g.e, held: held, release: release}
	done := make(chan error, 1)
	go func() { _, err := slow.Pass(g.ctx); done <- err }()
	<-held // read, and not yet written

	g.r.gone(id)
	g.q.put(search.StaleRow, "robot", id, t0)
	g.pass(t)

	g.r.onPage = func(page int) error {
		if page == 1 {
			close(release)
			x.NoError(<-done)
			filling, _ := g.e.Filling()
			x.Equal([]string{"gone"}, aliases(filling), "the late put reached the new index")
		}
		return nil
	}
	_, err := g.x.Reindex(g.ctx)
	x.NoError(err)
	_, ok := g.e.Doc("robot", id)
	x.True(ok, "swapped in with it")

	g.pass(t)
	_, ok = g.e.Doc("robot", id)
	x.False(ok, "the removal's line, done again after the swap")
}

// TestAnIndexThatMissedWrites: the line saying a deployment ran with no engine
// is made again from the rows before anything else and taken out after the
// swap, when the engine can; and left, counted and said as an error when it
// cannot.
func TestAnIndexThatMissedWrites(t *testing.T) {
	tenant := pdid.New(2)

	t.Run("an engine that can make its index again", func(t *testing.T) {
		x := require.New(t)
		g := newRig(t)
		g.x.Shape = "s1"
		g.e.Made("s1")
		missed, stale := pdid.New(7), pdid.New(7)
		x.NoError(g.e.Write(g.ctx, []search.Op{search.Put(robot(stale, tenant, "forgotten", t0))}))
		g.r.set(search.Row{Doc: robot(missed, tenant, "missed", t0)})
		g.q.put(search.StaleEverything, "", pdid.Nil, t0)

		spun(t, g, func() bool { return len(g.q.left()) == 0 })
		x.Equal(1, g.e.Begun())
		x.Equal([]string{"missed"}, aliases(g.e.Docs()))
		x.Contains(g.said(), "WARN search: the deployment ran with no engine named, and the index missed what was written meanwhile; "+
			"making it again from the rows, and the old one answers until then")
	})

	t.Run("one that cannot", func(t *testing.T) {
		x := require.New(t)
		g := newRig(t)
		g.x.Shape = "s1"
		g.x.Engine = struct{ search.Engine }{g.e}
		line := g.q.put(search.StaleEverything, "", pdid.Nil, t0)
		id := pdid.New(7)
		g.r.set(search.Row{Doc: robot(id, tenant, "arm", t0)})
		g.q.put(search.StaleRow, "robot", id, t0)

		spun(t, g, func() bool { return len(g.q.left()) == 1 })
		x.Equal([]search.Stale{line}, g.q.left())
		x.Contains(g.said(), "ERROR search: the deployment ran with no engine named, and the engine cannot make its index again: "+
			"what changed meanwhile is not in the index, and the line saying so stays in the queue until an operator makes it again")
		b, err := g.x.Behind(g.ctx)
		x.NoError(err)
		x.Equal(search.Behind{Left: 1, LeftOldest: t0}, b)
	})
}

// TestTheLoopNoticesItsIndexWentAway: with the indexes removed under a running
// loop, a pass takes no line out, and within a minute the loop makes the index
// again and drains the queue into it.
func TestTheLoopNoticesItsIndexWentAway(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	g.x.Shape = "s1"
	g.e.Made("s1")
	tenant := pdid.New(2)
	old := pdid.New(7)
	g.r.set(search.Row{Doc: robot(old, tenant, "old", t0)})
	x.NoError(g.e.Write(g.ctx, []search.Op{search.Put(robot(old, tenant, "old", t0))}))

	x.NoError(g.x.RemoveIndexes(g.ctx))
	id := pdid.New(7)
	g.r.set(search.Row{Doc: robot(id, tenant, "new", t0)})
	line := g.q.put(search.StaleRow, "robot", id, t0)
	x.Zero(g.pass(t), "no index: nothing taken out")
	x.Equal([]search.Stale{line}, g.q.left())
	_, ok := g.e.Doc("robot", id)
	x.False(ok, "written to no index")

	// A running loop, which made it at start, finds it gone with nothing in
	// the queue to tell it, and makes it again within a minute.
	g.q.lines = nil
	g.x.Now = func() time.Time { return g.c.move(time.Second) }
	ctx, cancel := context.WithCancel(g.ctx)
	ended := make(chan error, 1)
	go func() { ended <- g.x.Spin(ctx) }()
	x.Eventually(func() bool { return g.e.Begun() == 1 && len(g.e.Docs()) == 2 }, 10*time.Second, time.Millisecond)

	x.NoError(g.x.RemoveIndexes(g.ctx))
	x.Eventually(func() bool { return g.e.Begun() == 2 && len(g.e.Docs()) == 2 }, 10*time.Second, time.Millisecond,
		"made again by the loop, unasked")
	cancel()
	x.NoError(<-ended)
	x.ElementsMatch([]string{"old", "new"}, aliases(g.e.Docs()))
}

// TestALoopWithLinesWaitingMakesAnIndexGoneAtOnce: with the indexes removed
// under a running loop and a line waiting, the pass that reads it finds no
// index, keeps the line, and the loop makes the index again at once -- not a
// minute later.
func TestALoopWithLinesWaitingMakesAnIndexGoneAtOnce(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	g.x.Shape = "s1"
	g.e.Made("s1")
	tenant, id := pdid.New(2), pdid.New(7)

	// The loop's clock does not move: no minute passes.
	ctx, cancel := context.WithCancel(g.ctx)
	ended := make(chan error, 1)
	go func() { ended <- g.x.Spin(ctx) }()
	first := pdid.New(7)
	g.r.set(search.Row{Doc: robot(first, tenant, "first", t0)})
	g.q.put(search.StaleRow, "robot", first, t0)
	x.Eventually(func() bool { return len(g.q.left()) == 0 }, 10*time.Second, time.Millisecond, "running, past its start")
	x.Zero(g.e.Begun())

	x.NoError(g.x.RemoveIndexes(g.ctx))
	g.r.set(search.Row{Doc: robot(id, tenant, "new", t0)})
	g.q.put(search.StaleRow, "robot", id, t0)
	x.Eventually(func() bool { return len(g.q.left()) == 0 }, 10*time.Second, time.Millisecond)
	cancel()
	x.NoError(<-ended)
	x.Equal(1, g.e.Begun())
	x.ElementsMatch([]string{"first", "new"}, aliases(g.e.Docs()))
}

// TestTwoFillsAtOnceAreWorkWasted: the fake engine holds what the contract
// says of Begin, Swap and Abandon -- a second Begin removes the first's index,
// whose Write and Swap then fail and whose Abandon removes nothing of the
// second's -- and chooses the indexes a Write reaches as it begins.
func TestTwoFillsAtOnceAreWorkWasted(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	e := pdtest.NewSearchEngine(t)
	tenant := pdid.New(2)
	put := func(alias string) []search.Op {
		return []search.Op{search.Put(robot(pdid.New(7), tenant, alias, t0))}
	}

	a, err := e.Begin(ctx, "s1")
	x.NoError(err)
	b, err := e.Begin(ctx, "s1")
	x.NoError(err)
	x.NoError(b.Write(ctx, put("b")))
	x.Error(a.Write(ctx, put("a")))
	x.NoError(a.Abandon(ctx))
	filling, ok := e.Filling()
	x.True(ok, "the second's index is still there")
	x.Equal([]string{"b"}, aliases(filling))
	x.Error(a.Swap(ctx))
	x.NoError(b.Swap(ctx))
	x.Equal([]string{"b"}, aliases(e.Docs()))

	// A Write held after it began, across a Begin, reaches the indexes there
	// were when it began.
	in, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	e.OnWrite().Before(func(context.Context) error {
		once.Do(func() { close(in); <-release })
		return nil
	})
	done := make(chan error, 1)
	go func() { done <- e.Write(ctx, put("late")) }()
	<-in
	c, err := e.Begin(ctx, "s2")
	x.NoError(err)
	close(release)
	x.NoError(<-done)
	filling, _ = e.Filling()
	x.Empty(filling, "not the index begun after it")
	x.True(slices.Contains(aliases(e.Docs()), "late"))
	x.NoError(c.Abandon(ctx))
}
