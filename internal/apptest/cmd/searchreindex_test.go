package cmd_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/config/searchtest"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/resource"
	"github.com/lesomnus/payday/search"
	"github.com/lesomnus/payday/spin"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/cmd"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// What a call wrote, in the index before it answers, and the index made again
// (payday#379): through this app's own chain, servers and database, with
// pdtest's engine named in configuration.

// TestASavedRowIsFoundAtOnce: a row saved over the wire is found by the search
// that follows, with no loop running and its line still in the queue; with
// the interceptor off, it is found only once a pass has taken the line.
func TestASavedRowIsFoundAtOnce(t *testing.T) {
	x := require.New(t)
	b, ctx, e := keptIndex(t)
	e.Made(b.Index.Shape)
	x.NotNil(b.Fresh, "a deployment with an engine indexes what a call wrote before it answers")
	as := b.travels(ctx)
	tenant := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()

	conn := pdtest.Serve(t, b.grpc(t))
	_, err := app.NewRobotServiceClient(conn).Add(as, app.RobotAddRequest_builder{Tenant: tenant, Alias: "zz-saved"}.Build())
	x.NoError(err)
	e.TakeQueries()
	res, err := pdpb.NewResourceServiceClient(conn).Search(as, searchFor("zz-saved"))
	x.NoError(err)
	x.Equal([]string{"zz-saved"}, foundNames(t, res), "found at once")
	x.NotEmpty(e.TakeQueries(), "by the index, and not by the Lists")
	x.Equal(1, inQueue(t, ctx, b), "and its line is the loop's still")

	b.Fresh = nil
	conn = pdtest.Serve(t, b.grpc(t))
	_, err = app.NewRobotServiceClient(conn).Add(as, app.RobotAddRequest_builder{Tenant: tenant, Alias: "zz-later"}.Build())
	x.NoError(err)
	res, err = pdpb.NewResourceServiceClient(conn).Search(as, searchFor("zz-later"))
	x.NoError(err)
	x.Empty(foundNames(t, res), "without it, not before a pass")
	x.NotEmpty(e.TakeQueries(), "the index was asked, and had it not")
	drain(t, ctx, *b.Index)
	res, err = pdpb.NewResourceServiceClient(conn).Search(as, searchFor("zz-later"))
	x.NoError(err)
	x.Equal([]string{"zz-later"}, foundNames(t, res))

	b.Fresh = &search.Fresh{Indexer: *b.Index}
	_, err = app.NewRobotServiceClient(pdtest.Serve(t, b.grpc(t))).Add(as, app.RobotAddRequest_builder{Tenant: tenant, Alias: "zz-again"}.Build())
	x.NoError(err)
	_, ok := e.Doc("robot", idOfAlias(t, ctx, b, "zz-again"))
	x.True(ok)
}

// idOfAlias is the robot of `alias`.
func idOfAlias(t *testing.T, ctx context.Context, b *built, alias string) pdid.Id {
	t.Helper()
	for _, v := range b.Ent.Robot.Query().AllX(ctx) {
		if v.Alias == alias {
			return pdid.Id(v.Id)
		}
	}
	t.Fatalf("no robot %q", alias)
	return pdid.Nil
}

// through is a call of `method` through `f` alone, whose handler is `h`.
func through(ctx context.Context, f *search.Fresh, method string, h func(ctx context.Context) (any, error)) (any, error, time.Duration) {
	began := time.Now()
	res, err := f.Unary()(ctx, nil, &grpc.UnaryServerInfo{FullMethod: method}, func(ctx context.Context, _ any) (any, error) { return h(ctx) })
	return res, err, time.Since(began)
}

