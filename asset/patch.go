package asset

import (
	"context"

	"github.com/lesomnus/protobuf-patch/patch"
	"github.com/lesomnus/protobuf-patch/patchpb"
	"github.com/protobuf-orm/protobuf-orm/ormpatch"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
)

// ClaimPatch is [Store.Claim] of the file a patch document writes to the
// column `field` of a row: `doc` as it is when it writes the column no file,
// and otherwise a copy of it that writes what the claim answered where it
// wrote what the request said. `plan` is `doc` compiled, against the entity
// the row is of. `tenant` is the tenant of the row, asked only when there is
// a file to claim, since finding it is a read. A refusal of the claim is put
// under the field's name, as [At] puts it.
//
// A copy of the document and not the plan, because the document is what the
// server behind compiles again and what the trail records: a plan rewritten
// here would store the claimed file and record the one the request sent, an
// `embedded` file's bytes among it.
//
// The document is rewritten only where that is the same document but for the
// file: one entry writes the column, and writes it alone. A document that
// writes it more than once, or in one entry with other columns, is refused
// Unimplemented -- the code the server gives a document it declines rather
// than one that is wrong -- since rewriting the last of several writes would
// leave the others in what the trail records, and the column cannot be
// tested, so nothing in the document reads what an earlier write left. A
// document that clears the column is passed as it is, as is one that does not
// mention it.
func (s *Store) ClaimPatch(ctx context.Context, doc *patchpb.Patch, plan *ormpatch.Plan, field protoreflect.FieldNumber, tenant func(context.Context) (pdid.Id, error)) (*patchpb.Patch, error) {
	w, ok := plan.WriteTo(field)
	if !ok {
		return doc, nil
	}

	md := plan.Entity.Descriptor()
	fd := md.Fields().ByNumber(field)
	at := -1
	for i, e := range doc.GetDelta().GetEntries() {
		if len(e.GetPath().GetSegments()) > 0 || e.WhichScope() != patchpb.Entry_Targets_case {
			// Inside another column, or the container it names: neither is
			// this one, which is a single column with nothing to address
			// inside it.
			continue
		}

		sels := e.GetTargets().GetSelectors()
		for _, sel := range sels {
			if sel.WhichKind() != patchpb.Selector_Key_case || sel.GetKey().WhichKind() != patchpb.Key_Field_case {
				continue
			}
			f, vacant, err := patch.ResolveField(md, sel.GetKey().GetField(), "")
			if err != nil || vacant || f.Number() != field {
				continue
			}
			if at >= 0 || len(sels) > 1 {
				return nil, status.Errorf(codes.Unimplemented,
					"%s: a file is written once in a document, in an entry of its own, so that the server can put the file it claimed in its place", fd.Name())
			}
			at = i
		}
	}

	var set ormpatch.SetColumn
	switch op := w.Op.(type) {
	case ormpatch.ClearColumn:
		// Cleared: there is no file to claim, and nothing written to put
		// one in place of.
		return doc, nil
	case ormpatch.SetColumn:
		set = op
	default:
		// A write this function cannot read a file out of is one it cannot
		// claim, and passing it on would store a file nobody claimed.
		return nil, status.Errorf(codes.Unimplemented, "%s: the document writes a file in a way this server cannot claim", fd.Name())
	}
	if at < 0 || doc.GetDelta().GetEntries()[at].WhichKind() != patchpb.Entry_Assign_case {
		// The plan writes a value and no entry here assigns it, which is
		// an engine this function was not written against.
		return nil, status.Errorf(codes.Unimplemented, "%s: the document writes a file this server cannot find in it to claim", fd.Name())
	}

	// The plan's value is built over the descriptor and not of the
	// generated type; the wire is what the two share.
	b, err := proto.Marshal(set.Value.Message().Interface())
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "%s: %s", fd.Name(), err)
	}
	a := &pdpb.Asset{}
	if err := proto.Unmarshal(b, a); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "%s: %s", fd.Name(), err)
	}

	t, err := tenant(ctx)
	if err != nil {
		return nil, err
	}
	claimed, err := s.Claim(ctx, t, a)
	if err != nil {
		return nil, At(string(fd.Name()), err)
	}

	v, err := patch.ValueOf(protoreflect.ValueOfMessage(claimed.ProtoReflect()), fd, patch.SiteField, "")
	if err != nil {
		return nil, status.Errorf(codes.Internal, "%s: %s", fd.Name(), err)
	}
	out := proto.CloneOf(doc)
	out.GetDelta().GetEntries()[at].GetAssign().SetValue(v)

	return out, nil
}
