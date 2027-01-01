// Package resource serves operations across resource types. Watch is a live
// stream of immutable mutation images; it does not replace List or provide replay.
// Search finds stored rows by a fragment of what they are found by, each read
// back through the caller's own List or Get of its type; see [Server.Search]
// and [Searching].
//
// # The filter language is not here
//
// A subscription's filter is CEL, and CEL is
// [github.com/lesomnus/payday/resource/resourcecel], which a process links by
// importing it. Everything an app generates imports this package, and so does
// the app's sandbox; that package says why that keeps CEL out of this one.
//
// A [Server] whose binary links no language serves a Watch with no filter. A
// Watch with one is refused, `Unimplemented`, rather than served as though it
// had none: a filter says what the subscriber is not to be sent, and a stream
// that ignored it would send exactly that.
package resource

import (
	"bytes"
	"context"
	"errors"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/lesomnus/payday/access"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/gate"
	"github.com/lesomnus/payday/grpcx"
	"github.com/lesomnus/payday/pderr"
	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/watch"
)

const (
	// MaxExpression is the longest filter a subscription may send, in bytes,
	// whatever it is written in: it is refused before a language reads it.
	MaxExpression = 16 << 10
	MaxEventBytes = 4 << 20
)

// Project authorizes a historical resource under the subscriber's CURRENT read
// policy and returns its public representation. Nil with no error denies access.
// It must not fetch the current row as a substitute for the supplied image.
// A fresh clone is passed in; changes cannot affect another subscription.
//
// An error ends the subscription. One whose status is Unavailable or
// DeadlineExceeded ends it with that code -- what it asked could not answer
// now, and subscribing again may be served -- one that is ResourceExhausted
// ends it Unavailable, for the same reason, and any other with Internal; always
// in this package's words, never the error's.
type Project func(context.Context, proto.Message) (proto.Message, error)

// Select is the application's publication policy, called once inside the write
// transaction before either live collection or outbox persistence. Nil selects all
// supported resources. Audit recording is independent of this policy.
type Select func(context.Context, *pdpb.WatchEvent) (bool, error)

// RecorderOptions controls the generated ResourceRecorder's capture cost.
type RecorderOptions struct {
	// Previous captures the preimage of updates using a row lock. By default,
	// updates include only Value. Deletions always capture Previous because it
	// is their only payload for authorization and filtering; creations have no
	// Previous.
	Previous bool
}

// Filter is one subscription's filter, compiled.
type Filter interface {
	// Match is asked of each event the subscriber may read, after its images
	// were projected: it sees what the stream would send and nothing it would
	// not. An error ends the subscription and is what the subscriber is told,
	// so it is a status, and it never says a value the event held -- the event
	// is somebody's data, and the error is read by whoever wrote the filter.
	Match(ctx context.Context, event *pdpb.WatchEvent) (bool, error)
}

// Filters compiles the filters of one [Server].
type Filters interface {
	// Compile answers the filter a subscription sent, and never a nil Filter
	// with no error. One that does not compile is InvalidArgument, saying why:
	// the reason is about the caller's own text and nobody's data.
	Compile(filter string) (Filter, error)
}

// Language makes the [Filters] of a [Server] as it is made, told the types a
// filter may name: the event first, then every resource the server serves.
type Language func(types []protoreflect.MessageDescriptor) (Filters, error)

var language struct {
	sync.Mutex
	l Language
}

// RegisterLanguage makes a Watch filter mean something: every [Server] made
// after it compiles its filters in `l`.
//
// [github.com/lesomnus/payday/resource/resourcecel] calls it as it is
// imported, and nothing else should. A filter is CEL, which is what the field
// says to whoever writes one, and a second language for it would be a second
// meaning -- so a second registration panics, as a second driver of one name
// does.
func RegisterLanguage(l Language) {
	if l == nil {
		panic("resource: RegisterLanguage with a nil language")
	}

	language.Lock()
	defer language.Unlock()
	if language.l != nil {
		panic("resource: a filter language is registered already")
	}
	language.l = l
}

func registered() Language {
	language.Lock()
	defer language.Unlock()
	return language.l
}

