package asset

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lesomnus/flob"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/lesomnus/payday/pderr"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
)

// The stores every behaviour is tried on: memory, and a directory, which is
// what a deployment configures.
func eachStores(t *testing.T, fn func(t *testing.T, stores flob.Stores)) {
	t.Run("memory", func(t *testing.T) { fn(t, flob.NewMemStores()) })
	t.Run("directory", func(t *testing.T) { fn(t, flob.NewOsStores(t.TempDir())) })
}

func newStore(t *testing.T, stores flob.Stores, o Options) *Store {
	t.Helper()
	s, err := New(stores, o)
	require.NoError(t, err)
	return s
}

func newTenant() pdid.Id { return pdid.New(pdid.Domain(1)) }

func upload(t *testing.T, s *Store, tenant pdid.Id, b []byte) string {
	t.Helper()
	a, _, err := s.Upload(context.Background(), tenant, bytes.NewReader(b))
	require.NoError(t, err)
	return a.GetRef().GetDigest()
}

func ref(digest string, size int64) *pdpb.Asset {
	return pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Digest: digest, Size: size}.Build()}.Build()
}

// read is what Open answers for `digest` of `tenant`, whole.
func read(t *testing.T, s *Store, tenant pdid.Id, digest string) ([]byte, error) {
	t.Helper()
	r, size, _, err := s.Open(context.Background(), tenant, digest)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	require.NoError(t, err)
	require.EqualValues(t, len(b), size)
	return b, nil
}

// violated is the code of `err` and the field its violation names.
func violated(t *testing.T, err error) (codes.Code, string) {
	t.Helper()
	require.Error(t, err)
	vs := pderr.Violations(err)
	require.Len(t, vs, 1, "%v", err)
	return status.Code(err), vs[0].Field
}

// added is when the inbox of `tenant` last took `digest`.
func added(t *testing.T, s *Store, tenant pdid.Id, digest string) time.Time {
	t.Helper()
	info, err := s.stores.Use(inboxNamespace(tenant)).Stat(context.Background(), flob.Digest(digest))
	require.NoError(t, err)
	at, err := info.Added(context.Background())
	require.NoError(t, err)
	return at
}

// holds is whether any file under `root` has `b` in it: the bytes of a
// directory store, wherever it put them.
func holds(t *testing.T, root string, b []byte) bool {
	t.Helper()
	found := false
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		v, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		found = found || bytes.Contains(v, b)
		return nil
	})
	require.NoError(t, err)
	return found
}

func namespaces(t *testing.T, stores flob.Stores) []string {
	t.Helper()
	n, ok := flob.AsNamespacer(stores)
	require.True(t, ok)
	vs := []string{}
	for v, err := range n.Namespaces(context.Background()) {
		require.NoError(t, err)
		vs = append(vs, v)
	}
	return vs
}

func TestNew(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		s := newStore(t, flob.NewMemStores(), Options{})
		require.Equal(t, "/assets/", s.Path())
		require.EqualValues(t, 64<<20, s.UploadLimit())
		require.EqualValues(t, 64<<10, s.embedded)
		require.Equal(t, 24*time.Hour, s.hold)
	})
	t.Run("a path that is not one directory of the root's", func(t *testing.T) {
		for _, p := range []string{"assets/", "/assets", "assets"} {
			_, err := New(flob.NewMemStores(), Options{Path: p})
			require.Error(t, err, p)
		}
	})
	t.Run("stores that cannot link", func(t *testing.T) {
		_, err := New(unlinked{flob.NewMemStores()}, Options{})
		require.ErrorContains(t, err, "cannot link")
	})
}

// unlinked is stores whose namespaces cannot link, as flob's HTTP stores'.
type unlinked struct{ inner *flob.MemStores }

func (s unlinked) Use(id string) flob.Store { return plain{s.inner.Use(id)} }

// plain is a store with the five methods of one and nothing else.
type plain struct{ flob.Store }

