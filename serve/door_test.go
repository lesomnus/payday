package serve_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/lesomnus/otx/log"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/access"
	"github.com/lesomnus/payday/serve"
)

// door is a plane that is HTTP alone, served until `stop`.
type door struct {
	at     string
	said   *stopLog
	stop   func()
	served chan error
}

func opens(t *testing.T, h http.Handler, w *access.Writer, more ...serve.Plane) *door {
	t.Helper()

	l := listen(t)
	v := &door{at: "http://" + l.Addr().String(), said: &stopLog{}, served: make(chan error, 1)}
	ctx, stop := context.WithCancel(log.Into(context.Background(), slog.New(v.said)))
	t.Cleanup(stop)
	v.stop = stop
	go func() {
		v.served <- soon.Serve(ctx, append(more, serve.Plane{
			Http:   []serve.Http{{Server: serve.NewHttp(ctx, h, nil), On: []net.Listener{l}}},
			Access: w,
		})...)
	}()

	return v
}

func (v *door) ended(t *testing.T) {
	t.Helper()

	select {
	case err := <-v.served:
		require.NoError(t, err)
	case <-time.After(soon.Limit() + stopSlack):
		require.FailNow(t, "the server was told to stop, and goes on")
	}
}

// TestADoorThatIsHttpAlone: a plane with no gRPC server, by itself and beside
// one that has one, answers what it was answering and is stopped.
func TestADoorThatIsHttpAlone(t *testing.T) {
	for _, tc := range []struct {
		name string
		more func(t *testing.T) []serve.Plane
	}{
		{"by itself", func(*testing.T) []serve.Plane { return nil }},
		{"beside a gRPC server", func(t *testing.T) []serve.Plane {
			return []serve.Plane{{Grpc: healthy(soon), On: []net.Listener{listen(t)}}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)

			held, leave := make(chan struct{}), make(chan struct{})
			v := opens(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(held)
				<-leave
				_, _ = io.WriteString(w, "answered")
			}), nil, tc.more(t)...)

			body := make(chan string, 1)
			go func() {
				res, err := http.Get(v.at)
				if err != nil {
					body <- err.Error()
					return
				}
				defer res.Body.Close()
				b, _ := io.ReadAll(res.Body)
				body <- string(b)
			}()
			<-held
			v.stop()
			refuses(t, v.at[len("http://"):], "the door goes on taking connections")
			close(leave)
			x.Equal("answered", <-body, "the request was cut")
			v.ended(t)
			x.Zero(v.said.about(saidCut))
		})
	}
}

// TestACutHandlerIsLetEnd: what was cut has [serve.CutGrace], as a gRPC call
// has, so what it read last is on the record; and one that does not look at its
// context is not waited for past it.
func TestACutHandlerIsLetEnd(t *testing.T) {
	t.Run("one that ends", func(t *testing.T) {
		x := require.New(t)

		wrote := make(chan string, 1)
		w := &access.Writer{Sink: func(_ context.Context, rs []access.Record) error {
			wrote <- rs[0].Action
			return nil
		}}
		v := opens(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			_ = http.NewResponseController(rw).Flush()
			<-r.Context().Done()
			// What it does on its way out takes it a moment.
			time.Sleep(soon.CutGrace / 3)
			w.Queue(access.Record{Action: "the last it read"})
		}), w)

		res, err := http.Get(v.at)
		x.NoError(err)
		defer res.Body.Close()
		v.stop()
		v.ended(t)
		x.Equal(1, v.said.about(saidCut))
		select {
		case got := <-wrote:
			x.Equal("the last it read", got)
		default:
			x.FailNow("the server returned before the handler it cut had ended")
		}
	})
	t.Run("one that does not", func(t *testing.T) {
		x := require.New(t)

		never := make(chan struct{})
		t.Cleanup(func() { close(never) })
		v := opens(t, http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
			_ = http.NewResponseController(rw).Flush()
			<-never
		}), nil)

		res, err := http.Get(v.at)
		x.NoError(err)
		defer res.Body.Close()
		v.stop()
		v.ended(t)
		x.Equal(1, v.said.about(saidCut))
	})
}

// TestADoorsHandlerHasTheWholeWriter: asked of the writer itself, as a library
// that upgrades a connection does, and not through [http.ResponseController].
func TestADoorsHandlerHasTheWholeWriter(t *testing.T) {
	x := require.New(t)

	v := opens(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, flushes := w.(http.Flusher)
		_, reads := w.(io.ReaderFrom)
		h, hijacks := w.(http.Hijacker)
		if !flushes || !reads || !hijacks {
			http.Error(w, "something is hidden", http.StatusInternalServerError)
			return
		}
		c, _, err := h.Hijack()
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = io.WriteString(c, "HTTP/1.1 204 No Content\r\nConnection: close\r\n\r\n")
	}), nil)
	res, err := http.Get(v.at)
	x.NoError(err)
	res.Body.Close()
	x.Equal(http.StatusNoContent, res.StatusCode)
	v.stop()
	v.ended(t)
}

// TestTheLastListenerOfADoorThatFails: as [TestTheLastListenerThatFails] has it
// of a server reached over HTTP alone: a door goes on while a listener answers,
// and ends with the failure of the last. Beside a gRPC server that answers there
// is a rest, and it goes on.
func TestTheLastListenerOfADoorThatFails(t *testing.T) {
	x := require.New(t)

	server := func(l net.Listener, with <-chan error) serve.Http {
		return serve.Http{Server: &http.Server{Handler: http.NotFoundHandler()}, On: []net.Listener{failing{l, with}}}
	}
	first, last := make(chan error, 1), make(chan error, 1)
	said := &stopLog{}
	ctx := log.Into(t.Context(), slog.New(said))
	served := make(chan error, 1)
	go func() {
		served <- soon.Serve(ctx, serve.Plane{Http: []serve.Http{server(listen(t), first)}}, serve.Plane{Http: []serve.Http{server(listen(t), last)}})
	}()

	first <- errors.New("one of two fell")
	x.Eventually(func() bool { return said.about("http") == 1 }, 10*time.Second, 10*time.Millisecond)
	select {
	case err := <-served:
		x.FailNow("the server ended with a listener left", "%v", err)
	case <-time.After(100 * time.Millisecond):
	}
	fell := errors.New("fell over")
	last <- fell
	select {
	case err := <-served:
		x.ErrorIs(err, fell)
	case <-time.After(soon.Limit() + stopSlack):
		x.FailNow("no listener is left, and the server goes on")
	}

	// The door of an app that has a gRPC server too.
	page, l := make(chan error, 1), listen(t)
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		served <- soon.Serve(ctx, serve.Plane{Grpc: healthy(soon), On: []net.Listener{l}}, serve.Plane{Http: []serve.Http{server(listen(t), page)}})
	}()
	page <- errors.New("the door's fell")
	x.Eventually(func() bool { return said.about("http") == 3 }, 10*time.Second, 10*time.Millisecond)
	holds(t, l.Addr().String())
	stop()
	select {
	case err := <-served:
		x.NoError(err, "what the log said while the rest went on is what the stop is answered with")
	case <-time.After(soon.Limit() + stopSlack):
		x.FailNow("the server was told to stop, and goes on")
	}
}
