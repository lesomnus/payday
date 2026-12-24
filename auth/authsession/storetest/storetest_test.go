package storetest

import (
	"context"
	"crypto/rand"
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/auth/authsession"
	"github.com/lesomnus/payday/frame"
)

var somebody = authsession.Session{Id: "a-person", TenantId: "a-tenant"}

func TestStoresPaydayShips(t *testing.T) {
	t.Run("MemStore", func(t *testing.T) {
		Run(t, func(*testing.T) (authsession.Store, authsession.Session) {
			return authsession.NewMemStore(), somebody
		})
	})
	t.Run("Sealed", func(t *testing.T) {
		Run(t, func(t *testing.T) (authsession.Store, authsession.Session) {
			k := make([]byte, authsession.KeySize)
			_, _ = rand.Read(k)
			s, err := authsession.NewSealed(k)
			require.NoError(t, err)

			return s, somebody
		})
	})
}

// table is a store as an app writes one on a table: a row under the digest of
// its key, the grant as bytes, times to the microsecond.
type table struct {
	mu   sync.Mutex
	rows map[string]row
}

type row struct {
	v     authsession.Session
	grant []byte
}

func newTable() *table { return &table{rows: map[string]row{}} }

func (s *table) Put(_ context.Context, v authsession.Session) error {
	if len(v.Held) > 0 {
		return authsession.ErrCannotHold
	}
	g, err := authsession.MarshalGrant(v.Grant)
	if err != nil {
		return err
	}
	key := v.Key
	v.Key, v.Grant, v.CredentialId = "", frame.Grant{}, nil
	for _, at := range []*time.Time{&v.DateAuthenticated, &v.Expires, &v.Idle} {
		*at = at.UTC().Truncate(time.Microsecond)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows[string(authsession.Digest(key))] = row{v, g}

	return nil
}

func (s *table) Renew(_ context.Context, key string, idle time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rows[string(authsession.Digest(key))]
	if !ok {
		return authsession.ErrNoSession
	}
	r.v.Idle = idle
	s.rows[string(authsession.Digest(key))] = r

	return nil
}

func (s *table) Get(_ context.Context, key string) (authsession.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rows[string(authsession.Digest(key))]
	if !ok {
		return authsession.Session{}, authsession.ErrNoSession
	}
	g, err := authsession.UnmarshalGrant(r.grant)
	r.v.Key, r.v.Grant = key, g

	return r.v, err
}

func (s *table) Del(_ context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.rows, string(authsession.Digest(key)))

	return nil
}

func TestAStoreWrittenWithTheHelpers(t *testing.T) {
	Run(t, func(*testing.T) (authsession.Store, authsession.Session) { return newTable(), somebody })
}

// bent is a store with one thing wrong in it.
type bent struct {
	authsession.Store
	put   func(v *authsession.Session)
	get   func(v *authsession.Session, err *error)
	renew func(s authsession.Store, key string, idle time.Time) error
	del   func(s authsession.Store, key string) error
}

func (s bent) Put(ctx context.Context, v authsession.Session) error {
	if s.put != nil {
		s.put(&v)
	}

	return s.Store.Put(ctx, v)
}

func (s bent) Get(ctx context.Context, key string) (authsession.Session, error) {
	v, err := s.Store.Get(ctx, key)
	if s.get != nil {
		s.get(&v, &err)
	}

	return v, err
}

func (s bent) Renew(ctx context.Context, key string, idle time.Time) error {
	if s.renew != nil {
		return s.renew(s.Store, key, idle)
	}

	return s.Store.Renew(ctx, key, idle)
}

func (s bent) Del(ctx context.Context, key string) error {
	if s.del != nil {
		return s.del(s.Store, key)
	}

	return s.Store.Del(ctx, key)
}

// failed is a test a rule fails without failing this one.
type failed struct{ said string }

func (f *failed) Errorf(format string, args ...any) { f.said += fmt.Sprintf(format, args...) }
func (f *failed) FailNow()                          { runtime.Goexit() }

