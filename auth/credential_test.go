package auth_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
)

// Which credential a call came with is the store's word about its own row, and
// payday's whole part in it is carrying it, as it carries a token's scope: from
// what the store answered, to the frame a handler reads. These hold it to that
// -- that it arrives, that it is the credential's and not the person's, and
// that nothing else puts one there. The session's is in `authsession`.

var (
	credCameras = []byte{0x01, 0x9b, 0x2c, 0x00, 0x00, 0x00, 0x70, 0x00, 0x80, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01}
	credDoors   = []byte("key-row-07")
)

// credentialed is one person's two keys and a third whose store says nothing.
func credentialed() map[string]auth.Identity {
	at := func(id []byte) auth.Identity {
		v := admin()
		v.Grant = frame.Whole()
		v.CredentialId = id
		return v
	}

	return map[string]auth.Identity{
		"rk_cameras": at(credCameras),
		"rk_doors":   at(credDoors),
		"rk_plain":   at(nil),
	}
}

// credentialOf is the credential the handler of one call read, through `h`.
func credentialOf(t *testing.T, h auth.Handler, r auth.Resolver, token string) []byte {
	t.Helper()

	ctx, err := serve(h, r, nil, incoming("Bearer "+token), getMethod)
	require.NoError(t, err)

	f, ok := frame.From(ctx)
	require.True(t, ok)

	return f.CredentialId()
}

func TestACredentialIdReachesTheHandler(t *testing.T) {
	stores := map[string]func(t *testing.T) auth.Handler{
		"in process": func(t *testing.T) auth.Handler {
			s := auth.NewMemTokenStore()
			for k, v := range credentialed() {
				s.Add(k, v, time.Time{})
			}
			return auth.Bearer(s)
		},
		"over the wire": func(t *testing.T) auth.Handler {
			return auth.Bearer(auth.Remote(dial(t, &tokens{vs: credentialed()})))
		},
	}

	for name, store := range stores {
		t.Run(name, func(t *testing.T) {
			// `known` answers the same frame for every call of one person: the
			// cache a credential's identifier must not be kept in.
			said := known()

			t.Run("each key answers its own, one after the other", func(t *testing.T) {
				x := require.New(t)
				h := store(t)

				x.Equal(credCameras, credentialOf(t, h, said, "rk_cameras"))
				x.Equal(credDoors, credentialOf(t, h, said, "rk_doors"))
				x.Nil(credentialOf(t, h, said, "rk_plain"), "a store that says nothing is nothing, not an empty identifier")
				x.Equal(credCameras, credentialOf(t, h, said, "rk_cameras"))
			})

			t.Run("and at once", func(t *testing.T) {
				h := store(t)

				want := map[string][]byte{"rk_cameras": credCameras, "rk_doors": credDoors, "rk_plain": nil}
				var wg sync.WaitGroup
				for range 16 {
					for token, id := range want {
						wg.Go(func() {
							ctx, err := serve(h, said, nil, incoming("Bearer "+token), getMethod)
							if !assertNoError(t, err) {
								return
							}
							f, _ := frame.From(ctx)
							if string(f.CredentialId()) != string(id) {
								t.Errorf("%s: answered %x, and its own is %x", token, f.CredentialId(), id)
							}
						})
					}
				}
				wg.Wait()
			})

			t.Run("and a stream reads it as a call does", func(t *testing.T) {
				x := require.New(t)
				h := store(t)

				var got []byte
				err := auth.InterceptorStream("app", h, said, nil)(
					nil,
					fakeStream{ctx: incoming("Bearer rk_doors")},
					&grpc.StreamServerInfo{FullMethod: getMethod},
					func(_ any, ss grpc.ServerStream) error {
						got = frame.Must(ss.Context()).CredentialId()
						return nil
					},
				)
				x.NoError(err)
				x.Equal(credDoors, got)
			})

			t.Run("and the frame the resolver keeps is left without one", func(t *testing.T) {
				x := require.New(t)
				h := store(t)

				r := resolverOf(map[string]*frame.Frame{"@acme/admin": frame.New(adminId, acme, frame.Whole())})
				x.Equal(credCameras, credentialOf(t, h, r, "rk_cameras"))

				f, err := r.Resolve(t.Context(), admin())
				x.NoError(err)
				x.Nil(f.CredentialId())
			})
		})
	}
}

