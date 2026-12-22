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
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
)

// oneofEntity is an entity whose file is a member of a oneof, beside a note:
// the column a `oneof` selector -- "whichever member is set" -- would write
// unseen by a scan of field keys.
func oneofEntity(t *testing.T) graph.Entity {
	t.Helper()
	x := require.New(t)

	key := &descriptorpb.FieldDescriptorProto{
		Name: proto.String("id"), Number: proto.Int32(1),
		Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
		Options: &descriptorpb.FieldOptions{},
	}
	proto.SetExtension(key.Options, ormpb.E_Field, ormpb.FieldOptions_builder{Key: proto.Bool(true)}.Build())
	member := func(name string, n int32, kind descriptorpb.FieldDescriptorProto_Type, typ string) *descriptorpb.FieldDescriptorProto {
		f := &descriptorpb.FieldDescriptorProto{
			Name: proto.String(name), Number: proto.Int32(n), OneofIndex: proto.Int32(0),
			Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: kind.Enum(),
		}
		if typ != "" {
			f.TypeName = proto.String(typ)
		}
		return f
	}
	mopts := &descriptorpb.MessageOptions{}
	proto.SetExtension(mopts, ormpb.E_Message, &ormpb.MessageOptions{})
	fd, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("assettest/either.proto"),
		Package: proto.String("assettest"),
		Syntax:  proto.String("editions"),
		Edition: descriptorpb.Edition_EDITION_2023.Enum(),
		Dependency: []string{
			(&pdpb.Asset{}).ProtoReflect().Descriptor().ParentFile().Path(),
			ormpb.E_Field.TypeDescriptor().ParentFile().Path(),
		},
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: proto.String("Either"),
			Field: []*descriptorpb.FieldDescriptorProto{
				key,
				member("file", 3, descriptorpb.FieldDescriptorProto_TYPE_MESSAGE, ".payday.Asset"),
				member("note", 4, descriptorpb.FieldDescriptorProto_TYPE_STRING, ""),
			},
			OneofDecl: []*descriptorpb.OneofDescriptorProto{{Name: proto.String("body")}},
			Options:   mopts,
		}},
	}, protoregistry.GlobalFiles)
	x.NoError(err)

	g := graph.NewGraph()
	x.NoError(graph.Parse(context.Background(), g, fd))
	e, ok := g.Entities[fd.Messages().Get(0).FullName()]
	x.True(ok)

	return e
}

