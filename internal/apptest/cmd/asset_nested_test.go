package cmd_test

import (
	"net/http"
	"testing"

	"github.com/lesomnus/flob"
	"github.com/lesomnus/protobuf-patch/patch"
	"github.com/lesomnus/z"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/lesomnus/payday/asset"
	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdpb"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/cmd"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// A file inside a column, claimed by the gate as a write sets the column
// (payday#510): `Robot.picture` a message with a file and a list of variants
// each with a file of its own, `Robot.photos` a list of files and
// `Robot.sheets` a map of them. Each test is the one in asset_test.go of a
// file that is the column, written of a file inside one, so that the two read
// side by side; what is only here is the write inside a column, which is
// refused.

// image is a variant of a picture with `file` as its file.
func image(file *pdpb.Asset, width uint32) *app.Picture_Image {
	return app.Picture_Image_builder{File: file, Width: width, Height: width}.Build()
}

// picture is a picture of `original`, with a variant of each of `variants`.
func picture(original *pdpb.Asset, variants ...*pdpb.Asset) *app.Picture {
	vs := []*app.Picture_Image{}
	for i, v := range variants {
		vs = append(vs, image(v, uint32(128<<i)))
	}

	return app.Picture_builder{Original: image(original, 1024), Caption: "the robot", Variants: vs}.Build()
}

// nestedFiles is every file `v` holds inside its columns, in the order the gate
// claims them: the picture's original and variants, the photos, the sheets by
// key.
func nestedFiles(v *app.Robot) []*pdpb.Asset {
	vs := []*pdpb.Asset{}
	for _, m := range []proto.Message{v.GetPicture()} {
		for a := range asset.Within(m) {
			vs = append(vs, a)
		}
	}
	vs = append(vs, v.GetPhotos()...)
	for _, k := range []string{"back", "front"} {
		if a, ok := v.GetSheets()[k]; ok {
			vs = append(vs, a)
		}
	}

	return vs
}

// TestAFileInsideAColumnGoesUpIsWrittenOnARowAndComesDown: the round of
// [TestAFileGoesUpIsWrittenOnARowAndComesDown], of files inside the columns.
// Each is read back with the size and the URL the server wrote -- not the URL
// or the size the request said, which the caller's message still holds -- and
// downloads by that URL; the caption beside them is as it was written.
func TestAFileInsideAColumnGoesUpIsWrittenOnARowAndComesDown(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	original := fileOf(t, b, "the original, uncropped", "")
	original.GetRef().SetUrl("https://elsewhere.example/original.png")
	original.SetName("original.png")
	small := fileOf(t, b, "a small variant", "")
	small.GetRef().SetUrl("https://elsewhere.example/small.png")
	large := fileOf(t, b, "a large variant", "")
	photo := fileOf(t, b, "a photo", "")
	sheet := fileOf(t, b, "a sheet", "")
	sheet.GetRef().SetUrl("https://elsewhere.example/sheet.pdf")
	req := app.RobotAddRequest_builder{
		Tenant:  app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Alias:   "arm-01",
		Picture: picture(original, small, large),
		Photos:  []*pdpb.Asset{photo, photo},
		Sheets:  map[string]*pdpb.Asset{"front": sheet},
	}.Build()
	before := proto.Clone(req)

	robots := app.NewRobotServiceClient(b.dialed(t, ctx))
	v, err := robots.Add(b.travels(ctx), req)
	x.NoError(err)
	x.True(proto.Equal(before, req), "the caller's request was changed")

	got, err := robots.Get(b.travels(ctx), app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: v.GetId()}.Build()}.Build())
	x.NoError(err)
	x.Equal("the robot", got.GetPicture().GetCaption())
	x.EqualValues(128, got.GetPicture().GetVariants()[0].GetWidth())
	x.Equal("original.png", got.GetPicture().GetOriginal().GetFile().GetName())

	sent := []*pdpb.Asset{original, small, large, photo, photo, sheet}
	contents := []string{"the original, uncropped", "a small variant", "a large variant", "a photo", "a photo", "a sheet"}
	files := nestedFiles(got)
	x.Len(files, len(sent))
	for i, a := range files {
		x.Equal(sent[i].GetRef().GetDigest(), a.GetRef().GetDigest(), i)
		x.EqualValues(len(contents[i]), a.GetRef().GetSize(), i)
		x.Equal(b.Assets.URL(b.Tenant, sent[i].GetRef().GetDigest()), a.GetRef().GetUrl(), "the row keeps a URL the server did not write, at %d", i)

		res, body := send(t, b.serving(t), http.MethodGet, a.GetRef().GetUrl(), nil, "@acme/admin")
		x.Equal(http.StatusOK, res.StatusCode, body)
		x.Equal(contents[i], body)
	}

	// A size the request says is held to the store's, wherever in the
	// column it is said.
	wrong := fileOf(t, b, "a large variant", "")
	wrong.GetRef().SetSize(int64(len("a large variant")) + 1)
	_, err = robots.Add(b.travels(ctx), app.RobotAddRequest_builder{
		Tenant:  app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Alias:   "arm-02",
		Picture: picture(original, small, wrong),
	}.Build())
	x.Equal(codes.InvalidArgument, status.Code(err), err)
	x.Equal([]string{"picture.variants[1].file.ref.size"}, violated(err))
}

