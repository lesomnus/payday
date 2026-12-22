package cmd_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/lesomnus/otx/log"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/pdid"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/cmd"
)

// What a stop is: what [cmd.Server.Serve] does once its context is done. It is
// the template's own code (`TestTheAppStopsAsTheTemplateDoes`, in
// `internal/pdcli`), so what is shown here is what an app `pd new` writes does.

// stopping is an app served by [cmd.Server.Serve] on both of its listeners,
// with somebody in it whose reads are recorded.
type stopping struct {
	*built
	alice pdid.Id

	grpcAt string
	httpAt string
	conn   *grpc.ClientConn

	// A call that says `x-hold` says so on `held` and waits for `release`,
	// inside the server's own chain, whichever way it came in.
	held    chan struct{}
	release func()

	stop   func()
	served chan error
}

// serveToStop serves an app until its `stop` is called. `deaf` is a held call
// that does not look at its context, which nothing can end.
func serveToStop(t *testing.T, deaf bool) *stopping {
	t.Helper()
	x := require.New(t)
	b, ctx := build(t)

	leave := make(chan struct{})
	v := &stopping{
		built:   b,
		alice:   b.person(t, ctx, "alice"),
		held:    make(chan struct{}, 1),
		release: sync.OnceFunc(func() { close(leave) }),
		served:  make(chan error, 1),
	}
	t.Cleanup(v.release)

	plain := auth.Plain()
	b.Auth = auth.HandlerFunc(func(ctx context.Context) (auth.Identity, error) {
		if md, _ := metadata.FromIncomingContext(ctx); len(md.Get("x-hold")) > 0 {
			gone := ctx.Done()
			if deaf {
				gone = nil
			}
			v.held <- struct{}{}
			select {
			case <-leave:
			case <-gone:
			}
		}

		return plain.Handle(ctx)
	})

	l, err := net.Listen("tcp", "127.0.0.1:0")
	x.NoError(err)
	v.grpcAt = l.Addr().String()

	// Where the HTTP listener is, is said in the log and nowhere else.
	r, w := io.Pipe()
	at := make(chan string, 1)
	go func() {
		for d := json.NewDecoder(r); ; {
			var line struct{ Msg, Addr string }
			if d.Decode(&line) != nil {
				return
			}
			if line.Msg == "http" {
				at <- line.Addr
			}
		}
	}()
	t.Cleanup(func() { w.Close() })

	// A context of its own: ending it is the stop, and no client's call is
	// made with it.
	sctx, stop := context.WithCancel(log.Into(context.Background(), slog.New(slog.NewJSONHandler(w, nil))))
	t.Cleanup(stop)
	v.stop = stop

	c := cmd0
	c.Server.Http = config.HttpConfig{Addr: "127.0.0.1:0", AllowWeb: true}
	go func() { v.served <- b.Serve(sctx, c, l) }()

	select {
	case v.httpAt = <-at:
	case err := <-v.served:
		x.FailNow("the server did not come up", "%v", err)
	}

	v.conn, err = grpc.NewClient(v.grpcAt, grpc.WithTransportCredentials(insecure.NewCredentials()))
	x.NoError(err)
	t.Cleanup(func() { v.conn.Close() })

	return v
}

// ended is what Serve returned, and a failure if it has not by twice the grace
// this app chose: what is asked is whether there is a bound, and not how
// precisely a timer fires on a busy machine.
func (v *stopping) ended(t *testing.T) {
	t.Helper()

	select {
	case err := <-v.served:
		require.NoError(t, err, "a stop that was asked for is not a failure")
	case <-time.After(2 * cmd.ShutdownGrace):
		require.FailNow(t, "the server was told to stop, and nothing bounds how long it takes")
	}
}

// get reads alice over gRPC.
func (v *stopping) get(ctx context.Context) error {
	_, err := app.NewHolderServiceClient(v.conn).Get(v.travels(ctx), app.HolderGetRequest_builder{
		Ref: app.HolderRef_builder{Id: v.alice.Bytes()}.Build(),
	}.Build())

	return err
}