func TestNamespacesAreTwoFamilies(t *testing.T) {
	tenant := newTenant()

	got, ok := inboxOf(inboxNamespace(tenant))
	require.True(t, ok)
	require.Equal(t, tenant, got)

	for _, ns := range []string{
		tenantNamespace(tenant),
		tenant.String(),
		"inbox-",
		"inbox-" + strings.ToUpper(tenant.String()),
		"inbox-" + tenant.String() + "x",
		"inbox-_shared",
	} {
		_, ok := inboxOf(ns)
		require.False(t, ok, ns)
	}
}

func TestUpload(t *testing.T) {
	eachStores(t, func(t *testing.T, stores flob.Stores) {
		ctx := context.Background()
		s := newStore(t, stores, Options{})
		tenant := newTenant()
		b := []byte("a manual")

		a, created, err := s.Upload(ctx, tenant, bytes.NewReader(b))
		require.NoError(t, err)
		require.True(t, created)
		require.Equal(t, string(flob.DigestFromBytes(b)), a.GetRef().GetDigest())
		require.EqualValues(t, len(b), a.GetRef().GetSize())
		require.Empty(t, a.GetRef().GetUrl(), "nothing uploaded can be downloaded before a claim")

		again, created, err := s.Upload(ctx, tenant, bytes.NewReader(b))
		require.NoError(t, err)
		require.False(t, created)
		require.True(t, proto.Equal(a, again))

		// Uploaded is not downloadable.
		_, err = read(t, s, tenant, a.GetRef().GetDigest())
		require.Equal(t, codes.NotFound, status.Code(err))
	})
}

func TestUploadHoldsToTheLimit(t *testing.T) {
	eachStores(t, func(t *testing.T, stores flob.Stores) {
		ctx := context.Background()
		s := newStore(t, stores, Options{UploadLimit: 8})
		tenant := newTenant()

		_, _, err := s.Upload(ctx, tenant, bytes.NewReader([]byte("12345678")))
		require.NoError(t, err, "the limit itself is taken")

		over := []byte("123456789 is one too many")
		_, _, err = s.Upload(ctx, tenant, bytes.NewReader(over))
		require.ErrorIs(t, err, ErrTooLarge)
		require.Equal(t, codes.ResourceExhausted, status.Code(err))

		_, err = s.stores.Use(inboxNamespace(tenant)).Stat(ctx, flob.DigestFromBytes(over))
		require.ErrorIs(t, err, flob.ErrNotExist)
		_, err = s.stores.Use(inboxNamespace(tenant)).Stat(ctx, flob.DigestFromBytes(over[:9]))
		require.ErrorIs(t, err, flob.ErrNotExist, "the first bytes kept as though they were the file")
		if dir, ok := stores.(flob.OsStores); ok {
			require.False(t, holds(t, dir.Root(), over[:9]), "the bytes are left in the directory")
		}
	})
}

func TestUploadTwiceStartsTheHoldAgain(t *testing.T) {
	eachStores(t, func(t *testing.T, stores flob.Stores) {
		ctx := context.Background()
		hold := time.Hour
		now := time.Now()
		s := newStore(t, stores, Options{Hold: hold, Now: func() time.Time { return now }})
		tenant := newTenant()
		b := []byte("uploaded, and uploaded again")

		d := upload(t, s, tenant, b)
		first := added(t, s, tenant, d)

		// Past what a directory's clock can tell apart.
		time.Sleep(20 * time.Millisecond)
		upload(t, s, tenant, b)
		second := added(t, s, tenant, d)
		require.True(t, second.After(first), "a second upload left the time of the first: %v, %v", first, second)

		// A hold past from the first upload and not from the second.
		now = first.Add(hold).Add(second.Sub(first) / 2)
		n, err := s.Sweep(ctx)
		require.NoError(t, err)
		require.Zero(t, n)
		_, err = s.Claim(ctx, tenant, ref(d, 0))
		require.NoError(t, err)
	})
}

