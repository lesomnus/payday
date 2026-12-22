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
// found among what `tenant`'s namespace holds, and a `ref` of the store's own
// writing. `tenant` is the tenant of the row, which is not always the
// caller's; see the package comment.
//
//   - Nil is nil: a request that did not set the field.
//   - A `ref` is found by its digest in the tenant's namespace, or, on a
//     store a client uploads straight to, in the tenant's own upload there,
//     which is taken into the namespace now ([flob.NamespaceUploader]); and
//     nowhere else. One neither holds is FailedPrecondition, at
//     `ref.digest`: the request is well written and names nothing of this
//     tenant's -- the same refusal, by the same requests to the store,
//     whether another tenant holds the digest or nobody does.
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
		size, err = s.find(ctx, tenant, d, a.GetRef().GetSize())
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

// find is the size of `d` in the tenant's namespace, held to what the
// request said, and [errUnclaimable] where the namespace does not hold it.
// Where it does not and the store takes uploads made straight to it for one
// namespace ([flob.NamespaceUploader]: a bucket), the tenant's own upload of
// `d` is taken in now, and found.
//
// The namespace and its own upload, and nothing else. A file another tenant's
// namespace holds, or the store's pool -- where flob keeps one copy of the
// bytes for every namespace -- is not looked for, and not taken in.
// [flob.PoolLinker] would put the file in this namespace on the strength of
// its digest alone: that is how a caller of one tenant who knew a digest of
// another's once got the file into its own namespace and downloaded it from
// there, and how the three answers an ask gave told whether anybody held a
// digest at all and confirmed a size guessed for it. An upload straight to a
// bucket is not that: the bucket keeps it under the namespace the URL was
// signed for, so what [flob.NamespaceUploader.TakeUpload] takes is bytes
// somebody sent for this tenant, and for a digest only another tenant's
// upload put in the pool it is [flob.ErrNotExist], by the same requests as a
// digest nobody holds. Who sent the bytes for which tenant is what puts a
// file in a namespace (see the package comment); a copy between two is
// [Store.Copy], the app's to call.
//
// This is the one place a claim looks. An ask ([Store.ask]) looks only in
// the namespace ([inNamespace]) and takes nothing in: the bytes it asks about
// are still to be sent, and a take is a claim's.
func (s *Store) find(ctx context.Context, tenant pdid.Id, d flob.Digest, said int64) (int64, error) {
	held := s.stores.Use(NamespaceOf(tenant))
	size, err := inNamespace(ctx, held, d, said)
	if !errors.Is(err, errUnclaimable) {
		return size, err
	}

	u, ok := flob.AsNamespaceUploader(held)
	if !ok {
		return 0, errUnclaimable
	}

	// The size said, which the take holds the upload to. Zero is the
	// upload's own size to flob, as zero is "any size" for a file the
	// namespace holds; harmless here, since the upload is this tenant's and
	// its size was fixed by the signature it was sent with -- a size
	// checked, not one that grants anything.
	m, err := u.TakeUpload(ctx, flob.Meta{Digest: d, Size: said})
	switch {
	case err == nil:
		return m.Size, nil
	case errors.Is(err, flob.ErrAlreadyExists):
		// Taken in by another claim of the same upload since the look
		// above, or by a take that wrote the reference and stopped: the
		// namespace holds it, which is all this asked.
		return inNamespace(ctx, held, d, said)
	case errors.Is(err, flob.ErrNotExist):
		return 0, errUnclaimable
	case errors.Is(err, flob.ErrDigestMismatch) && said != 0:
		// What flob answers a size said that is not the upload's, having
		// taken nothing: the refusal of the same mistake about a file the
		// namespace holds. flob answers it as well for an upload whose
		// stored checksum is not the digest's, which only something other
		// than a URL it signed could have written and which these words
		// then misname; with no size said, that one is the store's failure
		// below.
		return 0, wrongSize()
	default:
		return 0, failed(ctx, err)
	}
}

// inNamespace is the size of `d` in `held`, a tenant's namespace, held to the
// size said; [errUnclaimable] where the namespace does not hold it.
func inNamespace(ctx context.Context, held flob.Store, d flob.Digest, said int64) (int64, error) {
	size, err := sizeIn(ctx, held, d)
	switch {
	case err == nil:
	case errors.Is(err, flob.ErrNotExist):
		return 0, errUnclaimable
	default:
		return 0, failed(ctx, err)
	}
	if err := checkSize(said, size); err != nil {
		return 0, err
	}

	return size, nil
}

// embed stores `b` in the tenant's namespace and answers with its digest and
// size. The same bytes held already are the same answer.
func (s *Store) embed(ctx context.Context, tenant pdid.Id, b []byte) (flob.Digest, int64, error) {
	m, err := s.stores.Use(NamespaceOf(tenant)).Add(ctx, flob.Meta{}, bytes.NewReader(b))
	if err != nil && !errors.Is(err, flob.ErrAlreadyExists) {
		return "", 0, failed(ctx, err)
	}

	return m.Digest, int64(len(b)), nil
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

	return wrongSize()
}

func wrongSize() error {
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
