package asset

import (
	"context"
	"slices"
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
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/lesomnus/payday/pderr"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
)

// shelfEntity is an entity whose columns hold files rather than being one,
// built at runtime as [docEntity] is: `doc` a message with a file and a list
// of pages with a file each, `files` a list of files, `named` a map of docs,
// and `name` beside them.
func shelfEntity(t *testing.T) graph.Entity {
	t.Helper()
	x := require.New(t)

	field := func(name string, n int32, kind descriptorpb.FieldDescriptorProto_Type, typ string, label descriptorpb.FieldDescriptorProto_Label) *descriptorpb.FieldDescriptorProto {
		f := &descriptorpb.FieldDescriptorProto{
			Name:   proto.String(name),
			Number: proto.Int32(n),
			Label:  label.Enum(),
			Type:   kind.Enum(),
		}
		if typ != "" {
			f.TypeName = proto.String(typ)
		}
		return f
	}
	const (
		opt = descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL
		rep = descriptorpb.FieldDescriptorProto_LABEL_REPEATED
		msg = descriptorpb.FieldDescriptorProto_TYPE_MESSAGE
		str = descriptorpb.FieldDescriptorProto_TYPE_STRING
	)

	key := field("id", 1, str, "", opt)
	key.Options = &descriptorpb.FieldOptions{}
	proto.SetExtension(key.Options, ormpb.E_Field, ormpb.FieldOptions_builder{Key: proto.Bool(true)}.Build())
	doc := field("doc", 3, msg, ".assettest.Doc", opt)
	doc.Options = &descriptorpb.FieldOptions{}
	proto.SetExtension(doc.Options, ormpb.E_Field, ormpb.FieldOptions_builder{Nullable: proto.Bool(true)}.Build())

	mopts := &descriptorpb.MessageOptions{}
	proto.SetExtension(mopts, ormpb.E_Message, &ormpb.MessageOptions{})
	fd, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("assettest/shelf.proto"),
		Package: proto.String("assettest"),
		Syntax:  proto.String("editions"),
		Edition: descriptorpb.Edition_EDITION_2023.Enum(),
		Dependency: []string{
			(&pdpb.Asset{}).ProtoReflect().Descriptor().ParentFile().Path(),
			ormpb.E_Field.TypeDescriptor().ParentFile().Path(),
		},
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: proto.String("Shelf"),
			Field: []*descriptorpb.FieldDescriptorProto{
				key,
				field("name", 2, str, "", opt),
				doc,
				field("files", 4, msg, ".payday.Asset", rep),
				field("named", 5, msg, ".assettest.Shelf.NamedEntry", rep),
			},
			NestedType: []*descriptorpb.DescriptorProto{{
				Name: proto.String("NamedEntry"),
				Field: []*descriptorpb.FieldDescriptorProto{
					field("key", 1, str, "", opt),
					field("value", 2, msg, ".assettest.Doc", opt),
				},
				Options: &descriptorpb.MessageOptions{MapEntry: proto.Bool(true)},
			}},
			Options: mopts,
		}, {
			Name: proto.String("Doc"),
			Field: []*descriptorpb.FieldDescriptorProto{
				field("title", 1, str, "", opt),
				field("file", 2, msg, ".payday.Asset", opt),
				field("pages", 3, msg, ".assettest.Page", rep),
			},
		}, {
			Name: proto.String("Page"),
			Field: []*descriptorpb.FieldDescriptorProto{
				field("file", 1, msg, ".payday.Asset", opt),
			},
		}},
	}, protoregistry.GlobalFiles)
	x.NoError(err)

	g := graph.NewGraph()
	x.NoError(graph.Parse(context.Background(), g, fd))
	e, ok := g.Entities[fd.Messages().Get(0).FullName()]
	x.True(ok)

	return e
}

