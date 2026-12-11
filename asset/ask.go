package asset

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/lesomnus/flob"
	"github.com/lesomnus/otx/log"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
)

// ticket is what an ask is answered with: the file, where the store holds it
// already and there is nothing to send; or else the request to send its bytes
// with.
type ticket struct {
	// held is the file the namespace holds, its digest and size; nil for an
	// upload still to be made.
	held *pdpb.Asset

	method string
	url    string
	// header is what the request carries, each with exactly this value; none
	// for this server's own upload path, which takes the bytes as an upload
	// always has.
	header http.Header
	// expires is when a URL the store signed stops being good; zero for this
	// server's own path.
	expires time.Time
}

// ask is where the bytes of `d`, `size` of them, go for the namespace of
// `tenant`, in this order:
//
//   - nowhere, when the store holds them: in the namespace, or in the pool,
//     from which they are taken into the namespace now, as a claim takes them
//     ([Store.find]). A size said that is not the file's is refused as a
//     claim refuses it.
//   - straight to the store, by a request it signed ([flob.UploadPresigner]),
//     good for [Options.UploadTTL]: a bucket, which holds the bytes to the
//     digest and the size the signature covers. Nothing is in the namespace
//     after it; a claim takes it in.
//   - to this server's own upload path, [Store.Upload]'s, for every store
//     that signs no upload -- one that cannot, one that will not for this
//     file ([flob.ErrPresignUnavailable]: larger than one request takes, a
//     bucket not shown to check the digest), and one that failed to sign,
//     which is logged: a client sent here uploads late, and one refused
//     does not upload at all.
//
// More than [Store.UploadLimit] is [ErrTooLarge] whichever way it would go:
// the limit is the server's, and a bucket is not a way round it.
func (s *Store) ask(ctx context.Context, tenant pdid.Id, d flob.Digest, size int64) (ticket, error) {
	if tenant.IsZero() {
		return ticket{}, errNoTenant
	}
	if size > s.upload {
		return ticket{}, &tooLarge{limit: s.upload}
	}

	if t, err := s.stored(ctx, tenant, d, size); !errors.Is(err, errUnclaimable) {
		return t, err
	}

	here := ticket{method: http.MethodPost, url: s.path + tenant.String()}
	p, ok := flob.AsUploadPresigner(s.stores.Use(NamespaceOf(tenant)))
	if !ok {
		return here, nil
	}

	// Read before signing, so that the time said is never later than the
	// signature's own.
	expires := time.Now().Add(s.signUp)
	up, err := p.PresignAdd(ctx, d, size, s.signUp)
	switch {
	case err == nil && up.Pooled, errors.Is(err, flob.ErrAlreadyExists):
		// Put in the pool, or in the namespace, since [Store.stored] looked:
		// another client's upload of the same bytes.
		t, err := s.stored(ctx, tenant, d, size)
		if errors.Is(err, errUnclaimable) {
			return here, nil
		}
		return t, err
	case err == nil:
		if up.URL == "" || up.Method == "" {
			log.From(ctx).WarnContext(ctx, "asset: the file store signed an upload with no URL; the upload is sent here",
				slog.String("grpc.method", MethodUpload))
			return here, nil
		}
		return ticket{method: up.Method, url: up.URL, header: up.Header, expires: expires}, nil
	case errors.Is(err, flob.ErrPresignUnavailable):
		return here, nil
	case ctx.Err() != nil:
		return ticket{}, failed(ctx, err)
	default:
		log.From(ctx).WarnContext(ctx, "asset: the file store did not sign an upload; the upload is sent here",
			slog.String("grpc.method", MethodUpload),
			slog.Any("err", err),
		)
		return here, nil
	}
}

// stored is the ticket of a file the store holds -- in the namespace, or in its
// pool, then taken into the namespace -- and [errUnclaimable] where it holds
// none.
func (s *Store) stored(ctx context.Context, tenant pdid.Id, d flob.Digest, size int64) (ticket, error) {
	n, err := s.find(ctx, tenant, d, size)
	if err != nil {
		return ticket{}, err
	}

	return ticket{held: pdpb.Asset_builder{
		Ref: pdpb.Asset_Ref_builder{Digest: string(d), Size: n}.Build(),
	}.Build()}, nil
}

// headers are `h` as an answer writes them: one value a name, the name in
// lower case, as HTTP/2 and a signature both read it.
func headers(h http.Header) map[string]string {
	if len(h) == 0 {
		return nil
	}

	out := make(map[string]string, len(h))
	for k, vs := range h {
		if len(vs) > 0 {
			out[strings.ToLower(k)] = vs[0]
		}
	}

	return out
}