func TestOpen(t *testing.T) {
	eachStores(t, func(t *testing.T, stores flob.Stores) {
		ctx := context.Background()
		s := newStore(t, stores, Options{})
		tenant := newTenant()
		b := []byte("a drawing")

		d := upload(t, s, tenant, b)
		_, err := s.Claim(ctx, tenant, ref(d, 0))
		require.NoError(t, err)

		r, size, at, err := s.Open(ctx, tenant, d)
		require.NoError(t, err)
		defer r.Close()
		require.EqualValues(t, len(b), size)
		require.False(t, at.IsZero())
		_, err = r.Seek(2, io.SeekStart)
		require.NoError(t, err)
		rest, err := io.ReadAll(r)
		require.NoError(t, err)
		require.Equal(t, b[2:], rest)

		for _, v := range []string{
			string(flob.DigestFromBytes([]byte("never uploaded"))),
			"sha256:" + strings.Repeat("A", 64),
			"../" + d,
			"",
		} {
			_, _, _, err := s.Open(ctx, tenant, v)
			require.Equal(t, codes.NotFound, status.Code(err), v)
		}
	})
}

// TestClaim is the table of payday#411, a row a case.
func TestClaim(t *testing.T) {
	eachStores(t, func(t *testing.T, stores flob.Stores) {
		ctx := context.Background()
		s := newStore(t, stores, Options{EmbeddedLimit: 16})
		tenant := newTenant()

		t.Run("nil is nil", func(t *testing.T) {
			a, err := s.Claim(ctx, tenant, nil)
			require.NoError(t, err)
			require.Nil(t, a)
		})

		t.Run("neither a ref nor embedded", func(t *testing.T) {
			_, err := s.Claim(ctx, tenant, pdpb.Asset_builder{Name: "a.pdf"}.Build())
			code, field := violated(t, err)
			require.Equal(t, codes.InvalidArgument, code)
			require.Empty(t, field, "about the asset as a whole")
		})

		t.Run("a digest that is not sha256's", func(t *testing.T) {
			hex := strings.TrimPrefix(string(flob.DigestFromBytes([]byte("x"))), "sha256:")
			for _, d := range []string{
				"",
				hex,
				"sha512:" + hex + hex,
				"md5:" + hex[:32],
				"sha256:" + strings.ToUpper(hex),
				"sha256:" + hex[:63],
				"sha256:" + hex + "0",
				"sha256:" + hex[:63] + "g",
			} {
				_, err := s.Claim(ctx, tenant, ref(d, 0))
				code, field := violated(t, err)
				require.Equal(t, codes.InvalidArgument, code, d)
				require.Equal(t, "ref.digest", field, d)
			}
		})

		t.Run("in the tenant's namespace, passed as it is", func(t *testing.T) {
			b := []byte("held already")
			d := upload(t, s, tenant, b)
			_, err := s.Claim(ctx, tenant, ref(d, 0))
			require.NoError(t, err)

			// Gone from the inbox, and still the tenant's.
			require.NoError(t, s.stores.Use(inboxNamespace(tenant)).Erase(ctx, flob.Digest(d)))
			a, err := s.Claim(ctx, tenant, ref(d, int64(len(b))))
			require.NoError(t, err)
			require.Equal(t, d, a.GetRef().GetDigest())
			require.EqualValues(t, len(b), a.GetRef().GetSize())
		})

		t.Run("only in the inbox, linked and passed", func(t *testing.T) {
			b := []byte("uploaded")
			d := upload(t, s, tenant, b)
			_, err := read(t, s, tenant, d)
			require.Equal(t, codes.NotFound, status.Code(err))

			a, err := s.Claim(ctx, tenant, ref(d, 0))
			require.NoError(t, err)
			require.EqualValues(t, len(b), a.GetRef().GetSize())
			got, err := read(t, s, tenant, d)
			require.NoError(t, err)
			require.Equal(t, b, got)
		})

		t.Run("nowhere", func(t *testing.T) {
			_, err := s.Claim(ctx, tenant, ref(string(flob.DigestFromBytes([]byte("never uploaded"))), 0))
			code, field := violated(t, err)
			require.Equal(t, codes.FailedPrecondition, code)
			require.Equal(t, "ref.digest", field)
		})

		t.Run("a size that is not the file's", func(t *testing.T) {
			b := []byte("eight by")
			d := upload(t, s, tenant, b)
			for _, size := range []int64{7, 9, -8} {
				_, err := s.Claim(ctx, tenant, ref(d, size))
				code, field := violated(t, err)
				require.Equal(t, codes.InvalidArgument, code)
				require.Equal(t, "ref.size", field)
			}

			// Refused before the link, so the tenant holds nothing a row
			// does not refer to.
			_, err := read(t, s, tenant, d)
			require.Equal(t, codes.NotFound, status.Code(err))

			// And refused of what the tenant holds already.
			_, err = s.Claim(ctx, tenant, ref(d, 8))
			require.NoError(t, err)
			_, err = s.Claim(ctx, tenant, ref(d, 9))
			code, field := violated(t, err)
			require.Equal(t, codes.InvalidArgument, code)
			require.Equal(t, "ref.size", field)
		})

		t.Run("embedded within the limit, stored and a ref", func(t *testing.T) {
			b := []byte("sixteen bytes ok")
			in := pdpb.Asset_builder{Embedded: b, Name: "ok.txt", MediaType: "text/plain"}.Build()
			a, err := s.Claim(ctx, tenant, in)
			require.NoError(t, err)
			require.True(t, a.HasRef())
			require.False(t, a.HasEmbedded())
			require.Equal(t, string(flob.DigestFromBytes(b)), a.GetRef().GetDigest())
			require.EqualValues(t, len(b), a.GetRef().GetSize())
			require.Equal(t, "ok.txt", a.GetName())
			require.Equal(t, "text/plain", a.GetMediaType())
			got, err := read(t, s, tenant, a.GetRef().GetDigest())
			require.NoError(t, err)
			require.Equal(t, b, got)

			again, err := s.Claim(ctx, tenant, in)
			require.NoError(t, err, "the same bytes embedded twice")
			require.True(t, proto.Equal(a, again))

			empty, err := s.Claim(ctx, tenant, pdpb.Asset_builder{Embedded: []byte{}}.Build())
			require.NoError(t, err, "an empty file is a file")
			require.Zero(t, empty.GetRef().GetSize())
		})

		t.Run("embedded over the limit", func(t *testing.T) {
			b := []byte("seventeen bytes!!")
			_, err := s.Claim(ctx, tenant, pdpb.Asset_builder{Embedded: b}.Build())
			code, field := violated(t, err)
			require.Equal(t, codes.InvalidArgument, code)
			require.Equal(t, "embedded", field)
			_, err = read(t, s, tenant, string(flob.DigestFromBytes(b)))
			require.Equal(t, codes.NotFound, status.Code(err), "stored anyway")
		})

		t.Run("a name that is not one file's", func(t *testing.T) {
			for _, name := range []string{
				"a/b.pdf",
				`a\b.pdf`,
				"/",
				".",
				"..",
				"a\nb.pdf",
				"a\x00.pdf",
				"a\x7f.pdf",
				"a\u0085.pdf",
				strings.Repeat("a", 252) + ".pdf",
			} {
				b := []byte("named " + name)
				_, err := s.Claim(ctx, tenant, pdpb.Asset_builder{Embedded: b[:min(len(b), 16)], Name: name}.Build())
				code, field := violated(t, err)
				require.Equal(t, codes.InvalidArgument, code, "%q", name)
				require.Equal(t, "name", field, "%q", name)
			}

			for _, name := range []string{"", "manual.pdf", "..manual", "설명서 v2.pdf", strings.Repeat("a", 251) + ".pdf"} {
				_, err := s.Claim(ctx, tenant, pdpb.Asset_builder{Embedded: []byte("x"), Name: name}.Build())
				require.NoError(t, err, "%q", name)
			}
		})

		t.Run("a media type that is not one", func(t *testing.T) {
			for _, v := range []string{"pdf", "application/", "/pdf", "text/plain; charset", "application/pdf\n", "a b/c"} {
				_, err := s.Claim(ctx, tenant, pdpb.Asset_builder{Embedded: []byte("x"), MediaType: v}.Build())
				code, field := violated(t, err)
				require.Equal(t, codes.InvalidArgument, code, "%q", v)
				require.Equal(t, "media_type", field, "%q", v)
			}

			for _, v := range []string{"", "application/pdf", "text/plain; charset=utf-8", "image/svg+xml", "Application/PDF"} {
				a, err := s.Claim(ctx, tenant, pdpb.Asset_builder{Embedded: []byte("x"), MediaType: v}.Build())
				require.NoError(t, err, "%q", v)
				require.Equal(t, v, a.GetMediaType(), "kept as written")
			}
		})

		t.Run("the answer's ref is the server's, and the request is left as it was", func(t *testing.T) {
			b := []byte("pointed elsewhere")
			d := upload(t, s, tenant, b)
			in := pdpb.Asset_builder{
				Ref:       pdpb.Asset_Ref_builder{Digest: d, Url: "https://elsewhere.example/x"}.Build(),
				Name:      "x.bin",
				MediaType: "application/octet-stream",
			}.Build()
			was := proto.Clone(in)

			a, err := s.Claim(ctx, tenant, in)
			require.NoError(t, err)
			require.Equal(t, "/assets/"+tenant.String()+"/"+d, a.GetRef().GetUrl())
			require.EqualValues(t, len(b), a.GetRef().GetSize())
			require.Equal(t, "x.bin", a.GetName())
			require.True(t, proto.Equal(was, in), "the request was changed: %v", in)
		})

		t.Run("a caller puts the path under its own field", func(t *testing.T) {
			_, err := s.Claim(ctx, tenant, pdpb.Asset_builder{Embedded: []byte("x"), Name: "a/b"}.Build())
			code, field := violated(t, At("file", err))
			require.Equal(t, codes.InvalidArgument, code)
			require.Equal(t, "file.name", field)

			_, err = s.Claim(ctx, tenant, ref(string(flob.DigestFromBytes([]byte("nor this"))), 0))
			code, field = violated(t, At("file", err))
			require.Equal(t, codes.FailedPrecondition, code)
			require.Equal(t, "file.ref.digest", field)
		})
	})
}

