package auth

import "context"

type recheckKey struct{}

// WithRecheck marks a context as one in which a credential is asked about
// again, by this server and not by whoever holds it. `gate.Recheck` asks about
// an open stream in one.
//
// It is what keeps the asking from counting as use. A credential with an idle
// clock is renewed by being used, and a server that asks every minute would so
// keep it good for as long as a stream is open. The context carries it, rather
// than a second handler that does not renew, because a second handler has to be
// built beside the first and named wherever the first is, and one left out is a
// session that never goes idle with nothing to say so. A context passes through
// [Seq] and through every handler that wraps another, an app's own included.
func WithRecheck(ctx context.Context) context.Context {
	return context.WithValue(ctx, recheckKey{}, true)
}

// IsRecheck reports whether a credential is being asked about again
// ([WithRecheck]). A [Handler] that writes when a credential is used -- a
// deadline moved, a last use recorded -- asks this first, and answers the same
// without writing.
func IsRecheck(ctx context.Context) bool {
	v, _ := ctx.Value(recheckKey{}).(bool)

	return v
}
