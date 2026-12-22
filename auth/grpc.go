package auth

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/lesomnus/otx/log"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/grpcx"
	"github.com/lesomnus/payday/pderr"
)

// Public reports whether a method is served without asking who is calling.
//
// Without asking, and not without knowing: a caller who carried a credential
// is served as whoever it names, so a method here may answer differently to
// somebody than to nobody. What it does not do is refuse over one. A credential
// that is no good is nobody here, where anywhere else it is Unauthenticated --
// the reason is beside the branch in the interceptor, and the caller it is for
// is a browser whose session ran out.
type Public func(method string) bool

// PublicDefault is what is answered to anyone: whether the server is up, and
// what it offers. Neither says anything about what is in it.
func PublicDefault(method string) bool {
	return strings.HasPrefix(method, "/grpc.health.v1.Health/") ||
		strings.HasPrefix(method, "/grpc.reflection.")
}

// Interceptor works out who is calling and puts it in the frame of the
// request, so that everything behind it can ask rather than work it out again.
//
// It is the two shapes and the option pair, as [grpcx.Recover] and
// [grpcx.Closed] are: a server takes options, and a [grpcx.Chain] -- what the
// wasm server is built from -- takes the interceptors themselves.
//
// # Which app
//
// `app` is the app this chain serves, by its proto package: the generated
// `pd.App`, the name `pdcmd.NewIn` takes. Every frame made here says it is of
// that app ([frame.Frame.App]), and another app's servers in the same process
// read it as no frame ([frame.For]) -- so a handler of this app that calls
// another app's server in Go with its own context does not make that app act
// as the person signed in here (`docs/guide/packages.md` §3).
//
// And every call it lets through, framed or not, is said to be that app's
// ([frame.Serving]): what the call carries for the app besides its frame --
// its access record's call, its reason, what it wrote -- is that app's, and
// another app's servers read a context of it with none of that either.
//
// It is an argument and not an option because there is nothing safe for it
// to default to: a chain that recorded no app would make frames every app
// reads as its own, which is the thing it is for. An empty one panics as the
// chain is built.
func Interceptor(app string, h Handler, r Resolver, public Public) []grpc.ServerOption {
	return []grpc.ServerOption{
		grpc.ChainUnaryInterceptor(InterceptorUnary(app, h, r, public)),
		grpc.ChainStreamInterceptor(InterceptorStream(app, h, r, public)),
	}
}

// InterceptorUnary is [Interceptor] for a call.
func InterceptorUnary(app string, h Handler, r Resolver, public Public) grpc.UnaryServerInterceptor {
	of := authenticate(app, h, r, public)

	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		message, _ := req.(proto.Message)
		ctx = context.WithValue(ctx, authenticationCallKey{}, authenticationCall{method: info.FullMethod, request: message})
		// A credential's expiry needs nothing here. Every call carries one and
		// is read again, so an expired one is refused by whatever answers
		// [TokenStore.Lookup] -- which is where an expiry is known and where
		// revocation is too.
		ctx, _, err := of(ctx, info.FullMethod)
		if err != nil {
			return nil, err
		}

		return handler(frame.Serving(ctx, app), req)
	}
}

// ErrExpired is a stream that outlived the credential it was opened with.
//
// Unauthenticated, and that is the answer that makes the recovery work: a
// client told this goes and gets another credential and opens the stream again,
// and a fresh Watch begins with everything that matches now. So an expiry
// recovers down the same road a disconnection does, which is a road that had to
// exist anyway.
var ErrExpired = errors.New("the credential this stream was opened with has expired")

// ErrChanged asks a stream to authenticate again after its credential or
// authorization configuration was replaced.
var ErrChanged = errors.New("the credential or its authorization changed; reconnect")

