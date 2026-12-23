package authsession_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/lesomnus/payday/auth/authsession"
)

// racedStore runs `between` once, after a session is read and before whatever
// is done with it: the moment another request gets in.
type racedStore struct {
	authsession.Store
	between func()
}

func (s *racedStore) Get(ctx context.Context, key string) (authsession.Session, error) {
	v, err := s.Store.Get(ctx, key)
	if f := s.between; f != nil {
		s.between = nil
		f()
	}

	return v, err
}

// TestASignOutIsNotUndoneByARequestInFlight: a request reads the session, the
// person signs out in another tab, and the request goes on to move the idle
// deadline. The session is gone and stays gone, and the request is refused as
// the next one would be.
func TestASignOutIsNotUndoneByARequestInFlight(t *testing.T) {
	x := require.New(t)

	mem := authsession.NewMemStore()
	store := &racedStore{Store: mem}
	s := authsession.New(store, authsession.WithIdle(time.Hour), authsession.WithLifetime(12*time.Hour))

	// Almost stale, so that the next use renews it.
	v, c, err := s.Mint(t.Context(), authsession.Session{Id: actor, Idle: time.Now().Add(time.Minute)})
	x.NoError(err)

	signedOut := false
	store.between = func() {
		s.End(t.Context(), v.Key)
		signedOut = true
	}

	var out headers
	_, err = s.Handler().Handle(grpc.NewContextWithServerTransportStream(carrying(c), &out))
	x.True(signedOut)
	x.ErrorIs(err, authsession.ErrNoSession)
	x.Len(out.md.Get("set-cookie"), 1, "the browser goes on carrying a key nothing holds")

	x.Zero(mem.Len(), "the renewal put the session back")
	_, err = s.Read(t.Context(), v.Key)
	x.ErrorIs(err, authsession.ErrNoSession)
}

// TestARenewalMakesNothing is the contract, held by the store payday ships.
func TestARenewalMakesNothing(t *testing.T) {
	x := require.New(t)

	s := authsession.NewMemStore()
	idle := time.Now().Add(time.Hour)
	x.ErrorIs(s.Renew(t.Context(), "never", idle), authsession.ErrNoSession)
	x.Zero(s.Len())

	v := authsession.Session{Key: "a-key", Id: actor, Expires: time.Now().Add(2 * time.Hour), Held: map[string]string{"token": "rd_x"}}
	x.NoError(s.Put(t.Context(), v))
	x.NoError(s.Renew(t.Context(), v.Key, idle))
	got, err := s.Get(t.Context(), v.Key)
	x.NoError(err)
	v.Idle = idle
	x.Equal(v, got, "a renewal moves one clock and nothing else")
}

// stuckStore holds sessions and cannot write to one it holds.
type stuckStore struct{ authsession.Store }

func (stuckStore) Renew(context.Context, string, time.Time) error { return errors.New("read only") }

// TestARenewalThatFailedCostsTheDeadlineAlone: the session is good, so the
// request is served, and its idle clock is where it was.
func TestARenewalThatFailedCostsTheDeadlineAlone(t *testing.T) {
	x := require.New(t)

	s := authsession.New(stuckStore{authsession.NewMemStore()}, authsession.WithIdle(time.Hour))
	v, _, err := s.Mint(t.Context(), authsession.Session{Id: actor, Idle: time.Now().Add(time.Minute)})
	x.NoError(err)

	got, err := s.Read(t.Context(), v.Key)
	x.NoError(err)
	x.True(v.Idle.Equal(got.Idle))
}
