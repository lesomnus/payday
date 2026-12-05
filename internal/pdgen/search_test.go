package pdgen_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/lesomnus/payday/internal/pdgen"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/search"
)

// searching is a Robot of every shape a search declaration takes: the header's
// three strings and its labels, a string of the app's own, one with presence,
// one in a oneof, and the key. `fields` is what it declares.
func searching(fields string) string {
	return tenant + `
message Robot {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string alias = 4;
  string name = 5;
  string desc = 6;
  map<string, string> labels = 7;
  string serial = 8;
  string nick = 9 [features.field_presence = EXPLICIT];
  oneof serials {
    string serial_old = 10;
    string serial_new = 11;
  }
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 7, erase: {hard: {}}, search: {fields: [` + fields + `]}};
}
`
}

// nameOf is the entry `pd.SearchNames` holds for `v`, as EmitSearch writes it:
// the fields as the generator resolved them, which is what a test of the
// lines of a document asks of here.
func nameOf(v *pdgen.Entity) search.Name {
	n := search.Name{Type: strings.ToLower(v.GoName()), Entity: string(v.FullName()), Domain: pdid.Domain(v.Domain)}
	for _, f := range v.Search.Fields {
		n.Fields = append(n.Fields, search.Field{Number: f.Number, Name: f.Name, Map: f.Map, ID: f.ID})
	}
	return n
}

func entityOf(t *testing.T, s *pdgen.Schema, name string) *pdgen.Entity {
	t.Helper()
	for _, v := range s.Entities {
		if v.GoName() == name {
			return v
		}
	}
	t.Fatalf("no entity %s", name)
	return nil
}

// rowOf is a row of `v` holding `values`, by field name: a string, or a map
// of strings, or for `id` the identifier.
func rowOf(v *pdgen.Entity, values map[string]any) *dynamicpb.Message {
	md := v.Descriptor()
	m := dynamicpb.NewMessage(md)
	for name, value := range values {
		fd := md.Fields().ByName(protoreflect.Name(name))
		switch x := value.(type) {
		case string:
			m.Set(fd, protoreflect.ValueOfString(x))
		case pdid.Id:
			m.Set(fd, protoreflect.ValueOfBytes(x.Bytes()))
		case map[string]string:
			entries := m.Mutable(fd).Map()
			for k, v := range x {
				entries.Set(protoreflect.ValueOfString(k).MapKey(), protoreflect.ValueOfString(v))
			}
		}
	}
	return m
}

// TestASearchIsReadOfEveryShapeItTakes: each shape a declaration may name is
// read as what it is -- a string, a map entry by entry, the key -- and a row
// of it makes the lines it holds values for, in the order declared, with
// what is empty making none. A string with presence, and one a oneof holds,
// are read as any other: unset is empty.
func TestASearchIsReadOfEveryShapeItTakes(t *testing.T) {
	x := require.New(t)
	s, err := read(t, searching(`"name", "labels", "id", "alias", "desc", "serial", "nick", "serial_new"`))
	x.NoError(err)

	v := entityOf(t, s, "Robot")
	x.NotNil(v.Search)
	x.Equal([]pdgen.SearchField{
		{Name: "name", Number: 5},
		{Name: "labels", Number: 7, Map: true},
		{Name: "id", Number: 1, ID: true},
		{Name: "alias", Number: 4},
		{Name: "desc", Number: 6},
		{Name: "serial", Number: 8},
		{Name: "nick", Number: 9},
		{Name: "serial_new", Number: 11},
	}, v.Search.Fields)
	x.Nil(entityOf(t, s, "Tenant").Search, "an entity that declared nothing")

	id := pdid.New(7)
	lines, err := nameOf(v).Lines(rowOf(v, map[string]any{
		"id":         id,
		"name":       "Arm Ｏｎｅ",
		"alias":      "arm-01",
		"serial":     "SN-0042",
		"serial_new": "N-7",
		"labels":     map[string]string{"site": "Seoul", "cad/file": "Cover", "empty": ""},
	}))
	x.NoError(err)
	x.Equal([]search.Line{
		{Field: 5, Text: "arm one"},
		{Field: 7, Key: "cad/file", Text: "cover"},
		{Field: 7, Key: "site", Text: "seoul"},
		{Field: 1, Text: search.ID(id)},
		{Field: 4, Text: "arm-01"},
		{Field: 8, Text: "sn-0042"},
		{Field: 11, Text: "n-7"},
	}, lines, "desc and nick are empty, and so is the label `empty`")

	lines, err = nameOf(v).Lines(rowOf(v, map[string]any{"serial_old": "O-1"}))
	x.NoError(err)
	x.Empty(lines, "the oneof holds its other member, and the declared one is empty")
}

