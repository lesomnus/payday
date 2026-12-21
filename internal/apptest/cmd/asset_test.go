package cmd_test

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lesomnus/flob"
	"github.com/lesomnus/protobuf-patch/patch"
	"github.com/lesomnus/z"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pderr"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/cmd"
)

// A file a row refers to, claimed by the gate as a write sets it (payday#413):
// `Robot.manual` one step from its tenant and written by every write there is,
// `Pairing.plan` two steps, `Tenant.logo` the tenant's own and
// `Holder.portrait` a personal one. Each test writes through `Walled`, the
// stack a caller reaches, or over a connection to the served chain; what the
// row keeps is read back, and what the trail keeps is read off the trail.

// fileOf is `content` uploaded over HTTP as `as`, to the tenant `to` names --
// the caller's own when it is empty -- and the asset a request writes for it:
// the digest the upload answered, and nothing the server writes. Bytes
// already held are the same answer, which is not a new upload.
func fileOf(t *testing.T, b *built, content string, to string) *pdpb.Asset {
	t.Helper()

	res, body := send(t, b.serving(t), http.MethodPost, "/assets/"+to, strings.NewReader(content), "@acme/admin")
	require.Contains(t, []int{http.StatusCreated, http.StatusOK}, res.StatusCode, body)

	return uploaded(t, body)
}

// uploadedFor is `content` put in the namespace of `tenant`, as an upload
// that names it would.
func uploadedFor(t *testing.T, b *built, ctx context.Context, tenant pdid.Id, content string) *pdpb.Asset {
	t.Helper()

	a, _, err := b.Assets.Upload(ctx, tenant, strings.NewReader(content))
	require.NoError(t, err)

	return pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Digest: a.GetRef().GetDigest()}.Build()}.Build()
}

// nowhere is a file nothing was uploaded as: a digest the store holds in no
// namespace.
func nowhere(content string) *pdpb.Asset {
	return pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Digest: string(flob.DigestFromBytes([]byte(content)))}.Build()}.Build()
}

// violated is the field each violation of `err` names.
func violated(err error) []string {
	vs := []string{}
	for _, v := range pderr.Violations(err) {
		vs = append(vs, v.Field)
	}

	return vs
}

// another is a second tenant, with nobody of the test's in it.
func (b *built) another(t *testing.T, ctx context.Context, alias string) pdid.Id {
	t.Helper()

	v, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: alias}.Build())
	require.NoError(t, err)

	return must(pdid.From(v.GetId()))
}

// TestAFileGoesUpIsWrittenOnARowAndComesDown: the round the issue is for,
// over the wire. Uploaded over HTTP, written on a robot by its digest through
// the served chain, read back with the size and the URL the server wrote --
// not the URL the request said, which the caller's message still holds -- and
// downloaded by that URL.
func TestAFileGoesUpIsWrittenOnARowAndComesDown(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	content := "how to keep a robot"

	sent := fileOf(t, b, content, "")
	sent.GetRef().SetUrl("https://elsewhere.example/manual.pdf")
	sent.SetName("manual.pdf")
	sent.SetMediaType("application/pdf")
	req := app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Alias:  "arm-01",
		Manual: sent,
	}.Build()
	before := proto.Clone(req)

	robots := app.NewRobotServiceClient(b.dialed(t, ctx))
	v, err := robots.Add(b.travels(ctx), req)
	x.NoError(err)
	x.True(proto.Equal(before, req), "the caller's request was changed")

	want := b.Assets.URL(b.Tenant, sent.GetRef().GetDigest())
	got, err := robots.Get(b.travels(ctx), app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: v.GetId()}.Build()}.Build())
	x.NoError(err)
	x.Equal(sent.GetRef().GetDigest(), got.GetManual().GetRef().GetDigest())
	x.EqualValues(len(content), got.GetManual().GetRef().GetSize())
	x.Equal(want, got.GetManual().GetRef().GetUrl(), "the row keeps a URL the server did not write")
	x.Equal("manual.pdf", got.GetManual().GetName())
	x.Equal("application/pdf", got.GetManual().GetMediaType())

	res, body := send(t, b.serving(t), http.MethodGet, got.GetManual().GetRef().GetUrl(), nil, "@acme/admin")
	x.Equal(http.StatusOK, res.StatusCode, body)
	x.Equal(content, body)

	// A size the request says is held to the store's: a wrong one is not
	// kept, it is refused.
	wrong := fileOf(t, b, content, "")
	wrong.GetRef().SetSize(int64(len(content)) + 1)
	_, err = robots.Add(b.travels(ctx), app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Alias:  "arm-02",
		Manual: wrong,
	}.Build())
	x.Equal(codes.InvalidArgument, status.Code(err), err)
	x.Equal([]string{"manual.ref.size"}, violated(err))
}