func TestAt(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, flob.NewMemStores(), Options{})
	tenant := newTenant()
	nowhere := ref(string(flob.DigestFromBytes([]byte("never uploaded"))), 0)

	t.Run("an InvalidArgument moves", func(t *testing.T) {
		_, err := s.Claim(ctx, tenant, ref("md5:x", 0))
		code, field := violated(t, At("file", err))
		require.Equal(t, codes.InvalidArgument, code)
		require.Equal(t, "file.ref.digest", field)
	})

	t.Run("the FailedPrecondition moves and keeps its code and its detail", func(t *testing.T) {
		_, err := s.Claim(ctx, tenant, nowhere)
		moved := At("file", err)
		code, field := violated(t, moved)
		require.Equal(t, codes.FailedPrecondition, code)
		require.Equal(t, "file.ref.digest", field)
		require.True(t, strings.HasPrefix(status.Convert(moved).Message(), "file.ref.digest: "), status.Convert(moved).Message())

		// And twice, by the bracket rule.
		code, field = violated(t, At("items[2]", moved))
		require.Equal(t, codes.FailedPrecondition, code)
		require.Equal(t, "items[2].file.ref.digest", field)
		code, field = violated(t, At("items", At("[2]", err)))
		require.Equal(t, codes.FailedPrecondition, code)
		require.Equal(t, "items[2].ref.digest", field)

		// The refusal every claim answers with is where it was.
		_, again := s.Claim(ctx, tenant, nowhere)
		_, field = violated(t, again)
		require.Equal(t, "ref.digest", field)
		_, field = violated(t, errUnclaimable)
		require.Equal(t, "ref.digest", field)
		require.Equal(t, "ref.digest: nothing was uploaded under this digest for this tenant", status.Convert(errUnclaimable).Message())
	})

	t.Run("what names no field comes back as it was", func(t *testing.T) {
		require.NoError(t, At("file", nil))

		broken := newStore(t, broken{flob.NewMemStores()}, Options{})
		_, failedErr := broken.Claim(ctx, tenant, nowhere)
		ended, cancel := context.WithCancel(ctx)
		cancel()
		_, noTenant := s.Claim(ctx, pdid.Nil, nowhere)
		for _, err := range []error{
			failedErr,
			failed(ended, fmt.Errorf("read: %w", context.Canceled)),
			noTenant,
			status.Error(codes.FailedPrecondition, "about no field"),
		} {
			require.Equal(t, err, At("file", err))
		}
		var se *StoreError
		require.ErrorAs(t, At("file", failedErr), &se)
	})
}

