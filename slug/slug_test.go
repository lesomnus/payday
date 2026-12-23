package slug_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/slug"
)

// Domains used by the tests. They are registered in TestMain so that the word
// after the "#" resolves to something; nothing here depends on them being these
// particular numbers.
const (
	Tenant pdid.Domain = 1
	Holder pdid.Domain = 2
	Robot  pdid.Domain = 7
)

func TestMain(m *testing.M) {
	pdid.Register("test.Tenant", Tenant, "tenant")
	pdid.Register("test.Holder", Holder, "holder")
	pdid.Register("test.Robot", Robot, "robot")

	m.Run()
}

// TestParse: which strings are slugs, and how each is written back, is in the
// vectors (`internal/vectors`).
func TestParse(t *testing.T) {
	t.Run("says which half was wrong", func(t *testing.T) {
		x := require.New(t)

		_, err := slug.Parse("@1cme/arm-01")
		x.ErrorIs(err, slug.ErrAlias)
		x.Contains(err.Error(), "tenant")

		_, err = slug.Parse("@acme/-arm")
		x.ErrorIs(err, slug.ErrAlias)
		x.Contains(err.Error(), "alias")
	})

	t.Run("panics on a literal that is not one", func(t *testing.T) {
		x := require.New(t)

		x.Panics(func() { slug.MustParse("@acme/Arm_01") })
		x.NotPanics(func() { slug.MustParse("@acme/arm-01") })
	})
}

// TestZero: a slug that names nothing, which only Go has.
func TestZero(t *testing.T) {
	x := require.New(t)

	var z slug.Slug
	x.True(z.IsZero())
	x.Equal("", z.String())
	x.False(slug.MustParse("@arm-01").IsZero())
}

func TestDomain(t *testing.T) {
	t.Run("one that disagrees is refused, not obeyed", func(t *testing.T) {
		x := require.New(t)

		_, err := slug.MustParse("@acme/admin#holder").Expect(Robot)

		// The same error a reference of the wrong kind gets, since it is the
		// same mistake written another way.
		x.ErrorIs(err, pdid.ErrDomain)
		x.Equal(codes.InvalidArgument, status.Code(err))

		// And it says what it actually was, which is the whole point of
		// refusing here rather than looking for a robot named "admin".
		x.Contains(err.Error(), "holder")
		x.Contains(err.Error(), "robot")
	})

	t.Run("a word nothing registered cannot be checked, so it is refused", func(t *testing.T) {
		x := require.New(t)

		// The form this came from answered "unknown" for a word it did not
		// have, which is what it also answered for a slug that said nothing --
		// so a typo here silently became no assertion at all, and the check
		// that would have caught it never ran.
		_, err := slug.Parse("@acme/admin#robto")
		x.ErrorIs(err, slug.ErrNoSuchDomain)
		x.Equal(codes.InvalidArgument, status.Code(err))

		// It says what this app does have, since somebody who wrote the wrong
		// word wants the list of right ones.
		x.Contains(err.Error(), "robot")

		_, err = slug.Parse("@acme/admin#")
		x.ErrorIs(err, slug.ErrNoSuchDomain)
	})

	t.Run("one this deployment does not know prints as its number", func(t *testing.T) {
		x := require.New(t)

		// An identifier from another deployment reads like this, and printing
		// the number is the honest answer: this app cannot say what a 200 is,
		// so it cannot check anything written about one either -- which is why
		// reading it back is refused rather than guessed at.
		v := slug.MustParse("@acme/arm-01").WithDomain(pdid.Domain(200))
		x.Equal("@acme/arm-01#domain(200)", v.String())

		_, err := slug.Parse(v.String())
		x.ErrorIs(err, slug.ErrNoSuchDomain)
	})
}

// TestWithDomain is the first of the three defects: this was assembled by
// cutting the text at the "#" and appending the new word, and the "#" was in
// neither half.
func TestWithDomain(t *testing.T) {
	t.Run("writes the separator with the word", func(t *testing.T) {
		x := require.New(t)

		v := slug.MustParse("@acme/admin").WithDomain(Robot)
		x.Equal("@acme/admin#robot", v.String())
	})

	t.Run("and the concatenation it replaced named another row entirely", func(t *testing.T) {
		x := require.New(t)

		// The concatenation it replaced: a[:i] + Slug(v.String()), where i is
		// the index of the "#" or the end. This is what made it dangerous
		// rather than merely ugly -- "acme/adminrobot" is a well-formed slug
		// that parses, names a different row, and says nothing about having
		// been mangled.
		const a = "acme/admin"
		i := strings.Index(a, "#")
		if i < 0 {
			i = len(a)
		}

		got := a[:i] + Robot.String()
		x.Equal("acme/adminrobot", got)

		u, err := slug.Parse(got)
		x.NoError(err, "this was expected to still parse; that is the danger")
		x.Equal("adminrobot", u.Alias())
	})

	t.Run("replaces the word rather than adding to it", func(t *testing.T) {
		x := require.New(t)

		v := slug.MustParse("@acme/admin#holder").WithDomain(Robot)
		x.Equal("@acme/admin#robot", v.String())
	})

	t.Run("leaves the slug it was asked about alone", func(t *testing.T) {
		x := require.New(t)

		v := slug.MustParse("@acme/admin#holder")
		u := v.WithDomain(Robot)

		x.Equal(Robot, u.Domain())
		x.Equal(Holder, v.Domain(), "the original was changed")
	})
}

func TestWithTenant(t *testing.T) {
	t.Run("puts the slug under the tenant it names", func(t *testing.T) {
		x := require.New(t)

		// The form this came from took a slug here and read its *tenant*, so
		// handing it the tenant itself changed nothing at all -- and said
		// nothing about it.
		v, err := slug.MustParse("@admin#holder").WithTenant("acme")
		x.NoError(err)
		x.Equal("@acme/admin#holder", v.String())
	})

	t.Run("replaces one, and an empty one drops it", func(t *testing.T) {
		x := require.New(t)

		v, err := slug.MustParse("@acme/admin").WithTenant("other")
		x.NoError(err)
		x.Equal("@other/admin", v.String())

		v, err = v.WithTenant("")
		x.NoError(err)
		x.False(v.HasTenant())
		x.Equal("@admin", v.String())
	})

	t.Run("refuses a tenant that is not a name", func(t *testing.T) {
		x := require.New(t)

		_, err := slug.MustParse("@admin").WithTenant("Acme Corp")
		x.ErrorIs(err, slug.ErrAlias)
	})
}

func TestText(t *testing.T) {
	t.Run("goes into a document and comes back the same", func(t *testing.T) {
		x := require.New(t)

		v := slug.MustParse("@acme/arm-01#robot")
		b, err := v.MarshalText()
		x.NoError(err)
		x.Equal("@acme/arm-01#robot", string(b))

		var u slug.Slug
		x.NoError(u.UnmarshalText(b))
		x.Equal(v, u)
	})

	t.Run("a field nobody filled in is absent, not wrong", func(t *testing.T) {
		x := require.New(t)

		var v slug.Slug
		x.NoError(v.UnmarshalText([]byte("  ")))
		x.True(v.IsZero())

		// Parse still refuses it: whoever called Parse had a string they
		// believed was a name.
		_, err := slug.Parse("")
		x.Error(err)
	})

	t.Run("and one filled in wrongly is refused where it is read", func(t *testing.T) {
		x := require.New(t)

		var v slug.Slug
		x.Error(v.UnmarshalText([]byte("@acme/Arm_01")))
	})
}
