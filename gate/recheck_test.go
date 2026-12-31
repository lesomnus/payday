package gate_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lesomnus/otx/log"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/auth/authsession"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/gate"
	"github.com/lesomnus/payday/pderr"
)

// Every test here runs in a bubble of `synctest`, which fails one that returns
// with a goroutine still running: that a stream which ended leaves no timer
// behind it is held by each of them.

const watchMethod = "/app.RobotService/Watch"

// arrived is a stream as an interceptor is handed one.
type arrived struct {
	grpc.ServerStream
	ctx context.Context
}

func (s arrived) Context() context.Context { return s.ctx }

// asks is what a stream is asked about with, each part of it replaceable while
// a stream is open, and how often it was asked.
type asks struct {
	handle  atomic.Pointer[auth.HandlerFunc]
	resolve atomic.Pointer[auth.ResolverFunc]
	may     atomic.Pointer[func(context.Context) error]
	public  auth.Public
	n       atomic.Int32
	log     bytes.Buffer
}

func newAsks() *asks {
	v := &asks{}
	v.handles(func(context.Context) (auth.Identity, error) {
		return auth.Identity{Id: actor.String(), Grant: frame.Whole()}, nil
	})
	v.resolves(func(context.Context, auth.Identity) (*frame.Frame, error) {
		return frame.New(actor, acme, frame.Grant{}), nil
	})
	v.allows(func(context.Context) error { return nil })
	return v
}

func (a *asks) handles(f auth.HandlerFunc)               { a.handle.Store(&f) }
func (a *asks) resolves(f auth.ResolverFunc)             { a.resolve.Store(&f) }
func (a *asks) allows(f func(ctx context.Context) error) { a.may.Store(&f) }

func (a *asks) May(ctx context.Context, _ gate.Call) error { return (*a.may.Load())(ctx) }
func (a *asks) Where(context.Context, gate.Call) (frame.Tenants, error) {
	return frame.Only(acme), nil
}

// open serves a stream until its context ends, or for `d`, and answers with
// how long it was open and what it ended with.
func (a *asks) open(ctx context.Context, d time.Duration) (time.Duration, error) {
	h := auth.HandlerFunc(func(ctx context.Context) (auth.Identity, error) {
		a.n.Add(1)
		return (*a.handle.Load())(ctx)
	})
	r := auth.ResolverFunc(func(ctx context.Context, id auth.Identity) (*frame.Frame, error) {
		return (*a.resolve.Load())(ctx, id)
	})
	ctx = log.Into(ctx, slog.New(slog.NewTextHandler(&a.log, nil)))

	at := time.Now()
	err := gate.Recheck("app", time.Minute, h, r, a.public, a)(nil, arrived{ctx: ctx},
		&grpc.StreamServerInfo{FullMethod: watchMethod},
		func(_ any, ss grpc.ServerStream) error {
			select {
			case <-ss.Context().Done():
				return ss.Context().Err()
			case <-time.After(d):
				return nil
			}
		})
	synctest.Wait()

	return time.Since(at), err
}

// lines is how many lines of the log hold `s`.
func (a *asks) lines(s string) int { return strings.Count(a.log.String(), s) }

func bubble(t *testing.T, name string, f func(t *testing.T, x *require.Assertions)) {
	t.Run(name, func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) { f(t, require.New(t)) })
	})
}

