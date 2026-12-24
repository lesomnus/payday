// Package storetest holds an [authsession.Store] of an app's own to what
// [authsession.Store] and [authsession.Session] say one does.
//
// payday has no store on a table, since which table it is, what a row points at
// and what ending one leaves behind are the app's to decide. What is not the
// app's to decide is here, and most of what a store gets wrong shows nowhere
// else: a sign-in works without the time it was made, and works with a renewal
// that puts back a session signed out a moment before.
//
//	func TestSessions(t *testing.T) {
//		storetest.Run(t, func(t *testing.T) (authsession.Store, authsession.Session) {
//			b := setup(t)
//
//			return session.Store{Db: b.Ent}, authsession.Session{
//				Id:       b.Holder.String(),
//				TenantId: b.Tenant.String(),
//			}
//		})
//	}
package storetest

import (
	"context"
	"crypto/rand"
	"errors"
	"testing"
	"time"
	"uuid"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/auth/authsession"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdid"
)

// Run holds the store `newStore` answers to every rule, each in a test of its
// own with a store of its own.
//
// Beside the store it answers who signs in, as the app's [authsession.Verify]
// would: a [authsession.Session.Id] the store can keep, which for a table that
// points at a holder is one that is there, and the
// [authsession.Session.TenantId] that goes with it, empty in an app that names
// none. Nothing else of that session is read.
//
// Times are given to the microsecond, which is what a table keeps, and are
// compared as instants and not by their location. An
// [authsession.Sealer] is held to what one can do: its session ends by its
// expiry alone, to the second, and what is said of renewing and removing one is
// skipped.
func Run(t *testing.T, newStore func(t *testing.T) (authsession.Store, authsession.Session)) {
	t.Helper()

	for _, r := range rules {
		t.Run(r.name, func(t *testing.T) {
			store, who := newStore(t)
			if _, ok := store.(authsession.Sealer); ok && r.row {
				t.Skip("a sealed session is no row to renew or to remove")
			}

			r.holds(kit{require.New(t), t.Context(), store, who})
		})
	}
}

// kit is what a rule is asked with.
type kit struct {
	*require.Assertions
	ctx   context.Context
	store authsession.Store
	who   authsession.Session
}

// rules is what a store is held to. `row` is one about a row that is written to
// after it was made, which a [authsession.Sealer] has none of.
var rules = []struct {
	name  string
	row   bool
	holds func(x kit)
}{
	{"a session is answered as it was kept", false, func(x kit) {
		v := x.put(x.session())
		x.same(v, x.get(v.Key))
	}},
	{"a grant is neither widened nor lost", false, func(x kit) {
		for _, g := range []frame.Grant{
			{},
			frame.Whole().In(pdid.New(1), pdid.New(1)),
			frame.Whole().Within(pdid.New(2)),
			frame.Whole().To("/app.ThingService/Get"),
			frame.Whole().To(),
		} {
			v := x.session()
			v.Grant = g
			v = x.put(v)
			x.same(v, x.get(v.Key))
		}
	}},
	{"a time that is not known is not made up", false, func(x kit) {
		v := x.session()
		v.DateAuthenticated, v.Idle = time.Time{}, time.Time{}
		v = x.put(v)
		x.same(v, x.get(v.Key))
	}},
	{"what a session holds is kept or refused", false, func(x kit) {
		v := x.session()
		v.Held = map[string]string{"token": "a-token", "state": ""}
		v, err := x.tryPut(v)
		if errors.Is(err, authsession.ErrCannotHold) {
			return
		}
		x.NoError(err)
		x.Equal(v.Held, x.get(v.Key).Held, "dropped, and the app was not told")
	}},
	{"an expired session is forgotten or answered as expired", false, func(x kit) {
		v := x.session()
		v.Idle = time.Time{}
		v.Expires = now().Add(-time.Hour)
		v = x.put(v)
		got, err := x.store.Get(x.ctx, v.Key)
		if errors.Is(err, authsession.ErrNoSession) {
			return
		}
		x.NoError(err)
		x.True(got.Dead(time.Now()), "it expired an hour ago, and is answered as one that expires at %v", got.Expires)
	}},
	{"a session past its idle deadline is forgotten or answered as such", true, func(x kit) {
		v := x.session()
		v.Idle = now().Add(-time.Minute)
		v = x.put(v)
		got, err := x.store.Get(x.ctx, v.Key)
		if errors.Is(err, authsession.ErrNoSession) {
			return
		}
		x.NoError(err)
		x.True(got.Dead(time.Now()), "it went stale a minute ago, and is answered as one that does at %v", got.Idle)
	}},
	{"a key that names nothing is ErrNoSession", false, func(x kit) {
		x.put(x.session())
		x.gone(rand.Text())
		x.gone("")
	}},
	{"a renewal moves the idle deadline and nothing else", true, func(x kit) {
		v, other := x.put(x.session()), x.put(x.session())
		v.Idle = v.Idle.Add(17 * time.Minute)
		x.NoError(x.store.Renew(x.ctx, v.Key, v.Idle))
		x.same(v, x.get(v.Key))
		x.same(other, x.get(other.Key))
	}},
	{"a renewal makes no session", true, func(x kit) {
		never, v := rand.Text(), x.put(x.session())
		x.NoError(x.store.Del(x.ctx, v.Key))
		for _, key := range []string{never, v.Key} {
			x.ErrorIs(x.store.Renew(x.ctx, key, v.Idle), authsession.ErrNoSession)
			x.gone(key)
		}
	}},
	// A store that reads and then writes is caught by the two meeting, which is
	// likely over this many and not certain.
	{"a renewal under way does not undo a sign-out", true, func(x kit) {
		for range 50 {
			v := x.put(x.session())

			asking, done := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(done)
				close(asking)
				_ = x.store.Renew(x.ctx, v.Key, v.Idle.Add(time.Minute))
			}()
			<-asking
			err := x.store.Del(x.ctx, v.Key)
			<-done

			x.NoError(err)
			x.gone(v.Key)
		}
	}},
	{"removing a session ends that one", true, func(x kit) {
		v, other := x.put(x.session()), x.put(x.session())
		x.NoError(x.store.Del(x.ctx, v.Key))
		x.gone(v.Key)
		x.same(other, x.get(other.Key))
	}},
	{"removing what is not there is not an error", true, func(x kit) {
		v := x.put(x.session())
		x.NoError(x.store.Del(x.ctx, v.Key))
		x.NoError(x.store.Del(x.ctx, v.Key))
		x.NoError(x.store.Del(x.ctx, rand.Text()))
	}},
}

