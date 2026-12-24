package access

import (
	"context"
	"net"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/lesomnus/otx/log"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/lesomnus/payday/audit"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/grpcx"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
)

// Config is what the interceptor needs of the app.
type Config struct {
	// Subjects is whose personal data a message carries: the generated
	// `pd.Subjects`, which reads the `personal` declarations.
	Subjects func(proto.Message) []Subject

	// Refs is whose rows a request names: the generated `pd.SubjectRefs`. It
	// is what a refused call carried, since it carried no answer.
	Refs func(proto.Message) []Subject

	// Address is where a call came from, past the proxies the app trusts.
	// Nil records none.
	Address func(context.Context) string

	// Downloads are the methods that hand personal data out to be kept
	// somewhere else -- a file, an export -- by their full names. Each says
	// what it is for in [ReasonKey], or is refused, and its row is written
	// before its answer leaves.
	//
	// The row says whose data the call carried, so a method that names nobody
	// leaves none. The file methods (`asset.MethodDownload`,
	// `asset.MethodUpload`) are such: they move bytes by their digest, and
	// nothing here knows whose they are. One named here panics as the
	// interceptor is made, rather than ask everybody for a reason and keep
	// none of them.
	Downloads []string

	// Writer writes the rows.
	Writer *Writer

	// Now is the clock; nil is the wall's.
	Now func() time.Time

	// Operator is who makes the calls no frame names, for their rows to name:
	// the deployment's own work, done at somebody's word -- an operator's
	// command at a shell on the deployment's own database, which reaches the
	// instance the wall was never installed on and so carries no frame.
	//
	// It is not a frame, and that is the point of it. What a frame says is
	// what the call may do, and the layers read it for that: a frame naming the
	// operator would make the deployment's own work a caller's, held to rules
	// that are about callers. This changes nothing about what the call may do
	// and is read by nothing but the record, which names `actor`, held by
	// `tenant`, where it would have named the frame's -- a read's row and a
	// write's alike, since the call carries it.
	//
	// A call a frame names is named as the frame says, whatever this answers.
	// Nil, or an answer of the nil identifier, names nobody: what such a call
	// carried is the deployment's own, as it always was.
	Operator func(context.Context) (actor, tenant pdid.Id)

	// AtOnce writes a read's rows before its answer leaves, as a download's
	// are, and refuses the read when they cannot be written; a stream's,
	// before each message it sends.
	//
	// For a process that ends with its call -- a command at a shell. A server
	// queues a read for the second it is in ([Writer]), because a page is a
	// dozen of them and the queue is what a process stopped writes as it goes;
	// a command is one call, and its process ends before a second is up, so
	// what it queues is a row nothing writes: data shown to whoever ran it,
	// and no record that it was. A row written at once costs it a statement,
	// and a refusal where the record cannot be had is what it is for.
	AtOnce bool
}

// Interceptor is the access record's interceptors, for the chain.
//
// After what says who is calling, since a row names them, and after what
// limits how often they may: a refusal is a row, and a flood of them refused
// there is not a flood of rows. Before the gate, since a call it refuses is
// recorded too, with what it asked for.
func (c Config) Interceptor() grpcx.Chain {
	return grpcx.Chain{
		Unary:  []grpc.UnaryServerInterceptor{c.Unary()},
		Stream: []grpc.StreamServerInterceptor{c.Stream()},
	}
}

// fileService is the service of the file methods, which `asset` names. Written
// here so that an app that keeps no file does not link what serves them; a test of
// `asset`'s holds the two together.
const fileService = "/payday.AssetService/"

// recordable panics where [Config.Downloads] names a method no row is written
// of. It panics as `auth`'s interceptors do of a server that names no handler:
// what is wrong is a line of the app's, and is the same at every start.
func (c Config) recordable() {
	for _, v := range c.Downloads {
		if strings.HasPrefix(v, fileService) {
			panic("access: Config.Downloads names " + v + ", which moves a file's bytes and says nothing of whose data they are: " +
				"every call would be asked for a reason and none recorded. " +
				"Name a method of the app's own that hands the file out and says whose it is with access.Saw")
		}
	}
}

