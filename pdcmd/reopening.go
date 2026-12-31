package pdcmd

import (
	"context"
	"errors"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/lesomnus/payday/pderr"
)

// Opening describes one attempt to open and receive from a server stream.
type Opening struct {
	// Err is how it ended. A gRPC status or Connect v2 error supplies
	// both the code and payday reason, even through wrapping.
	Err      error
	Received int           // messages received on this attempt
	Lasted   time.Duration // from asking, including dialling and obtaining a credential

	// For another transport, supply the equivalent gRPC code and payday
	// reason directly. A reason alone implies its documented code.
	Code   codes.Code
	Reason pderr.Reason
}

func (o Opening) refusal() (codes.Code, pderr.Reason) {
	if errors.Is(o.Err, context.Canceled) {
		return codes.Canceled, ""
	}
	if o.Err != nil {
		if s, ok := status.FromError(o.Err); ok {
			return s.Code(), pderr.ReasonOf(o.Err)
		}
		if e, ok := errors.AsType[*connect.Error](o.Err); ok && e != nil {
			// Connect uses gRPC's numeric codes. Only the typed detail
			// from payday can grant a retry of an authentication refusal.
			code := codes.Code(e.Code())
			for _, d := range e.Details() {
				if d == nil || d.Type != "google.rpc.ErrorInfo" {
					continue
				}
				var info errdetails.ErrorInfo
				if err := proto.Unmarshal(d.Value, &info); err == nil && info.GetDomain() == pderr.Domain {
					return code, pderr.Reason(info.GetReason())
				}
			}
			return code, ""
		}
	}
	if o.Code == codes.OK && o.Reason != "" {
		return o.Reason.Code(), o.Reason
	}
	return o.Code, o.Reason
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
func (o Opening) outlived(code codes.Code, reason pderr.Reason) pderr.Reason {
	if code != codes.Unauthenticated || !o.served() {
		return ""
	}
	switch reason {
	case pderr.CredentialExpired, pderr.CredentialChanged:
		return reason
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
// the cursor or snapshot to resume from. EOF and a nil error mean a gap,
// as they do for watch. A stream that can finish should handle completion
// before calling After.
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

	code, reason := o.refusal()
	if code > codes.Unauthenticated || reason != "" && (reason.Code() == codes.Unknown || reason.Code() != code) {
		return 0, false
	}
	outlived := o.outlived(code, reason) != ""
	if outlived || o.Received > 0 || r.wait == 0 {
		r.wait = least
	}
	if o.served() {
		r.refused = false
	}

	switch {
	case outlived:
		return least, true
	case reason == pderr.CredentialExpired:
		if r.refused {
			return 0, false
		}
		r.refused = true
	case reason == pderr.CredentialChanged:
		// Changed again as it was asked with again, which is over once whoever
		// is changing it is done. It backs off as a server that is down does.
	case !worthRetrying(code):
		return 0, false
	}

	wait := r.wait
	r.wait = min(2*wait, most)

	return wait, true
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
func worthRetrying(code codes.Code) bool {
	switch code {
	case codes.Canceled,
		codes.InvalidArgument,
		codes.NotFound,
		codes.PermissionDenied,
		codes.Unauthenticated,
		codes.FailedPrecondition,
		codes.Unimplemented:
		return false
	}

	return true
}
