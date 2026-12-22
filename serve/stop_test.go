package serve_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lesomnus/otx/log"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/access"
	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/serve"
	"github.com/lesomnus/payday/web"
)

// payday is how an app that says nothing of its own stops.
var payday serve.Stop

// stopping is a server served by [serve.Stop.Serve] on two listeners, gRPC's
// and a browser's, whose calls are recorded as an app's reads are: gRPC's own
// health service, whose Check is a call with one answer and whose Watch is a
// stream that never ends on its own.
type stopping struct {
	grpcAt string
	httpAt string
	conn   *grpc.ClientConn

	access *access.Writer
	mu     sync.Mutex
	rows   []access.Record

	// A call that says `x-hold` says so on `held` and waits for `release`,
	// inside the server's own chain, whichever way it came in.
	held    chan struct{}
	release func()

	stop   func()
	served chan error
	said   *stopLog
}

// written is what is on the record.
func (v *stopping) written() []access.Record {
	v.mu.Lock()
	defer v.mu.Unlock()

	return slices.Clone(v.rows)
}

// stopLog keeps what was logged.
//
// It drops what it is handed with a context that is done, as an exporter that
// sends each record as it is made does (`sending_queue: {enabled: false}`): a
// line of the stop's own that is in here is one such a deployment is told.
type stopLog struct {
	mu    sync.Mutex
	lines []string

	// waits, when set, is asked of every line before it is written, and holds
	// it for as long as it takes: a collector that is slow to answer, to an
	// exporter with no queue.
	waits func(line string)
}

func (h *stopLog) Enabled(context.Context, slog.Level) bool { return true }
func (h *stopLog) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *stopLog) WithGroup(string) slog.Handler            { return h }

func (h *stopLog) Handle(ctx context.Context, r slog.Record) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	h.mu.Lock()
	waits := h.waits
	h.mu.Unlock()
	if waits != nil {
		waits(r.Message)
	}

	h.mu.Lock()
	h.lines = append(h.lines, r.Message)
	h.mu.Unlock()

	return nil
}

// about is how many lines begin with `what`.
func (h *stopLog) about(what string) int {
	h.mu.Lock()
	defer h.mu.Unlock()

	n := 0
	for _, v := range h.lines {
		if strings.HasPrefix(v, what) {
			n++
		}
	}

	return n
}

const (
	saidStopping = "stopping: what is being answered"
	saidCut      = "stopping: the grace ran out"
	saidLost     = "access: the record waiting to be written was lost"
	saidLoop     = "stopping: a loop has not ended"
	saidRefused  = "stopping: what the server was built on was not all given back"
	saidNotGiven = "stopping: what the server was built on is not given back yet"
)

// stuck is a listener whose connections do not close until `free` is, and which
// is a moment in saying that it was closed itself.
//
// The first is a TLS connection to a client that has stopped reading, for good
// where that is five seconds each: closing one says goodbye first. The second is
// only the scheduler's, and here so that it is not left to it: gRPC's `Serve`
// waits for its `Stop` where the stop had begun by the time it looks.
type stuck struct {
	net.Listener
	free <-chan struct{}
}

type stuckConn struct {
	net.Conn
	free <-chan struct{}
}

func (l stuck) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		time.Sleep(100 * time.Millisecond)
		return nil, err
	}

	return stuckConn{c, l.free}, nil
}

func (c stuckConn) Close() error {
	<-c.free
	return c.Conn.Close()
}