// Guard is what a subscriber is held to before a row is projected for it, by
// the method that reads a row of its kind (`<Entity>Service/Get`), as a call
// to that method would be held to it on the way in. A search holds each type
// it reads to the same, by the type's `List`. The rules are:
//
//   - who is calling, as authentication decided it of the method gRPC
//     dispatched and could not decide of this one: a caller with no frame is
//     read for only by a method [Guard.Public] names, and a delegated caller
//     only by a method its delegation covers ([frame.Frame.Covers]);
//   - what the credential allows;
//   - what the deployment closed;
//   - that it is no download;
//   - and what the policy says -- whose answer is the scope the row is read
//     in -- with a represented call that is not delegated asked of both its
//     parties, as `gate.Decide` asks them.
//
// They are asked in that order, which is not the interceptors' own -- a server
// asks what is closed last. Every one has to allow the read, so the order
// decides only which refusal is answered, and the policy, which may read rows,
// is asked only of a read the others let through.
//
// A row a subscriber is sent is a read the stream makes on its behalf, and
// gRPC dispatched the stream and not the read, so none of the interceptors
// that hold a read to these has seen it. It is built from the configuration
// they are built from, `config.ServerConfig.Guard`, and told the public set
// the authentication interceptor is given: written out a second time, the two
// would come to disagree, and the stream would be the one that allows more.
type Guard struct {
	// Public is the deployment's public set -- the very value its
	// authentication interceptor is given (`auth.Public`) -- and a read for a
	// caller with no frame is made only by a method it names. Nil names none,
	// so a guard told nothing reads nothing for nobody.
	//
	// The interceptor asks it of the method gRPC dispatched, and the answer
	// says nothing of a read made under another name: a deployment that
	// serves `ResourceService/Watch` to anybody has said so of the stream,
	// and not of every type the stream could send. So a type is sent to
	// nobody only where the deployment made the type's own read public too.
	//
	// A function and not `auth.Public`, which it is assigned from, so that
	// this package does not import the one that reads credentials.
	Public func(method string) bool

	// Closed reports a method no caller may ask for. What is asked of it is the
	// Get or the List a row is read by, so it is for an app that closes one of
	// those: set it to the function the app gives `grpcx.ClosedUnary`. The
	// general writes a deployment closes are neither. Nil closes nothing.
	Closed func(method string) bool

	// Policy is what says whether this subscriber may read the row and what
	// scope it is read in. Nil is what the interceptor does with none: the
	// caller's own tenant and nothing else.
	Policy gate.Policy
}

// Allow holds the read of `method` to every rule, in the order [Guard] names
// them, and answers with the context it is made in.
func (g Guard) Allow(ctx context.Context, method string) (context.Context, error) {
	// Who is calling first, where the authentication interceptor stands. It
	// decided this of the method gRPC dispatched alone, and is not asked
	// again: what it was told -- the public set, and of a delegation, what
	// the verifier said it covers -- is asked here instead. The verifier
	// itself is not, since a proof it checks may be good for one use, and a
	// stream reads a row per event.
	f, ok := frame.From(ctx)
	if ok && f == nil {
		// A context made to hold a nil frame is no caller this can read for,
		// public method or not: what follows reads the frame the context
		// holds, and there is none to read. Only code in this process can
		// make one; authentication refuses a resolver that answers nil.
		return nil, status.Errorf(codes.Unauthenticated, "%s: the caller's frame is nil", method)
	}
	if !ok {
		if g.Public == nil || !g.Public(method) {
			return nil, status.Errorf(codes.Unauthenticated, "%s is not served to a caller with no credential", method)
		}
	} else if err := gate.Covered(ctx, method); err != nil {
		// What `gate.Decide` asks below as well; asked first here, where
		// authentication stands, so that it refuses before the grant does.
		return nil, err
	}

	// The credential next: a token attenuated to some methods says so
	// without anything being looked up. The interceptor's own question, of a
	// method it did not see dispatched, and so its answer.
	if ok && !f.Grant.Allows(method) {
		return nil, pderr.Refusef(pderr.MethodNotGranted, "%s: this credential is not for that", method)
	}
	if g.Closed != nil && g.Closed(method) {
		return nil, grpcx.ErrClosed(method)
	}

	// A download says what it is for, and is recorded before its answer
	// leaves (payday#111); a stream sending its rows can do neither.
	if access.IsDownload(ctx, method) {
		return nil, status.Errorf(codes.InvalidArgument,
			"%s hands personal data out, and is called by itself rather than watched", method)
	}

	return gate.Decide(ctx, g.Policy, method)
}

// opens answers why a stream would be refused every read [Guard.Allow] could
// be asked to make for its caller, and nil when some read might be allowed:
// the two callers that are refused by who they are, before any method is
// named. A caller with no frame, when no method is public; a delegated
// caller whose verifier said of no method that its delegation covers it.
func (g Guard) opens(ctx context.Context) error {
	f, ok := frame.From(ctx)
	switch {
	case ok && f == nil:
		return status.Error(codes.Unauthenticated, "watch: the caller's frame is nil")
	case !ok && g.Public == nil:
		return status.Error(codes.Unauthenticated, "watch: this stream sends rows read as somebody, and nobody is calling")
	case ok && f.Delegated && f.Covers == nil:
		return status.Error(codes.PermissionDenied, "watch: a delegation is held to the methods it covers, and this one says of none that it covers it; have the delegation say what it covers")
	}
	return nil
}

