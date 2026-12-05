package cmd_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"uuid"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/relation"
	"github.com/lesomnus/payday/resource"
	"github.com/lesomnus/payday/search"

	app "github.com/lesomnus/payday/internal/apptest"
	entJoint "github.com/lesomnus/payday/internal/apptest/internal/ent/joint"
	"github.com/lesomnus/payday/internal/apptest/internal/ent/predicate"
	entRobot "github.com/lesomnus/payday/internal/apptest/internal/ent/robot"
	"github.com/lesomnus/payday/internal/apptest/server/bare"
	"github.com/lesomnus/payday/internal/apptest/server/core"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// What a search tells of the rows its caller cannot read, when nothing a
// search hands an engine can say they are unreadable: rows an app's own
// `bare.Scope` hides. And what a search reads on an engine's word, and how
// many engine calls it waits on.

// robotsHidden is an app's own scope that hides some robots from every read:
// what no condition an engine is handed can say.
type robotsHidden struct {
	bare.Unscoped
	ids *[]pdid.Id
}

func (s robotsHidden) RobotScope(context.Context) (predicate.Robot, error) {
	vs := make([]uuid.UUID, len(*s.ids))
	for i, v := range *s.ids {
		vs[i] = v.Uuid()
	}
	return entRobot.IdNotIn(vs...), nil
}

// scopedStack is [searched.stackOf] with `s` beside the wall, the way an app
// adds a scope of its own.
func (w *searched) scopedStack(t *testing.T, g *relation.Guard, s bare.Scope, layers ...app.Builder) app.Server {
	t.Helper()
	x := require.New(t)
	sink, err := pd.NewSink(w.Ent, bare.WithMinter(pd.Minter()), bare.WithRecorder(bare.Recorders{pd.Recorder(w.Contents), pd.AccessRecorder()}), bare.WithScope(bare.Scopes{pd.Wall(), s}))
	x.NoError(err)
	sink = sink.WithWatch(w.Watch)
	if g != nil {
		sink = sink.WithRelations(g)
	}
	bs := append([]app.Builder{core.Build(w.Drv, w.Contents), pd.AuditBuild(), pd.SecretBuild()}, layers...)
	stack, err := app.Build(sink, append(bs, pd.GateBuild())...)
	x.NoError(err)
	return stack
}

// erase takes rows out of the database and out of what an engine is handed.
func (w *searched) erase(t *testing.T, ids ...pdid.Id) {
	t.Helper()
	for _, id := range ids {
		_, err := w.Ungated.Robot().Erase(w.ctx, app.RobotRef_builder{Id: id.Bytes()}.Build())
		require.NoError(t, err)
		w.rows = slices.DeleteFunc(w.rows, func(v proto.Message) bool { return rowKey(t, v) == id })
	}
}

