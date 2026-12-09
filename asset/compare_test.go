package asset

import (
	"context"
	"errors"
	"iter"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lesomnus/flob"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
)

// Files a row lets go of (payday#416): what a stored asset refers to, a claim
// taking a file again, the comparison of what the tenants hold with what the
// rows refer to, and the two erasures an app asks for.

// claimed is `b` claimed for `tenant`, as a file claimed long ago is: its
// upload swept from the inbox, so that what the tenant holds is all there is.
func claimed(t *testing.T, s *Store, tenant pdid.Id, b []byte) string {
	t.Helper()
	ctx := context.Background()
	d := upload(t, s, tenant, b)
	_, err := s.Claim(ctx, tenant, ref(d, 0))
	require.NoError(t, err)
	require.NoError(t, s.stores.Use(inboxNamespace(tenant)).Erase(ctx, flob.Digest(d)))
	return d
}

// addedIn is when the namespace `ns` last took `digest`.
func addedIn(t *testing.T, s *Store, ns string, digest string) time.Time {
	t.Helper()
	info, err := s.stores.Use(ns).Stat(context.Background(), flob.Digest(digest))
	require.NoError(t, err)
	at, err := info.Added(context.Background())
	require.NoError(t, err)
	return at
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

// refs is a sequence of what rows refer to, read whole.
func refs(rs ...Ref) iter.Seq2[Ref, error] {
	return func(yield func(Ref, error) bool) {
		for _, r := range rs {
			if !yield(r, nil) {
				return
			}
		}
	}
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

// TestAClaimTakesAHeldFileAgain: a claim of a file the tenant holds moves its
// `Added` to now, as an upload of bytes the inbox holds does, and leaves its
// labels as they were -- for a ref and for embedded bytes.
func TestAClaimTakesAHeldFileAgain(t *testing.T) {
	eachStores(t, func(t *testing.T, stores flob.Stores) {
		ctx := context.Background()
		s := newStore(t, stores, Options{EmbeddedLimit: 64})
		tenant := newTenant()
		ns := tenantNamespace(tenant)
		labels := flob.Labels{"Kept": {"as it was"}}

		t.Run("a ref", func(t *testing.T) {
			d := claimed(t, s, tenant, []byte("claimed a while ago"))
			require.NoError(t, s.stores.Use(ns).Label(ctx, flob.Digest(d), labels))
			first := addedIn(t, s, ns, d)

			time.Sleep(20 * time.Millisecond)
			_, err := s.Claim(ctx, tenant, ref(d, 0))
			require.NoError(t, err)
			second := addedIn(t, s, ns, d)
			require.True(t, second.After(first), "a second claim left the time of the first: %v, %v", first, second)

			info, err := s.stores.Use(ns).Stat(ctx, flob.Digest(d))
			require.NoError(t, err)
			got, err := info.Labels(ctx)
			require.NoError(t, err)
			require.Equal(t, labels, got)
		})

		t.Run("embedded", func(t *testing.T) {
			b := []byte("embedded twice")
			a := pdpb.Asset_builder{Embedded: b}.Build()
			_, err := s.Claim(ctx, tenant, a)
			require.NoError(t, err)
			d := digestOf(b)
			require.NoError(t, s.stores.Use(ns).Label(ctx, flob.Digest(d), labels))
			first := addedIn(t, s, ns, d)

			time.Sleep(20 * time.Millisecond)
			_, err = s.Claim(ctx, tenant, a)
			require.NoError(t, err)
			require.True(t, addedIn(t, s, ns, d).After(first))

			info, err := s.stores.Use(ns).Stat(ctx, flob.Digest(d))
			require.NoError(t, err)
			got, err := info.Labels(ctx)
			require.NoError(t, err)
			require.Equal(t, labels, got)
		})
	})
}

// TestCompare is the comparison's table: what is kept, what moves, and where
// it goes -- on both stores, by a clock the test sets against the times the
// store says it took each file.
func TestCompare(t *testing.T) {
	eachStores(t, func(t *testing.T, stores flob.Stores) {
		ctx := context.Background()
		hold := time.Hour
		var now time.Time
		s := newStore(t, stores, Options{Hold: hold, Now: func() time.Time { return now }})
		a, b, c := newTenant(), newTenant(), newTenant()

		kept := claimed(t, s, a, []byte("a row refers to it"))
		dropped := claimed(t, s, a, []byte("no row refers to it"))
		shared := claimed(t, s, a, []byte("only the other tenant's row refers to it"))
		claimed(t, s, b, []byte("only the other tenant's row refers to it"))
		unplaced := claimed(t, s, a, []byte("a row this server did not write refers to it"))
		leaving := claimed(t, s, c, []byte("a tenant no row belongs to"))
		again := claimed(t, s, a, []byte("uploaded again since"))
		time.Sleep(20 * time.Millisecond)
		upload(t, s, a, []byte("uploaded again since"))
		fresh := claimed(t, s, a, []byte("claimed a moment ago, its row not written yet"))

		// Every file but the last is older than the hold.
		now = addedIn(t, s, tenantNamespace(a), fresh).Add(hold).Add(-10 * time.Millisecond)
		inboxed := addedIn(t, s, inboxNamespace(a), again)

		v, err := s.Compare(ctx, refs(
			Ref{Tenant: a, Digest: kept},
			Ref{Tenant: a, Digest: kept},
			Ref{Tenant: b, Digest: shared},
			Ref{Digest: unplaced},
		))
		require.NoError(t, err)
		require.Equal(t, 2, v.Refs, "a file two rows refer to is one file")
		require.Equal(t, 1, v.Unplaced)
		require.Equal(t, 4, v.Moved)
		require.Empty(t, v.Healed)
		require.Empty(t, v.Lost)

		for _, f := range []struct {
			tenant pdid.Id
			digest string
			held   bool
		}{
			{a, kept, true},
			{a, dropped, false},
			{a, shared, false},
			{b, shared, true},
			{a, unplaced, true},
			{c, leaving, false},
			{a, again, false},
			{a, fresh, true},
		} {
			_, err := read(t, s, f.tenant, f.digest)
			if f.held {
				require.NoError(t, err, "%s of %s", f.digest, f.tenant)
				require.False(t, in(t, s, inboxNamespace(f.tenant), f.digest))
				continue
			}
			require.Equal(t, codes.NotFound, status.Code(err), "%s of %s is still downloaded", f.digest, f.tenant)
			require.True(t, in(t, s, inboxNamespace(f.tenant), f.digest), "%s of %s was not moved to the inbox", f.digest, f.tenant)
		}
		require.True(t, addedIn(t, s, inboxNamespace(a), again).After(inboxed), "a file the inbox held already waits a hold from its move, not from the upload")

		// A hold after the move, the inboxes' sweep erases what was moved,
		// and a tenant no row belongs to is a tenant of no files.
		moved := addedIn(t, s, inboxNamespace(a), again)
		now = moved.Add(hold).Add(time.Second)
		n, err := s.Sweep(ctx)
		require.NoError(t, err)
		require.Equal(t, 4, n)
		require.NotContains(t, namespaces(t, stores), tenantNamespace(c))
		require.NotContains(t, namespaces(t, stores), inboxNamespace(c))
		require.NotContains(t, namespaces(t, stores), inboxNamespace(a))
		if dir, ok := stores.(flob.OsStores); ok {
			require.False(t, holds(t, dir.Root(), []byte("no row refers to it")), "the bytes of an erased file are still in the directory")
			require.True(t, holds(t, dir.Root(), []byte("a row refers to it")))
		}
	})
}

// TestATakenFileWaitsAHoldFromItsLastClaim: a file claimed long ago and
// claimed again is a file a write is about to refer to, and the hold counts
// from the claim.
func TestATakenFileWaitsAHoldFromItsLastClaim(t *testing.T) {
	eachStores(t, func(t *testing.T, stores flob.Stores) {
		ctx := context.Background()
		hold := time.Hour
		var now time.Time
		s := newStore(t, stores, Options{Hold: hold, Now: func() time.Time { return now }})
		tenant := newTenant()

		d := claimed(t, s, tenant, []byte("claimed long ago"))
		first := addedIn(t, s, tenantNamespace(tenant), d)
		time.Sleep(20 * time.Millisecond)
		_, err := s.Claim(ctx, tenant, ref(d, 0))
		require.NoError(t, err)

		// A hold past the first claim, and not the second.
		now = first.Add(hold).Add(10 * time.Millisecond)
		v, err := s.Compare(ctx, refs())
		require.NoError(t, err)
		require.Zero(t, v.Moved)
		_, err = read(t, s, tenant, d)
		require.NoError(t, err)
	})
}

// TestHeal: a file a row refers to that is in the inbox and not in the
// tenant's namespace is linked back; one in neither is lost and named.
func TestHeal(t *testing.T) {
	eachStores(t, func(t *testing.T, stores flob.Stores) {
		ctx := context.Background()
		hold := time.Hour
		var now time.Time
		s := newStore(t, stores, Options{Hold: hold, Now: func() time.Time { return now }})
		tenant := newTenant()

		d := claimed(t, s, tenant, []byte("moved, and then referred to"))
		now = addedIn(t, s, tenantNamespace(tenant), d).Add(2 * hold)
		v, err := s.Compare(ctx, refs())
		require.NoError(t, err)
		require.Equal(t, 1, v.Moved)
		_, err = read(t, s, tenant, d)
		require.Equal(t, codes.NotFound, status.Code(err))

		nowhere := digestOf([]byte("never kept"))
		v, err = s.Compare(ctx, refs(Ref{Tenant: tenant, Digest: d}, Ref{Tenant: tenant, Digest: nowhere}))
		require.NoError(t, err)
		require.Zero(t, v.Moved)
		require.Equal(t, []Ref{{Tenant: tenant, Digest: d}}, v.Healed)
		require.Equal(t, []Ref{{Tenant: tenant, Digest: nowhere}}, v.Lost)
		_, err = read(t, s, tenant, d)
		require.NoError(t, err)

		// And then left: the healed file is the tenant's, and the next pass
		// has nothing to heal.
		v, err = s.Compare(ctx, refs(Ref{Tenant: tenant, Digest: d}))
		require.NoError(t, err)
		require.Empty(t, v.Healed)
	})
}

// failing is a sequence that yields `rs` and then fails.
func failing(err error, rs ...Ref) iter.Seq2[Ref, error] {
	return func(yield func(Ref, error) bool) {
		for _, r := range rs {
			if !yield(r, nil) {
				return
			}
		}
		yield(Ref{}, err)
	}
}

// TestACompareThatCannotReadTheRowsMovesNothing: a read of the rows that fails
// part way, or is cut short with the context, is a pass that moves nothing --
// and a pass of [Store.Tidy] that sweeps nothing either.
func TestACompareThatCannotReadTheRowsMovesNothing(t *testing.T) {
	eachStores(t, func(t *testing.T, stores flob.Stores) {
		ctx := context.Background()
		hold := time.Hour
		var now time.Time
		s := newStore(t, stores, Options{Hold: hold, Now: func() time.Time { return now }})
		tenant := newTenant()

		d := claimed(t, s, tenant, []byte("referred to by a row the read did not reach"))
		waiting := upload(t, s, tenant, []byte("an upload waiting too long"))
		now = addedIn(t, s, inboxNamespace(tenant), waiting).Add(2 * hold)

		broke := errors.New("the database went away")
		_, err := s.Compare(ctx, failing(broke, Ref{Tenant: newTenant(), Digest: digestOf([]byte("other"))}))
		require.ErrorIs(t, err, broke)

		cut, cancel := context.WithCancel(ctx)
		quiet := func(yield func(Ref, error) bool) {
			cancel()
			// A read that stops when its context ends, and says nothing.
		}
		_, err = s.Compare(cut, quiet)
		require.ErrorIs(t, err, context.Canceled)

		v, err := s.Tidy(ctx, failing(broke))
		require.ErrorIs(t, err, broke)
		require.True(t, v.Compares)
		require.Zero(t, v.Swept)

		_, err = read(t, s, tenant, d)
		require.NoError(t, err, "a file was moved on a read of the rows that failed")
		require.True(t, in(t, s, inboxNamespace(tenant), waiting), "the inbox was swept on a pass that could not heal")
	})
}

// hooked is memory stores that say when the namespaces are listed, and when a
// walk of a namespace has yielded the last of it: a test calls the steps of
// two passes in the order that makes them meet.
type hooked struct {
	*flob.MemStores
	listed func()
	walked func(ns string)
}

func (s hooked) Use(id string) flob.Store { return hookedStore{s.MemStores.Use(id), id, s.walked} }

func (s hooked) Namespaces(ctx context.Context) iter.Seq2[string, error] {
	if s.listed != nil {
		s.listed()
	}
	return s.MemStores.Namespaces(ctx)
}

type hookedStore struct {
	flob.Store
	ns     string
	walked func(ns string)
}

func (s hookedStore) Unwrap() flob.Store { return s.Store }

func (s hookedStore) Walk(ctx context.Context) iter.Seq2[flob.Info, error] {
	return func(yield func(flob.Info, error) bool) {
		w, _ := flob.AsWalker(s.Store)
		for info, err := range w.Walk(ctx) {
			if !yield(info, err) {
				return
			}
		}
		if s.walked != nil {
			s.walked(s.ns)
		}
	}
}

// TestTheRowsAreReadBeforeTheFilesAreLooked: the sequence is read to its end
// before the namespaces are listed, so that a file claimed while the rows are
// read was taken after the pass began.
func TestTheRowsAreReadBeforeTheFilesAreLooked(t *testing.T) {
	var steps []string
	stores := hooked{MemStores: flob.NewMemStores(), listed: func() { steps = append(steps, "listed") }}
	s := newStore(t, stores, Options{})
	tenant := newTenant()
	d := claimed(t, s, tenant, []byte("x"))

	read := func(yield func(Ref, error) bool) {
		steps = append(steps, "read")
		if !yield(Ref{Tenant: tenant, Digest: d}, nil) {
			return
		}
		steps = append(steps, "read to the end")
	}
	_, err := s.Compare(context.Background(), read)
	require.NoError(t, err)
	require.Equal(t, []string{"read", "read to the end", "listed"}, steps)
}

// TestAFileClaimedSinceTheWalkStays: a claim between the walk of a namespace
// and the move of a file the walk found too old is a file that stays.
func TestAFileClaimedSinceTheWalkStays(t *testing.T) {
	ctx := context.Background()
	hold := time.Hour
	var now time.Time
	var s *Store
	var d string
	tenant := newTenant()
	stores := hooked{MemStores: flob.NewMemStores(), walked: func(ns string) {
		if ns == tenantNamespace(tenant) {
			time.Sleep(20 * time.Millisecond)
			_, err := s.Claim(ctx, tenant, ref(d, 0))
			require.NoError(t, err)
		}
	}}
	s = newStore(t, stores, Options{Hold: hold, Now: func() time.Time { return now }})
	d = claimed(t, s, tenant, []byte("claimed again as the pass walks"))
	now = addedIn(t, s, tenantNamespace(tenant), d).Add(hold).Add(10 * time.Millisecond)

	v, err := s.Compare(ctx, refs())
	require.NoError(t, err)
	require.Zero(t, v.Moved)
	_, err = read(t, s, tenant, d)
	require.NoError(t, err)
	require.False(t, in(t, s, inboxNamespace(tenant), d))
}

// TestTwoPassesAtOnce: a whole second pass, on another process's store over
// the same files, run between this one's walk and its moves -- the one place
// two passes can meet. This one does not fail, the moved file is moved once
// and is in the inbox, and the file a row refers to that the other healed is
// not healed twice.
func TestTwoPassesAtOnce(t *testing.T) {
	ctx := context.Background()
	hold := time.Hour
	var now time.Time
	clock := func() time.Time { return now }
	inner := flob.NewMemStores()
	other := newStore(t, inner, Options{Hold: hold, Now: clock})
	tenant := newTenant()

	var rs iter.Seq2[Ref, error]
	armed, ran := false, false
	stores := hooked{MemStores: inner, walked: func(ns string) {
		if ns != tenantNamespace(tenant) || !armed || ran {
			return
		}
		ran = true
		v, err := other.Compare(ctx, rs)
		require.NoError(t, err)
		require.Equal(t, 1, v.Moved)
		require.Len(t, v.Healed, 1)
	}}
	s := newStore(t, stores, Options{Hold: hold, Now: clock})

	dropped := claimed(t, s, tenant, []byte("no row refers to it"))
	referred := claimed(t, s, tenant, []byte("moved, and referred to again"))
	now = addedIn(t, s, tenantNamespace(tenant), referred).Add(2 * hold)
	v, err := s.Compare(ctx, refs())
	require.NoError(t, err)
	require.Equal(t, 2, v.Moved)

	// Both passes walk with `referred` in the inbox; a pass that finds it
	// there links it back. And `dropped`, claimed again, is old again a hold
	// later.
	_, err = s.Claim(ctx, tenant, ref(dropped, 0))
	require.NoError(t, err)
	now = addedIn(t, s, tenantNamespace(tenant), dropped).Add(2 * hold)
	rs = refs(Ref{Tenant: tenant, Digest: referred})

	armed = true
	v, err = s.Compare(ctx, rs)
	require.NoError(t, err, "what the other pass did is a failure of this one")
	require.True(t, ran)
	require.Zero(t, v.Moved, "the other pass moved it first")
	require.Empty(t, v.Healed, "the other pass healed it first")
	require.Empty(t, v.Lost)

	_, err = read(t, s, tenant, dropped)
	require.Equal(t, codes.NotFound, status.Code(err))
	require.True(t, in(t, s, inboxNamespace(tenant), dropped))
	_, err = read(t, s, tenant, referred)
	require.NoError(t, err)
}

// raceStores is memory stores where a Link and a Stat answer as though another
// pass did what it does a moment before this one: the errors flob answers a
// pass that comes second.
type raceStores struct {
	*flob.MemStores
	linked map[string]error // by namespace, what a link into it answers
}

func (s raceStores) Use(id string) flob.Store { return raceStore{s.MemStores.Use(id), s.linked[id]} }

type raceStore struct {
	flob.Store
	linked error
}

func (s raceStore) Unwrap() flob.Store { return s.Store }

func (s raceStore) Walk(ctx context.Context) iter.Seq2[flob.Info, error] {
	w, _ := flob.AsWalker(s.Store)
	return w.Walk(ctx)
}

func (s raceStore) Link(ctx context.Context, d flob.Digest, from flob.Store) (flob.Meta, error) {
	if s.linked != nil {
		return flob.Meta{Digest: d}, s.linked
	}
	l, _ := flob.AsLinker(s.Store)
	return l.Link(ctx, d, from)
}

// TestWhatTheOtherPassDidIsPassedOver: each error that means "the other one
// did it" is passed over, and none of them erases the file.
func TestWhatTheOtherPassDidIsPassedOver(t *testing.T) {
	ctx := context.Background()
	hold := time.Hour

	for _, c := range []struct {
		name string
		err  error
	}{
		{"moved out of the namespace by the other", flob.ErrNotExist},
		{"in the inbox already", flob.ErrAlreadyExists},
	} {
		t.Run(c.name, func(t *testing.T) {
			inner := flob.NewMemStores()
			tenant := newTenant()
			var now time.Time
			plain := newStore(t, inner, Options{Hold: hold, Now: func() time.Time { return now }})
			d := claimed(t, plain, tenant, []byte("x"))
			if c.err == flob.ErrAlreadyExists {
				upload(t, plain, tenant, []byte("x"))
			}
			now = addedIn(t, plain, tenantNamespace(tenant), d).Add(2 * hold)

			s := newStore(t, raceStores{MemStores: inner, linked: map[string]error{inboxNamespace(tenant): c.err}}, Options{Hold: hold, Now: func() time.Time { return now }})
			v, err := s.Compare(ctx, refs())
			require.NoError(t, err)
			if c.err == flob.ErrNotExist {
				require.Zero(t, v.Moved)
				_, err = read(t, s, tenant, d)
				require.NoError(t, err, "a link that failed was followed by an erase")
				return
			}
			require.Equal(t, 1, v.Moved)
			require.True(t, in(t, s, inboxNamespace(tenant), d))
		})
	}
}

// TestErase: what an app erases now is gone from both namespaces, and
// nothing else is.
func TestErase(t *testing.T) {
	eachStores(t, func(t *testing.T, stores flob.Stores) {
		ctx := context.Background()
		s := newStore(t, stores, Options{})
		tenant, other := newTenant(), newTenant()

		gone := claimed(t, s, tenant, []byte("forgotten"))
		upload(t, s, tenant, []byte("forgotten"))
		waiting := upload(t, s, tenant, []byte("forgotten, not yet claimed"))
		left := claimed(t, s, tenant, []byte("somebody else's"))
		theirs := claimed(t, s, other, []byte("forgotten"))

		require.NoError(t, s.Erase(ctx, tenant, gone, waiting, digestOf([]byte("never kept"))))
		for _, d := range []string{gone, waiting} {
			require.False(t, in(t, s, tenantNamespace(tenant), d))
			require.False(t, in(t, s, inboxNamespace(tenant), d))
		}
		require.True(t, in(t, s, tenantNamespace(tenant), left))
		require.True(t, in(t, s, tenantNamespace(other), theirs), "the same bytes of another tenant are that tenant's")
		_, err := s.Claim(ctx, tenant, ref(gone, 0))
		require.Equal(t, codes.FailedPrecondition, status.Code(err))

		require.Error(t, s.Erase(ctx, tenant, left, "sha256:no"))
		require.True(t, in(t, s, tenantNamespace(tenant), left), "a call with a digest that is not one erased the rest")
		require.Equal(t, codes.Internal, status.Code(s.Erase(ctx, pdid.Nil, left)))
	})
}

// TestEmpty: a tenant emptied holds nothing, in either namespace, and is not
// listed; another tenant is as it was.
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
		vs := namespaces(t, stores)
		require.NotContains(t, vs, tenantNamespace(leaving))
		require.NotContains(t, vs, inboxNamespace(leaving))
		require.True(t, in(t, s, tenantNamespace(staying), kept))
		if dir, ok := stores.(flob.OsStores); ok {
			require.False(t, holds(t, dir.Root(), []byte("two")))
			require.True(t, holds(t, dir.Root(), []byte("one")))
		}
	})
}