// TestAFileNobodyUploadedInsideAColumnIsRefusedAtItsPlace: a digest the
// store holds nowhere is FailedPrecondition, at the place of the file in the
// column, and nothing is stored: the alias the refused row would have taken
// is free.
func TestAFileNobodyUploadedInsideAColumnIsRefusedAtItsPlace(t *testing.T) {
	b, ctx := build(t)
	as := b.as(ctx)
	tenant := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()
	held := uploadedFor(t, b, ctx, b.Tenant, "a file that is there")

	for _, tt := range []struct {
		req *app.RobotAddRequest
		at  string
	}{{
		req: app.RobotAddRequest_builder{Picture: picture(nowhere("an original never uploaded"), held)}.Build(),
		at:  "picture.original.file.ref.digest",
	}, {
		req: app.RobotAddRequest_builder{Picture: picture(held, held, nowhere("a variant never uploaded"))}.Build(),
		at:  "picture.variants[1].file.ref.digest",
	}, {
		req: app.RobotAddRequest_builder{Photos: []*pdpb.Asset{held, nowhere("a photo never uploaded")}}.Build(),
		at:  "photos[1].ref.digest",
	}, {
		req: app.RobotAddRequest_builder{Sheets: map[string]*pdpb.Asset{"front": held, "back": nowhere("a sheet never uploaded")}}.Build(),
		at:  `sheets["back"].ref.digest`,
	}} {
		t.Run(tt.at, func(t *testing.T) {
			x := require.New(t)
			tt.req.SetTenant(tenant)
			tt.req.SetAlias("arm-refused")
			_, err := b.Walled.Robot().Add(as, tt.req)
			x.Equal(codes.FailedPrecondition, status.Code(err), err)
			x.Equal([]string{tt.at}, violated(err))

			v, err := b.Walled.Robot().Add(as, app.RobotAddRequest_builder{Tenant: tenant, Alias: "arm-refused"}.Build())
			x.NoError(err, "the refused write stored a row")
			_, err = b.Ungated.Robot().Erase(ctx, app.RobotRef_builder{Id: v.GetId()}.Build())
			x.NoError(err)
		})
	}
}

