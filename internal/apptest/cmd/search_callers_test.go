package cmd_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/gate"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/relation"
	"github.com/lesomnus/payday/resource"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/cmd"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// Who a search reads for, over the wire: what `auth` decides of the method
// dispatched -- whether it is served to anybody, whether a delegation covers
// it -- says nothing of the Lists a search reads, so each type is read for
// such a caller only where the guard is told so of its List: by the public
// set, or by what the verifier said the delegation covers. By default
// neither names any. And what a search is to the relations under an RPC gRPC
// dispatched.

// served is the app's stack and a search of it, behind `auth` and the gate,
// with a guard told no public set.
func (w *searched) served(t *testing.T, stack app.Server, e *pdtest.SearchEngine, r auth.Resolver, public func(string) bool) *grpc.ClientConn {
	t.Helper()
	return w.servedTold(t, stack, e, r, public, nil)
}

// servedTold is [searched.served] with the guard told `told` as its public
// set.
func (w *searched) servedTold(t *testing.T, stack app.Server, e *pdtest.SearchEngine, r auth.Resolver, public, told func(string) bool) *grpc.ClientConn {
	t.Helper()
	g := grpc.NewServer(grpc.ChainUnaryInterceptor(
		auth.InterceptorUnary(auth.Plain(), r, public),
		gate.Unary(nil),
	))
	app.RegisterServer(g, stack)
	guard := cmd0.Server.Guard(nil)
	guard.Public = told
	pdpb.RegisterResourceServiceServer(g, w.serverWith(t, stack, e, guard, resource.SearchLimits{}))
	return pdtest.Serve(t, g)
}

// TestSearchServedToAnybodyFindsNothing: a deployment that serves Search to
// callers with no credential has those calls refused every type --
// Unauthenticated where the request names one, an empty answer where it does
// not -- and not answered what a global type's wall, which needs no tenant,
// would answer a read with no frame. The type's own List is refused them on
// the way in.
func TestSearchServedToAnybodyFindsNothing(t *testing.T) {
	w := newSearched(t)
	w.thing(t, "pub-thing")
	public := func(m string) bool {
		return auth.PublicDefault(m) || m == pdpb.ResourceService_Search_FullMethodName
	}

	w.paths(t, func(t *testing.T, e *pdtest.SearchEngine) {
		x := require.New(t)
		conn := w.served(t, w.stack, e, cmd.Resolver(w.Ungated), public)

		_, err := app.NewThingServiceClient(conn).List(w.ctx, app.ThingListRequest_builder{}.Build())
		x.Equal(codes.Unauthenticated, status.Code(err), "its List is not served to anybody")

		client := pdpb.NewResourceServiceClient(conn)
		_, err = client.Search(w.ctx, searchFor("pub", ofTypes("shared.Thing")))
		x.Equal(codes.Unauthenticated, status.Code(err))
		res, err := client.Search(w.ctx, searchFor("pub"))
		x.NoError(err)
		x.Empty(res.GetHits())
		x.False(res.GetMore())

		// And with a credential, found.
		res, err = client.Search(w.travels(w.ctx), searchFor("pub"))
		x.NoError(err)
		x.Equal([]string{"pub-thing"}, foundNames(t, res))
	})
}

