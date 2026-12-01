package cmd_test

import (
	_ "embed"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// spiceSchema is the SpiceDB schema of this app's entities in the names
// `pd.RelationNames` gives them with nothing overridden: what an app writes
// to its engine before it installs the adapter, and what every test in
// spicedb_test.go and spicedb_walk_test.go writes to its own.
//
// It defines every entity `pd.NewRelations` may select, and not only the ones
// the stack tests decide: the walk (spicedb_walk_test.go) decides `*.*`, as
// the walk with the fake does, and an item of a type the engine's schema
// lacks fails the whole call Unavailable rather than answer no. The ones no
// test writes a tuple for -- a job, a seal -- have the roles an app would
// give them, so that each is asked as the engine would be asked.
//
// It is a file of its own and not the adapter's `testdata/schema.zed` read
// from two directories over: that one is the guide's, and the guide's robot
// has no joints, so its `robot` lacks the `add_joint` a joint is added by.
// SpiceDB's language has no way to add a permission to a definition written
// elsewhere, and splicing lines into the guide's text would be a schema
// nobody can read in one place. So this one is the guide's and more, and
// TestSpiceDBSchemaIsTheGuidesAndMore holds it to that, line for line.
//
//go:embed testdata/spicedb.zed
var spiceSchema string

// spiceDefinition is one `definition` of a schema: its relations, by name,
// with the type each holds, and its permissions, by name, with their
// expressions, and every line of it as written.
type spiceDefinition struct {
	relations   map[string]string
	permissions map[string]string
	lines       []string
}

// spiceDefinitions reads the definitions of a schema written as the ones
// here are: one statement a line, no caveats, no wildcards, one type a
// relation. Anything else is a line it does not know, and fails the test
// rather than be passed over.
func spiceDefinitions(t *testing.T, sch string) map[string]spiceDefinition {
	t.Helper()
	var (
		definition = regexp.MustCompile(`^definition ([a-z0-9_/]+) \{(\})?$`)
		relation   = regexp.MustCompile(`^relation ([a-z0-9_]+): ([a-z0-9_/]+)$`)
		permission = regexp.MustCompile(`^permission ([a-z0-9_]+) = (.+)$`)
	)
	out := map[string]spiceDefinition{}
	name := ""
	for i, line := range strings.Split(sch, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "":
			continue
		case name == "":
			m := definition.FindStringSubmatch(line)
			require.NotNil(t, m, "line %d: %q is no definition", i+1, line)
			out[m[1]] = spiceDefinition{relations: map[string]string{}, permissions: map[string]string{}}
			if m[2] == "" {
				name = m[1]
			}
		case line == "}":
			name = ""
		default:
			d := out[name]
			d.lines = append(d.lines, line)
			if m := relation.FindStringSubmatch(line); m != nil {
				d.relations[m[1]] = m[2]
			} else if m := permission.FindStringSubmatch(line); m != nil {
				d.permissions[m[1]] = m[2]
			} else {
				t.Fatalf("line %d: %q is no relation or permission this reads", i+1, line)
			}
			out[name] = d
		}
	}
	require.Empty(t, name, "definition %s is not closed", name)
	return out
}