// TestRenamingAFieldLeavesItsDocument: a field renamed, at the number it had,
// and named again in the declaration, makes the same lines of the same row --
// which is what lets an index stay right across the rename.
func TestRenamingAFieldLeavesItsDocument(t *testing.T) {
	x := require.New(t)
	before, err := read(t, searching(`"alias", "serial"`))
	x.NoError(err)
	after, err := read(t, strings.Replace(searching(`"alias", "code"`), "string serial = 8;", "string code = 8;", 1))
	x.NoError(err)

	id := pdid.New(7)
	b, a := entityOf(t, before, "Robot"), entityOf(t, after, "Robot")
	was, err := nameOf(b).Lines(rowOf(b, map[string]any{"id": id, "alias": "arm", "serial": "SN-1"}))
	x.NoError(err)
	is, err := nameOf(a).Lines(rowOf(a, map[string]any{"id": id, "alias": "arm", "code": "SN-1"}))
	x.NoError(err)
	x.Equal(was, is)
	x.Equal([]search.Line{{Field: 4, Text: "arm"}, {Field: 8, Text: "sn-1"}}, is)
}

// TestASearchRefuses: each shape a search does not match, each said with
// what finds it instead.
func TestASearchRefuses(t *testing.T) {
	robot := func(fields, extra string) string {
		return tenant + `
message Spec { uint32 axes = 1; }
enum Mode { MODE_UNSPECIFIED = 0; MODE_RUN = 1; }
message Robot {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string alias = 4;
` + extra + `
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 7, erase: {hard: {}}, search: {` + fields + `}};
}
`
	}

	for _, tt := range []struct {
		what   string
		fields string
		extra  string
		says   string
	}{
		{"no field", ``, ``, "search: names no field"},
		{"an empty list", `fields: []`, ``, "search: names no field"},
		{"a name twice", `fields: ["alias", "alias"]`, ``, `fields[1]: "alias" is named twice`},
		{"a name of no field", `fields: ["handle"]`, ``, `fields[0]: "handle" is no field of Robot; it has "id", "alias"`},
		{"an edge", `fields: ["tenant"]`, ``, `"tenant" is an edge to test.Tenant, a row of its own: declare ` + "`search`" + ` on Tenant`},
		{"a secret", `fields: ["pin"]`, `string pin = 8 [(payday.field) = {secret: true}];`, `"pin" is secret`},
		{"a repeated string", `fields: ["tags"]`, `repeated string tags = 8;`, `"tags" is repeated`},
		{"a message", `fields: ["spec"]`, `Spec spec = 8;`, `"spec" is a message (test.Spec), kept whole in one column`},
		{"a time", `fields: ["date_serviced"]`, `google.protobuf.Timestamp date_serviced = 8 [(orm.field) = {nullable: true}];`, `"date_serviced" is a time`},
		{"a number", `fields: ["hours"]`, `int64 hours = 8;`, `"hours" is int64, which is compared rather than read as text: a List filters by it`},
		{"a float", `fields: ["load"]`, `double load = 8;`, `"load" is double`},
		{"a bool", `fields: ["running"]`, `bool running = 8;`, `"running" is bool`},
		{"an enum", `fields: ["mode"]`, `Mode mode = 8;`, `"mode" is an enum (test.Mode)`},
		{"bytes not the key", `fields: ["blob"]`, `bytes blob = 8 [(orm.field) = {default: ""}];`, `"blob" is bytes, which is no text a person types`},
		{"a map of numbers", `fields: ["counts"]`, `map<string, int64> counts = 8;`, `"counts" is a map of string to int64`},
	} {
		t.Run(tt.what, func(t *testing.T) {
			_, err := read(t, robot(tt.fields, tt.extra))
			require.ErrorContains(t, err, tt.says)
		})
	}

	t.Run("an entity that answers neither a List nor a Get", func(t *testing.T) {
		_, err := read(t, tenant+`
message Robot {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string alias = 4;
  option (orm.message) = {rpc: {add: {}, patch: {}}};
  option (payday.entity) = {domain: 7, erase: {hard: {}}, search: {fields: ["alias"]}};
}
`)
		require.ErrorContains(t, err, "search: Robot answers neither a List nor a Get, so a row a search found could not be read back")
	})
}

