package auth_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdpb"
)

// TestASignInIsSaidAcrossTheWire: a store's word that a token is its person's
// sign-in reaches the app's handler through [auth.Remote] and [auth.Bearer], a
// key's does not become one, and neither changes what the credential allows.
func TestASignInIsSaidAcrossTheWire(t *testing.T) {
	key, signIn := admin(), admin()
	key.Grant, signIn.Grant = frame.Whole().To(), frame.Whole().To()
	signIn.SignIn = true
	h := auth.Bearer(auth.Remote(dial(t, &tokens{vs: map[string]auth.Identity{"rk_key": key, "rk_terminal": signIn}})))

	for token, want := range map[string]bool{"rk_terminal": true, "rk_key": false} {
		t.Run(token, func(t *testing.T) {
			x := require.New(t)
			got, err := h.Handle(incoming("Bearer " + token))
			x.NoError(err)
			x.Equal(want, got.SignIn)

			_, err = serve(h, known(), nil, incoming("Bearer "+token), getMethod)
			x.ErrorContains(err, "not for that", "payday allows nothing by it")

			// What an app does with it, in a handler of its own.
			app := auth.HandlerFunc(func(ctx context.Context) (auth.Identity, error) {
				id, err := h.Handle(ctx)
				if err == nil && id.SignIn {
					id.Grant = frame.Whole()
				}
				return id, err
			})
			_, err = serve(app, known(), nil, incoming("Bearer "+token), getMethod)
			x.Equal(want, err == nil, "%v", err)
		})
	}
}

// A store of an earlier payday, or one that keeps no such fact, sends nothing.
func TestAStoreThatDoesNotSayIsNoSignIn(t *testing.T) {
	x := require.New(t)
	res, err := auth.Introspection(admin())
	x.NoError(err)
	b, err := proto.Marshal(res)
	x.NoError(err)
	said := &pdpb.TokenIntrospectResponse{}
	x.NoError(proto.Unmarshal(b, said))
	got, err := auth.IdentityFrom(said)
	x.NoError(err)
	x.False(got.SignIn)
}
