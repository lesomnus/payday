package asset

import (
	"context"
	"errors"
	"strings"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/protoadapt"

	"github.com/lesomnus/payday/pderr"
)

// ErrTooLarge is what [Store.Upload] answers for more bytes than
// [Store.UploadLimit], as `errors.Is` reads it: ResourceExhausted, which is
// what gRPC answers a message larger than the server takes with, and which a
// handler answers as 413.
var ErrTooLarge = errors.New("asset: larger than the server takes in one upload")

type tooLarge struct {
	// limit is the server's own; zero is that the store takes no file so
	// large in one request.
	limit int64
}

func (e *tooLarge) Error() string { return ErrTooLarge.Error() }

func (e *tooLarge) Is(target error) bool { return target == ErrTooLarge }

func (e *tooLarge) GRPCStatus() *status.Status {
	if e.limit == 0 {
		return status.Convert(pderr.Refusef(pderr.TooLarge, "the file is larger than the file store takes in one upload"))
	}

	return status.Convert(pderr.Refusef(pderr.TooLarge, "the upload is larger than the %d bytes the server takes", e.limit))
}

// StoreError is what this package answers when the flob store failed: an
// Internal status in words of its own, over the store's error.
//
// The store's words are not the caller's to read. A directory store's error
// names the path it failed on, an S3 store's names the bucket and the
// service's reply, and a status carrying either would hand the deployment's
// layout to whoever made the call. So the status says only that it failed,
// and the error is [StoreError.Err] -- [errors.As] and `errors.Unwrap` reach
// it -- for whoever logs it.
//
// [StoreError.Error] is the status's sentence and not the cause's, because a
// caller that wraps this with `%w` makes gRPC answer with the wrapping's text.
type StoreError struct {
	Err error
}

func (e *StoreError) Error() string { return storeFailed.Message() }

func (e *StoreError) Unwrap() error { return e.Err }

func (e *StoreError) GRPCStatus() *status.Status { return storeFailed }

var storeFailed = status.New(codes.Internal, "the file store failed; it is on the server's log")

// failed is `err`, from the store, as it is answered: the context's code when
// the call's context ended and that is what the store says, and otherwise a
// [StoreError].
func failed(ctx context.Context, err error) error {
	if ended := ctx.Err(); ended != nil && errors.Is(err, ended) {
		return status.FromContextError(ended).Err()
	}

	return &StoreError{Err: err}
}

// errUnclaimable is a `ref` whose digest the tenant's namespace does not
// hold, and that no upload of the tenant's straight to a bucket holds either.
//
// FailedPrecondition and not InvalidArgument: the request is well written,
// and what it points at is not there -- never uploaded for this tenant,
// erased since, or uploaded for another. One value for all three, so that
// the refusal says nothing of what another tenant holds. The field rides
// beside the message as [pderr] puts it, in a `google.rpc.BadRequest`, so a
// form reading violations finds it as it finds every other, and the reason
// ([pderr.FileNotUploaded]) beside both.
var errUnclaimable = func() error {
	s, err := status.New(codes.FailedPrecondition, "ref.digest: nothing was uploaded under this digest").
		WithDetails(&errdetails.BadRequest{FieldViolations: []*errdetails.BadRequest_FieldViolation{{
			Field:       "ref.digest",
			Description: "nothing was uploaded under this digest",
		}}})
	if err != nil {
		panic(err)
	}

	return pderr.Because(pderr.FileNotUploaded, s.Err())
}()

// errNoTenant is a call that named no tenant, which is a bug in the caller:
// every file is some tenant's, and the namespace of the nil identifier would
// be one that every caller that forgot shares.
var errNoTenant = status.Error(codes.Internal, "a file is a tenant's, and this was asked of none")

// At is [pderr.At] for what [Store.Claim] answers: it moves every field the
// refusal names to underneath `field`, the FailedPrecondition of a digest
// nothing was uploaded under included, which keeps its code.
//
// A caller of Claim uses this and not pderr.At, because pderr.At hands back
// every code but InvalidArgument untouched -- rightly, for an error it cannot
// know is about a field -- and so would leave that one refusal at
// `ref.digest` while every other landed under the caller's field. What names
// no field -- a [StoreError], a context's code, the call that named no tenant
// -- comes back as it was, as pderr.At hands it back.
func At(field string, err error) error {
	st, ok := status.FromError(err)
	if err == nil || !ok || st.Code() != codes.FailedPrecondition {
		return pderr.At(field, err)
	}

	// A status made anew, never the one handed in: the unclaimable refusal
	// is one value every claim answers with, and a path written into it
	// would be in every refusal after.
	var (
		ws      []string
		details []protoadapt.MessageV1
		moved   bool
	)
	for _, d := range st.Details() {
		b, ok := d.(*errdetails.BadRequest)
		if !ok {
			if m, ok := d.(protoadapt.MessageV1); ok {
				details = append(details, m)
			}
			continue
		}

		vs := make([]*errdetails.BadRequest_FieldViolation, len(b.GetFieldViolations()))
		for i, v := range b.GetFieldViolations() {
			f := join(field, v.GetField())
			vs[i] = &errdetails.BadRequest_FieldViolation{Field: f, Description: v.GetDescription()}
			ws = append(ws, pderr.Violation{Field: f, Why: v.GetDescription()}.String())
		}
		details = append(details, &errdetails.BadRequest{FieldViolations: vs})
		moved = true
	}
	if !moved {
		// A FailedPrecondition about no field: not one of this package's.
		return err
	}

	out, werr := status.New(st.Code(), strings.Join(ws, "; ")).WithDetails(details...)
	if werr != nil {
		return err
	}
	return out.Err()
}

// join puts a path underneath a name, as pderr does: "items" and "[2].x" is
// "items[2].x".
func join(field, sub string) string {
	switch {
	case field == "":
		return sub
	case sub == "":
		return field
	case sub[0] == '[':
		return field + sub
	default:
		return field + "." + sub
	}
}