// TestAStoreThatIsWrongIsCaught: every rule is broken by some store here, and
// is what says so.
func TestAStoreThatIsWrongIsCaught(t *testing.T) {
	kept, unknown, held := "a session is answered as it was kept", "a time that is not known is not made up", "what a session holds is kept or refused"
	expired, idled := "an expired session is forgotten or answered as expired", "a session past its idle deadline is forgotten or answered as such"
	moves, makes, undoes := "a renewal moves the idle deadline and nothing else", "a renewal makes no session", "a renewal under way does not undo a sign-out"

	caught := map[string]bool{}
	for _, tc := range []struct {
		name string
		bent bent
		by   string
		says string
	}{
		{"drops when the sign-in was proved", bent{put: func(v *authsession.Session) { v.DateAuthenticated = time.Time{} }}, kept, "DateAuthenticated"},
		{"answers when the row was made for it", bent{put: func(v *authsession.Session) { v.DateAuthenticated = time.Now() }}, unknown, "DateAuthenticated"},
		{"does not answer the key", bent{get: func(v *authsession.Session, _ *error) { v.Key = "" }}, kept, "Key"},
		{"drops the tenant", bent{put: func(v *authsession.Session) { v.TenantId = "" }}, kept, "TenantId"},
		{"names the session anew", bent{put: func(v *authsession.Session) { v.CredentialId = []byte{1} }}, kept, "CredentialId"},
		{"has no idle clock", bent{put: func(v *authsession.Session) { v.Idle = time.Time{} }}, kept, "Idle"},
		{"keeps every grant as the whole one", bent{put: func(v *authsession.Session) { v.Grant = frame.Whole() }}, "a grant is neither widened nor lost", "Grant"},
		{"drops what it is to hold", bent{put: func(v *authsession.Session) { v.Held = nil }}, held, "dropped"},
		{"moves the expiry", bent{put: func(v *authsession.Session) { v.Expires = time.Now().Add(time.Hour) }}, expired, "an hour ago"},
		{"moves the idle deadline", bent{put: func(v *authsession.Session) { v.Idle = time.Now().Add(time.Hour) }}, idled, "a minute ago"},
		{"answers a key it does not hold", bent{get: func(_ *authsession.Session, err *error) { *err = nil }}, "a key that names nothing is ErrNoSession", ""},
		{"does not renew", bent{renew: func(authsession.Store, string, time.Time) error { return nil }}, moves, "Idle"},
		{"makes the session it renews", bent{renew: func(s authsession.Store, key string, idle time.Time) error {
			v, _ := s.Get(context.Background(), key)
			v.Key, v.Idle = key, idle

			return s.Put(context.Background(), v)
		}}, makes, ""},
		{"reads and then writes", bent{renew: func(s authsession.Store, key string, idle time.Time) error {
			v, err := s.Get(context.Background(), key)
			if err != nil {
				return err
			}
			time.Sleep(time.Millisecond)
			v.Idle = idle

			return s.Put(context.Background(), v)
		}}, undoes, ""},
		{"does not remove", bent{del: func(authsession.Store, string) error { return nil }}, "removing a session ends that one", ""},
		{"refuses to remove what is not there", bent{del: func(s authsession.Store, key string) error {
			if _, err := s.Get(context.Background(), key); err != nil {
				return err
			}

			return s.Del(context.Background(), key)
		}}, "removing what is not there is not an error", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)
			ran := false
			for _, r := range rules {
				if r.name != tc.by {
					continue
				}
				ran = true
				caught[r.name] = true

				f := &failed{}
				tc.bent.Store = authsession.NewMemStore()
				var wg sync.WaitGroup
				wg.Go(func() { r.holds(kit{require.New(f), t.Context(), tc.bent, somebody}) })
				wg.Wait()
				x.NotEmpty(f.said, "it passed")
				x.Contains(f.said, tc.says)
			}
			x.True(ran, "no such rule")
		})
	}
	for _, r := range rules {
		require.True(t, caught[r.name], "nothing here breaks %q", r.name)
	}
}