// InterceptorStream is [InterceptorUnary] for a stream, plus the one thing a
// stream needs and a call does not.
//
// # Why a stream is cut
//
// A call carries its credential every time, so an expiry is enforced by not
// being renewed: the next call is refused. A stream carries one **once**, at
// the handshake, and is then served for as long as it stays open -- which for a
// Watch is until somebody hangs up. Without this, a token with a ten-minute
// life is a stream that runs for a week.
//
// It matters more with a browser than it looks. Over HTTP/2 a credential rides
// in per-call metadata; over a WebSocket the browser puts the cookie on the
// handshake and never again, so **identity is per connection rather than per
// call** and there is no next call to refuse.
//
// Of the two ways to handle that -- cut the connection, or re-check
// periodically -- this cuts. `Watch` is already built so that a client which
// was cut off reconnects and is sent what matches now, so an expiry travels a
// road that exists. Re-checking would be a second road to the same place.
func InterceptorStream(app string, h Handler, r Resolver, public Public) grpc.StreamServerInterceptor {
	of := authenticate(app, h, r, public)

	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		ctx := context.WithValue(ss.Context(), authenticationCallKey{}, authenticationCall{method: info.FullMethod})
		ctx, id, err := of(ctx, info.FullMethod)
		if err != nil {
			return err
		}
		ctx = frame.Serving(ctx, app)

		expires := id.DateExpired
		var presenceChanged <-chan struct{}
		if f, ok := frame.From(ctx); ok && f.Caller != nil {
			if !f.PresenceExpires.IsZero() && (expires.IsZero() || f.PresenceExpires.Before(expires)) {
				expires = f.PresenceExpires
			}
			presenceChanged = f.PresenceChanged
		}
		if !expires.IsZero() {
			// Cancelled with a cause rather than given a deadline, so that a
			// stream cut for this is told apart from one that ran out of the
			// time its caller asked for. The two want different answers: get
			// another credential, or ask for longer.
			var cancel context.CancelCauseFunc
			ctx, cancel = context.WithCancelCause(ctx)
			defer cancel(nil)

			t := time.AfterFunc(time.Until(expires), func() { cancel(ErrExpired) })
			defer t.Stop()
		}
		for _, changed := range []<-chan struct{}{id.Changed, presenceChanged} {
			if changed != nil {
				var cancel context.CancelCauseFunc
				ctx, cancel = context.WithCancelCause(ctx)
				defer cancel(nil)
				done := make(chan struct{})
				defer close(done)
				watched := ctx
				go func() {
					select {
					case <-changed:
						cancel(ErrChanged)
					case <-watched.Done():
					case <-done:
					}
				}()
			}
		}
		err = handler(srv, grpcx.StreamWithContext(ss, ctx))
		if errors.Is(context.Cause(ctx), ErrExpired) {
			return pderr.Refusef(pderr.CredentialExpired, "%s", ErrExpired)
		}
		if errors.Is(context.Cause(ctx), ErrChanged) {
			return pderr.Refusef(pderr.CredentialChanged, "%s", ErrChanged)
		}

		return err
	}
}