// TestSearchByADelegationFindsNothing: an agent holding a delegation -- the
// app's verifier, which marks its frame Delegated and is then all that stands
// between the agent and what its person may do -- is refused every type,
// PermissionDenied: whether the delegation covers Search or not, and whether
// or not it covers the List each type is read by. Its verifier was asked about
// the method dispatched, and is not asked again.
func TestSearchByADelegationFindsNothing(t *testing.T) {
	w := newSearched(t)
	w.robot(t, w.Tenant, "dg-robot", "")

	for _, covers := range []map[string]bool{
		{pdpb.ResourceService_Search_FullMethodName: true},
		{pdpb.ResourceService_Search_FullMethodName: true, app.RobotService_List_FullMethodName: true},
	} {
		w.paths(t, func(t *testing.T, e *pdtest.SearchEngine) {
			x := require.New(t)
			verify := func(ctx context.Context, c auth.PresenceCall) (*frame.Frame, error) {
				if !covers[c.Method] {
					return nil, status.Error(codes.PermissionDenied, "not delegated")
				}
				f := frame.New(w.Holder, w.Tenant, frame.Whole())
				f.Delegated = true
				return f, nil
			}
			conn := w.served(t, w.stack, e, auth.Represent(cmd.Resolver(w.Ungated), verify), auth.PublicDefault)
			ctx := metadata.AppendToOutgoingContext(w.travels(w.ctx), auth.PresenceHeader, "delegation-1", auth.SubjectHeader, w.Holder.String())

			listed, err := app.NewRobotServiceClient(conn).List(ctx, app.RobotListRequest_builder{}.Build())
			if covers[app.RobotService_List_FullMethodName] {
				x.NoError(err)
				x.Len(listed.GetItems(), 1)
			} else {
				x.Equal(codes.PermissionDenied, status.Code(err), "the delegation does not cover List")
			}

			client := pdpb.NewResourceServiceClient(conn)
			_, err = client.Search(ctx, searchFor("dg", ofTypes("app.Robot")))
			x.Equal(codes.PermissionDenied, status.Code(err))
			x.Contains(status.Convert(err).Message(), "delegation")
			res, err := client.Search(ctx, searchFor("dg"))
			x.NoError(err)
			x.Empty(res.GetHits())
			if e != nil {
				x.Empty(e.Queries())
			}

			// Undelegated, the same holder finds it.
			res, err = client.Search(w.travels(w.ctx), searchFor("dg"))
			x.NoError(err)
			x.Equal([]string{"dg-robot"}, foundNames(t, res))
		})
	}
}

// TestSearchServedToAnybodyFindsWhatThePublicSetNames: a deployment that
// makes Search public and tells the guard the same set finds for a caller
// with no credential the types whose List the set names, as each List answers
// nobody: a global type's rows; and of a type behind the wall, whose List
// answers nobody Unauthenticated -- there is no tenant to narrow it by --
// that refusal where the request names the type, and nothing where it does
// not, rather than a failed search.
func TestSearchServedToAnybodyFindsWhatThePublicSetNames(t *testing.T) {
	w := newSearched(t)
	w.thing(t, "pa-thing")
	w.robot(t, w.Tenant, "pa-robot", "")

	for _, robots := range []bool{false, true} {
		methods := []string{pdpb.ResourceService_Search_FullMethodName, app.ThingService_List_FullMethodName}
		if robots {
			methods = append(methods, app.RobotService_List_FullMethodName)
		}
		public := publicAnd(methods...)
		t.Run(map[bool]string{false: "things", true: "things and robots"}[robots], func(t *testing.T) {
			w.paths(t, func(t *testing.T, e *pdtest.SearchEngine) {
				x := require.New(t)
				conn := w.servedTold(t, w.stack, e, cmd.Resolver(w.Ungated), public, public)

				_, listed := app.NewRobotServiceClient(conn).List(w.ctx, app.RobotListRequest_builder{}.Build())
				x.Equal(codes.Unauthenticated, status.Code(listed), "the Robot List, to nobody")

				client := pdpb.NewResourceServiceClient(conn)
				res, err := client.Search(w.ctx, searchFor("pa"))
				x.NoError(err)
				x.Equal([]string{"pa-thing"}, foundNames(t, res))
				res, err = client.Search(w.ctx, searchFor("pa", ofTypes("shared.Thing")))
				x.NoError(err)
				x.Equal([]string{"pa-thing"}, foundNames(t, res))
				_, err = client.Search(w.ctx, searchFor("pa", ofTypes("app.Robot")))
				x.Equal(codes.Unauthenticated, status.Code(err))
				if robots {
					x.Equal(status.Convert(listed).Message(), status.Convert(err).Message(), "what the List answers nobody")
				}
				if e != nil {
					thing, ok := pd.SearchNames.Entity("shared.Thing")
					x.True(ok)
					for _, q := range e.Queries() {
						for _, k := range q.Kinds {
							x.Equal(thing.Type, k.Type, "only the type nobody may read is asked of the engine")
						}
					}
				}
			})
		})
	}
}