// What the frame carries is what the credential said, and only that: a
// resolver that puts one on the frame it answers is not a credential, and a
// header or a certificate has no row to name.
func TestACredentialIdIsOnlyTheCredentials(t *testing.T) {
	x := require.New(t)

	forged := frame.New(adminId, acme, frame.Whole()).WithCredentialId([]byte("someone else's key"))
	r := resolverOf(map[string]*frame.Frame{"@acme/admin": forged})

	ctx, err := serve(auth.Plain(), r, nil, incoming("Plain @acme/admin"), getMethod)
	x.NoError(err)
	x.Nil(frame.Must(ctx).CredentialId())

	// A store that answers none -- every one written before there was such a
	// thing -- answers none.
	s := auth.TokenStoreFunc(func(context.Context, string) (auth.Identity, error) {
		v := admin()
		v.Grant = frame.Whole()
		return v, nil
	})
	x.Nil(credentialOf(t, auth.Bearer(s), r, "rk_anything"))
}

// In a represented call the credential is the one the caller presented: the
// device's key admitted the call, and the person is there by its presence.
func TestARepresentedCallCarriesTheCallersCredential(t *testing.T) {
	x := require.New(t)

	device, person, tenant := pdid.New(200), pdid.New(200), pdid.New(200)
	key := []byte("the device's key")
	h := auth.HandlerFunc(func(context.Context) (auth.Identity, error) {
		return auth.Identity{Id: device.String(), TenantId: tenant.String(), Grant: frame.Whole(), CredentialId: key}, nil
	})
	base := auth.ResolverFunc(func(context.Context, auth.Identity) (*frame.Frame, error) {
		return frame.New(device, tenant, frame.Whole()), nil
	})

	var seen []byte
	verify := func(_ context.Context, c auth.PresenceCall) (*frame.Frame, error) {
		seen = c.Credential.CredentialId
		// A verifier that hands back a frame carrying another credential's
		// changes nothing: the interceptor puts the credential's own on.
		return frame.New(person, tenant, frame.Whole()).WithCredentialId([]byte("the person's own key")), nil
	}

	md := metadata.Pairs(auth.PresenceHeader, "session-a", auth.SubjectHeader, person.String())
	var got *frame.Frame
	_, err := auth.InterceptorUnary("app", h, auth.Represent(base, verify), nil)(
		metadata.NewIncomingContext(t.Context(), md), &emptypb.Empty{}, &grpc.UnaryServerInfo{FullMethod: getMethod},
		func(ctx context.Context, _ any) (any, error) { got, _ = frame.From(ctx); return nil, nil })
	x.NoError(err)
	x.Equal(person, got.Actor)
	x.Equal(device, got.Caller.Actor)
	x.Equal(key, got.CredentialId())
	x.Equal(key, seen, "the verifier is shown which credential the caller came with")
}

func TestIntrospectionCarriesTheCredentialId(t *testing.T) {
	x := require.New(t)

	for _, id := range [][]byte{credCameras, credDoors, {0x00}} {
		v := admin()
		v.Grant = frame.Whole()
		v.CredentialId = id

		res, err := auth.Introspection(v)
		x.NoError(err)
		x.Equal(id, res.GetCredentialId())

		got, err := auth.IdentityFrom(res)
		x.NoError(err)
		x.Equal(id, got.CredentialId, "answered back exactly as it was given")
	}

	// None is none, both ways.
	v := admin()
	v.Grant = frame.Whole()
	res, err := auth.Introspection(v)
	x.NoError(err)
	x.Empty(res.GetCredentialId())
	got, err := auth.IdentityFrom(res)
	x.NoError(err)
	x.Nil(got.CredentialId)

	// And a store that fills the message itself, without the encoder.
	got, err = auth.IdentityFrom(pdpb.TokenIntrospectResponse_builder{Alias: "admin", Tenant: "acme", CredentialId: []byte("row:3")}.Build())
	x.NoError(err)
	x.Equal([]byte("row:3"), got.CredentialId)
}