// TestSearchAnswersAsIfTheRowsItCannotReadWereNotThere: every guess at the
// name of a row the caller cannot read -- several, one equal to a guess and so
// ranked above every row the caller can read -- with a row the relations
// refuse and a row of another tenant beside them, in every mode and at two
// limits, with the first slack and a slack of one, is answered exactly as it
// is once those rows are erased: the same hits, the same `more`, the same
// report. On both paths, for two kinds of row:
//
//   - hidden by the app's own scope, whose type is then never asked of the
//     engine: it is read by its List, and no row the scope hides is a
//     candidate at all;
//   - an entry the index has not caught up with, which is a candidate the
//     read back drops -- enough of them to have the engine asked a second
//     time, and fewer than the cap.
//
// Asked for the limit and one, a dropped candidate would take a place, and
// `more` would be false exactly for the guesses the row's name starts with:
// its name, a letter at a time.
func TestSearchAnswersAsIfTheRowsItCannotReadWereNotThere(t *testing.T) {
	guesses := []string{"h", "hu", "hus", "hush", "hush-", "hush-a", "hush-al", "hush-alp", "hush-b", "hush-x", "hx", "q"}
	names := []string{"hush", "hush-alpha", "h-1", "h-2", "h-3", "h-4", "h-5", "h-6", "q-hidden"}
	modes := []pdpb.SearchMatch{pdpb.SearchMatch_SEARCH_MATCH_UNSPECIFIED, pdpb.SearchMatch_SEARCH_MATCH_EXACT, pdpb.SearchMatch_SEARCH_MATCH_PREFIX, pdpb.SearchMatch_SEARCH_MATCH_CONTAINS}
	limits := []resource.SearchLimits{{}, {Slack: 1}}
	type asked struct {
		engine bool
		limits int
		mode   pdpb.SearchMatch
		guess  string
		limit  uint32
	}

	// rows is the rows of the caller's to compare by, two for each guess, a
	// refused row and another tenant's.
	rows := func(t *testing.T, w *searched) []pdid.Id {
		for _, v := range guesses {
			w.robot(t, w.Tenant, v+"z1", "")
			w.robot(t, w.Tenant, v+"z2", "")
		}
		refused := w.robot(t, w.Tenant, "hush-refused", "")
		w.rels.Refuse(refused)
		return []pdid.Id{refused, w.robot(t, w.other, "hush-theirs", "")}
	}
	// answers is every guess searched through `stack`, with no engine and
	// with the one `engine` makes for each set of limits, and how many
	// searches and engine queries that took with a slack of one.
	answers := func(t *testing.T, w *searched, stack app.Server, engine func() *pdtest.SearchEngine) (out map[asked]*pdpb.SearchResponse, searches, queries int) {
		out = map[asked]*pdpb.SearchResponse{}
		ctx := w.as(w.ctx)
		for _, withEngine := range []bool{false, true} {
			for i, l := range limits {
				var e *pdtest.SearchEngine
				if withEngine {
					e = engine()
				}
				srv := w.server(t, stack, e, nil, l)
				for _, m := range modes {
					for _, v := range guesses {
						for _, n := range []uint32{1, 2} {
							res, err := srv.Search(ctx, searchFor(v, ofTypes("app.Robot"), limited(n), matching(m)))
							require.NoError(t, err)
							out[asked{withEngine, i, m, v, n}] = res
							if e != nil && l.Slack == 1 {
								searches++
							}
						}
					}
				}
				if e != nil && l.Slack == 1 {
					queries += len(e.Queries())
				}
			}
		}
		return out, searches, queries
	}
	same := func(t *testing.T, before, after map[asked]*pdpb.SearchResponse) {
		for k, res := range before {
			for _, v := range foundNames(t, res) {
				require.NotContains(t, []string{"hush", "hush-alpha", "hush-refused", "hush-theirs", "q-hidden"}, v, "%+v", k)
			}
		}
		for k, res := range after {
			require.True(t, proto.Equal(res, before[k]), "%+v: %v more=%v, and with the rows it cannot read erased %v more=%v", k, foundNames(t, before[k]), before[k].GetMore(), foundNames(t, res), res.GetMore())
		}
		// And they are worth comparing: a short guess finds the caller's own
		// rows and says there are more, and a long one finds none.
		for _, engine := range []bool{false, true} {
			res := after[asked{engine, 0, pdpb.SearchMatch_SEARCH_MATCH_PREFIX, "hush-", 1}]
			require.Len(t, res.GetHits(), 1)
			require.True(t, res.GetMore())
			res = after[asked{engine, 0, pdpb.SearchMatch_SEARCH_MATCH_PREFIX, "hush-alp", 2}]
			require.Equal(t, []string{"hush-alpz1", "hush-alpz2"}, foundNames(t, res))
			require.False(t, res.GetMore())
		}
	}

	t.Run("hidden by its scope", func(t *testing.T) {
		w := newSearched(t)
		w.rels = pdtest.NewEngine(t)
		g, err := pd.NewRelations(w.rels, relation.Options{Entities: []string{"*.*"}})
		require.NoError(t, err)
		hidden := []pdid.Id{}
		for _, v := range names {
			hidden = append(hidden, w.robot(t, w.Tenant, v, ""))
		}
		stack := w.scopedStack(t, g, robotsHidden{ids: &hidden})
		_, err = stack.Robot().Get(w.as(w.ctx), app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: hidden[1].Bytes()}.Build()}.Build())
		require.Error(t, err, "the hidden row is readable; the test is wrong")
		others := rows(t, w)

		before, _, queries := answers(t, w, stack, func() *pdtest.SearchEngine { return w.engine(t) })
		require.Zero(t, queries, "the engine was asked about a type the scope narrows")
		w.erase(t, append(slices.Clone(hidden), others...)...)
		after, _, _ := answers(t, w, stack, func() *pdtest.SearchEngine { return w.engine(t) })
		same(t, before, after)
	})

	t.Run("stale in the index", func(t *testing.T) {
		w := newSearched(t)
		w.rels = pdtest.NewEngine(t)
		g, err := pd.NewRelations(w.rels, relation.Options{Entities: []string{"*.*"}})
		require.NoError(t, err)
		gone := []pdid.Id{}
		for _, v := range names {
			gone = append(gone, w.robot(t, w.Tenant, v, ""))
		}
		others := rows(t, w)
		stack := w.stackOf(t, g)
		indexed := slices.Clone(w.rows)
		w.erase(t, gone...)

		before, searches, queries := answers(t, w, stack, func() *pdtest.SearchEngine {
			e := pdtest.NewSearchEngine(t)
			w.indexOf(t, e, indexed)
			return e
		})
		// With a slack of one, the entries ranked first are what has it
		// asked again.
		require.Greater(t, queries, searches, "the engine was never asked again; the test is not about that")
		w.erase(t, others...)
		after, _, _ := answers(t, w, stack, func() *pdtest.SearchEngine { return w.engine(t) })
		same(t, before, after)
	})
}

// TestSearchCannotBePaddedToReadARowItsScopeHides: a caller that makes rows of
// its own up to the cap -- rows the app's scope hides from it too, or rows it
// erases while the index is a moment behind -- learns nothing from the answer
// of whether a row the scope hides matches its guess: the type the scope
// narrows is never asked of the engine, so there is nothing to pad. An
// answer made from a bounded prefix of candidates would tell, at the cap.
func TestSearchCannotBePaddedToReadARowItsScopeHides(t *testing.T) {
	for _, how := range []string{"scope", "stale"} {
		t.Run(how, func(t *testing.T) {
			x := require.New(t)
			w := newSearched(t)
			target := w.robot(t, w.Tenant, "hush-alpha", "")
			hidden := []pdid.Id{target}
			pad := resource.DefaultCandidates - 1
			mine := []pdid.Id{}
			for i := range pad {
				mine = append(mine, w.robot(t, w.Tenant, fmt.Sprintf("pad%d-hush-a-hush-b", i), ""))
			}
			if how == "scope" {
				hidden = append(hidden, mine...)
			}
			stack := w.scopedStack(t, nil, robotsHidden{ids: &hidden})
			e := w.engine(t) // indexed now, honest
			if how == "stale" {
				for _, id := range mine {
					_, err := w.Ungated.Robot().Erase(w.ctx, app.RobotRef_builder{Id: id.Bytes()}.Build())
					x.NoError(err)
				}
			}
			ctx := w.as(w.ctx)
			_, err := stack.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: target.Bytes()}.Build()}.Build())
			x.Error(err, "the target is readable; the test is wrong")
			srv := w.server(t, stack, e, nil, resource.SearchLimits{})
			ask := func(guess string) *pdpb.SearchResponse {
				res, err := srv.Search(ctx, searchFor(guess, ofTypes("app.Robot"), limited(1), matching(pdpb.SearchMatch_SEARCH_MATCH_CONTAINS)))
				x.NoError(err)
				return res
			}
			a, b := ask("hush-a"), ask("hush-b")
			t.Logf("%s: guess hush-a: hits=%v more=%v; guess hush-b: hits=%v more=%v", how, foundNames(t, a), a.GetMore(), foundNames(t, b), b.GetMore())
			x.True(proto.Equal(a, b), "the answer tells whether a row the caller cannot read matches its guess")
		})
	}
}

