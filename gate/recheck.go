package gate

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/lesomnus/otx/log"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/grpcx"
)

// Recheck asks again, every so often, whether the caller of an open stream may
// still have it, and ends the stream when they may not.
//
// A call carries its credential every time, so whoever was stopped is refused
// at the next one. A stream carries one once, as it opens, and a Watch is then
// served until somebody hangs up or the credential's own expiry comes: a
// session signed out, a key revoked and a role taken away all leave it open.
// This is what bounds that, to one interval.
//
// It is installed **in front of** [auth.InterceptorStream] and is given what
// that and [Interceptor] are, since it asks what they asked of the request as
// it arrived:
//
//	WithStream(gate.Recheck(pd.App, time.Minute, again, r, public, policy)).
//	WithStream(auth.InterceptorStream(pd.App, h, r, public)).
//
// An empty `app`, a nil `h` and an interval that is not positive panic as the
// chain is built.
//
// # What it asks
//
// The credential, by `h` and `r`, with everything [auth.InterceptorStream]
// holds it to -- its expiry, its tenant, its grant, a presence -- and then
// [Decide] for the method.
//
// `h` is a handler that does **not** count being asked as use. For a session
// that is `Sessions.Recheck()` and not `Sessions.Handler()`: asked with the
// second, a tab nobody is looking at renews its own idle deadline and is signed
// in for as long as it is open. A header, a certificate and a bearer token have
// no such clock, and the handler that reads them for a call is the one for this.
//
// The method alone is decided. There is no request here, so a policy that reads
// one, from a layer or an interceptor of the app's, is not asked again. Nor is
// a stream changed by what is found: it goes on with the frame it opened with,
// so a caller who may still call the method but now sees fewer tenants sees
// those they saw until they open it again.
//
// # What ends a stream
//
// A refusal ([IsRefusal]), and the stream ends with what a call made now would
// be answered: Unauthenticated for a credential that is no good any more, with
// payday's reason where there is one, and for a method that is now refused the
// PermissionDenied of the grant or whatever the policy said. The handler learns
// it as it learns of an expiry, by its context ending.
//
// **A server that could not be asked ends nothing**, whatever could not be: the
// session store, the resolver's database, the policy. The stream is asked about
// again at the next interval, and one asking is given an interval to answer in.
// Read as a refusal, an outage would close every stream there is and send every
// client to sign in again over something none of them did. Each stream says on
// the log that it could not be asked about, once, and once more when it could.
//
// Unimplemented is a refusal from a policy and not from a handler or a resolver,
// where it is a server they asked that does not have the method: `auth` reads
// it so too.
//
// # What it leaves alone
//
// A public method, which nobody can be stopped from calling, whoever they are;
// and a call from inside this process, which has its frame already and was
// vouched for where it came in.
//
// # What it costs
//
// A timer, a goroutine and one asking per stream per interval, and nothing is
// shared between two streams of one caller: with [auth.Remote] an asking is an
// introspection. A stream is ended up to an interval late.
func Recheck(app string, every time.Duration, h auth.Handler, r auth.Resolver, public auth.Public, p Policy) grpc.StreamServerInterceptor {
	if every <= 0 {
		panic("gate: Recheck asks on an interval, and was given none")
	}
	// Built for its panics alone: what it refuses to be built with is refused
	// now, and not in a goroutine of the first stream.
	auth.InterceptorStream(app, h, r, public)

	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		if _, ok := frame.From(ss.Context()); ok || (public != nil && public(info.FullMethod)) {
			return handler(srv, ss)
		}

		ctx, cancel := context.WithCancelCause(ss.Context())
		defer cancel(nil)

		ss = grpcx.StreamWithContext(ss, ctx)
		go func() {
			t := time.NewTicker(every)
			defer t.Stop()

			unanswered := false
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}

				err, why := askAgain(app, every, h, r, p, ss, info)
				if ctx.Err() != nil {
					return
				}

				switch l := log.From(ctx); {
				case err == nil:
					if unanswered {
						l.InfoContext(ctx, "an open stream's caller could be asked about again")
					}
					unanswered = false

				case IsRefusal(err):
					l.InfoContext(ctx, "an open stream is ended: its caller may not have it any more", slog.Any("error", why))
					cancel(stopped{err})
					return

				default:
					if !unanswered {
						l.ErrorContext(ctx, "could not say whether an open stream's caller may still have it; it is left open", slog.Any("error", why))
					}
					unanswered = true
				}
			}
		}()

		err := handler(srv, ss)
		var v stopped
		if errors.As(context.Cause(ctx), &v) {
			return v.error
		}

		return err
	}
}

// stopped is the cause a stream's context ends with when [Recheck] ends it. It
// does not unwrap, so that nothing behind takes it for a cause of its own.
type stopped struct{ error }

// askAgain is one asking: nil for a caller who may still have the stream, an
// error [IsRefusal] says is one for a caller who may not, and any other for an
// asking nobody answered. `why` is that error as whoever was asked said it,
// for the log.
//
// `auth`'s own interceptor is what asks, rather than a second reading of what
// makes a credential good. It is written for a call, though, and says a line of
// each: that it was authenticated, or what failed. Those are kept off the log
// here, where they would be said of every stream at every interval, and what
// the app's own code writes is not.
func askAgain(app string, within time.Duration, h auth.Handler, r auth.Resolver, p Policy, ss grpc.ServerStream, info *grpc.StreamServerInfo) (err error, why error) {
	ctx, cancel := context.WithTimeout(ss.Context(), within)
	defer cancel()

	l := log.From(ctx)
	door := auth.InterceptorStream(app,
		auth.HandlerFunc(func(ctx context.Context) (auth.Identity, error) {
			v, err := h.Handle(log.Into(ctx, l))
			why = err

			return v, err
		}),
		auth.ResolverFunc(func(ctx context.Context, id auth.Identity) (*frame.Frame, error) {
			v, err := r.Resolve(log.Into(ctx, l), id)
			why = err

			return v, err
		}),
		nil,
	)

	// Recovered here, since this is not the goroutine the chain recovers: a
	// policy that panics fails a call, and would end the process.
	decided := false
	err = grpcx.RecoverStream()(nil, grpcx.StreamWithContext(ss, ctx), info, func(_ any, ss grpc.ServerStream) error {
		quiet := log.Into(ctx, slog.New(slog.DiscardHandler))

		return door(nil, grpcx.StreamWithContext(ss, quiet), info, func(_ any, ss grpc.ServerStream) error {
			decided = true
			_, err := Decide(log.Into(ss.Context(), l), p, info.FullMethod)

			return err
		})
	})
	if err == nil {
		return nil, nil
	}
	if why == nil {
		why = err
	}
	if ctx.Err() != nil {
		// Whatever was made of it, it was made of a context that had ended.
		return status.FromContextError(ctx.Err()).Err(), why
	}
	if !decided && status.Code(err) == codes.Unimplemented {
		return status.Error(codes.Unavailable, "could not ask who is calling"), why
	}

	return err, why
}
