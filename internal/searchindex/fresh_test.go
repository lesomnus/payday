package searchindex_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/search"
)

// What a call wrote, indexed before it answers (payday#379): search.Fresh
// around a handler that notes rows as the generated recorder does, against
// the rig's rows and pdtest's engine. The test app holds the same through its
// gRPC chain and its own servers.

var freshInfo = &grpc.UnaryServerInfo{FullMethod: "/app.RobotService/Add"}

// call is one call through `f`, whose handler notes `ids` of robots and
// answers `err`; it answers what the call answered and how long it took.
func call(ctx context.Context, f search.Fresh, err error, ids ...pdid.Id) (any, error, time.Duration) {
	began := time.Now()
	res, e := f.Unary()(ctx, "req", freshInfo, func(ctx context.Context, req any) (any, error) {
		for _, id := range ids {
			search.Note(ctx, "robot", id)
		}
		return "res", err
	})
	return res, e, time.Since(began)
}

// TestFreshIndexesWhatACallWroteBeforeItAnswers: the rows a call noted are in
// the engine when it answers, as they are now, and their lines are left for
// the loop; a note outside a call is nothing.
func TestFreshIndexesWhatACallWroteBeforeItAnswers(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	tenant, id, gone := pdid.New(2), pdid.New(7), pdid.New(7)
	g.r.set(search.Row{Doc: robot(id, tenant, "arm", t0)})
	line := g.q.put(search.StaleRow, "robot", id, t0)

	search.Note(g.ctx, "robot", id) // no call: nowhere to note into
	x.Empty(g.e.Ops())

	res, err, _ := call(g.ctx, search.Fresh{Indexer: g.x}, nil, id, gone, id)
	x.NoError(err)
	x.Equal("res", res)
	d, ok := g.e.Doc("robot", id)
	x.True(ok)
	x.Equal([]string{"arm"}, texts(d))
	ops := g.e.Ops()
	x.Len(ops, 2, "a row noted twice is one read and one write; a row that is not there, its removal")
	x.True(ops[1].Remove)
	x.Equal([]search.Stale{line}, g.q.left(), "the queue is the loop's")
}

// TestFreshIndexesNothingOfACallThatFailed: a handler's error is what the call
// answers, and nothing it noted is written -- not even a removal of a row it
// would have added.
func TestFreshIndexesNothingOfACallThatFailed(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	id := pdid.New(7)
	g.r.set(search.Row{Doc: robot(id, pdid.New(2), "arm", t0)})

	refused := errors.New("refused")
	_, err, _ := call(g.ctx, search.Fresh{Indexer: g.x}, refused, id)
	x.ErrorIs(err, refused)
	x.Empty(g.e.Ops())
}

// TestFreshIsNeverTheCallsFailure: an engine that fails, panics, takes longer
// than the wait or ignores its context costs the call at most the wait, and
// the call answers what its handler did; the log says so, and the loop writes
// the row after.
func TestFreshIsNeverTheCallsFailure(t *testing.T) {
	const wait = 50 * time.Millisecond
	for _, how := range []struct {
		what  string
		fail  func(g *rig, release <-chan struct{})
		slow  bool
		panic bool
	}{
		{"an error", func(g *rig, _ <-chan struct{}) { g.e.OnWrite().Fail(errors.New("connection refused")) }, false, false},
		{"a panic", func(g *rig, _ <-chan struct{}) { g.e.OnWrite().Panic("arm") }, false, true},
		{"too slow", func(g *rig, _ <-chan struct{}) { g.e.OnWrite().Delay(time.Minute) }, true, false},
		{"deaf to its context", func(g *rig, release <-chan struct{}) {
			g.e.OnWrite().Before(func(context.Context) error { <-release; return nil })
		}, true, false},
	} {
		t.Run(how.what, func(t *testing.T) {
			x := require.New(t)
			g := newRig(t)
			id := pdid.New(7)
			g.r.set(search.Row{Doc: robot(id, pdid.New(2), "arm", t0)})
			g.q.put(search.StaleRow, "robot", id, t0)
			release := make(chan struct{})
			how.fail(g, release)

			res, err, took := call(g.ctx, search.Fresh{Indexer: g.x, Wait: wait}, nil, id)
			x.NoError(err)
			x.Equal("res", res)
			x.Less(took, wait+time.Second, "the answer waits no longer than the wait")
			if how.slow {
				x.GreaterOrEqual(took, wait)
			}
			x.Equal(1, countSaid(g, "what a call wrote waits for the loop"))
			_, ok := g.e.Doc("robot", id)
			x.False(ok)

			close(release)
			g.e.OnWrite().Heal()
			g.pass(t)
			_, ok = g.e.Doc("robot", id)
			x.True(ok, "the loop writes it")
		})
	}
}

