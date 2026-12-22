package cmd

import (
	"context"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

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