// TestAFileInsideAColumnIsTheRowsTenants: [TestAFileOfAnotherTenantIsNotClaimedByItsDigest]
// and [TestACallerOfSeveralTenantsClaimsInTheRowsTenant] of a file inside a
// column. A caller of two tenants writing a row of the other has every file in
// it claimed in the other's namespace, on an Add and on a Patch, whose tenant
// is read from the row; one uploaded for the caller's own is refused at its
// place, as one nobody uploaded is; and a caller of one tenant cannot reach a
// row of another to claim anything through.
func TestAFileInsideAColumnIsTheRowsTenants(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	other := b.another(t, ctx, "other")
	both := frame.Into(ctx, frame.New(b.Holder, b.Tenant, frame.Whole()).WithScope(frame.Only(b.Tenant, other)))

	mine := uploadedFor(t, b, ctx, b.Tenant, "for acme")
	theirs := uploadedFor(t, b, ctx, other, "for other")
	url := func(a *pdpb.Asset) string { return b.Assets.URL(other, a.GetRef().GetDigest()) }

	_, err := b.Walled.Robot().Add(both, app.RobotAddRequest_builder{
		Tenant:  app.TenantRef_builder{Id: other.Bytes()}.Build(),
		Alias:   "arm-01",
		Picture: picture(theirs, theirs),
		Photos:  []*pdpb.Asset{mine},
	}.Build())
	x.Equal(codes.FailedPrecondition, status.Code(err), err)
	x.Equal([]string{"photos[0].ref.digest"}, violated(err), "uploaded for the caller's own tenant")

	uploadedFor(t, b, ctx, other, "for acme")
	v, err := b.Walled.Robot().Add(both, app.RobotAddRequest_builder{
		Tenant:  app.TenantRef_builder{Id: other.Bytes()}.Build(),
		Alias:   "arm-01",
		Picture: picture(theirs, mine),
		Photos:  []*pdpb.Asset{mine},
	}.Build())
	x.NoError(err, "uploaded for the row's")
	x.Equal([]string{url(theirs), url(mine), url(mine)}, urlsOf(nestedFiles(v)), "a file of the caller's tenant was claimed in the caller's")

	again := uploadedFor(t, b, ctx, b.Tenant, "for acme, again")
	_, err = b.Walled.Robot().Patch(both, app.RobotPatchRequest_builder{
		Ref:              app.RobotRef_builder{Id: v.GetId()}.Build(),
		Picture:          picture(again),
		DateUpdatedForce: z.Ptr(true),
	}.Build())
	x.Equal(codes.FailedPrecondition, status.Code(err), err)
	x.Equal([]string{"picture.original.file.ref.digest"}, violated(err))
	uploadedFor(t, b, ctx, other, "for acme, again")
	v, err = b.Walled.Robot().Patch(both, app.RobotPatchRequest_builder{
		Ref:              app.RobotRef_builder{Id: v.GetId()}.Build(),
		Picture:          picture(again),
		DateUpdatedForce: z.Ptr(true),
	}.Build())
	x.NoError(err)
	x.Equal([]string{url(again), url(mine)}, urlsOf(nestedFiles(v)))

	// Of one tenant, a row of the other is not there to write.
	_, err = b.Walled.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{
		Ref:              app.RobotRef_builder{Id: v.GetId()}.Build(),
		Picture:          picture(mine),
		DateUpdatedForce: z.Ptr(true),
	}.Build())
	x.Equal(codes.NotFound, status.Code(err), err)
	_, err = b.Walled.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{
		Tenant:  app.TenantRef_builder{Id: other.Bytes()}.Build(),
		Alias:   "arm-02",
		Picture: picture(mine),
	}.Build())
	x.Equal(codes.NotFound, status.Code(err), err)
}

// urlsOf is the URL of each of `vs`.
func urlsOf(vs []*pdpb.Asset) []string {
	us := []string{}
	for _, a := range vs {
		us = append(us, a.GetRef().GetUrl())
	}

	return us
}

