package asset

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/lesomnus/flob"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
)

// What a stored asset refers to, and the two erasures an app asks for.

// claimed is `b` uploaded for `tenant` and claimed by a row of it.
func claimed(t *testing.T, s *Store, tenant pdid.Id, b []byte) string {
	t.Helper()
	d := upload(t, s, tenant, b)
	_, err := s.Claim(context.Background(), tenant, ref(d, 0))
	require.NoError(t, err)
	return d
}

// in is whether the namespace `ns` holds `digest`.
func in(t *testing.T, s *Store, ns string, digest string) bool {
	t.Helper()
	_, err := s.stores.Use(ns).Stat(context.Background(), flob.Digest(digest))
	if errors.Is(err, flob.ErrNotExist) {
		return false
	}
	require.NoError(t, err)
	return true
}

func digestOf(b []byte) string { return string(flob.DigestFromBytes(b)) }

func TestRefOf(t *testing.T) {
	tenant := newTenant()
	d := digestOf([]byte("x"))
	stored := func(url string) *pdpb.Asset {
		return pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Digest: d, Size: 1, Url: url}.Build()}.Build()
	}

	t.Run("a ref this server wrote, under whatever path it was served", func(t *testing.T) {
		for _, url := range []string{
			"/assets/" + tenant.String() + "/" + d,
			"/files/v1/" + tenant.String() + "/" + d,
			"https://files.example/a/" + tenant.String() + "/" + d,
		} {
			r, ok, err := RefOf(stored(url))
			require.NoError(t, err, url)
			require.True(t, ok, url)
			require.Equal(t, Ref{Tenant: tenant, Digest: d}, r, url)
		}

		s := newStore(t, flob.NewMemStores(), Options{Path: "/elsewhere/"})
		r, ok, err := RefOf(stored(s.URL(tenant, d)))
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, tenant, r.Tenant)
	})

	t.Run("nothing to refer to", func(t *testing.T) {
		for _, a := range []*pdpb.Asset{
			nil,
			pdpb.Asset_builder{Embedded: []byte("x")}.Build(),
			pdpb.Asset_builder{Name: "x.pdf"}.Build(),
		} {
			r, ok, err := RefOf(a)
			require.NoError(t, err)
			require.False(t, ok)
			require.Zero(t, r)
		}
	})

	t.Run("a ref this server did not write", func(t *testing.T) {
		for _, a := range []*pdpb.Asset{
			stored(""),
			stored(d),
			stored("/" + d),
			stored("/assets/" + d),
			stored("/assets/" + tenant.String() + "/" + digestOf([]byte("y"))),
			stored("/assets/" + tenant.String() + "/" + d + "/"),
			stored("/assets/" + strings.ToUpper(tenant.String()) + "/" + d),
			stored("/assets/" + pdid.Nil.String() + "/" + d),
			stored("/assets/acme/" + d),
			pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Digest: "md5:x", Url: "/assets/" + tenant.String() + "/md5:x"}.Build()}.Build(),
		} {
			r, ok, err := RefOf(a)
			require.Error(t, err, "%v", a)
			require.False(t, ok, "%v", a)
			require.True(t, r.Tenant.IsZero(), "%v", a)
			require.Equal(t, a.GetRef().GetDigest(), r.Digest, "the digest is answered, to be kept wherever it is")
		}
	})
}

// TestErase: what an app erases now is gone from the tenant's namespace, and
// nothing else is.
func TestErase(t *testing.T) {
	eachStores(t, func(t *testing.T, stores flob.Stores) {
		ctx := context.Background()
		s := newStore(t, stores, Options{})
		tenant, other := newTenant(), newTenant()

		gone := claimed(t, s, tenant, []byte("forgotten"))
		waiting := upload(t, s, tenant, []byte("forgotten, not yet claimed"))
		left := claimed(t, s, tenant, []byte("somebody else's"))
		theirs := claimed(t, s, other, []byte("forgotten"))

		require.NoError(t, s.Erase(ctx, tenant, gone, waiting, digestOf([]byte("never kept"))))
		for _, d := range []string{gone, waiting} {
			require.False(t, in(t, s, NamespaceOf(tenant), d))
		}
		require.True(t, in(t, s, NamespaceOf(tenant), left))
		require.True(t, in(t, s, NamespaceOf(other), theirs), "the same bytes of another tenant are that tenant's")
		_, err := s.Claim(ctx, tenant, ref(waiting, 0))
		require.Equal(t, codes.FailedPrecondition, status.Code(err), "erased from the only namespace that held it")
		_, err = s.Claim(ctx, tenant, ref(gone, 0))
		require.Equal(t, codes.FailedPrecondition, status.Code(err), "erased from this tenant's; the same bytes another tenant holds are that tenant's")

		require.Error(t, s.Erase(ctx, tenant, left, "sha256:no"))
		require.True(t, in(t, s, NamespaceOf(tenant), left), "a call with a digest that is not one erased the rest")
		require.Equal(t, codes.Internal, status.Code(s.Erase(ctx, pdid.Nil, left)))
	})
}

// TestEmpty: a tenant emptied holds nothing and is not listed; another tenant
// is as it was.
func TestEmpty(t *testing.T) {
	eachStores(t, func(t *testing.T, stores flob.Stores) {
		ctx := context.Background()
		s := newStore(t, stores, Options{})
		leaving, staying := newTenant(), newTenant()

		claimed(t, s, leaving, []byte("one"))
		claimed(t, s, leaving, []byte("two"))
		upload(t, s, leaving, []byte("three"))
		kept := claimed(t, s, staying, []byte("one"))

		n, err := s.Empty(ctx, leaving)
		require.NoError(t, err)
		require.Equal(t, 3, n)
		require.NotContains(t, namespaces(t, stores), NamespaceOf(leaving))
		require.True(t, in(t, s, NamespaceOf(staying), kept))
		if dir, ok := stores.(flob.OsStores); ok {
			require.False(t, holds(t, dir.Root(), []byte("two")))
			require.True(t, holds(t, dir.Root(), []byte("one")))
		}
	})
}
