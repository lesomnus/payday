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

// TestRepresentingGuideDelegationCoversWhatItNames: the guide's verifier
// gives an agent whose delegation covers `ResourceService.Watch` and a
// Robot's Get a stream of robots, and nothing of a Thing; and one whose
// delegation covers `ResourceService.Search` and the Robot List, robots
// found and Things not.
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
		// The delegation names the methods it covers. Hold this one to it here:
		// nothing after this asks the agent.
		if !delegation.Covers(c.Method) {
			return nil, status.Error(codes.PermissionDenied, "not delegated")
		}
		person, err := holders.ResolveDelegation(ctx, delegation)
		if err != nil {
			return nil, err
		}
		person.Delegated = true
		// And what it covers, for the reads made inside a call under other
		// methods' names: a resource stream's rows, a search's types.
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
}