func TestClaimNamesNoOtherTenant(t *testing.T) {
	eachStores(t, func(t *testing.T, stores flob.Stores) {
		ctx := context.Background()
		s := newStore(t, stores, Options{})
		a, b := newTenant(), newTenant()

		t.Run("uploaded for one tenant", func(t *testing.T) {
			d := upload(t, s, a, []byte("A's upload"))

			_, err := s.Claim(ctx, b, ref(d, 0))
			code, field := violated(t, err)
			require.Equal(t, codes.FailedPrecondition, code)
			require.Equal(t, "ref.digest", field)
			_, err = read(t, s, b, d)
			require.Equal(t, codes.NotFound, status.Code(err))
		})

		t.Run("held by one tenant", func(t *testing.T) {
			d := upload(t, s, a, []byte("A's file"))
			_, err := s.Claim(ctx, a, ref(d, 0))
			require.NoError(t, err)

			_, err = s.Claim(ctx, b, ref(d, 0))
			code, field := violated(t, err)
			require.Equal(t, codes.FailedPrecondition, code)
			require.Equal(t, "ref.digest", field)
			_, err = read(t, s, b, d)
			require.Equal(t, codes.NotFound, status.Code(err))
		})

		t.Run("for a tenant of nobody", func(t *testing.T) {
			_, err := s.Claim(ctx, pdid.Nil, ref(string(flob.DigestFromBytes([]byte("x"))), 0))
			require.Equal(t, codes.Internal, status.Code(err))
			_, _, err = s.Upload(ctx, pdid.Nil, strings.NewReader("x"))
			require.Equal(t, codes.Internal, status.Code(err))
			_, _, _, err = s.Open(ctx, pdid.Nil, string(flob.DigestFromBytes([]byte("x"))))
			require.Equal(t, codes.Internal, status.Code(err))
		})
	})
}

