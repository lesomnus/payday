package cmd_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"uuid"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/relation"
	"github.com/lesomnus/payday/resource"
	"github.com/lesomnus/payday/search"

	app "github.com/lesomnus/payday/internal/apptest"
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
// name of a row the app's own scope hides -- several, one equal to a guess and
// so ranked above every row the caller can read, enough to need the engine
// asked a second time -- with a row the relations refuse and a row of another
// tenant beside them, in every mode and at two limits, with the first slack
// and a slack of one, is answered exactly as it is once those rows are erased:
// the same hits, the same `more`, the same report. On both paths.
//
// Asked for the limit and one, a hidden candidate would take a place, and
// `more` would be false exactly for the guesses the hidden row's name starts
// with: its name, a letter at a time.
func TestSearchAnswersAsIfTheRowsItCannotReadWereNotThere(t *testing.T) {
	w := newSearched(t)
	w.rels = pdtest.NewEngine(t)
	g, err := pd.NewRelations(w.rels, relation.Options{Entities: []string{"*.*"}})
	require.NoError(t, err)

	hidden := []pdid.Id{}
	for _, v := range []string{"hush", "hush-alpha", "h-1", "h-2", "h-3", "h-4", "h-5", "h-6", "q-hidden"} {
		hidden = append(hidden, w.robot(t, w.Tenant, v, ""))
	}
	refused := w.robot(t, w.Tenant, "hush-refused", "")
	w.rels.Refuse(refused)
	theirs := w.robot(t, w.other, "hush-theirs", "")
	stack := w.scopedStack(t, g, robotsHidden{ids: &hidden})

	ctx := w.as(w.ctx)
	_, err = stack.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: hidden[1].Bytes()}.Build()}.Build())
	require.Error(t, err, "the hidden row is readable; the test is wrong")

	guesses := []string{"h", "hu", "hus", "hush", "hush-", "hush-a", "hush-al", "hush-alp", "hush-b", "hush-x", "hx", "q"}
	for _, v := range guesses {
		w.robot(t, w.Tenant, v+"z1", "")
		w.robot(t, w.Tenant, v+"z2", "")
	}

	modes := []pdpb.SearchMatch{pdpb.SearchMatch_SEARCH_MATCH_UNSPECIFIED, pdpb.SearchMatch_SEARCH_MATCH_EXACT, pdpb.SearchMatch_SEARCH_MATCH_PREFIX, pdpb.SearchMatch_SEARCH_MATCH_CONTAINS}
	limits := []resource.SearchLimits{{}, {Slack: 1}}
	type asked struct {
		engine bool
		limits int
		mode   pdpb.SearchMatch
		guess  string
		limit  uint32
	}
	answers := func(t *testing.T, again bool) map[asked]*pdpb.SearchResponse {
		out := map[asked]*pdpb.SearchResponse{}
		for _, engine := range []bool{false, true} {
			for i, l := range limits {
				var e *pdtest.SearchEngine
				if engine {
					e = w.engine(t)
				}
				srv := w.server(t, stack, e, nil, l)
				searches := 0
				for _, m := range modes {
					for _, v := range guesses {
						for _, n := range []uint32{1, 2} {
							res, err := srv.Search(ctx, searchFor(v, ofTypes("app.Robot"), limited(n), matching(m)))
							require.NoError(t, err)
							out[asked{engine, i, m, v, n}] = res
							searches++
						}
					}
				}
				if e != nil && again && l.Slack == 1 {
					// With a slack of one, the hidden rows ranked first are
					// what has it asked again.
					require.Greater(t, len(e.Queries()), searches, "the engine was never asked again; the test is not about that")
				}
			}
		}
		return out
	}

	before := answers(t, true)
	for k, res := range before {
		for _, v := range foundNames(t, res) {
			require.NotContains(t, []string{"hush", "hush-alpha", "hush-refused", "hush-theirs", "q-hidden"}, v, "%+v", k)
		}
	}

	w.erase(t, append(slices.Clone(hidden), refused, theirs)...)
	after := answers(t, false)
	for k, res := range after {
		require.True(t, proto.Equal(res, before[k]), "%+v: %v more=%v, and with the rows it cannot read erased %v more=%v", k, foundNames(t, before[k]), before[k].GetMore(), foundNames(t, res), res.GetMore())
	}

	// And they are worth comparing: a short guess finds the caller's own rows
	// and says there are more, and a long one finds none.
	for _, engine := range []bool{false, true} {
		res := after[asked{engine, 0, pdpb.SearchMatch_SEARCH_MATCH_PREFIX, "hush-", 1}]
		require.Len(t, res.GetHits(), 1)
		require.True(t, res.GetMore())
		res = after[asked{engine, 0, pdpb.SearchMatch_SEARCH_MATCH_PREFIX, "hush-alp", 2}]
		require.Equal(t, []string{"hush-alpz1", "hush-alpz2"}, foundNames(t, res))
		require.False(t, res.GetMore())
	}
}

// TestSearchAtItsCapSaysThereMayBeMore: when as many candidates as a search
// reads were read and too few survived, while the engine still answered as
// many as it was asked for, `more` is true -- there may be more -- and never
// false. That is the one thing rows the caller cannot read still show: here,
// that the answer is empty with `more` true, where with them erased the
// caller's own row is found. And however the engine answers, it is asked no
// more than the cap's worth and no more than the cap's worth is read.
func TestSearchAtItsCapSaysThereMayBeMore(t *testing.T) {
	w := newSearched(t)
	hidden := []pdid.Id{}
	for _, v := range []string{"cap-1", "cap-2", "cap-3", "cap-4", "cap-5", "cap-6"} {
		hidden = append(hidden, w.robot(t, w.Tenant, v, ""))
	}
	// Found only inside its name, and so ranked below every hidden one.
	w.robot(t, w.Tenant, "x-cap", "")

	read := []pdid.Id{}
	counted := pd.InterceptBuild([]grpc.UnaryServerInterceptor{func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		read = append(read, refsOf(t, req)...)
		return next(ctx, req)
	}}, nil)
	stack := w.scopedStack(t, nil, robotsHidden{ids: &hidden}, counted)
	ctx := w.as(w.ctx)
	limits := resource.SearchLimits{Slack: 1, Candidates: 4}

	t.Run("hidden rows fill the cap", func(t *testing.T) {
		x := require.New(t)
		e := w.engine(t)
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

	t.Run("erased, the caller's row is found", func(t *testing.T) {
		x := require.New(t)
		w.erase(t, hidden...)
		res, err := w.server(t, stack, w.engine(t), nil, limits).Search(ctx, searchFor("cap", ofTypes("app.Robot"), limited(1), matching(pdpb.SearchMatch_SEARCH_MATCH_CONTAINS)))
		x.NoError(err)
		x.Equal([]string{"x-cap"}, foundNames(t, res))
		x.False(res.GetMore())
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