// serveToStop serves until its `stop` is called. `deaf` is a held call that does
// not look at its context, which nothing can end. `on` is what the gRPC listener
// is put behind.
func serveToStop(t *testing.T, deaf bool, on ...func(net.Listener) net.Listener) *stopping {
	t.Helper()
	x := require.New(t)

	leave := make(chan struct{})
	v := &stopping{
		held:    make(chan struct{}, 1),
		release: sync.OnceFunc(func() { close(leave) }),
		served:  make(chan error, 1),
		said:    &stopLog{},
	}
	t.Cleanup(v.release)
	v.access = &access.Writer{Sink: func(_ context.Context, rs []access.Record) error {
		v.mu.Lock()
		defer v.mu.Unlock()
		v.rows = append(v.rows, rs...)

		return nil
	}}

	hold := func(ctx context.Context) {
		if md, _ := metadata.FromIncomingContext(ctx); len(md.Get("x-hold")) == 0 {
			return
		}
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
	g := payday.NewServer(
		grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
			hold(ctx)
			res, err := next(ctx, req)
			v.access.Queue(access.Record{Action: info.FullMethod})

			return res, err
		}),
		grpc.StreamInterceptor(func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, next grpc.StreamHandler) error {
			err := next(srv, ss)
			v.access.Queue(access.Record{Action: info.FullMethod})

			return err
		}),
	)
	healthpb.RegisterHealthServer(g, health.NewServer())

	l, err := net.Listen("tcp", "127.0.0.1:0")
	x.NoError(err)
	v.grpcAt = l.Addr().String()
	for _, f := range on {
		l = f(l)
	}

	h, err := web.New(config.ServerConfig{Http: config.HttpConfig{AllowWeb: true}}, g)
	x.NoError(err)
	hl, err := net.Listen("tcp", "127.0.0.1:0")
	x.NoError(err)
	v.httpAt = hl.Addr().String()

	// A context of its own: ending it is the stop, and no client's call is
	// made with it.
	sctx, stop := context.WithCancel(log.Into(context.Background(), slog.New(v.said)))
	t.Cleanup(stop)
	v.stop = stop
	go func() {
		v.served <- payday.Serve(sctx, serve.Plane{
			Grpc:   g,
			On:     []net.Listener{l},
			Http:   []serve.Http{{Server: &http.Server{Handler: h}, On: []net.Listener{hl}}},
			Access: v.access,
		})
	}()

	v.conn, err = grpc.NewClient(v.grpcAt, grpc.WithTransportCredentials(insecure.NewCredentials()))
	x.NoError(err)
	t.Cleanup(func() { v.conn.Close() })

	return v
}

// stopSlack is what a busy machine is given beside what the app states: the
// limit is a sum of timers, and between one firing and the next goroutine being
// run there is nothing but the scheduler.
const stopSlack = 2 * time.Second

// ended is what Serve returned, and a failure if it has not by the longest the
// app says it takes. `cut` is whether the grace is to have run out on something,
// which the log says when it has and only then.
func (v *stopping) ended(t *testing.T, cut bool) {
	t.Helper()

	select {
	case err := <-v.served:
		require.NoError(t, err, "a stop that was asked for is not a failure")
	case <-time.After(payday.Limit() + stopSlack):
		require.FailNow(t, "the server was told to stop, and takes longer than it says it does")
	}

	require.Equal(t, 1, v.said.about(saidStopping), "the log does not say once that a stop began")
	if cut {
		require.Equal(t, 1, v.said.about(saidCut), "something was cut, and the log does not say so once")
	} else {
		require.Zero(t, v.said.about(saidCut), "everything was answered, and the log says something was cut")
	}
}

