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
	"github.com/lesomnus/payday/spin"
)

// What the loop does with lines it cannot take out yet, or ever (payday#379):
// what it must remember of each is in the line -- when it is next due, and how
// many times it was put off for failing -- and it reads the lines that are
// due, so none holds up the rest, and none is read again and again while it
// waits.

// scaled is a clock that runs `k` times as fast as the real one, from t0.
func scaled(k int64) func() time.Time {
	start := time.Now()
	return func() time.Time { return t0.Add(time.Duration(k) * time.Since(start)) }
}

// spinFor runs the loop for `d`, and stops it.
func spinFor(t *testing.T, g *rig, d time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(g.ctx, d)
	defer cancel()
	require.NoError(t, g.x.Spin(ctx))
}

// drained runs passes until none is due, and answers how many it ran.
func drained(t *testing.T, g *rig) int {
	t.Helper()
	for n := 0; ; n++ {
		vs, err := g.q.Due(g.ctx, g.c.Now(), 1)
		require.NoError(t, err)
		if len(vs) == 0 {
			return n
		}
		g.pass(t)
	}
}

// TestLinesOfAnUnknownKindAtTheHeadHoldUpNothing: a batch's worth of lines of a
// kind this build does not know at the head of the queue -- a newer build's,
// during a deploy -- and the row written after them is indexed all the same;
// they stay, are counted as put off, and are said.
func TestLinesOfAnUnknownKindAtTheHeadHoldUpNothing(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	g.x.Batch = 4
	for range 4 {
		g.q.put(search.StaleKind(9), "robot", pdid.New(7), t0)
	}
	id, tenant := pdid.New(7), pdid.New(2)
	g.r.set(search.Row{Doc: robot(id, tenant, "arm-01", t0)})
	g.q.put(search.StaleRow, "robot", id, t0)

	spun(t, g, func() bool { _, ok := g.e.Doc("robot", id); return ok && countSaid(g, "lines are put off") > 0 })
	x.Len(g.q.left(), 4, "the lines it put off, and none else")
	x.Equal(1, countSaid(g, "WARN search: lines are put off in the queue"), "said once a minute, and the clock did not move")
	b, err := g.x.Behind(g.ctx)
	x.NoError(err)
	x.Equal(search.Behind{PutOff: 4, PutOffOldest: t0, PutOffMost: 1}, b)
}

// TestALinePutOffLongIsAnError: while lines are put off the loop says so once
// a minute -- a warning, and an error naming its kind, type and count once the
// oldest was written ten minutes ago -- and looks at them again each minute.
func TestALinePutOffLongIsAnError(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	g.q.put(search.StaleKind(9), "robot", pdid.New(7), t0)

	// Five seconds a reading of the clock.
	g.x.Now = func() time.Time { return g.c.move(5 * time.Second) }
	spun(t, g, func() bool { return countSaid(g, "ERROR search: lines are put off") > 0 })

	warned := countSaid(g, "WARN search: lines are put off")
	x.GreaterOrEqual(warned, 5, "a warning a minute, for the ten minutes before")
	x.LessOrEqual(warned, 11, "and not one a pass")
	x.Len(g.q.left(), 1)

	var line struct {
		Kind       string
		KindNumber int `json:"kind_number"`
		Type       string
		Failed     int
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
	x.Equal("robot", line.Type)
	x.GreaterOrEqual(line.Failed, 5, "put off a minute at a time, and counted")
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

func (r *refusing) asked() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.writes
}

// refusedThenGood is `n` rows the engine refuses at the head of the queue, and
// one it takes behind them.
func refusedThenGood(g *rig, n int) (*refusing, pdid.Id) {
	tenant := pdid.New(2)
	e := &refusing{Engine: g.e, rows: map[pdid.Id]bool{}}
	for range n {
		id := pdid.New(7)
		e.rows[id] = true
		g.r.set(search.Row{Doc: robot(id, tenant, "bad", t0)})
		g.q.put(search.StaleRow, "robot", id, t0)
	}
	good := pdid.New(7)
	g.r.set(search.Row{Doc: robot(good, tenant, "good", t0)})
	g.q.put(search.StaleRow, "robot", good, t0)
	g.x.Engine = e
	return e, good
}

// TestOneRowDoesNotStopTheRest: a row whose read fails by itself, and one whose
// document the engine refuses while it takes others, are put off and counted;
// the rows around them are indexed and taken out; one refused again is put
// off twice as long. And an engine that takes nothing is asked a batch and a
// few single writes a pass, not a batch's worth of them, and the pass fails as
// it did, the rows it tried put off.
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
		x.Equal(1, v.Failed)
		x.Equal(t0.Add(2*time.Second), v.Due, "a few seconds the first time")
	}
	x.ElementsMatch([]pdid.Id{unread, refused}, left)
	b, err := g.x.Behind(g.ctx)
	x.NoError(err)
	x.Equal(search.Behind{PutOff: 2, PutOffOldest: t0, PutOffMost: 1}, b)

	// Due again, and refused again: put off twice as long.
	g.c.move(2 * time.Second)
	g.r.mu.Lock()
	g.r.poison = nil
	g.r.mu.Unlock()
	x.Equal(1, g.pass(t), "the row that can be read now")
	x.Len(g.q.left(), 1)
	x.Equal(2, g.q.left()[0].Failed)
	x.Equal(g.c.Now().Add(4*time.Second), g.q.left()[0].Due)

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
		x.Len(g.q.left(), 20, "nothing taken out")
		x.Equal(1+4, e.writes, "the batch, and four rows by themselves")
		b, err := g.x.Behind(g.ctx)
		x.NoError(err)
		x.Equal(16, b.Due)
		x.Equal(4, b.PutOff, "the four it tried, put off a few seconds")
	})
}