// assetMsg is `a` as a document writes it.
func assetMsg(a *pdpb.Asset) patch.Value {
	ref := []patch.FieldValue{patch.F(patch.Name("digest"), patch.Str(a.GetRef().GetDigest()))}
	if a.GetRef().GetUrl() != "" {
		ref = append(ref, patch.F(patch.Name("url"), patch.Str(a.GetRef().GetUrl())))
	}
	if a.GetRef().GetSize() != 0 {
		ref = append(ref, patch.F(patch.Name("size"), patch.Int64(a.GetRef().GetSize())))
	}
	return patch.Msg(patch.F(patch.Name("ref"), patch.Msg(ref...)))
}

// docOf is a Doc with a file and a page for each of `pages`.
func docOf(file *pdpb.Asset, pages ...*pdpb.Asset) patch.Value {
	fs := []patch.FieldValue{patch.F(patch.Name("title"), patch.Str("a doc"))}
	if file != nil {
		fs = append(fs, patch.F(patch.Name("file"), assetMsg(file)))
	}
	ps := []patch.Value{}
	for _, p := range pages {
		ps = append(ps, patch.Msg(patch.F(patch.Name("file"), assetMsg(p))))
	}
	if len(ps) > 0 {
		fs = append(fs, patch.F(patch.Name("pages"), patch.List(ps...)))
	}
	return patch.Msg(fs...)
}

// written is the column `n` of the row a compiled `doc` writes, decoded.
func written(t *testing.T, e graph.Entity, doc *patchpb.Patch, n protoreflect.FieldNumber) protoreflect.Message {
	t.Helper()
	plan, err := ormpatch.Compile(e, doc)
	require.NoError(t, err)
	w, ok := plan.WriteTo(n)
	require.True(t, ok)
	row := dynamicpb.NewMessage(e.Descriptor())
	row.Set(e.Descriptor().Fields().ByNumber(n), w.Op.(ormpatch.SetColumn).Value)
	return row
}

// urls is the URL of every file `m` holds, in order.
func urls(m protoreflect.Message) []string {
	vs := []string{}
	_ = walkMessage(m, "", func(_ string, a protoreflect.Message, _ func(*pdpb.Asset)) error {
		vs = append(vs, asAsset(a).GetRef().GetUrl())
		return nil
	})
	return vs
}

