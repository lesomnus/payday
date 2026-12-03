package pdcli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdcli"
)

// TestAKeyIsPaydaysIdentifier: a row of payday's is keyed by the identifier
// its Minter mints -- a UUID that carries its entity's domain -- held in
// `bytes id = 1` of TYPE_UUID, and what payday writes reads it as that: by its
// name (`GetId()`), by its number (the access record reads field 1 of what a
// message names), and as sixteen bytes (`pdid.From`, `uuid.UUID(key)`). An
// entity keyed otherwise is refused by `pd gen`, by name, every one at once,
// before anything is written.
//
// Each generated before, and did not build, in files the app cannot edit:
//
//   - an enum, at the top of a file (Dial) or inside the entity (Knob):
//     protoc-gen-orm-ent's half built (#37), and `server/pd` did not --
//     `cannot use u.GetId() (value of int32 type apptest.Tier) as []byte value
//     in argument to pdid.From`;
//   - a string (Peg), and an int64 the same: `cannot use u.GetId() (value of
//     type string) as []byte value in argument to pdid.From`;
//   - bytes that are not a UUID (Nub): `cannot use uuid.UUID(key) (value of
//     array type uuid.UUID) as []byte value in argument to entNub.IdEQ`;
//   - a UUID named otherwise (Tab): `server/bare` did not build, and since
//     protoc-gen-orm-ent#38 `server/pd` does not (`u.GetId undefined`).
func TestAKeyIsPaydaysIdentifier(t *testing.T) {
	x := require.New(t)

	const key = `bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];`
	src := namedEntities(160, "Dial", "Knob", "Peg", "Nub", "Tab")
	for _, v := range []string{
		`Tier id = 1 [(orm.field) = {key: true}];`,
		`Pos id = 1 [(orm.field) = {key: true}];`,
		`string id = 1 [(orm.field) = {key: true}];`,
		`bytes id = 1 [(orm.field) = {key: true, default: ""}];`,
		`bytes uid = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];`,
	} {
		src = strings.Replace(src, key, v, 1)
	}
	// Tab's index names its key by its name.
	at := strings.Index(src, "message Tab {")
	src = src[:at] + strings.Replace(src[at:], `{name: "id", number: 1}`, `{name: "uid", number: 1}`, 1)
	src = strings.Replace(src, "\nmessage Dial {", "\nenum Tier {\n  TIER_UNSPECIFIED = 0;\n  TIER_LOW = 1;\n}\n\nmessage Dial {", 1)
	src = strings.Replace(src, "message Knob {\n", "message Knob {\n  enum Pos {\n    POS_UNSPECIFIED = 0;\n    POS_ON = 1;\n  }\n\n", 1)

	l := genApp(t)
	x.NoError(os.WriteFile(filepath.Join(l.Root, "proto", "app", "named.proto"), []byte(src), 0o644))
	err := pdcli.Gen{Layout: l}.Run(t.Context())
	x.Error(err)
	for _, want := range []string{
		"app.Dial: its key is `app.Tier id = 1`, and a row of payday's is keyed by",
		"app.Knob: its key is `app.Knob.Pos id = 1`, and a row of payday's is keyed by",
		"app.Peg: its key is `string id = 1`, and a row of payday's is keyed by",
		"app.Nub: its key is `bytes id = 1` of TYPE_BYTES, and a row of payday's is keyed by",
		"app.Tab: its key is `bytes uid = 1` of TYPE_UUID, and a row of payday's is keyed by",
	} {
		x.ErrorContains(err, want)
		x.Equal(1, strings.Count(err.Error(), want), "said more than once:\n%s", err)
	}
	x.ErrorContains(err, `the identifier its Minter mints, a UUID that carries the entity's domain, in bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}]: key it so`)
	x.NotContains(err.Error(), "panic", "buried under a panic:\n%s", err)
}
