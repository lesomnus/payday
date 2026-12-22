package cmd_test

import (
	"context"
	"crypto/rand"
	"testing"
	"time"

	"uuid"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/lesomnus/payday/pdid"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/internal/ent"
)

// arranged489 is a trail arranged for the filters of payday#489: three lines in
// the caller's tenant that differ in the four columns a filter may now name,
// and one in another tenant that matches every filter the first does.
type arranged489 struct {
	b   *built
	ctx context.Context

	// The values the lines are told apart by.
	patch, erase string
	robot        uint32
	traced       []byte
	caller       uuid.UUID
	actor        uuid.UUID

	// a patch, by `actor`, traced, on behalf of `caller`.
	first *ent.Audit
	// a patch, by somebody else, traced differently, a direct call: no caller.
	direct *ent.Audit
	// erase, by `actor`, of no object, untraced, on behalf of `caller`.
	untraced *ent.Audit
	// first again, in a tenant the caller cannot see.
	theirs *ent.Audit
}

func arrange489(t *testing.T) *arranged489 {
	t.Helper()
	x := require.New(t)
	b, ctx := build(t)

	other := must(pdid.From(must(b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())).GetId()))
	robot, ok := pdid.DomainOf("robot")
	x.True(ok)

	l := &arranged489{
		b:      b,
		ctx:    ctx,
		patch:  app.RobotService_Patch_FullMethodName,
		erase:  app.RobotService_Erase_FullMethodName,
		robot:  uint32(robot),
		traced: traceId489(),
		caller: uuid.NewV7(),
		actor:  uuid.NewV7(),
	}

	at := time.Now()
	line := func(tenant pdid.Id, actor uuid.UUID, action string, domain uint32, trace []byte, caller *uuid.UUID) *ent.Audit {
		at = at.Add(time.Millisecond)
		object := pdid.New(pdid.Domain(domain)).Uuid()
		if domain == 0 {
			object = uuid.Nil()
		}

		return must(b.Ent.Audit.Create().
			SetId(uuid.NewV7()).
			SetTenantId(tenant.Uuid()).
			SetActorTenantId(tenant.Uuid()).
			SetActorId(actor).
			SetNillableCallerId(caller).
			SetTraceId(trace).
			SetAction(action).
			SetObjectId(object).
			SetDomain(domain).
			SetPatch([]byte{}).
			SetValue([]byte{}).
			SetDateCreated(at).
			Save(ctx))
	}

	l.first = line(b.Tenant, l.actor, l.patch, l.robot, l.traced, &l.caller)
	l.direct = line(b.Tenant, uuid.NewV7(), l.patch, l.robot, traceId489(), nil)
	l.untraced = line(b.Tenant, l.actor, l.erase, 0, []byte{}, &l.caller)
	l.theirs = line(other, l.actor, l.patch, l.robot, l.traced, &l.caller)

	return l
}

// traceId489 is an OpenTelemetry trace identifier: sixteen bytes.
func traceId489() []byte {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return b
}

// walled lists the trail as the caller's tenant does, and answers with the
// lines of it that were arranged -- the trail also holds what making the
// tenant and its holder wrote.
func (l *arranged489) walled(t *testing.T, fs ...*app.AuditFilter) []*ent.Audit {
	t.Helper()

	return l.of(t, l.b.Walled, l.b.as(l.ctx), app.AuditListRequest_builder{Filters: fs}.Build())
}

func (l *arranged489) of(t *testing.T, s app.Server, ctx context.Context, req *app.AuditListRequest) []*ent.Audit {
	t.Helper()

	res, err := s.Audit().List(ctx, req)
	require.NoError(t, err)

	got := []*ent.Audit{}
	for _, v := range res.GetItems() {
		for _, w := range []*ent.Audit{l.first, l.direct, l.untraced, l.theirs} {
			if w.Id == uuid.UUID(v.GetId()) {
				got = append(got, w)
			}
		}
	}

	return got
}

// TestTheTrailIsListedByWhatALineSays is each of the four filters payday#489
// added, alone: an equality on its column, through the wall.
func TestTheTrailIsListedByWhatALineSays(t *testing.T) {
	l := arrange489(t)

	for _, tc := range []struct {
		what string
		f    *app.AuditFilter
		want []*ent.Audit
	}{
		{"which RPC did it", app.AuditFilter_builder{Action: proto.String(l.patch)}.Build(), []*ent.Audit{l.direct, l.first}},
		{"to which kind of thing", app.AuditFilter_builder{Domain: proto.Uint32(l.robot)}.Build(), []*ent.Audit{l.direct, l.first}},
		{"in which request", app.AuditFilter_builder{TraceId: l.traced}.Build(), []*ent.Audit{l.first}},
		{"on whose credential", app.AuditFilter_builder{CallerId: l.caller[:]}.Build(), []*ent.Audit{l.untraced, l.first}},
	} {
		t.Run(tc.what, func(t *testing.T) {
			require.Equal(t, tc.want, l.walled(t, tc.f))
		})
	}
}

