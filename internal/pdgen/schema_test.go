package pdgen_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/bufbuild/protocompile"
	"github.com/protobuf-orm/protobuf-orm/graph"
	"github.com/protobuf-orm/protobuf-orm/graph/gogen"
	"google.golang.org/protobuf/compiler/protogen"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/pluginpb"

	"github.com/lesomnus/payday/internal/pdgen"

	// Linked so that their descriptors are in the global registry, which is
	// what the compiler below resolves imports against -- and pdpb is read
	// for its own descriptor once, below.
	"github.com/lesomnus/payday/pdpb"
	_ "github.com/protobuf-orm/protobuf-orm/ormpb"
)

// read compiles a schema written inline and hands it to the reader, which is
// what the plugin does with what buf gives it.
//
// It is done in memory rather than by running buf so that a test that asks
// "what does it say when this is wrong" costs nothing to write and nothing to
// run. The imports resolve out of the global registry -- `orm.proto` and
// `payday.proto` are linked into this binary -- so there is no import path to
// keep in step with anything.
func read(t *testing.T, src string) (*pdgen.Schema, error) {
	return readAs(t, "test", src)
}

// readAs is [read] in a named package, for the cases that are about payday's
// own entities and so have to be declared where payday declares them.
func readAs(t *testing.T, pkg string, src string) (*pdgen.Schema, error) {
	t.Helper()
	return readFiles(t, map[string]string{"test/schema.proto": inPkg(pkg, src)})
}

// inPkg is the boilerplate above a schema: the edition, the imports, and the
// package the schema is read as. One `go_package` however many files there
// are, because that is the rule an app is under too -- see
// docs/guide/packages.md.
func inPkg(pkg, src string) string {
	return "edition = \"2023\";\npackage " + pkg + ";\n" +
		"import \"orm.proto\";\nimport \"payday.proto\";\n" +
		"import \"google/protobuf/timestamp.proto\";\n" +
		"option features.field_presence = IMPLICIT;\n" +
		"option go_package = \"example.com/app\";\n" + src
}

// readFiles is [read] over several files at once, which is the only way to
// hold entities in more than one proto package -- a package is a property of
// a file. Every file given is a file to generate, which is what buf hands the
// plugin for an app's own schema.
func readFiles(t *testing.T, files map[string]string) (*pdgen.Schema, error) {
	t.Helper()

	s, _, err := readPlugin(t, files)
	return s, err
}

// readPlugin is [readFiles], and the plugin it read the schema out of -- for a
// test that wants what an emitter writes rather than what the reader says.
func readPlugin(t *testing.T, files map[string]string) (*pdgen.Schema, *protogen.Plugin, error) {
	t.Helper()

	names := slices.Sorted(maps.Keys(files))

	c := protocompile.Compiler{
		Resolver: protocompile.CompositeResolver{
			&protocompile.SourceResolver{
				Accessor: protocompile.SourceAccessorFromMap(files),
			},
			protocompile.ResolverFunc(func(p string) (protocompile.SearchResult, error) {
				fd, err := protoregistry.GlobalFiles.FindFileByPath(p)
				if err != nil {
					return protocompile.SearchResult{}, err
				}

				return protocompile.SearchResult{Desc: fd}, nil
			}),
		},
		SourceInfoMode: protocompile.SourceInfoStandard,
	}

	fs, err := c.Compile(context.Background(), names...)
	if err != nil {
		t.Fatalf("compile the schema this test is about: %v", err)
	}

	// protogen is what the plugin sees, so the test sees it too.
	req := &pluginpb.CodeGeneratorRequest{FileToGenerate: names}
	seen := map[string]bool{}
	var add func(fd protoreflect.FileDescriptor)
	add = func(fd protoreflect.FileDescriptor) {
		if seen[fd.Path()] {
			return
		}
		seen[fd.Path()] = true

		// Dependencies first: protogen reads them in order and a file whose
		// imports have not been seen yet is a file it cannot resolve.
		is := fd.Imports()
		for i := range is.Len() {
			add(is.Get(i).FileDescriptor)
		}
		req.ProtoFile = append(req.ProtoFile, rebuild(t, fd))
	}
	for _, f := range fs {
		add(f)
	}

	p, err := protogen.Options{ImportRewriteFunc: pdgen.RewriteImport}.New(req)
	if err != nil {
		t.Fatalf("build the plugin request: %v", err)
	}

	g := graph.NewGraph()
	if err := gogen.ParseFiles(context.Background(), g, p.Files); err != nil {
		return nil, nil, fmt.Errorf("orm: %w", err)
	}

	v, err := pdgen.Read(g, p.Files)
	return v, p, err
}

// rebuild round-trips a descriptor through its wire form so that the custom
// options in it come back as the concrete types this binary has linked.
//
// The compiler above resolves `orm.proto` and `payday.proto` out of the global
// registry, and what it makes of an option written against them is a dynamic
// message. `proto.GetExtension` is handed the concrete type and panics on the
// dynamic one, so the two are reconciled here rather than everywhere the
// generator reads an option.
func rebuild(t *testing.T, fd protoreflect.FileDescriptor) *descriptorpb.FileDescriptorProto {
	t.Helper()

	b, err := proto.Marshal(protodesc.ToFileDescriptorProto(fd))
	if err != nil {
		t.Fatalf("hold %s: %v", fd.Path(), err)
	}

	v := &descriptorpb.FileDescriptorProto{}
	// The default resolver is the global type registry, which is where the
	// linked extensions are.
	if err := proto.Unmarshal(b, v); err != nil {
		t.Fatalf("read %s back: %v", fd.Path(), err)
	}

	return v
}

// entity is the boilerplate every case below would otherwise repeat: a keyed
// message with whatever payday option the case is about.
func entity(name, opts string, extra ...string) string {
	return entityWith(name, opts, "", extra...)
}

// entityWith is [entity] with something more in `(orm.message)` -- an index,
// today.
func entityWith(name, opts, orm string, extra ...string) string {
	body := ""
	for _, v := range extra {
		body += v + "\n"
	}

	return fmt.Sprintf(`
message %s {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  string alias = 4;
%s
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}%s};
  option (payday.entity) = {%s, erase: {hard: {}}};
}
`, name, body, orm, opts)
}

const tenant = `
message Tenant {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  string alias = 4 [(orm.field) = {unique: true}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 1, tenant: {}, erase: {hard: {}}};
}
`

func TestReads(t *testing.T) {
	s, err := read(t, tenant+entity("Robot", `domain: 7, tenanted: {via: "tenant"}`,
		`Tenant tenant = 2 [(orm.edge) = {}];`))
	if err != nil {
		t.Fatal(err)
	}

	byName := map[string]*pdgen.Entity{}
	for _, v := range s.Entities {
		byName[v.GoName()] = v
	}

	if s.Tenant == nil || s.Tenant.GoName() != "Tenant" {
		t.Fatalf("the tenant was not found: %v", s.Tenant)
	}
	if got := byName["Robot"].Domain; got != 7 {
		t.Errorf("Robot domain: %d", got)
	}
	if got := byName["Robot"].Name; got != "robot" {
		t.Errorf("Robot name: %q, and nothing declared one so it should be the message folded down", got)
	}
	if got := byName["Robot"].Via; len(got) != 1 || got[0] != "tenant" {
		t.Errorf("Robot via: %v", got)
	}
}

// TestAnEdgeMayCrossAProtoPackage pins what docs/guide/packages.md claims: an
// entity in a package that is not the app's reaches the tenant "by an
// ordinary edge". The test app's second package holds only a global entity
// with no edges, so this is the one place the claim is provoked rather than
// stated.
func TestAnEdgeMayCrossAProtoPackage(t *testing.T) {
	s, err := readFiles(t, map[string]string{
		"test/schema.proto": inPkg("test", tenant),
		"test/other.proto": inPkg("other", `
import "test/schema.proto";
message Gadget {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  test.Tenant tenant = 2 [(orm.edge) = {}];
  string alias = 4;
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {
    domain: 7
    tenanted: {via: "tenant"}
    list: {order: [{field: {name: "id"}}], max: 100, by: [{name: "ref"}, {name: "tenant"}]}
    erase: {hard: {}}
  };
}`),
	})
	if err != nil {
		t.Fatal(err)
	}

	if s.Tenant == nil || s.Tenant.FullName() != "test.Tenant" {
		t.Fatalf("the tenant was not found across the boundary: %v", s.Tenant)
	}

	byName := map[protoreflect.FullName]*pdgen.Entity{}
	for _, v := range s.Entities {
		byName[v.FullName()] = v
	}

	// By full name, so that a harness quietly folding the two files into one
	// package would read as the failure it is rather than as a pass.
	v, ok := byName["other.Gadget"]
	if !ok {
		t.Fatalf("no other.Gadget among %d entities", len(s.Entities))
	}
	if got := v.Via; len(got) != 1 || got[0] != "tenant" {
		t.Errorf("Gadget via: %v", got)
	}
	// The filter names its target in full, which is what makes it usable from
	// a file in either package; see [By.Target].
	if by := v.List.By; len(by) != 2 || by[1].Edge != "tenant" || by[1].Target != "test.Tenant" {
		t.Errorf("Gadget by: %+v", by)
	}
}