// TestRowsRefusedAtTheHeadHoldUpNothing: a batch's worth of rows the engine
// refuses, and more, at the head of the queue, under a running loop whose
// back-off reaches a minute: the row behind them is indexed, the engine being
// up.
func TestRowsRefusedAtTheHeadHoldUpNothing(t *testing.T) {
	for _, n := range []int{8, 24} {
		t.Run(map[int]string{8: "8 refused", 24: "24 refused"}[n], func(t *testing.T) {
			g := newRig(t)
			g.x.Now = scaled(100)
			g.x.Retry = 10 * time.Millisecond
			e, good := refusedThenGood(g, n)
			spinFor(t, g, 5*time.Second)
			_, ok := g.e.Doc("robot", good)
			t.Logf("%d refused: good row indexed=%v, writes asked=%d, said not current=%d", n, ok, e.asked(), countSaid(g, "is not kept current"))
			require.True(t, ok, "a row behind refused rows is indexed (the engine is up)")
		})
	}
}

// TestFourRowsRefusedAfterAnOutageHoldUpNothing: an engine down for a while,
// with four rows it refuses at the head: once it is up again, the row behind
// them is indexed.
func TestFourRowsRefusedAfterAnOutageHoldUpNothing(t *testing.T) {
	g := newRig(t)
	g.x.Now = scaled(100)
	g.x.Retry = 10 * time.Millisecond
	e, good := refusedThenGood(g, 4)
	e.mu.Lock()
	e.all = true
	e.mu.Unlock()
	ctx, cancel := context.WithTimeout(g.ctx, 8*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	wg.Go(func() { require.NoError(t, g.x.Spin(ctx)) })
	time.Sleep(1500 * time.Millisecond)
	e.mu.Lock()
	e.all = false
	e.mu.Unlock()
	wg.Wait()
	_, ok := g.e.Doc("robot", good)
	require.True(t, ok, "four refused rows do not stop the rows behind them once the engine is back")
}

// TestAPassWithRowsRefusedAtTheHead: an operator's passes, with four rows the
// engine refuses at the head: the first fails, having put the four off; the
// next does the row behind them and does not ask the four again.
func TestAPassWithRowsRefusedAtTheHead(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	e, good := refusedThenGood(g, 4)
	_, err := g.x.Pass(g.ctx)
	x.ErrorContains(err, "mapper_parsing_exception", "four refused by themselves, and none taken: down, as far as it can tell")
	asked := e.asked()
	x.Equal(1, g.pass(t))
	x.Equal(asked+1, e.asked(), "the good row alone")
	_, ok := g.e.Doc("robot", good)
	x.True(ok)
	x.Zero(g.pass(t))
}

// committing is an engine whose first write is preceded by `then`: a write
// committing while the loop writes.
type committing struct {
	search.Engine
	once sync.Once
	then func()
}

func (c *committing) Write(ctx context.Context, ops []search.Op) error {
	c.once.Do(c.then)
	return c.Engine.Write(ctx, ops)
}

// TestALineCommittedBehindALaterOneIsDoneAtOnce: a line whose key sorts before
// one the loop has read -- its writer minted the key before it committed --
// is done by the next pass, not a minute later.
func TestALineCommittedBehindALaterOneIsDoneAtOnce(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	tenant := pdid.New(2)
	a, b := pdid.New(7), pdid.New(7)
	keyA := pdid.New(44)
	g.r.set(search.Row{Doc: robot(b, tenant, "b", t0)})
	g.q.put(search.StaleRow, "robot", b, t0)
	g.x.Engine = &committing{Engine: g.e, then: func() {
		g.r.set(search.Row{Doc: robot(a, tenant, "a", t0)})
		g.q.mu.Lock()
		g.q.lines = append(g.q.lines, search.Stale{Id: keyA, Kind: search.StaleRow, Type: "robot", Object: a, At: t0})
		g.q.mu.Unlock()
	}}
	ctx, cancel := context.WithCancel(g.ctx)
	ended := make(chan error, 1)
	go func() { ended <- g.x.Spin(ctx) }()
	x.Eventually(func() bool { _, ok := g.e.Doc("robot", b); return ok }, 5*time.Second, time.Millisecond)
	x.Eventually(func() bool { _, ok := g.e.Doc("robot", a); return ok }, time.Second, time.Millisecond,
		"a committed line is done within a pass or so, and the loop's clock did not move")
	cancel()
	x.NoError(<-ended)
}

// TestARemovalIsWrittenTwice: a row erased, under a loop whose clock moves
// five seconds a reading for long past the grace, is removed twice -- as its
// line is read, and once more a grace later -- and not once a pass, or once a
// minute; and its line is taken out after the second.
func TestARemovalIsWrittenTwice(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	id := pdid.New(7)
	g.r.set(search.Row{Doc: search.Doc{Type: "robot", ID: id, Version: t0}, Erased: t0})
	g.q.put(search.StaleRow, "robot", id, t0)
	g.x.Now = func() time.Time { return g.c.move(5 * time.Second) }

	spun(t, g, func() bool { return len(g.q.left()) == 0 && g.c.Now().After(t0.Add(2*search.DefaultIndexGrace)) })
	removals := 0
	for _, op := range g.e.Ops() {
		if op.Doc.ID == id && op.Remove {
			removals++
		}
	}
	x.Equal(2, removals)
}

// TestRemovalsMoreThanABatchHoldUpNoPutsBehindThem: ten rows erased hard, and
// three rows added behind them, with a batch of four: the three are indexed in
// the passes right after the removals are first written, at once and not a
// grace later; and each removal is written twice, and no more.
func TestRemovalsMoreThanABatchHoldUpNoPutsBehindThem(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	g.x.Batch = 4
	tenant := pdid.New(2)
	gone := []pdid.Id{}
	for range 10 {
		id := pdid.New(7)
		gone = append(gone, id)
		g.q.put(search.StaleRow, "robot", id, t0)
	}
	added := []pdid.Id{}
	for range 3 {
		id := pdid.New(7)
		added = append(added, id)
		g.r.set(search.Row{Doc: robot(id, tenant, "added", t0)})
		g.q.put(search.StaleRow, "robot", id, t0)
	}

	x.Equal(4, drained(t, g), "13 lines, four at a time, and the clock did not move")
	for _, id := range added {
		_, ok := g.e.Doc("robot", id)
		x.True(ok)
	}
	b, err := g.x.Behind(g.ctx)
	x.NoError(err)
	x.Equal(search.Behind{Waiting: 10}, b)

	g.c.move(search.DefaultIndexGrace)
	x.Equal(3, drained(t, g))
	x.Empty(g.q.left())
	removals := map[pdid.Id]int{}
	for _, op := range g.e.Ops() {
		if op.Remove {
			removals[op.Doc.ID]++
		}
	}
	for _, id := range gone {
		x.Equal(2, removals[id])
	}
}

// TestTheGraceIsOnTheLoopsClock: a removal's line written by a writer whose
// clock is an hour behind, or an hour ahead, is put off by the grace from the
// loop's own write, and written once more and taken out then.
func TestTheGraceIsOnTheLoopsClock(t *testing.T) {
	for _, skew := range []time.Duration{-time.Hour, time.Hour} {
		t.Run(skew.String(), func(t *testing.T) {
			x := require.New(t)
			g := newRig(t)
			g.q.put(search.StaleRow, "robot", pdid.New(7), t0.Add(skew))
			x.Zero(g.pass(t))
			x.Equal(t0.Add(search.DefaultIndexGrace), g.q.left()[0].Due)
			g.c.move(search.DefaultIndexGrace - time.Second)
			x.Zero(g.pass(t))
			g.c.move(time.Second)
			x.Equal(1, g.pass(t))
		})
	}
}

// TestAGraceTooShortIsRefused: a grace shorter than twice the minute the loop
// waits on a write is no grace, and the loop and a pass refuse it.
func TestAGraceTooShortIsRefused(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	g.x.Grace = time.Minute
	ctx, cancel := context.WithTimeout(g.ctx, time.Second)
	defer cancel()
	x.ErrorContains(g.x.Spin(ctx), "shorter than twice", "refused as it starts, and not run")
	_, err := g.x.Pass(g.ctx)
	x.ErrorContains(err, "shorter than twice")
	g.x.Grace = 2 * time.Minute
	_, err = g.x.Pass(g.ctx)
	x.NoError(err)
}

// asking is a Reindexer that counts how often it is asked what index it has.
type asking struct {
	*pdtest.SearchEngine
	mu sync.Mutex
	n  int
}

func (a *asking) IndexState(ctx context.Context) (search.IndexState, error) {
	a.mu.Lock()
	a.n++
	a.mu.Unlock()
	return a.SearchEngine.IndexState(ctx)
}

func (a *asking) asked() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.n
}

