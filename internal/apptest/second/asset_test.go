package second_test

import (
	"strings"
	"testing"

	"github.com/lesomnus/flob"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pderr"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"

	"github.com/lesomnus/payday/internal/apptest/second"
)

// A note's attachment is a file one step from a tenant that has none of its
// own (payday#519), so the read of the tenant an Add names by a key other
// than its identifier is the tenant's own, written for this file alone: the
// test app's tenant has a logo, which writes that read for a reason of its
// own, and hid that this one did not.

// TestAnAddClaimsTheFileForTheTenantItNamesByAlias: a note added into the
// tenant its alias names keeps a file uploaded for that tenant, claimed there
// -- read back with the URL and the size the server wrote, not what the
// request said. A file uploaded for another tenant is refused as a digest
// nobody uploaded is, in the same words (payday#447), and no note is
// written.
func TestAnAddClaimsTheFileForTheTenantItNamesByAlias(t *testing.T) {
	x := require.New(t)
	e, tenant, person, _ := open(t)
	ctx := frame.Into(t.Context(), frame.New(person, tenant, frame.Whole()).WithScope(frame.Only(tenant)))

	o, err := e.ungated.Tenant().Add(t.Context(), second.TenantAddRequest_builder{Alias: "other"}.Build())
	x.NoError(err)
	other, err := pdid.From(o.GetId())
	x.NoError(err)

	uploadedFor := func(tenant pdid.Id, content string) *pdpb.Asset {
		a, _, err := e.assets.Upload(t.Context(), tenant, strings.NewReader(content))
		x.NoError(err)

		return pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Digest: a.GetRef().GetDigest()}.Build()}.Build()
	}
	add := func(alias string, a *pdpb.Asset) (*second.Note, error) {
		return e.walled.Note().Add(ctx, second.NoteAddRequest_builder{
			Tenant:     second.TenantRef_builder{Alias: proto.String("acme")}.Build(),
			Alias:      alias,
			Attachment: a,
		}.Build())
	}

	content := "the minutes"
	sent := uploadedFor(tenant, content)
	sent.GetRef().SetUrl("https://elsewhere.example/minutes.txt")
	v, err := add("minutes", sent)
	x.NoError(err)
	want := e.assets.URL(tenant, sent.GetRef().GetDigest())

	got, err := e.walled.Note().Get(ctx, get(v))
	x.NoError(err)
	x.Equal(sent.GetRef().GetDigest(), got.GetAttachment().GetRef().GetDigest())
	x.EqualValues(len(content), got.GetAttachment().GetRef().GetSize())
	x.Equal(want, got.GetAttachment().GetRef().GetUrl(), "the row keeps a URL the server did not write")

	// Uploaded for the other tenant, the file is not this one's.
	_, err = add("theirs", uploadedFor(other, "the other's minutes"))
	x.Equal(codes.FailedPrecondition, status.Code(err), err)
	vs := []string{}
	for _, v := range pderr.Violations(err) {
		vs = append(vs, v.Field)
	}
	x.Equal([]string{"attachment.ref.digest"}, vs)

	never := pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Digest: string(flob.DigestFromBytes([]byte("never uploaded")))}.Build()}.Build()
	_, none := add("theirs", never)
	x.True(proto.Equal(status.Convert(none).Proto(), status.Convert(err).Proto()), "the refusal of a digest nobody uploaded: %v, %v", err, none)

	// Neither refusal wrote a note: the alias is free still, and a file
	// uploaded for this tenant is taken under it.
	_, err = add("theirs", uploadedFor(tenant, "the other's minutes"))
	x.NoError(err, "a refused Add wrote a note")
}