// WithGuard tells a [Server] the guard its projector was made with -- the same
// value -- so that a `Watch` that could never be sent anything is refused as
// it opens rather than left open and silent; see [Server.Watch].
//
// A server not told one takes the zero Guard, which allows no read to nobody,
// and refuses a stream for nobody as it opens: what a projector made with a
// guard told nothing makes of every row it is asked about. That is the
// `serve.go` of an app that never mentions a public set, which is safe by
// rebuilding. Its cost falls on an app that tells the projector's guard a
// public set and not the server: its streams for nobody are refused, rather
// than sent what the set names, until the server is told the same value. The
// rejected way round -- a server that opens every stream it was told nothing
// about -- would leave a stream for nobody open and silent in every app that
// never said anything, which is most of them.
func WithGuard(g Guard) Option {
	return func(s *Server) error {
		s.guard = g
		return nil
	}
}

type Server struct {
	pdpb.UnimplementedResourceServiceServer
	watch   *watch.Watch
	project Project

	// guard is the guard the projector was made with ([WithGuard]), asked
	// only whether a stream's caller could be sent anything at all: each row
	// is the projector's to hold to it.
	guard Guard

	// filters is nil in a binary that links no language: see the package
	// comment.
	filters Filters

	// search is what Search answers with, and nil for a server given none
	// ([WithSearch]): an app that declares no search.
	search *Searching
}

func New(w *watch.Watch, project Project, messages ...proto.Message) (*Server, error) {
	if project == nil {
		return nil, errors.New("resource: a historical read projector is required")
	}
	descriptors := []protoreflect.MessageDescriptor{(&pdpb.WatchEvent{}).ProtoReflect().Descriptor()}
	for _, m := range messages {
		if m == nil {
			return nil, errors.New("resource: nil message type")
		}
		descriptors = append(descriptors, m.ProtoReflect().Descriptor())
	}
	s := &Server{watch: w, project: project}
	if l := registered(); l != nil {
		filters, err := l(descriptors)
		if err != nil {
			return nil, err
		}
		s.filters = filters
	}
	return s, nil
}

// compile is the filter a subscription sent, as what its events are matched
// by. Nil, with no error, is every event the subscriber may read: an empty
// filter needs no language to mean that.
func (s *Server) compile(filter string) (Filter, error) {
	if len(filter) > MaxExpression {
		return nil, status.Error(codes.InvalidArgument, "watch filter is too large")
	}
	if filter == "" {
		return nil, nil
	}
	if s.filters == nil {
		return nil, status.Error(codes.Unimplemented, "watch filter: this server links no filter language (payday's resource/resourcecel), so it serves only a watch with no filter")
	}
	f, err := s.filters.Compile(filter)
	if err == nil && f == nil {
		// Nil is what serves the stream unfiltered, which is the one answer a
		// filter must not get.
		return nil, status.Error(codes.Internal, "watch filter compiled to nothing")
	}
	return f, err
}

// Watch sends each change the caller may read, each image held to the
// projector -- and through it to the Guard -- as a read of its type.
//
// A caller the Guard would refuse every type is refused as the stream opens,
// with the code each row would have been refused with: one with no frame
// where no method is public, and a delegated one whose delegation says of no
// method that it covers it. Left open, the stream would be silent for as long
// as it ran, and a subscriber cannot tell silence from a quiet deployment. A
// caller some type may be read for opens, and a type it may not read is not
// sent, as a type the policy refuses it is not.
func (s *Server) Watch(req *pdpb.WatchRequest, out grpc.ServerStreamingServer[pdpb.WatchEvent]) error {
	if err := s.guard.opens(out.Context()); err != nil {
		return err
	}
	f, err := s.compile(req.GetFilter())
	if err != nil {
		return err
	}
	if s.watch == nil || s.watch.Broker() == nil {
		return watch.ErrNoBroker
	}
	// CEL is evaluated against each caller's projected image. Until a filter
	// can prove a narrower routing interest, it must subscribe broadly.
	sub, err := s.watch.Open(out.Context(), watch.Interest{})
	if err != nil {
		return err
	}
	defer sub.Close()
	if err := out.SendHeader(metadata.MD{}); err != nil {
		return err
	}
	ctx := out.Context()
	for {
		select {
		case <-ctx.Done():
			return status.FromContextError(ctx.Err()).Err()
		case call, ok := <-sub.Events:
			if !ok {
				return pderr.Refusef(pderr.FellBehind, "watch subscription fell behind or lost its broker connection; reconcile with List")
			}
			for _, change := range call.Changes {
				if change.Resource == nil {
					continue
				}
				event, err := s.public(ctx, change.Resource)
				if err != nil {
					return err
				}
				if event == nil {
					continue
				}
				// Project first: the filter must only see this subscriber's
				// public image.
				ok, err := match(ctx, f, event)
				if err != nil {
					return err
				}
				if ok {
					if err := out.Send(event); err != nil {
						return err
					}
				}
			}
		}
	}
}

