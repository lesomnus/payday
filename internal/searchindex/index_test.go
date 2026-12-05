package searchindex_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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

// The loop that keeps an engine's index (payday#379), against a queue and rows
// held in memory and pdtest's engine, which honours versions. The test app
// holds the same against its own database, written to by its own servers.

// queue is a search.Queue in memory, in the order lines were put on it, with
// the line a server with no engine keeps beside them. Its clock is the
// database's: what every time it holds is on, whatever the clock of the loop
// that reads it.
type queue struct {
	mu    sync.Mutex
	lines []search.Stale
	fail  error
	clock func() time.Time

	mark   time.Time
	marked bool
}

func (q *queue) Now(context.Context) (time.Time, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.fail != nil {
		return time.Time{}, q.fail
	}
	return q.clock().UTC().Truncate(time.Microsecond), nil
}

func (q *queue) put(kind search.StaleKind, typ string, obj pdid.Id, at time.Time) search.Stale {
	q.mu.Lock()
	defer q.mu.Unlock()
	v := search.Stale{Id: pdid.New(44), Kind: kind, Type: typ, Object: obj, At: at}
	q.lines = append(q.lines, v)
	return v
}

func byKey(a, b search.Stale) int { return bytes.Compare(a.Id[:], b.Id[:]) }

func (q *queue) due(v search.Stale, now time.Time) bool { return !v.Due.After(now) }

// Due answers as the generated queue does: the lines never looked at by key,
// which for lines put here is the order they were put in -- pdid.New mints
// them in order -- and the lines put off whose time has come by that time, as
// many of each as search.DueSplit says, by key.
func (q *queue) Due(_ context.Context, now time.Time, n int) ([]search.Stale, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.fail != nil {
		return nil, q.fail
	}
	fresh := slices.DeleteFunc(slices.Clone(q.lines), func(v search.Stale) bool { return !v.Due.IsZero() })
	slices.SortStableFunc(fresh, byKey)
	again := slices.DeleteFunc(slices.Clone(q.lines), func(v search.Stale) bool { return v.Due.IsZero() || v.Due.After(now) })
	slices.SortStableFunc(again, func(a, b search.Stale) int { return cmp.Or(a.Due.Compare(b.Due), byKey(a, b)) })
	f, a := search.DueSplit(len(fresh), len(again), n)
	vs := slices.Concat(fresh[:f], again[:a])
	slices.SortStableFunc(vs, byKey)
	return vs, nil
}

func (q *queue) OfKind(_ context.Context, k search.StaleKind) ([]search.Stale, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.fail != nil {
		return nil, q.fail
	}
	vs := slices.DeleteFunc(slices.Clone(q.lines), func(v search.Stale) bool { return v.Kind != k })
	slices.SortStableFunc(vs, byKey)
	return vs, nil
}

func (q *queue) PutOff(_ context.Context, ids []pdid.Id, until time.Time, why search.PutOffFor) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.fail != nil {
		return q.fail
	}
	for i, v := range q.lines {
		if !slices.Contains(ids, v.Id) {
			continue
		}
		q.lines[i].Due = until
		switch why {
		case search.PutOffSecond:
			q.lines[i].Failed = 0
		case search.PutOffFailed:
			q.lines[i].Failed = max(v.Failed, 0) + 1
		case search.PutOffFill:
			q.lines[i].Failed = min(v.Failed, 0) - 1
		case search.PutOffHeld:
		default:
			return fmt.Errorf("put off for %d", why)
		}
	}
	return nil
}

func (q *queue) Remove(_ context.Context, ids []pdid.Id) (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.fail != nil {
		return 0, q.fail
	}
	n := len(q.lines)
	q.lines = slices.DeleteFunc(q.lines, func(v search.Stale) bool { return slices.Contains(ids, v.Id) })
	return n - len(q.lines), nil
}

func (q *queue) Count(_ context.Context, now time.Time) (search.QueueCount, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.fail != nil {
		return search.QueueCount{}, q.fail
	}
	out := search.QueueCount{}
	if q.marked {
		out.Unkept = q.mark
	}
	vs := slices.Clone(q.lines)
	slices.SortStableFunc(vs, byKey)
	for _, v := range vs {
		switch {
		case q.due(v, now):
			if out.Due == 0 {
				out.Oldest = v
			}
			out.Due++
		case v.Failed > 0:
			if out.PutOff == 0 {
				out.PutOffOldest = v
			}
			out.PutOff++
			out.PutOffMost = max(out.PutOffMost, v.Failed)
		case v.Failed < 0:
			out.WaitingOnFill++
		default:
			out.Waiting++
		}
	}
	return out, nil
}

