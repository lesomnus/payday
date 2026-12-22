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
	for _, m := range regexp.MustCompile(`(?m)^  [^/\s].* (\w+) = (\d+)`).FindAllStringSubmatch(body, -1) {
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
	t.Run("a name by has", func(t *testing.T) {
		_, err := read(t, shelf(`, by: [{name: "count_from"}], range: [{name: "count"}]`))
		require.ErrorContains(t, err, "list: range: \"count\" makes a filter field \"count_from\", and `by`'s \"count_from\" is called that already")
	})
}

// TestAFilterFieldKeepsItsNumber.
//
// A client generated before a change reads every filter field by its number,
// so a number that moves is a filter that asks something else. A field of `by`
// has the number of what it compares and a range's two are made of theirs, so
// no entry added to, removed from or moved within either list moves a number
// of any other field -- of any kind there is: the reference, an edge, a map
// and a column.
func TestAFilterFieldKeepsItsNumber(t *testing.T) {
	x := require.New(t)

	want := map[string]int{
		"ref": 1, "label": 16, "code": 17, "open": 18, "tags": 21, "rack": 23, "owner_id": 24,
		"rank_from": 1016, "rank_until": 1017,
		"count_from": 1018, "count_until": 1019,
		"date_stocked_from": 1024, "date_stocked_until": 1025,
	}

	for _, tc := range []struct {
		what   string
		by     []string
		ranges []string
	}{
		{"as it was", []string{"ref", "label", "rack", "tags"}, []string{"date_stocked", "count"}},
		{"one added before the others", []string{"open", "ref", "label", "rack", "tags"}, []string{"date_stocked", "count"}},
		{"one added among them", []string{"ref", "label", "owner_id", "rack", "tags"}, []string{"date_stocked", "count"}},
		{"one added after them", []string{"ref", "label", "rack", "tags", "code"}, []string{"date_stocked", "count"}},
		{"two swapped", []string{"rack", "label", "ref", "tags"}, []string{"date_stocked", "count"}},
		{"the first removed", []string{"label", "rack", "tags"}, []string{"date_stocked", "count"}},
		{"one among them removed", []string{"ref", "rack", "tags"}, []string{"date_stocked", "count"}},
		{"the last removed", []string{"ref", "label", "rack"}, []string{"date_stocked", "count"}},
		{"a range added before the others", []string{"ref", "label"}, []string{"rank", "date_stocked", "count"}},
		{"the ranges swapped", []string{"ref", "label"}, []string{"count", "date_stocked"}},
		{"the first range removed", []string{"ref", "label"}, []string{"count"}},
		{"no by at all", nil, []string{"date_stocked", "count"}},
	} {
		s, err := read(t, shelf(`, by: `+refs(tc.by)+`, range: `+refs(tc.ranges)))
		x.NoError(err, tc.what)

		now := filterOf(t, s, "Shelf")
		x.Len(now, len(tc.by)+2*len(tc.ranges), tc.what)
		for name, n := range now {
			x.Equalf(want[name], n, "%s: %s", tc.what, name)
		}
	}
}

// refs is a list of names as an option says it.
func refs(names []string) string {
	vs := []string{}
	for _, n := range names {
		vs = append(vs, fmt.Sprintf("{name: %q}", n))
	}

	return "[" + strings.Join(vs, ", ") + "]"
}

// TestAByWithNoNumberOfItsOwnIsRefused: the key, whose number is `ref`'s; a
// field in the block a range is numbered in; and one said twice.
func TestAByWithNoNumberOfItsOwnIsRefused(t *testing.T) {
	for _, c := range []struct {
		by, says string
	}{
		{`{name: "id"}`, `list: by: "id" is the key, and a filter names a row with ` + "`ref`"},
		{`{number: 1}`, `list: by: "id" is the key`},
		{`{name: "big"}`, `list: by: "big" is field 9200, and its filter field would have that number: a filter's fields from 1000 up bound a range`},
		{`{name: "label"}, {number: 16}`, `list: by: "label" is named twice`},
		{`{name: "ref"}, {name: "label"}, {name: "ref"}`, `list: by: "ref" is named twice`},
	} {
		t.Run(c.by, func(t *testing.T) {
			_, err := read(t, shelf(`, by: [`+c.by+`]`))
			require.ErrorContains(t, err, c.says)
		})
	}

	t.Run("the last below the block", func(t *testing.T) {
		x := require.New(t)
		at := func(n int) error {
			_, err := read(t, entity("Shelf", `domain: 7, global: {}, list: {max: 100, by: [{name: "last"}]}`,
				fmt.Sprintf(`string last = %d;`, n)))
			return err
		}
		x.NoError(at(999))
		x.ErrorContains(at(1000), `"last" is field 1000`)
	})
}

// ordersOf is the order enum `pdgen.Proto` writes for Shelf: name to number.
func ordersOf(t *testing.T, list string) map[string]int {
	t.Helper()

	s, err := read(t, shelf(list))
	require.NoError(t, err)

	out := map[string]int{}
	for _, m := range regexp.MustCompile(`(?m)^  SHELF_LIST_ORDER_(\w+) = (\d+);`).FindAllStringSubmatch(pdgen.Proto(s.Entities, "test"), -1) {
		n, err := strconv.Atoi(m[2])
		require.NoError(t, err)
		out[m[1]] = n
	}

	return out
}

// namedOrders is `orders` with those names, each over a column of its own.
func namedOrders(names ...string) string {
	column := map[string]string{"alias": "alias", "by_rank": "rank", "by_count": "count", "newest": "label"}
	vs := []string{}
	for _, n := range names {
		c, ok := column[n]
		if !ok {
			c = "alias"
		}
		vs = append(vs, fmt.Sprintf(`{name: %q, order: [{field: {name: %q}}, {field: {name: "id"}}]}`, n, c))
	}

	return `, orders: [` + strings.Join(vs, ", ") + `]`
}

// TestANamedOrderKeepsItsNumber: an order's number is made of its name, so
// none declared, taken out or moved beside it moves it. The numbers are written
// out because they are every app's contract: a change of how they are made is
// every client generated before it asking for another order.
func TestANamedOrderKeepsItsNumber(t *testing.T) {
	x := require.New(t)

	want := map[string]int{
		"UNSPECIFIED": 0, "ALIAS": 2099675479, "BY_RANK": 189790235, "BY_COUNT": 1381887144, "NEWEST": 1815605995,
	}
	for _, names := range [][]string{
		{"alias", "by_rank", "by_count"},
		{"newest", "alias", "by_rank", "by_count"},
		{"alias", "newest", "by_rank", "by_count"},
		{"by_rank", "alias", "by_count"},
		{"by_rank", "by_count"},
		{"alias", "by_count"},
	} {
		got := ordersOf(t, namedOrders(names...))
		x.Len(got, len(names)+1)
		for name, n := range got {
			x.Equalf(want[name], n, "%s, declared as %v", name, names)
		}
	}

	// One pair that meets, found by looking for one.
	_, err := read(t, shelf(namedOrders("dsbjm", "by_rank", "hraba")))
	x.ErrorContains(err, `list: orders[2]: "hraba" has the number of "dsbjm", 1002073483`)
	x.ErrorContains(err, "Call one of them something else")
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