// TestRefuses is the whole reason the option exists. Each of these is
// something that compiles, runs, and is wrong in a way nothing would report.
func TestRefuses(t *testing.T) {
	for _, tt := range []struct {
		what string
		src  string
		says string
	}{{
		what: "an entity that says nothing at all",
		src: tenant + `
message Robot {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
}`,
		says: "(payday.entity)",
	}, {
		// Saying nothing is behind the wall by the edge called `tenant`, so what
		// is refused is not the silence -- it is an entity with no such edge.
		// See TestSayingNothingIsBehindTheWall for the other half.
		what: "an entity that said nothing and has no tenant to be behind",
		src:  tenant + entity("Robot", `domain: 7`),
		says: `has no edge "tenant"`,
	}, {
		what: "a domain of zero, which is what an unregistered identifier reads as",
		src:  tenant + entity("Robot", `domain: 0, global: {}`),
		says: "domain",
	}, {
		what: "a domain that does not fit in the byte an identifier carries",
		src:  tenant + entity("Robot", `domain: 256, global: {}`),
		says: "one byte",
	}, {
		what: "two entities sharing a domain, which makes an old identifier lie",
		src:  tenant + entity("Robot", `domain: 1, global: {}`),
		says: "both declare domain 1",
	}, {
		what: "two entities written the same way",
		src:  tenant + entity("Robot", `domain: 7, name: "tenant", global: {}`),
		says: "both written",
	}, {
		what: "two entities claiming to be the tenant",
		src:  tenant + entity("Robot", `domain: 7, tenant: {}`),
		says: "a wall is made of one thing",
	}, {
		what: "a tenanted entity in a schema with no tenant",
		src:  entity("Robot", `domain: 7, tenanted: {via: "tenant"}`),
		says: "nothing in this schema says it is the tenant",
	}, {
		what: "a via that names an edge the entity does not have",
		src: tenant + entity("Robot", `domain: 7, tenanted: {via: "owner"}`,
			`Tenant tenant = 2 [(orm.edge) = {}];`),
		says: `no edge "owner"`,
	}, {
		what: "a via that arrives somewhere that is not the tenant",
		src: tenant +
			entity("Robot", `domain: 7, tenanted: {via: "tenant"}`, `Tenant tenant = 2 [(orm.edge) = {}];`) +
			entity("Joint", `domain: 8, tenanted: {via: "robot"}`, `Robot robot = 2 [(orm.edge) = {}];`),
		says: "arrives at test.Robot",
	}, {
		// `secret` already keeps it off the trail and off every read, so the
		// two together say one thing twice, and the second is read as a
		// difference somebody meant.
		what: "a field declared secret and personal",
		src: tenant + entity("Robot", `domain: 7, global: {}`,
			`string email = 8 [(payday.field) = {secret: true, personal: true}];`),
		says: "declared secret and personal",
	}, {
		what: "an edge declared personal, which is another row's key",
		src: tenant + entity("Robot", `domain: 7, global: {}`,
			`Robot buddy = 8 [(orm.edge) = {nullable: true}, (payday.field) = {personal: true}];`),
		says: "an edge cannot be personal",
	}, {
		what: "a key declared personal, which is what the trail names a row by",
		src: tenant + `
message Robot {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}, (payday.field) = {personal: true}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 7, global: {}, erase: {hard: {}}};
}`,
		says: "the key cannot be personal",
	}, {
		// Read off nothing, it would keep the person in the column it is
		// inside on the trail while saying it did not (payday#115).
		what: "a field of a message a column holds declared personal",
		src: tenant + `
message Contact {
  string phone = 1 [(payday.field) = {personal: true}];
}
` + entity("Robot", `domain: 7, global: {}`, `Contact contact = 8;`),
		says: "test.Contact is not an entity",
	}, {
		what: "a field of a message nested in an entity declared secret",
		src: tenant + `
message Robot {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  message Key {
    bytes verifier = 1 [(payday.field) = {secret: true}];
  }
  Key key = 8;
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 7, global: {}, erase: {hard: {}}};
}`,
		says: "test.Robot.Key is not an entity",
	}} {
		t.Run(tt.what, func(t *testing.T) {
			_, err := read(t, tt.src)
			if err == nil {
				t.Fatal("generated anyway")
			}
			if !strings.Contains(err.Error(), tt.says) {
				t.Fatalf("the refusal does not say %q:\n%s", tt.says, err)
			}
			t.Log(err)
		})
	}
}

// TestImpersonalStaysOutOfReach: the number and the name `impersonal` had, for
// the few hours before `personal` had presence, are reserved -- so no later
// field takes either and is read off a schema written against it as something
// it never meant.
func TestImpersonalStaysOutOfReach(t *testing.T) {
	md := (&pdpb.Field{}).ProtoReflect().Descriptor()
	if !md.ReservedRanges().Has(4) {
		t.Fatal("field 4 of payday.Field is free to be spent again")
	}
	if !md.ReservedNames().Has("impersonal") {
		t.Fatal("the name impersonal is free to be spent again")
	}
}

// TestPersonalIsRead: what an entity declared personal is read by name and by
// number, beside what it declared secret and what it said is not personal, and
// only for the entity it is on.
func TestPersonalIsRead(t *testing.T) {
	s, err := read(t, tenant+entity("Robot", `domain: 7, global: {}`,
		`string email = 8 [(payday.field) = {personal: true}];`,
		`bytes hash = 9 [(payday.field) = {secret: true}];`,
		`map<string, string> notes = 10 [(payday.field) = {personal: true}];`,
		`string role = 11 [(payday.field) = {personal: false}];`,
	))
	if err != nil {
		t.Fatal(err)
	}

	for _, v := range s.Sorted() {
		switch v.GoName() {
		case "Robot":
			if !slices.Equal(v.Personal, []string{"email", "notes"}) || !slices.Equal(v.PersonalNumbers, []uint32{8, 10}) {
				t.Errorf("Robot is personal in %v %v", v.Personal, v.PersonalNumbers)
			}
			if !slices.Equal(v.NotPersonal, []string{"role"}) {
				t.Errorf("Robot is said not personal in %v", v.NotPersonal)
			}
			if !slices.Equal(v.SecretNumbers, []uint32{9}) {
				t.Errorf("Robot is secret in %v", v.SecretNumbers)
			}
		default:
			if len(v.Personal) > 0 {
				t.Errorf("%s is personal in %v, and declared nothing", v.GoName(), v.Personal)
			}
		}
	}
}

// TestNames is what a message is written as when the schema did not say.
func TestNames(t *testing.T) {
	s, err := read(t, tenant+
		entity("WorkCell", `domain: 7, global: {}`)+
		entity("Robot", `domain: 8, name: "bot", global: {}`))
	if err != nil {
		t.Fatal(err)
	}

	want := map[string]string{"Tenant": "tenant", "WorkCell": "work-cell", "Robot": "bot"}
	for _, v := range s.Entities {
		if got := v.Name; got != want[v.GoName()] {
			t.Errorf("%s: %q, want %q", v.GoName(), got, want[v.GoName()])
		}
	}
}

// TestTenantedByField is the form an audit trail needs.
//
// A trail row names its tenant with a column and holds no edge to it, and that
// is deliberate: what it records happened, and it goes on being true after the
// tenant it happened in is gone. There is no foreign key to walk, so `via`
// cannot say it.
func TestTenantedByField(t *testing.T) {
	t.Run("reads a column instead of an edge", func(t *testing.T) {
		s, err := read(t, tenant+`
message Audit {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  bytes tenant_id = 2 [(orm.field) = {type: TYPE_UUID}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 3, tenanted: {field: "tenant_id"}, erase: {hard: {}}};
}`)
		if err != nil {
			t.Fatal(err)
		}

		for _, v := range s.Entities {
			if v.GoName() != "Audit" {
				continue
			}
			if len(v.Columns) != 1 || v.Columns[0] != "tenant_id" {
				t.Errorf("field: %q", v.Columns)
			}
			if len(v.Via) != 0 {
				t.Errorf("via: %v, and a column is not an edge", v.Via)
			}
		}
	})

	for _, tt := range []struct {
		what string
		src  string
		says string
	}{{
		what: "a column that is not there",
		src:  tenant + entity("Audit", `domain: 3, tenanted: {field: "tenant_id"}`),
		says: `no field "tenant_id"`,
	}, {
		what: "a column that could not hold an identifier",
		src:  tenant + entity("Audit", `domain: 3, tenanted: {field: "alias"}`),
		says: "a tenant is named by a uuid",
	}, {
		what: "an edge named where a column was asked for",
		src: tenant + entity("Audit", `domain: 3, tenanted: {field: "tenant"}`,
			`Tenant tenant = 2 [(orm.edge) = {}];`),
		says: "say `via` for those",
	}, {
		what: "both at once, which are not two ways of writing one thing",
		src: tenant + entity("Audit", `domain: 3, tenanted: {via: "tenant", field: "tenant_id"}`,
			`Tenant tenant = 2 [(orm.edge) = {}];`),
		says: "not two ways of writing one thing",
	}} {
		t.Run(tt.what+" is refused", func(t *testing.T) {
			_, err := read(t, tt.src)
			if err == nil {
				t.Fatal("generated anyway")
			}
			if !strings.Contains(err.Error(), tt.says) {
				t.Fatalf("the refusal does not say %q:\n%s", tt.says, err)
			}
			t.Log(err)
		})
	}
}