// reclaims is a directory's stores that count their reclaims, so a test can
// say one ran.
type reclaims struct {
	flob.OsStores
	n *int
}

func (s reclaims) Reclaim(ctx context.Context, grace time.Duration) (int, error) {
	*s.n++
	return s.OsStores.Reclaim(ctx, grace)
}

// TestAClaimedFileOutlivesItsUpload: the sweep and the reclaim after it erase
// the upload, and leave the file a row claimed -- on a directory, whose bytes
// are a hard link each namespace holds and a reclaim reads the count of.
func TestAClaimedFileOutlivesItsUpload(t *testing.T) {
	ctx := context.Background()
	n := 0
	stores := reclaims{OsStores: flob.NewOsStores(t.TempDir()), n: &n}
	hold := 10 * time.Millisecond
	s := newStore(t, stores, Options{Hold: hold})
	tenant := newTenant()
	b := []byte("claimed and kept")

	d := upload(t, s, tenant, b)
	_, err := s.Claim(ctx, tenant, ref(d, 0))
	require.NoError(t, err)

	// Older than the hold by the wall's clock too, which is the one the
	// directory reclaims by.
	time.Sleep(3 * hold)
	erased, err := s.Sweep(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, erased)
	require.Equal(t, 1, n, "the sweep did not reclaim")
	require.NotContains(t, namespaces(t, stores), inboxNamespace(tenant))

	got, err := read(t, s, tenant, d)
	require.NoError(t, err)
	require.Equal(t, b, got)
}