func TestClaimIn(t *testing.T) {
	ctx := context.Background()
	e := shelfEntity(t)
	md := e.Descriptor()
	s := newStore(t, flob.NewMemStores(), Options{})
	tenant := newTenant()
	one := upload(t, s, tenant, []byte("one"))
	two := upload(t, s, tenant, []byte("two"))

	// row is a Shelf with every column holding files, built as a compiled
	// document's values are: over the descriptor.
	row := func(t *testing.T) *dynamicpb.Message {
		t.Helper()
		doc := patch.MustNewUntyped(
			patch.Target(patch.Name("doc")).Assign(docOf(
				pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Digest: one, Url: "https://elsewhere.example/", Size: 3}.Build()}.Build(),
				ref(two, 0), ref(one, 0))),
			patch.Target(patch.Name("files")).Assign(patch.List(assetMsg(ref(two, 0)), assetMsg(ref(two, 0)))),
			patch.Target(patch.Name("named")).Assign(patch.Map(
				patch.E(patch.MapStr("b"), docOf(ref(one, 0))),
				patch.E(patch.MapStr("a"), docOf(nil, ref(two, 0))),
			)),
		)
		plan, err := ormpatch.Compile(e, doc)
		require.NoError(t, err)
		m := dynamicpb.NewMessage(md)
		for _, w := range plan.Writes {
			m.Set(md.Fields().ByNumber(w.Prop.Number()), w.Op.(ormpatch.SetColumn).Value)
		}
		return m
	}
	claim := func(a *pdpb.Asset) (*pdpb.Asset, error) { return s.Claim(ctx, tenant, a) }

	t.Run("every file in every column is claimed in place", func(t *testing.T) {
		x := require.New(t)
		m := row(t)
		for _, name := range []protoreflect.Name{"doc", "files", "named"} {
			fd := md.Fields().ByName(name)
			x.True(Holds(m, fd), name)
			x.NoError(ClaimIn(m, fd, claim), name)
		}
		u1, u2 := s.URL(tenant, one), s.URL(tenant, two)
		x.Equal([]string{u1, u2, u1, u2, u2, u2, u1}, urls(m), "a file left as the request wrote it")

		var sizes []int64
		for a := range Within(m) {
			sizes = append(sizes, a.GetRef().GetSize())
		}
		x.Equal([]int64{3, 3, 3, 3, 3, 3, 3}, sizes, "the size is not the store's")
	})

	t.Run("a refusal is at the place of the file", func(t *testing.T) {
		never := string(flob.DigestFromBytes([]byte("never")))
		for _, tt := range []struct {
			field protoreflect.Name
			set   func(m *dynamicpb.Message)
			at    string
		}{{
			field: "doc",
			set: func(m *dynamicpb.Message) {
				pages := m.Get(md.Fields().ByName("doc")).Message().Mutable(md.Fields().ByName("doc").Message().Fields().ByName("pages")).List()
				p := pages.Get(1).Message()
				p.Set(p.Descriptor().Fields().ByName("file"), valueAs(p.NewField(p.Descriptor().Fields().ByName("file")), ref(never, 0)))
			},
			at: "doc.pages[1].file.ref.digest",
		}, {
			field: "files",
			set: func(m *dynamicpb.Message) {
				l := m.Mutable(md.Fields().ByName("files")).List()
				l.Set(1, valueAs(l.NewElement(), ref(never, 0)))
			},
			at: "files[1].ref.digest",
		}, {
			field: "named",
			set: func(m *dynamicpb.Message) {
				v := m.Mutable(md.Fields().ByName("named")).Map().Get(protoreflect.ValueOfString("b").MapKey()).Message()
				v.Set(v.Descriptor().Fields().ByName("file"), valueAs(v.NewField(v.Descriptor().Fields().ByName("file")), ref(never, 0)))
			},
			at: `named["b"].file.ref.digest`,
		}} {
			t.Run(string(tt.field), func(t *testing.T) {
				m := row(t)
				tt.set(m)
				code, field := violated(t, ClaimIn(m, md.Fields().ByName(tt.field), claim))
				require.Equal(t, codes.FailedPrecondition, code)
				require.Equal(t, tt.at, field)
			})
		}
	})

	// A file inside a column is found as one that is the column is: in the
	// row's tenant's namespace and nowhere else, so a row of another tenant
	// that names this one's files by digest is refused at each, as though
	// nobody had uploaded them.
	t.Run("a file of another tenant is refused at its place", func(t *testing.T) {
		other := newTenant()
		theirs := func(a *pdpb.Asset) (*pdpb.Asset, error) { return s.Claim(ctx, other, a) }
		for _, tt := range []struct {
			field protoreflect.Name
			at    string
		}{
			{"doc", "doc.file.ref.digest"},
			{"files", "files[0].ref.digest"},
			{"named", `named["a"].pages[0].file.ref.digest`},
		} {
			m := row(t)
			err := ClaimIn(m, md.Fields().ByName(tt.field), theirs)
			code, field := violated(t, err)
			require.Equal(t, codes.FailedPrecondition, code, tt.field)
			require.Equal(t, tt.at, field)
			require.Equal(t, "nothing was uploaded under this digest", pderr.Violations(err)[0].Why)
		}
		_, err := read(t, s, other, one)
		require.Equal(t, codes.NotFound, status.Code(err), "nothing came to the other tenant")
	})

	t.Run("a column with no file set holds none", func(t *testing.T) {
		x := require.New(t)
		m := dynamicpb.NewMessage(md)
		for _, name := range []protoreflect.Name{"doc", "files", "named", "name"} {
			x.False(Holds(m, md.Fields().ByName(name)), name)
		}
		d := m.Mutable(md.Fields().ByName("doc")).Message()
		d.Set(d.Descriptor().Fields().ByName("title"), protoreflect.ValueOfString("no file"))
		x.False(Holds(m, md.Fields().ByName("doc")))

		// An asset that is there and names nothing is one to claim -- and
		// to refuse, as one that is the column is.
		d.Set(d.Descriptor().Fields().ByName("file"), valueAs(d.NewField(d.Descriptor().Fields().ByName("file")), &pdpb.Asset{}))
		x.True(Holds(m, md.Fields().ByName("doc")))
		code, field := violated(t, ClaimIn(m, md.Fields().ByName("doc"), claim))
		x.Equal(codes.InvalidArgument, code)
		x.Equal("doc.file", field)
	})

	t.Run("within a generated asset is itself", func(t *testing.T) {
		a := ref(one, 0)
		got := slices.Collect(Within(a))
		require.Len(t, got, 1)
		require.Same(t, a, got[0])
		require.Empty(t, slices.Collect(Within(nil)))
		require.Empty(t, slices.Collect(Within((*pdpb.Asset)(nil))))
	})
}