// TestOverlayMayAddAndMayNotChange is the guard on the one thing merging does
// silently.
//
// protobuf-merge takes the overlay's word for a number that is already there.
// So an overlay that redeclares payday's `alias` wins, and the app compiles: the
// wall goes on reading a tenant and `auth` goes on looking a holder up, both
// against a column that is no longer what they were written for.
func TestOverlayMayAddAndMayNotChange(t *testing.T) {
	// payday's Holder as it ships, with the numbers this test is about spelled
	// out so that a reader does not have to open another file.
	holder := func(extra string) string {
		return `
message Holder {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string alias = 4 [(payday.field) = {personal: true}];
  string name = 5 [(payday.field) = {personal: true}];
  string desc = 6 [(payday.field) = {personal: true}];
  map<string, string> labels = 7 [(payday.field) = {personal: true}];
  google.protobuf.Timestamp date_updated = 13 [(orm.field) = {version: {}}];
  google.protobuf.Timestamp date_erased = 14 [(orm.field) = {erased: {}}];
  google.protobuf.Timestamp date_created = 15 [(orm.field) = {immutable: true, default: ""}];
` + extra + `
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 2, own: OWN_HOLDER};
}`
	}

	t.Run("adding in the app's own numbers is fine", func(t *testing.T) {
		if _, err := readAs(t, "payday", tenantOf("payday")+holder(`
  string email = 8;
  bytes badge = 16;
`)); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("an overlay adding a field numbered 3 is accepted", func(t *testing.T) {
		// 3 sits inside payday's block and is not payday's: no entity of
		// payday's declares it, so the refusal -- which reads off what payday
		// declared rather than off a range -- has nothing to hold it against,
		// and what an overlay puts there is read as the set edge. That is the
		// promise in docs/schema.md ("field 3 is yours"), pinned here so a
		// tidy-up that widens the refusal to the whole 1..7 block cannot take
		// the slot back quietly.
		s, err := readAs(t, "payday", tenantOf("payday")+holder(`
  Site site = 3 [(orm.edge) = {}];
`)+`
message Site {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {}];
  string alias = 4;
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 8, tenanted: {via: "tenant"}, erase: {hard: {}}};
}`)
		if err != nil {
			t.Fatal(err)
		}
		if s.Set == nil || string(s.Set.FullName()) != "payday.Site" {
			t.Fatalf("the overlay's 3 was not read as the set edge: %v", s.Set)
		}
	})

	t.Run("an overlay's field is anywhere but where payday's next one goes", func(t *testing.T) {
		for n, kept := range map[int]bool{99: false, 100: true, 150: true, 199: true, 200: false} {
			_, err := readAs(t, "payday", tenantOf("payday")+holder(fmt.Sprintf("  string badge = %d;\n", n)))
			if !kept {
				if err != nil {
					t.Errorf("%d: %v", n, err)
				}
				continue
			}
			want := fmt.Sprintf(`payday.Holder: %d is kept for payday, and "badge" is at it: 100..199 of payday's own entities`, n)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%d: want %q, got %v", n, want, err)
			}
		}

		// An app's own entity has them all.
		if _, err := read(t, tenant+entity("Robot", `domain: 7, global: {}`, `string badge = 150;`)); err != nil {
			t.Error(err)
		}
	})

	for _, tt := range []struct {
		what string
		body string
		says string
	}{{
		what: "redeclaring one of payday's with another type",
		body: `  int64 alias = 4;`,
		says: `4 is payday's "alias"`,
	}, {
		what: "renaming one of payday's",
		body: `  string handle = 4;`,
		says: `redeclared as "handle"`,
	}, {
		what: "making one of payday's a list",
		body: `  repeated string alias = 4 [(payday.field) = {personal: true}];`,
		says: `4 is payday's "alias" (string) and was redeclared as "alias" (repeated string)`,
	}, {
		// The name and the type kept, and the column taken away: the wall
		// and `auth` read an alias that is no longer in the table.
		what: "taking one of payday's out of the table",
		body: `  string alias = 4 [(orm.field) = {disabled: true}];`,
		says: `4 is payday's "alias" (string) and was redeclared with other options at (orm.field), (payday.field):`,
	}, {
		// The name and the type kept, and what a holder is called said to be
		// about nobody: the trail would keep it as a value, where nothing that
		// forgets the person reaches it.
		what: "saying one of payday's is about nobody",
		body: `  string alias = 4 [(payday.field) = {personal: false}];`,
		says: `4 is payday's "alias" (string) and was redeclared with other options at (payday.field).personal:`,
	}, {
		// And the option that is not an option's: every JSON reader of the
		// field reads it under the other name.
		what: "naming one of payday's otherwise in JSON",
		body: `  string alias = 4 [json_name = "handle", (payday.field) = {personal: true}];`,
		says: `4 is payday's "alias" (string) and was redeclared with other options at json_name:`,
	}, {
		// Every option it had, and none of them said: the merge took the
		// overlay's field whole.
		what: "redeclaring one of payday's and saying none of what it says",
		body: `  string alias = 4;`,
		says: `4 is payday's "alias" (string) and was redeclared with other options at (payday.field):`,
	}} {
		t.Run(tt.what+" is refused", func(t *testing.T) {
			// The overlay has already been merged by the time a generator sees
			// it, so what is written here is the merged file: payday's Holder
			// with that number replaced.
			const alias = "  string alias = 4 [(payday.field) = {personal: true}];"
			if !strings.Contains(holder(""), alias) {
				t.Fatalf("the fixture no longer says %q", alias)
			}
			src := tenantOf("payday") + strings.Replace(holder(""), alias, tt.body, 1)

			_, err := readAs(t, "payday", src)
			if err == nil {
				t.Fatal("generated anyway")
			}
			if !strings.Contains(err.Error(), tt.says) {
				t.Fatalf("the refusal does not say %q:\n%s", tt.says, err)
			}
			t.Log(err)
		})
	}

	// The options are the declaration, and the merge keeps payday's value for
	// anything both sides set -- so what an overlay can still do is set what
	// payday left unset. payday's Holder says nothing about tenancy because
	// saying nothing **is** its declaration, which makes that the first thing
	// worth trying.
	for _, tt := range []struct {
		what string
		was  string
		is   string
		says string
	}{{
		what: "saying what payday's tenancy is",
		was:  `option (payday.entity) = {domain: 2, own: OWN_HOLDER};`,
		is:   `option (payday.entity) = {domain: 2, own: OWN_HOLDER, tenanted: {via: "tenant"}};`,
		says: "(payday.entity) tenanted is not payday's",
	}, {
		// The one verb of payday's Holder an overlay may not switch off is
		// one payday calls; see TestAnOverlayMaySwitchAVerbOfPaydaysWithinWhatPaydayNeeds.
		what: "turning off an rpc payday calls",
		was:  `option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};`,
		is:   `option (orm.message) = {rpc: {add: {disabled: true}, get: {}, patch: {}, erase: {}}};`,
		says: "(orm.message) rpc.add.disabled: payday calls this Holder's Add",
	}} {
		t.Run(tt.what+" is refused", func(t *testing.T) {
			if !strings.Contains(holder(""), tt.was) {
				t.Fatalf("the fixture no longer says %q", tt.was)
			}
			src := tenantOf("payday") + strings.Replace(holder(""), tt.was, tt.is, 1)

			_, err := readAs(t, "payday", src)
			if err == nil {
				t.Fatal("generated anyway")
			}
			if !strings.Contains(err.Error(), tt.says) {
				t.Fatalf("the refusal does not say %q:\n%s", tt.says, err)
			}
			t.Log(err)
		})
	}

	t.Run("adding an index is fine", func(t *testing.T) {
		// Unique per tenant, which `unique: true` on the field cannot say: one
		// person in two tenants is two holders with one address.
		const was = `option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};`
		src := tenantOf("payday") + strings.Replace(holder(`  string email = 8;`), was,
			`option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}, indexes: [`+
				`{name: "email", refs: [{name: "email", number: 8}, {name: "tenant", number: 2}], unique: true}]};`, 1)
		if !strings.Contains(src, `name: "email"`) {
			t.Fatalf("the fixture no longer says %q", was)
		}

		if _, err := readAs(t, "payday", src); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("an app's own entity is the app's entirely", func(t *testing.T) {
		// Nothing here is payday's, so nothing is checked against it.
		if _, err := read(t, tenant+entity("Robot", `domain: 7, global: {}`)); err != nil {
			t.Fatal(err)
		}
	})
}

// tenantOf is payday's Tenant in the given package, for a test that has to
// compile one.
func tenantOf(pkg string) string {
	return `
message Tenant {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  string alias = 4 [(orm.field) = {unique: true}, (payday.field) = {personal: false}];
  string name = 5 [(payday.field) = {personal: false}];
  string desc = 6 [(payday.field) = {personal: false}];
  map<string, string> labels = 7 [(payday.field) = {personal: false}];
  google.protobuf.Timestamp date_updated = 13 [(orm.field) = {version: {}}];
  google.protobuf.Timestamp date_created = 15 [(orm.field) = {immutable: true, default: ""}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 1, tenant: {}, own: OWN_TENANT, erase: {hard: {}}};
}`
}

// TestListIsRefusedWhenItWouldBeWrong is the half of a List worth generating:
// the parts that are the same for every entity and that people get wrong.
func TestListIsRefusedWhenItWouldBeWrong(t *testing.T) {
	robot := func(list string) string {
		return tenant + `
message Robot {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {}];
  string alias = 4;
  google.protobuf.Timestamp date_created = 15 [(orm.field) = {immutable: true, default: ""}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 7, tenanted: {via: "tenant"}, list: {` + list + `}, erase: {hard: {}}};
}`
	}

	t.Run("a well-formed list reads", func(t *testing.T) {
		s, err := read(t, robot(`order: [{field: {name: "date_created"}}, {field: {name: "id"}}], max: 100, by: [{name: "ref"}]`))
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range s.Entities {
			if v.GoName() != "Robot" {
				continue
			}
			if v.List == nil || len(v.List.Order) != 2 || v.List.Max != 100 {
				t.Fatalf("list: %+v", v.List)
			}
			if v.List.Size != 50 {
				t.Errorf("size: %d, and nothing said one", v.List.Size)
			}
		}
	})

	// A ref may carry a number as well as a name, and every schema in this
	// repository writes name-only -- so the number half runs nowhere but here.
	list := func(t *testing.T, s *pdgen.Schema) *pdgen.List {
		t.Helper()
		for _, v := range s.Entities {
			if v.GoName() == "Robot" {
				return v.List
			}
		}
		t.Fatal("no Robot")
		return nil
	}

	t.Run("a ref by number alone reads", func(t *testing.T) {
		s, err := read(t, robot(`order: [{field: {number: 15}}, {field: {number: 1}}], max: 100, by: [{number: 4}]`))
		if err != nil {
			t.Fatal(err)
		}
		l := list(t, s)
		if o := l.Order; len(o) != 2 || o[0].Field != "date_created" || o[1].Field != "id" {
			t.Fatalf("order: %+v", o)
		}
		if by := l.By; len(by) != 1 || by[0].Field != "alias" {
			t.Fatalf("by: %+v", by)
		}
	})

	t.Run("a ref whose name and number agree reads", func(t *testing.T) {
		s, err := read(t, robot(`order: [{field: {name: "date_created", number: 15}}, {field: {name: "id", number: 1}}], max: 100`))
		if err != nil {
			t.Fatal(err)
		}
		if o := list(t, s).Order; len(o) != 2 || o[0].Field != "date_created" || o[1].Field != "id" {
			t.Fatalf("order: %+v", o)
		}
	})

	for _, tt := range []struct{ what, list, says string }{{
		what: "an order that does not end in the key",
		list: `order: [{field: {name: "date_created"}}], max: 100`,
		says: "has to end in the key",
	}, {
		what: "no cap on the page",
		list: `order: [{field: {name: "id"}}]`,
		says: "`max` is required",
	}, {
		what: "a cap below what nothing-said gets",
		list: `order: [{field: {name: "id"}}], size: 100, max: 10`,
		says: "more than it may have",
	}, {
		what: "an order on a column that is not there",
		list: `order: [{field: {name: "nope"}}, {field: {name: "id"}}], max: 100`,
		says: `no field "nope"`,
	}, {
		what: "a filter on a column that is not there",
		list: `order: [{field: {name: "id"}}], max: 100, by: [{name: "nope"}]`,
		says: `no field or edge "nope"`,
	}, {
		what: "an edge to read along that is not there",
		list: `order: [{field: {name: "id"}}], max: 100, with: [{name: "nope"}]`,
		says: `no edge "nope"`,
	}, {
		what: "a ref whose name and number disagree",
		list: `order: [{field: {name: "alias", number: 15}}, {field: {name: "id"}}], max: 100`,
		says: `15 is "date_created" and this says "alias"`,
	}, {
		what: "a ref by a number that names nothing",
		list: `order: [{field: {number: 9}}, {field: {name: "id"}}], max: 100`,
		says: "has nothing at 9",
	}, {
		what: "an order a request names that does not end in the key",
		list: `order: [{field: {name: "id"}}], max: 100, orders: [{name: "alias", order: [{field: {name: "alias"}}]}]`,
		says: "has to end in the key",
	}, {
		what: "an order a request names on a column that is not there",
		list: `order: [{field: {name: "id"}}], max: 100, orders: [{name: "nope", order: [{field: {name: "nope"}}, {field: {name: "id"}}]}]`,
		says: `no field "nope"`,
	}, {
		what: "an order named as a request cannot say it",
		list: `order: [{field: {name: "id"}}], max: 100, orders: [{name: "ByAlias", order: [{field: {name: "alias"}}, {field: {name: "id"}}]}]`,
		says: "not a name a request can say",
	}, {
		what: "an order named as the one a request gets by naming none",
		list: `order: [{field: {name: "id"}}], max: 100, orders: [{name: "unspecified", order: [{field: {name: "alias"}}, {field: {name: "id"}}]}]`,
		says: "names no order",
	}, {
		what: "two orders of one name",
		list: `order: [{field: {name: "id"}}], max: 100, orders: [{name: "alias", order: [{field: {name: "alias"}}, {field: {name: "id"}}]}, {name: "alias", order: [{field: {name: "alias"}, desc: true}, {field: {name: "id"}}]}]`,
		says: `two orders are called "alias"`,
	}, {
		what: "an order a request names that says no columns",
		list: `order: [{field: {name: "date_created"}}, {field: {name: "id"}}], max: 100, orders: [{name: "nothing"}]`,
		says: "says no columns",
	}} {
		t.Run(tt.what+" is refused", func(t *testing.T) {
			_, err := read(t, robot(tt.list))
			if err == nil {
				t.Fatal("generated anyway")
			}
			if !strings.Contains(err.Error(), tt.says) {
				t.Fatalf("the refusal does not say %q:\n%s", tt.says, err)
			}
			t.Log(err)
		})
	}

	t.Run("the orders a request may name read, in the order they were declared", func(t *testing.T) {
		s, err := read(t, robot(`order: [{field: {name: "date_created"}}, {field: {name: "id"}}], max: 100, `+
			`orders: [{name: "alias", order: [{field: {name: "alias"}}, {field: {name: "id"}}]}, `+
			`{name: "alias_desc", order: [{field: {name: "alias"}, desc: true}, {field: {name: "id"}}]}]`))
		if err != nil {
			t.Fatal(err)
		}
		os := list(t, s).Orders
		if len(os) != 2 || os[0].Name != "alias" || os[1].Name != "alias_desc" {
			t.Fatalf("orders: %+v", os)
		}
		if o := os[1].Order; len(o) != 2 || o[0].Field != "alias" || !o[0].Desc || o[1].Field != "id" || o[1].Desc {
			t.Fatalf("alias_desc: %+v", o)
		}
	})

	t.Run("an order no index covers is a warning and not a refusal", func(t *testing.T) {
		// A warning because a small table is a real thing: a hundred rows of
		// configuration do not need an index, and refusing to generate for
		// them would be insisting on a cost nobody is paying.
		s, err := read(t, robot(`order: [{field: {name: "date_created"}}, {field: {name: "id"}}], max: 100`))
		if err != nil {
			t.Fatal(err)
		}

		ws := pdgen.Warnings(s)
		if len(ws) != 1 {
			t.Fatalf("warnings: %v", ws)
		}
		// The tenant first: every read of a Robot is narrowed to one.
		if !strings.Contains(ws[0], "no index begins with (tenant, date_created, id)") {
			t.Errorf("the warning does not say what is missing:\n%s", ws[0])
		}
		// And it says what to write, since a warning somebody has to go and
		// research is a warning somebody ignores.
		if !strings.Contains(ws[0], "indexes:") {
			t.Errorf("the warning does not say what to write:\n%s", ws[0])
		}
		t.Log(ws[0])
	})

	t.Run("and is silent once the index is there", func(t *testing.T) {
		s, err := read(t, tenant+`
message Robot {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {}];
  google.protobuf.Timestamp date_created = 15 [(orm.field) = {immutable: true, default: ""}];
  option (orm.message) = {
    rpc: {add: {}, get: {}, patch: {}, erase: {}}
    indexes: [{name: "page", refs: [{name: "tenant", number: 2}, {name: "date_created", number: 15}, {name: "id", number: 1}]}]
  };
  option (payday.entity) = {
    domain: 7
    tenanted: {via: "tenant"}
    list: {order: [{field: {name: "date_created"}}, {field: {name: "id"}}], max: 100}
    erase: {hard: {}}
  };
}`)
		if err != nil {
			t.Fatal(err)
		}
		if ws := pdgen.Warnings(s); len(ws) != 0 {
			t.Fatalf("warnings: %v", ws)
		}
	})

	// lesomnus/rove#122: an index that begins with the order serves the tenant
	// that owns most of the rows, and makes every other one read past them.
	t.Run("an index of a tenanted entity that begins with the order is not its index", func(t *testing.T) {
		s, err := read(t, tenant+`
message Robot {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {}];
  google.protobuf.Timestamp date_created = 15 [(orm.field) = {immutable: true, default: ""}];
  option (orm.message) = {
    rpc: {add: {}, get: {}, patch: {}, erase: {}}
    indexes: [{name: "page", refs: [{name: "date_created", number: 15}, {name: "id", number: 1}]}]
  };
  option (payday.entity) = {
    domain: 7
    tenanted: {via: "tenant"}
    list: {order: [{field: {name: "date_created"}}, {field: {name: "id"}}], max: 100}
    erase: {hard: {}}
  };
}`)
		if err != nil {
			t.Fatal(err)
		}
		ws := pdgen.Warnings(s)
		if len(ws) != 1 || !strings.Contains(ws[0], "(tenant, date_created, id)") || !strings.Contains(ws[0], "narrowed by tenant") {
			t.Fatalf("warnings: %v", ws)
		}
	})

	t.Run("and one of an entity nothing walls is", func(t *testing.T) {
		s, err := read(t, tenant+`
message Robot {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  google.protobuf.Timestamp date_created = 15 [(orm.field) = {immutable: true, default: ""}];
  option (orm.message) = {
    rpc: {add: {}, get: {}, patch: {}, erase: {}}
    indexes: [{name: "page", refs: [{name: "date_created", number: 15}, {name: "id", number: 1}]}]
  };
  option (payday.entity) = {
    domain: 7
    global: {}
    list: {order: [{field: {name: "date_created"}}, {field: {name: "id"}}], max: 100}
    erase: {hard: {}}
  };
}`)
		if err != nil {
			t.Fatal(err)
		}
		if ws := pdgen.Warnings(s); len(ws) != 0 {
			t.Fatalf("warnings: %v", ws)
		}
	})

	t.Run("every order a request may name is asked about", func(t *testing.T) {
		s, err := read(t, tenant+`
message Robot {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {}];
  string alias = 4;
  google.protobuf.Timestamp date_created = 15 [(orm.field) = {immutable: true, default: ""}];
  option (orm.message) = {
    rpc: {add: {}, get: {}, patch: {}, erase: {}}
    indexes: [{name: "page", refs: [{name: "tenant", number: 2}, {name: "date_created", number: 15}, {name: "id", number: 1}]}]
  };
  option (payday.entity) = {
    domain: 7
    tenanted: {via: "tenant"}
    list: {
      order: [{field: {name: "date_created"}}, {field: {name: "id"}}]
      orders: [{name: "alias", order: [{field: {name: "alias"}}, {field: {name: "id"}}]}]
      max: 100
    }
    erase: {hard: {}}
  };
}`)
		if err != nil {
			t.Fatal(err)
		}
		ws := pdgen.Warnings(s)
		if len(ws) != 1 || !strings.Contains(ws[0], `order "alias"`) || !strings.Contains(ws[0], "(tenant, alias, id)") {
			t.Fatalf("warnings: %v", ws)
		}
	})
}

// TestAWatchWithoutAVersionIsRefused is the one refusal that is about what
// happens on the **client**.
//
// A watch sends state rather than deltas, so a subscriber keeps what it was
// last told about a row and replaces it. Two answers about one row arrive out
// of order often enough to be ordinary -- a snapshot racing an event, a
// reconnection, an outbox draining late -- and without a version the
// replacement is unconditional: a stale answer overwrites a fresh one, and
// nothing anywhere fails.
//
// It is refused at generation because it cannot be worked around later. Nothing
// outside the row says which of two copies of it is newer.
func TestAWatchWithoutAVersionIsRefused(t *testing.T) {
	_, err := read(t, `
		message Tenant {
			bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
			string alias = 4 [(orm.field) = {unique: true}];
			option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
			option (payday.entity) = {domain: 1, tenant: {}, erase: {hard: {}}};
		}
		message Robot {
			bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
			Tenant tenant = 2 [(orm.edge) = {immutable: true}];
			string alias = 4;
			google.protobuf.Timestamp date_created = 15 [(orm.field) = {immutable: true, default: ""}];
			option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
			option (payday.entity) = {
				domain: 7
				tenanted: {via: "tenant"}
				list: {order: [{field: {name: "date_created"}}, {field: {name: "id"}}], by: [{name: "ref"}], size: 20, max: 100}
				watch: {}
			};
		}
	`)
	if err == nil {
		t.Fatal("a watch with nothing to order two answers by was generated")
	}
	if !strings.Contains(err.Error(), "watch: needs a version field") {
		t.Fatalf("the refusal does not say why: %s", err)
	}

	// And it says what to write, at a number that is free.
	if !strings.Contains(err.Error(), "date_updated = 13 [(orm.field) = {version: {}}]") {
		t.Fatalf("the refusal does not say what to write: %s", err)
	}
}

// TestAListWithoutAWatchNeedsNoVersion, because a list is answered once: there
// are no two answers to put in order.
func TestAListWithoutAWatchNeedsNoVersion(t *testing.T) {
	_, err := read(t, `
		message Tenant {
			bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
			string alias = 4 [(orm.field) = {unique: true}];
			option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
			option (payday.entity) = {domain: 1, tenant: {}, erase: {hard: {}}};
		}
		message Robot {
			bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
			Tenant tenant = 2 [(orm.edge) = {immutable: true}];
			string alias = 4;
			google.protobuf.Timestamp date_created = 15 [(orm.field) = {immutable: true, default: ""}];
			option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
			option (payday.entity) = {
				domain: 7
				tenanted: {via: "tenant"}
				list: {order: [{field: {name: "date_created"}}, {field: {name: "id"}}], size: 20, max: 100}
				erase: {hard: {}}
			};
		}
	`)
	if err != nil {
		t.Fatalf("a list needs no version and was refused: %s", err)
	}
}

// TestAWatchWithNothingToNameARowByIsRefused is the other half of what a watch
// needs, and it was found by scaffolding one.
//
// `pd entity add --watch` wrote an entity whose list declared no filters, and
// what came out was a generated stream referring to a field the filter message
// does not have -- a compile error in the app, in generated code somebody then
// has to read. A watch says which rows it is about, so a filter that cannot
// name one by reference gives it nothing to say.
//
// It is refused rather than added silently: `by:` is the list of things a
// caller may filter on, and quietly putting one more in it is the generator
// deciding what an API offers.
func TestAWatchWithNothingToNameARowByIsRefused(t *testing.T) {
	_, err := read(t, `
		message Tenant {
			bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
			string alias = 4 [(orm.field) = {unique: true}];
			option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
			option (payday.entity) = {domain: 1, tenant: {}, erase: {hard: {}}};
		}
		message Robot {
			bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
			Tenant tenant = 2 [(orm.edge) = {immutable: true}];
			string alias = 4;
			google.protobuf.Timestamp date_updated = 13 [(orm.field) = {version: {}}];
			google.protobuf.Timestamp date_created = 15 [(orm.field) = {immutable: true, default: ""}];
			option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
			option (payday.entity) = {
				domain: 7
				tenanted: {via: "tenant"}
				list: {order: [{field: {name: "date_created"}}, {field: {name: "id"}}], by: [{name: "alias"}], size: 20, max: 100}
				watch: {}
			};
		}
	`)
	if err == nil {
		t.Fatal("a watch with no way to name a row was generated")
	}
	if !strings.Contains(err.Error(), "needs `ref` among the list's `by:`") {
		t.Fatalf("the refusal does not say why: %s", err)
	}

	// And the suggestion keeps what the schema already had rather than
	// replacing it.
	if !strings.Contains(err.Error(), `list: {by: [{name: "ref"}, {name: "alias"}]}`) {
		t.Fatalf("the refusal throws away the filters that were declared: %s", err)
	}
}

// TestAHeaderFieldOfTheWrongKindIsRefused is the check that makes a reflective
// read safe.
//
// `payday/header` matches on the name and then on the kind, so a `name` that is
// an int is a field that **silently reads as absent**: a page falls back to the
// alias, or to the identifier, and nothing anywhere says why. That is the class
// worth refusing, and it is the only thing about the header that is.
func TestAHeaderFieldOfTheWrongKindIsRefused(t *testing.T) {
	_, err := read(t, `
		message Tenant {
			bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
			string alias = 4 [(orm.field) = {unique: true}];
			int64 name = 5;
			option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
			option (payday.entity) = {domain: 1, tenant: {}, erase: {hard: {}}};
		}
	`)
	if err == nil {
		t.Fatal("a name nothing generic can read was generated")
	}
	if !strings.Contains(err.Error(), "expects a TYPE_STRING") {
		t.Fatalf("the refusal does not say what is expected: %s", err)
	}
	if !strings.Contains(err.Error(), "Call it something else if it is not that") {
		t.Fatalf("the refusal does not say the way out: %s", err)
	}
}

// Header fields are optional; their slots stay empty when omitted.
func TestAnEntityWithNoHeaderIsFine(t *testing.T) {
	_, err := read(t, `
		message Tenant {
			bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
			string alias = 4 [(orm.field) = {unique: true}];
			option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
			option (payday.entity) = {domain: 1, tenant: {}, erase: {hard: {}}};
		}
		message Trail {
			bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
			bytes tenant_id = 2 [(orm.field) = {type: TYPE_UUID}];
			string action = 8;
			bytes object_id = 9 [(orm.field) = {type: TYPE_UUID}];
			option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
			option (payday.entity) = {domain: 8, tenanted: {field: "tenant_id"}, erase: {hard: {}}};
		}
	`)
	if err != nil {
		t.Fatalf("an entity without header fields was refused: %s", err)
	}
}

// TestAHeaderFieldSomewhereElseIsRefused, because the numbers **are** the rule.
//
// 1 is the key, 2 is the tenant, 4..7 are the alias, the name, the description
// and the labels. An entity that does not want one of them leaves the number
// empty -- which is what gives one it wants later its place.
func TestAHeaderFieldSomewhereElseIsRefused(t *testing.T) {
	_, err := read(t, `
		message Tenant {
			bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
			string alias = 4 [(orm.field) = {unique: true}];
			string name = 9;
			option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
			option (payday.entity) = {domain: 1, tenant: {}, erase: {hard: {}}};
		}
	`)
	if err == nil {
		t.Fatal("a header field somewhere else was generated")
	}
	if !strings.Contains(err.Error(), "the header is at 5 in every entity payday ships") {
		t.Fatalf("the refusal does not say the rule: %s", err)
	}
}

// TestAnEntityNobodyNamesIsOrdinary.
//
// A resource with no name a person writes -- a measurement, a sample, a row of
// a log -- simply does not declare the field. There is no switch to turn off:
// `alias` is found by name, so an entity without one gets no naming, no folding
// and no slug, and still gets the wall.
func TestAnEntityNobodyNamesIsOrdinary(t *testing.T) {
	s, err := read(t, `
		message Tenant {
			bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
			string alias = 4 [(orm.field) = {unique: true}];
			option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
			option (payday.entity) = {domain: 1, tenant: {}, erase: {hard: {}}};
		}
		message Reading {
			bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
			Tenant tenant = 2 [(orm.edge) = {immutable: true}];
			double celsius = 8;
			option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
			option (payday.entity) = {domain: 7, tenanted: {via: "tenant"}, erase: {hard: {}}};
		}
	`)
	if err != nil {
		t.Fatalf("an entity with no alias was refused: %s", err)
	}

	for _, v := range s.Entities {
		if v.GoName() == "Reading" && v.Alias {
			t.Fatal("an entity with no alias was given naming anyway")
		}
	}
}

// TestSayingNothingIsBehindTheWall is the default, and the reason it is this one
// rather than the other.
//
// Getting tenancy wrong fails in two directions and they are not alike: assuming
// a wall hides every row, and assuming none shows every row to everybody. The
// first is noticed within minutes because the screen is empty; the second is
// noticed by whoever it happens to. So the safe thing to assume is the loud one.
//
// And it cannot be wrong quietly. An entity with a `tenant` edge to the tenant
// gets the right predicate; one whose edge goes elsewhere is refused; one with no
// such edge is refused. Never a wall that narrows to the wrong rows.
//
// What it buys is the shape a rule should have: the **dangerous** case is the one
// written down. `global: {}` can be searched for; the ordinary case says nothing.
func TestSayingNothingIsBehindTheWall(t *testing.T) {
	s, err := read(t, tenant+entity("Robot", `domain: 7`, `Tenant tenant = 2 [(orm.edge) = {}];`))
	if err != nil {
		t.Fatalf("an entity with a tenant edge and no declaration was refused: %s", err)
	}

	for _, v := range s.Entities {
		if v.GoName() != "Robot" {
			continue
		}
		if v.IsGlobal || v.IsTenant {
			t.Fatal("saying nothing was read as not being behind the wall")
		}
		if len(v.Via) != 1 || v.Via[0] != "tenant" {
			t.Fatalf("the assumed path is %v and should be [tenant]", v.Via)
		}
	}
}

// TestSayingNothingWithNoTenantEdgeSaysItWasAssumed.
//
// A refusal about a path nobody wrote reads as nonsense unless it says the path
// was assumed, and says which of the two things to write instead.
func TestSayingNothingWithNoTenantEdgeSaysItWasAssumed(t *testing.T) {
	_, err := read(t, tenant+entity("Robot", `domain: 7`))
	if err == nil {
		t.Fatal("an entity with nothing to be behind the wall of was generated")
	}
	for _, want := range []string{
		"Nothing here declared tenancy",
		"fails loudly rather than the one that leaks",
		"global: {}",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal does not say %q:\n%s", want, err)
		}
	}
}

// TestNotBehindTheWallIsStillSaidOutLoud, which is the half that does not get a
// default and never will.
func TestNotBehindTheWallIsStillSaidOutLoud(t *testing.T) {
	s, err := read(t, tenant+entity("Fleet", `domain: 9, global: {}`))
	if err != nil {
		t.Fatalf("a global entity was refused: %s", err)
	}

	for _, v := range s.Entities {
		if v.GoName() == "Fleet" && !v.IsGlobal {
			t.Fatal("global: {} was not read as being outside the wall")
		}
	}
}

// TestTheSecondAxisIsFieldThree.
//
// Field 3 is the app's, and the number is the whole declaration -- there is no
// option to write. What payday fixes is the shape, because a slot whose shape
// is not fixed is one nothing generic can be taught to read, and then it may as
// well have been 8.
func TestTheSecondAxisIsFieldThree(t *testing.T) {
	app := func(vs ...string) string {
		return tenant + `
message Site {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {}];
  string alias = 4;
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 8, tenanted: {via: "tenant"}, erase: {hard: {}}};
}
` + strings.Join(vs, "\n")
	}

	asset := func(at string) string {
		return `
message Asset {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {}];
  ` + at + `
  string alias = 4;
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 9, tenanted: {via: "tenant"}, erase: {hard: {}}};
}`
	}

	t.Run("an edge at 3 is the set, and payday does not name it", func(t *testing.T) {
		s, err := read(t, app(asset(`Site site = 3 [(orm.edge) = {}];`)))
		if err != nil {
			t.Fatal(err)
		}
		if s.Set == nil {
			t.Fatal("nothing was read as the set")
		}
		if got := string(s.Set.FullName()); got != "test.Site" {
			t.Fatalf("the set is %s", got)
		}
		if !s.Set.IsSet {
			t.Fatal("the set does not know it is one")
		}

		for _, v := range s.Entities {
			if v.GoName() == "Asset" && v.Set != "site" {
				t.Fatalf("Asset's set edge is %q", v.Set)
			}
			if v.GoName() == "Tenant" && v.Set != "" {
				t.Fatal("the tenant was read as being in a set")
			}
		}
	})

	t.Run("an app that declares none has none", func(t *testing.T) {
		s, err := read(t, app(asset(``)))
		if err != nil {
			t.Fatal(err)
		}
		if s.Set != nil {
			t.Fatalf("a set was invented: %s", s.Set.FullName())
		}
	})

	for _, tc := range []struct {
		what string
		at   string
		says string
	}{
		{
			// The one that compiles and means nothing. A predicate cannot be
			// built from it, and the day something generic asks "what set is
			// this row in" it reads a name as a set.
			"a scalar at 3", `string region = 3;`, "an edge to it",
		},
		{
			"a list at 3", `repeated Site site = 3 [(orm.edge) = {}];`, "is one set",
		},
	} {
		t.Run(tc.what+" is refused", func(t *testing.T) {
			_, err := read(t, app(asset(tc.at)))
			if err == nil {
				t.Fatal("it was taken")
			}
			if !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("said: %s", err)
			}
		})
	}

	t.Run("two entities meaning two different sets is refused", func(t *testing.T) {
		second := `
message Cell {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {}];
  string alias = 4;
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 10, tenanted: {via: "tenant"}, erase: {hard: {}}};
}
message Reading {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {}];
  Cell cell = 3 [(orm.edge) = {}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 11, tenanted: {via: "tenant"}, erase: {hard: {}}};
}`
		_, err := read(t, app(asset(`Site site = 3 [(orm.edge) = {}];`), second))
		if err == nil {
			t.Fatal("two axes wearing one number were taken")
		}
		if !strings.Contains(err.Error(), "field 3 is one axis") {
			t.Fatalf("said: %s", err)
		}
	})

	t.Run("a set inside a set is refused", func(t *testing.T) {
		// The hierarchy the slot exists to avoid: put Area above Site and next
		// there is a Region above Area. That is what labels are for.
		src := tenant + `
message Area {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 8, tenanted: {via: "tenant"}, erase: {hard: {}}};
}
message Site {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {}];
  Area area = 3 [(orm.edge) = {}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 9, tenanted: {via: "tenant"}, erase: {hard: {}}};
}
message Asset {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {}];
  Site site = 3 [(orm.edge) = {}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 10, tenanted: {via: "tenant"}, erase: {hard: {}}};
}`
		_, err := read(t, src)
		if err == nil {
			t.Fatal("a hierarchy was taken")
		}
		if !strings.Contains(err.Error(), "field 3 is one axis") &&
			!strings.Contains(err.Error(), "a set inside a set") {
			t.Fatalf("said: %s", err)
		}
	})

	t.Run("a set outside the wall is refused", func(t *testing.T) {
		// Two tenants can name it, and then narrowing to it crosses the wall
		// with nothing failing.
		src := tenant + `
message Site {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 8, global: {}, erase: {hard: {}}};
}
message Asset {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {}];
  Site site = 3 [(orm.edge) = {}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 9, tenanted: {via: "tenant"}, erase: {hard: {}}};
}`
		_, err := read(t, src)
		if err == nil {
			t.Fatal("a set outside the wall was taken")
		}
		if !strings.Contains(err.Error(), "crosses the wall") {
			t.Fatalf("said: %s", err)
		}
	})
}

// TestSeveralTenantColumnsAreOr.
//
// The one construct here that makes a row *more* visible, and it exists for the
// trail: a write has a tenant whose row changed and a tenant whose actor made
// it, and both are parties to the record. Neither should have to hold a scope
// wide enough to see the other in order to read what happened.
func TestSeveralTenantColumnsAreOr(t *testing.T) {
	s, err := read(t, tenant+`
message Note {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  bytes about_id = 8 [(orm.field) = {type: TYPE_UUID}];
  bytes by_id = 9 [(orm.field) = {type: TYPE_UUID}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {
    domain: 7
    tenanted: {field: "about_id", field: "by_id"}
  , erase: {hard: {}}};
}`)
	if err != nil {
		t.Fatal(err)
	}

	for _, v := range s.Entities {
		if v.GoName() != "Note" {
			continue
		}
		if len(v.Columns) != 2 || v.Columns[0] != "about_id" || v.Columns[1] != "by_id" {
			t.Fatalf("columns: %q", v.Columns)
		}
	}

	t.Run("and a column that is not there is still refused", func(t *testing.T) {
		_, err := read(t, tenant+`
message Note {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  bytes about_id = 8 [(orm.field) = {type: TYPE_UUID}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {
    domain: 7
    tenanted: {field: "about_id", field: "nowhere"}
  , erase: {hard: {}}};
}`)
		if err == nil {
			t.Fatal("a column nothing declares was taken")
		}
		if !strings.Contains(err.Error(), "nowhere") {
			t.Fatalf("said: %s", err)
		}
	})
}

// TestAnEntityNoServerWritesSaysHowItsWritesReachTheTrail (payday#108).
//
// A check of the rows reads every kind but one kept off the trail, so a kind
// the app writes by hand is, row by row, a row nothing on the trail is about --
// unless its writes are recorded. Which of the two it is, is a decision, and a
// decision left unsaid is found by the first check rather than by the
// generator. So the generator asks.
func TestAnEntityNoServerWritesSaysHowItsWritesReachTheTrail(t *testing.T) {
	lock := func(rpc, trail string) string {
		return tenant + `
message Lock {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {}];
  option (orm.message) = {` + rpc + `};
  option (payday.entity) = {domain: 7, tenanted: {via: "tenant"}, erase: {hard: {}}` + trail + `};
}`
	}
	checked := func(t *testing.T, s *pdgen.Schema) bool {
		t.Helper()
		for _, v := range s.Entities {
			if v.GoName() == "Lock" {
				return v.Checked()
			}
		}
		t.Fatal("no Lock")
		return false
	}

	t.Run("one a server writes says nothing, and is checked", func(t *testing.T) {
		s, err := read(t, lock(`rpc: {add: {}, get: {}, patch: {}, erase: {}}`, ``))
		if err != nil {
			t.Fatal(err)
		}
		if !checked(t, s) {
			t.Fatal("a kind a server writes was left out of the check")
		}
	})

	t.Run("one no server writes and nothing said is refused", func(t *testing.T) {
		_, err := read(t, lock(``, ``))
		if err == nil {
			t.Fatal("a kind written by hand arrived without anybody deciding whether it is checked")
		}
		for _, want := range []string{"no server writes it", "trail: {recorded: {}}", "trail: {off: {why:"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("wanted %q; said: %s", want, err)
			}
		}
	})

	t.Run("recorded is checked", func(t *testing.T) {
		s, err := read(t, lock(``, `, trail: {recorded: {}}`))
		if err != nil {
			t.Fatal(err)
		}
		if !checked(t, s) {
			t.Fatal("a kind whose writes are recorded was left out of the check")
		}
	})

	t.Run("off is not, and says why", func(t *testing.T) {
		s, err := read(t, lock(``, `, trail: {off: {why: "a lock, and its version"}}`))
		if err != nil {
			t.Fatal(err)
		}
		if checked(t, s) {
			t.Fatal("a kind kept off the trail is checked")
		}

		_, err = read(t, lock(``, `, trail: {off: {}}`))
		if err == nil || !strings.Contains(err.Error(), "why") {
			t.Fatalf("a kind was kept off the check with no reason: %v", err)
		}
	})

	t.Run("and neither, or either on one a server writes, is refused", func(t *testing.T) {
		_, err := read(t, lock(``, `, trail: {}`))
		if err == nil || !strings.Contains(err.Error(), "neither") {
			t.Fatalf("a trail that says nothing was taken: %v", err)
		}

		for _, v := range []string{`, trail: {recorded: {}}`, `, trail: {off: {why: "x"}}`} {
			_, err := read(t, lock(`rpc: {add: {}, get: {}, patch: {}, erase: {}}`, v))
			if err == nil || !strings.Contains(err.Error(), "a server writes it") {
				t.Fatalf("%s: a kind a server writes was given a second answer: %v", v, err)
			}
		}
	})
}