// authenticate is what both shapes of [Interceptor] do: the context a call is
// served with, once whoever is calling has been worked out.
//
// A call that already has a frame of this app is left alone. That is a call
// that did not come in over the wire - one server calling another in the same
// process - and it was vouched for when it did come in. One with a frame of no
// app, built by hand, is left alone too ([frame.For]).
//
// One with a frame of **another** app is a call nobody vouched for here: that
// app's chain read the credential, and what is in the context besides -- the
// metadata of the request that app was serving -- is not a call to this one.
// So its frame is taken off and nothing is read in its place: a public method
// is served to it as nobody, and any other is refused.
func authenticate(app string, h Handler, r Resolver, public Public) func(ctx context.Context, method string) (context.Context, Identity, error) {
	if app == "" {
		panic("auth: an interceptor serves one app, and was told none: give it the app's proto package, `pd.App`")
	}
	if public == nil {
		public = func(string) bool { return false }
	}

	return func(ctx context.Context, method string) (context.Context, Identity, error) {
		if f, ok := frame.From(ctx); ok {
			if g := f.App(); g != "" && g != app {
				if public(method) {
					return frame.Without(ctx), Identity{}, nil
				}

				return nil, Identity{}, status.Error(codes.Unauthenticated, "who is asking?")
			}

			return ctx, Identity{}, nil
		}

		id, err := h.Handle(ctx)
		if err != nil && ctx.Err() != nil {
			// The context ended while the credential was looked at, and
			// whatever the handler made of that is not the answer: not a bad
			// credential (Unauthenticated), not a store that is down
			// (Unavailable), and on a method open to anybody not a call to
			// serve as nobody. Nothing here wrote a record of a handler's
			// failure before, for either end, and nothing does. See [left].
			return nil, Identity{}, left(ctx)
		}
		if err == nil {
			select {
			case <-id.Changed:
				return nil, Identity{}, pderr.Refusef(pderr.CredentialChanged, "%s", ErrChanged)
			default:
			}
			f, err := r.Resolve(ctx, id)
			if err != nil && ctx.Err() != nil {
				// A resolver's read the context interrupted: answered as the
				// context's, and recorded as [resolveFailed] records it only
				// for a deadline that passed. See [left].
				if errors.Is(ctx.Err(), context.DeadlineExceeded) && !errors.Is(err, ErrNoCredential) {
					unresolved(ctx, err)
				}
				return nil, Identity{}, left(ctx)
			}
			if err == nil {
				if f == nil {
					// A resolver that answered with nothing and no error. A
					// nil frame in the context reads as a frame that is there
					// and says nothing, which is worse than none: everything
					// behind it stops asking whether there is one.
					return nil, Identity{}, status.Error(codes.Internal, "the resolver answered with neither a frame nor an error")
				}
				if f.Delegated && f.Caller == nil {
					// Delegated to nobody. Served, it would be a direct call
					// that the gate reads as one anyway -- but it is a resolver
					// that believes it built a represented frame and did not,
					// and the trail would then say nothing of the agent it
					// meant. Refused as the answer above is: the resolver's
					// mistake, not the caller's.
					return nil, Identity{}, status.Error(codes.Internal, "the resolver answered with a delegated frame and no caller")
				}

				// A credential that said which tenant holds the actor is
				// checked against the tenant that does, and this is the only
				// place both are in hand: a handler has the claim and has read
				// nothing, a resolver has the row and was asked a different
				// question. See [Identity.TenantId].
				//
				// Refused rather than narrowed to what the credential said.
				// Disagreeing about who holds somebody is not an attenuation --
				// there is no smaller answer that is still true -- and one of
				// the two is wrong in a way that wants looking at.
				principal := f.Principal()
				if f.Caller != nil {
					principal = *f.Caller
				}
				if id.TenantId != "" && id.TenantId != principal.Tenant.String() {
					log.From(ctx).WarnContext(ctx, "credential names the wrong tenant",
						slog.String("auth.method", id.Method),
						slog.String("actor.id", f.Actor.String()),
						slog.String("actor.tenant", f.Tenant.String()),
						slog.String("credential.tenant", id.TenantId),
					)

					return nil, Identity{}, status.Error(codes.Unauthenticated,
						"this credential names a tenant that does not hold the actor it names")
				}

				// Who called what, for every RPC there is -- the reads that
				// leave no other trace included. Which RPC is not said here:
				// `grpcx.Log` puts the service and the method on the logger
				// every line of a call is written with, so this one carries
				// them without asking, as does everything a handler writes.
				//
				// The identifiers are the ones that came back, and not the
				// name the caller wrote: what is worth recording is who the
				// request was served as.
				//
				// **Info, and it was Debug.** Every way of failing here is
				// already `Warn` or `Error`, so at Debug a deployment kept
				// every refusal and no success -- which is backwards for the
				// question this line exists to answer. What an investigation
				// asks first is who actually got in, and a level most
				// deployments turn off is not where that belongs.
				//
				// It is a log and not an audit row, and the difference is
				// delivery rather than the word: a trail row is bound to the
				// transaction it describes, and there is no transaction here
				// because nothing changed.
				//
				// What a deployment does with it is a pipeline it configures --
				// a synchronous processor is a setting rather than a property
				// logs lack, and where the records land decides whether their
				// subject can delete them. Neither is this package's to choose.
				// Emitting the line at all, for every call, at a level a
				// deployment keeps, is. See `docs/guide/permissions.md`.
				//
				// And the account, in an app whose holders are memberships of
				// one (payday#184): which account a membership's call came
				// from is what ties a person's calls across their tenants
				// together, and a call the account made as itself has no
				// tenant to say instead.
				attrs := []any{
					slog.String("auth.method", id.Method),
					slog.String("actor.name", f.Name),
					slog.String("actor.id", f.Actor.String()),
					slog.String("actor.tenant", f.Tenant.String()),
				}
				if !f.Account.IsZero() {
					attrs = append(attrs, slog.String("actor.account", f.Account.String()))
				}
				if f.Caller != nil {
					// And whether the caller acts by a delegation (#285): then
					// the person alone was asked, and the line is where that
					// is read afterwards.
					attrs = append(attrs, slog.String("caller.id", f.Caller.Actor.String()), slog.String("caller.tenant", f.Caller.Tenant.String()), slog.String("presence", f.Presence), slog.Bool("delegated", f.Delegated))
				}
				log.From(ctx).InfoContext(ctx, "authenticated", attrs...)

				// What the credential allows is checked here, once, and not
				// by whatever is about to run. It is not a rule about the
				// caller -- the wall holds those, and this narrows whatever
				// it decides -- it is the credential saying it was not made
				// for this, which is a question about the request and not
				// about the row it is going to touch.
				if !id.Grant.Allows(method) {
					return nil, Identity{}, status.Errorf(codes.PermissionDenied,
						"%s: this credential is not for that", method)
				}

				// The grant is put on here rather than taken from the frame
				// the resolver built. What a credential allows was read out
				// of the credential, and a resolver was asked who is calling
				// -- so one that answers [frame.Whole] because that is what
				// its own rows say cannot widen a token, and one that says
				// nothing cannot break a good one either.
				v := *f
				v.Grant = id.Grant
				if f.Caller == nil {
					v.Authentication = id.Authentication()
				} else {
					// The credential admitted the device. Its fresh authentication
					// cannot refresh the person the presence verifier established.
					caller := *f.Caller
					caller.Authentication = id.Authentication()
					v.Caller = &caller
				}

				// And the token's scope, for the grant's reason and one more: it
				// is the token's and not the actor's, and a resolver that keeps
				// frames by actor holds one frame for every token of a person.
				// Put on this copy, it is this call's; taken from the resolver,
				// it would be whichever token's the frame was kept for. One the
				// credential did not carry is empty, whatever the resolver said.
				v = *v.WithTokenScope(id.Scope)

				// And which credential it is, for the same reason. In a
				// represented call that is the caller's: the credential read
				// here is what the caller presented.
				v = *v.WithCredentialId(id.CredentialId)

				// And the app it is of, so that another app's servers in this
				// process read it as none of theirs (`frame.For`). Over
				// whatever the resolver said, for the reason the grant is: a
				// resolver is asked who, not which app.
				v = *v.WithApp(app)

				md, _ := metadata.FromIncomingContext(ctx)
				if (len(md.Get(PresenceHeader)) > 0 || len(md.Get(SubjectHeader)) > 0 || len(md.Get(RecordedHeader)) > 0) && f.Caller == nil {
					return nil, Identity{}, status.Error(codes.Unauthenticated, "this call's presence was not verified")
				}

				return frame.Into(ctx, &v), id, nil
			}

			// Fall through: somebody said something and it did not name anyone
			// who is here, which is a bad credential and not a missing one.
			if !errors.Is(err, ErrNoCredential) {
				return nil, Identity{}, resolveFailed(ctx, err)
			}
		} else if !errors.Is(err, ErrNoCredential) {
			// Somebody said something and it was no good -- a token nothing
			// holds, a session the store has forgotten -- and it is refused
			// as itself, the way "names nobody who is here" is above. With
			// the one exception the two share: a method that asks nothing of
			// the caller.
			//
			// A public method is served as nobody to a caller who carried
			// nothing, and one who carried something dead is nobody too;
			// refusing them is refusing over a thing the method does not ask
			// about. It is not academic, because the caller it lands on is a
			// browser. A session that idled out leaves its cookie behind, and
			// the methods a page then reaches for **because** it has no
			// usable credential -- what the form should be, and the sign-in
			// itself -- are exactly the public ones. Refused there, the page
			// cannot learn how to sign in, the form it draws instead cannot
			// work either, and nothing short of somebody deleting the cookie
			// by hand gets out of it (lesomnus/roster#70).
			//
			// Not for [ErrUnavailable]. That is not "no good" but "cannot
			// tell", and a public method is served as *somebody* to a caller
			// whose credential is good -- so nobody would be an answer to a
			// question that could not be asked, and Unavailable is the one
			// that says come back.
			//
			// And it is not the fall-through [Seq] refuses to be: the search
			// stopped at the handler that refused, so nobody is who this is
			// served as, and not whoever the next handler would have made of
			// the same request.
			//
			// Nor for a caller who went away while the handler asked, which
			// never reaches here: it ended above, as the context's.
			if errors.Is(err, ErrUnavailable) || !public(method) {
				return nil, Identity{}, statusOf(err)
			}
		}

		if public(method) {
			return ctx, Identity{}, nil
		}

		return nil, Identity{}, status.Error(codes.Unauthenticated, "who is asking?")
	}
}

