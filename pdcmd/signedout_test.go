//go:build unix

package pdcmd_test

import (
	"context"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/local"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/auth/authoidc"
	"github.com/lesomnus/payday/pdcmd"
)

// gRPC wraps an ordinary error from per-RPC credentials in a transport
// diagnostic. Exercise both calls a CLI makes and what survives the dial.
func TestSignedOutIsRecognisableAtTheCommandLine(t *testing.T) {
	x := require.New(t)
	w := newWidget(t)
	sock := filepath.Join(t.TempDir(), "rpc")
	l, err := net.Listen("unix", sock)
	x.NoError(err)
	s := grpc.NewServer(grpc.Creds(local.NewCredentials()))
	healthpb.RegisterHealthServer(s, health.NewServer())
	go func() { _ = s.Serve(l) }()
	defer s.Stop()
	for name, creds := range map[string]credentials.PerRPCCredentials{
		"terminal":   w.terminal.Credentials(),
		"login":      w.Credentials(),
		"no sign-in": (&pdcmd.Login{}).Credentials(),
	} {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)
			c, err := grpc.NewClient("unix://"+sock, grpc.WithTransportCredentials(local.NewCredentials()), grpc.WithPerRPCCredentials(creds))
			x.NoError(err)
			defer c.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			client := healthpb.NewHealthClient(c)
			check := func(err error) {
				t.Helper()
				x.EqualError(err, "not signed in; sign in again")
				x.ErrorIs(err, authoidc.ErrNotSignedIn)
				x.Equal(codes.Unauthenticated, status.Code(err))
				x.Equal(4, pdcmd.ExitCode(err))
			}
			_, err = client.Check(ctx, &healthpb.HealthCheckRequest{})
			check(err)
			stream, err := client.Watch(ctx, &healthpb.HealthCheckRequest{})
			if err == nil {
				_, err = stream.Recv()
			}
			check(err)
		})
	}
}
