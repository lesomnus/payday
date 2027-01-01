package cmd_test

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/lesomnus/payday/access"
	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/gate"
	"github.com/lesomnus/payday/grpcx"
	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/resource"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/cmd"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// Who `ResourceService/Watch` sends a row to, over the wire. Each row is a
// read of its type's Get made inside a stream gRPC dispatched, so what
// authentication decided of the stream -- whether it is served to anybody,
// whether a delegation covers it -- is asked again of the Get, as values the
// guard is told: the public set, and what the verifier said the delegation
// covers.

// across is this app's chain as [cmd.Server.Grpc] builds it, with what an app
// writes for itself made variable: the resolver, behind `auth.Represent` when
// `verify` is not nil; the public set the interceptor is given; and the one
// the guard is told. A nil `told` is a guard told nothing, wired as a
// `serve.go` that never mentions a public set: no `resource.WithGuard` either.
func (b *built) across(t *testing.T, verify auth.Presence, public, told auth.Public) *grpc.ClientConn {
	t.Helper()
	r := b.resolver()
	if verify != nil {
		r = auth.Represent(r, verify)
	}
	return b.acrossResolved(t, r, public, told)
}

// resolver is the resolver [cmd.Server.Grpc] builds.
func (b *built) resolver() auth.Resolver {
	return pd.AccountResolver(b.Ent, cmd.TenantHeader, b.Accounts, cmd.Resolver(b.Ungated))
}

// acrossResolved is [built.across] resolving who is calling with `r`.
func (b *built) acrossResolved(t *testing.T, r auth.Resolver, public, told auth.Public) *grpc.ClientConn {
	t.Helper()
	x := require.New(t)
	h := auth.Plain()
	limiter := cmd0.Server.Limiter()
	chain := grpcx.Serving(t.Context(), grpcx.WithDeadline(cmd0.Server.CallTimeout())).
		WithUnary(auth.InterceptorUnary(pd.App, h, r, public)).
		WithStream(auth.InterceptorStream(pd.App, h, r, public)).
		WithUnary(grpcx.LimitUnary(limiter, gate.ByTenant(), pd.Cost)).
		WithStream(grpcx.LimitStream(limiter, gate.ByTenant())).
		With(access.Config{Subjects: pd.Subjects, Refs: pd.SubjectRefs, Address: access.Peer, Downloads: b.Downloads, Writer: b.Access}.Interceptor()).
		With(gate.Interceptor(b.Policy)).
		With(b.Watch.Interceptor()).
		WithUnary(grpcx.ClosedUnary(cmd0.Server.Closed(pd.GeneralWrite)))
	g := grpc.NewServer(chain.ServerOptions()...)
	app.RegisterServer(g, b.Walled)

	walled, ok := app.Find[pd.Sink](b.Walled)
	x.True(ok)
	guard := cmd0.Server.Guard(b.Policy)
	opts := []resource.Option{}
	if told != nil {
		guard.Public = told
		opts = append(opts, resource.WithGuard(guard))
	}
	searching, err := pd.Search(b.Walled, guard, nil)
	x.NoError(err)
	opts = append(opts, resource.WithSearch(searching))
	resources, err := pd.Resources(b.Watch, walled.ResourceProjector(guard), opts...)
	x.NoError(err)
	pdpb.RegisterResourceServiceServer(g, resources)
	return pdtest.Serve(t, g)
}

// publicAnd is the default public set and `methods`.
func publicAnd(methods ...string) auth.Public {
	return func(m string) bool {
		if auth.PublicDefault(m) {
			return true
		}
		for _, v := range methods {
			if v == m {
				return true
			}
		}
		return false
	}
}

// opened is a resource stream that has been subscribed: its header is sent
// once it is.
func opened(ctx context.Context, conn *grpc.ClientConn) (grpc.ServerStreamingClient[pdpb.WatchEvent], error) {
	stream, err := pdpb.NewResourceServiceClient(conn).Watch(ctx, pdpb.WatchRequest_builder{}.Build())
	if err != nil {
		return nil, err
	}
	if _, err := stream.Header(); err != nil {
		return nil, err
	}
	return stream, nil
}

