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
	"google.golang.org/protobuf/types/dynamicpb"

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
//
// A column that holds files rather than being one -- a message, a list or a
// map with a `payday.Asset` inside it -- is claimed file by file, and refused
// any write but a whole one; see [Store.claimPatchIn].
func (s *Store) ClaimPatch(ctx context.Context, doc *patchpb.Patch, plan *ormpatch.Plan, field protoreflect.FieldNumber, tenant func(context.Context) (pdid.Id, error)) (*patchpb.Patch, error) {
	w, ok := plan.WriteTo(field)
	if !ok {
		return doc, nil
	}

	md := plan.Entity.Descriptor()
	fd := md.Fields().ByNumber(field)
	if !isAssetField(fd) {
		return s.claimPatchIn(ctx, doc, w, fd, tenant)
	}
	at := -1
	for i, e := range doc.GetDelta().GetEntries() {
		if opaque(md, e) {
			return nil, status.Errorf(codes.Unimplemented,
				"%s: the document has an entry this server cannot tell does not write the file, so it cannot claim what that entry writes; write the file in an entry of its own that names it by its field", fd.Name())
		}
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

// claimPatchIn is [Store.ClaimPatch] of a column that holds files rather than
// being one (payday#510): a message, a list or a map that has a
// `payday.Asset` somewhere inside it. Such a column is written whole or not
// at all. An entry that sets it, alone in its entry and the only one that
// writes it, is claimed file by file ([ClaimIn]) and written with what the
// claims answered; one that removes it is passed as it is, having nothing to
// claim.
//
// Every other write of it is refused Unimplemented, as a file written twice
// is, whatever it writes: an entry whose path goes inside the column, an
// insert, an append, a `nest` into it -- each a part of the document the
// server would merge into what the row holds, and what it writes is a file
// the gate would have to find inside a change of a document it does not read.
// Refused by which column it is, which the descriptor says, and not by
// whether the value written holds a file now: an element appended with no
// file is one a later entry of the same kind fills. The message says what a
// client does instead, which is to set the whole field.
func (s *Store) claimPatchIn(ctx context.Context, doc *patchpb.Patch, w ormpatch.Write, fd protoreflect.FieldDescriptor, tenant func(context.Context) (pdid.Id, error)) (*patchpb.Patch, error) {
	whole := func() error {
		return status.Errorf(codes.Unimplemented,
			"%s: holds files, and is written whole: set the whole field, in an entry of its own, so that the server can claim each file in it; a document that writes inside it, or writes it more than once, would store a file nobody claimed", fd.Name())
	}

	md := fd.ContainingMessage()
	is := func(k *patchpb.Key) bool {
		if k.WhichKind() != patchpb.Key_Field_case {
			return false
		}
		f, vacant, err := patch.ResolveField(md, k.GetField(), "")
		return err == nil && !vacant && f.Number() == fd.Number()
	}

	at := -1
	for i, e := range doc.GetDelta().GetEntries() {
		if opaque(md, e) {
			return nil, whole()
		}
		if segs := e.GetPath().GetSegments(); len(segs) > 0 {
			// A path is followed one column deep, so its first segment is
			// the column; anything under this one is inside it.
			if is(segs[0]) {
				return nil, whole()
			}
			continue
		}
		if e.WhichScope() != patchpb.Entry_Targets_case {
			continue
		}

		sels := e.GetTargets().GetSelectors()
		for _, sel := range sels {
			if sel.WhichKind() != patchpb.Selector_Key_case || !is(sel.GetKey()) {
				continue
			}
			switch e.WhichKind() {
			case patchpb.Entry_Test_case:
				// Read, not written.
				continue
			case patchpb.Entry_Assign_case, patchpb.Entry_Remove_case:
			default:
				return nil, whole()
			}
			if at >= 0 || len(sels) > 1 {
				return nil, whole()
			}
			at = i
		}
	}

	var set ormpatch.SetColumn
	switch op := w.Op.(type) {
	case ormpatch.ClearColumn:
		return doc, nil
	case ormpatch.EditJSON:
		// A list or a map removed whole is compiled as an edit that empties
		// it, and is the one edit that writes nothing.
		if len(op.Ops) == 1 && op.Ops[0].Kind == ormpatch.JSONClear && at >= 0 && doc.GetDelta().GetEntries()[at].WhichKind() == patchpb.Entry_Remove_case {
			return doc, nil
		}
		return nil, whole()
	case ormpatch.SetColumn:
		set = op
	default:
		return nil, status.Errorf(codes.Unimplemented, "%s: the document writes files in a way this server cannot claim", fd.Name())
	}
	if at < 0 || doc.GetDelta().GetEntries()[at].WhichKind() != patchpb.Entry_Assign_case {
		return nil, status.Errorf(codes.Unimplemented, "%s: the document writes files this server cannot find in it to claim", fd.Name())
	}

	// A copy of the value, made by its wire into a row of its own: the plan's
	// value is the caller's, and built over the descriptor.
	held := dynamicpb.NewMessage(md)
	held.Set(fd, set.Value)
	b, err := proto.Marshal(held)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "%s: %s", fd.Name(), err)
	}
	row := dynamicpb.NewMessage(md)
	if err := proto.Unmarshal(b, row); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "%s: %s", fd.Name(), err)
	}
	if !Holds(row, fd) {
		return doc, nil
	}

	t, err := tenant(ctx)
	if err != nil {
		return nil, err
	}
	if err := ClaimIn(row, fd, func(a *pdpb.Asset) (*pdpb.Asset, error) { return s.Claim(ctx, t, a) }); err != nil {
		return nil, err
	}

	v, err := patch.ValueOf(row.Get(fd), fd, patch.SiteField, "")
	if err != nil {
		return nil, status.Errorf(codes.Internal, "%s: %s", fd.Name(), err)
	}
	out := proto.CloneOf(doc)
	out.GetDelta().GetEntries()[at].GetAssign().SetValue(v)

	return out, nil
}