// TestAPatchClaimsTheWholeColumnItWrites: [TestAPatchClaimsWhatItWritesAndTouchesNothingElse]
// of a column that holds files. A Patch writes a field whole, and every file
// in it is claimed; a `_null` clears and a field not mentioned stays, and
// neither asks the store anything; a column with no file in it asks nothing
// either.
func TestAPatchClaimsTheWholeColumnItWrites(t *testing.T) {
	x := require.New(t)
	stores := &counted{Stores: flob.NewMemStores()}
	b, ctx := buildFrom(t, cmd.Config{
		Db:          dbOf(t),
		Watch:       config.WatchConfig{Broker: config.BrokerMemory},
		AssetStores: stores,
	})
	as := b.as(ctx)

	v, err := b.Walled.Robot().Add(as, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Alias:  "arm-01",
	}.Build())
	x.NoError(err)
	ref := app.RobotRef_builder{Id: v.GetId()}.Build()

	one := uploadedFor(t, b, ctx, b.Tenant, "one")
	two := uploadedFor(t, b, ctx, b.Tenant, "two")
	v, err = b.Walled.Robot().Patch(as, app.RobotPatchRequest_builder{
		Ref:              ref,
		Picture:          picture(one, two, one),
		Photos:           []*pdpb.Asset{two},
		Sheets:           map[string]*pdpb.Asset{"front": one},
		DateUpdatedForce: z.Ptr(true),
	}.Build())
	x.NoError(err)
	u1, u2 := b.Assets.URL(b.Tenant, one.GetRef().GetDigest()), b.Assets.URL(b.Tenant, two.GetRef().GetDigest())
	x.Equal([]string{u1, u2, u1, u2, u1}, urlsOf(nestedFiles(v)))

	n := stores.n.Load()
	v, err = b.Walled.Robot().Patch(as, app.RobotPatchRequest_builder{
		Ref:              ref,
		Alias:            z.Ptr("arm-02"),
		DateUpdatedForce: z.Ptr(true),
	}.Build())
	x.NoError(err)
	x.Equal(n, stores.n.Load(), "a Patch that does not mention the columns asked the store")
	x.Len(nestedFiles(v), 5)

	v, err = b.Walled.Robot().Patch(as, app.RobotPatchRequest_builder{
		Ref:              ref,
		Picture:          app.Picture_builder{Caption: "no file at all"}.Build(),
		DateUpdatedForce: z.Ptr(true),
	}.Build())
	x.NoError(err)
	x.Equal(n, stores.n.Load(), "a column with no file in it asked the store")
	x.Equal("no file at all", v.GetPicture().GetCaption())

	// Cleared, with a value beside it that names nothing: the clear wins,
	// and nothing is claimed of the value.
	v, err = b.Walled.Robot().Patch(as, app.RobotPatchRequest_builder{
		Ref:              ref,
		Picture:          picture(pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Digest: "sha256:none"}.Build()}.Build()),
		PictureNull:      z.Ptr(true),
		DateUpdatedForce: z.Ptr(true),
	}.Build())
	x.NoError(err)
	x.Equal(n, stores.n.Load(), "a Patch that clears the column asked the store")
	x.False(v.HasPicture())

	// And one that names a file nobody uploaded is refused at it.
	_, err = b.Walled.Robot().Patch(as, app.RobotPatchRequest_builder{
		Ref:              ref,
		Photos:           []*pdpb.Asset{one, nowhere("never")},
		DateUpdatedForce: z.Ptr(true),
	}.Build())
	x.Equal(codes.FailedPrecondition, status.Code(err), err)
	x.Equal([]string{"photos[1].ref.digest"}, violated(err))
}

// assetValue is `a` as a document writes it, a URL it says among it.
func assetValue(a *pdpb.Asset) patch.Value {
	return patch.Msg(
		patch.F(patch.Name("ref"), patch.Msg(
			patch.F(patch.Name("digest"), patch.Str(a.GetRef().GetDigest())),
			patch.F(patch.Name("url"), patch.Str(a.GetRef().GetUrl())),
		)),
		patch.F(patch.Name("name"), patch.Str(a.GetName())),
	)
}

// pictureValue is [picture] as a document writes it.
func pictureValue(original *pdpb.Asset, variants ...*pdpb.Asset) patch.Value {
	vs := []patch.Value{}
	for _, v := range variants {
		vs = append(vs, patch.Msg(patch.F(patch.Name("file"), assetValue(v))))
	}

	return patch.Msg(
		patch.F(patch.Name("original"), patch.Msg(patch.F(patch.Name("file"), assetValue(original)))),
		patch.F(patch.Name("caption"), patch.Str("applied")),
		patch.F(patch.Name("variants"), patch.List(vs...)),
	)
}

