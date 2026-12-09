package asset

import (
	"bytes"
	"context"
	"errors"
	"mime"
	"strings"
	"unicode"

	"github.com/lesomnus/flob"

	"github.com/lesomnus/payday/pderr"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
)

// Claim is what a row keeps of the asset a request wrote: `a`, with its file
// found among what `tenant` holds or has uploaded, and a `ref` of the store's
// own writing. `tenant` is the tenant of the row, which is not always the
// caller's; see the package comment.
//
//   - Nil is nil: a request that did not set the field.
//   - A `ref` is found by its digest in the tenant's namespace, and taken
//     again there, or else in its inbox, and linked from there. One that is
//     in neither -- including one uploaded for another tenant -- is
//     FailedPrecondition, at `ref.digest`: the request is well written and
//     names nothing.
//   - `embedded` is stored in the tenant's namespace, up to the limit.
//
// What it answers with has `ref.size` from the store and `ref.url` from
// [Store.URL]. A request's `url` is not read, and its `size`, said, is held to
// the store's. `name` and `media_type` are kept as they were written, once
// they are a file name and a media type.
//
// A refusal names its field relative to the asset -- `ref.digest`, `name` --
// and the caller puts it under its own with [At], not [pderr.At]: pderr.At
// leaves a FailedPrecondition where it was, and one of Claim's refusals is
// that. `a` is not changed.
func (s *Store) Claim(ctx context.Context, tenant pdid.Id, a *pdpb.Asset) (*pdpb.Asset, error) {
	if a == nil {
		return nil, nil
	}
	if tenant.IsZero() {
		return nil, errNoTenant
	}

	// Everything the request can be told is wrong with it, before the store
	// is asked anything: an `embedded` with a bad name is not stored and then
	// refused.
	var vs []pderr.Violation
	if why := checkName(a.GetName()); why != "" {
		vs = append(vs, pderr.Violation{Field: "name", Why: why})
	}
	if why := checkMediaType(a.GetMediaType()); why != "" {
		vs = append(vs, pderr.Violation{Field: "media_type", Why: why})
	}
	switch a.WhichBody() {
	case pdpb.Asset_Ref_case:
		if why := checkDigest(a.GetRef().GetDigest()); why != "" {
			vs = append(vs, pderr.Violation{Field: "ref.digest", Why: why})
		}
	case pdpb.Asset_Embedded_case:
		if n := int64(len(a.GetEmbedded())); n > s.embedded {
			vs = append(vs, pderr.Violation{Field: "embedded", Why: "larger than the server takes in a call; upload it, and send its digest"})
		}
	default:
		vs = append(vs, pderr.Violation{Why: "names no file: it says neither `ref` nor `embedded`"})
	}
	if len(vs) > 0 {
		return nil, pderr.Invalid(vs...)
	}

	var (
		d    flob.Digest
		size int64
		err  error
	)
	if a.HasRef() {
		d = flob.Digest(a.GetRef().GetDigest())
		size, err = s.link(ctx, tenant, d, a.GetRef().GetSize())
	} else {
		d, size, err = s.embed(ctx, tenant, a.GetEmbedded())
	}
	if err != nil {
		return nil, err
	}

	return pdpb.Asset_builder{
		Ref: pdpb.Asset_Ref_builder{
			Digest: string(d),
			Size:   size,
			Url:    s.URL(tenant, string(d)),
		}.Build(),
		Name:      a.GetName(),
		MediaType: a.GetMediaType(),
	}.Build(), nil
}

// link finds `d` in the tenant's namespace, or links it there from the
// tenant's inbox, and answers with its size.
//
// The size is held to what the request said before the link, so that a
// refused claim leaves the tenant's namespace as it was rather than holding a
// file no row refers to.
//
// A file the tenant holds already is taken again ([refresh]): a comparison
// moves what nothing refers to once the namespace took it longer than a hold
// ago ([Store.Compare]), and the write this claim is for has not committed
// yet, so no row refers to the file until it does. Without it, a row written
// today that refers to a file last claimed a year ago could find the file
// moved between the claim and its commit. Found and then gone -- moved in the
// moment between the look and the refresh -- it is in the inbox, and linked
// back from there as an upload is.
func (s *Store) link(ctx context.Context, tenant pdid.Id, d flob.Digest, said int64) (int64, error) {
	held := s.stores.Use(tenantNamespace(tenant))
	if size, err := sizeIn(ctx, held, d); err == nil {
		if err := checkSize(said, size); err != nil {
			return 0, err
		}
		switch err := refresh(ctx, held, d); {
		case err == nil:
			return size, nil
		case errors.Is(err, flob.ErrNotExist):
		default:
			return 0, failed(ctx, err)
		}
	} else if !errors.Is(err, flob.ErrNotExist) {
		return 0, failed(ctx, err)
	}

	inbox := s.stores.Use(inboxNamespace(tenant))
	size, err := sizeIn(ctx, inbox, d)
	switch {
	case errors.Is(err, flob.ErrNotExist):
		return 0, errUnclaimable
	case err != nil:
		return 0, failed(ctx, err)
	}
	if err := checkSize(said, size); err != nil {
		return 0, err
	}

	linker, ok := flob.AsLinker(held)
	if !ok {
		// [New] asked the same of another namespace of the same stores, so
		// this is stores that answer differently by namespace.
		return 0, failed(ctx, errors.New("the flob store of this tenant cannot link"))
	}
	switch _, err := linker.Link(ctx, d, inbox); {
	case err == nil:
	case errors.Is(err, flob.ErrAlreadyExists):
		// Another claim of the same file, a moment ahead of this one.
	case errors.Is(err, flob.ErrNotExist):
		// Swept between the look and the link.
		return 0, errUnclaimable
	default:
		return 0, failed(ctx, err)
	}

	return size, nil
}

