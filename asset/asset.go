// Package asset turns a [pdpb.Asset] a request carries into its bytes, checked
// against what the asset says of them.
//
// An Asset is given as the bytes or as a ref to fetch, and the server is what
// turns either into a copy of its own; see asset.proto. The copy -- where it is
// kept, in what form -- is the app's, and nothing here stores anything. What is
// not the app's to decide is what makes taking an asset safe, and that is what
// this package is:
//
//   - A ref says the digest of its bytes, and what is read is held to it. A ref
//     with no digest is refused rather than read unchecked: the digest is what
//     makes a URL somebody else chose safe to follow.
//   - What is read is bounded before it is read. A size the ref declares past
//     the bound is refused without a request, and a body that runs past it is
//     cut off where it does.
//   - A relative URL is the answering server's own -- a client handing back a
//     ref it was given -- and only that server can open it: [Resolver.Own]. It
//     is never fetched, since fetching it would mean guessing an origin.
//   - An absolute URL is followed only by what the app put in [Resolver.Fetch].
//     Nothing is registered by default.
//
// # Which refs are followed is the app's policy, not a scheme table
//
// A server that fetches a URL a client gave it makes requests on the client's
// behalf, from where the server sits and with what the server holds. A
// `file://` reads the server's disk; an `s3://` reads with the server's
// credentials whatever the client names; an `https://` to an address inside the
// network reaches what the client could not. So there is no registry that
// knows every scheme. [HTTPS] is the one fetcher here, and the client it makes
// by default will not connect to a loopback, private or link-local address --
// checked when it connects, so a name that resolves elsewhere the second time
// does not get past it. [Schemes] is how an app that needs another puts it
// beside that one, by name, knowing what it opened.
//
// # Errors
//
// A refusal of what the request said is an InvalidArgument whose violations
// are placed relative to the asset -- "ref.digest", "ref.url", "embedded" -- so
// the handler places them under its own field with [pderr.At]:
//
//	b, err := r.Bytes(ctx, req.GetSource())
//	if err != nil {
//		return nil, pderr.At("source", err)
//	}
//
// A ref that was well formed and turned out not to hold -- the bytes are not the
// ones it named, the URL did not answer them -- is a FailedPrecondition: there
// was nothing wrong with the request, only with what it pointed at. A fetch that
// could not be made is Unavailable.
package asset

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"net/url"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/pderr"
	"github.com/lesomnus/payday/pdpb"
)

// Sum is the digest of `b` as an Asset carries it: "sha256:<hex>".
func Sum(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

// ParseDigest reads a digest as an Asset carries it, answering the sum. Only
// sha256 is known; another algorithm is refused rather than skipped, since a
// digest nobody checks is a ref nobody checked.
func ParseDigest(s string) ([]byte, error) {
	algo, h, ok := strings.Cut(s, ":")
	switch {
	case s == "":
		return nil, fmt.Errorf("a digest is required, as \"sha256:<hex>\"")
	case !ok || algo != "sha256":
		return nil, fmt.Errorf("%q is not a digest this knows: say \"sha256:<hex>\"", s)
	case len(h) != sha256.Size*2 || strings.ToLower(h) != h:
		return nil, fmt.Errorf("a sha256 digest is %d lowercase hex digits", sha256.Size*2)
	}
	sum, err := hex.DecodeString(h)
	if err != nil {
		return nil, fmt.Errorf("a sha256 digest is %d lowercase hex digits", sha256.Size*2)
	}
	return sum, nil
}

// RefTo is the Asset a server answers with for bytes it keeps at `url`.
func RefTo(url string, b []byte, mediaType string) *pdpb.Asset {
	return pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{
		Url: url, Digest: Sum(b), Size: int64(len(b)), MediaType: mediaType,
	}.Build()}.Build()
}

// Opener reads what one ref names. It answers the bytes as they arrive;
// checking them against the ref is the [Resolver]'s, so an Opener has nothing
// to get wrong about that.
//
// A refusal it makes of the ref itself is an InvalidArgument placed relative to
// the ref -- "url" -- which the Resolver places under "ref".
type Opener interface {
	Open(ctx context.Context, ref *pdpb.Asset_Ref) (io.ReadCloser, error)
}

// OpenerFunc is an [Opener] that is a function.
type OpenerFunc func(ctx context.Context, ref *pdpb.Asset_Ref) (io.ReadCloser, error)

func (f OpenerFunc) Open(ctx context.Context, ref *pdpb.Asset_Ref) (io.ReadCloser, error) {
	return f(ctx, ref)
}

// Resolver reads an Asset a request carries.
type Resolver struct {
	// Limit is the most bytes an asset may be, embedded or fetched. Required:
	// a Resolver with none refuses everything, as a bug at the call site.
	Limit int64

	// Own opens a relative URL: one this server answered with and a client
	// handed back. Nil refuses them.
	Own Opener

	// Fetch opens an absolute URL. Nil refuses them. See the package comment
	// for why there is no default.
	Fetch Opener
}