// TestAnApplyWritesTheColumnItClaimed: [TestAnApplyWritesTheFileItClaimed]
// of a column that holds files. A document that sets the column is claimed
// file by file, and what is stored -- and what the trail records the
// document as -- is the files the claims answered.
func TestAnApplyWritesTheColumnItClaimed(t *testing.T) {
	x := require.New(t)
	b, ctx := keeping(t, "value")
	as := b.as(ctx)

	v, err := b.Walled.Robot().Add(as, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Alias:  "arm-01",
	}.Build())
	x.NoError(err)
	ref := app.RobotRef_builder{Id: v.GetId()}.Build()

	a := uploadedFor(t, b, ctx, b.Tenant, "the original, applied")
	a.GetRef().SetUrl("https://elsewhere.example/original.png")
	a.SetName("original.png")
	c := uploadedFor(t, b, ctx, b.Tenant, "a variant, applied")
	doc := patch.MustNewUntyped(
		patch.Target(patch.Name("picture")).Assign(pictureValue(a, c, a)),
		patch.Target(patch.Name("photos")).Assign(patch.List(assetValue(c))),
		patch.Target(patch.Name("sheets")).Assign(patch.Map(patch.E(patch.MapStr("front"), assetValue(a)))),
	)
	before := proto.Clone(doc)

	v, err = b.Walled.Robot().Apply(as, app.RobotApplyRequest_builder{Ref: ref, Patch: doc}.Build())
	x.NoError(err)
	x.True(proto.Equal(before, doc), "the caller's document was changed")
	ua, uc := b.Assets.URL(b.Tenant, a.GetRef().GetDigest()), b.Assets.URL(b.Tenant, c.GetRef().GetDigest())
	x.Equal([]string{ua, uc, ua, uc, ua}, urlsOf(nestedFiles(v)))
	x.EqualValues(len("the original, applied"), v.GetPicture().GetOriginal().GetFile().GetRef().GetSize())
	x.Equal("original.png", v.GetPicture().GetOriginal().GetFile().GetName())
	x.Equal("applied", v.GetPicture().GetCaption())

	rows := b.trailOf(t, ctx, v.GetId())
	last := rows[len(rows)-1]
	x.Equal(app.RobotService_Apply_FullMethodName, last.Action)
	x.Equal([]string{ua, uc, ua, uc, ua}, urlsOf(nestedFiles(applied(t, last))), "the trail records a document the server did not store")
	x.NotContains(string(last.Patch), "elsewhere.example")

	// A file nobody uploaded is refused at its place.
	_, err = b.Walled.Robot().Apply(as, app.RobotApplyRequest_builder{
		Ref:   ref,
		Patch: patch.MustNewUntyped(patch.Target(patch.Name("picture")).Assign(pictureValue(a, c, nowhere("never")))),
	}.Build())
	x.Equal(codes.FailedPrecondition, status.Code(err), err)
	x.Equal([]string{"picture.variants[1].file.ref.digest"}, violated(err))

	// And a clear is passed as it is, of a message and of a list.
	v, err = b.Walled.Robot().Apply(as, app.RobotApplyRequest_builder{
		Ref: ref,
		Patch: patch.MustNewUntyped(
			patch.Target(patch.Name("picture")).Remove(),
			patch.Target(patch.Name("photos")).Remove(),
		),
	}.Build())
	x.NoError(err)
	x.False(v.HasPicture())
	x.Empty(v.GetPhotos())
	x.Len(v.GetSheets(), 1)
}

// TestAWriteInsideAColumnThatHoldsFilesIsRefused: a column that holds files
// is written whole. A document that writes inside one -- an element of a
// list, a key of a map, an append, a nest -- or writes it twice is refused
// Unimplemented, saying to set the whole field, and the row is as it was. A
// write that holds no file is refused the same: what is refused is the
// column, which can hold one.
func TestAWriteInsideAColumnThatHoldsFilesIsRefused(t *testing.T) {
	b, ctx := build(t)
	as := b.as(ctx)
	one := uploadedFor(t, b, ctx, b.Tenant, "one")
	two := uploadedFor(t, b, ctx, b.Tenant, "two")

	v, err := b.Walled.Robot().Add(as, app.RobotAddRequest_builder{
		Tenant:  app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Alias:   "arm-01",
		Picture: picture(one, two),
		Photos:  []*pdpb.Asset{one, two},
		Sheets:  map[string]*pdpb.Asset{"front": one},
	}.Build())
	require.NoError(t, err)
	ref := app.RobotRef_builder{Id: v.GetId()}.Build()
	was, err := b.Ungated.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: ref}.Build())
	require.NoError(t, err)

	for what, doc := range map[string]ops{
		"an element of a list set":          {patch.Target(patch.Index(0)).In(patch.Name("photos")).Assign(assetValue(nowhere("never")))},
		"an element of a list removed":      {patch.Target(patch.Index(0)).In(patch.Name("photos")).Remove()},
		"an append":                         {patch.Target(patch.Append()).In(patch.Name("photos")).Insert(assetValue(two))},
		"a nest":                            {patch.Target(patch.Name("photos")).Nest(patch.Target(patch.Index(1)).Assign(assetValue(one)))},
		"a key of a map set":                {patch.Target(patch.MapStr("back")).In(patch.Name("sheets")).Assign(assetValue(two))},
		"a key of a map removed":            {patch.Target(patch.MapStr("front")).In(patch.Name("sheets")).Remove()},
		"the list emptied by its container": {patch.Container().In(patch.Name("photos")).Remove()},
		"written twice": {
			patch.Target(patch.Name("photos")).Assign(patch.List(assetValue(one))),
			patch.Target(patch.Name("photos")).Assign(patch.List(assetValue(two))),
		},
		"written with another column in its entry": {patch.Target(patch.Name("picture"), patch.Name("date_attested")).Remove()},
	} {
		t.Run(what, func(t *testing.T) {
			x := require.New(t)
			_, err := b.Walled.Robot().Apply(as, app.RobotApplyRequest_builder{
				Ref:   ref,
				Patch: patch.MustNewUntyped(doc[0], doc[1:]...),
			}.Build())
			x.Equal(codes.Unimplemented, status.Code(err), err)
			x.Contains(status.Convert(err).Message(), "set the whole field")

			now, err := b.Ungated.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: ref}.Build())
			x.NoError(err)
			for _, f := range [][2]proto.Message{
				{was.GetPicture(), now.GetPicture()},
				{app.Robot_builder{Photos: was.GetPhotos(), Sheets: was.GetSheets()}.Build(), app.Robot_builder{Photos: now.GetPhotos(), Sheets: now.GetSheets()}.Build()},
			} {
				x.True(proto.Equal(f[0], f[1]), "a refused document changed the row")
			}
		})
	}
}