func (q *queue) Mark(context.Context) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.fail != nil {
		return q.fail
	}
	at := q.clock().UTC().Truncate(time.Microsecond)
	if !q.marked || at.After(q.mark) {
		q.mark, q.marked = at, true
	}
	return nil
}

// markedAt is the line a server with no engine keeps, written when the
// database's clock said `at`.
func (q *queue) markedAt(at time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.marked || at.After(q.mark) {
		q.mark, q.marked = at, true
	}
}

func (q *queue) Marked(context.Context) (time.Time, bool, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.fail != nil {
		return time.Time{}, false, q.fail
	}
	return q.mark, q.marked, nil
}

func (q *queue) Unmark(_ context.Context, at time.Time) (bool, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.fail != nil {
		return false, q.fail
	}
	if !q.marked || q.mark.After(at) {
		return false, nil
	}
	q.mark, q.marked = time.Time{}, false
	return true, nil
}

// left is every line still in the queue, due or not.
func (q *queue) left() []search.Stale {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Clone(q.lines)
}

// bare is lines as they were put, without what the loop wrote of them.
func bare(vs []search.Stale) []search.Stale {
	out := make([]search.Stale, len(vs))
	for i, v := range vs {
		v.Due, v.Failed = time.Time{}, 0
		out[i] = v
	}
	return out
}

// rows is a search.Rows in memory: what each row is now, and its tenant.
type rows struct {
	mu    sync.Mutex
	types []string
	now   map[pdid.Id]search.Row
	reads int

	// pages is how many pages All has read; onPage, when set, is called
	// before each is read, with its number, and its error is the page's.
	pages  int
	onPage func(page int) error

	// poison is rows whose read fails, and fails any read they are in.
	poison map[pdid.Id]bool
}

func newRows(types ...string) *rows {
	return &rows{types: types, now: map[pdid.Id]search.Row{}}
}

func (r *rows) set(v search.Row) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now[v.Doc.ID] = v
}

func (r *rows) gone(id pdid.Id) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.now, id)
}

func (r *rows) Types() []string { return slices.Clone(r.types) }

func (r *rows) Read(_ context.Context, typ string, ids []pdid.Id) ([]search.Row, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.Contains(r.types, typ) {
		return nil, fmt.Errorf("no type %q", typ)
	}
	r.reads++
	out := []search.Row{}
	for _, id := range ids {
		if r.poison[id] {
			return nil, fmt.Errorf("row %s cannot be read", id)
		}
	}
	for _, id := range ids {
		if v, ok := r.now[id]; ok && v.Doc.Type == typ {
			out = append(out, v)
		}
	}
	return out, nil
}

func (r *rows) Tenant(_ context.Context, typ string, tenant pdid.Id, after pdid.Id, n int) ([]search.Row, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []search.Row{}
	for _, v := range r.now {
		if v.Doc.Type == typ && v.Doc.Tenant == tenant && (after.IsZero() || bytes.Compare(v.Doc.ID[:], after[:]) > 0) {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b search.Row) int { return bytes.Compare(a.Doc.ID[:], b.Doc.ID[:]) })
	return out[:min(n, len(out))], nil
}

func (r *rows) All(_ context.Context, typ string, after pdid.Id, n int) ([]search.Row, error) {
	r.mu.Lock()
	r.pages++
	page, hook := r.pages, r.onPage
	r.mu.Unlock()
	if hook != nil {
		// Outside the lock: what a test does between two pages may be to
		// change a row.
		if err := hook(page); err != nil {
			return nil, err
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.Contains(r.types, typ) {
		return nil, fmt.Errorf("no type %q", typ)
	}
	out := []search.Row{}
	for _, v := range r.now {
		if v.Doc.Type == typ && (after.IsZero() || bytes.Compare(v.Doc.ID[:], after[:]) > 0) {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b search.Row) int { return bytes.Compare(a.Doc.ID[:], b.Doc.ID[:]) })
	return out[:min(n, len(out))], nil
}

func (r *rows) Count(_ context.Context, typ string) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.Contains(r.types, typ) {
		return 0, fmt.Errorf("no type %q", typ)
	}
	n := 0
	for _, v := range r.now {
		if v.Doc.Type == typ && v.Erased.IsZero() {
			n++
		}
	}
	return n, nil
}

// clock is a clock a test moves.
type clock struct {
	mu sync.Mutex
	at time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *clock) move(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
	return c.at
}

var t0 = time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)

