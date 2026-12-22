package serve

import (
	"context"
	"io"
	"net"
	"net/http"
	"runtime"
	"testing"
	"time"
	"weak"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/tap"
)

// TestTheTapRefusesOnlyWhatNoListenerHadTaken: asked by itself, because which
// calls gRPC asks it of is gRPC's to change, and did in 1.86.
func TestTheTapRefusesOnlyWhatNoListenerHadTaken(t *testing.T) {
	x := require.New(t)

	serving, end := context.WithCancel(t.Context())
	defer end()
	m := &made{}
	asked := m.refuse
	own := t.Context()
	// As net/http marks the context of every request it serves.
	taken := context.WithValue(t.Context(), http.ServerContextKey, &http.Server{})

	before := func(why string) {
		for _, ctx := range []context.Context{own, taken} {
			got, err := asked(ctx, &tap.Info{})
			x.NoError(err, why)
			x.Equal(ctx, got)
		}
	}
	before("refused by a server that is not served")
	m.serving.Store(&serving)
	before("refused before the stop")

	end()
	_, err := asked(own, &tap.Info{})
	x.Equal(codes.Unavailable, status.Code(err), "a new call was taken by a server that is stopping")
	got, err := asked(taken, &tap.Info{})
	x.NoError(err, "a call the HTTP listener had taken was refused")
	x.Equal(taken, got)
}

// goodbye is a listener whose connections do not close until `free` is: one over
// TLS says goodbye before it closes, and to a client that has stopped reading
// that is five seconds, for each of them in turn.
type goodbye struct {
	net.Listener
	free <-chan struct{}
}

type goodbyeConn struct {
	net.Conn
	free <-chan struct{}
}

func (l goodbye) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}

	return goodbyeConn{c, l.free}, nil
}

func (c goodbyeConn) Close() error {
	<-c.free
	return c.Conn.Close()
}

// TestAConnectionThatDoesNotCloseHoldsNoDrain: the HTTP listener's half of a
// stop is over with its grace, whether what does not close is a connection with
// a call on it, which is cut, or one with none, which is closed as the drain
// begins.
func TestAConnectionThatDoesNotCloseHoldsNoDrain(t *testing.T) {
	const patience = 200 * time.Millisecond

	for _, tc := range []struct {
		name string
		path string
	}{
		{"with a call on it", "/held"},
		{"with none", "/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)

			l, err := net.Listen("tcp", "127.0.0.1:0")
			x.NoError(err)
			free := make(chan struct{})
			t.Cleanup(func() { close(free) })
			srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				_ = http.NewResponseController(w).Flush()
				if r.URL.Path == "/held" {
					<-free
				}
			})}
			go srv.Serve(goodbye{l, free})

			client := &http.Client{Transport: &http.Transport{}}
			res, err := client.Get("http://" + l.Addr().String() + tc.path)
			x.NoError(err)
			defer res.Body.Close()
			if tc.path == "/" {
				_, err = io.Copy(io.Discard, res.Body)
				x.NoError(err)
			}

			grace, cancel := context.WithTimeout(t.Context(), patience)
			defer cancel()
			answered := make(chan bool, 1)
			go func() { answered <- drainHttp(grace, srv) }()
			select {
			case v := <-answered:
				x.False(v, "it was left open, and that is not said")
			// Beside the grace, a busy machine's.
			case <-time.After(patience + 2*time.Second):
				x.FailNow("the stop waits on a connection that does not close")
			}
		})
	}
}

// TestAServerIsNotKeptByWhatIsKnownOfIt: a process that makes gRPC servers and
// drops them, which a test binary is, does not keep every one it made.
func TestAServerIsNotKeptByWhatIsKnownOfIt(t *testing.T) {
	x := require.New(t)

	p := func() weak.Pointer[grpc.Server] {
		g := Stop{}.NewServer()
		defer g.Stop()

		return weak.Make(g)
	}()
	x.Eventually(func() bool {
		runtime.GC()
		_, known := servers.Load(p)
		return !known
	}, 10*time.Second, 10*time.Millisecond)
}
