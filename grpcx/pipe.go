package grpcx

import (
	"context"
	"net"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
)

// pipeSize is the buffer of the in-memory listener; large enough that a message
// never blocks on it.
const pipeSize = 1 << 20

// Pipe serves g in this process and returns a connection to it, and what closes
// the two: the connection, and then g. What the handlers use, a database above
// all, is the caller's to close after that; a g made with
// [grpc.WaitForHandlers] has none still running by then.
//
// It is how a command runs against the app's own server with no server running,
// or an app calls another it has inside itself. Everything a request travels is
// still there: the interceptors, the codec, a status turned into an error and
// back.
//
// The caller made g, so whether the wall is on it, who its callers are and
// whether what they do is recorded are the caller's, and nothing here decides
// them. `auth.PlainInProcess` is what believes a caller on this connection and
// no other.
//
// On an error nothing was served, and g is as it was.
func Pipe(g *grpc.Server, opts ...grpc.DialOption) (*grpc.ClientConn, func() error, error) {
	l := bufconn.Listen(pipeSize)

	conn, err := grpc.NewClient("passthrough:///bufconn", append([]grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return l.DialContext(ctx)
		}),
	}, opts...)...)
	if err != nil {
		return nil, nil, err
	}

	go func() {
		// A server that was stopped is how this ends, and is not a failure.
		_ = g.Serve(l)
	}()

	return conn, func() error {
		err := conn.Close()
		g.Stop()

		return err
	}, nil
}
