package serve_test

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/lesomnus/otx/log"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/serve"
	"github.com/lesomnus/payday/webcall"
)

// TestWhatARouteLogsIsLogged: a line written from an HTTP route reaches
// the logger the server was made with, and a stop neither ends the request nor
// keeps what it logs from being written -- [stopLog] drops a line said with a
// context that is done.
func TestWhatARouteLogsIsLogged(t *testing.T) {
	x := require.New(t)

	said := &stopLog{}
	ctx, stop := context.WithCancel(log.Into(context.Background(), slog.New(said)))
	defer stop()

	held, leave := make(chan struct{}), make(chan struct{})
	h := http.NewServeMux()
	h.HandleFunc("/panics", func(w http.ResponseWriter, r *http.Request) {
		// payday's own line, of a handler that panics (`webcall.Recover`).
		res := &webcall.Response{ResponseWriter: w}
		defer webcall.Recover(r.Context(), res, "/a.Service/Get")
		panic("no")
	})
	h.HandleFunc("/held", func(w http.ResponseWriter, r *http.Request) {
		close(held)
		select {
		case <-leave:
		case <-r.Context().Done():
			webcall.Refuse(r.Context(), w, "/a.Service/Get", status.Error(codes.Canceled, "cut"))
			return
		}
		log.From(r.Context()).InfoContext(r.Context(), "a route's own")
	})

	l := listen(t)
	served := make(chan error, 1)
	go func() {
		served <- soon.Serve(ctx, serve.Plane{
			Grpc: healthy(soon),
			Http: []serve.Http{{Server: serve.NewHttp(ctx, h, nil), On: []net.Listener{l}}},
		})
	}()

	res, err := http.Get("http://" + l.Addr().String() + "/panics")
	x.NoError(err)
	res.Body.Close()
	x.Equal(http.StatusInternalServerError, res.StatusCode)
	x.Equal(1, said.about("panic"), "a handler panicked, and no log says so")

	answered := make(chan int, 1)
	go func() {
		res, err := http.Get("http://" + l.Addr().String() + "/held")
		if err != nil {
			answered <- 0
			return
		}
		res.Body.Close()
		answered <- res.StatusCode
	}()
	<-held
	stop()
	x.Eventually(func() bool { return said.about(saidStopping) == 1 }, 10*time.Second, 5*time.Millisecond)
	close(leave)
	x.Equal(http.StatusOK, <-answered, "the stop ended a request it means to let end")
	x.NoError(<-served)
	x.Equal(1, said.about("a route's own"))
}

// TestAServerAnybodyCanReachHasItsTimes: a header that does not come and a
// connection nobody asks anything on are bounded, and a body and an answer are
// not.
func TestAServerAnybodyCanReachHasItsTimes(t *testing.T) {
	x := require.New(t)

	c := &tls.Config{}
	srv := serve.NewHttp(t.Context(), http.NotFoundHandler(), c)
	x.Same(c, srv.TLSConfig)
	x.Equal(10*time.Second, srv.ReadHeaderTimeout)
	x.Equal(2*time.Minute, srv.IdleTimeout)
	x.Zero(srv.ReadTimeout, "an upload is cut")
	x.Zero(srv.WriteTimeout, "a stream is cut")

	// The bound is on the header and not on what comes after it.
	srv = serve.NewHttp(t.Context(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(w, r.Body)
	}), nil)
	srv.ReadHeaderTimeout = 200 * time.Millisecond
	l := listen(t)
	go srv.Serve(l)
	defer srv.Close()

	half, err := net.Dial("tcp", l.Addr().String())
	x.NoError(err)
	defer half.Close()
	_, err = io.WriteString(half, "GET / HTTP/1.1\r\nHost: a\r\n")
	x.NoError(err)
	x.NoError(half.SetReadDeadline(time.Now().Add(10 * time.Second)))
	_, err = io.Copy(io.Discard, half)
	var late net.Error
	x.False(errors.As(err, &late) && late.Timeout(), "a header that never ends keeps its connection")

	r, w := io.Pipe()
	go func() {
		time.Sleep(2 * srv.ReadHeaderTimeout)
		_, _ = io.WriteString(w, "late")
		w.Close()
	}()
	res, err := http.Post("http://"+l.Addr().String(), "text/plain", r)
	x.NoError(err)
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	x.NoError(err)
	x.Equal("late", string(b))
}