// TestAnEntityHasToSayWhatEraseDoes.
//
// The two failures are not alike, which is why this is a refusal rather than a
// default. Assuming soft wrongly leaves rows somebody meant to be gone, and
// that is noticed by looking at them; assuming hard wrongly destroys them, and
// that is noticed by somebody asking for one back.
//
// payday cannot default it either way, because saying it softly means carrying
// a field and payday does not add fields to an app's schema. So the only thing
// left is to refuse and say what to write.
func TestAnEntityHasToSayWhatEraseDoes(t *testing.T) {
	robot := func(field, opt string) string {
		return tenant + `
message Robot {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {}];
  ` + field + `
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 7, tenanted: {via: "tenant"}` + opt + `};
}`
	}

	const erased = `google.protobuf.Timestamp date_erased = 14 [(orm.field) = {erased: {}}];`

	t.Run("a field marked erased is soft, and says nothing else", func(t *testing.T) {
		s, err := read(t, robot(erased, ``))
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range s.Entities {
			if v.GoName() == "Robot" && v.IsHard {
				t.Fatal("an entity with an erased field was read as hard")
			}
		}
	})

	t.Run("no field and no word is refused", func(t *testing.T) {
		_, err := read(t, robot(``, ``))
		if err == nil {
			t.Fatal("an entity that destroys rows without saying so was taken")
		}
		if !strings.Contains(err.Error(), "erase") || !strings.Contains(err.Error(), "date_erased") {
			t.Fatalf("said: %s", err)
		}
	})
	// The refusal is a line to paste, so the number in it has to be one the
	// entity can still spend. 14 taken and 16..18 after it is not an exotic
	// schema -- 16 is where an app's own fields start -- and a number the
	// message names that the schema already uses is a message worth less than
	// none: it reads as an answer and does not compile.
	t.Run("and the number it names is free", func(t *testing.T) {
		for _, tc := range []struct {
			what  string
			spent string
			want  string
		}{
			{"14, where payday's own put it", ``, "date_erased = 14 ["},
			{"14 spent, so past payday's 13..15", `string a = 14;`, "date_erased = 16 ["},
			{"and past whatever the app took there", `string a = 14; string b = 16; string c = 17; string d = 18;`, "date_erased = 19 ["},
		} {
			t.Run(tc.what, func(t *testing.T) {
				_, err := read(t, robot(tc.spent, ``))
				if err == nil {
					t.Fatal("an entity that destroys rows without saying so was taken")
				}
				if !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("wanted %q; said: %s", tc.want, err)
				}
			})
		}
	})

	t.Run("no field and the word is hard", func(t *testing.T) {
		s, err := read(t, robot(``, `, erase: {hard: {}}`))
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range s.Entities {
			if v.GoName() == "Robot" && !v.IsHard {
				t.Fatal("it was not read as hard")
			}
		}
	})

	t.Run("both is refused, because they are two different answers", func(t *testing.T) {
		// The field is what makes an Erase a stamp, so the row would be softly
		// erased while the schema says it is destroyed.
		_, err := read(t, robot(erased, `, erase: {hard: {}}`))
		if err == nil {
			t.Fatal("a contradiction was taken")
		}
		if !strings.Contains(err.Error(), "two different answers") {
			t.Fatalf("said: %s", err)
		}
	})
}