// TestSearchAsksNoMoreRoundsForARowItsScopeHides: with a slack's worth of rows
// the scope hides ahead of the caller's own, whether one more hidden row
// matches the guess would decide whether the engine is asked a second time --
// a second wait, which a caller can time -- with a byte-identical answer. The
// type the scope narrows is never asked of the engine, so it is asked the same
// number of times, none, either way.
func TestSearchAsksNoMoreRoundsForARowItsScopeHides(t *testing.T) {
	x := require.New(t)
	w := newSearched(t)
	target := w.robot(t, w.Tenant, "hush-alpha", "")
	hidden := []pdid.Id{target}
	for i := range resource.DefaultSlack {
		hidden = append(hidden, w.robot(t, w.Tenant, fmt.Sprintf("pad%d-hush-a-hush-b", i), ""))
	}
	w.robot(t, w.Tenant, "mine1-hush-a-hush-b", "")
	w.robot(t, w.Tenant, "mine2-hush-a-hush-b", "")
	stack := w.scopedStack(t, nil, robotsHidden{ids: &hidden})
	ctx := w.as(w.ctx)
	type seen struct {
		res     *pdpb.SearchResponse
		limits  []int
		elapsed time.Duration
	}
	ask := func(guess string) seen {
		e := w.engine(t)
		e.OnFind().Delay(100 * time.Millisecond) // an engine across a network
		srv := w.server(t, stack, e, nil, resource.SearchLimits{})
		at := time.Now()
		res, err := srv.Search(ctx, searchFor(guess, ofTypes("app.Robot"), limited(1), matching(pdpb.SearchMatch_SEARCH_MATCH_CONTAINS)))
		el := time.Since(at)
		x.NoError(err)
		return seen{res, limitsOf(e.Queries()), el}
	}
	a, b := ask("hush-a"), ask("hush-b")
	t.Logf("guess hush-a (target matches): hits=%v more=%v engine asked %v in %v", foundNames(t, a.res), a.res.GetMore(), a.limits, a.elapsed.Round(time.Millisecond))
	t.Logf("guess hush-b (target does not): hits=%v more=%v engine asked %v in %v", foundNames(t, b.res), b.res.GetMore(), b.limits, b.elapsed.Round(time.Millisecond))
	x.True(proto.Equal(a.res, b.res), "the answers differ")
	x.Equal(b.limits, a.limits, "how many times the engine is asked depends on one hidden row")
}

// robotsHiddenByLayer is an app's own layer that hides some robots whole from
// every read -- a List leaves them out, a Get is NotFound -- which is what
// the guide says not to do: a layer is past every condition an engine is
// handed, and past what [resource.SearchType.Narrowed] can see.
func robotsHiddenByLayer(ids ...pdid.Id) app.Builder {
	return app.BuilderFunc(func(next app.Server) (app.Server, error) {
		return hidingRobots{app.NewOverlay(next), ids}, nil
	})
}

type hidingRobots struct {
	app.Overlay
	ids []pdid.Id
}

func (s hidingRobots) Robot() app.RobotServiceServer {
	return robotsHiding{s.Overlay.Robot(), s.ids}
}

type robotsHiding struct {
	app.RobotServiceServer
	ids []pdid.Id
}

func (s robotsHiding) Get(ctx context.Context, req *app.RobotGetRequest) (*app.Robot, error) {
	v, err := s.RobotServiceServer.Get(ctx, req)
	if err == nil && slices.Contains(s.ids, pdid.Id(v.GetId())) {
		return nil, status.Error(codes.NotFound, "no such robot")
	}
	return v, err
}

func (s robotsHiding) List(ctx context.Context, req *app.RobotListRequest) (*app.RobotListResponse, error) {
	v, err := s.RobotServiceServer.List(ctx, req)
	if err == nil {
		v.SetItems(slices.DeleteFunc(v.GetItems(), func(r *app.Robot) bool { return slices.Contains(s.ids, pdid.Id(r.GetId())) }))
	}
	return v, err
}

// TestSearchTellsOfARowALayerHidesToACallerWhoPadsItsCandidates is the
// documented limit, held as it is: a row an app's layer hides whole is a
// candidate -- nothing before the read can know of it -- and the read back
// drops it. A caller that can make droppable candidates of its own -- here,
// rows of its own erased while the index is a moment behind -- learns whether
// that row matches its guess: by the answer, once enough are dropped to reach
// the cap, and by how many times the engine is asked, which shows as time,
// once more than the slack are dropped. The guide says it: an app that hides
// whole rows from some readers does it with relations or a scope, not in a
// layer.
func TestSearchTellsOfARowALayerHidesToACallerWhoPadsItsCandidates(t *testing.T) {
	w := newSearched(t)
	target := w.robot(t, w.Tenant, "hush-alpha", "")
	ctx := w.as(w.ctx)
	ask := func(t *testing.T, stack app.Server, indexed []proto.Message, l resource.SearchLimits, guess string) (*pdpb.SearchResponse, []int) {
		e := pdtest.NewSearchEngine(t)
		w.indexOf(t, e, indexed)
		res, err := w.server(t, stack, e, nil, l).Search(ctx, searchFor(guess, ofTypes("app.Robot"), limited(1), matching(pdpb.SearchMatch_SEARCH_MATCH_CONTAINS)))
		require.NoError(t, err)
		return res, limitsOf(e.Queries())
	}

	t.Run("the cap", func(t *testing.T) {
		x := require.New(t)
		pads := []pdid.Id{}
		for i := range 4 {
			pads = append(pads, w.robot(t, w.Tenant, fmt.Sprintf("pad%d-hush-a-hush-b", i), ""))
		}
		mine := w.robot(t, w.Tenant, "mine-hush-a-hush-b", "")
		indexed := slices.Clone(w.rows)
		w.erase(t, pads...)
		stack := w.stackOf(t, nil, robotsHiddenByLayer(target))
		_, err := stack.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: target.Bytes()}.Build()}.Build())
		x.Equal(codes.NotFound, status.Code(err), "the target is readable; the test is wrong")

		l := resource.SearchLimits{Slack: 1, Candidates: 5}
		a, _ := ask(t, stack, indexed, l, "hush-a") // the target matches
		b, _ := ask(t, stack, indexed, l, "hush-b") // it does not
		x.Empty(foundNames(t, a))
		x.True(a.GetMore())
		x.Equal([]string{"mine-hush-a-hush-b"}, foundNames(t, b))
		x.True(b.GetMore())
		w.erase(t, mine)
	})

	t.Run("the rounds", func(t *testing.T) {
		x := require.New(t)
		pad := w.robot(t, w.Tenant, "pad-hush-a-hush-b", "")
		w.robot(t, w.Tenant, "mine1-hush-a-hush-b", "")
		w.robot(t, w.Tenant, "mine2-hush-a-hush-b", "")
		indexed := slices.Clone(w.rows)
		w.erase(t, pad)
		stack := w.stackOf(t, nil, robotsHiddenByLayer(target))

		l := resource.SearchLimits{Slack: 1}
		a, ra := ask(t, stack, indexed, l, "hush-a")
		b, rb := ask(t, stack, indexed, l, "hush-b")
		x.True(proto.Equal(a, b), "the answers are the same: %v and %v", foundNames(t, a), foundNames(t, b))
		x.Equal([]string{"mine1-hush-a-hush-b"}, foundNames(t, a))
		x.Equal([]int{3, 12}, ra, "the target, dropped, has it asked a second time")
		x.Equal([]int{3}, rb)
	})
}

