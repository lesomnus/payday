package authsession_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/auth/authsession"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdid"
)

// A session is a credential with a row, and which row is what a call made
// with it carries as its credential's identifier: so that an app can name
// "this session" -- to end it, to list it -- as it names a key.

// framed is the frame a handler of one call made with `c` reads.
func framed(t *testing.T, h auth.Handler, c *http.Cookie) *frame.Frame {
	t.Helper()

	r := auth.ResolverFunc(func(_ context.Context, id auth.Identity) (*frame.Frame, error) {
		return frame.New(pdid.MustParse(id.Id), pdid.MustParse(id.TenantId), frame.Whole()), nil
	})

	var got *frame.Frame
	_, err := auth.InterceptorUnary("app", h, r, nil)(carrying(c), &emptypb.Empty{}, &grpc.UnaryServerInfo{FullMethod: "/app.RobotService/Get"},
		func(ctx context.Context, _ any) (any, error) { got, _ = frame.From(ctx); return nil, nil })
	require.NoError(t, err)
	require.NotNil(t, got)

	return got
}

func TestASessionSaysWhichItIs(t *testing.T) {
	actor, tenant := pdid.New(200), pdid.New(200)

	stores := map[string]func(t *testing.T) authsession.Store{
		"a store":  func(t *testing.T) authsession.Store { return authsession.NewMemStore() },
		"a sealer": func(t *testing.T) authsession.Store { return sealedWith(t, aKey(t)) },
	}
	for name, store := range stores {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)
			s := authsession.New(store(t))

			one := signIn(t, s, who(actor.String(), tenant.String()))
			two := signIn(t, s, who(actor.String(), tenant.String()))

			// The handler's identity, and the frame the call is served with.
			id, err := s.Handler().Handle(carrying(one))
			x.NoError(err)
			x.Len(id.CredentialId, 16)
			x.Equal(id.CredentialId, framed(t, s.Handler(), one).CredentialId())

			// Asked again, the same; and the same through the recheck a
			// stream is held to.
			x.Equal(id.CredentialId, framed(t, s.Handler(), one).CredentialId())
			x.Equal(id.CredentialId, framed(t, s.Recheck(), one).CredentialId())

			// One person's two sessions are two.
			other := framed(t, s.Handler(), two).CredentialId()
			x.Len(other, 16)
			x.NotEqual(id.CredentialId, other)

			// And it is not the key, nor in it: the key is the credential.
			x.NotContains(one.Value, string(id.CredentialId))
			x.False(strings.Contains(string(id.CredentialId), one.Value))
		})
	}
}

// What Mint answers is the session the store keeps and the handler reads,
// and one a sign-in gave keeps that one.
func TestMintAnswersWhichSessionItMade(t *testing.T) {
	x := require.New(t)
	actor := pdid.New(200)

	store := authsession.NewMemStore()
	s := authsession.New(store)

	v, c, err := s.Mint(t.Context(), authsession.Session{Id: actor.String(), Grant: frame.Whole()})
	x.NoError(err)
	x.Len(v.CredentialId, 16)

	kept, err := store.Get(t.Context(), c.Value)
	x.NoError(err)
	x.Equal(v.CredentialId, kept.CredentialId)

	id, err := s.Handler().Handle(carrying(c))
	x.NoError(err)
	x.Equal(v.CredentialId, id.CredentialId)

	// A sign-in that knows its row already -- a store whose rows are made by
	// the identity store -- says so, and that is the one.
	row := []byte("session-row-07")
	v, c, err = s.Mint(t.Context(), authsession.Session{Id: actor.String(), Grant: frame.Whole(), CredentialId: row})
	x.NoError(err)
	x.Equal(row, v.CredentialId)
	id, err = s.Handler().Handle(carrying(c))
	x.NoError(err)
	x.Equal(row, id.CredentialId)
}

// A store that answers none -- one written before there was such a thing --
// is a session the frame says nothing about.
func TestAStoreThatSaysNothingSaysNothing(t *testing.T) {
	x := require.New(t)
	actor, tenant := pdid.New(200), pdid.New(200)

	s := authsession.New(forgetful{authsession.NewMemStore()})
	c := signIn(t, s, who(actor.String(), tenant.String()))

	x.Nil(framed(t, s.Handler(), c).CredentialId())
}

// forgetful is a store that keeps a session's every field but which it is.
type forgetful struct{ *authsession.MemStore }

func (s forgetful) Get(ctx context.Context, key string) (authsession.Session, error) {
	v, err := s.MemStore.Get(ctx, key)
	v.CredentialId = nil
	return v, err
}
