package auth

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/lesomnus/otx/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/pderr"
)

// Refusal is a refusal of a credential in the words its caller is told.
//
// A caller nobody has authenticated is told a sentence somebody chose for
// them, and never the words of what was asked about them: a store's name its
// address and its user, a token library's the audiences and the time a token
// ran out. So the interceptor answers a handler's error with the Refusal it
// wraps, or with one sentence for every credential that is no good when it
// wraps none, and writes the rest of what the error says to the log.
//
// It is a type and not a function that makes an error out of text so that one
// is written as a constant, which is the only thing it is for:
//
//	var errRetired = auth.Refusal("this kind of key is retired; make another")
//
//	return auth.Identity{}, fmt.Errorf("%w: %w", errRetired, err)
//
// The caller reads the first half and the log the whole.
type Refusal string

func (v Refusal) Error() string { return string(v) }

// What a caller is told when nothing chose a better sentence, one for each
// thing a caller may do about it.
const (
	sayNotGood     = "this credential is not good here"
	sayUnavailable = "cannot say just now whether this credential is good; try again"
	sayFailed      = "could not say who is calling"
)

// refuse answers a [Handler]'s error with the code that says what the caller
// should do about it, and logs what it does not tell them.
//
// Unauthenticated means "that credential is no good", and a caller who is told
// it throws the credential away and goes to get another one. A handler that
// could not reach the thing it asks must not say that: it would send every
// caller at once to an issuer that is, by assumption, already having a bad
// day, and each of them would discard a token that was never wrong.
//
// So [ErrUnavailable] is asked for before a status is. A status is found
// anywhere in the chain, and [Remote] wraps both -- the upstream error and
// [ErrUnavailable] -- so asked the other way round a token store that was down
// would answer with whatever code the call to it failed with: `Unimplemented`,
// which reads as "the method you called does not exist" and sends nobody to
// look at the store.
func refuse(ctx context.Context, err error) error {
	if errors.Is(err, ErrUnavailable) {
		failed(ctx, err)

		return status.Error(codes.Unavailable, sayUnavailable)
	}
	if v, ok := stated(ctx, err, failed); ok {
		return v
	}

	why := Refusal(sayNotGood)
	errors.As(err, &why)
	refused(ctx, err, why)
	if errors.Is(err, ErrUnknownToken) {
		return pderr.Refusef(pderr.UnknownToken, "%s", ErrUnknownToken)
	}

	return status.Error(codes.Unauthenticated, string(why))
}

// resolveFailed answers a [Resolver]'s refusal, which is not the same question
// [refuse] answers.
//
// A handler that refuses is talking about the credential, so Unauthenticated
// is right when it says nothing more. A resolver that refuses is a query that
// went wrong, and the credential may be perfectly good -- so what it does not
// explain is Internal, and the caller is not sent to fetch a token they
// already have.
//
// What is not passed on is written to the log instead, since the only reader
// who can do anything about it is the one running this.
func resolveFailed(ctx context.Context, err error) error {
	if errors.Is(err, ErrUnavailable) {
		unresolved(ctx, err)

		return status.Error(codes.Unavailable, sayUnavailable)
	}
	if v, ok := stated(ctx, err, unresolved); ok {
		return v
	}

	unresolved(ctx, err)

	return status.Error(codes.Internal, sayFailed)
}

// stated is the answer to an error that is a gRPC status, or wraps one.
//
// A status that refuses the caller is the app's answer to them, written by its
// handler, its resolver or its [Presence], and is given in its own words with
// what is beside them. Its own and not those it was wrapped in, which
// `status.FromError` would put in the message: a wrapper's words are for
// whoever reads the log.
//
// One that says a server failed is not an answer to anybody. It is most often
// not even the app's: a gRPC client that could not dial says so as a status,
// with the address it dialled. So it keeps its code, and its words go to the
// log.
func stated(ctx context.Context, err error, record func(context.Context, error)) (error, bool) {
	var v interface {
		error
		GRPCStatus() *status.Status
	}
	if !errors.As(err, &v) {
		return nil, false
	}

	s := v.GRPCStatus()
	switch c := s.Code(); c {
	case codes.Unavailable:
		record(ctx, err)
		return status.Error(c, sayUnavailable), true
	case codes.OK:
		// An error that says nothing went wrong. Passed on it would be no
		// error at all, and the call would be served.
		record(ctx, err)
		return status.Error(codes.Internal, sayFailed), true
	case codes.Canceled, codes.DeadlineExceeded, codes.Unknown, codes.Unimplemented, codes.Internal, codes.DataLoss:
		// One in these words already -- `account` answers one -- has its
		// cause on the log.
		if s.Message() != sayFailed {
			record(ctx, err)
		}
		return status.Error(c, sayFailed), true
	}

	refused(ctx, err, Refusal(v.Error()))

	return s.Err(), true
}

// failed is the record of a handler that could not answer: the caller is told
// that, and only this says why.
func failed(ctx context.Context, err error) {
	log.From(ctx).ErrorContext(ctx, "could not say whether a credential is good", slog.Any("error", err))
}

// refused is the record of what a refusal kept from its caller, and there is
// none where it kept nothing: that a call was refused is the call log's to say,
// and a browser holding a session that ended is refused on every call it makes.
func refused(ctx context.Context, err error, why Refusal) {
	said := err.Error()
	var u untold
	if errors.As(err, &u) {
		said += ": " + u.why
	} else if by, ok := strings.CutSuffix(said, string(why)); ok && (by == "" || by == BearerScheme+": " || by == PlainScheme+": ") {
		return
	}

	log.From(ctx).WarnContext(ctx, "a credential was refused", slog.String("error", said))
}

// unresolved is the record of a resolver that could not answer. It is the
// answer's, and a deadline's that passed while the resolver was asked.
func unresolved(ctx context.Context, err error) {
	log.From(ctx).ErrorContext(ctx, "could not resolve who is calling", slog.Any("error", err))
}

// untold is an error with something beside it that is for the log alone, and is
// in none of its words: what a [TokenStore] said of a token it refused. It is
// not wrapped either, so that nothing a store fails with is taken for an answer
// of this package's.
type untold struct {
	error
	why string
}

func (v untold) Unwrap() error { return v.error }