// TestASaveIsNeverFailedByTheEngine: an engine that fails, panics or takes
// longer than the wait costs a save at most the wait, and the save answers
// as it would have; the next pass indexes it.
func TestASaveIsNeverFailedByTheEngine(t *testing.T) {
	for _, how := range []struct {
		what string
		tell func(e *pdtest.SearchEngine)
	}{
		{"failing", func(e *pdtest.SearchEngine) { e.OnWrite().Fail(errors.New("connection refused")) }},
		{"panicking", func(e *pdtest.SearchEngine) { e.OnWrite().Panic("arm") }},
		{"slow", func(e *pdtest.SearchEngine) { e.OnWrite().Delay(time.Minute) }},
	} {
		t.Run(how.what, func(t *testing.T) {
			x := require.New(t)
			b, ctx, e := keptIndex(t)
			e.Made(b.Index.Shape)
			b.Fresh.Wait = 100 * time.Millisecond
			how.tell(e)

			conn := pdtest.Serve(t, b.grpc(t))
			began := time.Now()
			v, err := app.NewRobotServiceClient(conn).Add(b.travels(ctx), app.RobotAddRequest_builder{
				Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "zz-saved",
			}.Build())
			x.NoError(err)
			x.Less(time.Since(began), 5*time.Second)
			id := idOf(t, v.GetId())
			_, ok := e.Doc("robot", id)
			x.False(ok)

			e.Heal()
			drain(t, ctx, *b.Index)
			_, ok = e.Doc("robot", id)
			x.True(ok, "the next pass")
		})
	}
}

// TestARolledBackOrRefusedWriteIsNeverIndexed: a call refused, and an AddMany
// that wrote five hundred rows -- each noted -- and was rolled back when its
// last failed: not one op reaches the engine. And a call that wrote more rows
// than Fresh's most leaves them all to the loop.
func TestARolledBackOrRefusedWriteIsNeverIndexed(t *testing.T) {
	x := require.New(t)
	b, ctx, e := keptIndex(t)
	e.Made(b.Index.Shape)
	as := b.as(ctx)

	_, err, _ := through(as, b.Fresh, app.RobotService_Add_FullMethodName, func(ctx context.Context) (any, error) {
		return b.Walled.Robot().Add(ctx, app.RobotAddRequest_builder{
			Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "Not An Alias!!",
		}.Build())
	})
	x.Error(err)
	x.Empty(e.Ops(), "refused")

	b.robot(t, ctx, b.Tenant, "arm-500")
	drain(t, ctx, *b.Index)
	e.Reset()
	aliases := make([]string, 501)
	for i := range aliases {
		aliases[i] = fmt.Sprintf("arm-%03d", i)
	}
	_, err, _ = through(as, b.Fresh, app.RobotService_AddMany_FullMethodName, func(ctx context.Context) (any, error) {
		return b.Walled.Robot().AddMany(ctx, robots(b.Tenant, aliases...))
	})
	x.Equal(codes.AlreadyExists, status.Code(err))
	x.Empty(e.Ops(), "rolled back: nothing, not even a removal")
	x.Equal(1, b.Ent.Robot.Query().CountX(ctx))

	f := *b.Fresh
	f.Most = 1
	_, err, _ = through(as, &f, app.RobotService_AddMany_FullMethodName, func(ctx context.Context) (any, error) {
		return b.Walled.Robot().AddMany(ctx, robots(b.Tenant, "lift-01", "lift-02"))
	})
	x.NoError(err)
	x.Empty(e.Ops(), "two rows, one at most: the loop's, all of them")
	drain(t, ctx, *b.Index)
	x.Len(slices.DeleteFunc(e.Docs(), func(d search.Doc) bool { return d.Type != "robot" }), 3)

	f.Most = 2
	_, err, _ = through(as, &f, app.RobotService_AddMany_FullMethodName, func(ctx context.Context) (any, error) {
		return b.Walled.Robot().AddMany(ctx, robots(b.Tenant, "lift-03", "lift-04"))
	})
	x.NoError(err)
	x.Len(slices.DeleteFunc(e.Docs(), func(d search.Doc) bool { return d.Type != "robot" }), 5, "two at most: both")
}