// layered is what an app's layer puts into the context of the reads it
// passes on, and [robotsHiddenOnALayersWord] the scope that reads it.
type layered struct{}

// robotsHiddenOnALayersWord is a scope written against the grain: it hides
// its robots only from a read an app's layer has marked, [markingRobots]. A
// search with an engine asks the sink's scope whether it narrows in the
// context the policy gave the read, before any layer of the app's, where the
// mark is not; at the sink, under the layer, it is.
type robotsHiddenOnALayersWord struct {
	bare.Unscoped
	ids *[]pdid.Id
}

func (s robotsHiddenOnALayersWord) RobotScope(ctx context.Context) (predicate.Robot, error) {
	if ctx.Value(layered{}) == nil {
		return nil, nil
	}
	return robotsHidden(s).RobotScope(ctx)
}

// robotsHiddenFromAToken is the same scope written as a scope is: from the
// caller's frame, here the scope its token carries (`frame.TokenScope`).
type robotsHiddenFromAToken struct {
	bare.Unscoped
	ids *[]pdid.Id
}

func (s robotsHiddenFromAToken) RobotScope(ctx context.Context) (predicate.Robot, error) {
	if f, ok := frame.From(ctx); !ok || f.TokenScope() != "restricted" {
		return nil, nil
	}
	return robotsHidden(s).RobotScope(ctx)
}

// markingRobots is a layer that marks every read of a robot it passes on.
func markingRobots() app.Builder {
	return app.BuilderFunc(func(next app.Server) (app.Server, error) {
		return marking{app.NewOverlay(next)}, nil
	})
}

type marking struct{ app.Overlay }

func (s marking) Robot() app.RobotServiceServer { return markedRobots{s.Overlay.Robot()} }

type markedRobots struct{ app.RobotServiceServer }

func (s markedRobots) Get(ctx context.Context, req *app.RobotGetRequest) (*app.Robot, error) {
	return s.RobotServiceServer.Get(context.WithValue(ctx, layered{}, true), req)
}

func (s markedRobots) List(ctx context.Context, req *app.RobotListRequest) (*app.RobotListResponse, error) {
	return s.RobotServiceServer.List(context.WithValue(ctx, layered{}, true), req)
}

// TestSearchTellsOfARowAScopeHidesOnALayersWord is the documented limit of
// the guide's rule that a scope decides from the caller's frame: a scope
// whose answer depends on what an app's layer put into the context is asked,
// when a search decides whether an engine may be asked about its type, in the
// context the policy gave the read -- before the layer -- and answers
// "nothing", while at the sink, under the layer, it hides rows. To a search
// with an engine it is a layer hiding rows: the type is asked of the engine,
// its hidden rows are candidates, and a caller who pads them -- here rows of
// its own the same scope hides -- learns at the cap whether the hidden one
// matches its guess. Following the alternative, a witness of what the sink
// was asked carried in the context and a probing read of each type through
// the whole stack, every search would pay a read per type, and a relationship
// engine's Lister twice, to cover a scope written against what a scope is.
// The same scope written against the frame narrows, and nothing is told.
func TestSearchTellsOfARowAScopeHidesOnALayersWord(t *testing.T) {
	w := newSearched(t)
	target := w.robot(t, w.Tenant, "hush-alpha", "")
	hidden := []pdid.Id{target}
	for i := range 4 {
		hidden = append(hidden, w.robot(t, w.Tenant, fmt.Sprintf("pad%d-hush-a-hush-b", i), ""))
	}
	l := resource.SearchLimits{Slack: 1, Candidates: 5}
	ask := func(t *testing.T, ctx context.Context, srv *resource.Server, guess string) *pdpb.SearchResponse {
		res, err := srv.Search(ctx, searchFor(guess, ofTypes("app.Robot"), limited(1), matching(pdpb.SearchMatch_SEARCH_MATCH_CONTAINS)))
		require.NoError(t, err)
		return res
	}
	unseen := func(t *testing.T, ctx context.Context, stack app.Server) {
		t.Helper()
		_, err := stack.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: target.Bytes()}.Build()}.Build())
		require.Error(t, err, "the target is readable; the test is wrong")
		res, err := stack.Robot().List(ctx, app.RobotListRequest_builder{}.Build())
		require.NoError(t, err)
		require.Empty(t, res.GetItems(), "the caller's List shows a hidden row; the test is wrong")
	}

	t.Run("on a layer's word", func(t *testing.T) {
		x := require.New(t)
		ctx := w.as(w.ctx)
		stack := w.scopedStack(t, nil, robotsHiddenOnALayersWord{ids: &hidden}, markingRobots())
		unseen(t, ctx, stack)

		e := w.engine(t)
		srv := w.server(t, stack, e, nil, l)
		a := ask(t, ctx, srv, "hush-a") // the target matches
		b := ask(t, ctx, srv, "hush-b") // it does not
		x.NotEmpty(e.Queries(), "the type was not asked of the engine")
		x.Empty(foundNames(t, a))
		x.True(a.GetMore(), "five candidates matched, the cap's worth")
		x.Empty(foundNames(t, b))
		x.False(b.GetMore(), "four matched, short of the cap")
	})

	t.Run("from the frame", func(t *testing.T) {
		x := require.New(t)
		ctx := frame.Into(w.ctx, frame.Must(w.as(w.ctx)).WithTokenScope("restricted"))
		stack := w.scopedStack(t, nil, robotsHiddenFromAToken{ids: &hidden}, markingRobots())
		unseen(t, ctx, stack)

		e := w.engine(t)
		srv := w.server(t, stack, e, nil, l)
		a := ask(t, ctx, srv, "hush-a")
		b := ask(t, ctx, srv, "hush-b")
		x.Empty(e.Queries(), "the engine was asked about a type the scope narrows")
		x.True(proto.Equal(a, b), "the answers are not the same: %v and %v", foundNames(t, a), foundNames(t, b))
	})
}

