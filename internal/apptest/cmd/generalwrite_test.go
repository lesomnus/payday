package cmd_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/lesomnus/payday/pderr"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdtest"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// handwrittenApply is the method of a service nothing generated, called what a
// general write is called.
const handwrittenApply = "/app.HandwrittenService/Apply"

// handwritten registers that service, whose Apply says that it was reached.
func handwritten(g *grpc.Server, reached *bool) {
	g.RegisterService(&grpc.ServiceDesc{
		ServiceName: "app.HandwrittenService",
		HandlerType: (*any)(nil),
		Methods: []grpc.MethodDesc{{
			MethodName: "Apply",
			Handler: func(srv any, ctx context.Context, dec func(any) error, unary grpc.UnaryServerInterceptor) (any, error) {
				req := &emptypb.Empty{}
				if err := dec(req); err != nil {
					return nil, err
				}
				return unary(ctx, req, &grpc.UnaryServerInfo{Server: srv, FullMethod: handwrittenApply},
					func(context.Context, any) (any, error) {
						*reached = true
						return &emptypb.Empty{}, nil
					})
			},
		}},
	}, struct{}{})
}

// TestTheGeneralWritesAreClosedAndNothingElseIs: a deployment that says nothing
// closes every Patch and Apply this app's schema asks for, in whichever proto
// package the entity is, and serves the app's own RPCs of those names: one of a
// service written by hand, and one an overlay gave an entity that has no
// generated one.
func TestTheGeneralWritesAreClosedAndNothingElseIs(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	c := cmd0
	c.Server.AllowGeneralWrites = false
	g, err := b.Grpc(ctx, c, pdtest.Logging(t))
	x.NoError(err)
	reached := false
	handwritten(g, &reached)
	conn := pdtest.Serve(t, g)
	as := b.travels(ctx)

	t.Run("the generated ones are closed", func(t *testing.T) {
		for _, m := range []string{
			app.RobotService_Patch_FullMethodName,
			app.RobotService_Apply_FullMethodName,
			app.CellService_Apply_FullMethodName,
			app.JobService_Patch_FullMethodName,
			app.HolderService_Apply_FullMethodName,
			app.ThingService_Patch_FullMethodName,
			app.ThingService_Apply_FullMethodName,
		} {
			x := require.New(t)
			err := conn.Invoke(as, m, &emptypb.Empty{}, &emptypb.Empty{})
			x.Equal(codes.Unimplemented, status.Code(err), "%s: %v", m, err)
			x.Equal(pderr.MethodClosed, pderr.ReasonOf(err), m)
		}
	})

	t.Run("one of a service written by hand is served", func(t *testing.T) {
		x := require.New(t)
		x.NoError(conn.Invoke(as, handwrittenApply, &emptypb.Empty{}, &emptypb.Empty{}))
		x.True(reached)
	})

	t.Run("one an overlay wrote is served", func(t *testing.T) {
		x := require.New(t)
		job, err := b.Ungated.Job().Add(ctx, app.JobAddRequest_builder{
			Tenant:   app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
			RobotId:  pdid.New(pd.RobotDomain).Bytes(),
			IssuerId: b.Holder.Bytes(),
		}.Build())
		x.NoError(err)

		v, err := app.NewJobServiceClient(conn).Apply(as, app.JobRef_builder{Id: job.GetId()}.Build())
		x.NoError(err)
		x.Equal(job.GetId(), v.GetId())
	})
}

// TestEveryGeneratedGeneralWriteIsNamed asks of every method this app serves: a
// Patch or an Apply is a general write, but for the one the app wrote itself,
// and nothing else is.
func TestEveryGeneratedGeneralWriteIsNamed(t *testing.T) {
	x := require.New(t)
	b, _ := build(t)

	n := 0
	for service, info := range b.grpc(t).GetServiceInfo() {
		for _, m := range info.Methods {
			name := "/" + service + "/" + m.Name
			general := (m.Name == "Patch" || m.Name == "Apply") && name != app.JobService_Apply_FullMethodName
			x.Equal(general, pd.GeneralWrite(name), name)
			if general {
				n++
			}
		}
	}
	x.Greater(n, 10)
	x.False(pd.GeneralWrite(handwrittenApply))
}
