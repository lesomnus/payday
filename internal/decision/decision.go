// Package decision is the protections a call out of payday to code it does
// not trust -- an app's admission policy, a relationship engine's adapter --
// is made inside: a copy of the frame with its secrets removed, a context that
// carries cancellation and a deadline and no values, a bound on how long the
// caller waits and on how many calls are outstanding, and a failure that is
// never read as a yes.
//
// `admission.Checker` and `relation.Guard` both call out through it. They
// were to have a copy each, and two copies of a protection drift apart; the
// one that drifts is the one that lets more through, and nothing fails when
// it does.
package decision

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/resource"
	"github.com/lesomnus/protobuf-patch/patchpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// DefaultTimeout and DefaultLimit are what a caller waits for one decision and
// how many may be outstanding at once, where its options say nothing.
const (
	DefaultTimeout = 2 * time.Second
	DefaultLimit   = 32
)

// Select resolves entity patterns at startup, refusing empty or unmatched
// patterns so a misspelled protection cannot silently leave a table open.
// `owner` is the package whose option the patterns are, which its refusals
// begin with.
func Select(owner string, patterns, names []string) ([]string, error) {
	if len(patterns) == 0 {
		return nil, fmt.Errorf("%s: name at least one entity", owner)
	}
	var out []string
	for _, p := range patterns {
		matched := false
		for _, n := range names {
			if frame.Covers("/"+p+"/*", "/"+n+"/*") {
				matched = true
				if !slices.Contains(out, n) {
					out = append(out, n)
				}
			}
		}
		if !matched {
			return nil, fmt.Errorf("%s: entity pattern %q matches no eligible entity", owner, p)
		}
	}
	return out, nil
}

// Secrets is the fields removed from every message handed out, by message.
type Secrets map[protoreflect.FullName][]protoreflect.FieldNumber

// Clone is a copy of `secrets` the caller can add to without changing the
// map it was given, which is usually the generated one every sink shares.
func Clone(secrets map[protoreflect.FullName][]protoreflect.FieldNumber) Secrets {
	r := Secrets{}
	for name, ns := range secrets {
		r[name] = slices.Clone(ns)
	}
	return r
}

// Withhold removes encoded values. Encoded values hide their descriptors from
// recursive protobuf traversal. Removing them prevents a secret from
// surviving inside a patch or Any.
func (r Secrets) Withhold() Secrets {
	r["google.protobuf.Any"] = append(r["google.protobuf.Any"], 2)
	md := (&patchpb.Patch{}).ProtoReflect().Descriptor()
	for i := 0; i < md.Fields().Len(); i++ {
		r[md.FullName()] = append(r[md.FullName()], md.Fields().Get(i).Number())
	}
	return r
}

// Public is a copy of `v` with its secrets removed, and nil for nil.
func (r Secrets) Public(v proto.Message) proto.Message { return resource.Redact(v, r) }

// Principal is a copy of the frame the callee may read and change without the
// caller's changing: its rows redacted, and each set it holds copied rather
// than shared.
func (r Secrets) Principal(f *frame.Frame) *frame.Frame {
	out := *f
	out.Row = r.Public(f.Row)
	if f.Caller != nil {
		v := *f.Caller
		v.Row = r.Public(v.Row)
		out.Caller = &v
	}
	if !f.Scope.All() {
		out.Scope = frame.Only(f.Scope.Ids()...)
	}
	if !f.Grant.AnyTenant() {
		out.Grant = out.Grant.In(f.Grant.TenantIds()...)
	}
	if !f.Grant.AnySet() {
		out.Grant = out.Grant.Within(f.Grant.SetIds()...)
	}
	if !f.Grant.AnyAction() {
		out.Grant = out.Grant.To(f.Grant.Actions()...)
	}
	return &out
}

// decisionContext withholds arbitrary request values, especially bearer tokens
// in gRPC metadata and application-specific authentication state.
type decisionContext struct{ context.Context }

func (decisionContext) Value(any) any { return nil }

// Bound is what one callee's calls share: how long each may take and how many
// may be outstanding. Construct one per callee; [Bound.Run] may be called
// concurrently.
type Bound struct {
	timeout time.Duration
	slots   chan struct{}

	// busy and failed are what a refusal for want of a slot, and a callee's
	// plain error or panic, say -- in the words of the package that called.
	busy   string
	failed string
}

// NewBound bounds a callee to `timeout` per call and `limit` calls at once,
// which the caller has already checked and defaulted.
func NewBound(timeout time.Duration, limit int, busy, failed string) *Bound {
	return &Bound{timeout: timeout, slots: make(chan struct{}, limit), busy: busy, failed: failed}
}