// TestAFileOfAnotherTenantIsNotClaimedByItsDigest: a digest uploaded under
// another tenant's namespace is, to a row of this one, a digest nothing was
// uploaded under -- whether a row of the other refers to it or not, and
// whatever size the request says. The write is refused as one naming a digest
// nobody holds is, in the same words; no row is written, nothing comes to
// this tenant's namespace, and the other's file is as it was. It used to be
// taken in (payday#447). What works is beside it: the bytes uploaded for the
// row's tenant, or the file copied there by the app's own code.
func TestAFileOfAnotherTenantIsNotClaimedByItsDigest(t *testing.T) {
	b, ctx := build(t)
	other := b.another(t, ctx, "other")
	add := func(alias string, a *pdpb.Asset) (*app.Robot, error) {
		return b.Walled.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{
			Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
			Alias:  alias,
			Manual: a,
		}.Build())
	}

	uploaded := uploadedFor(t, b, ctx, other, "other's, uploaded")
	held := uploadedFor(t, b, ctx, other, "other's, held")
	_, err := b.Assets.Claim(ctx, other, held)
	require.NoError(t, err)

	for what, a := range map[string]*pdpb.Asset{"uploaded": uploaded, "held": held} {
		t.Run(what, func(t *testing.T) {
			x := require.New(t)
			content := "other's, " + what
			url := b.Assets.URL(b.Tenant, a.GetRef().GetDigest())

			for _, size := range []int64{0, int64(len(content)), int64(len(content)) + 1} {
				named := proto.Clone(a).(*pdpb.Asset)
				named.GetRef().SetSize(size)
				_, err := add("arm-"+what, named)
				x.Equal(codes.FailedPrecondition, status.Code(err), err)
				x.Equal([]string{"manual.ref.digest"}, violated(err))

				never := nowhere("never uploaded, " + what)
				never.GetRef().SetSize(size)
				_, none := add("arm-"+what, never)
				x.True(proto.Equal(status.Convert(none).Proto(), status.Convert(err).Proto()), "the refusal of a digest nobody uploaded: %v, %v", err, none)
			}

			res, body := send(t, b.serving(t), http.MethodGet, url, nil, "@acme/admin")
			x.Equal(http.StatusNotFound, res.StatusCode, body)
			_, size, _, err := b.Assets.Open(ctx, other, a.GetRef().GetDigest())
			x.NoError(err, "the other's file is the other's")
			x.EqualValues(len(content), size)

			// Copied by the app, the file is this tenant's, and the row --
			// not written by the refusals -- is written now.
			_, err = b.Assets.Copy(ctx, other, b.Tenant, a.GetRef().GetDigest())
			x.NoError(err)
			v, err := add("arm-"+what, a)
			x.NoError(err, "a refused write stored a row")
			x.Equal(url, v.GetManual().GetRef().GetUrl())
			res, body = send(t, b.serving(t), http.MethodGet, url, nil, "@acme/admin")
			x.Equal(http.StatusOK, res.StatusCode, body)
			x.Equal(content, body)
		})
	}

	// Uploaded for this tenant over HTTP, the same bytes are this tenant's.
	t.Run("uploaded for the row's tenant", func(t *testing.T) {
		x := require.New(t)
		a := uploadedFor(t, b, ctx, other, "other's, and uploaded for acme too")
		_, err := add("arm-again", a)
		x.Equal(codes.FailedPrecondition, status.Code(err), err)
		mine := fileOf(t, b, "other's, and uploaded for acme too", "")
		x.Equal(a.GetRef().GetDigest(), mine.GetRef().GetDigest())
		v, err := add("arm-again", mine)
		x.NoError(err)
		x.Equal(b.Assets.URL(b.Tenant, mine.GetRef().GetDigest()), v.GetManual().GetRef().GetUrl())
	})
}