// Unary is the interceptor for a call with one answer.
func (c Config) Unary() grpc.UnaryServerInterceptor {
	c.recordable()

	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		ctx, reason, err := c.reason(ctx, info.FullMethod)
		if err != nil {
			return nil, err
		}

		ctx, call := c.into(ctx, info.FullMethod)
		res, herr := handler(ctx, req)

		var answer, asked proto.Message
		if m, ok := res.(proto.Message); ok && herr == nil {
			answer = m
		}
		if m, ok := req.(proto.Message); ok {
			asked = m
		}
		if err := c.done(ctx, call, answer, asked, herr, reason); err != nil {
			return nil, err
		}

		return res, herr
	}
}

// Stream is the interceptor for a call that answers a stream. What it sends is
// read as it is sent, and said by rows as it goes rather than when it ends: a
// download's before each message leaves, and a read's queued within
// [Writer.Every] of it -- a watch open for an hour is a record of what it
// showed in that hour, not of the moment it closed. With [Config.AtOnce], a
// read's are written before each message leaves too.
func (c Config) Stream() grpc.StreamServerInterceptor {
	c.recordable()

	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		ctx, reason, err := c.reason(ss.Context(), info.FullMethod)
		if err != nil {
			return err
		}

		ctx, call := c.into(ctx, info.FullMethod)
		w := &watched{ServerStream: ss, ctx: ctx, c: c, call: call, reason: reason}
		herr := handler(srv, w)
		w.stop()
		call.Settle(herr == nil)

		// What it sent is sent: a row that cannot be written now is said in
		// the log, since there is nothing left to refuse.
		if err := c.record(ctx, call, w.request(), herr, reason); err != nil {
			log.From(ctx).ErrorContext(ctx, "access: a stream's record could not be written", "method", info.FullMethod, "err", err)
		}

		return herr
	}
}

type watched struct {
	grpc.ServerStream
	ctx    context.Context
	c      Config
	call   *Call
	reason string

	mu   sync.Mutex
	soon *time.Timer

	// asked is the request the handler read, which is what the stream was
	// asked for.
	asked proto.Message
}

func (w *watched) Context() context.Context { return w.ctx }

func (w *watched) RecvMsg(m any) error {
	if err := w.ServerStream.RecvMsg(m); err != nil {
		return err
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	if v, ok := m.(proto.Message); ok && w.asked == nil {
		w.asked = v
	}

	return nil
}

func (w *watched) request() proto.Message {
	w.mu.Lock()
	defer w.mu.Unlock()

	return w.asked
}

func (w *watched) SendMsg(m any) error {
	if v, ok := m.(proto.Message); ok && w.c.Subjects != nil {
		w.call.add(false, w.c.Subjects(v)...)
	}

	// A download's message leaves once a row says what it carries, which is a
	// statement for each message that carries anybody: what hands out many
	// rows sends them in few messages. So does a read's, where the
	// configuration says it is written at once.
	if w.reason != "" || w.c.AtOnce {
		if err := w.c.record(w.ctx, w.call, w.request(), nil, w.reason); err != nil {
			return err
		}
	} else {
		w.later()
	}

	return w.ServerStream.SendMsg(m)
}

// later queues a row of what the stream has sent, a [Writer.Every] from now,
// unless one is due already: what one message carried is said within that of
// it being sent, however long the stream stays open after it.
func (w *watched) later() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.soon != nil {
		return
	}

	w.soon = time.AfterFunc(w.c.Writer.every(), func() {
		w.mu.Lock()
		w.soon = nil
		w.mu.Unlock()

		if err := w.c.record(w.ctx, w.call, w.request(), nil, ""); err != nil {
			log.From(w.ctx).ErrorContext(w.ctx, "access: a stream's record could not be written", "method", w.call.Method(), "err", err)
		}
	})
}

