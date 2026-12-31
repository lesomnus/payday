package pderr

import (
	"slices"
	"strings"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/protoadapt"
	"google.golang.org/protobuf/types/known/durationpb"
)

// Domain is the `domain` of every `google.rpc.ErrorInfo` payday answers with.
// A reason is a word of one domain: an app that has reasons of its own says
// them under a domain of its own, and the two never collide.
const Domain = "payday"

// Reason is why payday refused a call, as a program reads it: the `reason` of
// a `google.rpc.ErrorInfo` whose domain is [Domain].
//
// The code says what a caller may do about a refusal, and is enough for most.
// A reason is here only for a cause a caller has to tell from another **of the
// same code** -- a patch's test that did not hold, whose caller reads the row
// again, from a row still in use, whose caller does not. So most refusals have
// none, and [ReasonOf] answers "" for them.
//
// The list is a contract, and the message beside a reason is not: a reason
// keeps its spelling, its meaning and its code, and a sentence is reworded
// whenever a better one is found. The same list is `Reason` in the page
// package's `pderr`, and the table in docs/guide/errors.md; a test holds the
// three together.
type Reason string

const (
	// PatchTestFailed is a Patch or an Apply that tested the row -- its
	// version, or whatever the document tests -- and found it otherwise. The
	// row was written since it was read: read it again.
	PatchTestFailed Reason = "PATCH_TEST_FAILED"

	// RowInUse is an Erase of a row another row still names.
	RowInUse Reason = "ROW_IN_USE"

	// FileNotUploaded is a file named by a digest that nothing was uploaded
	// under for the row's tenant. Upload it, and write the row again.
	FileNotUploaded Reason = "FILE_NOT_UPLOADED"

	// NoDirectUpload is a file that cannot be sent: it would go straight to
	// the deployment's file store, and the store will not take it from a
	// client. No client puts that right, and neither does asking again: say
	// that files cannot be uploaded now, and tell whoever runs the server.
	NoDirectUpload Reason = "NO_DIRECT_UPLOAD"

	// NoTenant is a call served as a member of a tenant, or for one, from a
	// caller who is in none.
	NoTenant Reason = "NO_TENANT"

	// TooManyReadable is a List that names no rows, from a caller who may read
	// more of them than relations narrow a List by. Name the rows, or list
	// them another way; asked again it is refused again.
	TooManyReadable Reason = "TOO_MANY_READABLE"

	// RateLimited is a caller asking faster than it may. The same call is
	// served after the wait [RetryAfter] reads.
	RateLimited Reason = "RATE_LIMITED"

	// FellBehind is a stream that was ended because its subscriber did not
	// keep up, or because its broker lost it. Open it again at once: it begins
	// with what is there now, or is reconciled with a List.
	FellBehind Reason = "FELL_BEHIND"

	// TooLarge is a message, or an upload, larger than the server takes.
	TooLarge Reason = "TOO_LARGE"

	// CallTooCostly is one call that counts as more calls than a caller may
	// make at once -- an AddMany of too many items. Ask for less in each.
	CallTooCostly Reason = "CALL_TOO_COSTLY"

	// UnknownToken is a bearer token this server does not know, or no longer
	// honours. It does not say which of the two, on purpose: told apart, they
	// say to whoever guessed a string that it was once a token.
	UnknownToken Reason = "UNKNOWN_TOKEN"

	// CredentialExpired is a stream that outlived the credential it was opened
	// with. Get another, and open it again.
	CredentialExpired Reason = "CREDENTIAL_EXPIRED"

	// CredentialChanged is a call or a stream whose credential, or what it is
	// allowed, changed under it. Ask again with the same credential.
	CredentialChanged Reason = "CREDENTIAL_CHANGED"

	// NoBroker is a stream of changes asked of a deployment that publishes
	// none. The method is there and nothing is sent on it, however often it is
	// asked.
	NoBroker Reason = "NO_BROKER"

	// MethodClosed is a method the server has and no caller may call: the
	// app writes through it itself. No credential changes it.
	MethodClosed Reason = "METHOD_CLOSED"

	// MethodNotGranted is a method the credential was not made for: its grant
	// lists the methods it may be used for, and this is not one. Use another
	// credential, or have this one's grant name the method.
	//
	// It says the credential is good and whose it is was found, and that it
	// was the credential that refused. It says nothing of what the caller may
	// do: neither the policy nor the handler was asked about the method, and
	// either may refuse it to a wider credential. What those refuse, and a
	// method a delegation does not cover, is `PermissionDenied` with no reason,
	// which is how a caller tells a credential that is too narrow from a person
	// who is not let in.
	//
	// It is of the credential the call was made with. A server that calls
	// another with a credential of its own, and answers its caller with what
	// that one said, would say it of the wrong one.
	MethodNotGranted Reason = "METHOD_NOT_GRANTED"

	// TenantNotGranted is a credential bound to one tenant used outside
	// it, including on a method an account calls as itself. Choose the
	// tenant the credential names or use a different credential. Like
	// [MethodNotGranted], it says nothing about the person's permissions
	// or membership elsewhere.
	TenantNotGranted Reason = "TENANT_NOT_GRANTED"
)

