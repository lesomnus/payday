package webcall

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/lesomnus/otx/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/lesomnus/payday/grpcx"
	"github.com/lesomnus/payday/pderr"
)

// chained is an error [Call] answered whose cause the door's chain said: a
// status, wrapped only so that [StatusOf] does not say the cause again. It is read as the error it wraps -- its
// status as gRPC reads that error's, and errors.Is and errors.As through it.
type chained struct{ err error }

func (e *chained) Error() string { return e.err.Error() }

func (e *chained) Unwrap() error { return e.err }

func (e *chained) GRPCStatus() *status.Status {
	s, _ := status.FromError(e.err)
	return s
}

// Refuse answers `err` as a transcoded call's refusal is answered: the status
// [HTTPStatus] gives its code, and Connect's JSON of it. An error that carries
// no status is [StatusOf]'s.
//
// But for what is refused for [pderr.TooLarge], as a transcoded call's is: 413
// and not 429, though both are `resource_exhausted`, since a client told 429
// waits and sends the same request again. A route that means something else the
// code's status does not say writes [Answer] itself.
func Refuse(ctx context.Context, w http.ResponseWriter, method string, err error) {
	st := StatusOf(ctx, method, err)
	code := HTTPStatus(st.Code())
	if pderr.ReasonOf(st.Err()) == pderr.TooLarge {
		code = http.StatusRequestEntityTooLarge
	}
	Answer(w, code, st)
}

// StatusOf is the status `err` is answered with. An error that is not a status
// at all -- nothing the chain or a generated server answers, so a bug -- is
// answered as the chain answers one, `Internal` in words of its own, and is
// said on the log under `method`: its own words are not the caller's to read.
//
// A status passes as it is, and one that is `Internal` over an error of its
// own has that cause logged once at ERROR, as the chain logs it
// ([grpcx.RecordCause]) -- unless the error is one [Call] answered whose
// cause the chain said already.
func StatusOf(ctx context.Context, method string, err error) *status.Status {
	st, ok := status.FromError(err)
	if ok {
		var c *chained
		if !errors.As(err, &c) {
			grpcx.RecordCause(ctx, method, err)
		}
		return st
	}

	log.From(ctx).ErrorContext(ctx, "answered an error that carries no status",
		slog.String("grpc.method", method),
		slog.Any("err", err),
	)

	return status.New(codes.Internal, "the server failed to answer this; it is on its log")
}

// Answer writes `st` as a Connect error with the HTTP status `code`, which is
// what a transcoded call's failure is written as: `{"code": ..., "message":
// ..., "details": [...]}`, each detail its type, its bytes in base64 and,
// where it is known here, the same as JSON.
//
// A length and an ETag already on the response are taken off: they were of
// an answer this is not.
func Answer(w http.ResponseWriter, code int, st *status.Status) {
	e := wireError{Code: codeNames[st.Code()], Message: st.Message()}
	for _, d := range st.Proto().GetDetails() {
		v := wireDetail{
			Type:  string(d.MessageName()),
			Value: base64.RawStdEncoding.EncodeToString(d.GetValue()),
		}
		if m, err := d.UnmarshalNew(); err == nil {
			if b, err := protojson.Marshal(m); err == nil {
				v.Debug = b
			}
		}
		e.Details = append(e.Details, v)
	}
	b, _ := json.Marshal(e)

	h := w.Header()
	h.Del("Content-Length")
	h.Del("ETag")
	h.Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(b)
}

type wireError struct {
	Code    string       `json:"code"`
	Message string       `json:"message,omitempty"`
	Details []wireDetail `json:"details,omitempty"`
}

type wireDetail struct {
	Type  string          `json:"type"`
	Value string          `json:"value"`
	Debug json.RawMessage `json:"debug,omitempty"`
}

// codeNames are the codes as Connect writes them, which is what a page's
// client reads a code from.
//
// Written out rather than read off `connectrpc.com/connect`, which this is
// the only use of here: this is reached through `asset`, and `asset` through
// `config`, so it is in every module an adapter registers itself with
// `config` from, each of which would then require Connect for sixteen words.
var codeNames = map[codes.Code]string{
	codes.Canceled:           "canceled",
	codes.Unknown:            "unknown",
	codes.InvalidArgument:    "invalid_argument",
	codes.DeadlineExceeded:   "deadline_exceeded",
	codes.NotFound:           "not_found",
	codes.AlreadyExists:      "already_exists",
	codes.PermissionDenied:   "permission_denied",
	codes.ResourceExhausted:  "resource_exhausted",
	codes.FailedPrecondition: "failed_precondition",
	codes.Aborted:            "aborted",
	codes.OutOfRange:         "out_of_range",
	codes.Unimplemented:      "unimplemented",
	codes.Internal:           "internal",
	codes.Unavailable:        "unavailable",
	codes.DataLoss:           "data_loss",
	codes.Unauthenticated:    "unauthenticated",
}

// HTTPStatus is the status a code is answered with over HTTP, as the Connect
// protocol says and the transcoder answers a call.
func HTTPStatus(c codes.Code) int {
	switch c {
	case codes.Canceled:
		return 499
	case codes.InvalidArgument, codes.FailedPrecondition, codes.OutOfRange:
		return http.StatusBadRequest
	case codes.DeadlineExceeded:
		return http.StatusGatewayTimeout
	case codes.NotFound:
		return http.StatusNotFound
	case codes.AlreadyExists, codes.Aborted:
		return http.StatusConflict
	case codes.PermissionDenied:
		return http.StatusForbidden
	case codes.ResourceExhausted:
		return http.StatusTooManyRequests
	case codes.Unimplemented:
		return http.StatusNotImplemented
	case codes.Unavailable:
		return http.StatusServiceUnavailable
	case codes.Unauthenticated:
		return http.StatusUnauthorized
	}

	return http.StatusInternalServerError
}
