package cmd_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/lesomnus/z"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/config/searchtest"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/resource"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/cmd"
	"github.com/lesomnus/payday/internal/apptest/server/core"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// What an app's layer is called for that no caller is shown: the reads payday
// makes of the served stack on its own account. docs/guide/search.md, "What a
// layer's read is called for", and docs/guide/server.md, "A read in a layer
// answers a question", say what these hold.

// passed is one read that went through a layer: which, how many rows it
// answered, and what gRPC says was dispatched there -- "" where it says
// nothing.
type passed struct {
	read       string
	rows       int
	dispatched string
}

// passing keeps every read of a robot, a joint and a tenant that goes through
// the layer [passing.layer] makes, in the order they went.
type passing struct {
	mu sync.Mutex
	vs []passed
}

func (p *passing) layer() app.Builder {
	return app.BuilderFunc(func(next app.Server) (app.Server, error) {
		return passingLayer{app.NewOverlay(next), p}, nil
	})
}

func (p *passing) keep(ctx context.Context, read string, rows int) {
	m, _ := grpc.Method(ctx)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.vs = append(p.vs, passed{read, rows, m})
}

// take is what went through since it was last taken.
func (p *passing) take() []passed {
	p.mu.Lock()
	defer p.mu.Unlock()
	vs := p.vs
	p.vs = nil
	if vs == nil {
		return []passed{}
	}
	return vs
}

type passingLayer struct {
	app.Overlay
	p *passing
}

func (s passingLayer) Robot() app.RobotServiceServer {
	return passingRobots{s.Overlay.Robot(), s.p}
}

func (s passingLayer) Joint() app.JointServiceServer {
	return passingJoints{s.Overlay.Joint(), s.p}
}

func (s passingLayer) Tenant() app.TenantServiceServer {
	return passingTenants{s.Overlay.Tenant(), s.p}
}

type passingRobots struct {
	app.RobotServiceServer
	p *passing
}

func (s passingRobots) Get(ctx context.Context, req *app.RobotGetRequest) (*app.Robot, error) {
	v, err := s.RobotServiceServer.Get(ctx, req)
	s.p.keep(ctx, "Robot.Get", one(err))
	return v, err
}

func (s passingRobots) List(ctx context.Context, req *app.RobotListRequest) (*app.RobotListResponse, error) {
	v, err := s.RobotServiceServer.List(ctx, req)
	s.p.keep(ctx, "Robot.List", len(v.GetItems()))
	return v, err
}

type passingJoints struct {
	app.JointServiceServer
	p *passing
}

func (s passingJoints) Get(ctx context.Context, req *app.JointGetRequest) (*app.Joint, error) {
	v, err := s.JointServiceServer.Get(ctx, req)
	s.p.keep(ctx, "Joint.Get", one(err))
	return v, err
}

type passingTenants struct {
	app.TenantServiceServer
	p *passing
}

func (s passingTenants) Get(ctx context.Context, req *app.TenantGetRequest) (*app.Tenant, error) {
	v, err := s.TenantServiceServer.Get(ctx, req)
	s.p.keep(ctx, "Tenant.Get", one(err))
	return v, err
}

func one(err error) int {
	if err != nil {
		return 0
	}
	return 1
}