func (w *watched) stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.soon != nil {
		w.soon.Stop()
		w.soon = nil
	}
}

// into is the call's [Call], as this configuration makes it: who made it as
// [Config.Operator] says, where no frame says.
func (c Config) into(ctx context.Context, method string) (context.Context, *Call) {
	ctx, call := Into(ctx, method)
	call.address = c.address(ctx)
	call.downloads = c.Downloads
	if _, framed := frame.From(ctx); !framed && c.Operator != nil {
		call.operator, call.operatorTenant = c.Operator(ctx)
	}

	return ctx, call
}

// reason is what a call says it is made for, in [ReasonKey]: put in the
// handler's context, where the trail's recorder finds it ([audit.Because]),
// and answered as a download's for a download's row -- empty for any other
// call, which is what tells [Config.record] it is not one. A refusal for a call
// that says something no row can hold, whatever the call, and for a download
// that says nothing.
//
// Read of every call, and here, rather than by an interceptor of its own or by
// the recorder. Every app has this one in its chain already, and a reason an
// app forgot to wire another for would be sent, answered with success and
// recorded nowhere. And a refusal from inside a recorder is the write's
// `Internal`, where this one is the caller's: what it said is refused before
// anything was done with it, whether or not the call would have written.
func (c Config) reason(ctx context.Context, method string) (context.Context, string, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	v := strings.TrimSpace(strings.Join(md.Get(ReasonKey), " "))
	switch {
	case !utf8.ValidString(v):
		return ctx, "", status.Errorf(codes.InvalidArgument, "%s: what it is for is not text", ReasonKey)
	case len(v) > MaxReason:
		return ctx, "", status.Errorf(codes.InvalidArgument,
			"%s: what it is for is %d bytes, and a row holds %d", ReasonKey, len(v), MaxReason)
	}

	// Only when it says something: a call that says nothing leaves the
	// context as it found it, rather than saying "no reason" over whatever
	// the deployment's own code in front of this said. Checked above in the
	// header's words, which are the caller's to act on, so this refuses
	// nothing that got past them.
	if v != "" {
		var err error
		if ctx, err = audit.Because(ctx, v); err != nil {
			return ctx, "", err
		}
	}
	if !slices.Contains(c.Downloads, method) {
		return ctx, "", nil
	}
	if v == "" {
		return ctx, "", status.Errorf(codes.InvalidArgument,
			"%s hands personal data out: say what it is for, in %q", method, ReasonKey)
	}

	return ctx, v, nil
}

// done writes the call's rows, once it has ended, of what its answer carried --
// or, for a call that was refused, what its request named -- and of whatever
// else it carried that no row says yet.
func (c Config) done(ctx context.Context, call *Call, answer, asked proto.Message, herr error, reason string) error {
	call.Settle(herr == nil)
	switch {
	case answer != nil && c.Subjects != nil:
		call.add(false, c.Subjects(answer)...)
	case herr != nil && asked != nil && c.Refs != nil:
		call.add(false, c.Refs(asked)...)
	}

	return c.record(ctx, call, asked, herr, reason)
}

