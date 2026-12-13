package gate_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"uuid"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/gate"
	"github.com/lesomnus/payday/pdid"
)

type parties struct {
	t               *testing.T
	caller, subject pdid.Id
	deny            pdid.Id
	seen            []pdid.Id
}

func (p *parties) May(ctx context.Context, c gate.Call) error {
	f, _ := frame.From(ctx)
	require.Equal(p.t, c.Actor, f.Actor)
	require.Equal(p.t, p.caller, c.Caller.Actor)
	require.Equal(p.t, p.subject, c.Subject.Actor)
	require.Equal(p.t, "session-a", c.Presence)
	p.seen = append(p.seen, c.Actor)
	if c.Actor == p.deny {
		return status.Error(codes.PermissionDenied, "not qualified")
	}
	return nil
}
func (p *parties) Where(_ context.Context, c gate.Call) (frame.Tenants, error) {
	if c.Actor == p.caller {
		return frame.Only(acme, hooli), nil
	}
	return frame.Only(acme, actor), nil
}
func TestRepresentationMeetsBothPartiesAndTheCredential(t *testing.T) {
	device := pdid.New(domain)
	f := frame.New(actor, acme, frame.Whole().In(acme, hooli, actor))
	f.Caller = &frame.Principal{Actor: device, Tenant: hooli}
	f.Presence = "session-a"
	ctx := frame.Into(t.Context(), f)
	p := &parties{t: t, caller: device, subject: actor}
	got, err := gate.Decide(ctx, p, "/app.RobotService/Add")
	require.NoError(t, err)
	v, _ := frame.From(got)
	require.Equal(t, []pdid.Id{acme}, v.Scope.Ids())
	require.Equal(t, []pdid.Id{actor, device}, p.seen)
	narrowed := *f
	narrowed.Grant = frame.Whole().In(actor)
	limited, err := gate.Decide(frame.Into(t.Context(), &narrowed), p, "/app.RobotService/Add")
	require.NoError(t, err)
	narrowFrame, _ := frame.From(limited)
	require.Empty(t, narrowFrame.Scope.Ids(), "the device grant still narrows the pair")
	for _, deny := range []pdid.Id{actor, device} {
		p.deny = deny
		_, err = gate.Decide(ctx, p, "/app.RobotService/Add")
		require.Equal(t, codes.PermissionDenied, status.Code(err))
	}
	_, err = gate.Decide(ctx, nil, "/app.RobotService/Add")
	require.NoError(t, err)
	own, err := gate.Decide(ctx, nil, "/app.RobotService/Add")
	require.NoError(t, err)
	v, _ = frame.From(own)
	require.Empty(t, v.Scope.Ids(), "disjoint tenants give no scope")
}
func TestRepresentationAlsoMeetsSetMembership(t *testing.T) {
	device, one, two, three := pdid.New(domain), pdid.New(domain), pdid.New(domain), pdid.New(domain)
	f := frame.New(actor, acme, frame.Whole())
	f.Caller = &frame.Principal{Actor: device, Tenant: acme}
	ids, all, err := frame.NarrowSet(frame.Into(t.Context(), f), func(ctx context.Context) ([]uuid.UUID, bool, error) {
		v, _ := frame.From(ctx)
		if v.Actor == device {
			return []uuid.UUID{two.Uuid(), three.Uuid()}, false, nil
		}
		return []uuid.UUID{one.Uuid(), two.Uuid()}, false, nil
	})
	require.NoError(t, err)
	require.False(t, all)
	require.Equal(t, []uuid.UUID{two.Uuid()}, ids)
}

// holdsNothing is the policy of an app whose agents are given nothing of
// their own: every agent is refused and sees no tenant, and a person may do
// what their tenants allow.
type holdsNothing struct {
	agent  pdid.Id
	asked  []gate.Call
	person frame.Tenants
}

func (p *holdsNothing) May(_ context.Context, c gate.Call) error {
	p.asked = append(p.asked, c)
	if c.Actor == p.agent {
		return status.Error(codes.PermissionDenied, "an agent holds nothing")
	}
	return nil
}
func (p *holdsNothing) Where(_ context.Context, c gate.Call) (frame.Tenants, error) {
	if c.Actor == p.agent {
		return frame.Nothing, nil
	}
	return p.person, nil
}

func TestADelegatedCallIsAskedOfThePersonAlone(t *testing.T) {
	agent := pdid.New(domain)
	f := frame.New(actor, acme, frame.Whole().In(acme, actor))
	f.Caller = &frame.Principal{Actor: agent, Tenant: hooli}
	f.Presence = "delegation-a"
	f.Delegated = true
	f.Covers = func(m string) bool { return m == "/app.RobotService/Add" }
	p := &holdsNothing{agent: agent, person: frame.Only(acme, hooli, actor)}
	got, err := gate.Decide(frame.Into(t.Context(), f), p, "/app.RobotService/Add")
	require.NoError(t, err)
	require.Len(t, p.asked, 1, "the person, once")
	c := p.asked[0]
	require.Equal(t, actor, c.Actor)
	require.Equal(t, agent, c.Caller.Actor, "a policy still sees which agent")
	require.Equal(t, actor, c.Subject.Actor)
	require.Equal(t, "delegation-a", c.Presence)
	v, _ := frame.From(got)
	require.Equal(t, []pdid.Id{acme, actor}, v.Scope.Ids(), "the person's scope, met with the credential and not with the agent's nothing")

	own, err := gate.Decide(frame.Into(t.Context(), f), nil, "/app.RobotService/Add")
	require.NoError(t, err)
	v, _ = frame.From(own)
	require.Equal(t, []pdid.Id{acme}, v.Scope.Ids(), "without a policy, the person's own tenant and not the meeting with the agent's")

	asked := *f
	asked.Delegated = false
	p.asked = nil
	_, err = gate.Decide(frame.Into(t.Context(), &asked), p, "/app.RobotService/Add")
	require.Equal(t, codes.PermissionDenied, status.Code(err), "unmarked, the agent is asked and holds nothing")
}