// refusedAtOpen is what a resource stream opened in `ctx` ends with before
// it is sent anything: a refusal as it opens, or -- for one that opened and
// is never sent anything -- the deadline of `ctx`.
func refusedAtOpen(ctx context.Context, conn *grpc.ClientConn) error {
	stream, err := pdpb.NewResourceServiceClient(conn).Watch(ctx, pdpb.WatchRequest_builder{}.Build())
	if err != nil {
		return err
	}
	_, err = stream.Recv()
	return err
}

// valueSent is the value of the next event `stream` is sent, unpacked.
func valueSent(t *testing.T, stream grpc.ServerStreamingClient[pdpb.WatchEvent]) (proto.Message, error) {
	t.Helper()
	for {
		event, err := stream.Recv()
		if err != nil {
			return nil, err
		}
		if !event.HasValue() {
			continue
		}
		v, err := event.GetValue().UnmarshalNew()
		require.NoError(t, err)
		return v, nil
	}
}

// TestResourceWatchHoldsADelegationToWhatItCovers: an agent whose delegation
// covers `ResourceService/Watch` is sent a row only of a type whose Get the
// delegation covers too, as its verifier said. A verifier that said nothing
// covers nothing, the stream included, and it is refused as it opens. The
// verifier is asked once, of the stream, and never of a row.
func TestResourceWatchHoldsADelegationToWhatItCovers(t *testing.T) {
	b, ctx := build(t)
	person, err := b.Ungated.Holder().Add(ctx, app.HolderAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Alias:  "alice",
	}.Build())
	require.NoError(t, err)
	personId := idOf(t, person.GetId())
	tenant := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()

	for i, c := range []struct {
		name      string
		delegated bool
		says      []string // what the verifier says the delegation covers; nil says nothing
		robots    bool
	}{
		{name: "says nothing", delegated: true},
		{name: "covers the stream alone", delegated: true, says: []string{pdpb.ResourceService_Watch_FullMethodName}},
		{name: "covers robots", delegated: true, says: []string{pdpb.ResourceService_Watch_FullMethodName, app.RobotService_Get_FullMethodName}, robots: true},
		{name: "not delegated", robots: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := require.New(t)
			var mu sync.Mutex
			asked := []string{}
			verify := func(ctx context.Context, p auth.PresenceCall) (*frame.Frame, error) {
				mu.Lock()
				asked = append(asked, p.Method)
				mu.Unlock()
				// The delegation itself covers the stream and nothing else.
				if c.delegated && p.Method != pdpb.ResourceService_Watch_FullMethodName {
					return nil, status.Error(codes.PermissionDenied, "not delegated")
				}
				f := frame.New(personId, b.Tenant, frame.Whole())
				f.Delegated = c.delegated
				if c.says != nil {
					f.Covers = func(m string) bool {
						for _, v := range c.says {
							if v == m {
								return true
							}
						}
						return false
					}
				}
				f.PresenceExpires = time.Now().Add(time.Hour)
				return f, nil
			}
			conn := b.across(t, verify, auth.PublicDefault, auth.PublicDefault)
			c0 := app.NewClient(conn)
			writer := b.travels(ctx)
			agent := metadata.AppendToOutgoingContext(b.travels(ctx), auth.PresenceHeader, "delegation-1", auth.SubjectHeader, personId.String())

			if c.delegated {
				_, err := c0.Robot().List(agent, app.RobotListRequest_builder{}.Build())
				x.Equal(codes.PermissionDenied, status.Code(err), "its own List is refused it at authentication")
				mu.Lock()
				asked = asked[:0]
				mu.Unlock()
			}

			sctx, cancel := context.WithTimeout(agent, 2*time.Second)
			defer cancel()
			if c.delegated && c.says == nil {
				err := refusedAtOpen(sctx, conn)
				x.Equal(codes.PermissionDenied, status.Code(err))
				x.Contains(status.Convert(err).Message(), "a delegation is held to the methods it covers")
				return
			}
			stream, err := opened(sctx, conn)
			x.NoError(err)

			// A Thing first, which no delegation here covers, then a Robot.
			thing, err := c0.Thing().Add(writer, app.ThingAddRequest_builder{Alias: "dw-thing-" + strconv.Itoa(i)}.Build())
			x.NoError(err)
			added, err := c0.Robot().Add(writer, app.RobotAddRequest_builder{Tenant: tenant, Alias: "dw-robot-" + strconv.Itoa(i), Keeper: "Ada Keeper"}.Build())
			x.NoError(err)

			got, err := valueSent(t, stream)
			switch {
			case !c.robots:
				x.Equal(codes.DeadlineExceeded, status.Code(err), "sent %v", got)
			case c.delegated:
				x.NoError(err)
				robot, ok := got.(*app.Robot)
				x.True(ok, "the first row sent is the Robot, and not the Thing written before it: %v", got)
				x.Equal(added.GetId(), robot.GetId())
				x.Equal("Ada Keeper", robot.GetKeeper())
			default:
				// Both parties asked, and both may read a Thing: it is sent,
				// and the Robot after it.
				x.NoError(err)
				x.Equal(thing.GetId(), got.(*app.Thing).GetId())
				got, err = valueSent(t, stream)
				x.NoError(err)
				x.Equal(added.GetId(), got.(*app.Robot).GetId())
			}

			mu.Lock()
			defer mu.Unlock()
			x.Equal([]string{pdpb.ResourceService_Watch_FullMethodName}, asked, "asked of the stream, once, and of no row")
		})
	}
}