// TestTheEngineIsAskedWhatIndexItHasOnlyWhereItMatters: as the loop starts,
// and in a pass that has a removal's line due its second write -- and not in
// a pass of puts, however many.
func TestTheEngineIsAskedWhatIndexItHasOnlyWhereItMatters(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	g.x.Shape = "s1"
	g.e.Made("s1")
	a := &asking{SearchEngine: g.e}
	g.x.Engine = a
	tenant := pdid.New(2)

	ctx, cancel := context.WithCancel(g.ctx)
	ended := make(chan error, 1)
	go func() { ended <- g.x.Spin(ctx) }()
	for i := range 50 {
		id := pdid.New(7)
		g.r.set(search.Row{Doc: robot(id, tenant, "arm", t0)})
		g.q.put(search.StaleRow, "robot", id, t0)
		if i%10 == 0 {
			time.Sleep(5 * time.Millisecond)
		}
	}
	x.Eventually(func() bool { return len(g.q.left()) == 0 }, 10*time.Second, time.Millisecond)
	cancel()
	x.NoError(<-ended)
	x.Equal(1, a.asked(), "as it started, and the clock did not move a minute")

	g.q.put(search.StaleRow, "robot", pdid.New(7), t0)
	g.pass(t)
	x.Equal(1, a.asked(), "a removal written the first time")
	g.c.move(search.DefaultIndexGrace)
	x.Equal(1, g.pass(t))
	x.Equal(2, a.asked(), "and the second")
}