// TestSearchAtItsCapSaysThereMayBeMore: when as many candidates as a search
// reads were read and too few survived, while the engine still answered as
// many as it was asked for, `more` is true -- there may be more -- and never
// false. Here the candidates dropped are entries the index has not caught up
// with, rows the caller could read a moment ago: the answer is empty with
// `more` true, where with the index caught up the caller's own row is found.
// And however the engine answers, it is asked no more than the cap's worth
// and no more than the cap's worth is read.
func TestSearchAtItsCapSaysThereMayBeMore(t *testing.T) {
	w := newSearched(t)
	gone := []pdid.Id{}
	for _, v := range []string{"cap-1", "cap-2", "cap-3", "cap-4", "cap-5", "cap-6"} {
		gone = append(gone, w.robot(t, w.Tenant, v, ""))
	}
	// Found only inside its name, and so ranked below every stale one.
	w.robot(t, w.Tenant, "x-cap", "")
	indexed := slices.Clone(w.rows)
	w.erase(t, gone...)

	read := []pdid.Id{}
	counted := pd.InterceptBuild([]grpc.UnaryServerInterceptor{func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		read = append(read, refsOf(t, req)...)
		return next(ctx, req)
	}}, nil)
	stack := w.stackOf(t, nil, counted)
	ctx := w.as(w.ctx)
	limits := resource.SearchLimits{Slack: 1, Candidates: 4}

	t.Run("stale entries fill the cap", func(t *testing.T) {
		x := require.New(t)
		e := pdtest.NewSearchEngine(t)
		w.indexOf(t, e, indexed)
		read = nil
		res, err := w.server(t, stack, e, nil, limits).Search(ctx, searchFor("cap", ofTypes("app.Robot"), limited(1), matching(pdpb.SearchMatch_SEARCH_MATCH_CONTAINS)))
		x.NoError(err)
		x.Empty(res.GetHits())
		x.True(res.GetMore(), "at the cap, there may be more")
		x.Empty(res.GetIncomplete())
		x.Equal([]int{3, 4}, limitsOf(e.Queries()))
		x.Len(read, 4, "no more than the cap read")
	})

	t.Run("an engine that answers as many as it is asked for, of nothing", func(t *testing.T) {
		x := require.New(t)
		e := w.engine(t)
		e.FindWith(func(q search.Query) ([]search.Candidate, bool) {
			vs := make([]search.Candidate, q.Limit)
			for i := range vs {
				vs[i] = search.Candidate{Type: "robot", ID: pdid.New(pd.RobotDomain)}
			}
			return vs, false
		})
		read = nil
		res, err := w.server(t, stack, e, nil, resource.SearchLimits{}).Search(ctx, searchFor("cap", ofTypes("app.Robot")))
		x.NoError(err)
		x.Empty(res.GetHits())
		x.True(res.GetMore())
		x.Equal([]int{21 + resource.DefaultSlack, 4 * (21 + resource.DefaultSlack), resource.DefaultCandidates}, limitsOf(e.Queries()))
		x.Len(read, resource.DefaultCandidates, "no more than the cap read, whatever was answered")
	})

	t.Run("caught up, the caller's row is found", func(t *testing.T) {
		x := require.New(t)
		res, err := w.server(t, stack, w.engine(t), nil, limits).Search(ctx, searchFor("cap", ofTypes("app.Robot"), limited(1), matching(pdpb.SearchMatch_SEARCH_MATCH_CONTAINS)))
		x.NoError(err)
		x.Equal([]string{"x-cap"}, foundNames(t, res))
		x.False(res.GetMore())
	})
}

