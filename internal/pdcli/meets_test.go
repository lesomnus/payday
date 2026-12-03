package pdcli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdcli"
)

// TestWhatMeetsIsRefusedByPdGen: a name that meets one the generated code has
// already, in one place, is refused from the first day by the generator that
// would write both, and `pd gen` says that generator's sentence once, as the
// error it answers rather than under a stack or after an exit status alone.
//
// Each meeting is a different generator's:
//
//   - a member a contract message has already -- `ref` in a PatchRequest,
//     `all` in a Select, `<prop>_null` beside a nullable `<prop>` -- is
//     protoc-gen-orm-service's (#13), from buf, before anything is written;
//   - a field `proto`, which meets the method the entity's ent type is given
//     to make its message, and a field `tenant_id` beside the edge `tenant`,
//     whose column it is, are protoc-gen-orm-ent's (#37);
//   - and two names ent's own code gives one place are the fork's
//     (protobuf-orm/ent#30), from `ent generate`, after every plugin has run:
//     a field `edges` meets the row's Edges, `null` the SetNull of the
//     sql.UpdateSet an upsert embeds (refused though nothing here turns
//     upsert on), and `field` and `in` both give the package a FieldIn;
//   - and an entity UserFilter beside a listed User meets the filter payday's
//     contract declares for User -- and the one entql writes for it, which
//     the fork refuses too, after every plugin has run: payday's comes first,
//     from protoc-gen-pd among the contracts, so it is the one said.
//
// On the generators before, `ref`, `all` and `note_null` were buf's words
// about a contract the app never wrote (named_svc.g.proto:74:12: `ref`
// declared multiple times); `tenant_id` was a panic in protoc-gen-orm-ent,
// its stack and all; `proto`, `edges`, `null`, `field` and `in` generated
// without a word; and UserFilter was buf's words about the two declarations
// (named.proto:38:9: `UserFilter` declared multiple times).
func TestWhatMeetsIsRefusedByPdGen(t *testing.T) {
	field := func(entity, decl string) string {
		return strings.Replace(namedEntities(130, entity), "  string name = 5", decl+"\n  string name = 5", 1)
	}

	for _, tc := range []struct {
		name string
		src  string
		want string
	}{
		{
			name: "a field named ref",
			src:  field("Spool", "  string ref = 16;"),
			want: `app.Spool.ref: the generated SpoolPatchRequest has a member named ref already; name the field otherwise`,
		},
		{
			name: "a field named all",
			src:  field("Spool", "  string all = 16;"),
			want: `app.Spool.all: the generated SpoolSelect has a member named all already; name the field otherwise`,
		},
		{
			name: "a field note_null beside a nullable note",
			src:  field("Spool", "  string note = 16 [(orm.field) = {nullable: true}];\n  bool note_null = 17;"),
			want: `app.Spool.note_null: the generated SpoolPatchRequest has a member named note_null already; name the field otherwise`,
		},
		{
			name: "a field named proto",
			src:  field("Spool", "  string proto = 16;"),
			want: `app.Spool.proto: ent writes the field as Proto on the type of the entity, and Proto is already a method protoc-gen-orm-ent writes on it; name the field otherwise`,
		},
		{
			name: "a field tenant_id beside the edge tenant",
			src:  field("Spool", "  bytes tenant_id = 16;"),
			want: `app.Spool.tenant_id: protoc-gen-orm-ent keeps the key of the edge tenant in a field tenant_id, and this field is called that; name the field otherwise`,
		},
		{
			name: "a field named edges",
			src:  field("Spool", "  string edges = 16;"),
			want: `entc/gen: Spool.edges: its generated Edges on Spool meets ent's own Edges; name it otherwise`,
		},
		{
			name: "a field named null",
			src:  field("Spool", "  string null = 16;"),
			want: `entc/gen: Spool.null: its generated SetNull on SpoolUpsert meets ent's own SetNull; name it otherwise`,
		},
		{
			name: "a field named field beside one named in",
			src:  field("Spool", "  string field = 16;\n  string in = 17;"),
			want: `entc/gen: Spool.in: its generated FieldIn in package spool meets Spool.field's FieldIn; name it otherwise`,
		},
		{
			name: "an entity UserFilter beside a listed User",
			src:  namedEntities(130, "User", "UserFilter"),
			want: `app.UserFilter: payday writes UserFilter for app.User already; name the entity otherwise`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)

			l := genApp(t)

			x.NoError(os.WriteFile(filepath.Join(l.Root, "proto", "app", "named.proto"), []byte(tc.src), 0o644))
			err := pdcli.Gen{Layout: l}.Run(t.Context())
			x.Error(err)
			x.ErrorContains(err, tc.want)
			x.Equal(1, strings.Count(err.Error(), tc.want), "said more than once:\n%s", err)
			x.NotContains(err.Error(), "panic", "buried under a panic:\n%s", err)
			x.NotContains(err.Error(), "goroutine", "buried under a stack:\n%s", err)
		})
	}
}

// TestAnEntityNamedAsPaydaysContractNamesAnotherIsRefused: payday writes a
// List and a Watch of an entity into its contract, under names made of the
// entity's -- `UserFilter`, `UserListRequest`, `UserWatchItem` and the rest
// (see [pdgen.ContractForms]) -- so an entity named as one of another
// entity's is refused by `pd gen`, by name, before anything is written; and
// whether or not the other entity has a list, so that giving it one is never
// the day an entity holding data has to be renamed.
//
// Before, a listed User beside an entity UserFilter was buf's words, about
// the two declarations (named.proto:38:9: `UserFilter` declared multiple
// times); and beside a User with no list, the contracts generated and the
// fork refused UserFilter for the filter entql writes, after every plugin had
// run. UserListRequest beside it generated without a word.
func TestAnEntityNamedAsPaydaysContractNamesAnotherIsRefused(t *testing.T) {
	// unlisted is src with its first entity's list and watch taken out.
	unlisted := func(src string) string {
		at := strings.Index(src, "\n    list: {")
		end := at + strings.Index(src[at:], "\n    watch: {}") + len("\n    watch: {}")
		return src[:at] + src[end:]
	}

	for _, tc := range []struct {
		name string
		src  string
		want []string
	}{
		{
			name: "UserFilter and UserWatchItem beside a listed User",
			src:  namedEntities(130, "User", "UserFilter", "UserWatchItem"),
			want: []string{
				"app.UserFilter: payday writes UserFilter for app.User already; name the entity otherwise",
				"app.UserWatchItem: payday writes UserWatchItem for app.User already; name the entity otherwise",
			},
		},
		{
			name: "UserListRequest beside a User with no list",
			src:  unlisted(namedEntities(130, "User", "UserListRequest")),
			want: []string{
				"app.UserListRequest: payday writes UserListRequest for app.User already; name the entity otherwise",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)

			l := genApp(t)

			x.NoError(os.WriteFile(filepath.Join(l.Root, "proto", "app", "named.proto"), []byte(tc.src), 0o644))
			err := pdcli.Gen{Layout: l}.Run(t.Context())
			x.Error(err)
			for _, want := range tc.want {
				x.ErrorContains(err, want)
				x.Equal(1, strings.Count(err.Error(), want), "said more than once:\n%s", err)
			}
			x.NotContains(err.Error(), "declared multiple times", "buf said it first:\n%s", err)
		})
	}
}