func TestRecheckOfASession(t *testing.T) {
	signedIn := func(t *testing.T, x *require.Assertions) (*authsession.Sessions, *asks, authsession.Session, context.Context) {
		s := authsession.New(authsession.NewMemStore(), authsession.WithIdle(30*time.Minute))
		v, cookie, err := s.Mint(t.Context(), authsession.Session{Id: actor.String(), Grant: frame.Whole()})
		x.NoError(err)
		a := newAsks()
		a.handles(s.Handler().Handle)

		return s, a, v, metadata.NewIncomingContext(t.Context(), metadata.Pairs("cookie", cookie.String()))
	}

	bubble(t, "one revoked ends the stream, within an interval", func(t *testing.T, x *require.Assertions) {
		s, a, v, ctx := signedIn(t, x)
		time.AfterFunc(150*time.Second, func() { s.End(ctx, v.Key) })

		took, err := a.open(ctx, time.Hour)
		x.Equal(codes.Unauthenticated, status.Code(err), "%v", err)
		x.Equal(3*time.Minute, took)
		x.Equal(1, a.lines("an open stream is ended"))
		x.Zero(a.lines("msg=authenticated"), "a line for every asking")
	})

	// Whatever the handler of the calls is made of, it is the one asked with.
	for _, tc := range []struct {
		name string
		of   func(s *authsession.Sessions) auth.Handler
	}{
		{"alone", func(s *authsession.Sessions) auth.Handler { return s.Handler() }},
		{"in a Seq", func(s *authsession.Sessions) auth.Handler { return auth.Seq(auth.MTls(), s.Handler()) }},
		{"behind a wrapper", func(s *authsession.Sessions) auth.Handler {
			h := auth.Seq(s.Handler(), auth.MTls())
			return auth.HandlerFunc(func(ctx context.Context) (auth.Identity, error) { return h.Handle(ctx) })
		}},
		{"read by a handler of the app's", func(s *authsession.Sessions) auth.Handler {
			return auth.HandlerFunc(func(ctx context.Context) (auth.Identity, error) {
				v, err := s.Read(ctx, s.KeyOf(metadata.ValueFromIncomingContext(ctx, "cookie")))
				return auth.Identity{Id: v.Id, Grant: v.Grant}, err
			})
		}},
		{"asked with Recheck", func(s *authsession.Sessions) auth.Handler { return s.Recheck() }},
	} {
		bubble(t, "one nobody uses runs out at its own idle deadline, "+tc.name, func(t *testing.T, x *require.Assertions) {
			s, a, _, ctx := signedIn(t, x)
			a.handles(tc.of(s).Handle)

			took, err := a.open(ctx, 2*time.Hour)
			x.Equal(codes.Unauthenticated, status.Code(err), "%v", err)
			x.Equal(30*time.Minute, took, "asking kept it alive")
		})
	}

	bubble(t, "a call made meanwhile is use", func(t *testing.T, x *require.Assertions) {
		s, a, _, ctx := signedIn(t, x)
		time.AfterFunc(20*time.Minute, func() { _, _ = s.Handler().Handle(ctx) })

		took, err := a.open(ctx, 2*time.Hour)
		x.Equal(codes.Unauthenticated, status.Code(err), "%v", err)
		x.Equal(50*time.Minute, took)
	})
}

func TestRecheckEndsAStreamWithWhatACallWouldBeAnswered(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(a *asks)
		code   codes.Code
		reason pderr.Reason
	}{
		{"a token nothing holds any more", func(a *asks) {
			a.handles(func(context.Context) (auth.Identity, error) { return auth.Identity{}, auth.ErrUnknownToken })
		}, codes.Unauthenticated, pderr.UnknownToken},
		{"a credential that ran out", func(a *asks) {
			a.handles(func(context.Context) (auth.Identity, error) {
				return auth.Identity{Id: actor.String(), Grant: frame.Whole(), DateExpired: time.Now()}, nil
			})
		}, codes.Unauthenticated, pderr.CredentialExpired},
		{"a holder who is not here any more", func(a *asks) {
			a.resolves(func(context.Context, auth.Identity) (*frame.Frame, error) {
				return nil, fmt.Errorf("%w: disabled", auth.ErrNoCredential)
			})
		}, codes.Unauthenticated, ""},
		{"a grant narrowed to another method", func(a *asks) {
			a.handles(func(context.Context) (auth.Identity, error) {
				return auth.Identity{Id: actor.String(), Grant: frame.Whole().To("/app.RobotService/Get")}, nil
			})
		}, codes.PermissionDenied, pderr.MethodNotGranted},
		{"a policy that says no", func(a *asks) {
			a.allows(func(context.Context) error { return status.Error(codes.PermissionDenied, "not any more") })
		}, codes.PermissionDenied, ""},
	} {
		bubble(t, tc.name, func(t *testing.T, x *require.Assertions) {
			a := newAsks()
			time.AfterFunc(90*time.Second, func() { tc.change(a) })

			took, err := a.open(t.Context(), time.Hour)
			x.Equal(tc.code, status.Code(err), "%v", err)
			x.Equal(tc.reason, pderr.ReasonOf(err))
			x.Equal(2*time.Minute, took)
		})
	}
}

