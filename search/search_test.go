package search_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/search"
)

// TestFoldJoinsWhatTheNormalFormDoes: each pair is what the package comment
// says folds to one text, or stays two, and each is said there.
func TestFoldJoinsWhatTheNormalFormDoes(t *testing.T) {
	// 회의실, decomposed into its jamo as a Mac writes a file's name, and
	// composed as a keyboard types it.
	const nfd, nfc = "회의실", "회의실"
	require.NotEqual(t, nfd, nfc)

	for _, tt := range []struct {
		name string
		a, b string
		same bool
	}{
		{"full-width", "ＡＢＣ", "abc", true},
		{"half-width katakana", "ｶﾒﾗ", "カメラ", true},
		{"half-width voiced katakana", "ｶﾞﾗｽ", "ガラス", true},
		{"Hangul in NFD and NFC", nfd, nfc, true},
		{"upper case beyond ASCII", "ÉCOLE", "école", true},
		{"a circled digit", "①", "1", true},
		{"a ligature", "ﬁle", "file", true},
		{"a capital sharp s", "ẞ", "ß", true},
		{"a capital sigma is the medial one", "ΣΟΦΙΑΣ", "σοφιασ", true},
		{"ASCII I", "I", "i", true},

		{"hiragana and katakana", "ひらがな", "ヒラガナ", false},
		{"simplified and traditional Chinese", "说话", "說話", false},
		{"sharp s and ss", "ß", "ss", false},
		{"the final sigma", "ΣΟΦΙΑΣ", "σοφιας", false},
		{"the dotless i", "ı", "i", false},
		{"Turkish upper case is not lowered as Turkish", "ILIK", "ılık", false},
		{"the dotted capital I", "İ", "i", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a, b := search.Fold(tt.a), search.Fold(tt.b)
			if tt.same {
				require.Equal(t, a, b)
			} else {
				require.NotEqual(t, a, b)
			}
			// Folded once is folded: a document and a query folded by
			// different code paths still meet.
			require.Equal(t, a, search.Fold(a))
			require.Equal(t, b, search.Fold(b))
		})
	}

	// What the package comment says these become.
	require.Equal(t, "i", search.Fold("İ"))
	require.Equal(t, "ilik", search.Fold("ILIK"))
	require.Equal(t, "ı", search.Fold("ı"))
	require.Equal(t, "ß", search.Fold("ß"))
}

// TestMatchByMode: every mode's answer and degree, on one text.
func TestMatchByMode(t *testing.T) {
	const text = "housing"
	modes := []search.Mode{search.Unspecified, search.Exact, search.Prefix, search.Contains}
	for _, tt := range []struct {
		query string
		want  [4]search.Degree // in the order of modes
	}{
		{"housing", [4]search.Degree{search.Equal, search.Equal, search.Equal, search.Equal}},
		{"hous", [4]search.Degree{search.Prefixed, search.Missed, search.Prefixed, search.Prefixed}},
		{"ous", [4]search.Degree{search.Contained, search.Missed, search.Missed, search.Contained}},
		{"sing", [4]search.Degree{search.Contained, search.Missed, search.Missed, search.Contained}},
		{"h", [4]search.Degree{search.Prefixed, search.Missed, search.Prefixed, search.Prefixed}},
		{"o", [4]search.Degree{search.Missed, search.Missed, search.Missed, search.Missed}},
		{"g", [4]search.Degree{search.Missed, search.Missed, search.Missed, search.Missed}},
		{"housings", [4]search.Degree{search.Missed, search.Missed, search.Missed, search.Missed}},
		{"rousing", [4]search.Degree{search.Missed, search.Missed, search.Missed, search.Missed}},
		{"", [4]search.Degree{search.Missed, search.Missed, search.Missed, search.Missed}},
	} {
		for i, mode := range modes {
			require.Equal(t, tt.want[i], search.Match(mode, text, tt.query), "%q in mode %d", tt.query, mode)
		}
	}
}

