package search_test

import (
	"fmt"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/search"
)

// docs/guide/search.md shows these lines; a change here is a change there.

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
	// Output:
	// 0199c3f42a108abc8a039f2e1c4d5b6a
	// contained
	// contained
}
