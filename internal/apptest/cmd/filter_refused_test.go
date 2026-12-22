package cmd_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
	"github.com/lesomnus/payday/pderr"
)

// TestARefusedListOrWatchSaysWhichField: a page that built the request has the
// path of what was wrong beside the message, as it does for a write, and the
// message is about the field alone -- not a status printed inside another.
func TestARefusedListOrWatchSaysWhichField(t *testing.T) {
	b, ctx := build(t)
	in := b.as(ctx)

	short := []byte{1, 2, 3}
	robot := func(vs ...app.RobotFilter_builder) *app.RobotListRequest {
		fs := []*app.RobotFilter{}
		for _, v := range vs {
			fs = append(fs, v.Build())
		}
		return app.RobotListRequest_builder{Filters: fs}.Build()
	}
	fine := app.RobotFilter_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()}

	for name, c := range map[string]struct {
		req  *app.RobotListRequest
		want string
	}{
		"a cursor":              {app.RobotListRequest_builder{After: "not one"}.Build(), "after"},
		"an order":              {app.RobotListRequest_builder{Order: app.RobotListOrder(99)}.Build(), "order"},
		"too many filters":      {robot(make([]app.RobotFilter_builder, pd.RobotFilterLimit+1)...), "filters"},
		"a filter of nothing":   {robot(fine, app.RobotFilter_builder{}), "filters[1]"},
		"an edge by identifier": {robot(fine, app.RobotFilter_builder{Tenant: app.TenantRef_builder{Id: short}.Build()}), "filters[1].tenant.id"},
		"a bound that is none":  {robot(app.RobotFilter_builder{DateAttestedFrom: &timestamppb.Timestamp{Nanos: -1}}), "filters[0].date_attested_from"},
		"a range of nothing":    {robot(app.RobotFilter_builder{DateCreatedFrom: hour(3), DateCreatedUntil: hour(2)}), "filters[0].date_created_until"},
	} {
		t.Run("List/"+name, func(t *testing.T) {
			_, err := b.Walled.Robot().List(in, c.req)
			placed(t, err, c.want)
		})
	}

	for name, c := range map[string]struct {
		fs   []*app.RobotFilter
		want string
	}{
		"no filter":              {nil, "filters"},
		"a filter of no row":     {[]*app.RobotFilter{fine.Build()}, "filters[0]"},
		"a reference of no form": {[]*app.RobotFilter{app.RobotFilter_builder{Ref: app.RobotRef_builder{Id: short}.Build()}.Build()}, "filters[0].ref"},
	} {
		t.Run("Watch/"+name, func(t *testing.T) {
			err := b.Walled.Robot().Watch(app.RobotWatchRequest_builder{Filters: c.fs}.Build(), newFakeStream(in))
			placed(t, err, c.want)
		})
	}
}

// placed is a refusal of the request at `field` and nowhere else.
func placed(t *testing.T, err error, field string) {
	t.Helper()
	x := require.New(t)

	x.Equal(codes.InvalidArgument, status.Code(err), "%v", err)
	vs := pderr.Violations(err)
	x.Len(vs, 1, "%v", err)
	x.Equal(field, vs[0].Field, "%v", err)
	x.NotEmpty(vs[0].Why)
	x.Equal(field+": "+vs[0].Why, status.Convert(err).Message())
	x.NotContains(vs[0].Why, "rpc error")
}