// post makes a page's call of `method`.
func (v *stopping) post(ctx context.Context, method string, contentType string, body []byte, hold bool) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+v.httpAt+method, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Connect-Protocol-Version", "1")
	req.Header.Set(auth.Header, auth.PlainScheme+" @acme/admin")
	if hold {
		req.Header.Set("X-Hold", "1")
	}

	// A connection of its own, so that nothing is asked over one that another
	// call left open.
	return (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
}

// The two ways into the server, each with a read of alice that is held in it.
var stopWays = []struct {
	name string
	hold func(v *stopping, ctx context.Context) error
}{
	{"over gRPC", func(v *stopping, ctx context.Context) error {
		return v.get(metadata.AppendToOutgoingContext(ctx, "x-hold", "1"))
	}},
	{"through the HTTP listener", func(v *stopping, ctx context.Context) error {
		body := fmt.Sprintf(`{"ref":{"id":%q}}`, base64.StdEncoding.EncodeToString(v.alice.Bytes()))
		res, err := v.post(ctx, app.HolderService_Get_FullMethodName, "application/json", []byte(body), true)
		if err != nil {
			return err
		}
		defer res.Body.Close()

		b, err := io.ReadAll(res.Body)
		if err != nil {
			return err
		}
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("answered %d: %s", res.StatusCode, b)
		}

		return nil
	}},
}

// refuses waits until nothing answers at `addr`.
func refuses(t *testing.T, addr string, why string) {
	t.Helper()

	require.Eventually(t, func() bool {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			return true
		}
		c.Close()

		return false
	}, cmd.ShutdownGrace/2, 5*time.Millisecond, why)
}

// TestACallBeingAnsweredWhenTheServerStopsIsAnsweredAndRecorded: a call that is
// in a handler when the stop begins is answered, whichever listener it came in
// by, and what it read is on the access record once Serve has returned.
//
// Nothing runs the record's own loop here, so a row that is there is one Serve
// wrote after the call was answered. That is also the case the loop cannot
// cover: it writes for the last time as the stop begins.
func TestACallBeingAnsweredWhenTheServerStopsIsAnsweredAndRecorded(t *testing.T) {
	for _, way := range stopWays {
		t.Run(way.name, func(t *testing.T) {
			x := require.New(t)
			v := serveToStop(t, false)

			answered := make(chan error, 1)
			go func() { answered <- way.hold(v, t.Context()) }()
			<-v.held

			v.stop()
			refuses(t, v.grpcAt, "the stop never began")

			n, err := v.Ent.Access.Query().Count(t.Context())
			x.NoError(err)
			x.Zero(n, "something was recorded before the call was answered, so this proves nothing")

			v.release()
			x.NoError(<-answered, "the call was cut")
			v.ended(t)

			rows, err := v.Ent.Access.Query().All(t.Context())
			x.NoError(err)
			x.Len(rows, 1, "the read was answered and is not on the record")
			x.Equal(app.HolderService_Get_FullMethodName, rows[0].Action)
			x.Equal("ok", rows[0].Result)
			x.Equal(subjects(v.alice), rows[0].Subjects)
		})
	}
}

// TestAServerThatIsStoppingTakesNoNewCall: neither listener takes a connection
// once the stop has begun, and a connection that was already open gets no new
// call through, for as long as a call that came in before it keeps the server
// up -- whichever listener that one is on.
func TestAServerThatIsStoppingTakesNoNewCall(t *testing.T) {
	for _, way := range stopWays {
		t.Run("with one held "+way.name, func(t *testing.T) {
			x := require.New(t)
			v := serveToStop(t, false)
			x.NoError(v.get(t.Context()), "the connection is open before the stop")

			answered := make(chan error, 1)
			go func() { answered <- way.hold(v, t.Context()) }()
			<-v.held

			v.stop()
			err := v.get(t.Context())
			x.Equal(codes.Unavailable, status.Code(err), "a connection that was open made a new call: %v", err)

			refuses(t, v.grpcAt, "the gRPC listener goes on taking connections")
			refuses(t, v.httpAt, "the HTTP listener goes on taking connections")

			// And the server was up through all of that.
			select {
			case <-v.served:
				x.FailNow("the server had stopped, so this proves nothing about one that is stopping")
			default:
			}

			v.release()
			x.NoError(<-answered)
			v.ended(t)
		})
	}
}