// TestSearchAsksNoEngineAboutATypeItsScopeNarrows: with an engine, a type the
// app's own scope narrows for the caller is in no query the engine is asked --
// it is read by its List -- and a type nothing but the wall narrows is asked
// of it. The answer of a search of both is the engine's hits first, in its
// order, then what the List matched, better first; `limit` is of the whole,
// and `more` says whether either part had more than it let through. With no
// engine the same search answers as it always has, better first across both.
func TestSearchAsksNoEngineAboutATypeItsScopeNarrows(t *testing.T) {
	w := newSearched(t)
	hidden := []pdid.Id{w.robot(t, w.Tenant, "mx-hidden", "")}
	w.robot(t, w.Tenant, "mx", "")
	w.robot(t, w.Tenant, "mx-r", "")
	w.thing(t, "mxt")
	w.thing(t, "a-mx")
	stack := w.scopedStack(t, nil, robotsHidden{ids: &hidden})
	ctx := w.as(w.ctx)
	both := ofTypes("app.Robot", "shared.Thing")

	for _, v := range []struct {
		limit uint32
		hits  []string
		more  bool
	}{
		{10, []string{"mxt", "a-mx", "mx", "mx-r"}, false},
		{4, []string{"mxt", "a-mx", "mx", "mx-r"}, false},
		{3, []string{"mxt", "a-mx", "mx"}, true},
		{2, []string{"mxt", "a-mx"}, true},
		{1, []string{"mxt"}, true},
	} {
		x := require.New(t)
		e := w.engine(t)
		res, err := w.server(t, stack, e, nil, resource.SearchLimits{}).Search(ctx, searchFor("mx", both, limited(v.limit), matching(pdpb.SearchMatch_SEARCH_MATCH_CONTAINS)))
		x.NoError(err)
		x.Equal(v.hits, foundNames(t, res), "the engine's things, in its order, then the List's robots, better first: limit %d", v.limit)
		x.Equal(v.more, res.GetMore(), "limit %d", v.limit)
		x.Empty(res.GetIncomplete())
		x.NotEmpty(e.Queries())
		for _, q := range e.Queries() {
			types := []string{}
			for _, k := range q.Kinds {
				types = append(types, k.Type)
			}
			x.Equal([]string{"thing"}, types, "the engine is asked about the thing alone")
		}
	}

	res, err := w.server(t, stack, nil, nil, resource.SearchLimits{}).Search(ctx, searchFor("mx", both, matching(pdpb.SearchMatch_SEARCH_MATCH_CONTAINS)))
	require.NoError(t, err)
	require.Equal(t, []string{"mx", "mx-r", "mxt", "a-mx"}, foundNames(t, res), "with no engine, better first across both")

	// With only the wall on the sink, the robots are asked of the engine.
	e := w.engine(t)
	res, err = w.server(t, w.stack, e, nil, resource.SearchLimits{}).Search(ctx, searchFor("mx", both, matching(pdpb.SearchMatch_SEARCH_MATCH_CONTAINS)))
	require.NoError(t, err)
	require.Contains(t, foundNames(t, res), "mx-hidden")
	require.Len(t, e.Queries(), 1)
	require.Len(t, e.Queries()[0].Kinds, 2)
}

// TestSearchAsksAnEngineAboutASetOnlyForACallerOfEverySet: a set
// (`pd.Grouped`) narrows a caller whose credential holds it to some sets, and
// for that caller the type is read by its List, which answers the robots of
// its sets alone; a caller of every set is narrowed by nothing but the wall,
// and the engine is asked. Each finds what its own List answers it.
func TestSearchAsksAnEngineAboutASetOnlyForACallerOfEverySet(t *testing.T) {
	w := newSearched(t)
	cell := func(alias string) pdid.Id {
		v, err := w.Ungated.Cell().Add(w.ctx, app.CellAddRequest_builder{Tenant: app.TenantRef_builder{Id: w.Tenant.Bytes()}.Build(), Alias: alias}.Build())
		require.NoError(t, err)
		return rowKey(t, v)
	}
	a, b := cell("cell-a"), cell("cell-b")
	in := func(c pdid.Id, alias string) {
		w.keep(t)(w.Ungated.Robot().Add(w.ctx, app.RobotAddRequest_builder{
			Tenant: app.TenantRef_builder{Id: w.Tenant.Bytes()}.Build(), Cell: app.CellRef_builder{Id: c.Bytes()}.Build(), Alias: alias,
		}.Build()))
	}
	in(a, "set-a")
	in(b, "set-b")
	w.robot(t, w.Tenant, "set-none", "")
	stack := w.scopedStack(t, nil, pd.Grouped(nil))

	whole := w.as(w.ctx)
	held := frame.Into(w.ctx, frame.New(w.Holder, w.Tenant, frame.Whole().Within(a)).WithScope(frame.Only(w.Tenant)))
	for _, v := range []struct {
		name   string
		ctx    context.Context
		asked  bool
		robots []string
	}{
		{"every set", whole, true, []string{"set-a", "set-b", "set-none"}},
		{"one set", held, false, []string{"set-a"}},
	} {
		t.Run(v.name, func(t *testing.T) {
			x := require.New(t)
			listed, err := stack.Robot().List(v.ctx, app.RobotListRequest_builder{}.Build())
			x.NoError(err)
			names := []string{}
			for _, r := range listed.GetItems() {
				if strings.HasPrefix(r.GetAlias(), "set-") {
					names = append(names, r.GetAlias())
				}
			}
			x.ElementsMatch(v.robots, names, "the List, which a search answers as")

			e := w.engine(t)
			res, err := w.server(t, stack, e, nil, resource.SearchLimits{}).Search(v.ctx, searchFor("set-", ofTypes("app.Robot"), matching(pdpb.SearchMatch_SEARCH_MATCH_PREFIX)))
			x.NoError(err)
			x.ElementsMatch(v.robots, foundNames(t, res))
			x.Equal(v.asked, len(e.Queries()) > 0, "whether the engine was asked about robots")
		})
	}
}

// jointsHidden is an app's own scope that narrows every joint: a type with no
// List that it narrows.
type jointsHidden struct{ bare.Unscoped }

func (jointsHidden) JointScope(context.Context) (predicate.Joint, error) {
	return entJoint.IdNotIn(), nil
}

