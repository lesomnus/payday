package asset

import (
	"context"
	"errors"

	"github.com/lesomnus/flob"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
)

// Copy puts the file `digest` the namespace of `from` holds into the
// namespace of `to` as well, and answers with its digest and size -- what an
// upload of the same bytes for `to` would have answered, and what a row of
// `to` is then written with. It is how a file of one tenant comes to be
// another's without being sent again: the one way a namespace takes a file
// nobody uploaded for it, and so a decision the app makes, in its own code,
// about a caller it has decided may (see the package comment). Nothing in
// this package calls it: not the handler, and not a claim.
//
// The file is linked where the store can link it from the other namespace
// ([flob.Linker]: flob's memory, directory, database, S3 and OPFS stores, two
// namespaces of one instance), which reads no bytes. Where it cannot -- stores
// an app hands in that keep the two tenants in different buckets, or a store
// with no link at all -- the bytes are read from `from` and added to `to`,
// which hashes them as an upload is hashed. Either way `from` keeps its file.
//
// A file `to` holds already is no error and changes nothing. One `from` does
// not hold is NotFound, as a download of it is, and so is a digest that is
// not one; a tenant that is nil is the Internal of a call that named none.
func (s *Store) Copy(ctx context.Context, from, to pdid.Id, digest string) (*pdpb.Asset, error) {
	if from.IsZero() || to.IsZero() {
		return nil, errNoTenant
	}
	if checkDigest(digest) != "" {
		return nil, errNotFound
	}
	d := flob.Digest(digest)

	src := s.stores.Use(NamespaceOf(from))
	size, err := sizeIn(ctx, src, d)
	switch {
	case errors.Is(err, flob.ErrNotExist):
		return nil, errNotFound
	case err != nil:
		return nil, failed(ctx, err)
	}

	answer := pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Digest: digest, Size: size}.Build()}.Build()
	if from == to {
		return answer, nil
	}

	dst := s.stores.Use(NamespaceOf(to))
	if l, ok := flob.AsLinker(dst); ok {
		_, err := l.Link(ctx, d, src)
		switch {
		case err == nil, errors.Is(err, flob.ErrAlreadyExists):
			return answer, nil
		case errors.Is(err, flob.ErrNotExist):
			// What flob answers a source that does not hold it -- erased
			// from `from` since it was looked at -- and also a destination
			// that holds it already, which is the copy done.
			if _, err := sizeIn(ctx, dst, d); err == nil {
				return answer, nil
			}
			return nil, errNotFound
		case !errors.Is(err, flob.ErrIncompatibleStore):
			return nil, failed(ctx, err)
		}
	}

	if _, err := sizeIn(ctx, dst, d); err == nil {
		return answer, nil
	}

	r, _, err := src.Open(ctx, d)
	switch {
	case errors.Is(err, flob.ErrNotExist):
		return nil, errNotFound
	case err != nil:
		return nil, failed(ctx, err)
	}
	defer r.Close()

	// The digest said, so that bytes that are not the file's -- a source
	// that changed under the read -- are refused rather than kept under
	// another name.
	if _, err := dst.Add(ctx, flob.Meta{Digest: d}, r); err != nil && !errors.Is(err, flob.ErrAlreadyExists) {
		return nil, failed(ctx, err)
	}

	return answer, nil
}