// robot is a document of a row of type "robot" in `tenant`, named `alias`, at
// `version`.
func robot(id, tenant pdid.Id, alias string, version time.Time) search.Doc {
	return search.Doc{Type: "robot", ID: id, Tenant: tenant, Version: version, Lines: []search.Line{{Field: 4, Text: search.Fold(alias)}}}
}

// rig is an indexer over a queue, rows and an engine of its own.
type rig struct {
	q   *queue
	r   *rows
	e   *pdtest.SearchEngine
	c   *clock
	x   search.Indexer
	log *lockedWriter
	ctx context.Context
}

// newRig's queue reads the clock its loop does -- one machine, one clock --
// whichever a test gives the loop; a test of clocks apart gives the queue one
// of its own.
func newRig(t *testing.T) *rig {
	g := &rig{r: newRows("robot", "joint"), e: pdtest.NewSearchEngine(t), c: &clock{at: t0}, log: &lockedWriter{w: &bytes.Buffer{}}}
	g.q = &queue{clock: func() time.Time { return g.x.Now() }}
	g.x = search.Indexer{Queue: g.q, Rows: g.r, Engine: g.e, Now: g.c.Now, Every: time.Millisecond, Retry: time.Millisecond,
		Log: slog.New(slog.NewJSONHandler(g.log, nil))}
	g.ctx = t.Context()
	return g
}

type lockedWriter struct {
	mu sync.Mutex
	w  *bytes.Buffer
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.w.Write(p)
}

// String is what was written, read under the lock the loop writes under.
func (w *lockedWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.w.String()
}

// said is each line of the log, as its level and message.
func (g *rig) said() []string {
	out := []string{}
	for _, l := range strings.Split(strings.TrimSpace(g.log.String()), "\n") {
		if l == "" {
			continue
		}
		var v struct{ Level, Msg string }
		if err := json.Unmarshal([]byte(l), &v); err == nil {
			out = append(out, v.Level+" "+v.Msg)
		}
	}
	return out
}

func (g *rig) pass(t *testing.T) int {
	t.Helper()
	n, err := g.x.Pass(g.ctx)
	require.NoError(t, err)
	return n
}

// TestAPassWritesWhatTheRowsAreNow: a line of a row that is there is its
// document, at its version; of a row erased softly, a removal past its own
// version and erasure, and past nothing else; of a row gone, a removal past
// its line and the read. A put's lines are taken out once it is written; a
// removal's are put off by the grace, written once more when they are due
// again, and taken out then; and a pass after that does nothing.
func TestAPassWritesWhatTheRowsAreNow(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	tenant := pdid.New(2)
	live, erased, gone := pdid.New(7), pdid.New(7), pdid.New(7)

	g.r.set(search.Row{Doc: robot(live, tenant, "Arm", t0.Add(-time.Hour))})
	g.r.set(search.Row{Doc: search.Doc{Type: "robot", ID: erased, Version: t0.Add(-time.Minute)}, Erased: t0.Add(-time.Minute)})
	for _, id := range []pdid.Id{live, erased, gone} {
		g.q.put(search.StaleRow, "robot", id, t0.Add(-time.Second))
	}
	// A second line of one row is one read.
	g.q.put(search.StaleRow, "robot", live, t0.Add(-time.Second))

	x.Equal(2, g.pass(t), "the put's two lines")
	x.Len(g.q.left(), 2, "the removals' lines, within their grace")
	x.Equal(1, g.r.reads, "one read of the robots")

	removals := func(ops []search.Op) {
		for _, op := range ops {
			switch op.Doc.ID {
			case erased:
				x.True(op.Remove)
				x.Equal(t0.Add(-time.Minute+time.Microsecond), op.Doc.Version, "past its version and its erasure, and not the clock")
			case gone:
				x.True(op.Remove)
				x.Equal(g.c.Now().Add(time.Microsecond), op.Doc.Version, "past its line and the read")
			}
		}
	}
	ops := g.e.TakeOps()
	x.Len(ops, 3)
	removals(ops)
	d, ok := g.e.Doc("robot", live)
	x.True(ok)
	x.Equal("arm", d.Lines[0].Text)
	x.Equal(t0.Add(-time.Hour), d.Version, "the row's own version")

	x.Zero(g.pass(t), "within the grace: not due, and not read")
	x.Empty(g.e.TakeOps())
	g.c.move(search.DefaultIndexGrace)
	x.Equal(2, g.pass(t), "past it: written once more, and taken out")
	ops = g.e.TakeOps()
	x.Len(ops, 2)
	removals(ops)
	x.Empty(g.q.left())

	x.Zero(g.pass(t), "nothing left to do")
	x.Empty(g.e.TakeOps())
}