// TestSearchReadsATypeItsScopeNarrowsAsWithNoEngine: a type the scope narrows
// is read by its List with an engine as with none, to the same caps, and said
// the same way: REASON_UNFINISHED where its List had more than the cap, and
// REASON_NO_LIST for a type with no List, which with an engine is otherwise
// found by it. The engine is asked nothing.
func TestSearchReadsATypeItsScopeNarrowsAsWithNoEngine(t *testing.T) {
	w := newSearched(t)
	for _, v := range []string{"uf-1", "uf-2", "uf-3"} {
		w.robot(t, w.Tenant, v, "")
	}
	ctx := w.as(w.ctx)

	t.Run("unfinished", func(t *testing.T) {
		x := require.New(t)
		hidden := []pdid.Id{}
		stack := w.scopedStack(t, nil, robotsHidden{ids: &hidden})
		e := w.engine(t)
		res, err := w.server(t, stack, e, nil, resource.SearchLimits{RowsPerType: 2}).Search(ctx, searchFor("uf", ofTypes("app.Robot")))
		x.NoError(err)
		x.Len(res.GetHits(), 2)
		x.Equal([]*pdpb.SearchIncomplete{pdpb.SearchIncomplete_builder{Type: "app.Robot", Reason: pdpb.SearchIncomplete_REASON_UNFINISHED}.Build()}, res.GetIncomplete())
		x.Empty(e.Queries())
	})

	t.Run("no List", func(t *testing.T) {
		x := require.New(t)
		stack := w.scopedStack(t, nil, jointsHidden{})
		e := w.engine(t)
		res, err := w.server(t, stack, e, nil, resource.SearchLimits{}).Search(ctx, searchFor("uf", ofTypes("app.Joint")))
		x.NoError(err)
		x.Empty(res.GetHits())
		x.Equal([]*pdpb.SearchIncomplete{pdpb.SearchIncomplete_builder{Type: "app.Joint", Reason: pdpb.SearchIncomplete_REASON_NO_LIST}.Build()}, res.GetIncomplete())
		x.Empty(e.Queries())
	})
}

// TestSearchTakesNoWordOfAnEngineAboutWhetherThereIsMore: `more` the wrong way
// round changes nothing, since whether an engine may have more is read from how
// many it answered; and an engine that answers fewer than it was asked for is
// taken at its word, which may make an answer wrong but asks nothing more.
func TestSearchTakesNoWordOfAnEngineAboutWhetherThereIsMore(t *testing.T) {
	w := newSearched(t)
	for _, v := range []string{"mw-1", "mw-2", "mw-3"} {
		w.robot(t, w.Tenant, v, "")
	}
	ctx := w.as(w.ctx)
	for _, n := range []uint32{1, 2, 3, 5} {
		honest := w.engine(t)
		a, err := w.server(t, w.stack, honest, nil, resource.SearchLimits{Slack: 1}).Search(ctx, searchFor("mw", limited(n)))
		require.NoError(t, err)
		flipped := w.engine(t).FlipMore()
		b, err := w.server(t, w.stack, flipped, nil, resource.SearchLimits{Slack: 1}).Search(ctx, searchFor("mw", limited(n)))
		require.NoError(t, err)
		require.True(t, proto.Equal(a, b), "%d: %v and %v", n, foundNames(t, a), foundNames(t, b))
		require.Equal(t, n < 3, a.GetMore())
		require.Equal(t, limitsOf(honest.Queries()), limitsOf(flipped.Queries()))
	}

	short := w.engine(t).FindWith(func(q search.Query) ([]search.Candidate, bool) {
		return nil, true
	})
	res, err := w.server(t, w.stack, short, nil, resource.SearchLimits{}).Search(ctx, searchFor("mw"))
	require.NoError(t, err)
	require.Empty(t, res.GetHits())
	require.False(t, res.GetMore())
	require.Len(t, short.Queries(), 1)
}

func limitsOf(qs []search.Query) []int {
	out := []int{}
	for _, q := range qs {
		out = append(out, q.Limit)
	}
	return out
}

// refsOf is every robot a request reads by its key: a List's filters by
// reference, and a Get.
func refsOf(t *testing.T, req any) []pdid.Id {
	out := []pdid.Id{}
	switch r := req.(type) {
	case *app.RobotListRequest:
		for _, f := range r.GetFilters() {
			if f.HasRef() {
				id, err := pdid.From(f.GetRef().GetId())
				require.NoError(t, err)
				out = append(out, id)
			}
		}
	case *app.RobotGetRequest:
		id, err := pdid.From(r.GetRef().GetId())
		require.NoError(t, err)
		out = append(out, id)
	}
	return out
}