// TestATidyThatIsNotHandedTheRowsComparesNothing: a pass with no rows to read
// -- a schema with no file -- sweeps the inboxes and leaves the tenants'
// files, however old.
func TestATidyThatIsNotHandedTheRowsComparesNothing(t *testing.T) {
	ctx := context.Background()
	stores := flob.NewMemStores()
	s := newStore(t, stores, Options{Now: func() time.Time { return time.Now().Add(1000 * time.Hour) }})
	tenant := newTenant()

	d := claimed(t, s, tenant, []byte("held by a row of the app's own"))
	upload(t, s, tenant, []byte("waiting"))
	v, err := s.Tidy(ctx, nil)
	require.NoError(t, err)
	require.False(t, v.Compares)
	require.Equal(t, 1, v.Swept)
	require.Zero(t, v.Moved)
	require.True(t, in(t, s, tenantNamespace(tenant), d))
}

// TestAFileLetGoIsGoneFromADirectory: the whole of it on the wall's clock, on
// the store a deployment configures: a file nothing refers to is not
// downloaded after a pass a hold on, and its bytes are not in the directory
// after a pass a hold after that.
func TestAFileLetGoIsGoneFromADirectory(t *testing.T) {
	ctx := context.Background()
	stores := flob.NewOsStores(t.TempDir())
	hold := 500 * time.Millisecond
	s := newStore(t, stores, Options{Hold: hold})
	tenant := newTenant()
	b := []byte("let go of, and gone")

	d := claimed(t, s, tenant, b)
	v, err := s.Tidy(ctx, refs())
	require.NoError(t, err)
	require.Zero(t, v.Moved, "moved before the hold")

	time.Sleep(3 * hold)
	v, err = s.Tidy(ctx, refs())
	require.NoError(t, err)
	require.Equal(t, 1, v.Moved)
	require.Zero(t, v.Swept)
	_, err = read(t, s, tenant, d)
	require.Equal(t, codes.NotFound, status.Code(err))
	require.True(t, holds(t, stores.Root(), b))

	time.Sleep(3 * hold)
	v, err = s.Tidy(ctx, refs())
	require.NoError(t, err)
	require.Equal(t, 1, v.Swept)
	require.False(t, holds(t, stores.Root(), b), "the bytes of a file let go of are still in the directory")
	require.False(t, slices.ContainsFunc(namespaces(t, stores), func(ns string) bool { return strings.HasSuffix(ns, tenant.String()) }))
}