// TestSearchReadsThroughALayerMoreRowsThanItAnswers: a search calls an app's
// layer's List and Get for rows it never answers, wherever the layer is in the
// served stack -- above the gate or behind it -- and these are the counts the
// guide gives, for a small arrangement: six robots indexed as "rd-…", one of
// them erased since and one renamed, and three joints.
//
//   - With an engine, a type with a List filtered by reference is read back by
//     one List of the candidates: the engine is asked for the limit, one and
//     the slack, and every candidate it answers is read -- a row a literal
//     mode then drops among them -- for two hits.
//   - Asked again, only what was not read is read: a second List.
//   - A type with no such List is read back by a Get for each candidate.
//   - With no engine, the type's List is read page by page, every row the
//     caller may read, whatever matched; a type with no List is not read.
func TestSearchReadsThroughALayerMoreRowsThanItAnswers(t *testing.T) {
	w := newSearched(t)
	robots := map[string]pdid.Id{}
	for _, v := range []string{"rd-a", "rd-b", "rd-c", "rd-d", "rd-e", "rd-f", "zz"} {
		robots[v] = w.robot(t, w.Tenant, v, "")
	}
	for _, v := range []string{"jd-1", "jd-2", "jd-3"} {
		w.keep(t)(w.Ungated.Joint().Add(w.ctx, app.JointAddRequest_builder{
			Robot: app.RobotRef_builder{Id: robots["rd-c"].Bytes()}.Build(), Alias: v,
		}.Build()))
	}
	indexed := slices.Clone(w.rows)
	// Since the index was written: rd-a erased, an entry the index has not
	// caught up with, and rd-b renamed, which the index still has as "rd-b".
	w.erase(t, robots["rd-a"])
	_, err := w.Ungated.Robot().Patch(w.ctx, app.RobotPatchRequest_builder{
		Ref:         app.RobotRef_builder{Id: robots["rd-b"].Bytes()}.Build(),
		DateUpdated: w.robotAt(t, robots["rd-b"]).GetDateUpdated(),
		Alias:       z.Ptr("qq-b"),
	}.Build())
	require.NoError(t, err)
	ctx := w.as(w.ctx)

	stacks := []struct {
		name  string
		stack func(l app.Builder) app.Server
	}{
		{"behind the gate", func(l app.Builder) app.Server { return w.stackOf(t, nil, l) }},
		{"above the gate", func(l app.Builder) app.Server {
			s, err := app.Build(w.stackOf(t, nil), l)
			require.NoError(t, err)
			return s
		}},
	}
	type tc struct {
		name   string
		engine bool
		limits resource.SearchLimits
		req    *pdpb.SearchRequest
		asked  []int // what the engine was asked for, each time
		passed []passed
		hits   []string
		more   bool
		unread map[string]pdpb.SearchIncomplete_Reason
	}
	contains := matching(pdpb.SearchMatch_SEARCH_MATCH_CONTAINS)
	run := func(t *testing.T, stack func(app.Builder) app.Server, c tc) {
		x := require.New(t)
		p := &passing{}
		var e *pdtest.SearchEngine
		if c.engine {
			e = pdtest.NewSearchEngine(t)
			w.indexOf(t, e, indexed)
		}
		res, err := w.server(t, stack(p.layer()), e, nil, c.limits).Search(ctx, c.req)
		x.NoError(err)
		x.Equal(c.hits, foundNames(t, res))
		x.Equal(c.more, res.GetMore())
		if c.unread == nil {
			c.unread = map[string]pdpb.SearchIncomplete_Reason{}
		}
		x.Equal(c.unread, reasons(res))
		if e != nil {
			x.Equal(c.asked, limitsOf(e.Queries()))
		}
		x.Equal(c.passed, p.take())
	}
	cases := []tc{
		{
			name: "engine, a List by reference", engine: true,
			req:   searchFor("rd", ofTypes("app.Robot"), limited(2), contains),
			asked: []int{2 + 1 + resource.DefaultSlack},
			// rd-a is answered by no List, and qq-b is read and dropped.
			passed: []passed{{"Robot.List", 5, ""}},
			hits:   []string{"rd-c", "rd-d"}, more: true,
		},
		{
			name: "engine, asked again", engine: true, limits: resource.SearchLimits{Slack: 1},
			req:   searchFor("rd", ofTypes("app.Robot"), limited(2), contains),
			asked: []int{4, 16},
			// rd-a to rd-d, of which two survive; then rd-e and rd-f alone.
			passed: []passed{{"Robot.List", 3, ""}, {"Robot.List", 2, ""}},
			hits:   []string{"rd-c", "rd-d"}, more: true,
		},
		{
			name: "engine, the mode the engine's word stands in", engine: true,
			req:   searchFor("rd", ofTypes("app.Robot"), limited(2)),
			asked: []int{2 + 1 + resource.DefaultSlack},
			// qq-b is not matched again, and is a hit.
			passed: []passed{{"Robot.List", 5, ""}},
			hits:   []string{"qq-b", "rd-c"}, more: true,
		},
		{
			name: "engine, a Get each", engine: true,
			req:    searchFor("jd", ofTypes("app.Joint"), limited(1), contains),
			asked:  []int{1 + 1 + resource.DefaultSlack},
			passed: []passed{{"Joint.Get", 1, ""}, {"Joint.Get", 1, ""}, {"Joint.Get", 1, ""}},
			hits:   []string{"jd-1"}, more: true,
		},
		{
			name:   "no engine, the List",
			req:    searchFor("rd", ofTypes("app.Robot"), limited(2), contains),
			passed: []passed{{"Robot.List", 6, ""}},
			hits:   []string{"rd-c", "rd-d"}, more: true,
		},
		{
			name:   "no engine, no List",
			req:    searchFor("jd", ofTypes("app.Joint"), limited(1), contains),
			passed: []passed{},
			hits:   []string{},
			unread: map[string]pdpb.SearchIncomplete_Reason{"app.Joint": pdpb.SearchIncomplete_REASON_NO_LIST},
		},
	}
	for _, s := range stacks {
		t.Run(s.name, func(t *testing.T) {
			for _, c := range cases {
				t.Run(c.name, func(t *testing.T) { run(t, s.stack, c) })
			}
		})
	}

	// And with no engine, a page at a time: past one page of the List, a
	// second.
	for i := range pd.RobotPageLimit {
		w.robot(t, w.Tenant, fmt.Sprintf("zz-%03d", i), "")
	}
	for _, s := range stacks {
		t.Run(s.name+"/no engine, two pages", func(t *testing.T) {
			run(t, s.stack, tc{
				req:    searchFor("rd", ofTypes("app.Robot"), limited(2), contains),
				passed: []passed{{"Robot.List", pd.RobotPageLimit, ""}, {"Robot.List", 6, ""}},
				hits:   []string{"rd-c", "rd-d"}, more: true,
			})
		})
	}
}