// TestARowWithNoVersionIsVersionedWhenItWasRead: a row of an entity with no
// version field is put at the moment it was read, so a later read in this
// process is a later version; and its removal is past that.
func TestARowWithNoVersionIsVersionedWhenItWasRead(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	id := pdid.New(8)

	g.r.set(search.Row{Doc: search.Doc{Type: "joint", ID: id, Lines: []search.Line{{Field: 4, Text: "elbow"}}}})
	g.q.put(search.StaleRow, "joint", id, t0)
	g.pass(t)
	d, ok := g.e.Doc("joint", id)
	x.True(ok)
	x.Equal(t0, d.Version)

	g.c.move(time.Second)
	g.r.set(search.Row{Doc: search.Doc{Type: "joint", ID: id, Lines: []search.Line{{Field: 4, Text: "wrist"}}}})
	g.q.put(search.StaleRow, "joint", id, t0)
	g.pass(t)
	d, ok = g.e.Doc("joint", id)
	x.True(ok)
	x.Equal("wrist", d.Lines[0].Text)
	x.Equal(t0.Add(time.Second), d.Version)

	g.r.set(search.Row{Doc: search.Doc{Type: "joint", ID: id}, Erased: t0})
	g.q.put(search.StaleRow, "joint", id, t0)
	g.pass(t)
	_, ok = g.e.Doc("joint", id)
	x.False(ok, "erased: removed past the put it follows")
}

// TestAnOlderReadNeverReplacesANewerOne: the order of the reads, and not of
// the writes, decides what stays -- driven by hand: one loop reads the row,
// is held before it writes, another reads it changed and writes, and the
// first then writes what it read. And a put and a removal of one row, each
// read before the other lands.
func TestAnOlderReadNeverReplacesANewerOne(t *testing.T) {
	tenant, id := pdid.New(2), pdid.New(7)

	run := func(t *testing.T, first, then func(g *rig), want func(x *require.Assertions, e *pdtest.SearchEngine)) {
		x := require.New(t)
		g := newRig(t)
		first(g)
		g.q.put(search.StaleRow, "robot", id, t0)

		held, release := make(chan struct{}), make(chan struct{})
		a := g.x
		a.Engine = holding{Engine: g.e, held: held, release: release}
		done := make(chan error, 1)
		go func() {
			_, err := a.Pass(g.ctx)
			done <- err
		}()
		<-held // the first loop has read, and is about to write

		then(g)
		g.q.put(search.StaleRow, "robot", id, t0.Add(time.Second))
		g.c.move(time.Second)
		_, err := g.x.Pass(g.ctx) // the second loop reads it changed, and writes first
		x.NoError(err)

		close(release)
		x.NoError(<-done)
		want(x, g.e)
	}

	t.Run("put after put", func(t *testing.T) {
		run(t,
			func(g *rig) { g.r.set(search.Row{Doc: robot(id, tenant, "old", t0)}) },
			func(g *rig) { g.r.set(search.Row{Doc: robot(id, tenant, "new", t0.Add(time.Second))}) },
			func(x *require.Assertions, e *pdtest.SearchEngine) {
				d, ok := e.Doc("robot", id)
				x.True(ok)
				x.Equal("new", d.Lines[0].Text, "the older read landed last, and was dropped")
			})
	})
	t.Run("put read before a removal, landing after it", func(t *testing.T) {
		run(t,
			func(g *rig) { g.r.set(search.Row{Doc: robot(id, tenant, "old", t0)}) },
			func(g *rig) { g.r.gone(id) },
			func(x *require.Assertions, e *pdtest.SearchEngine) {
				_, ok := e.Doc("robot", id)
				x.False(ok, "a put from before the removal does not bring the row back")
			})
	})
	t.Run("put read before an erasure, landing after it", func(t *testing.T) {
		run(t,
			func(g *rig) { g.r.set(search.Row{Doc: robot(id, tenant, "old", t0)}) },
			func(g *rig) {
				g.r.set(search.Row{Doc: search.Doc{Type: "robot", ID: id, Version: t0.Add(time.Second)}, Erased: t0.Add(time.Second)})
			},
			func(x *require.Assertions, e *pdtest.SearchEngine) {
				_, ok := e.Doc("robot", id)
				x.False(ok)
			})
	})
	t.Run("removal read before a restore, landing after it", func(t *testing.T) {
		run(t,
			func(g *rig) { g.r.gone(id) },
			func(g *rig) { g.r.set(search.Row{Doc: robot(id, tenant, "back", t0.Add(2*time.Second))}) },
			func(x *require.Assertions, e *pdtest.SearchEngine) {
				d, ok := e.Doc("robot", id)
				x.True(ok, "a row put back with a new version stays put back")
				x.Equal("back", d.Lines[0].Text)
			})
	})
}