// TestMatchCountsLetters: a letter is a rune, so a Hangul syllable -- three
// bytes -- is one letter, matched by prefix only, and two of them are a query
// matched anywhere.
func TestMatchCountsLetters(t *testing.T) {
	const text = "회의실의자"
	for _, tt := range []struct {
		query string
		want  search.Degree
	}{
		{"회", search.Prefixed},
		{"의", search.Missed},
		{"자", search.Missed},
		{"의자", search.Contained},
		{"회의", search.Prefixed},
		{"회의실의자", search.Equal},
	} {
		require.Equal(t, tt.want, search.Match(search.Contains, text, tt.query), "%q", tt.query)
		require.Equal(t, tt.want, search.Match(search.Unspecified, text, tt.query), "%q", tt.query)
	}
}

// TestMatchNeverMatchesAnEmptyQuery, in no mode and against no text: an empty
// query is a prefix of every text and inside every one, and would answer all
// of them.
func TestMatchNeverMatchesAnEmptyQuery(t *testing.T) {
	for _, mode := range []search.Mode{search.Unspecified, search.Exact, search.Prefix, search.Contains} {
		require.Equal(t, search.Missed, search.Match(mode, "", ""))
		require.Equal(t, search.Missed, search.Match(mode, "abc", ""))
	}
}

// TestMatchRefusesAModeItDoesNotKnow: a value that is none of the four is no
// match, not the widest one.
func TestMatchRefusesAModeItDoesNotKnow(t *testing.T) {
	for _, mode := range []search.Mode{-1, 4, 99} {
		require.Equal(t, search.Missed, search.Match(mode, "abc", "abc"))
		require.Equal(t, search.Missed, search.Match(mode, "abc", "bc"))
	}
}

// TestAnIdentifierIsFoundByAFragmentAsItWasCopied: with dashes where the
// written form has them, where it does not, with spaces, in upper case -- and
// a line at any other field is not matched so.
func TestAnIdentifierIsFoundByAFragmentAsItWasCopied(t *testing.T) {
	id := pdid.MustParse("0199c3f4-2a10-8abc-8a03-9f2e1c4d5b6a")
	hex := search.ID(id)
	require.Equal(t, "0199c3f42a108abc8a039f2e1c4d5b6a", hex)
	require.Equal(t, strings.ReplaceAll(id.String(), "-", ""), hex)

	line := search.Line{Field: search.IDField, Text: hex}
	for _, tt := range []struct {
		typed string
		want  search.Degree
	}{
		{"0199c3f4", search.Prefixed},                          // the first eight, as a log shows them
		{"1c4d5b6a", search.Contained},                         // the last eight
		{"2a10-8abc", search.Contained},                        // across a dash, as written
		{"2a108-abc", search.Contained},                        // across a dash, where it is not
		{"2a10 8abc", search.Contained},                        // with a space
		{" 0199C3F4-2A10 ", search.Prefixed},                   // pasted, in upper case
		{"0199c3f4-2a10-8abc-8a03-9f2e1c4d5b6a", search.Equal}, // whole
		{"c3f4-2a11", search.Missed},
		{"--", search.Missed},  // nothing left
		{"-0-", search.Missed}, // one letter left, at the start: under eight
	} {
		require.Equal(t, tt.want, line.Match(search.Contains, search.Fold(tt.typed)), "%q", tt.typed)
	}

	// The dashes of a query are a name's own at any other field.
	tag := search.Line{Field: 8, Text: search.Fold("E2E-ABC12")}
	require.Equal(t, search.Missed, tag.Match(search.Contains, "e2eabc"))
	require.Equal(t, search.Prefixed, tag.Match(search.Contains, "e2e-abc"))
}