// TestACallerOfSeveralTenantsClaimsInTheRowsTenant: one call may see several
// tenants and write in any of them, and the file is the row's tenant's --
// never the caller's own. A file uploaded for the caller's own tenant is not
// one a row of the other takes: it is uploaded for the row's.
func TestACallerOfSeveralTenantsClaimsInTheRowsTenant(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	other := b.another(t, ctx, "other")
	both := frame.Into(ctx, frame.New(b.Holder, b.Tenant, frame.Whole()).WithScope(frame.Only(b.Tenant, other)))

	mine := uploadedFor(t, b, ctx, b.Tenant, "for acme")
	theirs := uploadedFor(t, b, ctx, other, "for other")

	v, err := b.Walled.Robot().Add(both, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: other.Bytes()}.Build(),
		Alias:  "arm-01",
		Manual: theirs,
	}.Build())
	x.NoError(err)
	x.Equal(b.Assets.URL(other, theirs.GetRef().GetDigest()), v.GetManual().GetRef().GetUrl())

	// A file uploaded for the caller's own tenant is refused on a row of
	// the other, and the same bytes uploaded for the other are taken.
	_, err = b.Walled.Robot().Add(both, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: other.Bytes()}.Build(),
		Alias:  "arm-02",
		Manual: mine,
	}.Build())
	x.Equal(codes.FailedPrecondition, status.Code(err), err)
	x.Equal([]string{"manual.ref.digest"}, violated(err))
	v, err = b.Walled.Robot().Add(both, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: other.Bytes()}.Build(),
		Alias:  "arm-02",
		Manual: uploadedFor(t, b, ctx, other, "for acme"),
	}.Build())
	x.NoError(err)
	x.Equal(b.Assets.URL(other, mine.GetRef().GetDigest()), v.GetManual().GetRef().GetUrl(), "a file of the caller's tenant was claimed in the caller's")

	// And the same for a Patch, whose tenant is read from the row.
	again := uploadedFor(t, b, ctx, other, "for other, again")
	v, err = b.Walled.Robot().Patch(both, app.RobotPatchRequest_builder{
		Ref:              app.RobotRef_builder{Id: v.GetId()}.Build(),
		Manual:           again,
		DateUpdatedForce: z.Ptr(true),
	}.Build())
	x.NoError(err)
	x.Equal(b.Assets.URL(other, again.GetRef().GetDigest()), v.GetManual().GetRef().GetUrl())
}

// TestAFileWrittenInTheCallIsKeptAsARef: `embedded` is stored in the row's
// tenant's namespace, and the row -- and so the trail -- keeps the `ref` to it
// and none of its bytes.
func TestAFileWrittenInTheCallIsKeptAsARef(t *testing.T) {
	x := require.New(t)
	b, ctx := keeping(t, "value")
	content := []byte("a file small enough to send in the call, and findable")

	v, err := b.Walled.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Alias:  "arm-01",
		Manual: pdpb.Asset_builder{Embedded: content, Name: "note.txt"}.Build(),
	}.Build())
	x.NoError(err)
	x.True(v.GetManual().HasRef())
	x.False(v.GetManual().HasEmbedded())

	got, err := b.Ungated.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: v.GetId()}.Build()}.Build())
	x.NoError(err)
	x.True(got.GetManual().HasRef())
	x.False(got.GetManual().HasEmbedded())
	x.Equal("note.txt", got.GetManual().GetName())

	rows := b.trailOf(t, ctx, v.GetId())
	x.Len(rows, 1)
	x.NotContains(string(rows[0].Patch), string(content))
	x.NotContains(string(rows[0].Value), string(content))
	x.Contains(string(rows[0].Patch), got.GetManual().GetRef().GetDigest(), "the trail does not say what the row refers to")

	res, body := send(t, b.serving(t), http.MethodGet, got.GetManual().GetRef().GetUrl(), nil, "@acme/admin")
	x.Equal(http.StatusOK, res.StatusCode, body)
	x.Equal(string(content), body)
}

// counted is flob stores that count how often a namespace is used: whether a
// write touched the store at all.
type counted struct {
	flob.Stores
	n atomic.Int64
}