// ops is the entries of a document, for a table of them.
type ops = []patch.Op

// TestAnAddManyRefusalSaysWhichItemAndWhereInTheColumn: [TestAnAddManyRefusalSaysWhichItemAndWhichField]
// of a file inside a column: each item is claimed as an Add is, and the
// refusal of one names its place in the request and in the column.
func TestAnAddManyRefusalSaysWhichItemAndWhereInTheColumn(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	tenant := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()
	one := uploadedFor(t, b, ctx, b.Tenant, "one")
	three := uploadedFor(t, b, ctx, b.Tenant, "three")

	vs, err := b.Walled.Robot().AddMany(b.as(ctx), app.RobotAddManyRequest_builder{
		Items: []*app.RobotAddRequest{
			app.RobotAddRequest_builder{Tenant: tenant, Alias: "arm-01", Picture: picture(one, one)}.Build(),
			app.RobotAddRequest_builder{Tenant: tenant, Alias: "arm-02"}.Build(),
			app.RobotAddRequest_builder{Tenant: tenant, Alias: "arm-03", Photos: []*pdpb.Asset{three}}.Build(),
		},
	}.Build())
	x.NoError(err)
	x.Len(vs.GetItems(), 3)
	u1 := b.Assets.URL(b.Tenant, one.GetRef().GetDigest())
	x.Equal([]string{u1, u1}, urlsOf(nestedFiles(vs.GetItems()[0])))
	x.Empty(nestedFiles(vs.GetItems()[1]))
	x.Equal([]string{b.Assets.URL(b.Tenant, three.GetRef().GetDigest())}, urlsOf(nestedFiles(vs.GetItems()[2])))

	_, err = b.Walled.Robot().AddMany(b.as(ctx), app.RobotAddManyRequest_builder{
		Items: []*app.RobotAddRequest{
			app.RobotAddRequest_builder{Tenant: tenant, Alias: "arm-04", Picture: picture(one)}.Build(),
			app.RobotAddRequest_builder{Tenant: tenant, Alias: "arm-05", Picture: picture(one, one, nowhere("five, never uploaded"))}.Build(),
		},
	}.Build())
	x.Equal(codes.FailedPrecondition, status.Code(err), err)
	x.Equal([]string{"items[1].picture.variants[1].file.ref.digest"}, violated(err))
	_, err = b.Walled.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{Tenant: tenant, Alias: "arm-04"}.Build())
	x.NoError(err, "an AddMany refused stored an item of it")
}

// TestAWriteBehindTheGateIsNotClaimedInsideAColumn: [TestAWriteBehindTheGateIsNotClaimed]
// of a file inside a column: the deployment's own write is stored as it was
// written, and claims its files itself.
func TestAWriteBehindTheGateIsNotClaimedInsideAColumn(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	a := uploadedFor(t, b, ctx, b.Tenant, "written behind the gate")
	v, err := b.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{
		Tenant:  app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Alias:   "arm-01",
		Picture: picture(a),
	}.Build())
	x.NoError(err)
	x.Empty(v.GetPicture().GetOriginal().GetFile().GetRef().GetUrl(), "a write that did not pass the gate was claimed")
}