// TestPutsAreTakenOutWhileAFillRunsAndSecondRemovalsWait: a pass while a new
// index is filled writes what it reads -- to both indexes -- and takes a put's
// line out; a removal's line due its second write is put off, not written,
// until the fill ends, and written then, against the index that answers.
func TestPutsAreTakenOutWhileAFillRunsAndSecondRemovalsWait(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	g.x.Shape = "s1"
	tenant, id, erased := pdid.New(2), pdid.New(7), pdid.New(7)
	g.r.set(search.Row{Doc: search.Doc{Type: "robot", ID: erased, Tenant: tenant, Version: t0}, Erased: t0})
	g.q.put(search.StaleRow, "robot", erased, t0)
	x.Zero(g.pass(t))
	g.c.move(search.DefaultIndexGrace)
	removals := func() int {
		n := 0
		for _, op := range g.e.Ops() {
			if op.Remove && op.Doc.ID == erased {
				n++
			}
		}
		return n
	}

	g.r.onPage = func(page int) error {
		if page != 1 {
			return nil
		}
		g.r.set(search.Row{Doc: robot(id, tenant, "arm", t0)})
		g.q.put(search.StaleRow, "robot", id, t0)
		before := removals()
		x.Equal(1, g.pass(t), "the put's line, and not the removal's")
		filling, _ := g.e.Filling()
		x.Equal([]string{"arm"}, aliases(filling))
		x.Equal(before, removals(), "the second removal is not written while the fill runs")
		x.Len(g.q.left(), 1)
		x.Equal(g.c.Now().Add(10*time.Second), g.q.left()[0].Due)
		return nil
	}
	_, err := g.x.Reindex(g.ctx)
	x.NoError(err)
	g.r.onPage = nil
	g.c.move(10 * time.Second)
	before := removals()
	x.Equal(1, g.pass(t))
	x.Equal(before+1, removals(), "written once the fill is over")
	x.Empty(g.q.left())
}

