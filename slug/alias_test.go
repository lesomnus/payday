package slug_test

import (
	"encoding/base32"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/slug"
)

// confusable is what the alphabet exists to keep out of a name a person has to
// read off a screen and type somewhere else.
const confusable = "il01o"

// What is an alias, and what a string is read as, is in the vectors
// (`internal/vectors`); here is what only Go is told or asked.
func TestParseAlias(t *testing.T) {
	t.Run("judges what it normalized, not what it was given", func(t *testing.T) {
		x := require.New(t)

		// Trimming happens first, so a name that is only spaces is empty rather
		// than malformed, and the message says so.
		_, err := slug.ParseAlias("   ")
		x.ErrorIs(err, slug.ErrAlias)
		x.Contains(err.Error(), "empty")
	})

	t.Run("refuses what is not UTF-8", func(t *testing.T) {
		// Which no JSON holds, so no vector does.
		_, err := slug.ParseAlias("acme\xff")
		require.ErrorIs(t, err, slug.ErrAlias)
	})
}

func TestRandomAlias(t *testing.T) {
	t.Run("is an alias", func(t *testing.T) {
		x := require.New(t)

		for range 1000 {
			v := slug.RandomAlias()
			x.Len(v, 7)
			x.NoError(slug.Validate(v), "%q", v)
		}
	})

	// The birthday bound is the point rather than a nuisance, and demanding
	// none was this test being wrong about its own subject.
	//
	// Ten thousand draws from 23^7 collide about 1.5% of the time -- n^2/2N, or
	// 1e8 over 6.8e9 -- so a test that asserted uniqueness failed about one run
	// in seventy, and it did. What is worth asserting is that the draws are
	// wide and independent; uniqueness is the database's to enforce, and
	// [slug.Tries] is what answers when it says no.
	t.Run("collides about as often as the arithmetic says", func(t *testing.T) {
		x := require.New(t)

		const n = 10000
		seen := make(map[string]struct{}, n)
		dups := 0
		for range n {
			v := slug.RandomAlias()
			if _, dup := seen[v]; dup {
				dups++
			}
			seen[v] = struct{}{}
		}

		// One is expected about one run in seventy; three would mean the draws
		// are not what they claim to be, and that is what this catches.
		x.Less(dups, 3, "the names are narrower than %d^%d", len(slug.Alphabet), 7)
	})

	t.Run("holds nothing that can be misread", func(t *testing.T) {
		x := require.New(t)

		for range 1000 {
			v := slug.RandomAliasN(slug.AliasMaxLen)
			x.NotContains(v, "i")
			x.NotContains(v, "l")
			x.NotContains(v, "o")
			x.False(strings.ContainsAny(v, "0123456789"), "%q", v)
		}
	})

	// This is the defect the letters-only alphabet closed. Drawing the first
	// character from its own modulus is what made it possible, and the modulus
	// was one short.
	t.Run("any letter of the alphabet can begin one", func(t *testing.T) {
		x := require.New(t)

		seen := map[byte]struct{}{}
		for range 5000 {
			seen[slug.RandomAlias()[0]] = struct{}{}
		}

		for i := range len(slug.Alphabet) {
			x.Contains(seen, slug.Alphabet[i], "no name ever began with %q", slug.Alphabet[i])
		}
	})

	t.Run("and the form this came from could not begin one with z", func(t *testing.T) {
		x := require.New(t)

		// The form this came from: vs[0] = Charset[int(v0)%('z'-'a')], over a
		// 36-character charset. 'z'-'a' is 25, so the first character came out
		// of the first 25 letters however the byte fell.
		const charset = "abcdefghijklmnopqrstuvwxyz0123456789"

		seen := map[byte]struct{}{}
		for v := range 256 {
			seen[charset[v%('z'-'a')]] = struct{}{}
		}

		x.NotContains(seen, byte('z'),
			"this was expected to be unable to produce a z; if it can, re-read why RandomAlias does not do it this way")
	})

	t.Run("refuses a length that is not an alias", func(t *testing.T) {
		x := require.New(t)

		x.Panics(func() { slug.RandomAliasN(0) })
		x.Panics(func() { slug.RandomAliasN(-1) })
		x.Panics(func() { slug.RandomAliasN(slug.AliasMaxLen + 1) })
	})
}

func TestEncodeAlias(t *testing.T) {
	// Every byte there is, which is what makes the assertions below exhaustive
	// rather than lucky.
	all := make([]byte, 256)
	for i := range all {
		all[i] = byte(i)
	}

	t.Run("is an alias whatever the bytes are", func(t *testing.T) {
		x := require.New(t)

		x.NoError(slug.Validate(slug.EncodeAliasN(all, slug.AliasMaxLen)))

		// Length is the input's length and nothing else. The form this came
		// from trimmed leading digits off a base32 string, so how long a name
		// was depended on what its bytes started with -- which is why it needed
		// a second encoding for when too little was left.
		for n := 1; n <= 40; n++ {
			v := slug.EncodeAlias(all[:n])
			x.Len(v, n)
			x.NoError(slug.Validate(v), "%d bytes spelled %q", n, v)
		}
	})

	t.Run("the same bytes always spell the same name", func(t *testing.T) {
		x := require.New(t)

		x.Equal(slug.EncodeAlias(all[:16]), slug.EncodeAlias(all[:16]))
		x.NotEqual(slug.EncodeAlias(all[:16]), slug.EncodeAlias(all[1:17]))
	})

	// The third defect. There were two paths through this and they disagreed
	// about the alphabet, so whether a name could hold an "l" depended on how
	// many digits its bytes happened to begin with.
	t.Run("holds nothing that can be misread, at any length", func(t *testing.T) {
		x := require.New(t)

		for n := 1; n <= len(all); n++ {
			v := slug.EncodeAlias(all[:n])
			x.False(strings.ContainsAny(v, confusable), "%d bytes spelled %q", n, v)
		}
	})

	t.Run("and the base32 path it had did", func(t *testing.T) {
		x := require.New(t)

		v := strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(all))
		x.Contains(v, "i")
		x.Contains(v, "l")
		x.Contains(v, "o")
	})

	t.Run("refuses what cannot be a name", func(t *testing.T) {
		x := require.New(t)

		x.Panics(func() { slug.EncodeAlias(nil) })
		x.Panics(func() { slug.EncodeAlias([]byte{}) })
		x.Panics(func() { slug.EncodeAliasN(all, 0) })
	})
}
