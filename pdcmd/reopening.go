package pdcmd

import (
	"context"
	"errors"
	"io"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectproto"
	spb "google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/pderr"
)

// Opening describes one attempt to open and receive from a server stream.
type Opening struct {
	// Err is how it ended. A gRPC status or Connect v2 error supplies the
	// code, the payday reason and how long the server said to wait, even
	// through wrapping. What else is read as a gap is on [Reopening.After].
	Err      error
	Received int           // messages received on this attempt
	Lasted   time.Duration // from asking, including dialling and obtaining a credential

	// For another transport, supply the equivalent gRPC code and payday
	// reason directly. A reason alone implies its documented code. There is
	// no place for a wait the server named: such a stream is opened again
	// after the policy's own.
	Code   codes.Code
	Reason pderr.Reason
}

// refusal is what an [Opening] says of how it ended.
type refusal struct {
	code   codes.Code
	reason pderr.Reason  // one this version knows, or none
	wait   time.Duration // what the server said to wait, zero when it did not
	gap    bool          // whether the stream ended, rather than the command reading it
}

func (o Opening) refusal() refusal {
	// The caller's own context, and not [codes.Canceled], which is also what
	// gRPC makes of a peer's RST_STREAM and Connect of a connection that was
	// reset. What it costs: gRPC answers a cancelled context with that code and
	// without the error, so an app that cancels only a context inside the one it
	// checks has its stream opened again. It has to look at that one as well.
	if errors.Is(o.Err, context.Canceled) {
		return refusal{code: codes.Canceled}
	}
	if s, ok := statusOf(o.Err); ok {
		err := s.Err()
		wait, _ := pderr.RetryAfter(err)
		return refusal{code: s.Code(), reason: known(pderr.ReasonOf(err)), wait: wait, gap: true}
	}

	switch {
	case o.Code != codes.OK:
		return refusal{code: o.Code, reason: known(o.Reason), gap: true}
	case o.Reason != "":
		// With no code beside it, a reason this version does not know says
		// nothing at all.
		r := known(o.Reason)
		return refusal{code: r.Code(), reason: r, gap: r != ""}
	case errors.Is(o.Err, context.DeadlineExceeded):
		return refusal{code: codes.DeadlineExceeded, gap: true}
	}

	return refusal{gap: o.Err == nil || errors.Is(o.Err, io.EOF)}
}

// statusOf is the status in err, a Connect error's with its details, so that
// what is beside either is read the same way.
func statusOf(err error) (*status.Status, bool) {
	if err == nil {
		return nil, false
	}
	if s, ok := status.FromError(err); ok {
		return s, true
	}
	e, ok := errors.AsType[*connect.Error](err)
	if !ok || e == nil {
		return nil, false
	}

	// Connect uses gRPC's numeric codes.
	v := &spb.Status{Code: int32(e.Code()), Message: e.Message()}
	for _, d := range e.Details() {
		v.Details = append(v.Details, connectproto.ErrorDetailToAny(d))
	}

	return status.FromProto(v), true
}

// known is r, and none for a reason of a server newer than this: the code
// beside it still says what kind of refusal it is.
func known(r pderr.Reason) pderr.Reason {
	if r.Code() == codes.Unknown {
		return ""
	}

	return r
}

// doorstep is how soon an answer is one a server gave as the stream opened,
// when nothing came before it. See [Opening.outlived].
const doorstep = 5 * time.Second

// outlived is the reason a stream that was open ended for, when that is its
// credential: [pderr.CredentialExpired] or [pderr.CredentialChanged], and
// nothing for any other ending.
//
// # Cut, or refused at the door
//
// The server says `CREDENTIAL_EXPIRED` of both: of a stream whose credential ran
// out while it was open, and of one opened with a credential that had already
// ended, where the handler that read it answered the expiry and served it. The
// first is answered by the next credential. The second, on a command line whose
// credential is not renewed -- a token in a variable, a kept key with an end --
// is answered the same way for ever.
//
// So it is told by what is seen from here: something arrived, or it lasted.
// Neither would do alone. A watch usually begins with the rows it is about, but
// one whose rows are not there to be read begins with silence, and may be silent
// for the hour its credential lasts; judged by what arrived, that is two
// refusals after two hours of working. And judged by the clock alone, a
// credential of a few seconds is never seen to have worked.
//
// The clock is generous, because it runs from the asking: a slow way there, or an
// issuer that took a second to renew the token, is not a stream that was open.
// What it costs is a silent watch whose credentials each last less than this,
// which ends after two of them. What the other mistake costs is a loop, but one
// that goes round no faster than this.
//
// Having the server say something else at the door would tell the two apart with
// no clock. The reason is contract, though, an app's page may read it, and a
// command line meets servers of other versions than its own.
func (o Opening) outlived(v refusal) pderr.Reason {
	if v.code != codes.Unauthenticated || !o.served() {
		return ""
	}
	switch v.reason {
	case pderr.CredentialExpired, pderr.CredentialChanged:
		return v.reason
	}

	return ""
}