// TestSearchByADelegationFindsWhatItCovers: an agent whose verifier said its
// delegation covers Search and the Robot List finds robots, and nothing of a
// type the delegation does not cover -- PermissionDenied where the request
// names it. The verifier is asked once, of Search.
func TestSearchByADelegationFindsWhatItCovers(t *testing.T) {
	w := newSearched(t)
	w.robot(t, w.Tenant, "dc-robot", "")
	w.thing(t, "dc-thing")
	covers := map[string]bool{pdpb.ResourceService_Search_FullMethodName: true, app.RobotService_List_FullMethodName: true}

	w.paths(t, func(t *testing.T, e *pdtest.SearchEngine) {
		x := require.New(t)
		asked := 0
		verify := func(ctx context.Context, c auth.PresenceCall) (*frame.Frame, error) {
			asked++
			if c.Method != pdpb.ResourceService_Search_FullMethodName {
				return nil, status.Error(codes.PermissionDenied, "not delegated")
			}
			f := frame.New(w.Holder, w.Tenant, frame.Whole())
			f.Delegated = true
			f.Covers = func(m string) bool { return covers[m] }
			return f, nil
		}
		conn := w.served(t, w.stack, e, auth.Represent(cmd.Resolver(w.Ungated), verify), auth.PublicDefault)
		ctx := metadata.AppendToOutgoingContext(w.travels(w.ctx), auth.PresenceHeader, "delegation-1", auth.SubjectHeader, w.Holder.String())
		client := pdpb.NewResourceServiceClient(conn)

		res, err := client.Search(ctx, searchFor("dc"))
		x.NoError(err)
		x.Equal([]string{"dc-robot"}, foundNames(t, res))
		x.Equal(1, asked)

		_, err = client.Search(ctx, searchFor("dc", ofTypes("shared.Thing")))
		x.Equal(codes.PermissionDenied, status.Code(err))
		x.Contains(status.Convert(err).Message(), "delegation")
	})
}

// TestSearchAsAnAccountItselfFindsNothing: a frame of an account calling as
// itself, made for methods that name Search and a type's List -- which only a
// resolver written by hand can make, since `pd.AccountMethod` names the app's
// own methods -- is refused every type, PermissionDenied. Its List is refused
// it too: the in-stack read is never wider than the direct one, and is not
// tried.
func TestSearchAsAnAccountItselfFindsNothing(t *testing.T) {
	w := newSearched(t)
	w.robot(t, w.Tenant, "ac-robot", "")
	w.thing(t, "ac-thing")
	methods := func(m string) bool {
		return pd.AccountMethod(m) || m == pdpb.ResourceService_Search_FullMethodName || m == app.RobotService_List_FullMethodName || m == app.ThingService_List_FullMethodName
	}
	ctx := frame.Into(w.ctx, frame.OfAccount(pdid.New(pd.HolderDomain), frame.Whole(), methods))

	w.paths(t, func(t *testing.T, e *pdtest.SearchEngine) {
		x := require.New(t)
		lctx, err := cmd0.Server.Guard(nil).Allow(ctx, app.RobotService_List_FullMethodName)
		x.NoError(err)
		_, err = w.stack.Robot().List(lctx, app.RobotListRequest_builder{}.Build())
		x.Equal(codes.PermissionDenied, status.Code(err), "its List")

		srv := w.server(t, w.stack, e, nil, resource.SearchLimits{})
		for _, typ := range []string{"app.Robot", "shared.Thing"} {
			_, err := srv.Search(ctx, searchFor("ac", ofTypes(typ)))
			x.Equal(codes.PermissionDenied, status.Code(err), typ)
		}
		res, err := srv.Search(ctx, searchFor("ac"))
		x.NoError(err)
		x.Empty(res.GetHits())
		if e != nil {
			x.Empty(e.Queries())
		}
	})
}