// TestResourceWatchServesNobodyWhatThePublicSetNames: a deployment that
// serves `ResourceService/Watch` to callers with no credential sends them a
// row only of a type whose Get its public set names as well. A guard told no
// public set reads nothing for nobody, and such a stream is refused as it
// opens. A write of a type nobody may read -- one behind the wall, even with
// its Get made public, since nobody is in no tenant -- is not sent, and does
// not end the stream.
func TestResourceWatchServesNobodyWhatThePublicSetNames(t *testing.T) {
	b, ctx := build(t)
	tenant := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()

	t.Run("told nothing", func(t *testing.T) {
		x := require.New(t)
		conn := b.across(t, nil, publicAnd(pdpb.ResourceService_Watch_FullMethodName), nil)
		sctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		err := refusedAtOpen(sctx, conn)
		x.Equal(codes.Unauthenticated, status.Code(err))
	})

	for i, methods := range [][]string{
		{pdpb.ResourceService_Watch_FullMethodName, app.ThingService_Get_FullMethodName},
		{pdpb.ResourceService_Watch_FullMethodName, app.ThingService_Get_FullMethodName, app.RobotService_Get_FullMethodName},
	} {
		t.Run(methods[len(methods)-1], func(t *testing.T) {
			x := require.New(t)
			public := publicAnd(methods...)
			conn := b.across(t, nil, public, public)
			c := app.NewClient(conn)
			writer := b.travels(ctx)

			sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			stream, err := opened(sctx, conn)
			x.NoError(err)

			first, err := c.Thing().Add(writer, app.ThingAddRequest_builder{Alias: "pw-first-" + strconv.Itoa(i)}.Build())
			x.NoError(err)
			_, err = c.Robot().Add(writer, app.RobotAddRequest_builder{Tenant: tenant, Alias: "pw-robot-" + strconv.Itoa(i), Keeper: "Ada Keeper"}.Build())
			x.NoError(err)
			second, err := c.Thing().Add(writer, app.ThingAddRequest_builder{Alias: "pw-second-" + strconv.Itoa(i)}.Build())
			x.NoError(err)

			for _, want := range []*app.Thing{first, second} {
				got, err := valueSent(t, stream)
				x.NoError(err, "the stream ended")
				thing, ok := got.(*app.Thing)
				x.True(ok, "sent nobody: %v", got)
				x.Equal(want.GetId(), thing.GetId())
			}
		})
	}
}