// TestAPutOnItsWayAcrossBeginIsRemovedAfterTheSwap: a put read before its row
// was erased hard, whose write begins after a new index was begun, lands in
// that index after the row's removal was written to the old one only; the
// removal's second write, a grace later, lands on the index swapped in, and
// the document goes.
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

	x.Zero(g.pass(t), "within the grace, nothing is due")
	g.c.move(search.DefaultIndexGrace)
	g.pass(t)
	_, ok = g.e.Doc("robot", id)
	x.False(ok, "the removal's second write, after the swap")
	x.Empty(g.q.left())
}

// TestTenantsErasedAtOnceAreOneReindex: on an engine that can make its index
// again and cannot take a tenant out, twelve tenants taken out at once -- three
// batches of lines -- are one reindex once past their grace, and so is a
// tenant taken out two minutes after them; a line read within the minute
// before it began, or written while it fills, waits for the next.
func TestTenantsErasedAtOnceAreOneReindex(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	g.x.Shape = "s1"
	g.e.Made("s1")
	g.x.Batch = 4
	g.x.Engine = struct {
		search.Engine
		search.Reindexer
	}{g.e, g.e}
	for range 12 {
		g.q.put(search.StaleTenantErased, "", pdid.New(2), t0)
	}
	x.Equal(3, drained(t, g))
	x.Zero(g.e.Begun(), "within their grace")

	g.c.move(2 * time.Minute)
	g.q.put(search.StaleTenantErased, "", pdid.New(2), t0)
	drained(t, g)
	g.c.move(2*time.Minute + 30*time.Second)
	late := g.q.put(search.StaleTenantErased, "", pdid.New(2), t0)
	drained(t, g)

	g.c.move(30 * time.Second) // the first twelve's grace is past
	var during search.Stale
	g.r.onPage = func(page int) error {
		if page == 1 {
			during = g.q.put(search.StaleTenantErased, "", pdid.New(2), t0)
		}
		return nil
	}
	drained(t, g)
	g.r.onPage = nil
	x.Equal(1, g.e.Begun(), "twelve at once and one two minutes later")
	x.ElementsMatch([]pdid.Id{late.Id, during.Id}, ids(g.q.left()))

	g.c.move(search.DefaultIndexGrace)
	drained(t, g)
	x.Equal(2, g.e.Begun())
	x.Empty(g.q.left())
}

func ids(vs []search.Stale) []pdid.Id {
	out := []pdid.Id{}
	for _, v := range vs {
		out = append(out, v.Id)
	}
	return out
}

// holdingRemover is a TenantRemover whose removal waits until it is let go,
// having said it is waiting.
type holdingRemover struct {
	*pdtest.SearchEngine
	held, release chan struct{}
}

func (h holdingRemover) RemoveTenant(ctx context.Context, tenant pdid.Id) error {
	close(h.held)
	<-h.release
	return h.SearchEngine.RemoveTenant(ctx, tenant)
}