// statusOf answers a handler's refusal with the code that says what the caller
// should do about it.
//
// Unauthenticated means "that credential is no good", and a caller who is told
// it throws the credential away and goes to get another one. A handler that
// could not reach the thing it asks must not say that: it would send every
// caller at once to an issuer that is, by assumption, already having a bad
// day, and each of them would discard a token that was never wrong.
// The order of the two questions below is the whole of this function, and it
// was the wrong way round.
//
// `status.FromError` **unwraps**: since grpc-go 1.83 it asks `errors.As`, so it
// answers for a status buried anywhere in the chain. [Remote] wraps both -- the
// upstream error and [ErrUnavailable] -- so asking it first meant a store that
// could not be reached was reported with whatever code the call to it failed
// with. A dead token store answered `Unimplemented`, which reads as "the method
// you called does not exist" and sends nobody to look at the store.
//
// So this asks what payday knows before it asks what the wire said.
func statusOf(err error) error {
	if errors.Is(err, ErrUnavailable) {
		return status.Error(codes.Unavailable, err.Error())
	}
	if s, ok := status.FromError(err); ok {
		return s.Err()
	}
	if errors.Is(err, ErrUnknownToken) {
		return pderr.Refusef(pderr.UnknownToken, "%s", err)
	}

	return status.Error(codes.Unauthenticated, err.Error())
}