// A field that has presence in the API and nowhere to keep it.
//
// A message field with no `nullable`, no `default` and no marker generates a
// NOT NULL column while the API beside it still has `Has…`, because a message
// field has presence in proto whatever the column does. So a caller asks
// whether a value is set, is told yes, and reads a zero somebody wrote because
// the column would not take null -- a row saying a thing happened at the
// beginning of the epoch.
//
// The first version of this test asserted nothing. Its schemas were malformed,
// so `Read` found no entities and returned without checking any, and four
// subtests passed by never reaching the code they were about. What caught it
// was that the one expected to fail did not.
func TestAFieldThatLiesAboutPresence(t *testing.T) {
	// The entity a subtest is about, built the way every other test here builds
	// one -- so that a mistake in the schema is a mistake in the schema rather
	// than a test that quietly checks nothing.
	of := func(t *testing.T, field string) error {
		t.Helper()

		_, err := read(t, tenant+entity("Thing", `domain: 9, global: {}`, field))

		return err
	}

	// The whole point: this is the only shape refused.
	t.Run("refused", func(t *testing.T) {
		err := of(t, `google.protobuf.Timestamp date_seen = 8;`)
		if err == nil {
			t.Fatal("a field that lies about presence was accepted")
		}
		for _, want := range []string{"date_seen", "presence"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("the refusal does not say %q: %v", want, err)
			}
		}
	})

	// Both fixes are the schema's to choose and they mean different things, so
	// the generator names them rather than picking one.
	for _, tt := range []struct {
		what string
		decl string
	}{
		{"nullable", `[(orm.field) = {nullable: true}]`},
		{"a default", `[(orm.field) = {default: ""}]`},
	} {
		t.Run("said with "+tt.what, func(t *testing.T) {
			if err := of(t, `google.protobuf.Timestamp date_seen = 8 `+tt.decl+`;`); err != nil {
				t.Fatalf("saying %s was not enough: %v", tt.what, err)
			}
		})
	}

	// The stamps payday writes itself are exempt, and the rule is stated as
	// their declarations rather than their names -- an app whose version field
	// is called something else is not caught by a rule about spelling.
	t.Run("a version is not a claim about a caller", func(t *testing.T) {
		if err := of(t, `google.protobuf.Timestamp changed_at = 8 [(orm.field) = {version: {}}];`); err != nil {
			t.Fatalf("a server stamp was read as a claim: %v", err)
		}
	})

	// Written out rather than through the helper, because an erased marker and
	// the helper's `erase: {hard: {}}` are two different answers about the same
	// thing and the schema is refused for saying both.
	t.Run("an erased marker is not a claim about a caller", func(t *testing.T) {
		_, err := read(t, tenant+`
message Thing {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  string alias = 4;
  google.protobuf.Timestamp gone_at = 8 [(orm.field) = {erased: {}}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 9, global: {}};
}`)
		if err != nil {
			t.Fatalf("a server stamp was read as a claim: %v", err)
		}
	})

	// A map has no presence either, and its descriptor says `MessageKind`
	// because its entries are a synthetic message. That is what this check
	// caught the first time it was run against apptest.
	t.Run("a map is not a message field", func(t *testing.T) {
		if err := of(t, `map<string, string> labels = 8;`); err != nil {
			t.Fatalf("a map was read as a message field: %v", err)
		}
	})

	// And an edge is a message field too. Its presence is the foreign key being
	// there rather than a claim about what somebody sent -- which is why this
	// walks `Fields()` and not `Props()`.
	t.Run("an edge is not a field", func(t *testing.T) {
		_, err := read(t, tenant+entity("Thing", `domain: 9, tenanted: {via: "tenant"}`,
			`Tenant tenant = 2 [(orm.edge) = {}];`))
		if err != nil {
			t.Fatalf("an edge was read as a field: %v", err)
		}
	})
}