// holding is an engine whose writes wait until they are let go, having said
// they are waiting.
type holding struct {
	search.Engine
	held, release chan struct{}
}

func (h holding) Write(ctx context.Context, ops []search.Op) error {
	close(h.held)
	<-h.release
	return h.Engine.Write(ctx, ops)
}

// TestTheSameBatchTwiceAndTwoLoopsLeaveOneIndex: a batch done twice -- its
// lines put back as a pass that failed leaves them -- and two loops over one
// queue at once leave what one loop leaves.
func TestTheSameBatchTwiceAndTwoLoopsLeaveOneIndex(t *testing.T) {
	x := require.New(t)
	tenant := pdid.New(2)
	ids := []pdid.Id{}
	setup := func(g *rig) {
		for i := range 40 {
			id := pdid.New(7)
			ids = append(ids, id)
			switch i % 4 {
			case 0:
				g.r.set(search.Row{Doc: search.Doc{Type: "robot", ID: id, Version: t0}, Erased: t0})
			case 1:
			default:
				g.r.set(search.Row{Doc: robot(id, tenant, fmt.Sprintf("arm-%02d", i), t0)})
			}
			g.q.put(search.StaleRow, "robot", id, t0)
		}
	}

	once := newRig(t)
	setup(once)
	once.pass(t)
	want := once.e.Docs()
	x.NotEmpty(want)

	twice := newRig(t)
	ids = nil
	setup(twice)
	lines := twice.q.left()
	twice.pass(t)
	twice.q.lines = lines
	twice.pass(t)
	x.Equal(docsOf(want), docsOf(twice.e.Docs()), "the same batch twice")

	two := newRig(t)
	ids = nil
	setup(two)
	other := two.x
	other.Batch = 7
	both := func() {
		var wg sync.WaitGroup
		for _, x := range []search.Indexer{two.x, other} {
			wg.Go(func() {
				for {
					n, err := x.Pass(two.ctx)
					if err != nil || n == 0 {
						return
					}
				}
			})
		}
		wg.Wait()
	}
	both()
	x.Len(two.q.left(), 20, "the removals' lines, put off for their grace")
	two.c.move(search.DefaultIndexGrace)
	both()
	x.Empty(two.q.left())
	x.Equal(docsOf(want), docsOf(two.e.Docs()), "two loops at once")
}

// docsOf is what a document says, without the identifier each test minted.
func docsOf(vs []search.Doc) []string {
	out := []string{}
	for _, v := range vs {
		out = append(out, fmt.Sprintf("%s %s %v", v.Type, v.Version.Format(time.RFC3339Nano), v.Lines))
	}
	slices.Sort(out)
	return out
}

