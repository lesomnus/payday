package cmd_test

import (
	"context"
	"testing"

	"github.com/lesomnus/flob"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	reflectionpb "google.golang.org/grpc/reflection/grpc_reflection_v1"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/pdtest"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/cli"
	"github.com/lesomnus/payday/internal/apptest/cmd"
)

// TestReflectionIsServedWhenItIsTurnedOn: `server.allow_reflection` lists the
// app's services and describes them to a caller with no credential, who is
// refused everything else; left out, the service is not there.
func TestReflectionIsServedWhenItIsTurnedOn(t *testing.T) {
	served := func(t *testing.T, on bool) *grpc.ClientConn {
		x := pdtest.NewX(t)
		ctx := t.Context()

		c := cmd.Config{
			// The second listener too, which forwards every service there is and
			// is not made when there is one it cannot.
			Server:      config.ServerConfig{AllowReflection: on, Http: config.HttpConfig{AllowWeb: true}},
			Db:          dbOf(t),
			Watch:       config.WatchConfig{Broker: config.BrokerMemory},
			AssetStores: flob.NewMemStores(),
		}
		s, err := cmd.Build(ctx, c)
		x.NoError(err)
		t.Cleanup(func() { s.Close() })
		x.NoError(cli.Migrate(ctx, s))
		s.Auth = auth.Plain()

		g, err := s.Grpc(ctx, c, pdtest.Logging(t))
		x.NoError(err)
		_, err = s.Http(ctx, c, g)
		x.NoError(err)

		return pdtest.Serve(t, g)
	}
	ask := func(ctx context.Context, conn *grpc.ClientConn, req *reflectionpb.ServerReflectionRequest) (*reflectionpb.ServerReflectionResponse, error) {
		ss, err := reflectionpb.NewServerReflectionClient(conn).ServerReflectionInfo(ctx)
		if err != nil {
			return nil, err
		}
		// An error of a send is the stream's end, and Recv says why.
		_ = ss.Send(req)

		return ss.Recv()
	}
	list := &reflectionpb.ServerReflectionRequest{MessageRequest: &reflectionpb.ServerReflectionRequest_ListServices{}}

	t.Run("on", func(t *testing.T) {
		x := pdtest.NewX(t)
		ctx := t.Context()
		conn := served(t, true)

		v, err := ask(ctx, conn, list)
		x.NoError(err)
		names := []string{}
		for _, s := range v.GetListServicesResponse().GetService() {
			names = append(names, s.GetName())
		}
		x.Contains(names, app.TenantService_ServiceDesc.ServiceName)
		x.Contains(names, pdpb.ResourceService_ServiceDesc.ServiceName)

		v, err = ask(ctx, conn, &reflectionpb.ServerReflectionRequest{MessageRequest: &reflectionpb.ServerReflectionRequest_FileContainingSymbol{
			FileContainingSymbol: app.TenantService_ServiceDesc.ServiceName,
		}})
		x.NoError(err)
		x.NotEmpty(v.GetFileDescriptorResponse().GetFileDescriptorProto(), "%v", v)

		// The same caller is told of the schema and of nothing in it.
		_, err = app.NewClient(conn).Tenant().Get(ctx, app.TenantGetByAlias("acme"))
		x.ErrCode(codes.Unauthenticated, err)
	})
	t.Run("off", func(t *testing.T) {
		_, err := ask(t.Context(), served(t, false), list)
		pdtest.NewX(t).ErrCode(codes.Unimplemented, err)
	})
}