// record writes rows of what the call has carried that none says yet, a row
// for what was done to whose data:
//
//   - a write of the data its writes wrote, where no commit said it already --
//     a transaction that kept nothing, or one rolled back, whose call ended in
//     the refusal the row then says;
//   - a download of what a download carried, at once, refused when it cannot
//     be written;
//   - and a read of what anything else carried, queued -- or at once, and
//     refused as a download is, where [Config.AtOnce] says so.
//
// So a person whose data a call both wrote and showed is a row of the write,
// and a write refused before it wrote is a read of what it named, its refusal
// in the row's result and what it asked for in its action.
func (c Config) record(ctx context.Context, call *Call, asked proto.Message, herr error, reason string) error {
	at := c.now()
	result := ResultOf(herr)

	wrote, others := call.Unsaid()
	if len(wrote) > 0 {
		d := pdpb.AccessDetail_builder{Address: call.Address()}.Build()
		if err := c.Writer.Write(ctx, Records(ctx, call.Method(), Write, result, wrote, d, at)...); err != nil {
			log.From(ctx).ErrorContext(ctx, "access: a write's record could not be written after it", "method", call.Method(), "err", err)
		} else {
			call.Said(true, wrote...)
		}
	}

	// What a read or a download asked for is what it was: which rows, by what
	// it was searched with. A write's is on the trail.
	d := pdpb.AccessDetail_builder{Address: call.Address(), Reason: reason}.Build()
	if b := c.request(ctx, call, asked, herr); b != nil {
		d.SetRequest(b)
	}

	kind := Download
	switch {
	case reason != "":
	case c.AtOnce:
		kind = Read
	default:
		if vs := call.take(); len(vs) > 0 {
			c.Writer.Queue(Records(ctx, call.Method(), Read, result, vs, d, at)...)
		}

		return nil
	}
	if len(others) == 0 {
		return nil
	}
	if err := c.Writer.Write(ctx, Records(ctx, call.Method(), kind, result, others, d, at)...); err != nil {
		if herr != nil {
			log.From(ctx).ErrorContext(ctx, "access: a refused call's record could not be written", "method", call.Method(), "kind", kind, "err", err)
			return nil
		}

		log.From(ctx).ErrorContext(ctx, "access: a call was refused, since its record could not be written", "method", call.Method(), "kind", kind, "err", err)
		return status.Error(codes.Unavailable, ErrUnrecorded.Error())
	}

	call.Said(false, others...)
	return nil
}

// request is what a row keeps of what the call asked for: a read's or a
// download's request, which is what says how a page of people came to be
// shown -- and nothing of one that wrote, or was refused.
//
// A write's request is the write, whose trail holds what it said and none of
// what the schema declared `personal`. A refused call carried nothing but
// what it asked for, and that is somebody's data as often as not -- the name
// and the number a refused write tried to write -- so its row names the rows
// it asked about (`Config.Refs`) and keeps no more. And it is the request as
// its message has it: what this build does not know of it is not kept, and
// one larger than [MaxRequest] is not kept at all, since a list or a search
// that size is not one a review reads and a row that size is a way to fill
// the database.
func (c Config) request(ctx context.Context, call *Call, asked proto.Message, herr error) []byte {
	if asked == nil || herr != nil || call.Writes() {
		return nil
	}

	v := proto.Clone(asked)
	dropUnknown(v.ProtoReflect())
	if s, ok := v.(*pdpb.SearchRequest); ok {
		// What a search was typed is not kept: it is what somebody typed to
		// find a person as often as anything, a name or a fragment of one,
		// and the row keeps whose data was shown, which is what it is for.
		// Which types and fields were searched, how, and how many are kept:
		// they say how the page came to be shown and are nobody's data.
		s.SetQuery("")
	}
	b, err := proto.Marshal(v)
	if err != nil {
		return nil
	}
	if len(b) > MaxRequest {
		log.From(ctx).WarnContext(ctx, "access: a request too large to keep", "method", call.Method(), "size", len(b))
		return nil
	}

	return b
}

// dropUnknown clears what `m` holds that its message does not declare, all the
// way down.
func dropUnknown(m protoreflect.Message) {
	if !m.IsValid() {
		return
	}

	m.SetUnknown(nil)
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case fd.IsList():
			if fd.Message() != nil {
				l := v.List()
				for i := range l.Len() {
					dropUnknown(l.Get(i).Message())
				}
			}
		case fd.IsMap():
			if fd.MapValue().Message() != nil {
				v.Map().Range(func(_ protoreflect.MapKey, v protoreflect.Value) bool {
					dropUnknown(v.Message())
					return true
				})
			}
		case fd.Message() != nil:
			dropUnknown(v.Message())
		}

		return true
	})
}