// A filter may be about an edge, which is a column.
//
// "Everyone in this tenant", "every team in this site" -- the common filters,
// and each is `WHERE <fk>_id = ?` against an index rather than a join. That it
// was refused made those a hand-written RPC apiece, for what a WHERE clause
// does.
//
// What the filter carries is the target's **ref**, so a caller names it the way
// they name it everywhere else: by identifier, or by the alias they typed.
func TestAFilterMayBeAboutAnEdge(t *testing.T) {
	s, err := read(t, tenant+entity("Robot", `domain: 7, tenanted: {via: "tenant"}, list: {order: [{field: {name: "id"}}], max: 100, by: [{name: "ref"}, {name: "tenant"}]}`,
		`Tenant tenant = 2 [(orm.edge) = {}];`))
	if err != nil {
		t.Fatalf("an edge was refused: %v", err)
	}

	var by []pdgen.By
	for _, v := range s.Entities {
		if v.GoName() == "Robot" {
			by = v.List.By
		}
	}

	if len(by) != 2 {
		t.Fatalf("by: %d of them", len(by))
	}
	if !by[0].Ref {
		t.Fatal("the first is not the ref")
	}
	// The **full** name, because an app may hold entities in more than one
	// package and a filter naming the short one would not resolve from the
	// file it is written into.
	if by[1].Edge != "tenant" || by[1].Target != "test.Tenant" {
		t.Fatalf("the second is %+v", by[1])
	}
}

