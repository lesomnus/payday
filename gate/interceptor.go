package gate

import (
	"context"

	"google.golang.org/grpc"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/grpcx"
)

// Interceptor works out what a call may see and puts it on the frame, so that
// everything behind reads it rather than working it out again.
//
// It is where a [Policy] is consulted, and it is consulted **once**. The wall
// runs once per query and a request makes several -- a Get reads a row and then
// an edge, an Apply reads, writes and reads back -- so a policy asked from in
// there would be asked several times for one call, over a network if it is the
// sort that has one. It is the same shape `auth` uses: an interceptor works out
// who the caller is, and no layer asks again.
//
// A nil policy is not a missing piece. The deployment then sees what payday
// shows on its own: everybody sees their own tenant, and nobody sees more.
//
// It must be installed **behind** whatever says who is calling, since it reads
// the actor. A call that arrives with no frame at all -- health, reflection,
// and whatever else is public -- is passed through untouched.
func Interceptor(p Policy) grpcx.Chain {
	return grpcx.Chain{
		Unary:  []grpc.UnaryServerInterceptor{Unary(p)},
		Stream: []grpc.StreamServerInterceptor{Stream(p)},
	}
}

func Unary(p Policy) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		ctx, err := Decide(ctx, p, info.FullMethod)
		if err != nil {
			return nil, err
		}

		return handler(ctx, req)
	}
}

func Stream(p Policy) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		ctx, err := Decide(ss.Context(), p, info.FullMethod)
		if err != nil {
			return err
		}

		return handler(srv, grpcx.StreamWithContext(ss, ctx))
	}
}

// Decide asks whatever there is to ask and answers with the context the handler
// is served with.
//
// It is exported for what decides a method gRPC did not dispatch: a row a Watch
// reads for its subscriber, held to the Get of its kind (`resource.Guard`),
// and a server in the same process asked by a method of its own. An
// interceptor cannot be called from inside a handler; a function can.
func Decide(ctx context.Context, p Policy, method string) (context.Context, error) {
	f, ok := frame.From(ctx)
	if !ok {
		// Nobody vouched for this, which for a method that got this far means
		// it is one served to anybody. There is nothing to decide and nothing
		// behind it that reads a scope.
		return ctx, nil
	}
	if err := Direct(ctx, method); err != nil {
		return nil, err
	}
	// A delegated caller acts within what its delegation covers, and this is
	// the method being decided: asked of every one, as Direct is.
	if err := Covered(ctx, method); err != nil {
		return nil, err
	}

	c := Call{Actor: f.Actor, Tenant: f.Tenant, Name: f.Name, Row: f.Row, Action: method, Account: f.Account, AsAccount: f.AsAccount()}
	if f.Caller != nil {
		subject := f.Principal()
		c.Caller = f.Caller
		c.Subject = &subject
		c.Presence = f.Presence
	}
	if f.AsAccount() {
		// A call an account makes as itself, which is of the methods its
		// frame was made for and no other -- before a policy is asked, since
		// no answer of one widens it -- and which sees no tenant. Where is not
		// asked: what such a call reads is the layer's to say, by method, and
		// the wall reads that rather than a scope.
		if !f.Calls(method) {
			return nil, ErrNotAsAccount(method)
		}
		if p != nil {
			if err := p.May(ctx, c); err != nil {
				return nil, err
			}
		}

		return frame.Into(ctx, f.WithScope(frame.Nothing)), nil
	}
	if p != nil {
		if err := p.May(ctx, c); err != nil {
			return nil, err
		}
	}

	t, err := holds(ctx, p, f, c)
	if err != nil {
		return nil, err
	}
	// A delegated caller is not asked as a party (see [frame.Frame.Delegated]):
	// an agent given nothing of its own would refuse every call it was
	// delegated, or have to be granted all its people do. The policy above was
	// still handed Caller, Subject and Presence, so it can tell this call from
	// a direct one and from a station's.
	if f.Caller != nil && !f.Delegated {
		caller := f.Caller.Frame(f.Grant).WithApp(f.App())
		as := frame.Into(ctx, caller)
		other := c
		other.Actor, other.Tenant, other.Name, other.Row, other.Account = caller.Actor, caller.Tenant, caller.Name, caller.Row, caller.Account
		if p != nil {
			if err := p.May(as, other); err != nil {
				return nil, err
			}
		}
		allowed, err := holds(as, p, caller, other)
		if err != nil {
			return nil, err
		}
		t = t.Intersect(allowed)
	}

	// The credential last, because it can only take away. A token naming every
	// tenant, held by somebody who may see one, still sees one.
	return frame.Into(ctx, f.WithScope(t.Meet(f.Grant))), nil
}

// holds is what the actor may see, before the credential is met with it.
//
// Without a policy it is their own tenant, and there is no caller it is not.
// **There is deliberately no superuser** -- nothing compares an identifier
// against a well-known one and answers "everything". What a deployment has to
// do for itself, it does through a server the wall was never installed on.
func holds(ctx context.Context, p Policy, f *frame.Frame, c Call) (frame.Tenants, error) {
	if p != nil {
		return p.Where(ctx, c)
	}

	if f.Tenant.IsZero() {
		return frame.Only(), nil
	}
	return frame.Only(f.Tenant), nil
}