// TestSpiceDBSchemaIsInTheAppsNames holds the schema to the name table, so
// that renaming a message or an edge fails here rather than detach the
// engine's schema from the app without a word: every type is an entity's
// table name, every relation to another entity is an edge of the entity
// with that field and that target, every parent's `add_<type>` is on the
// type of an edge the entity's Parents name, and every `clear_<field>` is on
// the entity whose Parents name that field. And the other way round: every
// entity it defines can be added under each of its parents, has the three
// permissions a row is asked, and can be taken out of each parent its Patch
// can clear -- the parents with an `<field>_null` in its PatchRequest, which
// is what a write that clears one is asked of the row by. That last is read
// off the Patch alone: an entity with an Apply and no Patch, whose document
// can remove a parent, is not caught here. In this app the Cell is the one
// with an Apply and no Patch, and its one parent, its tenant, is immutable.
//
// A relation whose type is one a caller can be -- `owner: holder` -- is a
// role, which is the app's own to name and nothing the table says.
func TestSpiceDBSchemaIsInTheAppsNames(t *testing.T) {
	x := require.New(t)
	n := pd.RelationNames
	defs := spiceDefinitions(t, spiceSchema)

	entityOf := map[string]string{}
	for _, e := range n.Entities() {
		typ, _ := n.Type(e)
		entityOf[typ] = e
	}
	subject := map[string]bool{}
	for _, e := range n.Subjects() {
		typ, _ := n.Type(e)
		subject[typ] = true
	}
	targetOf := func(entity, field string) string {
		for _, v := range n.Edges(entity) {
			if v.Field == field {
				typ, _ := n.Type(v.Entity)
				return typ
			}
		}
		return ""
	}

	for typ, d := range defs {
		e, ok := entityOf[typ]
		x.True(ok, "definition %s is no entity's type", typ)
		if subject[typ] {
			continue
		}
		for _, p := range []string{"read", "patch", "erase"} {
			x.Contains(d.permissions, p, "%s cannot be asked %s", typ, p)
		}
		for rel, target := range d.relations {
			if subject[target] {
				continue
			}
			_, ok := entityOf[target]
			x.True(ok, "%s#%s holds %s, which is no entity's type", typ, rel, target)
			x.Equal(target, targetOf(e, rel), "%s#%s: %s has no edge %q to a %s", typ, rel, e, rel, target)
		}
		for perm := range d.permissions {
			if field, ok := strings.CutPrefix(perm, "clear_"); ok {
				x.Contains(n.Parents(e), field, "%s#%s: %s does not hang from its %q (its parents are %v)", typ, perm, e, field, n.Parents(e))
				continue
			}
			child, ok := strings.CutPrefix(perm, "add_")
			if !ok {
				continue
			}
			c, ok := entityOf[child]
			x.True(ok, "%s#%s adds a %s, which is no entity's type", typ, perm, child)
			parents := []string{}
			for _, f := range n.Parents(c) {
				parents = append(parents, targetOf(c, f))
			}
			x.Contains(parents, typ, "%s#%s: a %s does not hang from a %s (its parents are %v)", typ, perm, child, typ, n.Parents(c))
		}
		// And each parent the table gives it can be asked to take one, and
		// each its Patch can clear, to let one go.
		patch, _ := protoregistry.GlobalTypes.FindMessageByName(protoreflect.FullName(e + "PatchRequest"))
		for _, f := range n.Parents(e) {
			parent := targetOf(e, f)
			x.Contains(defs, parent, "%s hangs from %s by %s, and there is no definition of it", typ, parent, f)
			x.Contains(defs[parent].permissions, "add_"+typ, "%s cannot be added under its %s", typ, f)
			if patch != nil && patch.Descriptor().Fields().ByName(protoreflect.Name(f+"_null")) != nil {
				x.Contains(d.permissions, "clear_"+f, "%s cannot be taken out of its %s, which its Patch clears", typ, f)
			}
		}
	}

	// The entities the stack is tried with, the one a caller is, and one that
	// hangs from a robot: a schema that lost any of them would pass the above
	// and try nothing. And the robot's PatchRequest, by the name the check
	// above looks it up by: a name that found nothing would hold nothing.
	for _, e := range append(slices.Clone(spiceEntities), "app.Holder", "app.Tenant", "app.Reading") {
		typ, _ := n.Type(e)
		x.Contains(defs, typ, e)
	}
	_, err := protoregistry.GlobalTypes.FindMessageByName("app.RobotPatchRequest")
	x.NoError(err)
}

// TestSpiceDBSchemaIsTheGuidesAndMore: every line of every definition the
// guide's schema has -- the adapter's `testdata/schema.zed`, which the
// adapter's tests hold docs/guide/relationships.md to -- is in this one's
// definition of the same type. What the guide tells an app to write is then
// what this app is tried with, and a change to one that does not reach the
// other fails here.
//
// The guide is the repository's, and a copy of this app made somewhere else
// -- internal/pdcli's tests generate one in a temporary directory and run
// these tests there -- has none beside it. That, and only that, is skipped,
// decided as the adapter's own guide test decides it
// (`relation/relationspicedb/guide_test.go`): payday's go.mod three
// directories up says this is the repository, where a schema missing is a
// failure. Skipping on the file alone would make a guide deleted or moved
// inside the repository a pass.
func TestSpiceDBSchemaIsTheGuidesAndMore(t *testing.T) {
	if b, err := os.ReadFile("../../../go.mod"); err != nil || !regexp.MustCompile(`(?m)^module github\.com/lesomnus/payday$`).Match(b) {
		t.Skip("not in payday's repository, so there is no guide's schema to hold this to")
	}
	b, err := os.ReadFile("../../../relation/relationspicedb/testdata/schema.zed")
	require.NoError(t, err)
	guide := spiceDefinitions(t, string(b))
	ours := spiceDefinitions(t, spiceSchema)
	require.NotEmpty(t, guide)
	for typ, d := range guide {
		require.Contains(t, ours, typ)
		for _, line := range d.lines {
			require.Contains(t, ours[typ].lines, line, "%s", typ)
		}
	}
}