// TestARestoreIsNotUndoneByAPassBesideTheLoop: a tenant taken out and put back,
// and once past the grace two passes at once -- the loop's, held as its second
// removal of the tenant is on its way, and an operator's, which does both
// lines -- and the tenant is put back in the end, the loop's late removal
// notwithstanding.
func TestARestoreIsNotUndoneByAPassBesideTheLoop(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	tenant := pdid.New(2)
	for i := range 2 {
		id := pdid.New(7)
		g.r.set(search.Row{Doc: robot(id, tenant, []string{"arm", "lift"}[i], t0)})
		g.q.put(search.StaleRow, "robot", id, t0)
	}
	g.pass(t)
	in := func() int { return len(g.e.Docs()) }
	x.Equal(2, in())

	g.q.put(search.StaleTenantErased, "", tenant, t0)
	g.q.put(search.StaleTenantRestored, "", tenant, t0)
	x.Zero(g.pass(t))
	x.Equal(2, in())
	g.c.move(search.DefaultIndexGrace)

	held, release := make(chan struct{}), make(chan struct{})
	loop := g.x
	loop.Batch = 1 // it reads the removal's line alone
	loop.Engine = holdingRemover{SearchEngine: g.e, held: held, release: release}
	done := make(chan error, 1)
	go func() { _, err := loop.Pass(g.ctx); done <- err }()
	<-held

	x.Equal(1, g.pass(t), "the operator's: the removal's line, and the put back held a minute")
	close(release)
	x.NoError(<-done)
	x.Zero(in(), "the loop's late removal landed after the put back")

	g.c.move(time.Minute)
	x.Equal(1, g.pass(t))
	x.Equal(2, in(), "put back once more, after it")
	x.Empty(g.q.left())
}

// TestTheMarkOfAServerWithNoEngine: the line a server with no engine keeps,
// kept within the last few minutes, is left, made nothing for, and said at
// ERROR while the queue is done as ever; not kept for longer, the index is
// made again and the line taken out -- unless a server with no engine kept it
// again while the index was made; and on an engine that cannot make its index
// again it is left, counted and said.
func TestTheMarkOfAServerWithNoEngine(t *testing.T) {
	tenant := pdid.New(2)
	running := "ERROR search: a replica is running with no search engine named"

	t.Run("kept a minute ago", func(t *testing.T) {
		x := require.New(t)
		g := newRig(t)
		g.x.Shape = "s1"
		g.e.Made("s1")
		x.NoError(g.q.Mark(g.ctx, t0.Add(-time.Minute)))
		id := pdid.New(7)
		g.r.set(search.Row{Doc: robot(id, tenant, "arm", t0)})
		g.q.put(search.StaleRow, "robot", id, t0)

		spun(t, g, func() bool { return len(g.q.left()) == 0 && countSaid(g, running) > 0 })
		x.Zero(g.e.Begun())
		at, ok, err := g.q.Marked(g.ctx)
		x.NoError(err)
		x.True(ok, "left")
		x.Equal(t0.Add(-time.Minute), at)
		_, ok = g.e.Doc("robot", id)
		x.True(ok, "and the queue done as ever")
		b, err := g.x.Behind(g.ctx)
		x.NoError(err)
		x.Equal(search.Behind{Unkept: t0.Add(-time.Minute)}, b)
	})

	t.Run("not kept for minutes", func(t *testing.T) {
		x := require.New(t)
		g := newRig(t)
		g.x.Shape = "s1"
		g.e.Made("s1")
		missed, stale := pdid.New(7), pdid.New(7)
		x.NoError(g.e.Write(g.ctx, []search.Op{search.Put(robot(stale, tenant, "forgotten", t0))}))
		g.r.set(search.Row{Doc: robot(missed, tenant, "missed", t0)})
		x.NoError(g.q.Mark(g.ctx, t0.Add(-3*time.Minute)))

		spun(t, g, func() bool { _, ok, _ := g.q.Marked(g.ctx); return !ok })
		x.Equal(1, g.e.Begun())
		x.Equal([]string{"missed"}, aliases(g.e.Docs()))
		x.Contains(g.said(), "WARN search: the deployment ran with no engine named, and the index missed what was written meanwhile; "+
			"making it again from the rows, and the old one answers until then")
		x.Zero(countSaid(g, running))
	})

	t.Run("kept again while the index is made", func(t *testing.T) {
		x := require.New(t)
		g := newRig(t)
		g.x.Shape = "s1"
		g.e.Made("s1")
		x.NoError(g.q.Mark(g.ctx, t0.Add(-time.Hour)))
		g.r.onPage = func(page int) error {
			if page == 1 {
				// A server with no engine starts.
				x.NoError(g.q.Mark(g.ctx, t0))
			}
			return nil
		}

		spun(t, g, func() bool { return g.e.Begun() == 1 && countSaid(g, "the line saying so is left") > 0 })
		at, ok, err := g.q.Marked(g.ctx)
		x.NoError(err)
		x.True(ok)
		x.Equal(t0, at)
	})

	t.Run("an engine that cannot make its index again", func(t *testing.T) {
		x := require.New(t)
		g := newRig(t)
		g.x.Shape = "s1"
		g.x.Engine = struct{ search.Engine }{g.e}
		x.NoError(g.q.Mark(g.ctx, t0.Add(-time.Hour)))
		id := pdid.New(7)
		g.r.set(search.Row{Doc: robot(id, tenant, "arm", t0)})
		g.q.put(search.StaleRow, "robot", id, t0)

		spun(t, g, func() bool {
			return len(g.q.left()) == 0 && countSaid(g, "ERROR search: the deployment ran with no engine named") > 0
		})
		_, ok, err := g.q.Marked(g.ctx)
		x.NoError(err)
		x.True(ok, "left")
		b, err := g.x.Behind(g.ctx)
		x.NoError(err)
		x.Equal(search.Behind{Unkept: t0.Add(-time.Hour)}, b, "and counted")
	})
}