func now() time.Time { return time.Now().Truncate(time.Microsecond) }

// session is a sign-in of whoever the app named, with every field said but
// [authsession.Session.Held]. The sign-in was proved some time ago, so that a
// store that answers with the time of the row is told from one that kept it.
func (x kit) session() authsession.Session {
	id, at := uuid.NewV7(), now()

	return authsession.Session{
		Id:                x.who.Id,
		TenantId:          x.who.TenantId,
		CredentialId:      id[:],
		Grant:             frame.Whole(),
		DateAuthenticated: at.Add(-3 * time.Hour),
		Idle:              at.Add(30 * time.Minute),
		Expires:           at.Add(12 * time.Hour),
	}
}

func (x kit) tryPut(v authsession.Session) (authsession.Session, error) {
	v.Key = rand.Text() + rand.Text()
	if s, ok := x.store.(authsession.Sealer); ok {
		v.Idle, v.Expires = time.Time{}, v.Expires.Truncate(time.Second)

		var err error
		if v.Key, err = s.Seal(v); err != nil {
			return v, err
		}
	}

	return v, x.store.Put(x.ctx, v)
}

func (x kit) put(v authsession.Session) authsession.Session {
	v, err := x.tryPut(v)
	x.NoError(err)

	return v
}

func (x kit) get(key string) authsession.Session {
	v, err := x.store.Get(x.ctx, key)
	x.NoError(err)

	return v
}

func (x kit) gone(key string) {
	_, err := x.store.Get(x.ctx, key)
	x.ErrorIs(err, authsession.ErrNoSession)
}

func (x kit) same(want, got authsession.Session) {
	x.Equal(want.Key, got.Key, "Key: it is what a renewal is asked for by, whatever the row holds in its place")
	x.Equal(want.Id, got.Id, "Id")
	x.Equal(want.TenantId, got.TenantId, "TenantId")
	x.at(want.DateAuthenticated, got.DateAuthenticated, "DateAuthenticated")
	x.at(want.Expires, got.Expires, "Expires")
	x.at(want.Idle, got.Idle, "Idle")

	// By what they allow: two grants of one meaning may be built differently.
	x.Equal(authsession.IdentityOf(want), authsession.IdentityOf(got), "Grant: %+v was kept as %+v", want.Grant, got.Grant)

	// One that keeps none answers none, and the frame then says nothing.
	if len(got.CredentialId) > 0 {
		x.Equal(want.CredentialId, got.CredentialId, "CredentialId: another than the one the sign-in was answered")
	}
}

func (x kit) at(want, got time.Time, field string) {
	x.True(want.Equal(got), "%s: %v was kept as %v", field, want, got)
}