// TestWhenTheEngineDoesNotAnswer: a pass that cannot write leaves every line
// in the queue; the loop does not end, waits longer each time, says so when it
// begins, once a minute while it lasts and when it ends; and once the engine
// answers, the queue drains. A panic in the engine is a failure like any.
func TestWhenTheEngineDoesNotAnswer(t *testing.T) {
	for _, how := range []struct {
		what string
		fail func(e *pdtest.SearchEngine)
	}{
		{"an error", func(e *pdtest.SearchEngine) { e.OnWrite().Fail(errors.New("connection refused")) }},
		{"a panic", func(e *pdtest.SearchEngine) { e.OnWrite().Panic("arm") }},
	} {
		t.Run(how.what, func(t *testing.T) {
			x := require.New(t)
			g := newRig(t)
			tenant, id := pdid.New(2), pdid.New(7)
			g.r.set(search.Row{Doc: robot(id, tenant, "arm", t0)})
			g.q.put(search.StaleRow, "robot", id, t0)
			how.fail(g.e)

			// The clock moves five seconds each time it is read, three times a
			// pass: a minute is four passes.
			passes := 0
			g.x.Now = func() time.Time { return g.c.move(5 * time.Second) }
			g.e.OnWrite().Before(func(context.Context) error {
				passes++
				return nil
			})

			ctx, cancel := context.WithCancel(g.ctx)
			ended := make(chan error, 1)
			go func() { ended <- g.x.Spin(ctx) }()

			x.Eventually(func() bool { return countSaid(g, "still not kept current") >= 2 }, 10*time.Second, time.Millisecond)
			x.Len(g.q.left(), 1, "the line waits")
			_, ok := g.e.Doc("robot", id)
			x.False(ok)
			select {
			case err := <-ended:
				t.Fatalf("the loop ended: %v", err)
			default:
			}

			g.e.OnWrite().Heal()
			x.Eventually(func() bool { return len(g.q.left()) == 0 }, 10*time.Second, time.Millisecond, "the queue drains")
			_, ok = g.e.Doc("robot", id)
			x.True(ok)
			x.Eventually(func() bool { return countSaid(g, "kept current again") == 1 }, 10*time.Second, time.Millisecond)

			cancel()
			x.NoError(<-ended, "a loop told to stop is not a failure")

			said := g.said()
			x.Equal("WARN search: the index is not kept current; what changed waits in the queue", said[slicesIndex(said, "not kept current")])
			x.Equal(1, countSaid(g, "the index is not kept current"), "said once as it begins")
			x.LessOrEqual(countSaid(g, "still not kept current"), passes/3, "once a minute, which is four passes, and not at every one")
		})
	}
}

func countSaid(g *rig, part string) int {
	n := 0
	for _, v := range g.said() {
		if strings.Contains(v, part) {
			n++
		}
	}
	return n
}

func slicesIndex(vs []string, part string) int {
	return slices.IndexFunc(vs, func(v string) bool { return strings.Contains(v, part) })
}

