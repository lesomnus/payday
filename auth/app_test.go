package auth_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/frame"
)

// The chain says which app a frame is of, over whatever the resolver said, so
// that another app's servers in the same process read it as none.
func TestTheChainRecordsTheAppItServes(t *testing.T) {
	x := require.New(t)

	// A resolver that answers a frame of some other app changes nothing.
	r := resolverOf(map[string]*frame.Frame{"@acme/admin": frame.New(adminId, acme, frame.Whole()).WithApp("directory")})

	ctx, err := serve(auth.Plain(), r, nil, incoming("Plain @acme/admin"), getMethod)
	x.NoError(err)
	x.Equal("app", frame.Must(ctx).App())

	// And a stream's.
	var got string
	err = auth.InterceptorStream("app", auth.Plain(), r, nil)(nil, fakeStream{ctx: incoming("Plain @acme/admin")},
		&grpc.StreamServerInfo{FullMethod: getMethod}, func(_ any, ss grpc.ServerStream) error {
			got = frame.Must(ss.Context()).App()
			return nil
		})
	x.NoError(err)
	x.Equal("app", got)
}

// A call that arrives with a frame already is left alone when it is this
// app's or no app's. One of another app's is a call
// nobody vouched for here: its frame is taken off, and the credential in the
// context -- the other app's request's -- is not read in its place.
func TestTheChainReadsAnotherAppsFrameAsNone(t *testing.T) {
	x := require.New(t)

	f := frame.New(adminId, acme, frame.Whole())
	asked := false
	h := auth.HandlerFunc(func(context.Context) (auth.Identity, error) {
		asked = true
		return admin(), nil
	})

	ctx, err := serve(h, known(), nil, frame.Into(incoming("Plain @acme/admin"), f.WithApp("app")), getMethod)
	x.NoError(err)
	x.Equal("app", frame.Must(ctx).App())

	ctx, err = serve(h, known(), nil, frame.Into(incoming("Plain @acme/admin"), f), getMethod)
	x.NoError(err)
	x.Same(f, frame.Must(ctx), "left as it is")
	x.False(asked)

	_, err = serve(h, known(), nil, frame.Into(incoming("Plain @acme/admin"), f.WithApp("directory")), getMethod)
	x.Equal(codes.Unauthenticated, status.Code(err))
	x.False(asked, "the other app's request's credential is not this app's to read")

	ctx, err = serve(h, known(), func(string) bool { return true }, frame.Into(incoming("Plain @acme/admin"), f.WithApp("directory")), getMethod)
	x.NoError(err)
	_, ok := frame.From(ctx)
	x.False(ok, "a public method is served to it as nobody")
	x.False(asked)
}

// A chain told no app would make frames every app reads as its own.
func TestAChainServesAnApp(t *testing.T) {
	require.Panics(t, func() { auth.InterceptorUnary("", auth.Plain(), known(), nil) })
	require.Panics(t, func() { auth.InterceptorStream("", auth.Plain(), known(), nil) })
}

// Every call the chain lets through is said to be the app's, framed or not,
// so that what it carries for the app besides its frame is read by no other
// app's servers. A call another app served comes with none of that app's.
func TestTheChainSaysWhichAppServesTheCall(t *testing.T) {
	x := require.New(t)
	public := func(string) bool { return true }

	ctx, err := serve(auth.Plain(), known(), nil, incoming("Plain @acme/admin"), getMethod)
	x.NoError(err)
	x.Equal("app", frame.ServedBy(ctx))

	ctx, err = serve(auth.Plain(), known(), public, incoming(""), getMethod)
	x.NoError(err)
	_, ok := frame.From(ctx)
	x.False(ok)
	x.Equal("app", frame.ServedBy(ctx), "a call nobody made is the app's too")

	other := frame.Into(frame.Serving(incoming("Plain @acme/admin"), "directory"), frame.New(adminId, acme, frame.Whole()).WithApp("directory"))
	ctx, err = serve(auth.Plain(), known(), public, other, getMethod)
	x.NoError(err)
	x.Equal("app", frame.ServedBy(ctx))

	// And a stream's.
	var got string
	err = auth.InterceptorStream("app", auth.Plain(), known(), nil)(nil, fakeStream{ctx: incoming("Plain @acme/admin")},
		&grpc.StreamServerInfo{FullMethod: getMethod}, func(_ any, ss grpc.ServerStream) error {
			got = frame.ServedBy(ss.Context())
			return nil
		})
	x.NoError(err)
	x.Equal("app", got)
}