// TestSearchIsAskedOfTheRelationsAsSearch: over the wire, a row the relations
// refuse is not found, and what the relations are asked -- the listing a
// search narrows by, and the check of what it reads back -- names
// `/payday.ResourceService/Search` as its method, the RPC gRPC dispatched, and
// the type's List as the operation.
func TestSearchIsAskedOfTheRelationsAsSearch(t *testing.T) {
	w := newSearched(t)
	rels := w.guarded(t)
	w.robot(t, w.Tenant, "wr-mine", "")
	refused := w.robot(t, w.Tenant, "wr-refused", "")
	rels.Refuse(refused)

	w.paths(t, func(t *testing.T, e *pdtest.SearchEngine) {
		x := require.New(t)
		conn := w.served(t, w.stack, e, cmd.Resolver(w.Ungated), auth.PublicDefault)
		rels.Take()
		rels.TakeListings()

		res, err := pdpb.NewResourceServiceClient(conn).Search(w.travels(w.ctx), searchFor("wr", ofTypes("app.Robot")))
		x.NoError(err)
		x.Equal([]string{"wr-mine"}, foundNames(t, res))

		ls := rels.TakeListings()
		x.NotEmpty(ls)
		for _, l := range ls {
			x.Equal(pdpb.ResourceService_Search_FullMethodName, l.Method)
			x.Equal(app.RobotService_List_FullMethodName, l.By)
		}
		qs := rels.Take()
		if e != nil {
			x.NotEmpty(qs, "what was read back was not checked")
		}
		for _, q := range qs {
			x.Equal(pdpb.ResourceService_Search_FullMethodName, q.Method)
		}
	})
}

// TestSearchUnderASkipOfSearchIsNotAskedOfTheRelations: `relation.Options.Skip`
// is asked with the RPC gRPC dispatched, so an app that skips
// `/payday.ResourceService/Search` has its relations asked nothing for every
// read a search makes, and a row they refuse is found -- what an app that
// skips its own RPC gets for the reads inside it, and what it said. Skipping a
// type's List skips that RPC alone, and a search still asks.
func TestSearchUnderASkipOfSearchIsNotAskedOfTheRelations(t *testing.T) {
	w := newSearched(t)
	w.rels = pdtest.NewEngine(t)
	w.robot(t, w.Tenant, "sk-mine", "")
	refused := w.robot(t, w.Tenant, "sk-refused", "")
	w.rels.Refuse(refused)

	for _, skip := range []string{pdpb.ResourceService_Search_FullMethodName, app.RobotService_List_FullMethodName} {
		g, err := pd.NewRelations(w.rels, relation.Options{Entities: []string{"*.*"}, Skip: func(m string) bool { return m == skip }})
		require.NoError(t, err)
		stack := w.stackOf(t, g)
		t.Run(skip, func(t *testing.T) {
			w.paths(t, func(t *testing.T, e *pdtest.SearchEngine) {
				x := require.New(t)
				conn := w.served(t, stack, e, cmd.Resolver(w.Ungated), auth.PublicDefault)
				res, err := pdpb.NewResourceServiceClient(conn).Search(w.travels(w.ctx), searchFor("sk", ofTypes("app.Robot")))
				x.NoError(err)
				if skip == pdpb.ResourceService_Search_FullMethodName {
					x.ElementsMatch([]string{"sk-mine", "sk-refused"}, foundNames(t, res))
				} else {
					x.Equal([]string{"sk-mine"}, foundNames(t, res))
				}
			})
		})
	}
}