// TestAOneToManyEdgeIsRefused, because there is no column on this row to
// compare -- which is a join, and a join wants a reason beside the code that
// acts on it.
func TestAOneToManyEdgeIsRefused(t *testing.T) {
	_, err := read(t, tenant+
		entity("Robot", `domain: 7, tenanted: {via: "tenant"}, list: {order: [{field: {name: "id"}}], max: 100, by: [{name: "parts"}]}`,
			`Tenant tenant = 2 [(orm.edge) = {}];`,
			`repeated Part parts = 8 [(orm.edge) = {}];`)+
		entity("Part", `domain: 8, global: {}`))
	if err == nil {
		t.Fatal("a one-to-many edge was accepted as a filter")
	}
	if !strings.Contains(err.Error(), "join") {
		t.Fatalf("the refusal does not say why: %v", err)
	}
}

// A stamp is the tenant of a `via`, kept on the row, written by the server.
//
// The rules are what make it safe to read, so the refusals are the test. A
// stamp nobody could keep true is worse than the subquery it replaces: the wall
// reads the column.
func TestTenantedStamp(t *testing.T) {
	const holder = `
message Holder {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 2, tenanted: {via: "tenant"}, erase: {hard: {}}};
}
`

	// Holder whose edge to the tenant can be repointed.
	const mutable = `
message Holder {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 2, tenanted: {via: "tenant"}, erase: {hard: {}}};
}
`

	// An index the stamp leads, which every stamp needs -- see the subtest
	// below for what happens without one.
	const indexed = `
    indexes: [{name: "wall", refs: [{name: "tenant_id", number: 8}]}]`

	identity := func(opts string) string {
		return entityWith("Identity", opts, indexed,
			`Holder holder = 2 [(orm.edge) = {immutable: true}];`,
			`bytes tenant_id = 8 [(orm.field) = {type: TYPE_UUID}];`)
	}

	t.Run("is read off the option", func(t *testing.T) {
		s, err := read(t, tenant+holder+identity(
			`domain: 8, tenanted: {via: "holder.tenant", stamp: "tenant_id"}`))
		if err != nil {
			t.Fatal(err)
		}

		for _, v := range s.Entities {
			if v.GoName() != "Identity" {
				continue
			}
			if v.Stamp != "tenant_id" {
				t.Errorf("stamp: %q", v.Stamp)
			}
			if len(v.Via) != 2 || v.Via[0] != "holder" || v.Via[1] != "tenant" {
				t.Errorf("via: %q", v.Via)
			}
		}
	})

	// The rule worth having. A step that can be repointed leaves the column
	// saying where the row used to belong, and the wall reads the column.
	t.Run("and a path that can move is refused", func(t *testing.T) {
		_, err := read(t, tenant+mutable+identity(
			`domain: 8, tenanted: {via: "holder.tenant", stamp: "tenant_id"}`))
		if err == nil {
			t.Fatal("a stamp over a mutable edge was accepted")
		}
		if !strings.Contains(err.Error(), "not immutable") {
			t.Errorf("refused for the wrong reason: %v", err)
		}
	})

	// The rule that makes the feature honest rather than merely compiling. What
	// a stamp replaces is a semi-join over two indexed columns, and a predicate
	// on an unindexed column is not faster than that -- it is a scan of the
	// table the wall is read from most.
	t.Run("and one with no index to be read by", func(t *testing.T) {
		_, err := read(t, tenant+holder+entity("Identity",
			`domain: 8, tenanted: {via: "holder.tenant", stamp: "tenant_id"}`,
			`Holder holder = 2 [(orm.edge) = {immutable: true}];`,
			`bytes tenant_id = 8 [(orm.field) = {type: TYPE_UUID}];`))
		if err == nil {
			t.Fatal("a stamp with no index was accepted")
		}
		if !strings.Contains(err.Error(), "not the first column of any index") {
			t.Errorf("refused for the wrong reason: %v", err)
		}
	})

	// **Leads**, not merely appears in: a composite index answers a predicate
	// on its first column and not on its third.
	t.Run("and one that is not the first column of one", func(t *testing.T) {
		_, err := read(t, tenant+holder+entityWith("Identity",
			`domain: 8, tenanted: {via: "holder.tenant", stamp: "tenant_id"}`,
			`
    indexes: [{name: "wall", refs: [{name: "alias", number: 4}, {name: "tenant_id", number: 8}]}]`,
			`Holder holder = 2 [(orm.edge) = {immutable: true}];`,
			`bytes tenant_id = 8 [(orm.field) = {type: TYPE_UUID}];`))
		if err == nil {
			t.Fatal("a stamp in the middle of an index was accepted")
		}
	})

	t.Run("and a column that is not there", func(t *testing.T) {
		_, err := read(t, tenant+holder+entity("Identity",
			`domain: 8, tenanted: {via: "holder.tenant", stamp: "nowhere"}`,
			`Holder holder = 2 [(orm.edge) = {immutable: true}];`))
		if err == nil {
			t.Fatal("a stamp naming no column was accepted")
		}
	})

	t.Run("and one with nothing to fill it from", func(t *testing.T) {
		_, err := read(t, tenant+entity("Audit",
			`domain: 3, tenanted: {field: "tenant_id", stamp: "tenant_id"}`,
			`bytes tenant_id = 2 [(orm.field) = {type: TYPE_UUID}];`))
		if err == nil {
			t.Fatal("a stamp beside the column form was accepted")
		}
		if !strings.Contains(err.Error(), "no edge here to fill it from") {
			t.Errorf("refused for the wrong reason: %v", err)
		}
	})
}

// `agrees` is opt-in, so what it has to get right is refusing a path that is
// not a second way to the tenant.
func TestTenantedAgrees(t *testing.T) {
	const holder = `
message Holder {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 2, tenanted: {via: "tenant"}, erase: {hard: {}}};
}
`

	t.Run("is read off the option", func(t *testing.T) {
		s, err := read(t, tenant+holder+entity("Grant",
			`domain: 9, tenanted: {via: "holder.tenant", agrees: ["signer.tenant"]}`,
			`Holder holder = 2 [(orm.edge) = {immutable: true}];`,
			`Holder signer = 8 [(orm.edge) = {immutable: true}];`))
		if err != nil {
			t.Fatal(err)
		}

		for _, v := range s.Entities {
			if v.GoName() != "Grant" {
				continue
			}
			if len(v.Agrees) != 1 || len(v.Agrees[0]) != 2 || v.Agrees[0][0] != "signer" {
				t.Errorf("agrees: %q", v.Agrees)
			}
		}
	})

	t.Run("and a path that arrives somewhere else is refused", func(t *testing.T) {
		_, err := read(t, tenant+holder+entity("Grant",
			`domain: 9, tenanted: {via: "holder.tenant", agrees: ["signer"]}`,
			`Holder holder = 2 [(orm.edge) = {immutable: true}];`,
			`Holder signer = 8 [(orm.edge) = {immutable: true}];`))
		if err == nil {
			t.Fatal("a path arriving at a Holder was accepted as a tenancy")
		}
		if !strings.Contains(err.Error(), "arrives at") {
			t.Errorf("refused for the wrong reason: %v", err)
		}
	})

	// The trail names two tenants **because** they differ. A rule that they
	// agree is the opposite of what that form is for.
	t.Run("and it is refused beside the column form", func(t *testing.T) {
		_, err := read(t, tenant+entity("Audit",
			`domain: 3, tenanted: {field: "tenant_id", agrees: ["x.tenant"]}`,
			`bytes tenant_id = 2 [(orm.field) = {type: TYPE_UUID}];`))
		if err == nil {
			t.Fatal("agrees beside the column form was accepted")
		}
	})
}

// TestAStampIsAskedOfTheRequestItIsIn: what refuses a stamp is a question about
// the `Add` request, and the request is the ORM's -- it declares a scalar the row
// cannot do without `IMPLICIT`, with no `Has` to ask. Asking one anyway was a
// server that did not compile for the first stamped string (#29), so the
// question is the one each shape can answer: presence where there is presence,
// which also refuses a zero said on purpose, and the zero where there is not.
func TestAStampIsAskedOfTheRequestItIsIn(t *testing.T) {
	stamped := func(decl string) string {
		return strings.Replace(decl, ";", " [(payday.field) = {stamped: true}];", 1)
	}
	s, err := read(t, tenant+`
enum Mood {
  MOOD_UNSPECIFIED = 0;
  MOOD_GOOD = 1;
}
`+entity("Robot", `domain: 7, tenanted: {via: "tenant"}`,
		`Tenant tenant = 2 [(orm.edge) = {}];`,
		stamped(`string text = 8;`),
		stamped(`bool flag = 9;`),
		stamped(`int64 count = 10;`),
		stamped(`bytes blob = 11;`),
		stamped(`Mood mood = 12;`),
		stamped(`repeated string tags = 16;`),
		stamped(`map<string, string> notes = 17;`),
		`string named = 18 [(orm.field) = {nullable: true}, (payday.field) = {stamped: true}];`,
		`string kept = 19 [(orm.field) = {default: "x"}, (payday.field) = {stamped: true}];`,
		`google.protobuf.Timestamp date_seen = 20 [(orm.field) = {nullable: true}, (payday.field) = {stamped: true}];`,
		`Robot buddy = 21 [(orm.edge) = {nullable: true}, (payday.field) = {stamped: true}];`,
		`string doc = 22 [(orm.field) = {type: TYPE_JSON}, (payday.field) = {stamped: true}];`,
	))
	if err != nil {
		t.Fatal(err)
	}

	want := map[string]string{
		// IMPLICIT in the request: the zero is every request that said nothing.
		"text":  `req.GetText() != ""`,
		"flag":  `req.GetFlag()`,
		"count": `req.GetCount() != 0`,
		"blob":  `len(req.GetBlob()) != 0`,
		"mood":  `req.GetMood() != 0`,

		// No presence either way, and empty is saying nothing.
		"tags":  `len(req.GetTags()) != 0`,
		"notes": `len(req.GetNotes()) != 0`,

		// Presence, which a row that may do without the value keeps.
		"named":     `req.HasNamed()`,
		"kept":      `req.HasKept()`,
		"date_seen": `req.HasDateSeen()`,
		"buddy":     `req.HasBuddy()`,

		// A string the ORM keeps as JSON is a message to it, and the request
		// gives it the presence a message has.
		"doc": `req.HasDoc()`,
	}

	for _, v := range s.Entities {
		if v.GoName() != "Robot" {
			continue
		}
		if len(v.Stamped) != len(want) {
			t.Errorf("stamped: %q", v.Stamped)
		}
		for p := range v.Props() {
			w, ok := want[p.Name()]
			if !ok {
				continue
			}
			if got := pdgen.Asserted(p); got != w {
				t.Errorf("%s: %s, and the request answers %s", p.Name(), got, w)
			}
		}
	}
}

