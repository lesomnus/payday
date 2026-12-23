package asset

import (
	"net/http"
	"testing"

	"github.com/lesomnus/flob"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/pdid"
)

// What an erasure leaves for a claim to find: nothing, an upload straight to a
// bucket included.

// unheld is that `tenant` holds nothing of `content`: nothing to read, nothing
// a claim takes in, and an ask that says to send it.
func unheld(t *testing.T, s *Store, tenant pdid.Id, content []byte) {
	t.Helper()
	x := require.New(t)
	d := flob.DigestFromBytes(content)

	_, err := read(t, s, tenant, string(d))
	x.Equal(codes.NotFound, status.Code(err))
	_, err = s.Claim(t.Context(), tenant, ref(string(d), 0))
	x.Equal(errUnclaimable, err)
	tk, err := s.ask(t.Context(), tenant, d, int64(len(content)))
	x.NoError(err)
	x.Nil(tk.held)
}

// TestErasedIsClaimedByNobody: what [Store.Erase] says, on each kind of
// store. On a bucket the file may be beside an upload of the same bytes no row
// claimed -- sent twice, by a URL still good -- or be that upload alone; both
// go, and another tenant's upload of the same bytes stays. A URL signed before
// is not taken back: the download has the bytes, and the upload takes them
// again.
func TestErasedIsClaimedByNobody(t *testing.T) {
	eachKind(t, func(t *testing.T, stores *recorded, direct bool) {
		x := require.New(t)
		ctx := t.Context()
		s := newStore(t, stores, Options{})
		a, b := newTenant(), newTenant()
		content := []byte("a portrait of a person forgotten")
		d := flob.DigestFromBytes(content)

		if !direct {
			sendFor(t, s, a, content)
			x.NoError(s.Erase(ctx, a, string(d)))
			unheld(t, s, a, content)
			return
		}

		mine, err := s.ask(ctx, a, d, int64(len(content)))
		x.NoError(err)
		theirs, err := s.ask(ctx, b, d, int64(len(content)))
		x.NoError(err)
		put(t, theirs, content)

		// Never claimed.
		put(t, mine, content)
		x.NoError(s.Erase(ctx, a, string(d)))
		unheld(t, s, a, content)

		// Claimed, and sent again.
		put(t, mine, content)
		_, err = s.Claim(ctx, a, ref(string(d), 0))
		x.NoError(err)
		put(t, mine, content)
		at := ""
		if p, ok := flob.AsPresigner(stores.Stores.Use(NamespaceOf(a))); ok {
			at, _, err = p.PresignOpen(ctx, d, s.redirect)
			x.NoError(err)
		}
		x.NoError(s.Erase(ctx, a, string(d)))
		unheld(t, s, a, content)

		if at != "" {
			res, got := do(t, http.MethodGet, at, nil)
			x.Equal(http.StatusOK, res.StatusCode, "a download signed before")
			x.Equal(content, got)
		}
		put(t, mine, content)
		_, err = s.Claim(ctx, a, ref(string(d), 0))
		x.NoError(err, "an upload signed before, sent after")

		_, err = s.Claim(ctx, b, ref(string(d), 0))
		x.NoError(err, "another tenant's upload is not this one's to erase")
	})
}

// TestEmptiedHoldsNothing: a tenant emptied has no file and, on a bucket, no
// upload waiting for a claim either; another tenant's are as they were. The
// count is the files'.
func TestEmptiedHoldsNothing(t *testing.T) {
	eachKind(t, func(t *testing.T, stores *recorded, direct bool) {
		x := require.New(t)
		ctx := t.Context()
		s := newStore(t, stores, Options{})
		a, b := newTenant(), newTenant()
		one, two, waiting := []byte("one"), []byte("two"), []byte("claimed by no row")
		for _, c := range [][]byte{one, two} {
			sendFor(t, s, a, c)
			sendFor(t, s, b, c)
		}
		if direct {
			for _, tenant := range []pdid.Id{a, b} {
				tk, err := s.ask(ctx, tenant, flob.DigestFromBytes(waiting), int64(len(waiting)))
				x.NoError(err)
				put(t, tk, waiting)
			}
		}

		n, err := s.Empty(ctx, a)
		x.NoError(err)
		x.Equal(2, n)
		for _, c := range [][]byte{one, two, waiting} {
			unheld(t, s, a, c)
		}

		v, err := read(t, s, b, digestOf(one))
		x.NoError(err)
		x.Equal(one, v)
		if direct {
			_, err = s.Claim(ctx, b, ref(digestOf(waiting), 0))
			x.NoError(err)
		}
	})
}