// TestAWholeTenant: taken out, every document of it goes and another
// tenant's stay, in one call the engine is asked, and once more a grace later
// as the line is taken out; with an engine that cannot, but can make its index
// again, the index is made again once the line is past its grace; with an
// engine that can do neither, the line is put off a minute at a time, holding
// up nothing behind it, said as an error and counted, and the documents stay.
// Put back, every row of it is written again, a page at a time, its erased
// rows as removals; and a tenant taken out and put back in one batch ends put
// back -- after the second removal too, which the line putting it back waits
// for and is done again after.
func TestAWholeTenant(t *testing.T) {
	gone, kept := pdid.New(2), pdid.New(2)
	fill := func(t *testing.T, g *rig, n int) {
		for i := range n {
			for _, tenant := range []pdid.Id{gone, kept} {
				id := pdid.New(7)
				g.r.set(search.Row{Doc: robot(id, tenant, fmt.Sprintf("arm-%d", i), t0)})
				g.q.put(search.StaleRow, "robot", id, t0)
			}
		}
		g.pass(t)
	}
	in := func(e *pdtest.SearchEngine, tenant pdid.Id) int {
		n := 0
		for _, d := range e.Docs() {
			if d.Tenant == tenant {
				n++
			}
		}
		return n
	}

	t.Run("erased", func(t *testing.T) {
		x := require.New(t)
		g := newRig(t)
		fill(t, g, 3)
		x.Equal(3, in(g.e, gone))

		g.q.put(search.StaleTenantErased, "", gone, t0)
		x.Zero(g.pass(t), "within its grace")
		x.Zero(in(g.e, gone))
		x.Equal(3, in(g.e, kept))
		x.Equal([]pdid.Id{gone}, g.e.RemovedTenants())
		g.c.move(search.DefaultIndexGrace)
		x.Equal(1, g.pass(t))
		x.Equal([]pdid.Id{gone, gone}, g.e.RemovedTenants(), "done again as it is taken out")
	})

	// What a tenant taken out whole is: its rows gone with it.
	erase := func(g *rig, tenant pdid.Id) {
		g.r.mu.Lock()
		defer g.r.mu.Unlock()
		for id, v := range g.r.now {
			if v.Doc.Tenant == tenant {
				delete(g.r.now, id)
			}
		}
	}

	t.Run("erased, by an engine that can only make its index again", func(t *testing.T) {
		x := require.New(t)
		g := newRig(t)
		g.x.Shape = "s1"
		g.e.Made("s1")
		fill(t, g, 3)
		g.x.Engine = struct {
			search.Engine
			search.Reindexer
		}{g.e, g.e}

		erase(g, gone)
		g.q.put(search.StaleTenantErased, "", gone, t0)
		x.Zero(g.pass(t), "within its grace: nothing yet")
		x.Zero(g.e.Begun())
		x.Equal(3, in(g.e, gone))
		b, err := g.x.Behind(g.ctx)
		x.NoError(err)
		x.Equal(search.Behind{Waiting: 1}, b, "waiting, and not put off for failing")

		g.c.move(search.DefaultIndexGrace)
		x.Equal(1, g.pass(t), "made again, and taken out")
		x.Equal(1, g.e.Begun())
		x.Zero(in(g.e, gone), "the new index is of the rows, and the tenant has none")
		x.Equal(3, in(g.e, kept))
	})

	t.Run("erased, by an engine that can do neither", func(t *testing.T) {
		x := require.New(t)
		g := newRig(t)
		g.x.Shape = "s1"
		fill(t, g, 3)
		g.x.Engine = struct{ search.Engine }{g.e}

		erase(g, gone)
		line := g.q.put(search.StaleTenantErased, "", gone, t0)
		after := pdid.New(7)
		g.r.set(search.Row{Doc: robot(after, kept, "after", t0)})
		g.q.put(search.StaleRow, "robot", after, t0)
		x.Equal(1, g.pass(t), "what came after it done and taken out")
		x.Equal([]search.Stale{line}, bare(g.q.left()), "the line is put off")
		_, ok := g.e.Doc("robot", after)
		x.True(ok)
		x.Equal(3, in(g.e, gone), "its documents stay")
		x.Contains(g.said(), "ERROR search: a tenant was taken out of the deployment whole, and the engine can neither take out its documents "+
			"nor make its index again: its documents stay in the index, and its line in the queue, until an operator removes them")
		b, err := g.x.Behind(g.ctx)
		x.NoError(err)
		x.Equal(search.Behind{PutOff: 1, PutOffOldest: t0, PutOffMost: 1}, b, "counted as put off")
		g.c.move(time.Minute)
		x.Zero(g.pass(t), "and a minute later, put off again")
		x.Equal(2, countSaid(g, "ERROR search: a tenant was taken out of the deployment whole"))
		b, err = g.x.Behind(g.ctx)
		x.NoError(err)
		x.Equal(2, b.PutOffMost)
	})

	t.Run("restored", func(t *testing.T) {
		x := require.New(t)
		g := newRig(t)
		n := 1203 // three pages
		for i := range n {
			id := pdid.New(7)
			if i%100 == 0 {
				g.r.set(search.Row{Doc: search.Doc{Type: "robot", ID: id, Tenant: gone, Version: t0}, Erased: t0})
				continue
			}
			g.r.set(search.Row{Doc: robot(id, gone, fmt.Sprintf("arm-%d", i), t0)})
		}
		g.q.put(search.StaleTenantRestored, "", gone, t0)
		x.Equal(1, g.pass(t))
		x.Equal(n-13, in(g.e, gone), "every row of it, past its first page")
		removed := 0
		for _, op := range g.e.Ops() {
			if op.Remove {
				removed++
			}
		}
		x.Equal(13, removed, "an erased row is a removal")
	})

	t.Run("a row's removal read after the tenant went, and the tenant put back", func(t *testing.T) {
		// A line written before the tenant was taken out, taken after: the
		// row is gone, so it is removed, past now. Taking the tenant out
		// forgets that removal, and the row put back at the version it had
		// is found again.
		x := require.New(t)
		g := newRig(t)
		id := pdid.New(7)
		g.r.set(search.Row{Doc: robot(id, gone, "arm", t0.Add(-time.Hour))})
		g.q.put(search.StaleRow, "robot", id, t0)
		g.pass(t)
		g.r.gone(id)
		g.q.put(search.StaleRow, "robot", id, t0)
		g.pass(t)
		_, ok := g.e.Doc("robot", id)
		x.False(ok)

		g.q.put(search.StaleTenantErased, "", gone, t0)
		g.r.set(search.Row{Doc: robot(id, gone, "arm", t0.Add(-time.Hour))})
		g.q.put(search.StaleTenantRestored, "", gone, t0)
		g.pass(t)
		_, ok = g.e.Doc("robot", id)
		x.True(ok, "put back with its tenant")
	})

	t.Run("erased and restored in one batch", func(t *testing.T) {
		x := require.New(t)
		g := newRig(t)
		fill(t, g, 2)
		g.q.put(search.StaleTenantErased, "", gone, t0)
		g.q.put(search.StaleTenantRestored, "", gone, t0)
		x.Zero(g.pass(t), "the removal is put off for its grace, and the put back until it is due")
		x.Equal(2, in(g.e, gone), "put back")
		x.Equal([]pdid.Id{gone}, g.e.RemovedTenants())
		g.c.move(search.DefaultIndexGrace)
		x.Equal(1, g.pass(t), "the second removal, and the put back done again after it")
		x.Equal([]pdid.Id{gone, gone}, g.e.RemovedTenants())
		x.Equal(2, in(g.e, gone), "and put back")
		g.c.move(time.Minute)
		x.Equal(1, g.pass(t), "and once more a minute after the removal's line was taken out")
		x.Equal(2, in(g.e, gone))
		x.Empty(g.q.left())
	})
}