// TestEraseNowCountsEveryFileInsideAColumn: [TestEraseNowPassesOverWhatARowRefersTo]
// of files inside columns. Every place of a column that holds a file is a
// reference -- two places of one document, and two rows, that hold the same
// file among them -- and a row erased softly holds its files still. A file
// is erased once nothing refers to it, and not before.
func TestEraseNowCountsEveryFileInsideAColumn(t *testing.T) {
	x := require.New(t)
	k := keeping416(t)
	as := k.as(k.ctx)
	tenant := app.TenantRef_builder{Id: k.Tenant.Bytes()}.Build()
	file := func(content string) (*pdpb.Asset, string) {
		a := uploadedFor(t, k.built, k.ctx, k.Tenant, content)
		return a, a.GetRef().GetDigest()
	}
	original, dOriginal := file("an original")
	twice, dTwice := file("a variant twice in one picture")
	shared, dShared := file("a photo two robots have")
	sheet, dSheet := file("a sheet")
	erased, dErased := file("the picture of a robot erased softly")
	_, dLoose := file("claimed, and on no row")
	_, err := k.Assets.Claim(k.ctx, k.Tenant, pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Digest: dLoose}.Build()}.Build())
	x.NoError(err)

	add := func(alias string, req *app.RobotAddRequest) *app.Robot {
		req.SetTenant(tenant)
		req.SetAlias(alias)
		v, err := k.Walled.Robot().Add(as, req)
		x.NoError(err)
		return v
	}
	a := add("arm-a", app.RobotAddRequest_builder{
		Picture: picture(original, twice, twice),
		Sheets:  map[string]*pdpb.Asset{"front": sheet, "back": original},
	}.Build())
	bb := add("arm-b", app.RobotAddRequest_builder{Photos: []*pdpb.Asset{shared}}.Build())
	c := add("arm-c", app.RobotAddRequest_builder{Photos: []*pdpb.Asset{shared, shared}}.Build())
	gone := add("arm-gone", app.RobotAddRequest_builder{Picture: picture(erased)}.Build())
	_, err = k.Walled.Robot().Erase(as, app.RobotRef_builder{Id: gone.GetId()}.Build())
	x.NoError(err)

	counts := map[string]int{}
	for r, err := range pd.AssetRefs(k.ctx, k.Ent) {
		x.NoError(err)
		x.Equal(k.Tenant, r.Tenant)
		counts[r.Digest]++
	}
	x.Equal(map[string]int{dOriginal: 2, dTwice: 2, dShared: 3, dSheet: 1, dErased: 1}, counts)

	all := []string{dOriginal, dTwice, dShared, dSheet, dErased, dLoose}
	gotErased, kept, err := pd.AssetErase(k.ctx, k.Ent, k.Assets, k.Tenant, all)
	x.NoError(err)
	x.Equal([]string{dLoose}, gotErased)
	x.Equal([]string{dOriginal, dTwice, dShared, dSheet, dErased}, kept)
	for _, d := range kept {
		x.True(k.downloaded(t, k.Tenant, d), "erased while a row refers to it")
	}

	// The picture let go of: its variants are referred to by nothing, and its
	// original still by the map beside it. The photo let go of by one robot is
	// the other's still.
	patched := func(v *app.Robot, req *app.RobotPatchRequest) {
		req.SetRef(app.RobotRef_builder{Id: v.GetId()}.Build())
		req.SetDateUpdatedForce(true)
		_, err := k.Walled.Robot().Patch(as, req)
		x.NoError(err)
	}
	patched(a, app.RobotPatchRequest_builder{PictureNull: z.Ptr(true)}.Build())
	patched(bb, app.RobotPatchRequest_builder{Photos: []*pdpb.Asset{sheet}}.Build())

	gotErased, kept, err = pd.AssetErase(k.ctx, k.Ent, k.Assets, k.Tenant, []string{dOriginal, dTwice, dShared})
	x.NoError(err)
	x.Equal([]string{dTwice}, gotErased)
	x.Equal([]string{dOriginal, dShared}, kept)
	x.False(k.downloaded(t, k.Tenant, dTwice))

	patched(c, app.RobotPatchRequest_builder{Photos: []*pdpb.Asset{sheet}}.Build())
	gotErased, kept, err = pd.AssetErase(k.ctx, k.Ent, k.Assets, k.Tenant, []string{dShared, dSheet})
	x.NoError(err)
	x.Equal([]string{dShared}, gotErased, "a file the last row let go of was kept")
	x.Equal([]string{dSheet}, kept)
	x.False(k.downloaded(t, k.Tenant, dShared))
	x.True(k.downloaded(t, k.Tenant, dSheet))
}
