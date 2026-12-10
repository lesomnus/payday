package trail

import (
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	"uuid"

	"filippo.io/age"
	"github.com/lesomnus/flob"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/pdid"
)

// opened is every line a read hands over, by identifier, as it was handed.
func opened(t *testing.T, read func(fn func(doc []byte) error) error) map[uuid.UUID][]byte {
	t.Helper()

	out := map[uuid.UUID][]byte{}
	require.NoError(t, read(func(doc []byte) error {
		h, err := headOf(doc)
		require.NoError(t, err)
		require.Empty(t, h.Sealed, "a read handed over a line still sealed")

		b, err := base64.StdEncoding.DecodeString(h.Id)
		require.NoError(t, err)

		out[uuid.UUID(b)] = doc
		return nil
	}))

	return out
}

// TestAReasonIsSealedWithWhatALineSays: a line's reason is somebody's words,
// and nothing can tell who is named in them, so it is contents -- sealed with
// `value` and `patch`, nothing of it in the clear anywhere in the archive's
// bytes, and opened back to the line it was. A line whose only contents are
// its reason, which is what an Erase that said why is, is sealed for it.
func TestAReasonIsSealedWithWhatALineSays(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()

	a := newTenant()
	s := &fakeStore{}
	both := s.add(fakeRow{tenant: a.Uuid(), domain: person, created: ago(day), value: "what the row says", reason: "Kim Minji asked for her number to be corrected"})
	erased := s.add(fakeRow{tenant: a.Uuid(), domain: person, created: ago(day), action: "/app.HolderService/Erase", reason: "Park Jisoo left the company"})
	quiet := s.add(fakeRow{tenant: a.Uuid(), domain: person, created: ago(day)})

	k, master := sealing(t)
	p := Policy{Signer: signer, Archive: flob.NewMemStores(), Keep: Keep{Retain: time.Hour}, Keys: k}
	x.NoError(p.Valid())
	p.Pass(ctx, s)

	in := raw(t, p.Archive)
	for _, r := range []fakeRow{both, erased} {
		x.NotContains(in[r.id], "reason", "a reason left in the clear beside the seal")
		x.Contains(in[r.id], SealedMember, "a line that said why was not sealed")
	}
	x.NotContains(in[quiet.id], SealedMember, "a line that says nothing was sealed")

	all := string(bytesOf(t, p.Archive))
	for _, r := range []fakeRow{both, erased} {
		x.NotContains(all, r.reason)
	}

	open := p
	open.Keys = &Keys{Store: k.Store, Master: k.Master, Identities: []age.Identity{master}}
	got := opened(t, func(fn func([]byte) error) error { return open.Read(ctx, s, fn) })
	for _, r := range []fakeRow{both, erased, quiet} {
		x.JSONEq(string(r.doc()), string(got[r.id]), "a line did not open to what it was")
	}
}

// TestForgettingTakesTheReason: what a line said about somebody goes when
// they are forgotten, wherever the line is -- the database's row and the
// archive's chunk -- and its reason with it, since a reason may name them as
// well as anything. A line that says nothing but why still says something,
// and is rewritten for it.
func TestForgettingTakesTheReason(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()

	tenant := newTenant()
	who := uuid.NewV7()

	s := &fakeStore{}
	archived := s.add(fakeRow{tenant: tenant.Uuid(), object: who, domain: person, created: ago(60 * day), action: "/app.HolderService/Erase", reason: "Kim Minji asked to be forgotten"})
	recent := s.add(fakeRow{tenant: tenant.Uuid(), object: who, domain: person, created: ago(day), reason: "Kim Minji's new number"})
	other := s.add(fakeRow{tenant: tenant.Uuid(), domain: person, created: ago(60 * day), reason: "somebody else's reason"})

	p := Policy{Signer: signer, Archive: flob.NewMemStores(), Keep: Keep{Retain: 30 * day}}
	p.Pass(ctx, s)
	x.False(s.has(archived.id))
	x.True(s.has(recent.id))

	got, err := p.Forget(ctx, s, []pdid.Id{pdid.Id(who)})
	x.NoError(err)
	x.Equal(1, got.Archived)
	x.Equal(1, got.Rows)

	r, ok := s.get(recent.id)
	x.True(ok)
	x.Empty(r.reason, "the database's row kept its reason")

	in := raw(t, p.Archive)
	x.NotContains(in[archived.id], "reason", "the archive's line kept its reason")
	x.Contains(in[archived.id], "action", "the event went with the contents")
	x.Contains(in[other.id], "reason", "somebody else's line was blanked")

	v, err := p.Verify(ctx, s, true)
	x.NoError(err)
	x.Empty(v.Findings, "a chunk rewritten for a reason does not add up")
}

// TestALineThatSaysOnlyWhyHasContents, which is what every act that blanks
// asks before it rewrites a line: one that is asked no reason has nothing to
// lose.
func TestALineThatSaysOnlyWhyHasContents(t *testing.T) {
	x := require.New(t)

	x.True(head{Reason: "why"}.contents())
	x.False(head{}.contents())

	b, err := blanked([]byte(`{"id":"AQ==","action":"/app.HolderService/Erase","reason":"why"}`))
	x.NoError(err)
	x.JSONEq(`{"id":"AQ==","action":"/app.HolderService/Erase"}`, string(b))
}

// TestALineWithoutAReasonIsAsItWas: a chunk archived before lines had a
// reason has no member of it, in the clear or in what it sealed. It is sealed,
// opened, verified, blanked and read exactly as it was.
func TestALineWithoutAReasonIsAsItWas(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()

	tenant := newTenant()
	who := uuid.NewV7()

	s := &fakeStore{}
	about := s.add(fakeRow{tenant: tenant.Uuid(), object: who, domain: person, created: ago(day), value: "a name"})
	kept := s.add(fakeRow{tenant: tenant.Uuid(), domain: person, created: ago(day), value: "somebody else"})

	k, master := sealing(t)
	p := Policy{Signer: signer, Archive: flob.NewMemStores(), Keep: Keep{Retain: time.Hour}, Keys: k}
	p.Pass(ctx, s)

	in := raw(t, p.Archive)
	for _, r := range []fakeRow{about, kept} {
		x.Contains(in[r.id], SealedMember)
		x.NotContains(in[r.id], "reason")
	}

	open := p
	open.Keys = &Keys{Store: k.Store, Master: k.Master, Identities: []age.Identity{master}}
	got := opened(t, func(fn func([]byte) error) error { return open.Read(ctx, s, fn) })
	for _, r := range []fakeRow{about, kept} {
		x.JSONEq(string(r.doc()), string(got[r.id]))

		var v map[string]json.RawMessage
		x.NoError(json.Unmarshal(got[r.id], &v))
		x.NotContains(v, "reason", "a line opened to a reason it never had")
	}

	v, err := p.Verify(ctx, s, true)
	x.NoError(err)
	x.Empty(v.Findings)

	f, err := p.Forget(ctx, s, []pdid.Id{pdid.Id(who)})
	x.NoError(err)
	x.Equal(1, f.Archived)

	in = raw(t, p.Archive)
	x.NotContains(in[about.id], SealedMember)
	x.Contains(in[kept.id], SealedMember)

	v, err = p.Verify(ctx, s, true)
	x.NoError(err)
	x.Empty(v.Findings)
}