// TestAStopEndsWhateverIsOpen: Serve returns within the grace with something
// open that would keep it for good.
//
// Each of these takes the whole grace, which is what it is about, so they are
// run beside each other: one grace for the four of them. Each is brought up
// before it steps aside, because two migrations in one process share what ent
// generated of the tables, and write to it.
func TestAStopEndsWhateverIsOpen(t *testing.T) {
	// watch opens a stream of alice over gRPC and is closed when it ends.
	watch := func(t *testing.T, v *stopping) <-chan struct{} {
		t.Helper()
		x := require.New(t)

		out, err := app.NewHolderServiceClient(v.conn).Watch(v.travels(t.Context()), app.HolderWatchRequest_builder{
			Filters: []*app.HolderFilter{
				app.HolderFilter_builder{Ref: app.HolderRef_builder{Id: v.alice.Bytes()}.Build()}.Build(),
			},
		}.Build())
		x.NoError(err)
		_, err = out.Recv()
		x.NoError(err, "the watch never started, so this proves nothing")

		cut := make(chan struct{})
		go func() {
			defer close(cut)
			for {
				if _, err := out.Recv(); err != nil {
					return
				}
			}
		}()

		return cut
	}
	isCut := func(t *testing.T, cut <-chan struct{}) {
		t.Helper()

		select {
		case <-cut:
		case <-time.After(cmd.ShutdownGrace):
			require.FailNow(t, "the server returned and left the stream open")
		}
	}

	t.Run("a watch over gRPC", func(t *testing.T) {
		v := serveToStop(t, false)
		t.Parallel()

		cut := watch(t, v)
		v.stop()
		v.ended(t)
		isCut(t, cut)
	})

	t.Run("a watch through the HTTP listener", func(t *testing.T) {
		x := require.New(t)
		v := serveToStop(t, false)
		t.Parallel()

		msg := fmt.Appendf(nil, `{"filters":[{"ref":{"id":%q}}]}`, base64.StdEncoding.EncodeToString(v.alice.Bytes()))
		body := binary.BigEndian.AppendUint32([]byte{0}, uint32(len(msg)))
		res, err := v.post(t.Context(), app.HolderService_Watch_FullMethodName, "application/connect+json", append(body, msg...), false)
		x.NoError(err)
		defer res.Body.Close()

		head := make([]byte, 5)
		_, err = io.ReadFull(res.Body, head)
		x.NoError(err)
		first := make([]byte, binary.BigEndian.Uint32(head[1:]))
		_, err = io.ReadFull(res.Body, first)
		x.NoError(err)
		x.Zero(head[0], "the watch ended as it began, so this proves nothing: %s", first)

		cut := make(chan struct{})
		go func() {
			defer close(cut)
			_, _ = io.Copy(io.Discard, res.Body)
		}()

		v.stop()
		v.ended(t)
		isCut(t, cut)
	})

	t.Run("a call that does not look at its context", func(t *testing.T) {
		v := serveToStop(t, true)
		t.Parallel()

		go func() { _ = stopWays[0].hold(v, t.Context()) }()
		<-v.held

		v.stop()
		v.ended(t)
	})

	// gRPC waits for one of these before it looks at anything else, in its
	// hard stop too, so the stream beside it is what would be left open.
	t.Run("a connection that never said anything", func(t *testing.T) {
		x := require.New(t)
		v := serveToStop(t, false)
		t.Parallel()

		cut := watch(t, v)
		c, err := net.Dial("tcp", v.grpcAt)
		x.NoError(err)
		defer c.Close()

		// Taken by the server before the stop, which nothing on it can say: a
		// connection made after it is answered, and they are taken in turn.
		after, err := grpc.NewClient(v.grpcAt, grpc.WithTransportCredentials(insecure.NewCredentials()))
		x.NoError(err)
		defer after.Close()
		_, err = app.NewHolderServiceClient(after).Get(v.travels(t.Context()), app.HolderGetRequest_builder{
			Ref: app.HolderRef_builder{Id: v.alice.Bytes()}.Build(),
		}.Build())
		x.NoError(err)

		v.stop()
		v.ended(t)
		isCut(t, cut)
	})
}