// TestClaimPatchReadsEveryEntry: the value ClaimPatch claims is the plan's,
// which holds one write a column, and the entry it rewrites is the one its
// scan of the document found. A second entry that wrote the column where the
// scan does not read -- a `oneof` selector, a range, an append, every entry,
// a key that is not a field, a container at the root, a move, a copy -- would
// be applied after the claimed one, its file unclaimed.
//
// The engine compiles none of them, which the first half holds it to: an
// engine that came to would fail here, and the second half is then what
// stands. That half hands ClaimPatch each beside a write it can see, with the
// plan of the write alone, and it refuses each, of a column that is a file and
// of one that holds them, asking for no tenant.
func TestClaimPatchReadsEveryEntry(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, flob.NewMemStores(), Options{})
	tenant := newTenant()
	d := upload(t, s, tenant, []byte("seen"))
	asked := 0
	of := func(context.Context) (pdid.Id, error) {
		asked++
		return tenant, nil
	}

	unseen := map[string]patch.Op{
		"a oneof member":   patch.Target(patch.Oneof("body")).Assign(assetMsg(ref(d, 0))),
		"a range":          patch.Target(patch.SpanAll()).Remove(),
		"an append":        patch.Target(patch.Append()).Insert(assetMsg(ref(d, 0))),
		"every entry":      patch.Target(patch.EveryEntry()).Remove(),
		"an index":         patch.Target(patch.Index(0)).Assign(assetMsg(ref(d, 0))),
		"a map key":        patch.Target(patch.MapStr("file")).Assign(assetMsg(ref(d, 0))),
		"the root":         patch.Container().Remove(),
		"a move into it":   patch.Target(patch.Name("file")).Move(patch.Here(patch.Name("note"))),
		"a copy into it":   patch.Target(patch.Name("file")).Copy(patch.Here(patch.Name("note"))),
		"a nest at a key":  patch.Target(patch.Index(0)).Nest(patch.Target(patch.Name("file")).Assign(assetMsg(ref(d, 0)))),
		"a path by index":  patch.Target(patch.Name("file")).In(patch.Index(0)).Assign(assetMsg(ref(d, 0))),
		"a path by number": patch.Target(patch.Name("ref")).In(patch.Num(99)).Assign(assetMsg(ref(d, 0))),
	}

	for _, tt := range []struct {
		what  string
		e     graph.Entity
		n     protoreflect.FieldNumber
		write patch.Op
	}{
		{"a column that is a file, in a oneof", oneofEntity(t), 3, patch.Target(patch.Name("file")).Assign(assetMsg(ref(d, 0)))},
		{"a column that is a file", docEntity(t), 3, writes(ref(d, 0))},
		{"a column that holds files", shelfEntity(t), 4, patch.Target(patch.Name("files")).Assign(patch.List(assetMsg(ref(d, 0))))},
	} {
		t.Run(tt.what, func(t *testing.T) {
			seen := patch.MustNewUntyped(tt.write)
			plan, err := ormpatch.Compile(tt.e, seen)
			require.NoError(t, err)

			for what, op := range unseen {
				t.Run(what, func(t *testing.T) {
					doc, err := patch.NewUntyped(tt.write, op)
					if err != nil {
						t.Skipf("not a document: %v", err)
					}
					_, err = ormpatch.Compile(tt.e, doc)
					require.Error(t, err, "the engine compiles a write of a column a scan of field keys does not read; ClaimPatch is what refuses it now")

					// As though it had compiled to the plan of the write
					// the scan sees.
					asked = 0
					out, err := s.ClaimPatch(ctx, doc, plan, tt.n, of)
					require.Equal(t, codes.Unimplemented, status.Code(err), err)
					require.Nil(t, out)
					require.Zero(t, asked)
				})
			}
		})
	}
}

// TestTwoWritesOfAColumnAreOneTheEngineFoldsAndClaimPatchRefuses: two entries
// that write one column by field key are folded by the engine into one write,
// the later's (`ormpatch` `compiler.write`), and ClaimPatch -- which sees both
// -- refuses the document rather than claim one and leave the other.
func TestTwoWritesOfAColumnAreOneTheEngineFoldsAndClaimPatchRefuses(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, flob.NewMemStores(), Options{})
	tenant := newTenant()
	first, second := upload(t, s, tenant, []byte("first")), upload(t, s, tenant, []byte("second"))
	of := func(context.Context) (pdid.Id, error) { return tenant, nil }

	e := oneofEntity(t)
	for name, doc := range map[string]*patchpb.Patch{
		"by name":                  patch.MustNewUntyped(patch.Target(patch.Name("file")).Assign(assetMsg(ref(first, 0))), patch.Target(patch.Name("file")).Assign(assetMsg(ref(second, 0)))),
		"by name, then by number":  patch.MustNewUntyped(patch.Target(patch.Name("file")).Assign(assetMsg(ref(first, 0))), patch.Target(patch.Num(3)).Assign(assetMsg(ref(second, 0)))),
		"the other member between": patch.MustNewUntyped(patch.Target(patch.Name("file")).Assign(assetMsg(ref(first, 0))), patch.Target(patch.Name("note")).Assign(patch.Str("x")), patch.Target(patch.Num(3)).Assign(assetMsg(ref(second, 0)))),
	} {
		t.Run(name, func(t *testing.T) {
			plan, err := ormpatch.Compile(e, doc)
			require.NoError(t, err)
			w, ok := plan.WriteTo(3)
			require.True(t, ok)
			got := asAsset(w.Op.(ormpatch.SetColumn).Value.Message())
			require.Equal(t, second, got.GetRef().GetDigest(), "the plan holds a write that is not the last")

			_, err = s.ClaimPatch(ctx, doc, plan, 3, of)
			require.Equal(t, codes.Unimplemented, status.Code(err), err)
		})
	}
}
