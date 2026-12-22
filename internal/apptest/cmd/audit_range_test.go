package cmd_test

import (
	"testing"
	"time"

	"uuid"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/lesomnus/payday/pdid"

	app "github.com/lesomnus/payday/internal/apptest"
)

// The trail read by period (payday#491): Audit's `range: [date_created]`, on
// SQLite and, where PDTEST_POSTGRES names one, PostgreSQL. Lines are an hour
// apart in 2020, so nothing making the tenant wrote is in any interval asked.

// trailAt is 2020-01-01 and `i` hours.
func trailAt(i int) *timestamppb.Timestamp {
	return timestamppb.New(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(i) * time.Hour))
}

func TestTheTrailIsListedByPeriod(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	other := must(pdid.From(must(b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())).GetId()))

	// Six lines in the caller's tenant, by two actors in turn, and the same
	// six in a tenant the caller cannot see.
	a, c := uuid.NewV7(), uuid.NewV7()
	mine := make([]uuid.UUID, 6)
	for _, tenant := range []pdid.Id{other, b.Tenant} {
		for i := range mine {
			actor := a
			if i%2 == 1 {
				actor = c
			}
			v := must(b.Ent.Audit.Create().
				SetId(uuid.NewV7()).
				SetTenantId(tenant.Uuid()).
				SetActorTenantId(tenant.Uuid()).
				SetActorId(actor).
				SetTraceId([]byte{}).
				SetAction(app.RobotService_Patch_FullMethodName).
				SetObjectId(uuid.Nil()).
				SetPatch([]byte{}).
				SetValue([]byte{}).
				SetDateCreated(trailAt(i).AsTime()).
				Save(ctx))
			mine[i] = v.Id
		}
	}

	walk := func(size int32, reverse bool, fs ...*app.AuditFilter) ([]uuid.UUID, error) {
		got := []uuid.UUID{}
		after := ""
		for pages := 0; pages < 20; pages++ {
			res, err := b.Walled.Audit().List(b.as(ctx), app.AuditListRequest_builder{Size: size, After: after, Reverse: reverse, Filters: fs}.Build())
			if err != nil {
				return got, err
			}
			for _, v := range res.GetItems() {
				got = append(got, uuid.UUID(v.GetId()))
			}
			if after = res.GetNext(); after == "" {
				break
			}
		}
		return got, nil
	}

	// The trail's order is the newest first; behind the wall, no line of the
	// other tenant's, though each is in the interval.
	got, err := walk(50, false, app.AuditFilter_builder{DateCreatedFrom: trailAt(1), DateCreatedUntil: trailAt(4)}.Build())
	x.NoError(err)
	x.Equal([]uuid.UUID{mine[3], mine[2], mine[1]}, got)

	// A line at a time, both ways.
	got, err = walk(1, false, app.AuditFilter_builder{DateCreatedFrom: trailAt(1), DateCreatedUntil: trailAt(4)}.Build())
	x.NoError(err)
	x.Equal([]uuid.UUID{mine[3], mine[2], mine[1]}, got)
	got, err = walk(1, true, app.AuditFilter_builder{DateCreatedFrom: trailAt(1), DateCreatedUntil: trailAt(4)}.Build())
	x.NoError(err)
	x.Equal([]uuid.UUID{mine[1], mine[2], mine[3]}, got)

	// "What A did in this period", and either side alone.
	got, err = walk(50, false, app.AuditFilter_builder{ActorId: a[:], DateCreatedFrom: trailAt(0), DateCreatedUntil: trailAt(5)}.Build())
	x.NoError(err)
	x.Equal([]uuid.UUID{mine[4], mine[2], mine[0]}, got)
	got, err = walk(50, false, app.AuditFilter_builder{DateCreatedUntil: trailAt(1)}.Build())
	x.NoError(err)
	x.Equal([]uuid.UUID{mine[0]}, got)

	// An interval of nothing.
	_, err = walk(50, false, app.AuditFilter_builder{DateCreatedFrom: trailAt(2), DateCreatedUntil: trailAt(2)}.Build())
	x.Equal(codes.InvalidArgument, status.Code(err), "%v", err)
	x.Contains(status.Convert(err).Message(), "the interval is [date_created_from, date_created_until)")
}

// TestTheTrailsFilterKeepsItsNumbers: each of the nine fields `by` gives the
// filter has the number of the trail's own, and the range's two are 1030 and
// 1031, from date_created's 15.
func TestTheTrailsFilterKeepsItsNumbers(t *testing.T) {
	fs := (&app.AuditFilter{}).ProtoReflect().Descriptor().Fields()
	got := map[string]protoreflect.FieldNumber{}
	for i := range fs.Len() {
		got[string(fs.Get(i).Name())] = fs.Get(i).Number()
	}
	require.Equal(t, map[string]protoreflect.FieldNumber{
		"object_id": 11, "actor_id": 8, "tenant_id": 2, "actor_tenant_id": 16, "counterpart_tenant_id": 18,
		"action": 10, "domain": 19, "trace_id": 9, "caller_id": 23,
		"date_created_from": 1030, "date_created_until": 1031,
	}, got)
}