// get makes a call over gRPC.
func (v *stopping) get(ctx context.Context) error {
	_, err := healthpb.NewHealthClient(v.conn).Check(ctx, &healthpb.HealthCheckRequest{})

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
	if hold {
		req.Header.Set("X-Hold", "1")
	}

	// A connection of its own, so that nothing is asked over one that another
	// call left open.
	return (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
}

// The two ways into the server, each with a call that is held in it.
var stopWays = []struct {
	name string
	hold func(v *stopping, ctx context.Context) error
}{
	{"over gRPC", func(v *stopping, ctx context.Context) error {
		return v.get(metadata.AppendToOutgoingContext(ctx, "x-hold", "1"))
	}},
	{"through the HTTP listener", func(v *stopping, ctx context.Context) error {
		res, err := v.post(ctx, healthpb.Health_Check_FullMethodName, "application/json", []byte(`{}`), true)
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
	}, serve.ShutdownGrace/2, 5*time.Millisecond, why)
}

// TestEverythingAStopTakesIsUnderTenSeconds: `docker stop` kills ten seconds
// after it asks, so what an app does on its way out -- [serve.Stop.Serve]'s
// three parts, what it was built on given back, and the telemetry's last batch
// -- adds up to nine and a half.
//
// Raising one of them is what brings anybody here. A process killed part way
// does not write what it had left or say what it lost, so what one part gains
// another gives up; the half second over is for everything that is not a timer.
func TestEverythingAStopTakesIsUnderTenSeconds(t *testing.T) {
	x := require.New(t)
	const killed = 10 * time.Second

	x.Equal(8*time.Second, payday.Limit(), "the guide says another number")
	x.Equal(9500*time.Millisecond, payday.Total(), "the guide, the README and the migrating page say another number")
	x.Less(payday.Total(), killed)

	// And each part an app says is in the sum.
	own := serve.Stop{ShutdownGrace: 20 * time.Second, CutGrace: 3 * time.Second, LastWrite: 4 * time.Second, CloseGrace: 5 * time.Second, TelemetryGrace: 6 * time.Second}
	x.Equal(27*time.Second, own.Limit())
	x.Equal(38*time.Second, own.Total())
}

// TestALoopThatDoesNotEndHoldsNoStop: the loops are told to stop at the moment
// the server is, and one that does not is waited for no longer than the server
// may take.
func TestALoopThatDoesNotEndHoldsNoStop(t *testing.T) {
	t.Parallel()
	x := require.New(t)

	said := &stopLog{}
	ctx, stop := context.WithCancel(log.Into(context.Background(), slog.New(said)))
	defer stop()
	never := make(chan struct{})
	defer close(never)

	ended := make(chan error, 1)
	go func() {
		ended <- payday.Beside(ctx,
			func(context.Context) error { <-never; return nil },
			func(ctx context.Context) error { <-ctx.Done(); return nil },
		)
	}()
	stop()

	select {
	case err := <-ended:
		x.NoError(err)
	case <-time.After(payday.Limit() + stopSlack):
		x.FailNow("the stop waits on a loop that does not end")
	}
	x.Equal(1, said.about(saidLoop), "it was left, and the log does not say so")
}

// TestALoopThatEndsIsWaitedFor: what a loop does once it is told is done before
// the process goes on to close what it does it with.
func TestALoopThatEndsIsWaitedFor(t *testing.T) {
	x := require.New(t)

	said := &stopLog{}
	ctx, stop := context.WithCancel(log.Into(context.Background(), slog.New(said)))
	stop()

	given := false
	x.NoError(payday.Beside(ctx,
		func(ctx context.Context) error {
			<-ctx.Done()
			time.Sleep(100 * time.Millisecond)
			given = true
			return nil
		},
		func(ctx context.Context) error { <-ctx.Done(); return nil },
	))
	x.True(given, "the loop was left in the middle of giving its lease back")
	x.Zero(said.about(saidLoop), "it ended, and the log says it did not")
}

// TestTheServerAndItsLoopsStopEachOther: whichever ends first, and with its
// error.
func TestTheServerAndItsLoopsStopEachOther(t *testing.T) {
	fell := errors.New("fell over")
	falls := func(context.Context) error { return fell }
	runs := func(ctx context.Context) error { <-ctx.Done(); return nil }

	require.ErrorIs(t, payday.Beside(t.Context(), falls, runs), fell)
	require.ErrorIs(t, payday.Beside(t.Context(), runs, falls), fell)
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

			x.Empty(v.written(), "something was recorded before the call was answered, so this proves nothing")

			v.release()
			x.NoError(<-answered, "the call was cut")
			v.ended(t, false)

			rows := v.written()
			x.Len(rows, 1, "the call was answered and is not on the record")
			x.Equal(healthpb.Health_Check_FullMethodName, rows[0].Action)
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
			v.ended(t, false)
		})
	}
}

// TestAPagesCallTheListenerHadTakenIsAnswered: a page's request that is on its
// way in when the stop begins -- its headers here, its body not -- is one the
// HTTP listener waits for, and the gRPC server behind it answers it though it
// takes no new call of its own.
//
// The two meet once the body is here, and only on a gRPC that asks its tap of
// such a call, which is 1.86 and later. On 1.85 this passes whatever the tap
// says; it is here for the day this module moves, and
// `TestTheTapRefusesOnlyWhatNoListenerHadTaken` holds the tap until then.
func TestAPagesCallTheListenerHadTakenIsAnswered(t *testing.T) {
	v := serveToStop(t, false)
	finish := v.halfway(t)

	v.stop()
	refuses(t, v.httpAt, "the stop never began")
	finish()
	v.ended(t, false)
}

// TestALineThatWaitsTakesNothingFromWhatIsBeingAnswered: the line that says a
// stop began is said before the grace is counted, so a call has the whole of it
// however long the line takes -- which with no queue in the telemetry is as long
// as its collector does.
func TestALineThatWaitsTakesNothingFromWhatIsBeingAnswered(t *testing.T) {
	x := require.New(t)
	v := serveToStop(t, false)
	t.Parallel()
	finish := v.halfway(t)

	said := make(chan struct{})
	v.said.mu.Lock()
	v.said.waits = func(line string) {
		if strings.HasPrefix(line, saidStopping) {
			time.Sleep(serve.ShutdownGrace + 500*time.Millisecond)
			close(said)
		}
	}
	v.said.mu.Unlock()

	v.stop()
	select {
	case <-said:
	case <-time.After(serve.ShutdownGrace + 500*time.Millisecond + stopSlack):
		x.FailNow("the stop never began")
	}

	// A moment after, and not at once: with no grace left the call is cut as
	// soon as the line is out, and this is to come after that.
	time.Sleep(500 * time.Millisecond)
	finish()
	v.ended(t, false)
}

