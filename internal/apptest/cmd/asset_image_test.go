package cmd_test

import (
	"testing"

	"github.com/lesomnus/protobuf-patch/patch"
	"github.com/lesomnus/z"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/lesomnus/payday/pdpb"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// payday's own `EditableImage` (payday#499), declared on `Robot.portrait` as
// an app declares it: imported from `payday/image.proto`, not written by the
// app. asset_nested_test.go proves the claim of a file inside a column against
// `Robot.picture`, a message of the app's; these prove the message payday
// ships goes through the same claim -- each file claimed where it is, the
// numbers beside them kept as written, the field written whole -- and leave
// the rest to that file.

// shot is a file of a portrait with its size.
func shot(file *pdpb.Asset, width, height uint32) *pdpb.Image {
	return pdpb.Image_builder{File: file, Width: width, Height: height}.Build()
}

// portrait is an editable image of `original`, cropped by `crop`, with
// `variants` -- what a page that has just edited one writes.
func portrait(original *pdpb.Image, crop *pdpb.ImageCrop, variants ...*pdpb.Image) *pdpb.EditableImage {
	return pdpb.EditableImage_builder{Original: original, Crop: crop, Variants: variants}.Build()
}

// claimedAs is `a` as a row keeps it once claimed for `b`'s tenant: the
// digest and the name it was written with, the size the store has and the URL
// the server writes.
func claimedAs(b *built, a *pdpb.Asset, content string) *pdpb.Asset {
	v := proto.CloneOf(a)
	v.GetRef().SetSize(int64(len(content)))
	v.GetRef().SetUrl(b.Assets.URL(b.Tenant, a.GetRef().GetDigest()))

	return v
}

// TestAnEditableImageIsClaimedFileByFileAndReadBackAsWritten: an original,
// a crop and three variants, written by an Add, are claimed file by file for
// the row's tenant, and read back as they were written with the URL and the
// size the server wrote in each file -- and nothing else changed: the crop's
// five numbers and every width and height are the writer's, kept. An image
// whose `original` is unset is the same with no original, and one whose
// original is also a variant, by the same digest, is two places of one file.
func TestAnEditableImageIsClaimedFileByFileAndReadBackAsWritten(t *testing.T) {
	b, ctx := build(t)
	robots := app.NewRobotServiceClient(b.dialed(t, ctx))
	tenant := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()

	contents := []string{"the original, 3000×2000", "the crop at 128", "the crop at 512", "the crop at 1024"}
	files := []*pdpb.Asset{}
	for _, c := range contents {
		a := fileOf(t, b, c, "")
		a.GetRef().SetUrl("https://elsewhere.example/" + c)
		a.SetName("portrait.jpg")
		a.SetMediaType("image/jpeg")
		files = append(files, a)
	}
	crop := pdpb.ImageCrop_builder{Left: 0.25, Top: 0.125, Right: 0.25, Bottom: 0.125, Rotation: -12.5}.Build()

	add := func(t *testing.T, alias string, v *pdpb.EditableImage) *app.Robot {
		t.Helper()
		got, err := robots.Add(b.travels(ctx), app.RobotAddRequest_builder{Tenant: tenant, Alias: alias, Portrait: v}.Build())
		require.NoError(t, err)
		got, err = robots.Get(b.travels(ctx), app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: got.GetId()}.Build()}.Build())
		require.NoError(t, err)
		return got
	}

	t.Run("an original, a crop and three variants", func(t *testing.T) {
		x := require.New(t)
		sent := portrait(shot(files[0], 3000, 2000), crop, shot(files[1], 128, 128), shot(files[2], 512, 512), shot(files[3], 1000, 1000))
		before := proto.Clone(sent)

		got := add(t, "arm-whole", sent)
		x.True(proto.Equal(before, sent), "the caller's image was changed")

		want := portrait(
			shot(claimedAs(b, files[0], contents[0]), 3000, 2000),
			crop,
			shot(claimedAs(b, files[1], contents[1]), 128, 128),
			shot(claimedAs(b, files[2], contents[2]), 512, 512),
			shot(claimedAs(b, files[3], contents[3]), 1000, 1000),
		)
		x.True(proto.Equal(want, got.GetPortrait()), "read back\n%v\nwant\n%v", got.GetPortrait(), want)
	})

	t.Run("no original", func(t *testing.T) {
		x := require.New(t)
		got := add(t, "arm-no-original", portrait(nil, crop, shot(files[1], 128, 128)))
		x.False(got.GetPortrait().HasOriginal())
		x.True(proto.Equal(crop, got.GetPortrait().GetCrop()))
		x.True(proto.Equal(claimedAs(b, files[1], contents[1]), got.GetPortrait().GetVariants()[0].GetFile()))
	})

	t.Run("the original is a variant", func(t *testing.T) {
		x := require.New(t)
		got := add(t, "arm-shared", portrait(shot(files[1], 128, 128), nil, shot(files[1], 128, 128)))
		x.False(got.GetPortrait().HasCrop(), "no crop, and none was made of one")
		claimed := claimedAs(b, files[1], contents[1])
		x.True(proto.Equal(claimed, got.GetPortrait().GetOriginal().GetFile()))
		x.True(proto.Equal(claimed, got.GetPortrait().GetVariants()[0].GetFile()))
	})
}

