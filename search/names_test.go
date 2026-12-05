package search_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/search"
)

// row is a message of every shape a search declaration takes, and of some it
// refuses, built here rather than generated so that the package tests itself:
// the key, two strings, a map of strings, and an integer and a list of
// strings, which a table that says they are strings has been generated with
// other messages.
func row(t *testing.T) protoreflect.MessageDescriptor {
	t.Helper()
	field := func(name string, n int32, typ descriptorpb.FieldDescriptorProto_Type, label descriptorpb.FieldDescriptorProto_Label, msg string) *descriptorpb.FieldDescriptorProto {
		f := &descriptorpb.FieldDescriptorProto{
			Name:   &name,
			Number: &n,
			Type:   typ.Enum(),
			Label:  label.Enum(),
		}
		if msg != "" {
			f.TypeName = &msg
		}
		return f
	}
	opt := descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL
	rep := descriptorpb.FieldDescriptorProto_LABEL_REPEATED
	str := descriptorpb.FieldDescriptorProto_TYPE_STRING
	entry := true

	fd, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name:    new("search_test/row.proto"),
		Package: new("t"),
		Syntax:  new("proto3"),
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: new("Row"),
			Field: []*descriptorpb.FieldDescriptorProto{
				field("id", 1, descriptorpb.FieldDescriptorProto_TYPE_BYTES, opt, ""),
				field("alias", 4, str, opt, ""),
				field("name", 5, str, opt, ""),
				field("labels", 7, descriptorpb.FieldDescriptorProto_TYPE_MESSAGE, rep, ".t.Row.LabelsEntry"),
				field("hours", 9, descriptorpb.FieldDescriptorProto_TYPE_INT64, opt, ""),
				field("tags", 10, str, rep, ""),
			},
			NestedType: []*descriptorpb.DescriptorProto{{
				Name: new("LabelsEntry"),
				Field: []*descriptorpb.FieldDescriptorProto{
					field("key", 1, str, opt, ""),
					field("value", 2, str, opt, ""),
				},
				Options: &descriptorpb.MessageOptions{MapEntry: &entry},
			}},
		}},
	}, nil)
	require.NoError(t, err)
	return fd.Messages().ByName("Row")
}

// rowName is the table's entry for [row], declaring the four it can match.
var rowName = search.Name{
	Type:   "row",
	Entity: "t.Row",
	Domain: 201,
	Fields: []search.Field{
		{Number: 4, Name: "alias"},
		{Number: 7, Name: "labels", Map: true},
		{Number: 1, Name: "id", ID: true},
		{Number: 5, Name: "name"},
	},
}

func set(m *dynamicpb.Message, name string, v protoreflect.Value) {
	m.Set(m.Descriptor().Fields().ByName(protoreflect.Name(name)), v)
}

// TestTheLinesOfARow: a line for each declared field that holds a value, in
// the order declared, the text folded; a map's entries in the order of their
// keys, each under its key as written; the key as its hex digits; and an
// empty value, a map's included, makes no line. Every document is written to
// pdtest's engine, which fails the test on one that breaks the contract.
func TestTheLinesOfARow(t *testing.T) {
	x := require.New(t)
	md := row(t)
	id := pdid.New(201)

	m := dynamicpb.NewMessage(md)
	set(m, "id", protoreflect.ValueOfBytes(id.Bytes()))
	set(m, "alias", protoreflect.ValueOfString("ＡＲＭ-01"))
	labels := m.Mutable(md.Fields().ByName("labels")).Map()
	for k, v := range map[string]string{"cad/File": "Cover.STEP", "a": "", "Zone": "B2"} {
		labels.Set(protoreflect.ValueOfString(k).MapKey(), protoreflect.ValueOfString(v))
	}

	lines, err := rowName.Lines(m)
	x.NoError(err)
	x.Equal([]search.Line{
		{Field: 4, Text: "arm-01"},
		{Field: 7, Key: "Zone", Text: "b2"},
		{Field: 7, Key: "cad/File", Text: "cover.step"},
		{Field: 1, Text: search.ID(id)},
	}, lines, "the name is empty and makes no line, nor does the label `a`")

	e := pdtest.NewSearchEngine(t)
	x.NoError(e.Write(t.Context(), []search.Op{search.Put(search.Doc{
		Type: rowName.Type, ID: id, Version: time.Now(), Lines: lines,
	})}))

	t.Run("a row holding nothing has no lines", func(t *testing.T) {
		lines, err := rowName.Lines(dynamicpb.NewMessage(md))
		require.NoError(t, err)
		require.Empty(t, lines)
	})
}

// TestLinesRefuseAMessageTheyAreNotOf: another entity's message, or one whose
// field at a declared number is not of the declared shape, is an error -- a
// program put together wrong -- and not text read out of whatever is there.
func TestLinesRefuseAMessageTheyAreNotOf(t *testing.T) {
	md := row(t)
	m := dynamicpb.NewMessage(md)

	_, err := rowName.Lines(&emptypb.Empty{})
	require.ErrorContains(t, err, "a google.protobuf.Empty is not a t.Row")

	_, err = rowName.Lines(nil)
	require.ErrorContains(t, err, "no message")

	for _, tt := range []struct {
		field search.Field
		says  string
	}{
		{search.Field{Number: 9, Name: "hours"}, "is not a string"},
		{search.Field{Number: 10, Name: "tags"}, "is not a string"},
		{search.Field{Number: 4, Name: "alias", Map: true}, "is not a map<string, string>"},
		{search.Field{Number: 4, Name: "alias", ID: true}, "is not the key"},
		{search.Field{Number: 12, Name: "gone"}, "is no field of the message"},
	} {
		n := rowName
		n.Fields = []search.Field{tt.field}
		_, err := n.Lines(m)
		require.ErrorContains(t, err, tt.says, tt.field.Name)
	}

	set(m, "id", protoreflect.ValueOfBytes([]byte{1, 2, 3}))
	_, err = rowName.Lines(m)
	require.ErrorIs(t, err, pdid.ErrNotAnId, "a key that is no identifier")
}

// TestTheTableOfNames: an entry by its type and by its entity, every type in
// order, and nothing for one not in it.
func TestTheTableOfNames(t *testing.T) {
	x := require.New(t)
	other := search.Name{Type: "arm", Entity: "t.Arm", Domain: 202, Fields: []search.Field{{Number: 4, Name: "alias"}}}
	n := search.NewNames(rowName, other)

	x.Equal([]string{"arm", "row"}, n.Types())
	v, ok := n.Of("row")
	x.True(ok)
	x.Equal(rowName, v)
	v, ok = n.Entity("t.Arm")
	x.True(ok)
	x.Equal(other, v)

	_, ok = n.Of("t.Row")
	x.False(ok, "a type, not an entity")
	_, ok = n.Entity("t.Nothing")
	x.False(ok)

	v.Fields[0].Name = "changed"
	again, _ := n.Entity("t.Arm")
	x.Equal("alias", again.Fields[0].Name, "an entry handed out is a copy")
}