// opaque is whether the entry `e` at the root of a document is one that could
// write a column without naming it where [Store.ClaimPatch] reads:
// by a field key, at the root, that resolves against `md`. The value claimed
// is the plan's, which holds one write a column, and the entry rewritten is
// the one the scan found; an entry that wrote the column unseen beside it
// would be applied after the claimed one, unclaimed.
//
// The engine compiles no such entry today. A path starts at a field key
// (`ormpatch` `compiler.walk`); a container scope at the root, a `move`, a
// `copy`, and a selector at the root that is a range, an append, every entry,
// the set member of a oneof or a key that is not a field are all refused
// (`compiler.container`, `compiler.targets`, `compiler.atColumn`). This is
// the same rule said here, so that an engine that came to compile one is a
// document refused and not a file stored unclaimed; `TestClaimPatchReadsEveryEntry`
// holds the engine to it. A target that is vacant is no column, and is passed
// over, as `on_missing: SKIP` asks; a path into no column, and a key that
// does not resolve, are ones this function cannot say are not the column.
func opaque(md protoreflect.MessageDescriptor, e *patchpb.Entry) bool {
	resolves := func(k *patchpb.Key, vacancy bool) bool {
		if k.WhichKind() != patchpb.Key_Field_case {
			return false
		}
		_, vacant, err := patch.ResolveField(md, k.GetField(), "")
		return err == nil && (vacancy || !vacant)
	}

	if segs := e.GetPath().GetSegments(); len(segs) > 0 {
		// A path never tolerates a miss, so one into no column is no
		// document the engine compiles either.
		return !resolves(segs[0], false)
	}
	if e.WhichScope() != patchpb.Entry_Targets_case {
		return true
	}
	switch e.WhichKind() {
	case patchpb.Entry_Move_case, patchpb.Entry_Copy_case:
		return true
	}
	for _, sel := range e.GetTargets().GetSelectors() {
		if sel.WhichKind() != patchpb.Selector_Key_case || !resolves(sel.GetKey(), true) {
			return true
		}
	}

	return false
}