// TestAFileNobodyUploadedInAnEditableImageIsRefusedAtItsPlace: a digest the
// store holds nowhere, as the second of three variants, is refused at that
// variant's file, and nothing is stored -- the files beside it that are there
// included.
func TestAFileNobodyUploadedInAnEditableImageIsRefusedAtItsPlace(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	as := b.as(ctx)
	tenant := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()
	held := uploadedFor(t, b, ctx, b.Tenant, "a file that is there")

	_, err := b.Walled.Robot().Add(as, app.RobotAddRequest_builder{
		Tenant:   tenant,
		Alias:    "arm-refused",
		Portrait: portrait(shot(held, 1024, 1024), nil, shot(held, 128, 128), shot(nowhere("never uploaded"), 512, 512), shot(held, 1024, 1024)),
	}.Build())
	x.Equal(codes.FailedPrecondition, status.Code(err), err)
	x.Equal([]string{"portrait.variants[1].file.ref.digest"}, violated(err))

	_, err = b.Walled.Robot().Add(as, app.RobotAddRequest_builder{Tenant: tenant, Alias: "arm-refused"}.Build())
	x.NoError(err, "the refused write stored a row")
}

// TestAnEditableImageIsReplacedWhole: a Patch of the field sets all of it --
// the crop and the variants of the edit before are not merged into the new
// one -- and an Apply sets it whole or not at all: an entry that assigns it is
// claimed file by file, and one whose path goes inside it is refused with the
// row as it was, a crop's number with no file in it among them. What refuses
// a path inside is the engine, for a message column, which has nothing
// inside it to address; asset_nested_test.go has the gate's own refusal, of
// a list and a map the engine would write into.
func TestAnEditableImageIsReplacedWhole(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	as := b.as(ctx)
	original := uploadedFor(t, b, ctx, b.Tenant, "the original")
	small := uploadedFor(t, b, ctx, b.Tenant, "small")
	large := uploadedFor(t, b, ctx, b.Tenant, "large")
	crop := pdpb.ImageCrop_builder{Left: 0.1, Right: 0.1}.Build()

	v, err := b.Walled.Robot().Add(as, app.RobotAddRequest_builder{
		Tenant:   app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Alias:    "arm-01",
		Portrait: portrait(shot(original, 2000, 1000), crop, shot(small, 128, 80), shot(large, 512, 320)),
	}.Build())
	x.NoError(err)
	ref := app.RobotRef_builder{Id: v.GetId()}.Build()

	// Edited again: no crop, one variant. What the row held before is gone.
	v, err = b.Walled.Robot().Patch(as, app.RobotPatchRequest_builder{
		Ref:              ref,
		Portrait:         portrait(shot(original, 2000, 1000), nil, shot(small, 128, 64)),
		DateUpdatedForce: z.Ptr(true),
	}.Build())
	x.NoError(err)
	x.False(v.GetPortrait().HasCrop(), "the crop of the edit before was kept")
	x.Len(v.GetPortrait().GetVariants(), 1)
	x.EqualValues(64, v.GetPortrait().GetVariants()[0].GetHeight())
	x.Equal(b.Assets.URL(b.Tenant, small.GetRef().GetDigest()), v.GetPortrait().GetVariants()[0].GetFile().GetRef().GetUrl())

	// Applied whole, it is claimed as it is set.
	image := func(file *pdpb.Asset, width int) patch.Value {
		return patch.Msg(
			patch.F(patch.Name("file"), assetValue(file)),
			patch.F(patch.Name("width"), patch.Uint32(uint32(width))),
			patch.F(patch.Name("height"), patch.Uint32(uint32(width))),
		)
	}
	v, err = b.Walled.Robot().Apply(as, app.RobotApplyRequest_builder{
		Ref: ref,
		Patch: patch.MustNewUntyped(patch.Target(patch.Name("portrait")).Assign(patch.Msg(
			patch.F(patch.Name("original"), image(original, 1000)),
			patch.F(patch.Name("crop"), patch.Msg(patch.F(patch.Name("top"), patch.Float64(0.5)))),
			patch.F(patch.Name("variants"), patch.List(image(small, 128), image(large, 500))),
		))),
	}.Build())
	x.NoError(err)
	x.EqualValues(0.5, v.GetPortrait().GetCrop().GetTop())
	x.Equal(
		[]string{b.Assets.URL(b.Tenant, small.GetRef().GetDigest()), b.Assets.URL(b.Tenant, large.GetRef().GetDigest())},
		urlsOf([]*pdpb.Asset{v.GetPortrait().GetVariants()[0].GetFile(), v.GetPortrait().GetVariants()[1].GetFile()}),
	)
	x.EqualValues(len("the original"), v.GetPortrait().GetOriginal().GetFile().GetRef().GetSize())

	was, err := b.Ungated.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: ref}.Build())
	x.NoError(err)
	for what, doc := range map[string]ops{
		"a number of the crop":     {patch.Target(patch.Name("left")).In(patch.Name("portrait"), patch.Name("crop")).Assign(patch.Float64(0.2))},
		"the crop":                 {patch.Target(patch.Name("crop")).In(patch.Name("portrait")).Remove()},
		"a variant appended":       {patch.Target(patch.Append()).In(patch.Name("portrait"), patch.Name("variants")).Insert(image(large, 1024))},
		"a variant's file":         {patch.Target(patch.Name("file")).In(patch.Name("portrait"), patch.Name("variants"), patch.Index(1)).Assign(assetValue(nowhere("never")))},
		"the original's width set": {patch.Target(patch.Name("width")).In(patch.Name("portrait"), patch.Name("original")).Assign(patch.Uint32(7))},
	} {
		t.Run(what, func(t *testing.T) {
			x := require.New(t)
			_, err := b.Walled.Robot().Apply(as, app.RobotApplyRequest_builder{
				Ref:   ref,
				Patch: patch.MustNewUntyped(doc[0], doc[1:]...),
			}.Build())
			// The engine's refusal, before the gate's: a message is one
			// column to it, with nothing inside to address. Either way it
			// is Unimplemented and stores nothing.
			x.Equal(codes.Unimplemented, status.Code(err), err)

			now, err := b.Ungated.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: ref}.Build())
			x.NoError(err)
			x.True(proto.Equal(was.GetPortrait(), now.GetPortrait()), "a refused document changed the row")
		})
	}
}