// TestAWriteBeneathTheServersInACallIsIndexedToo: `pd.Record` inside a call --
// an RPC of the app's own that writes beneath the servers -- notes its rows
// as the recorder does.
func TestAWriteBeneathTheServersInACallIsIndexedToo(t *testing.T) {
	x := require.New(t)
	b, ctx, e := keptIndex(t)
	e.Made(b.Index.Shape)
	id := idOf(t, b.robot(t, ctx, b.Tenant, "arm-01"))
	drain(t, ctx, *b.Index)

	at := time.Now().UTC().Truncate(time.Microsecond)
	_, err, _ := through(b.as(ctx), b.Fresh, "/test/Fix", func(ctx context.Context) (any, error) {
		x.NoError(b.Ent.Robot.UpdateOneId(id.Uuid()).SetAlias("arm-21").SetDateUpdated(at).Exec(ctx))
		return pd.Record(ctx, b.Ent, b.Contents, "/test/Fix", []pdid.Id{id})
	})
	x.NoError(err)
	d, ok := e.Doc("robot", id)
	x.True(ok)
	x.Equal([]string{"arm-21"}, texts(d))
}

// holdFill makes the engine stop at the first write to a new index until
// `release` is closed, and closes `in` when it does.
func holdFill(e *pdtest.SearchEngine) (in, release chan struct{}) {
	in, release = make(chan struct{}), make(chan struct{})
	n := 0
	var mu sync.Mutex
	e.OnFill().Before(func(context.Context) error {
		mu.Lock()
		n++
		first := n == 2 // the first is Begin
		mu.Unlock()
		if first {
			close(in)
			<-release
		}
		return nil
	})
	return in, release
}

// TestAReindexWhileTheAppIsWrittenTo: while a new index fills, a search is
// answered from the old one; a robot the fill had read and then renamed, one
// it had read and then erased, and a thing written before the fill reached its
// type are, after the swap, as the rows are; and what the old index held that
// no row says is gone.
func TestAReindexWhileTheAppIsWrittenTo(t *testing.T) {
	x := require.New(t)
	b, ctx, e := keptIndex(t)
	as := b.as(ctx)
	renamed := idOf(t, b.robot(t, ctx, b.Tenant, "zz-before"))
	erased := idOf(t, b.robot(t, ctx, b.Tenant, "zz-erased"))
	drain(t, ctx, *b.Index)
	stale := pdid.New(pd.RobotDomain)
	x.NoError(e.Write(ctx, []search.Op{search.Put(search.Doc{Type: "robot", ID: stale, Tenant: b.Tenant, Version: time.Now(),
		Lines: []search.Line{{Field: search.IDField, Text: search.ID(stale)}, {Field: 4, Text: "zz-stale"}}})}))
	srv, err := b.Resources(ctx, cmd0)
	x.NoError(err)
	found := func() []string {
		t.Helper()
		res, err := srv.Search(as, searchFor("zz"))
		x.NoError(err)
		x.NotEmpty(e.TakeQueries(), "answered by the index, and not by the Lists")
		names := foundNames(t, res)
		slices.Sort(names)
		return names
	}
	x.Equal([]string{"zz-before", "zz-erased"}, found(), "the stale document is no row, and shows nothing")

	in, release := holdFill(e)
	done := make(chan error, 1)
	go func() { _, err := b.Index.Reindex(ctx); done <- err }()
	<-in

	// The robots have been read into the new index; the things not yet.
	_, err = b.Walled.Robot().Patch(as, app.RobotPatchRequest_builder{
		Ref: app.RobotRef_builder{Id: renamed.Bytes()}.Build(), Alias: new("zz-after"), DateUpdatedForce: new(true),
	}.Build())
	x.NoError(err)
	_, err = b.Walled.Robot().Erase(as, app.RobotRef_builder{Id: erased.Bytes()}.Build())
	x.NoError(err)
	thing, err := b.Ungated.Thing().Add(ctx, app.ThingAddRequest_builder{Alias: "zz-thing"}.Build())
	x.NoError(err)
	drain(t, ctx, *b.Index)
	x.Equal([]string{"zz-after", "zz-thing"}, found(), "answered while it fills, by the old index")

	close(release)
	x.NoError(<-done)
	x.Equal([]string{"zz-after", "zz-thing"}, found())
	_, ok := e.Doc("robot", stale)
	x.False(ok, "the old index's stale document is gone")
	_, ok = e.Doc("robot", erased)
	x.False(ok)
	_, ok = e.Doc("thing", idOf(t, thing.GetId()))
	x.True(ok)
	st, err := e.IndexState(ctx)
	x.NoError(err)
	x.Equal(b.Index.Shape, st.Shape)
}

