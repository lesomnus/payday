package asset

import (
	"context"
	"testing"

	"github.com/lesomnus/flob"
	"github.com/lesomnus/protobuf-patch/patch"
	"github.com/lesomnus/protobuf-patch/patchpb"
	"github.com/protobuf-orm/protobuf-orm/graph"
	"github.com/protobuf-orm/protobuf-orm/ormpatch"
	"github.com/protobuf-orm/protobuf-orm/ormpb"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
)

// docEntity is an entity with a file at 3, built at runtime: this package
// generates no entity of its own to compile a document against.
func docEntity(t *testing.T) graph.Entity {
	t.Helper()
	x := require.New(t)

	field := func(name string, n int32, kind descriptorpb.FieldDescriptorProto_Type, o *ormpb.FieldOptions) *descriptorpb.FieldDescriptorProto {
		f := &descriptorpb.FieldDescriptorProto{
			Name:   proto.String(name),
			Number: proto.Int32(n),
			Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
			Type:   kind.Enum(),
		}
		if o != nil {
			f.Options = &descriptorpb.FieldOptions{}
			proto.SetExtension(f.Options, ormpb.E_Field, o)
		}
		return f
	}
	file := field("file", 3, descriptorpb.FieldDescriptorProto_TYPE_MESSAGE, ormpb.FieldOptions_builder{Nullable: proto.Bool(true)}.Build())
	file.TypeName = proto.String(".payday.Asset")

	mopts := &descriptorpb.MessageOptions{}
	proto.SetExtension(mopts, ormpb.E_Message, &ormpb.MessageOptions{})
	fd, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("assettest/doc.proto"),
		Package: proto.String("assettest"),
		Syntax:  proto.String("editions"),
		Edition: descriptorpb.Edition_EDITION_2023.Enum(),
		Dependency: []string{
			(&pdpb.Asset{}).ProtoReflect().Descriptor().ParentFile().Path(),
			ormpb.E_Field.TypeDescriptor().ParentFile().Path(),
		},
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: proto.String("Doc"),
			Field: []*descriptorpb.FieldDescriptorProto{
				field("id", 1, descriptorpb.FieldDescriptorProto_TYPE_STRING, ormpb.FieldOptions_builder{Key: proto.Bool(true)}.Build()),
				field("name", 2, descriptorpb.FieldDescriptorProto_TYPE_STRING, nil),
				file,
			},
			Options: mopts,
		}},
	}, protoregistry.GlobalFiles)
	x.NoError(err)

	g := graph.NewGraph()
	x.NoError(graph.Parse(context.Background(), g, fd))
	e, ok := g.Entities[fd.Messages().Get(0).FullName()]
	x.True(ok)

	return e
}

// writes is a document assigning `a` to the file.
func writes(a *pdpb.Asset) patch.Op {
	ref := []patch.FieldValue{patch.F(patch.Name("digest"), patch.Str(a.GetRef().GetDigest()))}
	if a.GetRef().GetUrl() != "" {
		ref = append(ref, patch.F(patch.Name("url"), patch.Str(a.GetRef().GetUrl())))
	}
	return patch.Target(patch.Name("file")).Assign(patch.Msg(
		patch.F(patch.Name("ref"), patch.Msg(ref...)),
		patch.F(patch.Name("name"), patch.Str(a.GetName())),
	))
}

func TestClaimPatch(t *testing.T) {
	ctx := context.Background()
	e := docEntity(t)
	s := newStore(t, flob.NewMemStores(), Options{})
	tenant := newTenant()

	// asked counts the reads of the row's tenant: one only for a file.
	asked := 0
	of := func(context.Context) (pdid.Id, error) {
		asked++
		return tenant, nil
	}
	claim := func(t *testing.T, doc *patchpb.Patch) (*patchpb.Patch, error) {
		t.Helper()
		plan, err := ormpatch.Compile(e, doc)
		require.NoError(t, err)
		asked = 0
		return s.ClaimPatch(ctx, doc, plan, 3, of)
	}

	t.Run("a document that does not write the file is passed as it is", func(t *testing.T) {
		doc := patch.MustNewUntyped(patch.Target(patch.Name("name")).Assign(patch.Str("x")))
		out, err := claim(t, doc)
		require.NoError(t, err)
		require.Same(t, doc, out)
		require.Zero(t, asked)
	})

	t.Run("as is one that clears it", func(t *testing.T) {
		doc := patch.MustNewUntyped(patch.Target(patch.Name("file")).Remove())
		out, err := claim(t, doc)
		require.NoError(t, err)
		require.Same(t, doc, out)
		require.Zero(t, asked)
	})

	t.Run("a file is claimed, and written in a copy", func(t *testing.T) {
		d := upload(t, s, tenant, []byte("the file"))
		doc := patch.MustNewUntyped(
			patch.Target(patch.Name("name")).Assign(patch.Str("x")),
			writes(pdpb.Asset_builder{Name: "a.txt", Ref: pdpb.Asset_Ref_builder{Digest: d, Url: "https://elsewhere.example/"}.Build()}.Build()),
		)
		before := proto.Clone(doc)

		out, err := claim(t, doc)
		require.NoError(t, err)
		require.True(t, proto.Equal(before, doc), "the document it was given was changed")
		require.Equal(t, 1, asked)

		plan, err := ormpatch.Compile(e, out)
		require.NoError(t, err)
		w, ok := plan.WriteTo(3)
		require.True(t, ok)
		b, err := proto.Marshal(w.Op.(ormpatch.SetColumn).Value.Message().Interface())
		require.NoError(t, err)
		got := &pdpb.Asset{}
		require.NoError(t, proto.Unmarshal(b, got))
		require.Equal(t, s.URL(tenant, d), got.GetRef().GetUrl())
		require.EqualValues(t, len("the file"), got.GetRef().GetSize())
		require.Equal(t, "a.txt", got.GetName())
		_, ok = plan.WriteTo(2)
		require.True(t, ok, "the rest of the document was lost")
	})

	t.Run("a refusal is at the field", func(t *testing.T) {
		_, err := claim(t, patch.MustNewUntyped(writes(ref(string(flob.DigestFromBytes([]byte("never"))), 0))))
		code, field := violated(t, err)
		require.Equal(t, codes.FailedPrecondition, code)
		require.Equal(t, "file.ref.digest", field)
	})

	t.Run("a file written twice is declined", func(t *testing.T) {
		d := upload(t, s, tenant, []byte("twice"))
		a := ref(d, 0)
		_, err := claim(t, patch.MustNewUntyped(writes(a), writes(a)))
		require.Equal(t, codes.Unimplemented, status.Code(err), err)
		require.Zero(t, asked, "a declined document asked for the tenant")
	})

	t.Run("a write that is neither a set nor a clear is declined", func(t *testing.T) {
		// No document compiles to one today, so the plan is edited by hand:
		// the point is that a compiler that one day did is not passed through.
		d := upload(t, s, tenant, []byte("edited"))
		doc := patch.MustNewUntyped(writes(ref(d, 0)))
		plan, err := ormpatch.Compile(e, doc)
		require.NoError(t, err)
		for i, w := range plan.Writes {
			if w.Prop.Number() == 3 {
				plan.Writes[i].Op = ormpatch.EditJSON{}
			}
		}

		asked = 0
		out, err := s.ClaimPatch(ctx, doc, plan, 3, of)
		require.Equal(t, codes.Unimplemented, status.Code(err), err)
		require.Nil(t, out)
		require.Zero(t, asked)
	})
}