// TestAnIdentifierIsNotFoundByFewerThanEightLetters: a query of seven is no
// match for the identifier's line in any mode, though the line holds it, and
// one of eight is matched as before; the eight are counted once the dashes and
// white space are out. A line at any other field is not held to it.
func TestAnIdentifierIsNotFoundByFewerThanEightLetters(t *testing.T) {
	require.Equal(t, 8, search.MinIDQuery)

	id := pdid.MustParse("0199c3f4-2a10-8abc-8a03-9f2e1c4d5b6a")
	line := search.Line{Field: search.IDField, Text: search.ID(id)}
	modes := []search.Mode{search.Unspecified, search.Exact, search.Prefix, search.Contains}
	for _, tt := range []struct {
		typed string
		want  [4]search.Degree // in the order of modes
	}{
		{"0199c3f", [4]search.Degree{}},      // seven, the line's start
		{"c4d5b6a", [4]search.Degree{}},      // seven, inside it
		{"2a108ab", [4]search.Degree{}},      // seven
		{"0057", [4]search.Degree{}},         // four, nowhere in it: as before
		{"0", [4]search.Degree{}},            // one, the line's start
		{" 2a1-0 8a-b ", [4]search.Degree{}}, // seven once the dashes and spaces are out
		{"0199c3f4", [4]search.Degree{search.Prefixed, search.Missed, search.Prefixed, search.Prefixed}},
		{"c4d5b6a1", [4]search.Degree{}}, // eight the line does not hold
		{"1c4d5b6a", [4]search.Degree{search.Contained, search.Missed, search.Missed, search.Contained}},
		{"2A10-8ABC", [4]search.Degree{search.Contained, search.Missed, search.Missed, search.Contained}},
		{"2a108-abc", [4]search.Degree{search.Contained, search.Missed, search.Missed, search.Contained}},
		{"0199c3f42a108abc8a039f2e1c4d5b6a", [4]search.Degree{search.Equal, search.Equal, search.Equal, search.Equal}},
	} {
		for i, mode := range modes {
			require.Equal(t, tt.want[i], line.Match(mode, search.Fold(tt.typed)), "%q in mode %s", tt.typed, mode)
		}
	}

	// The rule is the identifier's: two letters still find an alias, and
	// four digits a name that holds them, at any other field.
	alias := search.Line{Field: 4, Text: search.Fold("MOTOR-0057")}
	for _, mode := range []search.Mode{search.Unspecified, search.Contains} {
		require.Equal(t, search.Contained, alias.Match(mode, "0057"), "%s", mode)
		require.Equal(t, search.Contained, alias.Match(mode, "57"), "%s", mode)
		require.Equal(t, search.Prefixed, alias.Match(mode, "mo"), "%s", mode)
	}
	// And Match itself, which knows no field, holds no query to a length.
	require.Equal(t, search.Contained, search.Match(search.Contains, search.ID(id), "c3f4"))
}

// TestASetLetsThroughOnlyWhatItSays: the zero Set and an empty one let
// nothing through; Every, everything.
func TestASetLetsThroughOnlyWhatItSays(t *testing.T) {
	a, b := pdid.New(201), pdid.New(201)
	require.False(t, search.Set{}.Has(a))
	require.False(t, search.Only().Has(a))
	require.False(t, search.Set{IDs: []pdid.Id{}}.Has(pdid.Nil))
	require.True(t, search.Only(a).Has(a))
	require.False(t, search.Only(a).Has(b))
	require.True(t, search.Every().Has(a))
	require.True(t, search.Every().Has(pdid.Nil))

	ids := []pdid.Id{a}
	s := search.Only(ids...)
	ids[0] = b
	require.True(t, s.Has(a), "Only keeps the caller's slice")
}

// TestAnOpSaysWhatItIs: a put is the document; a removal its row and version.
func TestAnOpSaysWhatItIs(t *testing.T) {
	id := pdid.New(201)
	d := search.Doc{Type: "robot", ID: id, Lines: []search.Line{{Field: 5, Text: "arm"}}}
	require.Equal(t, search.Op{Doc: d}, search.Put(d))

	op := search.Remove("robot", id, d.Version)
	require.True(t, op.Remove)
	require.Equal(t, "robot", op.Doc.Type)
	require.Equal(t, id, op.Doc.ID)
	require.Empty(t, op.Doc.Lines)
}
