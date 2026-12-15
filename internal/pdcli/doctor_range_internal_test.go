package pdcli

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// What `pd doctor` says of a list's range (payday#491): a field it bounds that
// no index holds, and nothing of one an index does.

// shelf is a global entity whose list bounds `date_stocked` and `count`, with
// `indexes` in its `(orm.message)`.
func shelf(indexes string) string {
	return `edition = "2023";

package app;

import "google/protobuf/timestamp.proto";
import "orm.proto";
import "payday.proto";

option features.field_presence = IMPLICIT;
option go_package = "example.com/app";

message Shelf {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  int64 count = 8;
  google.protobuf.Timestamp date_stocked = 9 [(orm.field) = {nullable: true}];

  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}` + indexes + `};
  option (payday.entity) = {
    domain: 7
    global: {}
    erase: {hard: {}}
    list: {max: 100, range: [{name: "date_stocked"}, {name: "count"}]}
  };
}
`
}

func TestARangeNoIndexHoldsIsSaid(t *testing.T) {
	x := require.New(t)

	vs := doctorRanges(schemaOf(t, shelf("")))
	x.Len(vs, 1)
	x.Contains(vs[0].What, "app.Shelf: list: range: date_stocked, count are in no index of the entity")
	x.Contains(vs[0].Fix, `{name: "date_stocked"}`)
	x.False(vs[0].Fatal, "advice, not a refusal: the issue decided an index is not required")

	// Held by an index, wherever in it: which place serves the request is the
	// wall's shape, and not something this can judge.
	vs = doctorRanges(schemaOf(t, shelf(`, indexes: [{name: "by_stocked", refs: [{name: "count", number: 8}, {name: "date_stocked", number: 9}]}]`)))
	x.Empty(vs)

	vs = doctorRanges(schemaOf(t, shelf(`, indexes: [{name: "by_stocked", refs: [{name: "date_stocked", number: 9}]}]`)))
	x.Len(vs, 1)
	x.Contains(vs[0].What, "range: count is in no index")
}
