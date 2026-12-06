package search_test

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/search"
)

// docs/guide/search.md shows these lines; a change here is a change there,
// which TestTheGuideShowsTheseExamples holds.

func ExampleFold() {
	fmt.Println(search.Fold("ＡＢＣ"), search.Fold("ｶﾒﾗ"), search.Fold("Größe"))
	fmt.Println(search.Fold("ひらがな") == search.Fold("ヒラガナ"))
	// Output:
	// abc カメラ größe
	// false
}

func ExampleMatch() {
	text := search.Fold("Housing")
	fmt.Println(search.Match(search.Contains, text, "ous"))
	fmt.Println(search.Match(search.Prefix, text, "ous"))
	fmt.Println(search.Match(search.Contains, text, "h"))
	fmt.Println(search.Match(search.Contains, text, "o"))
	fmt.Println(search.Match(search.Exact, text, "housing"))
	// Output:
	// contained
	// missed
	// prefixed
	// missed
	// equal
}

func ExampleLine_Match() {
	id := pdid.MustParse("0199c3f4-2a10-8abc-8a03-9f2e1c4d5b6a")
	line := search.Line{Field: search.IDField, Text: search.ID(id)}

	fmt.Println(line.Text)
	fmt.Println(line.Match(search.Contains, search.Fold("2A10-8ABC")))
	fmt.Println(line.Match(search.Contains, search.Fold("2a108-abc")))
	fmt.Println(line.Match(search.Contains, search.Fold("2a10-8ab")))
	// Output:
	// 0199c3f42a108abc8a039f2e1c4d5b6a
	// contained
	// contained
	// missed
}

// TestTheGuideShowsTheseExamples: each Go block of the guide's sections 1 to 3
// is in this file as it is there -- the lines and the output they print --
// so that what the guide says a fragment matches is what this package's tests
// run. The guide is beside the package in payday's module, downloaded or not.
func TestTheGuideShowsTheseExamples(t *testing.T) {
	guide, err := os.ReadFile("../docs/guide/search.md")
	require.NoError(t, err)
	_, section, ok := strings.Cut(string(guide), "\n## 1. Folding\n")
	require.True(t, ok, "the guide has no section on folding")
	section, _, ok = strings.Cut(section, "\n## 4. ")
	require.True(t, ok, "the guide's section 3 is not followed by its 4")

	self, err := os.ReadFile("example_test.go")
	require.NoError(t, err)
	code := unindented(string(self))

	n := 0
	for _, b := range strings.Split(section, "\n```")[1:] {
		lang, body, ok := strings.Cut(b, "\n")
		if ok && lang == "go" {
			n++
			require.Contains(t, code, unindented(body), "the guide's Go is not what this file runs")
		}
	}
	require.Equal(t, 3, n, "Go blocks in sections 1 to 3")
}

// unindented is `s` with each line's leading tabs taken off, so a block the
// guide writes at the left margin is found inside a function's body.
func unindented(s string) string {
	vs := strings.Split(s, "\n")
	for i, v := range vs {
		vs[i] = strings.TrimLeft(v, "\t")
	}
	return strings.Join(vs, "\n")
}