// TestSearchReadsOnAnEnginesWordOnlyWhatItsQueryLetThrough: of what a lying
// engine answers, a candidate of a type not asked about, of the wrong domain,
// outside the rows the relations let the caller read, answered twice, or past
// as many as were asked for, is dropped before anything is read. A candidate
// of another tenant cannot be told from one of the caller's before it is
// read, so it is read -- through the wall, which answers nothing of it -- and
// is not answered.
func TestSearchReadsOnAnEnginesWordOnlyWhatItsQueryLetThrough(t *testing.T) {
	w := newSearched(t)
	w.guarded(t)
	mine := w.robot(t, w.Tenant, "lx-mine", "")
	theirs := w.robot(t, w.other, "lx-theirs", "")
	refused := w.robot(t, w.Tenant, "lx-refused", "")
	w.rels.Refuse(refused)
	past := w.robot(t, w.Tenant, "lx-past", "")
	thing := w.thing(t, "lx-thing")

	read := []pdid.Id{}
	counted := pd.InterceptBuild([]grpc.UnaryServerInterceptor{func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		read = append(read, refsOf(t, req)...)
		return next(ctx, req)
	}}, nil)
	g, err := pd.NewRelations(w.rels, relation.Options{Entities: []string{"*.*"}})
	require.NoError(t, err)
	stack := w.stackOf(t, g, counted)

	e := w.engine(t)
	e.FindWith(func(q search.Query) ([]search.Candidate, bool) {
		vs := []search.Candidate{
			{Type: "robot", ID: mine}, {Type: "robot", ID: theirs}, {Type: "robot", ID: refused},
			{Type: "robot", ID: thing}, {Type: "cell", ID: mine}, {Type: "robot", ID: mine},
		}
		for len(vs) < q.Limit {
			vs = append(vs, search.Candidate{Type: "robot", ID: mine})
		}
		return append(vs, search.Candidate{Type: "robot", ID: past}), true
	})
	res, err := w.server(t, stack, e, nil, resource.SearchLimits{}).Search(w.as(w.ctx), searchFor("lx", limited(5)))
	require.NoError(t, err)
	require.Equal(t, []string{"lx-mine"}, foundNames(t, res))
	for _, q := range e.Queries() {
		for _, k := range q.Kinds {
			if k.Type == "robot" {
				require.Equal(t, search.Only(w.Tenant), k.Tenants)
				require.NotContains(t, k.Readable.IDs, refused)
				require.Contains(t, k.Readable.IDs, past)
			}
		}
	}
	require.ElementsMatch(t, []pdid.Id{mine, theirs}, read, "read: %v", read)

	// With no relations every row is readable, and the identifier's domain is
	// all that tells a thing from a robot before it is read.
	read = nil
	e = w.engine(t)
	e.FindWith(func(search.Query) ([]search.Candidate, bool) {
		return []search.Candidate{{Type: "robot", ID: thing}, {Type: "robot", ID: mine}}, false
	})
	res, err = w.server(t, w.stackOf(t, nil, counted), e, nil, resource.SearchLimits{}).Search(w.as(w.ctx), searchFor("lx", limited(5)))
	require.NoError(t, err)
	require.Equal(t, []string{"lx-mine"}, foundNames(t, res))
	require.Equal(t, []pdid.Id{mine}, read, "an identifier of another type was read as a robot")
}

// TestSearchDropsACandidateTheRelationsRefuseWhenItIsRead: where the
// relationship engine lists a row and then refuses a read of it -- the two can
// disagree for a moment in a real engine -- the List the candidates are read
// back by leaves that row out, as a List filtered by reference leaves out a
// key it refuses, and answers the rest: the search is not failed by a row the
// caller cannot read.
func TestSearchDropsACandidateTheRelationsRefuseWhenItIsRead(t *testing.T) {
	w := newSearched(t)
	w.guarded(t)
	a := w.robot(t, w.Tenant, "rr-a", "")
	b := w.robot(t, w.Tenant, "rr-b", "")
	refused := w.robot(t, w.Tenant, "rr-refused", "")
	w.rels.ListWith(func(l relation.Listing) ([]pdid.Id, bool) {
		if l.Type == "robot" {
			return []pdid.Id{a, b, refused}, false
		}
		return nil, true
	})
	w.rels.RefuseWith(func(_ relation.Query, v relation.Item) bool { return v.Object == refused })

	e := w.engine(t)
	for _, r := range []*pdpb.SearchRequest{searchFor("rr", ofTypes("app.Robot")), searchFor("rr")} {
		res, err := w.server(t, w.stack, e, nil, resource.SearchLimits{}).Search(w.as(w.ctx), r)
		require.NoError(t, err)
		require.ElementsMatch(t, []string{"rr-a", "rr-b"}, foundNames(t, res))
		require.False(t, res.GetMore())
	}
	checked := false
	for _, q := range w.rels.Queries() {
		for _, v := range q.Items {
			checked = checked || v.Object == refused
		}
	}
	require.True(t, checked, "the refused row was never asked about; the test is not about that")
}

// TestSearchWaitsOnSoManyEngineCalls: an engine that hangs, ignoring its
// deadline, holds a place for each call it was asked until it returns; with
// every place held, a search is Unavailable at once, without asking it; once
// it returns, searches are answered again.
func TestSearchWaitsOnSoManyEngineCalls(t *testing.T) {
	w := newSearched(t)
	w.robot(t, w.Tenant, "busy", "")
	x := require.New(t)

	held := make(chan struct{})
	var once sync.Once
	free := func() { once.Do(func() { close(held) }) }
	t.Cleanup(free)
	e := w.engine(t)
	e.OnFind().Before(func(context.Context) error {
		<-held
		return nil
	})
	srv := w.server(t, w.stack, e, nil, resource.SearchLimits{EngineCalls: 2, EngineTimeout: 200 * time.Millisecond})
	ctx := w.as(w.ctx)

	for range 2 {
		_, err := srv.Search(ctx, searchFor("busy"))
		x.Equal(codes.Unavailable, status.Code(err))
	}
	x.Len(e.Queries(), 2)

	at := time.Now()
	_, err := srv.Search(ctx, searchFor("busy"))
	x.Equal(codes.Unavailable, status.Code(err))
	x.Less(time.Since(at), 200*time.Millisecond, "waited on an engine with every place held")
	x.Len(e.Queries(), 2, "asked with every place held")

	free()
	x.Eventually(func() bool {
		res, err := srv.Search(ctx, searchFor("busy"))
		return err == nil && len(res.GetHits()) == 1
	}, 5*time.Second, 10*time.Millisecond)
}

// TestSearchCostsOneForEachTypeItSearches: what the limit charges a search is
// one for each type it searches -- every type that declares one when it names
// none -- and not one for the whole.
func TestSearchCostsOneForEachTypeItSearches(t *testing.T) {
	x := require.New(t)
	all := len(pd.SearchNames.Types())
	x.Greater(all, 1)
	x.Equal(all, pd.Cost(pdpb.ResourceService_Search_FullMethodName, searchFor("arm")))
	x.Equal(1, pd.Cost(pdpb.ResourceService_Search_FullMethodName, searchFor("arm", ofTypes("app.Robot"))))
	x.Equal(2, pd.Cost(pdpb.ResourceService_Search_FullMethodName, searchFor("arm", ofTypes("app.Robot", "shared.Thing"))))
	x.Equal(all, pd.Cost(pdpb.ResourceService_Search_FullMethodName, searchFor("arm", ofTypes(slices.Repeat([]string{"app.Robot"}, all+5)...))))
}
