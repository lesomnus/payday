package cmd_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"

	app "github.com/lesomnus/payday/internal/apptest"
)

// The Go docs/guide/representing.md gives for a delegation that is an agent's
// whole authority, run: its verifier, as the guide writes it, over the wire,
// with the app code it leaves out -- `delegations` and `holders` -- as little
// as it can be.

// guideDelegation is a delegation as the app keeps it: issued by one person,
// to one agent, for some methods, with an end and a revocation.
type guideDelegation struct {
	person  pdid.Id
	tenant  pdid.Id
	methods []string
	revoked chan struct{}
}

func (d *guideDelegation) Covers(method string) bool { return slices.Contains(d.methods, method) }
func (d *guideDelegation) End() time.Time            { return time.Now().Add(time.Hour) }
func (d *guideDelegation) Revoked() <-chan struct{}  { return d.revoked }
func (d *guideDelegation) holds(person pdid.Id) bool { return d.person == person }

type guideDelegations map[string]*guideDelegation

func (ds guideDelegations) Verify(_ context.Context, reference string, _, person pdid.Id) (*guideDelegation, error) {
	d, ok := ds[reference]
	if !ok || !d.holds(person) {
		return nil, status.Error(codes.PermissionDenied, "no such delegation")
	}
	return d, nil
}

type guideHolders struct{}

func (guideHolders) ResolveDelegation(_ context.Context, d *guideDelegation) (*frame.Frame, error) {
	return frame.New(d.person, d.tenant, frame.Whole()), nil
}

// TestRepresentingGuideDelegationCoversWhatItNames: the guide's verifier,
// which holds no method to the delegation itself, gives an agent whose
// delegation covers `ResourceService.Watch` and a Robot's Get a stream of
// robots, and nothing of a Thing; and one whose delegation covers
// `ResourceService.Search` and the Robot List, robots found and Things not.
// Every method dispatched is held to the same list: one it covers is served,
// and one it does not -- unary or stream, an entity's own or the resource
// service's -- is refused PermissionDenied, as a read under another name is.
func TestRepresentingGuideDelegationCoversWhatItNames(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	person, err := b.Ungated.Holder().Add(ctx, app.HolderAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Alias:  "alice",
	}.Build())
	x.NoError(err)
	personId := idOf(t, person.GetId())

	delegations := guideDelegations{"delegation-1": {
		person: personId,
		tenant: b.Tenant,
		methods: []string{
			pdpb.ResourceService_Watch_FullMethodName, app.RobotService_Get_FullMethodName,
		},
		revoked: make(chan struct{}),
	}}
	holders := guideHolders{}
	holderResolver := b.resolver()

	// As docs/guide/representing.md writes it.
	resolver := auth.Represent(holderResolver, func(ctx context.Context, c auth.PresenceCall) (*frame.Frame, error) {
		delegation, err := delegations.Verify(ctx, c.Reference, c.Caller.Actor, c.Subject)
		if err != nil {
			return nil, err
		}
		person, err := holders.ResolveDelegation(ctx, delegation)
		if err != nil {
			return nil, err
		}
		person.Delegated = true
		// The methods the delegation names. The gate holds every method it
		// decides for this call to it: the one dispatched, and each read a
		// resource stream or a search makes under another method's name.
		person.Covers = delegation.Covers
		person.PresenceExpires = delegation.End()
		person.PresenceChanged = delegation.Revoked()
		return person, nil
	})

	conn := b.acrossResolved(t, resolver, auth.PublicDefault, auth.PublicDefault)
	c := app.NewClient(conn)
	writer := b.travels(ctx)
	agent := metadata.AppendToOutgoingContext(b.travels(ctx), auth.PresenceHeader, "delegation-1", auth.SubjectHeader, personId.String())

	sctx, cancel := context.WithTimeout(agent, 5*time.Second)
	defer cancel()
	stream, err := opened(sctx, conn)
	x.NoError(err)
	_, err = c.Thing().Add(writer, app.ThingAddRequest_builder{Alias: "rg-thing"}.Build())
	x.NoError(err)
	robot, err := c.Robot().Add(writer, app.RobotAddRequest_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "rg-robot"}.Build())
	x.NoError(err)
	got, err := valueSent(t, stream)
	x.NoError(err)
	sent, ok := got.(*app.Robot)
	x.True(ok, "the Thing written first is not sent: %v", got)
	x.Equal(robot.GetId(), sent.GetId())

	// The same delegation, now covering Search and the Robot List.
	delegations["delegation-1"].methods = []string{pdpb.ResourceService_Search_FullMethodName, app.RobotService_List_FullMethodName}
	res, err := pdpb.NewResourceServiceClient(conn).Search(agent, searchFor("rg"))
	x.NoError(err)
	x.Len(res.GetHits(), 1)
	found, err := res.GetHits()[0].GetValue().UnmarshalNew()
	x.NoError(err)
	x.Equal(robot.GetId(), found.(*app.Robot).GetId())

	refused := func(err error, method string) {
		t.Helper()
		x.Equal(codes.PermissionDenied, status.Code(err), method)
		x.Equal(method+": a delegation is held to the methods it covers, and this one does not cover that", status.Convert(err).Message())
	}

	// Dispatched: covered, served; not covered, refused.
	listed, err := c.Robot().List(agent, app.RobotListRequest_builder{}.Build())
	x.NoError(err)
	x.Len(listed.GetItems(), 1)
	_, err = c.Robot().Get(agent, app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: robot.GetId()}.Build()}.Build())
	refused(err, app.RobotService_Get_FullMethodName)
	_, err = c.Thing().List(agent, app.ThingListRequest_builder{}.Build())
	refused(err, app.ThingService_List_FullMethodName)
	_, err = c.Robot().Add(agent, app.RobotAddRequest_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "rg-refused"}.Build())
	refused(err, app.RobotService_Add_FullMethodName)
	err = refusedAtOpen(sctx, conn)
	refused(err, pdpb.ResourceService_Watch_FullMethodName)
	watched, err := c.Robot().Watch(sctx, app.RobotWatchRequest_builder{}.Build())
	x.NoError(err)
	_, err = watched.Recv()
	refused(err, app.RobotService_Watch_FullMethodName)

	// And covered, an entity's own stream is served.
	delegations["delegation-1"].methods = []string{app.RobotService_Watch_FullMethodName}
	wctx, wcancel := context.WithCancel(agent)
	defer wcancel()
	watched, err = c.Robot().Watch(wctx, app.RobotWatchRequest_builder{}.Build())
	x.NoError(err)
	_, err = watched.Header()
	x.NoError(err)
	_, err = pdpb.NewResourceServiceClient(conn).Search(agent, searchFor("rg"))
	refused(err, pdpb.ResourceService_Search_FullMethodName)
}