func (o Opening) served() bool {
	return o.Received > 0 || o.Lasted >= doorstep
}

// Reopening is the retry policy of watch --retry. Its zero value is ready
// to use. Keep one per logical stream across attempts. A refusal of one
// stream must never spend another stream's retry.
type Reopening struct {
	wait    time.Duration
	refused bool // already retried a credential that had ended before opening
}

// After returns the wait before the next attempt and whether to make it.
// The caller checks its context before asking and while waiting. It owns
// the cursor or snapshot to resume from.
//
// A gap is a nil error, [io.EOF], a gRPC status, a Connect error,
// [context.DeadlineExceeded], and whatever the caller gave a Code or a Reason
// of. Any other error ends it: a message that could not be written to a full
// disk is the command's own failure, and opening the stream again leads back to
// it. [context.Canceled] ends it too, however it is wrapped. A stream that can finish
// should handle completion before calling After.
//
// A wait the server named, as it does of [pderr.RateLimited], is waited when it
// is longer than the policy's own, past the most of that too. It says when and
// never whether: a refusal that ends the stream ends it with one beside it.
//
// Doubling from a quarter of a second and reset by anything arriving. A server
// that is down would otherwise be dialled as fast as the loop goes round, and
// somebody who restarted one wants the first reconnect quick. A stream its
// credential ended was served until then, so the quarter is all it waits and the
// next failure starts from there too. It does wait that: an edit to a policy ends
// every stream of a deployment at once.
//
// A credential that had ended before the stream opened is asked with once more
// and no further. Once, because one can run out between being taken up here and
// being read there, and the next is then a good one. See [Opening.outlived].
func (r *Reopening) After(o Opening) (time.Duration, bool) {
	const least, most = 250 * time.Millisecond, 8 * time.Second

	v := o.refusal()
	if !v.gap || v.code > codes.Unauthenticated || v.reason != "" && v.reason.Code() != v.code {
		return 0, false
	}
	outlived := o.outlived(v) != ""
	if outlived || o.Received > 0 || r.wait == 0 {
		r.wait = least
	}
	if o.served() {
		r.refused = false
	}

	switch {
	case outlived:
		return max(least, v.wait), true
	case v.reason == pderr.CredentialExpired:
		if r.refused {
			return 0, false
		}
		r.refused = true
	case v.reason == pderr.CredentialChanged:
		// Changed again as it was asked with again, which is over once whoever
		// is changing it is done. It backs off as a server that is down does.
	case v.reason == pderr.TooLarge:
		// Of the code a caller waits out, and no smaller for waiting.
		return 0, false
	case !worthRetrying(v.code):
		return 0, false
	}

	wait := r.wait
	r.wait = min(2*wait, most)

	return max(wait, v.wait), true
}

// worthRetrying says whether the same request could answer differently later.
//
// `--retry` is about the connection going, and a status the request itself
// caused is not that: a filter naming a row that is not there, a credential that
// may not read it, an entity whose watch this deployment does not serve. None of
// them are fixed by asking again with the same words, and a loop that tried
// would be a command that never stops and never works -- which is worse than
// the failure it was covering, because it looks like it is doing something.
//
// A credential that ended is the exception among them, and is asked about before
// this is: the next one is another word. See [Reopening.After].
//
// [codes.Canceled] is worth it, since a proxy that cut the stream says it. The
// caller's own cancellation is told by its error. See [Opening.refusal].
func worthRetrying(code codes.Code) bool {
	switch code {
	case codes.InvalidArgument,
		codes.NotFound,
		codes.PermissionDenied,
		codes.Unauthenticated,
		codes.FailedPrecondition,
		codes.Unimplemented:
		return false
	}

	return true
}
