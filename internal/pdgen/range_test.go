package pdgen_test

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdgen"
)

// What a list's `range` is read as and generates (payday#491).

// shelf is a global entity with a field of each kind a range is asked about,
// listed with `list`.
func shelf(list string) string {
	return entity("Shelf", `domain: 7, global: {}, list: {max: 100`+list+`}`,
		`int32 rank = 8;`,
		`int64 count = 9;`,
		`uint32 bays = 10;`,
		`uint64 weight = 11;`,
		`google.protobuf.Timestamp date_stocked = 12 [(orm.field) = {nullable: true}];`,
		`string label = 16;`,
		`bytes code = 17 [(orm.field) = {default: ""}];`,
		`bool open = 18;`,
		`Kind kind = 19;`,
		`Spec spec = 20;`,
		`map<string, string> tags = 21;`,
		`repeated int64 sizes = 22;`,
		`Rack rack = 23 [(orm.edge) = {nullable: true}];`,
		`bytes owner_id = 24 [(orm.field) = {type: TYPE_UUID, nullable: true}];`,
		`int64 count_from = 25;`,
		`int64 big = 9200;`,
	) + entity("Rack", `domain: 8, global: {}`) +
		"enum Kind { KIND_UNSPECIFIED = 0; KIND_A = 1; }\nmessage Spec { int32 n = 1; }\n"
}

// filterOf is the filter message `pdgen.Proto` writes for the entity
// `name`, a field to a line: name to number.
func filterOf(t *testing.T, s *pdgen.Schema, name string) map[string]int {
	t.Helper()

	overlay := pdgen.Proto(s.Entities, "test")
	at := strings.Index(overlay, "message "+name+"Filter {")
	require.GreaterOrEqual(t, at, 0, overlay)
	body := overlay[at:]
	body = body[:strings.Index(body, "\n}\n")]

	out := map[string]int{}
	for _, m := range regexp.MustCompile(`(?m)^  \S+ (\w+) = (\d+)`).FindAllStringSubmatch(body, -1) {
		n, err := strconv.Atoi(m[2])
		require.NoError(t, err)
		out[m[1]] = n
	}

	return out
}

func TestARangeIsATimeOrAnInteger(t *testing.T) {
	x := require.New(t)

	s, err := read(t, shelf(`, range: [{name: "date_stocked"}, {name: "rank"}, {name: "count"}, {name: "bays"}, {name: "weight"}]`))
	x.NoError(err)

	overlay := pdgen.Proto(s.Entities, "test")
	x.Contains(overlay, `import "google/protobuf/timestamp.proto";`)
	x.Contains(overlay, "google.protobuf.Timestamp date_stocked_from = 1024;")
	x.Contains(overlay, "google.protobuf.Timestamp date_stocked_until = 1025;")
	x.Contains(overlay, "int32 rank_from = 1016;")
	x.Contains(overlay, "int64 count_until = 1019;")
	x.Contains(overlay, "uint32 bays_from = 1020;")
	x.Contains(overlay, "uint64 weight_until = 1023;")
	// No `IMPLICIT`: the file is edition 2023, whose default is explicit
	// presence, and a bound's zero is a bound.
	x.NotContains(overlay, "IMPLICIT];\n  int")
}