func TestSweep(t *testing.T) {
	eachStores(t, func(t *testing.T, stores flob.Stores) {
		ctx := context.Background()
		hold := time.Hour
		now := time.Now()
		s := newStore(t, stores, Options{Hold: hold, Now: func() time.Time { return now }})
		a, b := newTenant(), newTenant()
		left := []byte("uploaded and left")
		late := []byte("uploaded later")

		da := upload(t, s, a, left)
		at := added(t, s, a, da)
		time.Sleep(20 * time.Millisecond)
		db := upload(t, s, b, late)

		// Not yet.
		now = at.Add(hold)
		n, err := s.Sweep(ctx)
		require.NoError(t, err)
		require.Zero(t, n)

		now = at.Add(hold).Add(time.Nanosecond)
		n, err = s.Sweep(ctx)
		require.NoError(t, err)
		require.Equal(t, 1, n)

		_, err = s.Claim(ctx, a, ref(da, 0))
		code, _ := violated(t, err)
		require.Equal(t, codes.FailedPrecondition, code, "a swept upload claimed")
		_, err = s.Claim(ctx, b, ref(db, 0))
		require.NoError(t, err, "a later upload swept with an earlier one")

		require.NotContains(t, namespaces(t, stores), inboxNamespace(a))
		if dir, ok := stores.(flob.OsStores); ok {
			require.False(t, holds(t, dir.Root(), left), "the bytes of a swept upload are still in the directory")
			require.True(t, holds(t, dir.Root(), late))
		}
	})
}

func TestSweepLeavesWhatIsNotAnInbox(t *testing.T) {
	ctx := context.Background()
	stores := flob.NewMemStores()
	s := newStore(t, stores, Options{Now: func() time.Time { return time.Now().Add(1000 * time.Hour) }})

	for _, ns := range []string{"_shared", "inbox-x", newTenant().String()} {
		_, err := stores.Use(ns).Add(ctx, flob.Meta{}, strings.NewReader("not the sweep's"))
		require.NoError(t, err)
	}
	n, err := s.Sweep(ctx)
	require.NoError(t, err)
	require.Zero(t, n)
	require.Len(t, namespaces(t, stores), 3)
}

// unlisted is stores that cannot list their namespaces.
type unlisted struct{ inner *flob.MemStores }

func (s unlisted) Use(id string) flob.Store { return s.inner.Use(id) }

// undated is stores whose entries do not say when they were added.
type undated struct{ *flob.MemStores }

func (s undated) Use(id string) flob.Store { return undatedStore{s.MemStores.Use(id)} }

type undatedStore struct{ flob.Store }

func (s undatedStore) Unwrap() flob.Store { return s.Store }

func (s undatedStore) Walk(ctx context.Context) iter.Seq2[flob.Info, error] {
	return func(yield func(flob.Info, error) bool) {
		w, _ := flob.AsWalker(s.Store)
		for info, err := range w.Walk(ctx) {
			if err == nil {
				size, _ := info.Size(ctx)
				info = flob.NewInfo(info.Digest(), size, time.Time{}, nil)
			}
			if !yield(info, err) {
				return
			}
		}
	}
}

