package cmd_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/lesomnus/payday/pdid"

	entholder "github.com/lesomnus/payday/internal/apptest/internal/ent/holder"
	entmigrate "github.com/lesomnus/payday/internal/apptest/internal/ent/migrate"
	entrobot "github.com/lesomnus/payday/internal/apptest/internal/ent/robot"
	enttenant "github.com/lesomnus/payday/internal/apptest/internal/ent/tenant"
	entthing "github.com/lesomnus/payday/internal/apptest/internal/ent/thing"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// TestEveryEntityIsTypedAsItsTable: what an engine is told an object is, is
// the table its rows are in, and every entity has one. The entities are the
// ones the schema generated, not a list written here, so one added to the
// schema is held to it without anybody adding it to this test.
func TestEveryEntityIsTypedAsItsTable(t *testing.T) {
	x := require.New(t)
	n := pd.RelationNames

	x.Equal(slices.Sorted(maps.Keys(pd.Domains)), n.Entities(), "an entity is missing from the name table, or is in it twice")

	tables := map[string]map[string]bool{}
	for _, v := range entmigrate.Tables {
		tables[v.Name] = map[string]bool{}
		for _, c := range v.Columns {
			tables[v.Name][c.Name] = true
		}
	}

	owner := map[string]string{}
	for _, e := range n.Entities() {
		typ, ok := n.Type(e)
		x.True(ok, e)
		x.Contains(tables, typ, "%s: its type is no table ent makes", e)

		// The rule the package comment states: the message's name in lower
		// case, without the package.
		m, err := protoregistry.GlobalTypes.FindMessageByName(protoreflect.FullName(e))
		x.NoError(err, e)
		x.Equal(strings.ToLower(string(m.Descriptor().Name())), typ, e)

		x.NotContains(owner, typ, "%s and %s are both %q", e, owner[typ], typ)
		owner[typ] = e

		// Read back from an identifier of its own: a subject, an edge's target.
		at, ok := n.TypeOf(pdid.New(pd.Domains[e]))
		x.True(ok, e)
		x.Equal(typ, at, e)

		// An edge is named by its field, and is the column ent made of it
		// with `_id` after: the field, not the column.
		for _, edge := range n.Edges(e) {
			x.NotContains(edge.Field, "_id", "%s.%s", e, edge.Field)
			x.True(tables[typ][edge.Field+"_id"], "%s.%s: no column %s_id on %s", e, edge.Field, edge.Field, typ)
			_, ok := n.Type(edge.Entity)
			x.True(ok, "%s.%s points at %s, which has no type", e, edge.Field, edge.Entity)
		}
	}

	// The two the issue names, against ent's own constants: one in the app's
	// package, one in another package whose name is not in its type.
	x.Equal(entrobot.Table, typeOf(n.Type("app.Robot")))
	x.Equal(entthing.Table, typeOf(n.Type("shared.Thing")))
}

func TestASubjectIsTypedByItsIdentifier(t *testing.T) {
	x := require.New(t)
	for _, tt := range []struct {
		domain pdid.Domain
		want   string
	}{
		{pd.HolderDomain, entholder.Table},
		{pd.TenantDomain, enttenant.Table},
	} {
		typ, ok := pd.RelationNames.TypeOf(pdid.New(tt.domain))
		x.True(ok)
		x.Equal(tt.want, typ)
	}
	x.Equal("holder", entholder.Table)
	x.Equal("tenant", enttenant.Table)
}

func TestARobotsEdgesAreItsFields(t *testing.T) {
	x := require.New(t)
	var got []string
	for _, v := range pd.RelationNames.Edges("app.Robot") {
		got = append(got, v.Field+" "+v.Entity)
	}
	x.ElementsMatch([]string{"tenant app.Tenant", "thing shared.Thing", "cell app.Cell"}, got)
}

// TestARenamedEntityKeepsItsEarlierType: an engine holds tuples under the
// type an entity had, and payday does not move them. Each table the schema
// says it renamed is one of the earlier types of the entity whose table it
// became.
func TestARenamedEntityKeepsItsEarlierType(t *testing.T) {
	x := require.New(t)
	n := pd.RelationNames
	x.NotEmpty(pd.TableRenames, "the app renames nothing, so this holds nothing to anything")
	for _, r := range pd.TableRenames {
		found := false
		for _, e := range n.Entities() {
			if typeOf(n.Type(e)) == r.To {
				found = true
				x.Contains(n.Formerly(e), r.From, e)
			}
		}
		x.True(found, "no entity is %q", r.To)
	}
}

// typeOf is a type the table has, and "" for one it does not, which no
// table is called.
func typeOf(v string, ok bool) string {
	if !ok {
		return ""
	}
	return v
}
