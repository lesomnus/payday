package search

import (
	"fmt"
	"maps"
	"slices"
	"sort"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/lesomnus/payday/pdid"
)

// Names is one app's table of what a search finds: each entity that declares
// `(payday.entity).search`, and nothing for one that does not. The generated
// `pd.SearchNames` is an app's. Build one with [NewNames].
//
// It is here rather than in the generated package for the reason
// `relation.Names` is in `relation`: what reads it is payday's own code that
// no generator writes -- a search that checks a request's types and fields
// against what was declared, and asks the method policy about each type --
// and that code cannot name a type of an app's.
type Names struct {
	by       map[string]Name
	entities map[string]string
	types    []string
}

// Name is one entity's entry in [Names]: what an engine calls it, what it is
// found by, and how a row of it is read back.
type Name struct {
	// Type is what an engine calls the entity, [Doc.Type]: the name
	// `pd.RelationNames` gives its type, which is its table's.
	Type string

	// Entity is the full name of its message.
	Entity string

	// Domain is what its identifiers carry.
	Domain pdid.Domain

	// Tenant is how the tenant of a document of it is found, as the
	// generator writes it: the row itself, none, a column, or a path of
	// edges, by numbers and domains rather than names. What a document's
	// [Doc.Tenant] holds follows from it, so [ShapeOf] does: a type that
	// moves into a tenant, or reaches its tenant another way, makes documents
	// an index made before holds under another tenant. Empty for a table
	// written by hand, which says nothing of it.
	Tenant string

	// Fields are what it declared it is found by, in the order declared.
	Fields []Field

	// List is the full name of its List method, `/app.RobotService/List`,
	// and empty for an entity that answers none: what the method policy is
	// asked about a caller searching this type.
	List string

	// ListByRef says its List can be filtered by references to its own rows
	// -- `list: {by: [{name: "ref"}]}` -- so that candidates an engine
	// answered are read back by one List, ListFilters of them a request.
	// False for an entity with no List or none filtered so; each candidate
	// is then read back with a Get.
	ListByRef bool

	// ListFilters is how many filters one List request may carry, and so how
	// many rows it can name; zero with no List.
	ListFilters int

	// Get is the full name of its Get method, and empty for an entity that
	// answers none.
	Get string
}

// Field is one field an entity declared it is found by.
type Field struct {
	// Number is the field's number, which is what a [Line] carries: renaming
	// a field leaves it, and so leaves an index right.
	Number int32

	// Name is the field's name in the schema, which is what a request names
	// it by.
	Name string

	// Map says it is a `map<string, string>`, such as `labels`: a line for
	// each entry, under its key.
	Map bool

	// ID says it is the row's key, matched as [ID] of it; it is at
	// [IDField].
	ID bool
}

// NewNames is the table of `vs`. The slices are copied; the table does not
// change after.
func NewNames(vs ...Name) Names {
	n := Names{by: map[string]Name{}, entities: map[string]string{}}
	for _, v := range vs {
		v.Fields = slices.Clone(v.Fields)
		n.by[v.Type] = v
		n.entities[v.Entity] = v.Type
	}
	n.types = slices.Sorted(maps.Keys(n.by))
	return n
}

// Types is every type in the table, in order.
func (n Names) Types() []string { return slices.Clone(n.types) }

// Of is the entry of type `typ`, as [Doc.Type] names it.
func (n Names) Of(typ string) (Name, bool) {
	v, ok := n.by[typ]
	v.Fields = slices.Clone(v.Fields)
	return v, ok
}

// Entity is the entry of the entity whose message has the full name `name`.
func (n Names) Entity(name string) (Name, bool) {
	typ, ok := n.entities[name]
	if !ok {
		return Name{}, false
	}
	return n.Of(typ)
}

// Lines are the lines of a document of `m`, a row of this entity: one for each
// declared field that holds a value, in the order the fields were declared,
// and one for each entry of a map that holds one, in the order of its keys,
// so that one row makes one document however its map was built. A value that
// is empty, folded, makes no line. The key's line, where it is declared, holds
// [ID] of it.
//
// The fields are read by number, which is the declaration's half that an
// index keeps: so a message renamed since the table was generated is read the
// same, and one whose field at a number is not of the shape the table says --
// a build whose messages are not the ones its table was generated with -- is
// an error, as `m` of another entity is. Neither is a row anything could
// help: it is a program put together wrong, said rather than read as
// something else.
//
// What it reads is whatever `m` holds. A field a read did not select, or a
// layer cleared, is empty here and makes no line; a field `personal` is read
// as any other. Which message a document is made from is its caller's to
// decide.
func (n Name) Lines(m proto.Message) ([]Line, error) {
	if m == nil {
		return nil, fmt.Errorf("search: no message, and %s's lines are of one", n.Entity)
	}
	r := m.ProtoReflect()
	md := r.Descriptor()
	if got := string(md.FullName()); got != n.Entity {
		return nil, fmt.Errorf("search: a %s is not a %s, whose lines these are", got, n.Entity)
	}

	out := []Line{}
	for _, f := range n.Fields {
		fd := md.Fields().ByNumber(protoreflect.FieldNumber(f.Number))
		if why := misfit(f, fd); why != "" {
			return nil, fmt.Errorf("search: %s: field %d (%q) %s, and the table says otherwise; "+
				"it was generated with other messages than these", n.Entity, f.Number, f.Name, why)
		}

		switch {
		case f.ID:
			b := r.Get(fd).Bytes()
			if len(b) == 0 {
				continue
			}
			id, err := pdid.From(b)
			if err != nil {
				return nil, fmt.Errorf("search: %s: %s: %w", n.Entity, f.Name, err)
			}
			out = append(out, Line{Field: f.Number, Text: ID(id)})

		case f.Map:
			entries := r.Get(fd).Map()
			keys := make([]string, 0, entries.Len())
			entries.Range(func(k protoreflect.MapKey, _ protoreflect.Value) bool {
				keys = append(keys, k.String())
				return true
			})
			sort.Strings(keys)
			for _, k := range keys {
				text := Fold(entries.Get(protoreflect.ValueOfString(k).MapKey()).String())
				if text == "" {
					continue
				}
				out = append(out, Line{Field: f.Number, Key: k, Text: text})
			}

		default:
			if text := Fold(r.Get(fd).String()); text != "" {
				out = append(out, Line{Field: f.Number, Text: text})
			}
		}
	}
	return out, nil
}

// misfit is why `fd` is not the field `f` says it is, and empty when it is.
//
// Asked before a value is read, since reading a field as the wrong kind is a
// panic in protoreflect, or for a string, text made of whatever it held.
func misfit(f Field, fd protoreflect.FieldDescriptor) string {
	switch {
	case fd == nil:
		return "is no field of the message"
	case f.ID && (fd.Kind() != protoreflect.BytesKind || fd.IsList() || f.Number != IDField):
		return "is not the key"
	case f.Map && !(fd.IsMap() && fd.MapKey().Kind() == protoreflect.StringKind && fd.MapValue().Kind() == protoreflect.StringKind):
		return "is not a map<string, string>"
	case !f.ID && !f.Map && (fd.Kind() != protoreflect.StringKind || fd.IsList()):
		return "is not a string"
	}
	return ""
}