// TestTheTrailIsListedByAZeroItWasAskedFor is what presence on the filter's
// fields buys: a field set to its zero is a condition, and the zero of
// `domain` and of `trace_id` are what a line says when it was about no object
// or nobody traced it. An identifier has no zero, so an empty one is refused,
// as it is for the five before.
func TestTheTrailIsListedByAZeroItWasAskedFor(t *testing.T) {
	l := arrange489(t)

	for _, tc := range []struct {
		what string
		f    *app.AuditFilter
	}{
		{"about no object", app.AuditFilter_builder{Domain: proto.Uint32(0)}.Build()},
		{"traced by nobody", app.AuditFilter_builder{TraceId: []byte{}}.Build()},
	} {
		t.Run(tc.what, func(t *testing.T) {
			require.Equal(t, []*ent.Audit{l.untraced}, l.walled(t, tc.f))
		})
	}

	t.Run("on no credential", func(t *testing.T) {
		_, err := l.b.Walled.Audit().List(l.b.as(l.ctx), app.AuditListRequest_builder{
			Filters: []*app.AuditFilter{app.AuditFilter_builder{CallerId: []byte{}}.Build()},
		}.Build())
		require.Equal(t, codes.InvalidArgument, status.Code(err))
	})
}

// TestTheTrailIsListedByWhatALineSaysAndWhoseItIs is a new filter ANDed with
// an identifier that was there before it, and filters ORed.
func TestTheTrailIsListedByWhatALineSaysAndWhoseItIs(t *testing.T) {
	l := arrange489(t)

	t.Run("in one filter, both", func(t *testing.T) {
		require.Equal(t, []*ent.Audit{l.first}, l.walled(t, app.AuditFilter_builder{
			ActorId: l.actor[:],
			Action:  proto.String(l.patch),
		}.Build()))
	})

	t.Run("in two, either", func(t *testing.T) {
		require.Equal(t, []*ent.Audit{l.untraced, l.first}, l.walled(t,
			app.AuditFilter_builder{TraceId: l.traced}.Build(),
			app.AuditFilter_builder{Action: proto.String(l.erase)}.Build(),
		))
	})
}

// TestTheTrailListedByACallerHasNoDirectCall is the nullable column: a direct
// call's line has no caller, and a NULL is equal to nothing. The line asked
// about is named by its object too, so that the caller is the one condition
// it fails.
func TestTheTrailListedByACallerHasNoDirectCall(t *testing.T) {
	l := arrange489(t)

	object := l.direct.ObjectId[:]
	require.Equal(t, []*ent.Audit{l.direct}, l.walled(t, app.AuditFilter_builder{ObjectId: object}.Build()))
	require.Empty(t, l.walled(t, app.AuditFilter_builder{ObjectId: object, CallerId: l.caller[:]}.Build()))
}

// TestTheTrailListedByWhatALineSaysIsStillWalled: the filters are conditions
// on what the wall leaves, and the other tenant's line, which matches every
// one of them, is not read through it. The same request to the ungated server
// does read it, which is what says the filter matched it.
func TestTheTrailListedByWhatALineSaysIsStillWalled(t *testing.T) {
	l := arrange489(t)

	f := app.AuditFilter_builder{
		Action:   proto.String(l.patch),
		Domain:   proto.Uint32(l.robot),
		TraceId:  l.traced,
		CallerId: l.caller[:],
	}.Build()

	require.Equal(t, []*ent.Audit{l.first}, l.walled(t, f))
	require.Equal(t, []*ent.Audit{l.theirs, l.first}, l.of(t, l.b.Ungated, l.ctx, app.AuditListRequest_builder{
		Filters: []*app.AuditFilter{f},
	}.Build()))
}

// TestTheTrailIsListedForAClientThatKnowsFiveFilters is a request as a client
// sends it that was generated when the trail was filtered by its five
// identifiers alone, written as the bytes it is on the wire: each at the
// number of the trail's own field, which no field added to the filter since
// moved. It answers what it answered then -- a field it did not send is no
// condition.
func TestTheTrailIsListedForAClientThatKnowsFiveFilters(t *testing.T) {
	l := arrange489(t)

	filter := func(fields ...any) []byte {
		b := []byte{}
		for i := 0; i < len(fields); i += 2 {
			b = protowire.AppendTag(b, fields[i].(protowire.Number), protowire.BytesType)
			b = protowire.AppendBytes(b, fields[i+1].([]byte))
		}
		return b
	}

	wire := []byte{}
	for _, f := range [][]byte{
		filter(protowire.Number(11), l.direct.ObjectId[:]),
		filter(protowire.Number(8), l.actor[:], protowire.Number(2), l.b.Tenant.Bytes()),
	} {
		wire = protowire.AppendTag(wire, 1, protowire.BytesType)
		wire = protowire.AppendBytes(wire, f)
	}

	req := &app.AuditListRequest{}
	require.NoError(t, proto.Unmarshal(wire, req))
	require.Len(t, req.GetFilters(), 2)
	for _, f := range req.GetFilters() {
		require.False(t, f.HasAction() || f.HasDomain() || f.HasTraceId() || f.HasCallerId())
	}

	require.Equal(t, []*ent.Audit{l.untraced, l.direct, l.first}, l.of(t, l.b.Walled, l.b.as(l.ctx), req))
}