func (c *counted) Use(id string) flob.Store {
	c.n.Add(1)
	return c.Stores.Use(id)
}

// TestAPatchClaimsWhatItWritesAndTouchesNothingElse: a value is claimed; a
// `_null` clears and a field not mentioned stays, and neither asks the store
// anything.
func TestAPatchClaimsWhatItWritesAndTouchesNothingElse(t *testing.T) {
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

	a := uploadedFor(t, b, ctx, b.Tenant, "the manual")
	v, err = b.Walled.Robot().Patch(as, app.RobotPatchRequest_builder{
		Ref:              ref,
		Manual:           a,
		DateUpdatedForce: z.Ptr(true),
	}.Build())
	x.NoError(err)
	x.Equal(b.Assets.URL(b.Tenant, a.GetRef().GetDigest()), v.GetManual().GetRef().GetUrl())

	n := stores.n.Load()
	v, err = b.Walled.Robot().Patch(as, app.RobotPatchRequest_builder{
		Ref:              ref,
		Alias:            z.Ptr("arm-02"),
		DateUpdatedForce: z.Ptr(true),
	}.Build())
	x.NoError(err)
	x.Equal(n, stores.n.Load(), "a Patch that does not mention the file asked the store")
	x.Equal(a.GetRef().GetDigest(), v.GetManual().GetRef().GetDigest())

	// Cleared, with a value beside it that names nothing: the clear wins,
	// and nothing is claimed of the value.
	v, err = b.Walled.Robot().Patch(as, app.RobotPatchRequest_builder{
		Ref:              ref,
		Manual:           pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Digest: "sha256:none"}.Build()}.Build(),
		ManualNull:       z.Ptr(true),
		DateUpdatedForce: z.Ptr(true),
	}.Build())
	x.NoError(err)
	x.Equal(n, stores.n.Load(), "a Patch that clears the file asked the store")
	x.False(v.HasManual())

	// And one that names a file nobody uploaded is refused at it.
	_, err = b.Walled.Robot().Patch(as, app.RobotPatchRequest_builder{
		Ref:              ref,
		Manual:           pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Digest: string(flob.DigestFromBytes([]byte("never")))}.Build()}.Build(),
		DateUpdatedForce: z.Ptr(true),
	}.Build())
	x.Equal(codes.FailedPrecondition, status.Code(err), err)
	x.Equal([]string{"manual.ref.digest"}, violated(err))
}

// assigned is a document that writes `a` to the robot's manual.
func assigned(a *pdpb.Asset) patch.Op {
	return patch.Target(patch.Name("manual")).Assign(patch.Msg(
		patch.F(patch.Name("ref"), patch.Msg(
			patch.F(patch.Name("digest"), patch.Str(a.GetRef().GetDigest())),
			patch.F(patch.Name("url"), patch.Str(a.GetRef().GetUrl())),
		)),
		patch.F(patch.Name("name"), patch.Str(a.GetName())),
	))
}