func TestClaimPatchOfAColumnThatHoldsFiles(t *testing.T) {
	ctx := context.Background()
	e := shelfEntity(t)
	s := newStore(t, flob.NewMemStores(), Options{})
	tenant := newTenant()
	one := upload(t, s, tenant, []byte("one"))
	two := upload(t, s, tenant, []byte("two"))

	asked := 0
	of := func(context.Context) (pdid.Id, error) {
		asked++
		return tenant, nil
	}
	claim := func(t *testing.T, doc *patchpb.Patch, n protoreflect.FieldNumber) (*patchpb.Patch, error) {
		t.Helper()
		plan, err := ormpatch.Compile(e, doc)
		require.NoError(t, err)
		asked = 0
		return s.ClaimPatch(ctx, doc, plan, n, of)
	}

	t.Run("a whole column is claimed, and written in a copy", func(t *testing.T) {
		x := require.New(t)
		forged := pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Digest: one, Url: "https://elsewhere.example/"}.Build()}.Build()
		doc := patch.MustNewUntyped(
			patch.Target(patch.Name("name")).Assign(patch.Str("x")),
			patch.Target(patch.Name("doc")).Assign(docOf(forged, ref(two, 0), ref(two, 0))),
		)
		before := proto.Clone(doc)

		out, err := claim(t, doc, 3)
		x.NoError(err)
		x.True(proto.Equal(before, doc), "the document it was given was changed")
		x.Equal(1, asked)
		u1, u2 := s.URL(tenant, one), s.URL(tenant, two)
		x.Equal([]string{u1, u2, u2}, urls(written(t, e, out, 3)))
		x.Equal("x", written(t, e, out, 2).Get(e.Descriptor().Fields().ByNumber(2)).String(), "the rest of the document was lost")

		out, err = claim(t, patch.MustNewUntyped(patch.Target(patch.Name("files")).Assign(patch.List(assetMsg(forged), assetMsg(ref(one, 0))))), 4)
		x.NoError(err)
		x.Equal([]string{u1, u1}, urls(written(t, e, out, 4)))

		out, err = claim(t, patch.MustNewUntyped(patch.Target(patch.Name("named")).Assign(patch.Map(patch.E(patch.MapStr("k"), docOf(forged))))), 5)
		x.NoError(err)
		x.Equal([]string{u1}, urls(written(t, e, out, 5)))
	})

	t.Run("a refusal is at the place of the file", func(t *testing.T) {
		never := ref(string(flob.DigestFromBytes([]byte("never"))), 0)
		_, err := claim(t, patch.MustNewUntyped(patch.Target(patch.Name("doc")).Assign(docOf(ref(one, 0), ref(two, 0), never))), 3)
		code, field := violated(t, err)
		require.Equal(t, codes.FailedPrecondition, code)
		require.Equal(t, "doc.pages[1].file.ref.digest", field)

		_, err = claim(t, patch.MustNewUntyped(patch.Target(patch.Name("files")).Assign(patch.List(assetMsg(ref(one, 999))))), 4)
		code, field = violated(t, err)
		require.Equal(t, codes.InvalidArgument, code)
		require.Equal(t, "files[0].ref.size", field)
	})

	t.Run("a value with no file, and a clear, are passed as they are", func(t *testing.T) {
		for n, doc := range map[protoreflect.FieldNumber]*patchpb.Patch{
			3: patch.MustNewUntyped(patch.Target(patch.Name("doc")).Assign(docOf(nil))),
			4: patch.MustNewUntyped(patch.Target(patch.Name("files")).Remove()),
			5: patch.MustNewUntyped(patch.Target(patch.Name("named")).Remove()),
		} {
			out, err := claim(t, doc, n)
			require.NoError(t, err, n)
			require.Same(t, doc, out, n)
			require.Zero(t, asked, n)
		}
		doc := patch.MustNewUntyped(patch.Target(patch.Name("doc")).Remove())
		out, err := claim(t, doc, 3)
		require.NoError(t, err)
		require.Same(t, doc, out)
	})

	t.Run("a write inside the column is refused, whatever it holds", func(t *testing.T) {
		for what, tt := range map[string]struct {
			n   protoreflect.FieldNumber
			doc *patchpb.Patch
		}{
			"an append": {4, patch.MustNewUntyped(
				patch.Target(patch.Append()).In(patch.Name("files")).Insert(assetMsg(ref(one, 0))))},
			"an append with no file": {4, patch.MustNewUntyped(
				patch.Container().In(patch.Name("files")).Insert(patch.List(patch.Msg())))},
			"a nest": {4, patch.MustNewUntyped(
				patch.Target(patch.Name("files")).Nest(patch.Target(patch.Index(0)).Assign(assetMsg(ref(one, 0)))))},
			"an element set": {4, patch.MustNewUntyped(
				patch.Target(patch.Index(0)).In(patch.Name("files")).Assign(assetMsg(ref(one, 0))))},
			"an element removed": {4, patch.MustNewUntyped(
				patch.Target(patch.Index(0)).In(patch.Name("files")).Remove())},
			"a key set with no file": {5, patch.MustNewUntyped(
				patch.Target(patch.MapStr("k")).In(patch.Name("named")).Assign(docOf(nil)))},
			"a key removed": {5, patch.MustNewUntyped(
				patch.Target(patch.MapStr("k")).In(patch.Name("named")).Remove())},
			"written twice": {4, patch.MustNewUntyped(
				patch.Target(patch.Name("files")).Assign(patch.List(assetMsg(ref(one, 0)))),
				patch.Target(patch.Name("files")).Assign(patch.List(assetMsg(ref(two, 0)))))},
			"written with another column in its entry": {3, patch.MustNewUntyped(
				patch.Target(patch.Name("doc"), patch.Name("name")).Remove())},
			"removed and then set": {4, patch.MustNewUntyped(
				patch.Target(patch.Name("files")).Remove(),
				patch.Target(patch.Name("files")).Assign(patch.List(assetMsg(ref(one, 0)))))},
		} {
			t.Run(what, func(t *testing.T) {
				plan, err := ormpatch.Compile(e, tt.doc)
				if err != nil {
					t.Skipf("the engine refuses it itself: %v", err)
				}
				asked = 0
				out, err := s.ClaimPatch(ctx, tt.doc, plan, tt.n, of)
				require.Equal(t, codes.Unimplemented, status.Code(err), err)
				require.Contains(t, status.Convert(err).Message(), "set the whole field")
				require.Nil(t, out)
				require.Zero(t, asked, "a refused document asked for the tenant")
			})
		}
	})
}
