// Package tx runs several writes in one transaction.
//
// The transaction is ent's ([dialect.BeginTx]) and putting a stack on it is the
// generators' runtime's ([enttx.Rebind]). What is here is the order the two are
// written in around an operation, which has one place to get wrong per line: a
// rollback that is not deferred, a server that was not rebound, a commit whose
// error nobody read.
package tx

import (
	"context"

	"github.com/protobuf-orm/ent/dialect"
	"github.com/protobuf-orm/protoc-gen-orm-ent/runtime/enttx"
)

// Do runs f in one transaction, with s rebound onto it.
//
//	err := tx.Do(ctx, s.drv, s.Next(), func(next api.Server, drv dialect.Driver) error {
//		...
//	})
//
// It commits when f answers nil and answers with what the commit did. When f
// answers an error, or panics, it rolls back, and the error or the panic is the
// caller's as it was.
//
// `S` is the app's `Server` interface and not a layer's own type, since that is
// what a layer's `WithDriver` answers with; a server that cannot be rebound is
// [enttx.ErrNotBindable], before f is called. What f writes through anything
// but the `s` and the `drv` it is handed is not in the transaction. A generated
// client is put on it with `ent.NewClient(ent.Driver(drv))`, which f does
// itself, because that type is the app's.
//
// # Inside another transaction
//
// Where drv is already in one that [dialect.BeginTx] began, that one is joined:
// nothing is committed or rolled back here, and what f wrote holds or falls
// with the outer one. So an error out of a Do that joined has undone nothing
// yet, and is one to answer with rather than to carry on past.
//
// # What it leaves out
//
// It does not try again, takes no isolation level, and puts nothing on the
// context. An operation that needs one of those begins its transaction itself.
func Do[S any](ctx context.Context, drv dialect.Driver, s S, f func(s S, drv dialect.Driver) error) error {
	drv, t, err := dialect.BeginTx(ctx, drv)
	if err != nil {
		return err
	}
	// After a commit this does nothing, and it is deferred rather than written
	// at each return so that a panic does not leave a connection in a
	// transaction.
	defer t.Rollback()

	s, err = enttx.Rebind(s, drv)
	if err != nil {
		return err
	}
	if err := f(s, drv); err != nil {
		return err
	}

	return t.Commit()
}