// Run takes a slot and calls what `prepare` answers with on a goroutine of its
// own, under a context that carries the deadline and cancellation of `ctx`
// and none of its values.
//
// `prepare` is called on the caller's goroutine, after the slot is taken and
// before the callee starts: it is where the copies are made. Made inside the
// callee's goroutine instead, a copy that the deadline overtook would go on
// reading the caller's messages after Run had returned and the caller had
// moved on to change them.
//
// The deadline bounds the caller even when the callee ignores cancellation. A
// timed-out callee that ignores cancellation retains its slot until it
// returns, so the slots bound abandoned workers; exhaustion refuses new work,
// Unavailable: it is the callee that has no room, and not this caller that asked
// too often, which is what ResourceExhausted would tell it.
// A plain error or a panic is Unavailable, never permission to proceed; a gRPC
// status is the callee's answer and is returned as it is.
func (b *Bound) Run(ctx context.Context, prepare func() func(context.Context) error) error {
	bounded, cancel := context.WithTimeout(decisionContext{ctx}, b.timeout)
	defer cancel()
	if bounded.Err() != nil {
		return status.FromContextError(bounded.Err()).Err()
	}
	select {
	case b.slots <- struct{}{}:
	default:
		return status.Error(codes.Unavailable, b.busy)
	}
	return b.call(bounded, prepare)
}

// Wait is [Run] for a caller nobody is waiting on, which waits for a slot
// rather than failing at once for want of one -- for as long as the timeout,
// and then is refused Unavailable, in the busy words, as Run is at once.
// A context that ends while it waits is answered with the context's own error.
//
// A unary call fails fast because somebody is waiting on its answer, and an
// answer now that says "busy" is worth more to them than one later. A
// subscription has no such caller, and a burst -- every subscriber handed the
// same change at once -- is over in a moment: refused for want of a slot in
// that moment, it would end, and its client would subscribe again and
// reconcile with a List, which is more work for a callee that was already
// busy.
//
// But not without bound. A callee that ignores cancellation keeps its slot
// until it returns, and one that never returns keeps it for good; once every
// slot is so held, a wait with no bound would never end, and its caller would
// hold an open stream that neither sends nor fails. Nothing else ends it: the
// context a subscription asks with is its stream's, which a broker that drops
// the subscriber does not cancel. So the wait is bounded by the timeout, and
// the worst case for one call is plain: up to one timeout waiting for a slot,
// then up to one timeout for the callee.
//
// The callee's timeout starts once the slot is taken: it bounds the callee,
// which is what it is for. Started before, a caller that spent it in the queue
// would be answered DeadlineExceeded by a callee that was never called.
func (b *Bound) Wait(ctx context.Context, prepare func() func(context.Context) error) error {
	if ctx.Err() != nil {
		return status.FromContextError(ctx.Err()).Err()
	}
	queued := time.NewTimer(b.timeout)
	defer queued.Stop()
	select {
	case b.slots <- struct{}{}:
	case <-ctx.Done():
		return status.FromContextError(ctx.Err()).Err()
	case <-queued.C:
		return status.Error(codes.Unavailable, b.busy)
	}
	bounded, cancel := context.WithTimeout(decisionContext{ctx}, b.timeout)
	defer cancel()
	return b.call(bounded, prepare)
}

// call is a decision once its slot is taken, under `bounded`; it gives the
// slot back when the callee returns, or when it is not called at all.
func (b *Bound) call(bounded context.Context, prepare func() func(context.Context) error) error {
	if bounded.Err() != nil {
		// The context ended while the slot was being taken -- a Wait's select
		// with both ready picks either, and a Run's deadline can pass between
		// its own check and taking the slot. The callee is not started. Run
		// used to start it, and answer this same error as soon as it looked:
		// the answer is the same, and the slot is free sooner.
		<-b.slots
		return status.FromContextError(bounded.Err()).Err()
	}
	call, err := b.prepared(prepare)
	if err != nil {
		return err
	}
	decided := make(chan error, 1)
	go func() {
		var result error
		returned := false
		defer func() {
			// A callee that did not return gave no answer, and none is read
			// as a yes: a panic, and a runtime.Goexit -- a test's fake calling
			// t.FailNow inside a policy or a Checker -- which runs this with
			// the result still nil and recover answering nil. Read as the nil
			// it left, that was an admission's admit, and a Guard's answer
			// slice never set. Neither is logged here, as neither ever was:
			// the caller's own failure log says Unavailable.
			if recover() != nil || !returned {
				result = status.Error(codes.Unavailable, b.failed)
			}
			<-b.slots
			decided <- result
		}()
		result = call(bounded)
		returned = true
	}()
	select {
	case <-bounded.Done():
		return status.FromContextError(bounded.Err()).Err()
	case err := <-decided:
		if bounded.Err() != nil {
			return status.FromContextError(bounded.Err()).Err()
		}
		if err == nil {
			return nil
		}
		if _, known := status.FromError(err); known {
			return err
		}
		return status.Error(codes.Unavailable, b.failed)
	}
}

// prepared is what `prepare` answers, with a slot taken. A panic in it --
// a copy of a message that cannot be made -- gives the slot back and is
// Unavailable, as a callee's panic is: it panicked holding a slot nobody
// would give back, and every one lost was a call refused for good. Like a
// callee's, it is recovered without a trace: the panic's value and stack are
// dropped, and the caller's failure log says only Unavailable.
//
// A runtime.Goexit here is not recovered, and cannot be: it ends the caller's
// own goroutine, which is the one asking, and the slot goes with it. prepare
// is payday's code, copying messages, and does not call it.
func (b *Bound) prepared(prepare func() func(context.Context) error) (call func(context.Context) error, err error) {
	defer func() {
		if recover() != nil {
			<-b.slots
			call, err = nil, status.Error(codes.Unavailable, b.failed)
		}
	}()
	return prepare(), nil
}