// TestAReindexThatFailsLeavesTheOldIndex: a fill the engine stops partway is
// abandoned, the old index answers as it did, nothing is left beside it, and
// the next reindex succeeds.
func TestAReindexThatFailsLeavesTheOldIndex(t *testing.T) {
	x := require.New(t)
	b, ctx, e := keptIndex(t)
	b.robot(t, ctx, b.Tenant, "zz-one")
	drain(t, ctx, *b.Index)
	before := e.Docs()

	n := 0
	e.OnFill().Before(func(context.Context) error {
		if n++; n == 3 {
			return errors.New("disk full")
		}
		return nil
	})
	_, err := b.Index.Reindex(ctx)
	x.ErrorContains(err, "disk full")
	x.Equal(before, e.Docs())
	_, filling := e.Filling()
	x.False(filling)

	e.OnFill().Heal()
	_, err = b.Index.Reindex(ctx)
	x.NoError(err)
	x.Equal(len(before), len(e.Docs()))
}

// spinIndex runs the app's loop, fast, until the test ends or it is stopped.
func spinIndex(t *testing.T, ctx context.Context, b *built) func() {
	t.Helper()
	loop := *b.Index
	loop.Every, loop.Retry = time.Millisecond, time.Millisecond
	ctx, cancel := context.WithCancel(ctx)
	ended := make(chan error, 1)
	go func() { ended <- spin.Run(ctx, slices.Values([]any{loop})) }()
	return func() {
		cancel()
		require.NoError(t, <-ended)
	}
}

// TestTheLoopMakesTheIndexAsItStarts: an index of this build's shape is left
// as it is; one of another shape is made again; and with none, a search is
// Unavailable -- not empty, and not the search with no engine -- until the
// loop has made one.
func TestTheLoopMakesTheIndexAsItStarts(t *testing.T) {
	t.Run("of this shape", func(t *testing.T) {
		x := require.New(t)
		b, ctx, e := keptIndex(t)
		e.Made(b.Index.Shape)
		b.robot(t, ctx, b.Tenant, "arm-01")
		stop := spinIndex(t, ctx, b)
		x.Eventually(func() bool { return inQueue(t, ctx, b) == 0 }, 10*time.Second, time.Millisecond)
		stop()
		x.Zero(e.Begun())
	})

	t.Run("of another shape", func(t *testing.T) {
		x := require.New(t)
		b, ctx, e := keptIndex(t)
		e.Made("another")
		stop := spinIndex(t, ctx, b)
		x.Eventually(func() bool { st, _ := e.IndexState(ctx); return st.Shape == b.Index.Shape }, 10*time.Second, time.Millisecond)
		stop()
		x.Equal(1, e.Begun())
	})

	t.Run("none", func(t *testing.T) {
		x := require.New(t)
		b, ctx, e := keptIndex(t)
		b.robot(t, ctx, b.Tenant, "arm-01")
		x.NoError(e.RemoveIndexes(ctx))
		srv, err := b.Resources(ctx, cmd0)
		x.NoError(err)
		e.TakeQueries()
		_, err = srv.Search(b.as(ctx), searchFor("arm"))
		x.Equal(codes.Unavailable, status.Code(err), "no index yet")
		// Asked once, about every type -- none read by its List instead --
		// and nothing read on its word, since it answered nothing.
		qs := e.TakeQueries()
		x.Len(qs, 1, "asked once, and not again in rounds")
		asked := []string{}
		for _, k := range qs[0].Kinds {
			asked = append(asked, k.Type)
		}
		x.ElementsMatch(pd.SearchNames.Types(), asked)

		in, release := holdFill(e)
		stop := spinIndex(t, ctx, b)
		select {
		case <-in:
		case <-time.After(10 * time.Second):
			t.Fatal("the loop began no index")
		}
		_, err = srv.Search(b.as(ctx), searchFor("arm"))
		x.Equal(codes.Unavailable, status.Code(err), "while the first one fills")
		close(release)
		x.Eventually(func() bool { _, err := srv.Search(b.as(ctx), searchFor("arm")); return err == nil }, 10*time.Second, time.Millisecond)
		stop()
		e.TakeQueries()
		res, err := srv.Search(b.as(ctx), searchFor("arm"))
		x.NoError(err)
		x.Equal([]string{"arm-01"}, foundNames(t, res))
		x.NotEmpty(e.TakeQueries(), "found by the index it made")
	})
}

