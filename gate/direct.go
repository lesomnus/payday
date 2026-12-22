package gate

import (
	"context"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdpb"
)

// Covered holds a delegated caller ([frame.Frame.Delegated]) to the methods its
// delegation covers ([frame.Frame.Covers]): PermissionDenied for one it does not
// cover, and for every method when the verifier said nothing of what it covers.
// A frame that is not delegated, and a call with no frame, are not asked.
//
// [Decide] asks it of every method it decides -- the one gRPC dispatched, and
// each read a cross-type RPC makes under another method's name -- so the
// delegation's list is read here and in no other place: a verifier sets
// Covers from it and need not hold the method to it a second time.
func Covered(ctx context.Context, method string) error {
	f, ok := frame.From(ctx)
	if !ok || f == nil || !f.Delegated {
		return nil
	}
	if f.Covers == nil || !f.Covers(method) {
		return status.Errorf(codes.PermissionDenied, "%s: a delegation is held to the methods it covers, and this one does not cover that", method)
	}
	return nil
}

// Direct enforces (payday.method).direct on the method being served, including
// in-process calls through the generated gate. The transport gate also calls
// it for hand-written services. A permissive app policy cannot widen it.
func Direct(ctx context.Context, method string) error {
	f, ok := frame.From(ctx)
	if !ok || f.Caller == nil {
		return nil
	}
	service, name, ok := strings.Cut(strings.TrimPrefix(method, "/"), "/")
	if !ok {
		return nil
	}
	d, err := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(service + "." + name))
	if err != nil {
		return nil
	}
	m, ok := d.(protoreflect.MethodDescriptor)
	if !ok {
		return nil
	}
	o, _ := proto.GetExtension(m.Options(), pdpb.E_Method).(*pdpb.Method)
	if o.HasDirect() {
		return status.Errorf(codes.PermissionDenied, "%s: the actor must call this directly", method)
	}
	return nil
}