// delegatedFor is a call an agent makes by a delegation for actor, which
// covers what `covers` says; nil is a verifier that said nothing of it.
func delegatedFor(ctx context.Context, covers func(string) bool) context.Context {
	f := frame.New(actor, acme, frame.Whole())
	f.Caller = &frame.Principal{Actor: pdid.New(domain), Tenant: hooli}
	f.Presence = "delegation-a"
	f.Delegated = true
	f.Covers = covers
	return frame.Into(ctx, f)
}

// TestADelegatedCallIsHeldToWhatItsDelegationCovers: the method decided --
// the one gRPC dispatched, unary or stream -- is asked of the delegation's
// Covers, and one it does not cover is refused before any policy is asked,
// PermissionDenied with the words a read under another name is refused with
// (`resource.Guard`). A verifier that set no Covers covers nothing. A
// represented call that is not delegated is not asked.
func TestADelegatedCallIsHeldToWhatItsDelegationCovers(t *testing.T) {
	const add, erase, watch = "/app.RobotService/Add", "/app.RobotService/Erase", "/app.RobotService/Watch"
	covers := func(m string) bool { return m == add || m == watch }

	refused := func(t *testing.T, err error, method string) {
		t.Helper()
		require.Equal(t, codes.PermissionDenied, status.Code(err))
		require.Equal(t, method+": a delegation is held to the methods it covers, and this one does not cover that", status.Convert(err).Message())
	}

	t.Run("decide", func(t *testing.T) {
		p := &policy{where: frame.Only(acme)}
		_, err := gate.Decide(delegatedFor(t.Context(), covers), p, add)
		require.NoError(t, err)

		_, err = gate.Decide(delegatedFor(t.Context(), covers), p, erase)
		refused(t, err, erase)
		_, err = gate.Decide(delegatedFor(t.Context(), nil), p, add)
		refused(t, err, add)
		_, err = gate.Decide(delegatedFor(t.Context(), nil), nil, add)
		refused(t, err, add)
		require.Len(t, p.asked, 1, "a refused method never reaches the policy")

		// Represented and not delegated: both parties are the policy's, and
		// what the frame carries of a delegation is not asked.
		f := *frame.Must(delegatedFor(t.Context(), nil))
		f.Delegated = false
		_, err = gate.Decide(frame.Into(t.Context(), &f), p, erase)
		require.NoError(t, err)
	})

	t.Run("unary", func(t *testing.T) {
		served := false
		handler := func(context.Context, any) (any, error) { served = true; return nil, nil }
		_, err := gate.Unary(nil)(delegatedFor(t.Context(), covers), nil, &grpc.UnaryServerInfo{FullMethod: add}, handler)
		require.NoError(t, err)
		require.True(t, served)

		served = false
		_, err = gate.Unary(nil)(delegatedFor(t.Context(), covers), nil, &grpc.UnaryServerInfo{FullMethod: erase}, handler)
		refused(t, err, erase)
		require.False(t, served)
	})

	t.Run("stream", func(t *testing.T) {
		served := false
		handler := func(any, grpc.ServerStream) error { served = true; return nil }
		err := gate.Stream(nil)(nil, stream{ctx: delegatedFor(t.Context(), covers)}, &grpc.StreamServerInfo{FullMethod: watch}, handler)
		require.NoError(t, err)
		require.True(t, served)

		served = false
		err = gate.Stream(nil)(nil, stream{ctx: delegatedFor(t.Context(), func(m string) bool { return m == add })}, &grpc.StreamServerInfo{FullMethod: watch}, handler)
		refused(t, err, watch)
		require.False(t, served)
	})
}

func TestADelegatedCallSeesThePersonsSets(t *testing.T) {
	agent, one, two := pdid.New(domain), pdid.New(domain), pdid.New(domain)
	f := frame.New(actor, acme, frame.Whole())
	f.Caller = &frame.Principal{Actor: agent, Tenant: acme}
	f.Delegated = true
	var asked []pdid.Id
	ids, all, err := frame.NarrowSet(frame.Into(t.Context(), f), func(ctx context.Context) ([]uuid.UUID, bool, error) {
		v, _ := frame.From(ctx)
		asked = append(asked, v.Actor)
		if v.Actor == agent {
			return nil, false, nil
		}
		return []uuid.UUID{one.Uuid(), two.Uuid()}, false, nil
	})
	require.NoError(t, err)
	require.False(t, all)
	require.Equal(t, []uuid.UUID{one.Uuid(), two.Uuid()}, ids)
	require.Equal(t, []pdid.Id{actor}, asked)

	narrowed := *f
	narrowed.Grant = frame.Whole().Within(two)
	ids, _, err = frame.NarrowSet(frame.Into(t.Context(), &narrowed), func(context.Context) ([]uuid.UUID, bool, error) {
		return []uuid.UUID{one.Uuid(), two.Uuid()}, false, nil
	})
	require.NoError(t, err)
	require.Equal(t, []uuid.UUID{two.Uuid()}, ids, "the credential still narrows a delegated call")
}