// Peer is where a call came from as its connection says: the address at the
// other end of it, which is the caller's only when nothing stands between them.
// An app behind a proxy answers [Config.Address] with what it trusts of the
// proxy's headers instead.
func Peer(ctx context.Context) string {
	p, ok := peer.FromContext(ctx)
	if !ok || p.Addr == nil {
		return ""
	}
	if v, ok := p.Addr.(*net.TCPAddr); ok {
		return v.IP.String()
	}

	return p.Addr.String()
}

func (c Config) address(ctx context.Context) string {
	if c.Address == nil {
		return ""
	}

	return c.Address(ctx)
}

func (c Config) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}

	return time.Now()
}

// Records is the rows one call is: one for each tenant whose data it carried,
// as the frame in `ctx` made it. A subject with no tenant of its own is the
// call's. It is what the interceptor writes, and what the generated recorder
// writes at a write's commit.
//
// A call an account makes as itself names the **account** as who made it
// (payday#184), since there is no holder to name: the row's actor is the
// account and its actor's tenant is Nil -- which no membership's row has, a
// holder being always some tenant's -- so a review tells one from the other by
// that column. Whose data it carried is filed as anybody's is, under the
// tenant the row it was in is held by, and what was in no tenant's row under
// none: the deployment's own record, which an operator reads.
//
// A call no frame names is named as the [Call] in `ctx` says, which is what
// [Config.Operator] answered as it began: the operator at whose word the
// deployment did its own work, or nobody. So a write's row, written at its
// commit by what is told of the write and not by the interceptor, names who
// made the call as its read's row does.
func Records(ctx context.Context, method string, kind Kind, result string, subjects []Subject, d *pdpb.AccessDetail, at time.Time) []Record {
	var actor, held pdid.Id
	if f, ok := frame.From(ctx); ok {
		actor, held = f.Actor, f.Tenant
		if f.AsAccount() {
			actor, held = f.Account, pdid.Nil
		}
	} else if c, ok := Of(ctx); ok {
		actor, held = c.operator, c.operatorTenant
	}

	tenants := []pdid.Id{}
	of := map[pdid.Id][]pdid.Id{}
	for _, v := range subjects {
		t := v.Tenant
		if t.IsZero() {
			t = held
		}
		if _, ok := of[t]; !ok {
			tenants = append(tenants, t)
		}
		of[t] = append(of[t], v.Id)
	}

	out := make([]Record, 0, len(tenants))
	for _, t := range tenants {
		ids := of[t]
		out = append(out, Record{
			Tenant:      t,
			Actor:       actor,
			ActorTenant: held,
			Trace:       traceOf(ctx),
			Action:      method,
			Kind:        kind,
			Result:      result,
			// At the microsecond, which is what the record's column keeps on
			// PostgreSQL, so that a row is the same on SQLite and a Record
			// handed to a sink is the row read back (payday#324). Cut, as
			// every stamp payday writes is.
			At:       at.UTC().Truncate(time.Microsecond),
			Subjects: ids[:min(len(ids), MaxSubjects)],
			Count:    len(ids),
			Detail:   d,
		})
	}

	return out
}

// ResultOf is how a call ended, as a row says it.
func ResultOf(err error) string {
	if err == nil {
		return "ok"
	}

	return status.Code(err).String()
}

func unique(vs []Subject) []Subject {
	seen := map[Subject]struct{}{}
	out := vs[:0:0]
	for _, v := range vs {
		if v.Id.IsZero() {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}

		seen[v] = struct{}{}
		out = append(out, v)
	}

	return out
}

// traceOf is the trace a call is part of, empty when it was not traced.
func traceOf(ctx context.Context) []byte {
	s := trace.SpanContextFromContext(ctx)
	if !s.HasTraceID() {
		return []byte{}
	}

	id := s.TraceID()
	return id[:]
}