func TestARangeIsRefusedWhatItCannotBound(t *testing.T) {
	for _, c := range []struct {
		name string
		says string
	}{
		{"label", `list: range: "label" is TYPE_STRING, and a range bounds a time or an integer: its order is the database's collation`},
		{"code", `list: range: "code" is TYPE_BYTES, and a range bounds a time or an integer: its order is the database's collation`},
		{"owner_id", `list: range: "owner_id" is TYPE_UUID, and a range bounds a time or an integer: its order is the database's collation`},
		{"open", `list: range: "open" is TYPE_BOOL, and a range bounds a time or an integer: it holds a few values, and asking for one of them is equality -- which is ` + "`by`"},
		{"kind", `list: range: "kind" is TYPE_ENUM, and a range bounds a time or an integer: it holds a few values`},
		{"spec", `list: range: "spec" is TYPE_JSON, and a range bounds a time or an integer: nothing else has an order`},
		{"tags", `list: range: "tags" holds map<string, string>, and an interval bounds one value`},
		{"sizes", `list: range: "sizes" holds repeated int64, and an interval bounds one value`},
		{"rack", `list: range: "rack" is an edge, and an edge names a row rather than holding a value in order`},
		{"nothing", `list: range: test.Shelf has no field "nothing"`},
		{"big", `list: range: "big" is field 9200, and its filter fields are numbered 1000 + 2n and 1001 + 2n -- 19400 is not a number protobuf allows a field`},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := read(t, shelf(fmt.Sprintf(`, range: [{name: %q}]`, c.name)))
			require.ErrorContains(t, err, c.says)
		})
	}

	t.Run("twice", func(t *testing.T) {
		_, err := read(t, shelf(`, range: [{name: "count"}, {name: "rank"}, {name: "count"}]`))
		require.ErrorContains(t, err, `list: range: "count" is named twice, and one field has one interval to ask about`)
	})
	t.Run("twice, once by number", func(t *testing.T) {
		_, err := read(t, shelf(`, range: [{name: "count"}, {number: 9}]`))
		require.ErrorContains(t, err, `list: range: "count" is named twice`)
	})
	t.Run("past the largest number", func(t *testing.T) {
		_, err := read(t, entity("Shelf", `domain: 7, global: {}, list: {max: 100, range: [{name: "huge"}]}`,
			`int64 huge = 300000000;`))
		require.ErrorContains(t, err, `list: range: "huge" is field 300000000, and its filter fields are numbered 1000 + 2n and 1001 + 2n -- 600001000 is not a number protobuf allows a field`)
	})
	t.Run("a by of a thousand", func(t *testing.T) {
		// What keeps `by`'s numbers below the block.
		_, err := read(t, shelf(`, by: [`+strings.TrimSuffix(strings.Repeat(`{name: "label"}, `, 1000), ", ")+`], range: [{name: "count"}]`))
		require.ErrorContains(t, err, "list: by: 1000 entries, and a filter's fields from 1000 up are a range's")
	})
	t.Run("a name by has", func(t *testing.T) {
		_, err := read(t, shelf(`, by: [{name: "count_from"}], range: [{name: "count"}]`))
		require.ErrorContains(t, err, "list: range: \"count\" makes a filter field \"count_from\", and `by`'s \"count_from\" is called that already")
	})
}

// TestAFilterFieldKeepsItsNumber.
//
// A client generated before a change reads every filter field by its number,
// so a number that moves is a filter that asks something else. `by` numbers
// its fields in its own order and a range from its field's number, so no
// entry added to, removed from or moved within either list moves a number of
// any other field.
func TestAFilterFieldKeepsItsNumber(t *testing.T) {
	x := require.New(t)

	numbers := func(list string) map[string]int {
		s, err := read(t, shelf(list))
		x.NoError(err)
		return filterOf(t, s, "Shelf")
	}

	was := numbers(`, by: [{name: "label"}, {name: "rack"}], range: [{name: "date_stocked"}, {name: "count"}]`)
	x.Equal(map[string]int{
		"label": 1, "rack": 2,
		"count_from": 1018, "count_until": 1019,
		"date_stocked_from": 1024, "date_stocked_until": 1025,
	}, was)

	for _, list := range []string{
		// A `by` added after the others.
		`, by: [{name: "label"}, {name: "rack"}, {name: "open"}], range: [{name: "date_stocked"}, {name: "count"}]`,
		// A range added, before the others.
		`, by: [{name: "label"}, {name: "rack"}], range: [{name: "rank"}, {name: "date_stocked"}, {name: "count"}]`,
		// The ranges the other way round.
		`, by: [{name: "label"}, {name: "rack"}], range: [{name: "count"}, {name: "date_stocked"}]`,
		// A range removed.
		`, by: [{name: "label"}, {name: "rack"}], range: [{name: "count"}]`,
		// The last `by` removed.
		`, by: [{name: "label"}], range: [{name: "date_stocked"}, {name: "count"}]`,
		// No `by` at all.
		`, range: [{name: "date_stocked"}, {name: "count"}]`,
	} {
		now := numbers(list)
		for name, n := range now {
			if w, ok := was[name]; ok {
				x.Equalf(w, n, "%s moved from %d to %d with %s", name, w, n, list)
			}
		}
	}
}

// TestAListOfOnlyARangeTakesFilters: `range` alone is enough for a List to
// take filters, as `by` alone is.
func TestAListOfOnlyARangeTakesFilters(t *testing.T) {
	x := require.New(t)

	s, err := read(t, shelf(`, range: [{name: "count"}]`))
	x.NoError(err)

	e := entityOf(t, s, "Shelf")
	x.True(e.List.Filtered())
	x.Empty(e.List.By)
	x.Equal([]pdgen.Range{{Field: "count", Number: 9, Type: e.List.Range[0].Type}}, e.List.Range)
}