// TestAnAssetOnAnEntityIsRefusedWhereItCannotBeClaimed: the gate claims a
// `payday.Asset` field as a write sets it, for the tenant of the row
// (payday#413), and every one inside a message, a list or a map the column
// is (payday#510); generation refuses an asset held where that claim cannot
// be made or would not stay true -- each line of the issue's table that is
// still one. Where a file may now be is
// [TestAnAssetOnAnEntityIsClaimedWhereItStays].
func TestAnAssetOnAnEntityIsRefusedWhereItCannotBeClaimed(t *testing.T) {
	const asset = "import \"payday/asset.proto\";\n"
	robot := func(fields ...string) string {
		return entity("Robot", `domain: 7, tenanted: {via: "tenant"}`,
			append([]string{`Tenant tenant = 2 [(orm.edge) = {immutable: true}];`}, fields...)...)
	}

	for _, tt := range []struct {
		what string
		src  string
		says string
	}{{
		what: "a secret one",
		src:  robot(`payday.Asset manual = 8 [(payday.field) = {secret: true}];`),
		says: "test.Robot.manual: is a payday.Asset declared secret",
	}, {
		what: "a secret one inside a message",
		src: `
message Doc {
  string title = 1;
  payday.Asset file = 2;
}
` + robot(`Doc doc = 8 [(payday.field) = {secret: true}];`),
		says: "test.Robot.doc: holds a payday.Asset, at doc.file, declared secret",
	}, {
		what: "a secret list of them",
		src:  robot(`repeated payday.Asset manuals = 8 [(payday.field) = {secret: true}];`),
		says: "test.Robot.manuals: holds a payday.Asset, at manuals, declared secret",
	}, {
		what: "one inside a message on an entity behind no wall",
		src: `
message Doc {
  payday.Asset file = 1;
}
` + entity("Robot", `domain: 7, global: {}`, `repeated Doc docs = 8;`),
		says: "test.Robot.docs: holds a payday.Asset on an entity that is not behind the wall",
	}, {
		what: "one inside a message whose path to the tenant can be repointed",
		src: `
message Doc {
  payday.Asset file = 1;
}
` + entity("Robot", `domain: 7, tenanted: {via: "tenant"}`,
			`Tenant tenant = 2 [(orm.edge) = {}];`, `map<string, Doc> docs = 8;`),
		says: "test.Robot.docs: holds a payday.Asset, and test.Robot reaches its tenant through test.Robot.tenant, which is not immutable",
	}, {
		what: "one on an entity behind no wall",
		src:  entity("Robot", `domain: 7, global: {}`, `payday.Asset manual = 8;`),
		says: "test.Robot.manual: is a payday.Asset on an entity that is not behind the wall",
	}, {
		what: "a stamped one on an entity behind no wall",
		src:  entity("Robot", `domain: 7, global: {}`, `payday.Asset manual = 8 [(payday.field) = {stamped: true}];`),
		says: "test.Robot.manual: is a payday.Asset on an entity that is not behind the wall",
	}, {
		what: "one on an entity that names its tenant by column",
		src: entity("Robot", `domain: 7, tenanted: {field: "tenant_id"}`,
			`bytes tenant_id = 9 [(orm.field) = {type: TYPE_UUID}];`, `payday.Asset manual = 8;`),
		says: "test.Robot.manual: is a payday.Asset on an entity that names its tenant by column",
	}, {
		what: "one whose path to the tenant can be repointed",
		src: entity("Robot", `domain: 7, tenanted: {via: "tenant"}`,
			`Tenant tenant = 2 [(orm.edge) = {}];`, `payday.Asset manual = 8;`),
		says: "test.Robot.manual: is a payday.Asset, and test.Robot reaches its tenant through test.Robot.tenant, which is not immutable",
	}, {
		what: "one whose path to the tenant may be empty",
		src: robot() + entity("Joint", `domain: 8, tenanted: {via: "robot.tenant"}`,
			`Robot robot = 2 [(orm.edge) = {immutable: true, nullable: true}];`, `payday.Asset manual = 8;`),
		says: "test.Joint.manual: is a payday.Asset, and test.Joint reaches its tenant through test.Joint.robot, which is nullable",
	}, {
		what: "one whose path is fixed at the first step and not the second",
		src: entity("Robot", `domain: 7, tenanted: {via: "tenant"}`, `Tenant tenant = 2 [(orm.edge) = {}];`) +
			entity("Joint", `domain: 8, tenanted: {via: "robot.tenant"}`,
				`Robot robot = 2 [(orm.edge) = {immutable: true}];`, `payday.Asset manual = 8;`),
		says: "test.Joint.manual: is a payday.Asset, and test.Joint reaches its tenant through test.Robot.tenant, which is not immutable",
	}, {
		what: "a stamped one whose path can be repointed",
		src: entity("Robot", `domain: 7, tenanted: {via: "tenant"}`,
			`Tenant tenant = 2 [(orm.edge) = {}];`, `payday.Asset manual = 8 [(payday.field) = {stamped: true}];`),
		says: "test.Robot.manual: is a payday.Asset, and test.Robot reaches its tenant through test.Robot.tenant, which is not immutable",
	}} {
		t.Run(tt.what, func(t *testing.T) {
			_, err := read(t, asset+tenant+tt.src)
			if err == nil {
				t.Fatal("generated anyway")
			}
			if !strings.Contains(err.Error(), tt.says) {
				t.Fatalf("the refusal does not say %q:\n%s", tt.says, err)
			}
			t.Log(err)
		})
	}
}

// TestAnAssetOnAnEntityIsClaimedWhereItStays: the declarations the gate
// claims a file of, and the one it does not.
func TestAnAssetOnAnEntityIsClaimedWhereItStays(t *testing.T) {
	const asset = "import \"payday/asset.proto\";\n"
	s, err := read(t, asset+`
message Tenant {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  string alias = 4 [(orm.field) = {unique: true}];
  payday.Asset logo = 8 [(orm.field) = {nullable: true}];
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 1, tenant: {}, erase: {hard: {}}};
}
`+entity("Robot", `domain: 7, tenanted: {via: "tenant"}`,
		`Tenant tenant = 2 [(orm.edge) = {immutable: true}];`,
		`payday.Asset manual = 8 [(orm.field) = {nullable: true}];`,
		`payday.Asset seal = 9 [(orm.field) = {nullable: true}, (payday.field) = {stamped: true}];`,
		`payday.Asset portrait = 10 [(orm.field) = {nullable: true}, (payday.field) = {personal: true}];`,
		`Node tree = 11;`)+
		entity("Joint", `domain: 8, tenanted: {via: "robot.tenant"}`,
			`Robot robot = 2 [(orm.edge) = {immutable: true}];`,
			`payday.Asset drawing = 8 [(orm.field) = {nullable: true}];`)+`
message AttachRequest {
  bytes robot = 1;
  payday.Asset file = 2;
}
message Node {
  repeated Node children = 1;
  map<string, Node> named = 2;
  string label = 3;
}
`)
	// Neither a message that is not an entity, nor one that holds itself and
	// no asset, which a walk that did not stop at what it had seen would
	// never finish.
	if err != nil {
		t.Fatal(err)
	}

	want := map[string][]string{
		"Tenant": {"logo"},
		// Not `seal`: a request may not set it, and the app's layer that
		// does claims it.
		"Robot": {"manual", "portrait"},
		"Joint": {"drawing"},
	}
	for _, v := range s.Entities {
		if got := v.Assets; !slices.Equal(got, want[v.GoName()]) {
			t.Errorf("%s claims %q, and should %q", v.GoName(), got, want[v.GoName()])
		}
	}
}

// TestAFileInsideAColumnIsClaimedAsTheColumnIsWritten: a `payday.Asset`
// inside a message the column is, in a list, in a map's values, at any depth
// and through a message that holds itself, is a file the gate claims of the
// column (payday#510) -- which the entity says it holds rather than is, so
// that the gate writes the walk of it and the read of the files every place
// in it.
func TestAFileInsideAColumnIsClaimedAsTheColumnIsWritten(t *testing.T) {
	const asset = "import \"payday/asset.proto\";\n"
	s, err := read(t, asset+tenant+`
message Image {
  payday.Asset file = 1;
  uint32 width = 2;
}
message Picture {
  Image original = 1;
  string caption = 2;
  repeated Image variants = 3;
}
message Shelf {
  repeated Picture pictures = 1;
}
message Node {
  repeated Node children = 1;
  Leaf leaf = 2;
}
message Leaf {
  payday.Asset file = 1;
}
message Plain {
  string note = 1;
}
`+entity("Robot", `domain: 7, tenanted: {via: "tenant"}`,
		`Tenant tenant = 2 [(orm.edge) = {immutable: true}];`,
		`payday.Asset manual = 8 [(orm.field) = {nullable: true}];`,
		`Picture picture = 9 [(orm.field) = {nullable: true}];`,
		`repeated payday.Asset photos = 16;`,
		`map<string, payday.Asset> sheets = 17;`,
		`map<string, Shelf> shelves = 18;`,
		`Node tree = 19 [(orm.field) = {nullable: true}];`,
		`message Part {
    payday.Asset drawing = 1;
  }
  repeated Part parts = 20;`,
		`Picture sealed = 21 [(orm.field) = {nullable: true}, (payday.field) = {stamped: true}];`,
		`Plain plain = 22 [(orm.field) = {nullable: true}];`,
		`repeated Plain plains = 23;`,
	))
	if err != nil {
		t.Fatal(err)
	}

	var robot *pdgen.Entity
	for _, v := range s.Entities {
		if v.GoName() == "Robot" {
			robot = v
		}
	}
	if robot == nil {
		t.Fatal("no Robot")
	}

	want := []string{"manual", "picture", "photos", "sheets", "shelves", "tree", "parts"}
	if !slices.Equal(robot.Assets, want) {
		t.Errorf("Robot claims %q, and should %q", robot.Assets, want)
	}
	for _, name := range want[1:] {
		if !robot.Holds(name) {
			t.Errorf("%s holds files, and is read as one", name)
		}
	}
	for _, name := range []string{"manual", "plain", "plains"} {
		if robot.Holds(name) {
			t.Errorf("%s is said to hold files", name)
		}
	}
	if !robot.Holds("sealed") {
		t.Error("a stamped column that holds files is a column the rows refer to files by")
	}
}