// halfway sends a page's call as far as its headers and one byte of
// its body, and answers once the HTTP listener has taken it. What it answers
// with sends the rest, and holds it to being answered.
func (v *stopping) halfway(t *testing.T) (finish func()) {
	t.Helper()
	x := require.New(t)

	c, err := net.Dial("tcp", v.httpAt)
	x.NoError(err)
	t.Cleanup(func() { c.Close() })
	const body = `{}`
	_, err = fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nConnect-Protocol-Version: 1\r\nContent-Length: %d\r\n\r\n%s",
		healthpb.Health_Check_FullMethodName, v.httpAt, len(body), body[:1])
	x.NoError(err)

	// Taken by the listener before the stop, which nothing on it can say: a
	// connection made after it is answered, and they are taken in turn.
	res, err := v.post(t.Context(), healthpb.Health_Check_FullMethodName, "application/json", []byte(body), false)
	x.NoError(err)
	x.NoError(res.Body.Close())
	x.Equal(http.StatusOK, res.StatusCode)

	return func() {
		t.Helper()

		_, err := io.WriteString(c, body[1:])
		x.NoError(err, "the call was cut")
		res, err := http.ReadResponse(bufio.NewReader(c), nil)
		x.NoError(err, "the call was cut")
		defer res.Body.Close()
		said, err := io.ReadAll(res.Body)
		x.NoError(err)
		x.Equal(http.StatusOK, res.StatusCode, "%s", said)
	}
}

// TestAStopEndsWhateverIsOpen: Serve returns within the grace with something
// open that would keep it for good.
//
// Each of these takes the whole grace, which is what it is about, so they are
// run beside each other.
func TestAStopEndsWhateverIsOpen(t *testing.T) {
	// watch opens a stream over gRPC and is closed when it ends.
	watch := func(t *testing.T, v *stopping) <-chan struct{} {
		t.Helper()
		x := require.New(t)

		out, err := healthpb.NewHealthClient(v.conn).Watch(t.Context(), &healthpb.HealthCheckRequest{})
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
		case <-time.After(serve.ShutdownGrace):
			require.FailNow(t, "the server returned and left the stream open")
		}
	}

	t.Run("a watch over gRPC", func(t *testing.T) {
		v := serveToStop(t, false)
		t.Parallel()

		cut := watch(t, v)
		v.stop()
		v.ended(t, true)
		isCut(t, cut)

		rows := v.written()
		require.Len(t, rows, 1, "what the stream read is not on the record")
		require.Equal(t, healthpb.Health_Watch_FullMethodName, rows[0].Action)
	})

	t.Run("a watch through the HTTP listener", func(t *testing.T) {
		x := require.New(t)
		v := serveToStop(t, false)
		t.Parallel()

		msg := []byte(`{}`)
		body := binary.BigEndian.AppendUint32([]byte{0}, uint32(len(msg)))
		res, err := v.post(t.Context(), healthpb.Health_Watch_FullMethodName, "application/connect+json", append(body, msg...), false)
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
		v.ended(t, true)
		isCut(t, cut)
	})

	t.Run("a call that does not look at its context", func(t *testing.T) {
		v := serveToStop(t, true)
		t.Parallel()

		go func() { _ = stopWays[0].hold(v, t.Context()) }()
		<-v.held

		v.stop()
		v.ended(t, true)
	})

	// The longest there is: the whole grace, all of what a cut call is given,
	// and a last write that is given up. The store looks at its context, as a
	// database's driver does, and answers nothing else.
	t.Run("a call that does not look at its context, and a store that does not answer", func(t *testing.T) {
		x := require.New(t)
		v := serveToStop(t, true)
		v.access.Sink = func(ctx context.Context, _ []access.Record) error {
			<-ctx.Done()
			return ctx.Err()
		}
		t.Parallel()

		x.NoError(v.get(t.Context()), "a read whose row waits to be written")
		go func() { _ = stopWays[0].hold(v, t.Context()) }()
		<-v.held

		v.stop()
		v.ended(t, true)
		x.Equal(1, v.said.about(saidLost), "the record was lost and the log does not say so")
	})

	t.Run("a connection that does not close", func(t *testing.T) {
		free := make(chan struct{})
		t.Cleanup(func() { close(free) })
		v := serveToStop(t, false, func(l net.Listener) net.Listener { return stuck{l, free} })
		t.Parallel()

		watch(t, v)
		v.stop()
		v.ended(t, true)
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
		_, err = healthpb.NewHealthClient(after).Check(t.Context(), &healthpb.HealthCheckRequest{})
		x.NoError(err)

		v.stop()
		v.ended(t, true)
		isCut(t, cut)
	})
}
