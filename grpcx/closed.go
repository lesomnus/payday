package grpcx

import (
	"context"
	"strings"

	"google.golang.org/grpc"

	"github.com/lesomnus/payday/pderr"
)

// Closed refuses the methods `is` names before they reach a handler.
//
// It is a transport rule and not a layer of the server stack, and the
// difference is the whole point: what it closes is what a *caller* may ask
// for, and everything behind it goes on working. An RPC written by hand can
// still be implemented with the RPC that is closed -- which is exactly what
// the general write is for. See docs/guide/commands.md, "5. An RPC of your
// own".
func Closed(is func(method string) bool) []grpc.ServerOption {
	if is == nil {
		return nil
	}

	return []grpc.ServerOption{
		grpc.ChainUnaryInterceptor(ClosedUnary(is)),
		grpc.ChainStreamInterceptor(ClosedStream(is)),
	}
}

func ClosedUnary(is func(method string) bool) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		// Nothing is closed, which is what a deployment that closed nothing
		// has. The guard is here as well as in [Closed] because the bare
		// interceptors are the shape everything else takes them in.
		if is != nil && is(info.FullMethod) {
			return nil, ErrClosed(info.FullMethod)
		}

		return handler(ctx, req)
	}
}

func ClosedStream(is func(method string) bool) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		if is != nil && is(info.FullMethod) {
			return ErrClosed(info.FullMethod)
		}

		return handler(srv, ss)
	}
}

// ErrClosed is Unimplemented rather than PermissionDenied because this is not
// about who is asking. Nobody may, and no credential changes it -- which is
// also what a caller reading the reflection listing should take from finding
// the method there.
//
// It is exported for what applies the rule to a method gRPC did not dispatch
// -- a row a Watch reads for its subscriber (`resource.Guard`) -- which has to
// refuse in the same words the transport would have -- and for the generated
// layer that refuses a write the schema closes (`pd.Closed`), which says `why`
// as the schema does: what writes the row instead.
func ErrClosed(method string, why ...string) error {
	said := method + " is not served; it is how the servers write, not how a caller asks"
	if len(why) > 0 {
		said += ": " + strings.Join(why, ", ")
	}

	return pderr.Refusef(pderr.MethodClosed, "%s", said)
}

// GeneralWrite reports whether a method is one of the two general writes every
// generated service has.
//
// `Patch` takes a field per property and `Apply` takes a patch document, and
// between them they can write anything the schema has. That is what makes them
// useful to a server and wrong as an API: what a caller may change, and under
// what conditions, is not something a general write can be told.
func GeneralWrite(method string) bool {
	return strings.HasSuffix(method, "/Patch") || strings.HasSuffix(method, "/Apply")
}