// TestEraseNowCountsEachPlaceOfAnEditableImage: the original and a variant
// that are one file are two references, so a file is kept while either place
// holds it; an original the next edit left unset, and a variant it dropped,
// are erased once nothing else holds them.
func TestEraseNowCountsEachPlaceOfAnEditableImage(t *testing.T) {
	x := require.New(t)
	k := keeping416(t)
	as := k.as(k.ctx)
	file := func(content string) (*pdpb.Asset, string) {
		a := uploadedFor(t, k.built, k.ctx, k.Tenant, content)
		return a, a.GetRef().GetDigest()
	}
	original, dOriginal := file("an original small enough to show")
	small, dSmall := file("a variant smaller than it")

	v, err := k.Walled.Robot().Add(as, app.RobotAddRequest_builder{
		Tenant:   app.TenantRef_builder{Id: k.Tenant.Bytes()}.Build(),
		Alias:    "arm-01",
		Portrait: portrait(shot(original, 400, 400), nil, shot(small, 128, 128), shot(original, 400, 400)),
	}.Build())
	x.NoError(err)

	counts := map[string]int{}
	for r, err := range pd.AssetRefs(k.ctx, k.Ent) {
		x.NoError(err)
		counts[r.Digest]++
	}
	x.Equal(map[string]int{dOriginal: 2, dSmall: 1}, counts)

	// The original left unset: it is a variant still.
	_, err = k.Walled.Robot().Patch(as, app.RobotPatchRequest_builder{
		Ref:              app.RobotRef_builder{Id: v.GetId()}.Build(),
		Portrait:         portrait(nil, nil, shot(original, 400, 400)),
		DateUpdatedForce: z.Ptr(true),
	}.Build())
	x.NoError(err)

	erased, kept, err := pd.AssetErase(k.ctx, k.Ent, k.Assets, k.Tenant, []string{dOriginal, dSmall})
	x.NoError(err)
	x.Equal([]string{dSmall}, erased)
	x.Equal([]string{dOriginal}, kept)
	x.True(k.downloaded(t, k.Tenant, dOriginal))
	x.False(k.downloaded(t, k.Tenant, dSmall))

	_, err = k.Walled.Robot().Patch(as, app.RobotPatchRequest_builder{
		Ref:              app.RobotRef_builder{Id: v.GetId()}.Build(),
		PortraitNull:     z.Ptr(true),
		DateUpdatedForce: z.Ptr(true),
	}.Build())
	x.NoError(err)
	erased, kept, err = pd.AssetErase(k.ctx, k.Ent, k.Assets, k.Tenant, []string{dOriginal})
	x.NoError(err)
	x.Equal([]string{dOriginal}, erased)
	x.Empty(kept)
}