// TestAnApplyWritesTheFileItClaimed: a document that writes the column is
// claimed, and what is stored -- and what the trail records the document as --
// is the file the claim answered, not the one the document said.
func TestAnApplyWritesTheFileItClaimed(t *testing.T) {
	x := require.New(t)
	b, ctx := keeping(t, "value")
	as := b.as(ctx)

	v, err := b.Walled.Robot().Add(as, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Alias:  "arm-01",
	}.Build())
	x.NoError(err)
	ref := app.RobotRef_builder{Id: v.GetId()}.Build()

	a := uploadedFor(t, b, ctx, b.Tenant, "the manual, applied")
	a.GetRef().SetUrl("https://elsewhere.example/manual.pdf")
	a.SetName("manual.pdf")
	doc := patch.MustNewUntyped(assigned(a))
	before := proto.Clone(doc)

	v, err = b.Walled.Robot().Apply(as, app.RobotApplyRequest_builder{Ref: ref, Patch: doc}.Build())
	x.NoError(err)
	x.True(proto.Equal(before, doc), "the caller's document was changed")
	want := b.Assets.URL(b.Tenant, a.GetRef().GetDigest())
	x.Equal(want, v.GetManual().GetRef().GetUrl())
	x.EqualValues(len("the manual, applied"), v.GetManual().GetRef().GetSize())
	x.Equal("manual.pdf", v.GetManual().GetName())

	rows := b.trailOf(t, ctx, v.GetId())
	last := rows[len(rows)-1]
	x.Equal(app.RobotService_Apply_FullMethodName, last.Action)
	x.Equal(want, applied(t, last).GetManual().GetRef().GetUrl(), "the trail records a document the server did not store")
	x.NotContains(string(last.Patch), "elsewhere.example")

	// A file nobody uploaded is refused at the field.
	_, err = b.Walled.Robot().Apply(as, app.RobotApplyRequest_builder{
		Ref: ref,
		Patch: patch.MustNewUntyped(assigned(pdpb.Asset_builder{
			Ref: pdpb.Asset_Ref_builder{Digest: string(flob.DigestFromBytes([]byte("never")))}.Build(),
		}.Build())),
	}.Build())
	x.Equal(codes.FailedPrecondition, status.Code(err), err)
	x.Equal([]string{"manual.ref.digest"}, violated(err))

	// Written twice in one document, which is not rewritten: the trail
	// would keep the one that was not claimed.
	_, err = b.Walled.Robot().Apply(as, app.RobotApplyRequest_builder{
		Ref:   ref,
		Patch: patch.MustNewUntyped(assigned(a), assigned(a)),
	}.Build())
	x.Equal(codes.Unimplemented, status.Code(err), err)

	// And a clear is passed as it is.
	v, err = b.Walled.Robot().Apply(as, app.RobotApplyRequest_builder{
		Ref:   ref,
		Patch: patch.MustNewUntyped(patch.Target(patch.Name("manual")).Remove()),
	}.Build())
	x.NoError(err)
	x.False(v.HasManual())
}

// TestAnAddManyRefusalSaysWhichItemAndWhichField: each item is claimed as an
// Add is, and the refusal of one names its place in the request.
func TestAnAddManyRefusalSaysWhichItemAndWhichField(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	tenant := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()

	vs, err := b.Walled.Robot().AddMany(b.as(ctx), app.RobotAddManyRequest_builder{
		Items: []*app.RobotAddRequest{
			app.RobotAddRequest_builder{Tenant: tenant, Alias: "arm-01", Manual: uploadedFor(t, b, ctx, b.Tenant, "one")}.Build(),
			app.RobotAddRequest_builder{Tenant: tenant, Alias: "arm-02"}.Build(),
			app.RobotAddRequest_builder{Tenant: tenant, Alias: "arm-03", Manual: uploadedFor(t, b, ctx, b.Tenant, "three")}.Build(),
		},
	}.Build())
	x.NoError(err)
	x.Len(vs.GetItems(), 3)
	x.Equal(b.Assets.URL(b.Tenant, string(flob.DigestFromBytes([]byte("three")))), vs.GetItems()[2].GetManual().GetRef().GetUrl())
	x.False(vs.GetItems()[1].HasManual())

	_, err = b.Walled.Robot().AddMany(b.as(ctx), app.RobotAddManyRequest_builder{
		Items: []*app.RobotAddRequest{
			app.RobotAddRequest_builder{Tenant: tenant, Alias: "arm-04", Manual: uploadedFor(t, b, ctx, b.Tenant, "four")}.Build(),
			app.RobotAddRequest_builder{Tenant: tenant, Alias: "arm-05", Manual: nowhere("five, never uploaded")}.Build(),
		},
	}.Build())
	x.Equal(codes.FailedPrecondition, status.Code(err), err)
	x.Equal([]string{"items[1].manual.ref.digest"}, violated(err))
}