// viewing is the guide's layer that keeps a count of the robots a caller was
// shown by its own Get, and of nothing else; docs/guide/search.md, "What a
// layer's read is called for".
type viewing struct {
	app.Overlay
	views *views
}

type viewingRobots struct {
	app.RobotServiceServer
	views *views
}

func (s viewing) Robot() app.RobotServiceServer {
	return viewingRobots{s.Overlay.Robot(), s.views}
}

func (s viewingRobots) Get(ctx context.Context, req *app.RobotGetRequest) (*app.Robot, error) {
	v, err := s.RobotServiceServer.Get(ctx, req)
	if err != nil {
		return nil, err
	}
	// payday calls this Get for rows nobody is shown -- a search's candidates,
	// what the gate asks about before a write -- with what gRPC dispatched
	// being that search, or that write. Only a caller's own Get is a view.
	if m, _ := grpc.Method(ctx); m == app.RobotService_Get_FullMethodName {
		s.views.Add(ctx, v.GetId())
	}
	return v, nil
}

// views is what [viewing] counts with.
type views struct {
	mu sync.Mutex
	of map[string]int
}

func (v *views) Add(_ context.Context, id []byte) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.of == nil {
		v.of = map[string]int{}
	}
	v.of[string(id)]++
}

func (v *views) count(id pdid.Id) int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.of[string(id.Bytes())]
}