// TestFreshWaitsNoLongerThanTheCallsDeadline: a deadline sooner than the wait
// is the bound, and one already passed is no wait at all.
func TestFreshWaitsNoLongerThanTheCallsDeadline(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	id := pdid.New(7)
	g.r.set(search.Row{Doc: robot(id, pdid.New(2), "arm", t0)})
	g.e.OnWrite().Delay(time.Minute)

	ctx, cancel := context.WithTimeout(g.ctx, 50*time.Millisecond)
	defer cancel()
	_, err, took := call(ctx, search.Fresh{Indexer: g.x, Wait: time.Minute}, nil, id)
	x.NoError(err)
	x.Less(took, 10*time.Second)
	x.GreaterOrEqual(took, 40*time.Millisecond)
}

// TestFreshLeavesACallThatWroteMoreThanItsMostToTheLoop: past Most rows,
// none of them is written -- not the first Most, which would be a save found
// in part -- and at Most, all are.
func TestFreshLeavesACallThatWroteMoreThanItsMostToTheLoop(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	tenant := pdid.New(2)
	ids := []pdid.Id{}
	for i := range 3 {
		id := pdid.New(7)
		g.r.set(search.Row{Doc: robot(id, tenant, fmt.Sprintf("arm-%d", i), t0)})
		ids = append(ids, id)
	}

	_, err, _ := call(g.ctx, search.Fresh{Indexer: g.x, Most: 2}, nil, ids...)
	x.NoError(err)
	x.Empty(g.e.Ops(), "three rows, two at most: none")

	_, err, _ = call(g.ctx, search.Fresh{Indexer: g.x, Most: 3}, nil, ids...)
	x.NoError(err)
	x.Len(g.e.Docs(), 3)
}

// texts is what a document says, a line each.
func texts(d search.Doc) []string {
	out := []string{}
	for _, l := range d.Lines {
		out = append(out, l.Text)
	}
	return out
}

// What a call wrote is one app's, as its frame is: a server of another app in
// the same process, entered with the context of this app's call, notes its
// rows to nobody, and this app's index is not asked about them.
func TestFreshIsOneAppsCall(t *testing.T) {
	x := require.New(t)
	g := newRig(t)
	tenant, id := pdid.New(2), pdid.New(7)
	g.r.set(search.Row{Doc: robot(id, tenant, "arm", t0)})

	ctx := frame.Serving(g.ctx, "app")
	_, err := search.Fresh{Indexer: g.x}.Unary()(ctx, "req", freshInfo, func(ctx context.Context, req any) (any, error) {
		search.Note(frame.For(ctx, "other"), "robot", id)
		return "res", nil
	})
	x.NoError(err)
	x.Empty(g.e.Ops(), "the other app's row was indexed by this app's call")

	// This app's own, as ever.
	_, err = search.Fresh{Indexer: g.x}.Unary()(ctx, "req", freshInfo, func(ctx context.Context, req any) (any, error) {
		search.Note(frame.For(ctx, "app"), "robot", id)
		return "res", nil
	})
	x.NoError(err)
	x.NotEmpty(g.e.Ops())
}