// TestRecheckThatCannotAskEndsNothing: an outage from the second asking to the
// fifth leaves the stream open, is said once and not once an asking, and does
// not keep the refusal after it from being heard.
func TestRecheckThatCannotAskEndsNothing(t *testing.T) {
	const (
		silent = "it is left open"
		heard  = "could be asked about again"
	)
	hangs := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }

	for _, tc := range []struct {
		name string
		away func(a *asks)
	}{
		{"a credential's store", func(a *asks) {
			a.handles(func(context.Context) (auth.Identity, error) {
				return auth.Identity{}, fmt.Errorf("%w: dial tcp: refused", auth.ErrUnavailable)
			})
		}},
		{"a handler that never answers", func(a *asks) {
			a.handles(func(ctx context.Context) (auth.Identity, error) { return auth.Identity{}, hangs(ctx) })
		}},
		{"a resolver's database", func(a *asks) {
			a.resolves(func(context.Context, auth.Identity) (*frame.Frame, error) {
				return nil, errors.New("dial tcp: refused")
			})
		}},
		{"a resolver's server without the method", func(a *asks) {
			a.resolves(func(context.Context, auth.Identity) (*frame.Frame, error) {
				return nil, status.Error(codes.Unimplemented, "unknown method")
			})
		}},
		{"a policy", func(a *asks) {
			a.allows(func(context.Context) error { return errors.New("dial tcp: refused") })
		}},
		{"a policy that calls the deadline a refusal", func(a *asks) {
			a.allows(func(ctx context.Context) error {
				return status.Error(codes.PermissionDenied, hangs(ctx).Error())
			})
		}},
		{"a policy that panics", func(a *asks) {
			a.allows(func(context.Context) error { panic("a bug") })
		}},
	} {
		bubble(t, tc.name, func(t *testing.T, x *require.Assertions) {
			a, back := newAsks(), newAsks()
			time.AfterFunc(90*time.Second, func() { tc.away(a) })
			time.AfterFunc(330*time.Second, func() {
				a.handle.Store(back.handle.Load())
				a.resolve.Store(back.resolve.Load())
				a.may.Store(back.may.Load())
			})
			time.AfterFunc(570*time.Second, func() {
				a.allows(func(context.Context) error { return status.Error(codes.PermissionDenied, "no") })
			})

			took, err := a.open(t.Context(), time.Hour)
			x.Equal(codes.PermissionDenied, status.Code(err), "%v", err)
			x.Equal(10*time.Minute, took)
			x.Equal(1, a.lines(silent), a.log.String())
			x.Equal(1, a.lines(heard), a.log.String())
		})
	}
}

func TestRecheckLeavesAlone(t *testing.T) {
	refusing := func() *asks {
		a := newAsks()
		a.handles(func(context.Context) (auth.Identity, error) { return auth.Identity{}, auth.ErrNoCredential })

		return a
	}

	bubble(t, "a public method", func(t *testing.T, x *require.Assertions) {
		a := refusing()
		a.public = func(m string) bool { return m == watchMethod }

		took, err := a.open(t.Context(), time.Hour)
		x.NoError(err)
		x.Equal(time.Hour, took)
		x.Zero(a.n.Load())
	})

	bubble(t, "a call from inside the process", func(t *testing.T, x *require.Assertions) {
		a := refusing()

		_, err := a.open(frame.Into(t.Context(), frame.New(actor, acme, frame.Whole())), time.Hour)
		x.NoError(err)
		x.Zero(a.n.Load())
	})

	bubble(t, "a stream that ended by itself", func(t *testing.T, x *require.Assertions) {
		a := newAsks()

		_, err := a.open(t.Context(), 150*time.Second)
		x.NoError(err)
		x.EqualValues(2, a.n.Load())
		time.Sleep(time.Hour)
		x.EqualValues(2, a.n.Load(), "it was asked about after it ended")
	})

	bubble(t, "a stream its caller left", func(t *testing.T, x *require.Assertions) {
		ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
		defer cancel()

		_, err := newAsks().open(ctx, time.Hour)
		x.ErrorIs(err, context.DeadlineExceeded, "it was answered for as one that was ended")
	})
}

func TestRecheckIsRefusedAsTheChainIsBuilt(t *testing.T) {
	x := require.New(t)
	a := newAsks()
	h, r := *a.handle.Load(), *a.resolve.Load()

	x.Panics(func() { gate.Recheck("app", 0, h, r, nil, nil) })
	x.Panics(func() { gate.Recheck("", time.Minute, h, r, nil, nil) })
	x.PanicsWithValue(auth.ErrNoHandler, func() { gate.Recheck("app", time.Minute, nil, r, nil, nil) })
}