// TestALayerTellsACallersOwnReadByWhatWasDispatched: over the wire, what
// `grpc.Method` answers inside a layer's read is the RPC gRPC dispatched --
// the entity's own Get or List for a caller's call to it, Search for each read
// a search makes, the write for each read the gate makes before it of an edge
// the write sets -- and only the layers behind the gate see the gate's. A name
// the write's own row is named by is resolved by the server behind, and no
// layer is called for it. The resource stream and an
// entity's own Watch call no layer at all. A call made in process, with no
// gRPC, has no method. So the guide's view counter counts the caller's own Get
// and nothing else; with the check taken out it counts the gate's read of the
// robot a joint is added onto, and the Get in process, as well -- three views
// of a robot a caller was shown once.
func TestALayerTellsACallersOwnReadByWhatWasDispatched(t *testing.T) {
	for _, engine := range []bool{false, true} {
		t.Run(map[bool]string{false: "no engine", true: "engine"}[engine], func(t *testing.T) {
			x := require.New(t)
			var w *searched
			var e *pdtest.SearchEngine
			if !engine {
				w = newSearched(t)
			} else {
				e = pdtest.NewSearchEngine(t)
				b, ctx := buildFrom(t, cmd.Config{
					Db:     dbOf(t),
					Watch:  config.WatchConfig{Broker: config.BrokerMemory},
					Search: searchtest.Named(t, e),
				})
				w = newSearchedOn(t, b, ctx)
			}
			arm := w.robot(t, w.Tenant, "md-a", "")
			ref := app.RobotRef_builder{Id: arm.Bytes()}.Build()
			w.keep(t)(w.Ungated.Joint().Add(w.ctx, app.JointAddRequest_builder{Robot: ref, Alias: "md-j"}.Build()))
			if engine {
				w.index(t, e)
			}

			behind, above, seen := &passing{}, &passing{}, &views{}
			viewed := app.BuilderFunc(func(next app.Server) (app.Server, error) {
				return viewing{app.NewOverlay(next), seen}, nil
			})
			// The stack `cmd.Build` assembles, on the sink it made -- whose
			// recorders publish what a call wrote, as the streams below need --
			// with the layers this test watches through.
			walled, ok := app.Find[pd.Sink](w.Walled)
			x.True(ok)
			stack, err := app.Build(walled, core.Build(w.Drv, w.Contents), pd.AuditBuild(), pd.SecretBuild(), behind.layer(), viewed, gateBuild(), above.layer())
			x.NoError(err)
			w.Walled = stack
			conn := pdtest.Serve(t, w.grpc(t))
			client := app.NewClient(conn)
			resources := pdpb.NewResourceServiceClient(conn)
			in := w.travels(w.ctx)

			both := func(what string, want []passed) {
				t.Helper()
				x.Equal(want, behind.take(), "%s: behind the gate", what)
				x.Equal(want, above.take(), "%s: above the gate", what)
			}

			_, err = client.Robot().Get(in, app.RobotGetRequest_builder{Ref: ref}.Build())
			x.NoError(err)
			both("a caller's Get", []passed{{"Robot.Get", 1, app.RobotService_Get_FullMethodName}})
			x.Equal(1, seen.count(arm))

			_, err = client.Robot().List(in, app.RobotListRequest_builder{}.Build())
			x.NoError(err)
			both("a caller's List", []passed{{"Robot.List", 1, app.RobotService_List_FullMethodName}})

			res, err := resources.Search(in, searchFor("md", ofTypes("app.Robot")))
			x.NoError(err)
			x.Equal([]string{"md-a"}, foundNames(t, res))
			both("a search of robots", []passed{{"Robot.List", 1, pdpb.ResourceService_Search_FullMethodName}})

			res, err = resources.Search(in, searchFor("md", ofTypes("app.Joint")))
			x.NoError(err)
			if engine {
				x.Equal([]string{"md-j"}, foundNames(t, res))
				both("a search of joints", []passed{{"Joint.Get", 1, pdpb.ResourceService_Search_FullMethodName}})
			} else {
				x.Empty(res.GetHits())
				both("a search of joints", []passed{})
			}

			// The gate reads the robot a joint is added onto by its Get,
			// through the layers behind it. The tenant a robot patched by its
			// slug is named through it does not read: the server behind
			// resolves the name within the wall.
			_, err = client.Joint().Add(in, app.JointAddRequest_builder{Robot: ref, Alias: "md-k"}.Build())
			x.NoError(err)
			x.Equal([]passed{{"Robot.Get", 1, app.JointService_Add_FullMethodName}}, behind.take(), "the gate's read of an edge")
			x.Equal([]passed{}, above.take(), "the gate's read of an edge, above the gate")

			_, err = client.Robot().Patch(in, app.RobotPatchRequest_builder{
				Ref:              app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: app.TenantRef_builder{Id: w.Tenant.Bytes()}.Build(), Alias: z.Ptr("md-a")}.Build()}.Build(),
				DateUpdatedForce: z.Ptr(true),
				Keeper:           z.Ptr("k"),
			}.Build())
			x.NoError(err)
			both("a Patch by a slug", []passed{})

			// The resource stream and an entity's own Watch read at the sink,
			// and call no layer: nothing goes through one while each sends its
			// snapshot, or the robot a caller patches -- by its key, which the
			// gate reads nothing for.
			watching, cancel := context.WithTimeout(in, 30*time.Second)
			defer cancel()
			stream, err := resources.Watch(watching, pdpb.WatchRequest_builder{}.Build())
			x.NoError(err)
			_, err = stream.Header()
			x.NoError(err)
			own, err := client.Robot().Watch(watching, app.RobotWatchRequest_builder{Filters: []*app.RobotFilter{app.RobotFilter_builder{Ref: ref}.Build()}}.Build())
			x.NoError(err)
			_, err = own.Recv() // the snapshot
			x.NoError(err)
			both("an entity's Watch, its snapshot", []passed{})

			_, err = client.Robot().Patch(in, app.RobotPatchRequest_builder{Ref: ref, DateUpdatedForce: z.Ptr(true), Keeper: z.Ptr("watched")}.Build())
			x.NoError(err)
			for {
				ev, err := stream.Recv()
				x.NoError(err)
				v := &app.Robot{}
				if ev.GetValue().UnmarshalTo(v) == nil && v.GetKeeper() == "watched" {
					break
				}
			}
			for sent := false; !sent; {
				res, err := own.Recv()
				x.NoError(err)
				for _, v := range res.GetItems() {
					sent = sent || v.GetValue().GetKeeper() == "watched"
				}
			}
			cancel()
			both("the streams", []passed{})

			// In process there is no gRPC, and nothing is dispatched.
			_, err = w.Walled.Robot().Get(w.as(w.ctx), app.RobotGetRequest_builder{Ref: ref}.Build())
			x.NoError(err)
			both("a Get in process", []passed{{"Robot.Get", 1, ""}})
			res, err = w.server(t, w.Walled, e, nil, resource.SearchLimits{}).Search(w.as(w.ctx), searchFor("md-a", ofTypes("app.Robot")))
			x.NoError(err)
			x.Equal([]string{"md-a"}, foundNames(t, res))
			both("a search in process", []passed{{"Robot.List", 1, ""}})

			x.Equal(1, seen.count(arm), "the caller was shown the robot once, by its own Get")
		})
	}
}