// TestAFileIsTheTenantsOfItsRowHoweverFarAway: a pairing reaches its tenant
// through its lead robot, and its file is claimed for that tenant on an Add
// and on a Patch -- and only a file uploaded for that tenant; a tenant's own
// file is the tenant's, attached by a Patch, and refused on an Add -- there
// is no tenant yet to claim it for.
func TestAFileIsTheTenantsOfItsRowHoweverFarAway(t *testing.T) {
	b, ctx := build(t)
	as := b.as(ctx)
	other := b.another(t, ctx, "other")
	tenant := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()

	t.Run("two steps", func(t *testing.T) {
		x := require.New(t)

		lead, err := b.Walled.Robot().Add(as, app.RobotAddRequest_builder{Tenant: tenant, Alias: "lead"}.Build())
		x.NoError(err)
		follow, err := b.Walled.Robot().Add(as, app.RobotAddRequest_builder{Tenant: tenant, Alias: "follow"}.Build())
		x.NoError(err)

		_, err = b.Walled.Pairing().Add(as, app.PairingAddRequest_builder{
			Lead:   app.RobotRef_builder{Id: lead.GetId()}.Build(),
			Follow: app.RobotRef_builder{Id: follow.GetId()}.Build(),
			Plan:   nowhere("a plan never uploaded"),
		}.Build())
		x.Equal(codes.FailedPrecondition, status.Code(err), err)
		x.Equal([]string{"plan.ref.digest"}, violated(err))

		plan := uploadedFor(t, b, ctx, b.Tenant, "the plan")
		v, err := b.Walled.Pairing().Add(as, app.PairingAddRequest_builder{
			Lead:   app.RobotRef_builder{Id: lead.GetId()}.Build(),
			Follow: app.RobotRef_builder{Id: follow.GetId()}.Build(),
			Plan:   plan,
		}.Build())
		x.NoError(err)
		x.Equal(b.Assets.URL(b.Tenant, plan.GetRef().GetDigest()), v.GetPlan().GetRef().GetUrl())

		again := uploadedFor(t, b, ctx, b.Tenant, "the plan, again")
		v, err = b.Walled.Pairing().Patch(as, app.PairingPatchRequest_builder{
			Ref:  app.PairingRef_builder{Id: v.GetId()}.Build(),
			Plan: again,
		}.Build())
		x.NoError(err)
		x.Equal(b.Assets.URL(b.Tenant, again.GetRef().GetDigest()), v.GetPlan().GetRef().GetUrl())

		// Uploaded for another tenant: refused, as a plan never uploaded
		// is, and the row keeps the plan it had.
		theirs := uploadedFor(t, b, ctx, other, "another tenant's plan")
		_, err = b.Walled.Pairing().Patch(as, app.PairingPatchRequest_builder{
			Ref:  app.PairingRef_builder{Id: v.GetId()}.Build(),
			Plan: theirs,
		}.Build())
		x.Equal(codes.FailedPrecondition, status.Code(err), err)
		x.Equal([]string{"plan.ref.digest"}, violated(err))
		kept, err := b.Walled.Pairing().Get(as, app.PairingGetRequest_builder{Ref: app.PairingRef_builder{Id: v.GetId()}.Build()}.Build())
		x.NoError(err)
		x.Equal(b.Assets.URL(b.Tenant, again.GetRef().GetDigest()), kept.GetPlan().GetRef().GetUrl(), "the refused patch changed the plan")
		_, _, _, err = b.Assets.Open(ctx, b.Tenant, theirs.GetRef().GetDigest())
		x.Equal(codes.NotFound, status.Code(err), "nothing came to the row's tenant")

		// Copied by the app, it is the row's tenant's.
		_, err = b.Assets.Copy(ctx, other, b.Tenant, theirs.GetRef().GetDigest())
		x.NoError(err)
		v, err = b.Walled.Pairing().Patch(as, app.PairingPatchRequest_builder{
			Ref:  app.PairingRef_builder{Id: v.GetId()}.Build(),
			Plan: theirs,
		}.Build())
		x.NoError(err)
		x.Equal(b.Assets.URL(b.Tenant, theirs.GetRef().GetDigest()), v.GetPlan().GetRef().GetUrl())
	})

	t.Run("the tenant's own", func(t *testing.T) {
		x := require.New(t)

		_, err := b.Walled.Tenant().Add(as, app.TenantAddRequest_builder{
			Alias: "new",
			Logo:  uploadedFor(t, b, ctx, b.Tenant, "a logo for a tenant that is not there"),
		}.Build())
		x.Equal(codes.InvalidArgument, status.Code(err), err)
		x.Equal([]string{"logo"}, violated(err))

		logo := uploadedFor(t, b, ctx, b.Tenant, "the logo")
		v, err := b.Walled.Tenant().Patch(as, app.TenantPatchRequest_builder{
			Ref:              tenant,
			Logo:             logo,
			DateUpdatedForce: z.Ptr(true),
		}.Build())
		x.NoError(err)
		x.Equal(b.Assets.URL(b.Tenant, logo.GetRef().GetDigest()), v.GetLogo().GetRef().GetUrl())

		// Another tenant's upload is refused, and the logo is the one the
		// tenant had; uploaded for this one, the same bytes are taken. And
		// another tenant's row is not one this caller can attach anything
		// to.
		theirs := uploadedFor(t, b, ctx, other, "other's logo")
		_, err = b.Walled.Tenant().Patch(as, app.TenantPatchRequest_builder{
			Ref:              tenant,
			Logo:             theirs,
			DateUpdatedForce: z.Ptr(true),
		}.Build())
		x.Equal(codes.FailedPrecondition, status.Code(err), err)
		x.Equal([]string{"logo.ref.digest"}, violated(err))
		kept, err := b.Walled.Tenant().Get(as, app.TenantGetRequest_builder{Ref: tenant}.Build())
		x.NoError(err)
		x.Equal(b.Assets.URL(b.Tenant, logo.GetRef().GetDigest()), kept.GetLogo().GetRef().GetUrl(), "the refused patch changed the logo")

		v, err = b.Walled.Tenant().Patch(as, app.TenantPatchRequest_builder{
			Ref:              tenant,
			Logo:             uploadedFor(t, b, ctx, b.Tenant, "other's logo"),
			DateUpdatedForce: z.Ptr(true),
		}.Build())
		x.NoError(err)
		x.Equal(b.Assets.URL(b.Tenant, theirs.GetRef().GetDigest()), v.GetLogo().GetRef().GetUrl())
		_, err = b.Walled.Tenant().Patch(as, app.TenantPatchRequest_builder{
			Ref:              app.TenantRef_builder{Id: other.Bytes()}.Build(),
			Logo:             uploadedFor(t, b, ctx, other, "other's logo, for other"),
			DateUpdatedForce: z.Ptr(true),
		}.Build())
		x.Equal(codes.NotFound, status.Code(err), err)
	})
}