// match asks a subscription's filter about one event it may be sent.
func match(ctx context.Context, f Filter, event *pdpb.WatchEvent) (bool, error) {
	if f == nil {
		return true, nil
	}
	ok, err := f.Match(ctx, event)
	if err == nil {
		return ok, nil
	}
	if ctx.Err() != nil {
		return false, status.FromContextError(ctx.Err()).Err()
	}
	if _, isStatus := status.FromError(err); !isStatus {
		// What a language answered is sent to the subscriber, and an error
		// that is not a status is one nobody shaped for that: it may say a
		// value the event held.
		return false, status.Error(codes.Internal, "watch filter failed")
	}
	return false, err
}

// unprojected is what a subscription ends with when its projector failed.
//
// Three codes say that what authorises an image could not answer now -- a
// relationship engine down or slow, a policy out of capacity -- which a
// subscriber answers by subscribing again, rather than by reporting a fault:
// Unavailable and DeadlineExceeded as themselves, and ResourceExhausted as
// Unavailable. Every other failure is Internal, as every one was:
// "something is broken" is what the rest mean. Folded into Internal as well,
// the three told a subscriber to give up on what a retry would have served.
//
// Never in the projector's words. The projector reads somebody's row to
// answer, and what it says is read by whoever subscribed; so the message is
// this package's, fixed by the code, and nothing of the error or the event
// reaches the subscriber but the code.
func unprojected(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		// The subscriber went away, or its own deadline passed: its answer,
		// and not the projector's, as a filter's is.
		return status.FromContextError(ctx.Err()).Err()
	}
	switch status.Code(err) {
	case codes.Unavailable, codes.ResourceExhausted:
		// What was asked being busy is not the subscriber having fallen behind,
		// nor its own calls being too many -- what the second code says to it.
		return status.Error(codes.Unavailable, "watch resource authorization is unavailable; subscribe again")
	case codes.DeadlineExceeded:
		return status.Error(codes.DeadlineExceeded, "watch resource authorization did not answer in time; subscribe again")
	}
	return status.Error(codes.Internal, "watch resource authorization failed")
}

func (s *Server) public(ctx context.Context, source *pdpb.WatchEvent) (*pdpb.WatchEvent, error) {
	event := proto.Clone(source).(*pdpb.WatchEvent)
	for _, slot := range []struct {
		value *anypb.Any
		set   func(*anypb.Any)
	}{
		{event.GetPrevious(), event.SetPrevious}, {event.GetValue(), event.SetValue},
	} {
		if slot.value == nil {
			continue
		}
		v, err := slot.value.UnmarshalNew()
		if err != nil {
			return nil, status.Error(codes.Internal, "watch resource type is unavailable")
		}
		projected, err := s.project(ctx, v)
		if err != nil {
			return nil, unprojected(ctx, err)
		}
		// Every included image must be readable. When update preimages are enabled,
		// a move must not disclose the other tenant's side of the transition.
		if projected == nil {
			return nil, nil
		}
		if projected.ProtoReflect().Descriptor().FullName() != v.ProtoReflect().Descriptor().FullName() {
			return nil, status.Error(codes.Internal, "watch projector changed resource type")
		}
		original := v.ProtoReflect()
		public := projected.ProtoReflect()
		id := original.Descriptor().Fields().ByNumber(1)
		if id == nil || id.Kind() != protoreflect.BytesKind || !bytes.Equal(original.Get(id).Bytes(), public.Get(id).Bytes()) {
			return nil, status.Error(codes.Internal, "watch projector changed resource ID")
		}
		packed, err := anypb.New(projected)
		if err != nil {
			return nil, status.Error(codes.Internal, "watch public resource cannot be encoded")
		}
		slot.set(packed)
	}
	return event, nil
}
