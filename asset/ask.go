package asset

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/lesomnus/flob"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
)

// ticket is what an ask is answered with: the file, where the namespace holds
// it already and there is nothing to send; or else the request to send its bytes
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
//   - nowhere, when the namespace holds them ([inNamespace]). A size said
//     that is not the file's is refused as a claim refuses it.
//   - straight to the store, by a request it signed for this namespace
//     ([flob.NamespaceUploader]), good for [Options.UploadTTL]: a bucket,
//     which holds the bytes to the digest and the size the signature covers,
//     under a key of this namespace's own. Nothing is in the namespace after
//     it; a claim takes it in ([Store.find]).
//   - to this server's own upload path, [Store.Upload]'s, for a store that
//     cannot sign: a directory, a database, memory.
//
// A store that can sign and does not is not the last of those. It is refused,
// with the cause logged ([Store.sayUnsigned]): one that will not
// ([flob.ErrPresignUnavailable]: the bucket refused what it was asked, or does
// not hold bytes to their digest) for [pderr.NoDirectUpload], which an
// operator has to answer; and one that gave no answer as Unavailable, which
// waiting may. Sent here instead, every client's files would go through a
// server whose deployment was made so that they do not -- its bandwidth, its
// temporary directory, its memory -- and nobody would know until one of them
// ran out. A deployment that would rather have that says so
// ([Options.UploadThroughServer]). A file larger than the store takes in one
// request is [ErrTooLarge] either way.
//
// Only the namespace is asked, and nothing is taken into it. Bytes another
// tenant's namespace holds, or the store's pool, are an upload like any other:
// the answer, and the requests made to the store for it, are those for a
// digest nobody holds. An answer that differed -- "held", where the pool held
// it, as this once answered -- would tell a caller of this tenant whether
// anybody holds a digest and confirm a size guessed for it, and taking the
// bytes in would put a file in this namespace that nobody sent for it (see
// the package comment). [flob.UploadPresigner], which signs a PUT of the
// pool's own key, is not asked for the same reason: what it puts in the pool
// is in no namespace, and only [flob.PoolLinker], by the digest alone, would
// take it into one.
//
// An ask for bytes this tenant uploaded straight to the bucket and has not
// yet written on a row is signed again, not answered held: a signature looks
// at the namespace and not at the upload, and a client told to send the bytes
// again sends the same bytes to the same key, which the bucket takes as
// often as it is sent. Answering held would need the upload looked at, a
// request more for every ask, to spare a client that asked twice.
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

	held := s.stores.Use(NamespaceOf(tenant))
	if t, err := heldTicket(ctx, held, d, size); !errors.Is(err, errUnclaimable) {
		return t, err
	}

	here := ticket{method: http.MethodPost, url: s.path + tenant.String()}
	u, ok := flob.AsNamespaceUploader(held)
	if !ok {
		return here, nil
	}

	// Read before signing, so that the time said is never later than the
	// signature's own.
	expires := time.Now().Add(s.signUp)
	up, err := u.PresignUpload(ctx, d, size, s.signUp)
	if errors.Is(err, flob.ErrAlreadyExists) {
		// In the namespace since the look above: another client's upload
		// of the same bytes for this tenant, taken in by its claim. And gone
		// again, if it is not found now, which is a store to ask again.
		t, held := heldTicket(ctx, held, d, size)
		if !errors.Is(held, errUnclaimable) {
			return t, held
		}
	}
	if err == nil && (up.URL == "" || up.Method == "") {
		err = errors.New("the store signed an upload with no URL")
	}

	switch {
	case err == nil:
		return ticket{method: up.Method, url: up.URL, header: up.Header, expires: expires}, nil
	case errors.Is(err, flob.ErrBlobTooLarge):
		// Whatever a deployment chose: the server's own path is one request
		// to the store too, and is refused what this was.
		return ticket{}, &tooLarge{}
	case ctx.Err() != nil:
		return ticket{}, failed(ctx, err)
	}

	s.sayUnsigned(ctx, err)
	switch {
	case s.through:
		return here, nil
	case errors.Is(err, flob.ErrPresignUnavailable):
		return ticket{}, errNoDirectUpload
	default:
		return ticket{}, errUploadUnanswered
	}
}

// heldTicket is the ticket of a file the namespace `held` holds, and
// [errUnclaimable] where it holds none.
func heldTicket(ctx context.Context, held flob.Store, d flob.Digest, size int64) (ticket, error) {
	n, err := inNamespace(ctx, held, d, size)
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