// TestAHealTheOtherPassMadeIsPassedOver: a link back that finds the file
// linked already -- by the other pass, or a claim, between the look and the
// link -- is neither a failure nor a file lost.
func TestAHealTheOtherPassMadeIsPassedOver(t *testing.T) {
	ctx := context.Background()
	hold := time.Hour
	inner := flob.NewMemStores()
	tenant := newTenant()
	var now time.Time
	plain := newStore(t, inner, Options{Hold: hold, Now: func() time.Time { return now }})
	d := claimed(t, plain, tenant, []byte("in the inbox, and referred to"))
	now = addedIn(t, plain, tenantNamespace(tenant), d).Add(2 * hold)
	v, err := plain.Compare(ctx, refs())
	require.NoError(t, err)
	require.Equal(t, 1, v.Moved)

	s := newStore(t, raceStores{MemStores: inner, linked: map[string]error{tenantNamespace(tenant): flob.ErrAlreadyExists}}, Options{Hold: hold, Now: func() time.Time { return now }})
	v, err = s.Compare(ctx, refs(Ref{Tenant: tenant, Digest: d}))
	require.NoError(t, err)
	require.Empty(t, v.Healed)
	require.Empty(t, v.Lost)
	require.True(t, in(t, s, inboxNamespace(tenant), d))
}