func TestSweepThatCannotSweepSaysSo(t *testing.T) {
	ctx := context.Background()

	t.Run("no list of namespaces", func(t *testing.T) {
		s := newStore(t, unlisted{flob.NewMemStores()}, Options{})
		upload(t, s, newTenant(), []byte("x"))
		_, err := s.Sweep(ctx)
		require.ErrorContains(t, err, "cannot list")
	})

	t.Run("no time an entry was added", func(t *testing.T) {
		s := newStore(t, undated{flob.NewMemStores()}, Options{})
		upload(t, s, newTenant(), []byte("x"))
		_, err := s.Sweep(ctx)
		require.ErrorContains(t, err, "does not say when")
	})
}

// broken is stores whose every look fails, in words a caller must not see.
type broken struct{ *flob.MemStores }

func (s broken) Use(id string) flob.Store { return brokenStore{s.MemStores.Use(id)} }

type brokenStore struct{ flob.Store }

var errSecret = errors.New("stat /srv/secret/repos/x: permission denied")

func (s brokenStore) Unwrap() flob.Store { return s.Store }

func (s brokenStore) Stat(context.Context, flob.Digest) (flob.Info, error) { return nil, errSecret }

func (s brokenStore) Open(context.Context, flob.Digest) (io.ReadSeekCloser, flob.Info, error) {
	return nil, nil, errSecret
}

func TestAStoreThatFailsIsNotQuoted(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, broken{flob.NewMemStores()}, Options{})
	tenant := newTenant()
	d := string(flob.DigestFromBytes([]byte("x")))

	_, claimed := s.Claim(ctx, tenant, ref(d, 0))
	_, _, _, opened := s.Open(ctx, tenant, d)
	for _, err := range []error{claimed, opened, At("file", claimed)} {
		require.Equal(t, codes.Internal, status.Code(err))
		require.NotContains(t, status.Convert(err).Message(), "secret")
		require.NotContains(t, err.Error(), "secret")

		var se *StoreError
		require.ErrorAs(t, err, &se)
		require.ErrorIs(t, se.Err, errSecret, "the cause is for a log")
	}

	// A store that stopped because the call did is the call's.
	ended, cancel := context.WithCancel(ctx)
	cancel()
	err := failed(ended, fmt.Errorf("read: %w", context.Canceled))
	require.Equal(t, codes.Canceled, status.Code(err))
}

// raced is stores where one digest is erased by somebody else between the
// walk and the erase: what another replica's sweep looks like to this one.
type raced struct {
	*flob.MemStores
	gone flob.Digest
}

func (s raced) Use(id string) flob.Store { return racedStore{s.MemStores.Use(id), s.gone} }

type racedStore struct {
	flob.Store
	gone flob.Digest
}

func (s racedStore) Unwrap() flob.Store { return s.Store }

func (s racedStore) Walk(ctx context.Context) iter.Seq2[flob.Info, error] {
	w, _ := flob.AsWalker(s.Store)
	return w.Walk(ctx)
}

func (s racedStore) Erase(ctx context.Context, d flob.Digest) error {
	if d == s.gone {
		s.Store.Erase(ctx, d)
		return flob.ErrNotExist
	}
	return s.Store.Erase(ctx, d)
}

func TestSweepPassesOverWhatAnotherSweepTook(t *testing.T) {
	ctx := context.Background()
	taken := []byte("taken by the other replica")
	stores := raced{MemStores: flob.NewMemStores(), gone: flob.DigestFromBytes(taken)}
	s := newStore(t, stores, Options{Now: func() time.Time { return time.Now().Add(1000 * time.Hour) }})
	tenant := newTenant()

	upload(t, s, tenant, taken)
	upload(t, s, tenant, []byte("left to this one"))
	n, err := s.Sweep(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, n, "what another sweep took is not this one's")
	require.NotContains(t, namespaces(t, stores), inboxNamespace(tenant))
}
