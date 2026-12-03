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
//     upsert on), `field` and `in` both give the package a FieldIn, and an
//     entity UserFilter meets the filter entql writes for User.
//
// On the generators before, `ref`, `all` and `note_null` were buf's words
// about a contract the app never wrote (named_svc.g.proto:74:12: `ref`
// declared multiple times); `tenant_id` was a panic in protoc-gen-orm-ent,
// its stack and all; and `proto`, `edges`, `null`, `field` and `in`, and
// UserFilter generated without a word.
//
// User is neither listed nor watched in the last case: a listed User's
// contract has a message UserFilter of payday's own, which buf meets first.
func TestWhatMeetsIsRefusedByPdGen(t *testing.T) {
	field := func(entity, decl string) string {
		return strings.Replace(namedEntities(130, entity), "  string name = 5", decl+"\n  string name = 5", 1)
	}

	// unlisted is src with its first entity's list and watch taken out.
	unlisted := func(src string) string {
		at := strings.Index(src, "\n    list: {")
		end := at + strings.Index(src[at:], "\n    watch: {}") + len("\n    watch: {}")
		return src[:at] + src[end:]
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
			name: "an entity UserFilter beside User",
			src:  unlisted(namedEntities(130, "User", "UserFilter")),
			want: `entc/gen: UserFilter: its generated UserFilter in package ent meets User's UserFilter; name it otherwise`,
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