// embed stores `b` in the tenant's namespace and answers with its digest and
// size. The same bytes held already are the same answer, and are taken again
// as [Store.link] takes a file the tenant holds.
func (s *Store) embed(ctx context.Context, tenant pdid.Id, b []byte) (flob.Digest, int64, error) {
	held := s.stores.Use(tenantNamespace(tenant))

	// Twice at most: the second Add is for bytes a comparison moved out in
	// the moment between the first and the refresh, and a moment is not
	// going to come twice.
	for range 2 {
		m, err := held.Add(ctx, flob.Meta{}, bytes.NewReader(b))
		switch {
		case err == nil:
			return m.Digest, int64(len(b)), nil
		case !errors.Is(err, flob.ErrAlreadyExists):
			return "", 0, failed(ctx, err)
		}

		switch err := refresh(ctx, held, m.Digest); {
		case err == nil:
			return m.Digest, int64(len(b)), nil
		case !errors.Is(err, flob.ErrNotExist):
			return "", 0, failed(ctx, err)
		}
	}

	return "", 0, failed(ctx, errors.New("the file was erased each time it was found held"))
}

func sizeIn(ctx context.Context, st flob.Store, d flob.Digest) (int64, error) {
	info, err := st.Stat(ctx, d)
	if err != nil {
		return 0, err
	}

	return info.Size(ctx)
}

func checkSize(said, size int64) error {
	if said == 0 || said == size {
		return nil
	}

	return pderr.Invalidf("ref.size", "is not the size of the file this digest names")
}

// checkDigest says what is wrong with `d` as a digest, or nothing.
//
// SHA-256 alone, and in the one spelling the store answers with, so that a
// row holds a digest written one way. Another algorithm is refused rather than
// looked for: what an upload answers with is SHA-256, so a digest of another
// is one no upload gave, and finding it would mean somebody put it there
// another way.
func checkDigest(d string) string {
	hex, ok := strings.CutPrefix(d, "sha256:")
	if !ok {
		return `is not a digest: "sha256:" and 64 lower-case hex digits`
	}
	if len(hex) != 64 || strings.ContainsFunc(hex, func(r rune) bool {
		return !('0' <= r && r <= '9' || 'a' <= r && r <= 'f')
	}) {
		return `is not a digest: "sha256:" and 64 lower-case hex digits`
	}

	return ""
}

// The longest name kept, in bytes: what most file systems take as one name.
const maxName = 255

// checkName says what is wrong with `v` as a file name, or nothing.
//
// It is what a browser or a CLI may save the file as, so it is held to being
// one name: a separator, or a name that is a step up or nowhere, would be a
// path, and a client that trusted it would write somewhere other than where
// it meant. A control character is refused because it is a way to make the
// name shown differ from the name saved -- a line break that hides the rest.
func checkName(v string) string {
	switch {
	case len(v) > maxName:
		return "longer than 255 bytes"
	case v == "." || v == "..":
		return "is a path, and a name is one file's"
	case strings.ContainsAny(v, `/\`):
		return "holds a path separator, and a name is one file's"
	case strings.ContainsFunc(v, unicode.IsControl):
		return "holds a control character"
	}

	return ""
}

// checkMediaType says what is wrong with `v` as a media type, or nothing.
// Empty is saying none.
//
// It is held to the shape and not to the bytes -- "type/subtype", with
// parameters if any, as RFC 2045 writes it -- so a page reading it reads a
// media type, and what the file really is stays the question of whoever opens
// it.
func checkMediaType(v string) string {
	if v == "" {
		return ""
	}

	// Before parsing, which trims white space -- a line break among it --
	// and would pass a value kept as written that does not read as it was
	// shown.
	if strings.ContainsFunc(v, unicode.IsControl) {
		return "holds a control character"
	}

	t, _, err := mime.ParseMediaType(v)
	if err != nil {
		return "is not a media type"
	}
	if main, sub, ok := strings.Cut(t, "/"); !ok || main == "" || sub == "" {
		return `is not a media type: "type/subtype"`
	}

	return ""
}