// left is the answer to a call whose context ended while who is calling was
// being worked out: its caller hung up, or its deadline passed -- the caller's,
// or for a call that named none the one [grpcx.Serving] gives it, since this
// runs inside that. It is the context's, `Canceled` or `DeadlineExceeded`, as
// gRPC answers a call it ended itself.
//
// The two are told apart for the record and not for the answer. A caller who
// hung up is no fault of anybody's here, so nothing is logged and the call
// log's record of the call says it. A deadline that passed keeps whatever
// record the failure had -- a resolver's is [resolveFailed]'s -- because a read
// that did not come back in time is a slow store, and that line is the one
// that names it.
//
// Asked of the context and not of the error a handler or a resolver returned.
// What a store says of a read that was interrupted is its driver's --
// PostgreSQL's wraps the context's error, SQLite's says `interrupted` -- and
// read from the error, the same call would be answered one way on one
// database and another on the other. A store a caller has not left that says
// `interrupted` is a store that failed, and is answered as one.
func left(ctx context.Context) error {
	return status.FromContextError(ctx.Err()).Err()
}

// resolveFailed answers a [Resolver]'s refusal, which is not the same question
// [statusOf] answers.
//
// A handler that refuses is talking about the credential, so Unauthenticated
// is right when it says nothing more. A resolver that refuses is a query that
// went wrong, and the credential may be perfectly good -- so what it does not
// explain is Internal, and the caller is not sent to fetch a token they
// already have. The form this came from handed the error back untouched, which
// made it Unknown and gave the caller whatever the app's query had said.
//
// What is not passed on is written to the log instead, since the only reader
// who can do anything about it is the one running this.
func resolveFailed(ctx context.Context, err error) error {
	if s, ok := status.FromError(err); ok {
		return s.Err()
	}
	if errors.Is(err, ErrUnavailable) {
		return status.Error(codes.Unavailable, err.Error())
	}

	unresolved(ctx, err)

	return status.Error(codes.Internal, "could not say who is calling")
}

// unresolved is [resolveFailed]'s record of a resolver's error that is no
// status and not [ErrUnavailable], which a deadline that passed keeps.
func unresolved(ctx context.Context, err error) {
	if _, ok := status.FromError(err); ok || errors.Is(err, ErrUnavailable) {
		return
	}

	log.From(ctx).ErrorContext(ctx, "could not resolve who is calling", slog.Any("error", err))
}

// Inject says who the caller is on every outgoing call.
func Inject(p Provider) []grpc.DialOption {
	return []grpc.DialOption{
		grpc.WithChainUnaryInterceptor(func(ctx context.Context, method string, req, res any, cc *grpc.ClientConn, invoke grpc.UnaryInvoker, opts ...grpc.CallOption) error {
			return invoke(p.Provide(ctx), method, req, res, cc, opts...)
		}),
		grpc.WithChainStreamInterceptor(func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, stream grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
			return stream(p.Provide(ctx), desc, cc, method, opts...)
		}),
	}
}