// TestAServerWithNoEngineKeepsTheMark: as it starts it writes the line; each
// process runs its own; and one with no queue gives up.
func TestAServerWithNoEngineKeepsTheMark(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	u := search.Unkept{Queue: g.q, Now: g.c.Now}
	x.Equal(search.UnkeptName, u.SpinName())
	var _ spin.Everywhere = u

	ctx, cancel := context.WithCancel(g.ctx)
	ended := make(chan error, 1)
	go func() { ended <- u.Spin(ctx) }()
	x.Eventually(func() bool { _, ok, _ := g.q.Marked(g.ctx); return ok }, 5*time.Second, time.Millisecond)
	cancel()
	x.NoError(<-ended)
	at, _, _ := g.q.Marked(g.ctx)
	x.Equal(t0, at)

	x.Error(search.Unkept{}.Spin(g.ctx))
}

// TestTheLoopNoticesItsIndexWentAway: with the indexes removed under a loop, a
// line is written to no index and taken out; within a minute the loop makes
// the index again from the rows, which the line's row is among.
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
	g.q.put(search.StaleRow, "robot", id, t0)
	x.Equal(1, g.pass(t), "taken out: the index made again reads the row")
	_, ok := g.e.Doc("robot", id)
	x.False(ok, "written to no index")

	// A running loop, which made it at start, finds it gone with nothing in
	// the queue to tell it, and makes it again within a minute.
	g.x.Now = func() time.Time { return g.c.move(time.Second) }
	ctx, cancel := context.WithCancel(g.ctx)
	ended := make(chan error, 1)
	go func() { ended <- g.x.Spin(ctx) }()
	x.Eventually(func() bool { return g.e.Begun() == 1 && len(g.e.Docs()) == 2 }, 10*time.Second, time.Millisecond)

	x.NoError(g.x.RemoveIndexes(g.ctx))
	added := pdid.New(7)
	g.r.set(search.Row{Doc: robot(added, tenant, "added", t0)})
	g.q.put(search.StaleRow, "robot", added, t0)
	x.Eventually(func() bool { return g.e.Begun() == 2 && len(g.e.Docs()) == 3 }, 10*time.Second, time.Millisecond,
		"made again by the loop, unasked, with what was written while it was gone")
	cancel()
	x.NoError(<-ended)
	x.ElementsMatch([]string{"old", "new", "added"}, aliases(g.e.Docs()))
}

// TestARemovalIsVersionedByTheRowAlone: the removal of a row erased softly is
// past its version and its erasure and nothing else, so: a row put back after
// it is put past it, whatever the loop's clock says, and its removal's line,
// due again, is a put; a put of the row as it was before it was erased,
// landing after the removal, is dropped; and a row erased, put back and erased
// again ends removed.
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

		g.c.move(search.DefaultIndexGrace)
		g.pass(t)
		_, ok = g.e.Doc("robot", id)
		x.True(ok, "the removal's line, due again, is a put now")
		x.Empty(g.q.left())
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