// TestLinesThisBuildCannotDo: a line of a kind it does not know is put off a
// minute at a time, for a build that does, and counted; one of a type it does
// not search is taken out, and said.
func TestLinesThisBuildCannotDo(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	unknown := g.q.put(search.StaleKind(9), "robot", pdid.New(7), t0)
	g.q.put(search.StaleRow, "cell", pdid.New(9), t0)

	x.Equal(1, g.pass(t))
	x.Equal([]search.Stale{unknown}, bare(g.q.left()))
	x.Contains(g.said(), "WARN search: a line of a type this build does not search; taken out")
	b, err := g.x.Behind(g.ctx)
	x.NoError(err)
	x.Equal(search.Behind{PutOff: 1, PutOffOldest: t0, PutOffMost: 1}, b)

	x.Zero(g.pass(t), "not due again within the minute")
	g.c.move(time.Minute)
	x.Zero(g.pass(t), "and put off again after it")
	b, err = g.x.Behind(g.ctx)
	x.NoError(err)
	x.Equal(2, b.PutOffMost)
}

// TestBehind: how many lines are due and how old the oldest is.
func TestBehind(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	b, err := g.x.Behind(g.ctx)
	x.NoError(err)
	x.Equal(search.Behind{}, b)
	x.Zero(b.Age(t0))

	g.q.put(search.StaleRow, "robot", pdid.New(7), t0.Add(-time.Hour))
	g.q.put(search.StaleRow, "robot", pdid.New(7), t0)
	b, err = g.x.Behind(g.ctx)
	x.NoError(err)
	x.Equal(2, b.Due)
	x.Equal(time.Hour, b.Age(t0))
}

// TestAnIndexerWithoutItsPartsGivesUp: and so ends the process, as a
// deployment that names an engine and keeps no index of it is one nothing
// else would say.
func TestAnIndexerWithoutItsPartsGivesUp(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	for _, v := range []search.Indexer{
		{Rows: g.r, Engine: g.e},
		{Queue: g.q, Engine: g.e},
		{Queue: g.q, Rows: g.r},
	} {
		x.Error(v.Spin(g.ctx))
	}
	x.Equal(search.IndexerName, g.x.SpinName())
}

// TestRefreshWritesAndLeavesTheQueue: the rows lines name, written as a pass
// writes them, and the lines left for the pass, which writes the same again.
func TestRefreshWritesAndLeavesTheQueue(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	tenant, id := pdid.New(2), pdid.New(7)
	g.r.set(search.Row{Doc: robot(id, tenant, "arm", t0)})
	line := g.q.put(search.StaleRow, "robot", id, t0)

	x.NoError(g.x.Refresh(g.ctx, []search.Stale{line}))
	d, ok := g.e.Doc("robot", id)
	x.True(ok)
	x.Equal([]search.Stale{line}, g.q.left())

	g.pass(t)
	again, ok := g.e.Doc("robot", id)
	x.True(ok)
	x.Equal(d, again)
	x.Empty(g.q.left())
}