// TestThePublicSetIsOneValueForTheChainAndTheGuard: the app's public set is
// [cmd.Server.Public], and both the interceptor and the guard are given it,
// so a method made public there reaches both -- a Thing is sent to nobody
// once the stream and the Thing's Get are named, and nothing is otherwise.
func TestThePublicSetIsOneValueForTheChainAndTheGuard(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	writer := b.travels(ctx)
	sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	err := refusedAtOpen(sctx, pdtest.Serve(t, b.grpc(t)))
	x.Equal(codes.Unauthenticated, status.Code(err), "the default set names neither")

	b.Public = publicAnd(pdpb.ResourceService_Watch_FullMethodName, app.ThingService_Get_FullMethodName)
	conn := pdtest.Serve(t, b.grpc(t))
	stream, err := opened(sctx, conn)
	x.NoError(err)

	added, err := app.NewClient(conn).Thing().Add(writer, app.ThingAddRequest_builder{Alias: "one-value"}.Build())
	x.NoError(err)
	got, err := valueSent(t, stream)
	x.NoError(err)
	x.Equal(added.GetId(), got.(*app.Thing).GetId())

	_, err = app.NewClient(conn).Thing().Get(sctx, app.ThingGetRequest_builder{Ref: added.Ref()}.Build())
	x.NoError(err, "the Thing's Get is served to nobody too")
}

// answersThings is a policy that answers `err` about a Thing's reads and
// allows every other call.
type answersThings struct{ err error }

func (p answersThings) May(_ context.Context, c gate.Call) error {
	switch c.Action {
	case app.ThingService_Get_FullMethodName, app.ThingService_List_FullMethodName:
		return p.err
	}
	return nil
}

func (answersThings) Where(_ context.Context, c gate.Call) (frame.Tenants, error) {
	return frame.Only(c.Tenant), nil
}

// TestATypeRefusedIsLeftOutAndNotTheEndOfTheStream: a type whose reads are
// refused the caller -- since they are downloads, which are called by
// themselves, or since the policy says no in any code that means it
// (`gate.IsRefusal`) -- is not sent and does not end the stream, and a search
// of every type answers without it. A policy that could not answer ends the
// one and fails the other.
func TestATypeRefusedIsLeftOutAndNotTheEndOfTheStream(t *testing.T) {
	downloads := []string{app.ThingService_Get_FullMethodName, app.ThingService_List_FullMethodName}
	for i, c := range []struct {
		name      string
		downloads []string
		policy    gate.Policy
		ends      codes.Code // of the stream; OK is a refusal
	}{
		{name: "a download", downloads: downloads},
		{name: "PermissionDenied", policy: answersThings{status.Error(codes.PermissionDenied, "no")}},
		{name: "NotFound", policy: answersThings{status.Error(codes.NotFound, "no")}},
		{name: "FailedPrecondition", policy: answersThings{status.Error(codes.FailedPrecondition, "no")}},
		{name: "InvalidArgument", policy: answersThings{status.Error(codes.InvalidArgument, "no")}},
		{name: "Unavailable", policy: answersThings{status.Error(codes.Unavailable, "down")}, ends: codes.Unavailable},
		{name: "no status", policy: answersThings{errors.New("down")}, ends: codes.Internal},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := require.New(t)
			b, ctx := build(t)
			b.Downloads, b.Policy = c.downloads, c.policy
			conn := b.across(t, nil, auth.PublicDefault, auth.PublicDefault)
			as := b.travels(ctx)
			sctx, cancel := context.WithTimeout(as, 5*time.Second)
			defer cancel()
			stream, err := opened(sctx, conn)
			x.NoError(err)

			_, err = app.NewClient(conn).Thing().Add(as, app.ThingAddRequest_builder{Alias: "left-out-" + strconv.Itoa(i)}.Build())
			x.NoError(err)
			added, err := app.NewClient(conn).Robot().Add(as, app.RobotAddRequest_builder{
				Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "left-in-" + strconv.Itoa(i), Keeper: "Ada Keeper",
			}.Build())
			x.NoError(err)

			got, err := valueSent(t, stream)
			res, serr := pdpb.NewResourceServiceClient(conn).Search(as, searchFor("left"))
			if c.ends != codes.OK {
				x.Equal(c.ends, status.Code(err))
				x.Error(serr)
				return
			}
			x.NoError(err, "the stream ended")
			robot, ok := got.(*app.Robot)
			x.True(ok, "sent what was refused: %v", got)
			x.Equal(added.GetId(), robot.GetId())
			x.NoError(serr)
			x.Equal([]string{"left-in-" + strconv.Itoa(i)}, foundNames(t, res))
		})
	}
}