// TestAReindexAnswersAsBefore: an index cleared answers nothing, and made again
// from the rows answers every search as it did.
func TestAReindexAnswersAsBefore(t *testing.T) {
	x := require.New(t)
	b, ctx, e := keptIndex(t)
	for _, alias := range []string{"arm-01", "arm-02", "lift-01"} {
		b.robot(t, ctx, b.Tenant, alias)
	}
	_, err := b.Ungated.Thing().Add(ctx, app.ThingAddRequest_builder{Alias: "armature"}.Build())
	x.NoError(err)
	drain(t, ctx, *b.Index)

	srv, err := b.Resources(ctx, cmd0)
	x.NoError(err)
	ask := func() [][]string {
		out := [][]string{}
		for _, q := range []string{"arm", "lift", "acme", "a"} {
			res, err := srv.Search(b.as(ctx), searchFor(q))
			x.NoError(err)
			x.NotEmpty(e.TakeQueries(), "answered by the index, and not by the Lists")
			out = append(out, foundNames(t, res))
		}
		return out
	}
	before := ask()
	x.NotEmpty(before[0])

	e.Clear()
	x.Empty(ask()[0], "cleared")
	_, err = b.Index.Reindex(ctx)
	x.NoError(err)
	x.Equal(before, ask())
}

// TestAnIndexMadeAgainShowsNothingUnreadable: stage 3's rule, with the index
// made by a reindex: another tenant's row, a row the relations refuse, an
// erased row, with the engine honest and lying.
func TestAnIndexMadeAgainShowsNothingUnreadable(t *testing.T) {
	b, ctx, e := keptIndex(t)
	w := newSearchedOn(t, b, ctx)
	w.guarded(t)
	w.robot(t, w.Tenant, "zk-mine", "")
	w.robot(t, w.other, "zk-theirs", "")
	refused := w.robot(t, w.Tenant, "zk-refused", "")
	w.rels.Refuse(refused)
	w.thing(t, "zk-thing")
	erased := w.thing(t, "zk-erased")
	_, err := w.Ungated.Thing().Erase(w.ctx, app.ThingRef_builder{Id: erased.Bytes()}.Build())
	require.NoError(t, err)
	e.Clear()
	_, err = b.Index.Reindex(ctx)
	require.NoError(t, err)
	_, ok := e.Doc("thing", erased)
	require.False(t, ok, "an erased row is not in an index made again")

	for _, lie := range []struct {
		what string
		tell func(*pdtest.SearchEngine)
	}{
		{"honest", func(*pdtest.SearchEngine) {}},
		{"every tenant", func(e *pdtest.SearchEngine) { e.IgnoreTenants() }},
		{"every row", func(e *pdtest.SearchEngine) { e.IgnoreReadable().IgnoreTenants() }},
		{"rows that are not there", func(e *pdtest.SearchEngine) {
			e.Invent(search.Candidate{Type: "thing", ID: erased}, search.Candidate{Type: "robot", ID: pdid.New(pd.RobotDomain)})
		}},
	} {
		t.Run(lie.what, func(t *testing.T) {
			x := require.New(t)
			e.Honest()
			lie.tell(e)
			e.TakeQueries()
			res, err := w.server(t, w.stack, e, nil, resource.SearchLimits{}).Search(w.as(w.ctx), searchFor("zk"))
			x.NoError(err)
			x.ElementsMatch([]string{"zk-mine", "zk-thing"}, foundNames(t, res))
			x.NotEmpty(e.TakeQueries(), "answered by the index, and not by the Lists")
		})
	}
}