// codeOf is the list, and the one code each reason is answered with.
var codeOf = map[Reason]codes.Code{
	PatchTestFailed:   codes.FailedPrecondition,
	RowInUse:          codes.FailedPrecondition,
	FileNotUploaded:   codes.FailedPrecondition,
	NoDirectUpload:    codes.FailedPrecondition,
	NoTenant:          codes.FailedPrecondition,
	TooManyReadable:   codes.FailedPrecondition,
	RateLimited:       codes.ResourceExhausted,
	FellBehind:        codes.ResourceExhausted,
	TooLarge:          codes.ResourceExhausted,
	CallTooCostly:     codes.InvalidArgument,
	UnknownToken:      codes.Unauthenticated,
	CredentialExpired: codes.Unauthenticated,
	CredentialChanged: codes.Unauthenticated,
	NoBroker:          codes.Unimplemented,
	MethodClosed:      codes.Unimplemented,
	MethodNotGranted:  codes.PermissionDenied,
	TenantNotGranted:  codes.PermissionDenied,
}

// Reasons is every reason there is, in alphabetical order.
func Reasons() []Reason {
	rs := make([]Reason, 0, len(codeOf))
	for r := range codeOf {
		rs = append(rs, r)
	}
	slices.Sort(rs)

	return rs
}

// Code is the code a refusal for this reason has, always. Unknown for a reason
// that is not on the list.
func (r Reason) Code() codes.Code {
	if c, ok := codeOf[r]; ok {
		return c
	}

	return codes.Unknown
}

// Refusef refuses for `r`, with its code, the message made as [fmt.Sprintf]
// makes one, and the reason beside it.
func Refusef(r Reason, format string, args ...any) error {
	return Because(r, status.Errorf(r.Code(), format, args...))
}

// Because puts `r` beside a refusal that is already made, and leaves its code,
// its message and every other detail as they were.
//
// One that has another code than the reason's comes back untouched, and so
// does one that already says a reason of payday's: a reason says what the
// refusal is, and this does not make it another.
func Because(r Reason, err error) error {
	s, ok := status.FromError(err)
	if err == nil || !ok || s.Code() != r.Code() || ReasonOf(err) != "" {
		return err
	}

	return with(s, &errdetails.ErrorInfo{Reason: string(r), Domain: Domain})
}

// After says that the call `err` refuses is served after `wait`, as a
// `google.rpc.RetryInfo` beside it. It is only for a refusal that waiting is
// the answer to: a client that reads one sends the same call again.
func After(wait time.Duration, err error) error {
	s, ok := status.FromError(err)
	if err == nil || !ok {
		return err
	}

	return with(s, &errdetails.RetryInfo{RetryDelay: durationpb.New(wait)})
}

func with(s *status.Status, d protoadapt.MessageV1) error {
	v, err := s.WithDetails(d)
	if err != nil {
		// Only if the detail cannot be marshalled, which these can. The
		// refusal is worth more than what is beside it.
		return s.Err()
	}

	return v.Err()
}

// ReasonOf is the reason payday refused for, and "" for an error that says
// none: one of another domain, one whose code is the whole answer, one that is
// no refusal at all.
//
// It looks through wrapping, as [Violations] does.
func ReasonOf(err error) Reason {
	for _, d := range detailsOf(err) {
		if v, ok := d.(*errdetails.ErrorInfo); ok && v.GetDomain() == Domain {
			return Reason(v.GetReason())
		}
	}

	return ""
}

// RetryAfter is how long the server said to wait before the same call is made
// again, and false for a refusal it did not say it of -- which waiting does
// not answer.
func RetryAfter(err error) (time.Duration, bool) {
	for _, d := range detailsOf(err) {
		if v, ok := d.(*errdetails.RetryInfo); ok {
			return v.GetRetryDelay().AsDuration(), true
		}
	}

	return 0, false
}

func detailsOf(err error) []any {
	s, ok := status.FromError(err)
	if !ok {
		return nil
	}

	return s.Details()
}

// Written gives the reason to what a server the ORM generates -- the `bare`
// package -- refused a write with. The generated Sink calls it on what comes
// back from one; nothing else has to.
//
// Two of its refusals have a cause a caller must tell from the others of
// `FailedPrecondition`, and it says each in a sentence and nothing else: no
// detail, no error value to compare, and not what the database said, which it
// drops. So the sentences are matched, here and nowhere else, whole and with
// their code -- a layer's hook refuses under the same code, so the code alone
// is not enough. The app's own tests make both refusals happen, so a generator
// that rewords one fails there rather than losing the reason in silence.
func Written(err error) error {
	s, ok := status.FromError(err)
	if err == nil || !ok || s.Code() != codes.FailedPrecondition {
		return err
	}

	switch m := s.Message(); {
	case m == "a test in the patch did not hold":
		return Because(PatchTestFailed, err)
	case strings.HasSuffix(m, " is still named by another row and cannot be erased"):
		return Because(RowInUse, err)
	}

	return err
}

// said is what an error says, without the frame gRPC prints around a status:
// "must not be empty", and not "rpc error: code = InvalidArgument desc = must
// not be empty", which is a sentence about the transport inside one about a
// field.
func said(err error) string {
	if s, ok := err.(interface{ GRPCStatus() *status.Status }); ok {
		return s.GRPCStatus().Message()
	}

	return err.Error()
}