// TestAPersonalFileIsNotOnTheTrail: a holder's portrait is declared personal,
// and the trail keeps that it was written and none of it -- its digest, its
// name -- at the level that keeps the most.
func TestAPersonalFileIsNotOnTheTrail(t *testing.T) {
	x := require.New(t)
	b, ctx := keeping(t, "value")

	portrait := uploadedFor(t, b, ctx, b.Tenant, "a face")
	portrait.SetName("kim-somebody.png")
	v, err := b.Walled.Holder().Patch(b.as(ctx), app.HolderPatchRequest_builder{
		Ref:              app.HolderRef_builder{Id: b.Holder.Bytes()}.Build(),
		Portrait:         portrait,
		DateUpdatedForce: z.Ptr(true),
	}.Build())
	x.NoError(err)
	x.Equal(b.Assets.URL(b.Tenant, portrait.GetRef().GetDigest()), v.GetPortrait().GetRef().GetUrl())

	hs := b.trailOf(t, ctx, b.Holder.Bytes())
	last := hs[len(hs)-1]
	x.Equal([]uint32{17}, last.Fields)
	for _, s := range [][]byte{last.Patch, last.Value} {
		x.False(bytes.Contains(s, []byte(portrait.GetRef().GetDigest())), "the trail holds the portrait's digest")
		x.False(bytes.Contains(s, []byte("kim-somebody")), "the trail holds the portrait's name")
	}
}

// TestAWriteBehindTheGateIsNotClaimed: the gate claims what a caller's
// request sets, and a write that does not pass it -- the deployment's own,
// through `Ungated` -- is stored as it was written, which is why such a write
// claims its file itself (`docs/guide/files.md`).
func TestAWriteBehindTheGateIsNotClaimed(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	a := uploadedFor(t, b, ctx, b.Tenant, "written behind the gate")
	v, err := b.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Alias:  "arm-01",
		Manual: a,
	}.Build())
	x.NoError(err)
	x.Empty(v.GetManual().GetRef().GetUrl(), "a write that did not pass the gate was claimed")

	kept, err := b.Assets.Claim(ctx, b.Tenant, a)
	x.NoError(err)
	x.NotEmpty(kept.GetRef().GetUrl())
}
