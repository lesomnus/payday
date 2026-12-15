package frame

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
)

// A call's values, which are one app's as its frame is.
//
// The frame is not all a call carries for the app serving it. Its access
// record's call (`access.Call`), the reason it was made for and what a layer
// said it concerns (`audit.Because`, `audit.Concerning`), what it wrote for
// the watch and for search to see before it answers: each is put in the
// context by that app's chain or its own layers, and read by its generated
// layers by a key of payday's, the same key in every app. A server of another
// app in the same process, handed the context, would read each as its own.
//
// So a call says which app serves it, as a frame says which app it is of
// ([Serving]), and what is one app's call is taken off where another app's
// servers are entered ([For]) and by [Without]. A package whose value is such
// a thing says so with [OfTheCall].

// servingKey is where [Serving] keeps the app.
type servingKey struct{}

// ofTheCall is the keys [OfTheCall] was given: a list that is never changed
// once it is published, and replaced whole by each registration, so that
// reading it -- every `Value` asked of a context [For] or [Without] made --
// takes no lock. Registrations, which happen in `init`, are serialised by mu.
var ofTheCall struct {
	mu   sync.Mutex
	keys atomic.Pointer[[]any]
}

// callKeys is the keys [OfTheCall] was given, none before anything was. A
// list compared with ==, as a context compares its keys, and not a map, which
// would panic on a key of a type that cannot be one.
func callKeys() []any {
	if v := ofTheCall.keys.Load(); v != nil {
		return *v
	}

	return nil
}

// OfTheCall says the values `ctx.Value(key)` answers for each of `keys` are
// one app's call's, as its frame is: what [For] takes off a context of a call
// another app serves, and [Without] off any. Called from a package's `init`,
// with the unexported key the package puts its value under; a value taken off
// reads as none, so whatever reads it must take a nil to be nothing there.
func OfTheCall(keys ...any) {
	ofTheCall.mu.Lock()
	defer ofTheCall.mu.Unlock()

	next := slices.Clone(callKeys())
	for _, k := range keys {
		if !slices.Contains(next, k) {
			next = append(next, k)
		}
	}
	ofTheCall.keys.Store(&next)
}

// Serving answers with `ctx` as the call the app `app` serves: what its
// authentication chain says of every call it lets through (`auth.Interceptor`),
// framed or not, so that another app's servers know what in the context is not
// theirs ([For]). What a call another app serves carried is taken off first,
// as [For] takes it.
func Serving(ctx context.Context, app string) context.Context {
	switch s := servedBy(ctx); {
	case s == app:
		return ctx
	case s != "":
		ctx = taken{ctx, false}
	}

	return context.WithValue(ctx, servingKey{}, app)
}

// ServedBy is the app whose call `ctx` is ([Serving]), and empty for one no
// authentication chain served: a test's, a command's, the deployment's own
// work, or one [Without] took off.
func ServedBy(ctx context.Context) string { return servedBy(ctx) }

func servedBy(ctx context.Context) string {
	v, _ := ctx.Value(servingKey{}).(string)
	return v
}

// carries answers whether `ctx` carries anything of a call: a frame, the app
// serving it, or a value [OfTheCall] names.
func carries(ctx context.Context) bool {
	if _, ok := From(ctx); ok || servedBy(ctx) != "" {
		return true
	}

	for _, k := range callKeys() {
		if ctx.Value(k) != nil {
			return true
		}
	}

	return false
}

// taken is a context with what is one app's call taken off: the app serving
// it and the values [OfTheCall] names, and the frame too where `frame` is
// set. Everything else -- the deadline, the cancellation, every other value
// -- is the context's still, and what is put on it afterwards is read as
// anything is.
type taken struct {
	context.Context
	frame bool
}

func (c taken) Value(k any) any {
	switch k.(type) {
	case servingKey:
		return nil
	case key:
		if c.frame {
			return none{}
		}
	}

	if slices.Contains(callKeys(), k) {
		return nil
	}

	return c.Context.Value(k)
}