// Bytes reads the asset whole, checked. See [Resolver.Open].
func (r Resolver) Bytes(ctx context.Context, a *pdpb.Asset) ([]byte, error) {
	if a.WhichBody() == pdpb.Asset_Embedded_case {
		if err := r.embedded(a); err != nil {
			return nil, err
		}
		return a.GetEmbedded(), nil
	}
	rc, err := r.Open(ctx, a)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

// Open reads the asset as it arrives. What is read is held to the ref as it
// goes: past the limit or past the declared size the read fails there, and a
// digest that does not match fails the read that would have been the end of
// it, in place of io.EOF. So nothing read is known good until the end is
// reached -- a caller writes into somewhere it can throw away, and keeps it
// only once the reader has answered io.EOF.
func (r Resolver) Open(ctx context.Context, a *pdpb.Asset) (io.ReadCloser, error) {
	if r.Limit <= 0 {
		return nil, status.Error(codes.Internal, "an asset.Resolver with no Limit takes nothing")
	}
	switch a.WhichBody() {
	case pdpb.Asset_Embedded_case:
		if err := r.embedded(a); err != nil {
			return nil, err
		}
		return io.NopCloser(bytes.NewReader(a.GetEmbedded())), nil
	case pdpb.Asset_Ref_case:
	default:
		return nil, pderr.Invalidf("", "an asset is its bytes or a ref, and this is neither")
	}

	ref := a.GetRef()
	want, err := ParseDigest(ref.GetDigest())
	if err != nil {
		return nil, pderr.Invalidf("ref.digest", "%s", err)
	}
	switch {
	case ref.GetSize() < 0:
		return nil, pderr.Invalidf("ref.size", "a size is not negative")
	case ref.GetSize() > r.Limit:
		return nil, pderr.Invalidf("ref.size", "%d bytes is more than the %d taken", ref.GetSize(), r.Limit)
	}
	u, err := url.Parse(ref.GetUrl())
	if err != nil || ref.GetUrl() == "" {
		return nil, pderr.Invalidf("ref.url", "not a URL: %q", ref.GetUrl())
	}

	opener := r.Fetch
	switch {
	case u.Scheme == "" && u.Host == "":
		if opener = r.Own; opener == nil {
			return nil, pderr.Invalidf("ref.url", "a relative URL is the server's that answered with it, and this one keeps none")
		}
	case u.Scheme == "":
		return nil, pderr.Invalidf("ref.url", "a URL with a host says its scheme")
	case opener == nil:
		return nil, pderr.Invalidf("ref.url", "this server does not fetch from URLs")
	}
	rc, err := opener.Open(ctx, ref)
	if err != nil {
		return nil, pderr.At("ref", err)
	}
	return &verified{rc: rc, r: io.LimitReader(rc, r.Limit+1), h: sha256.New(), want: want, size: ref.GetSize(), limit: r.Limit}, nil
}

func (r Resolver) embedded(a *pdpb.Asset) error {
	if r.Limit <= 0 {
		return status.Error(codes.Internal, "an asset.Resolver with no Limit takes nothing")
	}
	if n := int64(len(a.GetEmbedded())); n > r.Limit {
		return pderr.Invalidf("embedded", "%d bytes is more than the %d taken", n, r.Limit)
	}
	return nil
}

// verified is what a ref opened reads through.
type verified struct {
	rc    io.Closer
	r     io.Reader
	h     hash.Hash
	want  []byte
	size  int64 // 0 when the ref did not say
	limit int64
	n     int64
	err   error
}

func (v *verified) Read(p []byte) (int, error) {
	if v.err != nil {
		return 0, v.err
	}
	n, err := v.r.Read(p)
	v.h.Write(p[:n])
	v.n += int64(n)
	switch {
	case v.n > v.limit:
		v.err = status.Errorf(codes.FailedPrecondition, "what the ref answers is more than the %d bytes taken", v.limit)
	case v.size > 0 && v.n > v.size:
		v.err = status.Errorf(codes.FailedPrecondition, "what the ref answers is more than the %d bytes it says", v.size)
	case err == io.EOF && v.size > 0 && v.n != v.size:
		v.err = status.Errorf(codes.FailedPrecondition, "what the ref answers is %d bytes, not the %d it says", v.n, v.size)
	case err == io.EOF && subtle.ConstantTimeCompare(v.h.Sum(nil), v.want) != 1:
		// Not the digest of what arrived: to whoever asked for an address
		// they could not otherwise read, it would be a fingerprint of it.
		v.err = status.Error(codes.FailedPrecondition, "what the ref answers is not what its digest says")
	case err != nil:
		v.err = err
	}
	if v.err != nil {
		return n, v.err
	}
	return n, nil
}

func (v *verified) Close() error { return v.rc.Close() }

// Schemes opens an absolute URL with the Opener named for its scheme, and
// refuses one it has none for.
type Schemes map[string]Opener

func (s Schemes) Open(ctx context.Context, ref *pdpb.Asset_Ref) (io.ReadCloser, error) {
	u, err := url.Parse(ref.GetUrl())
	if err != nil {
		return nil, pderr.Invalidf("url", "not a URL: %q", ref.GetUrl())
	}
	o, ok := s[u.Scheme]
	if !ok {
		return nil, pderr.Invalidf("url", "this server does not fetch %s URLs", u.Scheme)
	}
	return o.Open(ctx, ref)
}