// TestASearchIsDeclaredOnWhatARelationMaySelect: payday's records are not
// found by a search -- the trail here -- and payday's tenant and holder are,
// when an overlay of the app's says so, as the page of them is.
func TestASearchIsDeclaredOnWhatARelationMaySelect(t *testing.T) {
	x := require.New(t)
	own := ownAll(t)

	searchOn := func(marker, fields string) string {
		i := strings.Index(own, marker)
		x.GreaterOrEqual(i, 0, marker)
		return own[:i] + "search: {fields: [" + fields + "]}\n" + own[i:]
	}

	_, err := readAs(t, "fleet", searchOn("own: OWN_AUDIT", `"action"`))
	x.ErrorContains(err, "search: Audit is one of payday's own records, which a search does not find")

	s, err := readAs(t, "fleet", searchOn("own: OWN_TENANT", `"alias", "name", "labels"`))
	x.NoError(err, "an overlay may say what payday's tenant is found by")
	x.Len(entityOf(t, s, "Tenant").Search.Fields, 3)

	s, err = readAs(t, "fleet", searchOn("own: OWN_HOLDER", `"name"`))
	x.NoError(err, "and payday's holder")
	x.Equal([]string{"fleet.Holder: search: name is personal, and a search engine's index holds what a search matches: " +
		"with an engine, that index is a store of personal data, erased from as the row is"}, pdgen.Warnings(s),
		"a personal field may be named, and is said once")
}

// TestNothingIsWrittenForAnAppThatDeclaresNoSearch: a schema with no
// declaration generates the same file with EmitSearch as without it --
// nothing, not even the import -- and one with a declaration lists only the
// entities that made one, so no document of another can be made by what is
// generated.
func TestNothingIsWrittenForAnAppThatDeclaresNoSearch(t *testing.T) {
	x := require.New(t)
	paths := pdgen.Paths{Ent: "example.com/app/internal/ent", Bare: "example.com/app/server/bare"}
	emit := func(src string, search bool) string {
		s, p, err := readPlugin(t, map[string]string{"test/schema.proto": inPkg("fleet", src)})
		x.NoError(err)
		g := p.NewGeneratedFile("pd.go", "example.com/app/server/pd")
		g.P("package pd")
		g.P()
		pdgen.EmitRelationNames(g, s, paths)
		if search {
			pdgen.EmitSearch(g, s, paths, "example.com/app")
		}
		b, err := g.Content()
		x.NoError(err)
		return string(b)
	}

	none := ownAll(t) + shapes
	x.Equal(emit(none, false), emit(none, true))

	declared := strings.Replace(none, `domain: 9, tenanted: {via: "robot.tenant"}`, `domain: 9, tenanted: {via: "robot.tenant"}, search: {fields: ["id"]}`, 1)
	out := emit(declared, true)
	x.Contains(out, `"github.com/lesomnus/payday/search"`)
	x.Contains(out, "var searchPartName = search.Name{")
	x.Regexp(`Tenant: "via \d+>\d+\.\d+>\d+",`, out, "two steps to its tenant, by number and domain, for ShapeOf")
	x.Contains(out, "{Number: 1, Name: \"id\", ID: true},")
	x.Contains(out, "Get: app.PartService_Get_FullMethodName,")
	x.NotContains(out, "List:", "Part has no List")
	x.Contains(out, "func SearchPartDoc(ctx context.Context, s bare.Server, v *app.Part) (search.Doc, error) {")
	x.Contains(out, "parent, err := left(ctx, s, up, nil)", "two steps to its tenant: read as the trail reads it")
	for _, v := range []string{"Robot", "Site", "Arm", "Fleet", "Tenant", "Holder", "Audit"} {
		x.NotContains(out, "Search"+v+"Doc", v)
		x.NotContains(out, "search"+v+"Name", v)
		x.NotContains(out, "*app."+v+":", v)
	}
}