// TestTheStatusOfAnIndex: each type's rows against a count of the database,
// the documents the engine holds, the shapes, the queue, and a reindex
// running; and after the indexes are removed, a search is Unavailable.
func TestTheStatusOfAnIndex(t *testing.T) {
	x := require.New(t)
	b, ctx, e := keptIndex(t)
	for _, alias := range []string{"arm-01", "arm-02", "lift-01"} {
		b.robot(t, ctx, b.Tenant, alias)
	}
	gone := idOf(t, b.robot(t, ctx, b.Tenant, "arm-03"))
	_, err := b.Ungated.Robot().Erase(ctx, app.RobotRef_builder{Id: gone.Bytes()}.Build())
	x.NoError(err)
	drain(t, ctx, pastGrace(*b.Index))
	_, err = b.Index.Reindex(ctx)
	x.NoError(err)
	b.robot(t, ctx, b.Tenant, "arm-04")

	s, err := b.Index.Status(ctx)
	x.NoError(err)
	x.Equal(search.ShapeOf(pd.SearchNames), s.Shape)
	x.Equal(search.IndexState{Exists: true, Shape: s.Shape}, s.Index)
	x.Equal(pd.SearchNames.Types(), func() []string {
		out := []string{}
		for _, v := range s.Types {
			out = append(out, v.Type)
		}
		return out
	}())
	for _, v := range s.Types {
		switch v.Type {
		case "robot":
			x.Equal(search.TypeStatus{Type: "robot", Rows: 4, Docs: 3, Counted: true}, v, "arm-04 is in the queue, and arm-03 erased")
		case "tenant":
			x.Equal(b.Ent.Tenant.Query().CountX(ctx), v.Rows)
			x.Equal(v.Rows, v.Docs)
		}
	}
	x.Equal(1, s.Behind.Lines)
	x.False(s.Reindexing())

	in, release := holdFill(e)
	done := make(chan error, 1)
	go func() { _, err := b.Index.Reindex(ctx); done <- err }()
	<-in
	s, err = b.Index.Status(ctx)
	x.NoError(err)
	x.True(s.Reindexing())
	close(release)
	x.NoError(<-done)

	x.NoError(b.Index.RemoveIndexes(ctx))
	srv, err := b.Resources(ctx, cmd0)
	x.NoError(err)
	e.TakeQueries()
	_, err = srv.Search(b.as(ctx), searchFor("arm"))
	x.Equal(codes.Unavailable, status.Code(err))
	x.Len(e.TakeQueries(), 1, "the engine was asked, once")
}

// TestAnEngineWithoutTheAbilitiesInTheApp: a reindex and a removal are
// refused, saying why; the loop runs and drains the queue; the status says
// the rows and the queue, and that it cannot say the rest.
func TestAnEngineWithoutTheAbilitiesInTheApp(t *testing.T) {
	x := require.New(t)
	e := pdtest.NewSearchEngine(t)
	b, ctx := buildFrom(t, cmd.Config{
		Db:     dbOf(t),
		Watch:  config.WatchConfig{Broker: config.BrokerMemory},
		Search: searchtest.Named(t, struct{ search.Engine }{e}),
	})
	b.robot(t, ctx, b.Tenant, "arm-01")

	_, err := b.Index.Reindex(ctx)
	x.ErrorIs(err, search.ErrUnsupported)
	x.ErrorIs(b.Index.RemoveIndexes(ctx), search.ErrUnsupported)

	stop := spinIndex(t, ctx, b)
	x.Eventually(func() bool { return inQueue(t, ctx, b) == 0 }, 10*time.Second, time.Millisecond)
	stop()
	x.Zero(e.Begun())

	s, err := b.Index.Status(ctx)
	x.NoError(err)
	x.False(s.Known)
	for _, v := range s.Types {
		x.False(v.Counted)
		if v.Type == "robot" {
			x.Equal(1, v.Rows)
		}
	}
}
