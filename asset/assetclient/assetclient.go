// Package assetclient uploads and downloads the files of a payday app, from
// Go: the other end of the `asset` package's handler, for a command line, a
// service calling another, or a test.
//
//	files, err := assetclient.New("https://acme.example", assetclient.WithAuth(auth.BearerProvider(key)))
//	a, err := files.Upload(ctx, f, assetclient.Name("manual.pdf"), assetclient.MediaType("application/pdf"))
//	// write the row with `a`, by a call like any other
//	r, err := files.Download(ctx, row.GetManual())
//
// # The same credential as a call
//
// An upload and a download are calls of the app's chain (`asset.MethodUpload`
// and `asset.MethodDownload`), and the handler reads a request's headers as
// the metadata of a call. So the credential is what puts one on a call, an
// [auth.Provider], and what it puts in the outgoing metadata goes out as the
// request's headers: one credential for the connection and for the files,
// written once.
//
// # Where the bytes go
//
// An upload asks the server first, with the file's digest and size, which
// are computed here: the server answers that it holds the file already, or
// with a URL its store signed -- a bucket's, where the bytes are sent
// straight to it -- or with its own upload path. A download asks where the
// file is, and is answered with a URL the store signed, or with the bytes. A
// request to a URL the store signed is made anew, and carries nothing of the
// app's: no credential, no metadata, only what the server said to send. It
// is sent with the same [http.Client], so a transport of the client's own
// that adds a credential to every request adds it there too.
//
// A server that does not know the ask -- one before it -- refuses it as a
// body of the wrong type, and the bytes are sent to it as they always were.
//
// # A refusal is a status
//
// The handler answers a refusal as Connect's JSON of a status, and this reads
// it back into one: `status.Code` is the code the server refused with and
// `pderr.Violations` reads its field violations, as for the refusal of a call.
// An answer that is not the handler's -- a proxy's page, a body cut short --
// is a status too, of the code its HTTP status means, so that one `switch` on
// the code reads every failure.
//
// # What it does not carry
//
// The server: neither `asset` nor flob, which a command line or another
// service has no use for. A test holds the import graph to that.
package assetclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
)

// DefaultPath is where a server serves its files unless its `assets.path`
// says otherwise: `asset.DefaultPath`, held equal to it by a test rather than
// imported, for the reason the package comment gives.
const DefaultPath = "/assets/"

// contentType is the one type the handler takes an upload as. Any other is
// refused 415: a form on another origin can post three others with no
// preflight, a cookie riding along.
const contentType = "application/octet-stream"

// Client is the files of one server. Made with [New]; safe for concurrent use.
type Client struct {
	// base is the server's address with no `/` at its end, which a path is
	// appended to.
	base string
	http *http.Client
	auth auth.Provider
	path string
}

// Option is how a [Client] is set up.
type Option func(*Client)

// WithHTTPClient sends the requests with `c` rather than
// [http.DefaultClient]: a transport of its own, a client certificate, a
// timeout. A timeout of the client's is a timeout over the whole transfer,
// the body of a download among it.
func WithHTTPClient(c *http.Client) Option { return func(o *Client) { o.http = c } }

// WithAuth says who is calling, as `p` says it on a call. With none, a request
// carries only what the context's outgoing metadata already holds.
func WithAuth(p auth.Provider) Option { return func(o *Client) { o.auth = p } }

// WithPath is where the server serves its files, for one whose `assets.path`
// is not [DefaultPath]. It begins and ends with a `/`.
func WithPath(p string) Option { return func(o *Client) { o.path = p } }

// New is the files of the server whose HTTP address -- `server.http.addr`, as
// it is reached from here -- is `base`: a URL with a scheme and a host.
//
// The HTTP address and not the gRPC one, which is a different port unless TLS
// serves both on one: the files are served by the second listener, and the
// URL a row keeps is relative to it.
func New(base string, opts ...Option) (*Client, error) {
	u, err := url.Parse(base)
	if err != nil {
		return nil, fmt.Errorf("assetclient: %q: %w", base, err)
	}
	if u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("assetclient: %q: the server's HTTP address is a URL with a scheme and a host, as http://localhost:8080", base)
	}

	if u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("assetclient: %q: the server's HTTP address has no query or fragment", base)
	}

	c := &Client{base: strings.TrimSuffix(u.String(), "/"), http: http.DefaultClient, path: DefaultPath}
	for _, o := range opts {
		o(c)
	}
	if c.http == nil {
		c.http = http.DefaultClient
	}
	if !strings.HasPrefix(c.path, "/") || !strings.HasSuffix(c.path, "/") {
		return nil, fmt.Errorf("assetclient: path %q: it begins and ends with a `/`, as the server's `assets.path` does", c.path)
	}

	return c, nil
}

// UploadOption is something an upload says of the file.
type UploadOption func(*uploading)

type uploading struct {
	tenant    pdid.Id
	name      string
	mediaType string
}

// Tenant is the tenant whose namespace the file goes to, for a row of a
// tenant other than the caller's own, or for a caller of none -- an account
// calling as itself, which has no namespace an upload could mean. A row of
// another tenant takes a file from the store's pool where the store can link
// from it, as every flob store but its HTTP ones can; on a store that cannot,
// the file has to be uploaded for the tenant of the row that will refer to it.
func Tenant(id pdid.Id) UploadOption { return func(u *uploading) { u.tenant = id } }

// Name is what the answer calls the file, `name` on the [pdpb.Asset].
func Name(n string) UploadOption { return func(u *uploading) { u.name = n } }

// MediaType is what the answer says the file is, `media_type` on the
// [pdpb.Asset].
func MediaType(t string) UploadOption { return func(u *uploading) { u.mediaType = t } }

// Upload sends what `r` reads to the namespace of the caller's tenant, or of
// the one [Tenant] names, and answers with the file to write a row with: its
// digest and size, and the [Name] and [MediaType] given.
//
// The name and the type are this side's: the server's answer has neither,
// since the bytes are all an upload sends and the same bytes are one file
// whatever each row calls them.
//
// A reader that can be read again -- an [io.Seeker], a [bytes.Reader], a
// [strings.Reader], a regular file -- is read once for its digest, from where
// it is to its end, and the server is asked where the bytes go; see the note
// on the package. They are then sent from where the reader was, or not at
// all, for a file the server holds already. Any other reader is sent to the
// server as it is read, and the digest is the server's.
//
// What is sent to the server is sent with a `Content-Length` where the reader
// knows its length, which a server refuses 413 before reading any of it when
// it is over the limit; any other is sent chunked, and refused when the limit
// is reached.
func (c *Client) Upload(ctx context.Context, r io.Reader, opts ...UploadOption) (*pdpb.Asset, error) {
	u := uploading{}
	for _, o := range opts {
		o(&u)
	}

	p := c.path
	if !u.tenant.IsZero() {
		p += u.tenant.String()
	}

	a, err := c.upload(ctx, p, r)
	if err != nil {
		return nil, err
	}

	a.SetName(u.name)
	a.SetMediaType(u.mediaType)

	return a, nil
}

// upload is the bytes of `r` to the namespace `p` names: asked about first
// where `r` can be read again, and sent to the server otherwise.
func (c *Client) upload(ctx context.Context, p string, r io.Reader) (*pdpb.Asset, error) {
	rs, ok := r.(io.ReadSeeker)
	if !ok {
		return c.send(ctx, p, r)
	}
	start, err := rs.Seek(0, io.SeekCurrent)
	if err != nil {
		// A pipe or a terminal, which is a file and cannot be read twice.
		return c.send(ctx, p, r)
	}

	h := sha256.New()
	size, err := io.Copy(h, rs)
	if err != nil {
		return nil, grpcstatus.Errorf(codes.InvalidArgument, "the file could not be read: %v", err)
	}
	digest := "sha256:" + hex.EncodeToString(h.Sum(nil))
	rewind := func() error {
		if _, err := rs.Seek(start, io.SeekStart); err != nil {
			return grpcstatus.Errorf(codes.InvalidArgument, "the file could not be read again: %v", err)
		}
		return nil
	}

	to, err := c.ask(ctx, p, digest, size)
	if err != nil {
		return nil, err
	}
	switch {
	case to == nil:
		// A server before the ask, which took it for an upload of the wrong
		// type and kept nothing.
		if err := rewind(); err != nil {
			return nil, err
		}
		return c.send(ctx, p, rs)

	case to.Asset != nil:
		a := &pdpb.Asset{}
		if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(to.Asset, a); err != nil || a.GetRef().GetDigest() != digest {
			return nil, grpcstatus.Errorf(codes.Internal, "POST %s answered an ask about %s with another file: %q", p, digest, clip(to.Asset))
		}
		return a, nil
	}

	if err := rewind(); err != nil {
		return nil, err
	}
	if here, ok := serverPath(to.Upload.URL); ok {
		if to.Upload.Method != http.MethodPost {
			return nil, grpcstatus.Errorf(codes.Internal, "POST %s answered an ask with %s %s, and this server takes the bytes by POST", p, to.Upload.Method, here)
		}
		return c.send(ctx, here, rs)
	}
	if err := c.direct(ctx, to.Upload, io.LimitReader(rs, size), size); err != nil {
		return nil, err
	}

	return pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Digest: digest, Size: size}.Build()}.Build(), nil
}

// asked is the answer to an ask; see `asset.Handler`.
type asked struct {
	Asset  json.RawMessage `json:"asset"`
	Upload *uploadTo       `json:"upload"`
}

// uploadTo is a request to send the bytes with.
type uploadTo struct {
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Expires string            `json:"expires"`
}

// ask asks the server where the bytes of `digest`, `size` long, go for the
// namespace `p` names: nil for a server that does not know the ask.
func (c *Client) ask(ctx context.Context, p, digest string, size int64) (*asked, error) {
	b, err := protojson.Marshal(pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Digest: digest, Size: size}.Build()}.Build())
	if err != nil {
		return nil, err
	}

	req, err := c.request(ctx, http.MethodPost, p, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	res, err := c.do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()

	// What a server before the ask answers a body that is not the bytes,
	// before anything else; the one that knows it never does.
	if res.StatusCode == http.StatusUnsupportedMediaType {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
		return nil, nil
	}
	if res.StatusCode != http.StatusOK {
		return nil, refusal(res)
	}

	b, err = io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return nil, unreachable(req, err)
	}
	var to asked
	if err := json.Unmarshal(b, &to); err != nil || (len(to.Asset) == 0) == (to.Upload == nil) {
		return nil, grpcstatus.Errorf(codes.Internal, "%s %s answered an ask with what is not an answer to one: %q", req.Method, req.URL.Redacted(), clip(b))
	}

	return &to, nil
}

// direct sends `body`, `size` bytes, by the request a store signed: made
// anew, with exactly the headers the server said and nothing of the app's.
// A 412 is the store holding the bytes already -- another upload of the same
// file got there first -- which is what this was for.
func (c *Client) direct(ctx context.Context, to *uploadTo, body io.Reader, size int64) error {
	if err := storeURL(to.URL); err != nil {
		return err
	}
	if to.Method != http.MethodPut && to.Method != http.MethodPost {
		return grpcstatus.Errorf(codes.Internal, "the server answered an ask with %s, which is not a method a file is sent by", to.Method)
	}

	if size == 0 {
		body = http.NoBody
	}
	req, err := http.NewRequestWithContext(ctx, to.Method, to.URL, io.NopCloser(body))
	if err != nil {
		return grpcstatus.Errorf(codes.Internal, "the server answered an ask with a request that cannot be made: %v", err)
	}
	req.ContentLength = size
	for k, v := range to.Headers {
		if strings.EqualFold(k, "Content-Length") {
			// The length is the request's own, which net/http writes from
			// ContentLength; held to it here, since the signature is.
			if v != strconv.FormatInt(size, 10) {
				return grpcstatus.Errorf(codes.Internal, "the server signed an upload of %s bytes, and the file is %d", v, size)
			}
			continue
		}
		req.Header.Set(k, v)
	}

	res, err := c.do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))

	if res.StatusCode/100 == 2 || res.StatusCode == http.StatusPreconditionFailed {
		return nil
	}

	return grpcstatus.Errorf(codeOf(res.StatusCode), "%s %s answered %s", req.Method, req.URL.Redacted(), res.Status)
}

// send is the bytes of `r` to the server's upload path `p`, and the file it
// answers with.
func (c *Client) send(ctx context.Context, p string, r io.Reader) (*pdpb.Asset, error) {
	req, err := c.request(ctx, http.MethodPost, p, r)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", contentType)
	if req.ContentLength == 0 {
		req.ContentLength = lengthOf(r)
	}

	res, err := c.do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusCreated {
		return nil, refusal(res)
	}

	// An answer is a digest and a size; a megabyte of one is not an answer.
	b, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return nil, unreachable(req, err)
	}
	a := &pdpb.Asset{}
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(b, a); err != nil || a.GetRef().GetDigest() == "" {
		return nil, grpcstatus.Errorf(codes.Internal, "%s %s answered %s with what is not a file: %q", req.Method, req.URL.Redacted(), res.Status, clip(b))
	}

	return a, nil
}

// serverPath is `u` when it is a path on the server, which is what the server
// writes for its own upload path; anything else is somewhere else.
func serverPath(u string) (string, bool) {
	v, err := url.Parse(u)
	if err != nil || v.Scheme != "" || v.Host != "" || v.User != nil || !strings.HasPrefix(v.Path, "/") || v.RawQuery != "" || v.Fragment != "" {
		return "", false
	}

	return v.Path, true
}

// storeURL refuses a URL the server answered with as a store's that is not
// one a request can be sent to.
func storeURL(u string) error {
	v, err := url.Parse(u)
	if err != nil || (v.Scheme != "https" && v.Scheme != "http") || v.Host == "" {
		return grpcstatus.Errorf(codes.Internal, "the server answered with %q as where its store is, and that is not a URL of one", u)
	}

	return nil
}

// Download answers with the bytes of `a`: what it carries, for an `embedded`
// one, without a request; and for a `ref`, the body of a GET of its URL, which
// the caller closes -- or, where the server answers with where its store
// keeps the file, of a GET of that, which carries nothing of the app's.
//
// The answer is the bytes and nothing about what they are. The server serves
// every file as `application/octet-stream`; what the file is shown as is the
// row's `media_type`.
func (c *Client) Download(ctx context.Context, a *pdpb.Asset) (io.ReadCloser, error) {
	if a.HasEmbedded() {
		return io.NopCloser(bytes.NewReader(a.GetEmbedded())), nil
	}

	p, err := pathOf(a)
	if err != nil {
		return nil, err
	}

	req, err := c.request(ctx, http.MethodGet, p, nil)
	if err != nil {
		return nil, err
	}
	// Where the file is, rather than a redirect to it, which net/http would
	// follow with every header of this request; a server that keeps the
	// file itself answers with the bytes all the same.
	req.Header.Set("Accept", "application/json")
	res, err := c.do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		defer res.Body.Close()
		return nil, refusal(res)
	}
	if t, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type")); t != "application/json" {
		return res.Body, nil
	}

	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if err != nil {
		return nil, unreachable(req, err)
	}
	var at struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(b, &at); err != nil || at.URL == "" {
		return nil, grpcstatus.Errorf(codes.Internal, "%s %s answered with what is not where the file is: %q", req.Method, req.URL.Redacted(), clip(b))
	}
	if err := storeURL(at.URL); err != nil {
		return nil, err
	}

	// Made anew: nothing of the request above goes to the store.
	direct, err := http.NewRequestWithContext(ctx, http.MethodGet, at.URL, nil)
	if err != nil {
		return nil, grpcstatus.Errorf(codes.Internal, "the server answered with a URL that cannot be requested: %v", err)
	}
	res, err = c.do(direct)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, grpcstatus.Errorf(codeOf(res.StatusCode), "%s %s answered %s", direct.Method, direct.URL.Redacted(), res.Status)
	}

	return res.Body, nil
}

// URL is where `a` is downloaded from: its `ref.url` on the server's address.
// A file with no URL -- `embedded`, or an upload's answer, which no row has
// claimed -- is an error.
//
// A URL that is anything but a path is refused rather than followed, here and
// by [Client.Download]: the server writes a path, and a row that held a URL of
// another host would have the caller's credential sent there.
func (c *Client) URL(a *pdpb.Asset) (string, error) {
	p, err := pathOf(a)
	if err != nil {
		return "", err
	}

	return c.at(p), nil
}

func pathOf(a *pdpb.Asset) (string, error) {
	if !a.HasRef() || a.GetRef().GetUrl() == "" {
		return "", grpcstatus.Error(codes.FailedPrecondition, "the file has no URL: a file is downloaded by the URL a row that claimed it holds, and this is not one")
	}

	u, err := url.Parse(a.GetRef().GetUrl())
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || !strings.HasPrefix(u.Path, "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", grpcstatus.Errorf(codes.InvalidArgument, "the file's URL %q is not a path on the server, which is all a server writes", a.GetRef().GetUrl())
	}

	return u.Path, nil
}

// at is the URL of `p` on the server: the path appended to the address, as a
// Connect transport appends a method's. An address with a path of its own --
// the app behind a proxy at `https://example.com/acme` -- is then one address
// for the calls and the files, where resolving `p` against it would drop the
// prefix and send the files to the proxy's root.
func (c *Client) at(p string) string {
	return c.base + (&url.URL{Path: p}).EscapedPath()
}

// request is a request of `p` on the server, carrying the credential.
func (c *Client) request(ctx context.Context, method, p string, body io.Reader) (*http.Request, error) {
	if c.auth != nil {
		ctx = c.auth.Provide(ctx)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.at(p), body)
	if err != nil {
		return nil, grpcstatus.Errorf(codes.InvalidArgument, "%s %s: %v", method, p, err)
	}

	// The outgoing metadata, as a call would carry it, written as the handler
	// reads a request's headers back into a call's metadata: a `-bin` value
	// in base64. What a provider put there is the credential; anything else
	// the caller put there goes as it would on a call.
	md, _ := metadata.FromOutgoingContext(ctx)
	for k, vs := range md {
		for _, v := range vs {
			if strings.HasSuffix(k, "-bin") {
				v = base64.RawStdEncoding.EncodeToString([]byte(v))
			}
			req.Header.Add(k, v)
		}
	}

	return req, nil
}

func (c *Client) do(req *http.Request) (*http.Response, error) {
	res, err := c.http.Do(req)
	if err != nil {
		return nil, unreachable(req, err)
	}

	return res, nil
}

// unreachable is a request that got no answer, as a status: the context's own
// code when that is what ended it, and Unavailable otherwise -- which is what
// a call that could not reach its server is.
func unreachable(req *http.Request, err error) error {
	if ctxErr := req.Context().Err(); ctxErr != nil {
		return grpcstatus.FromContextError(ctxErr).Err()
	}

	return grpcstatus.Errorf(codes.Unavailable, "%s %s: %v", req.Method, req.URL.Redacted(), err)
}

// lengthOf is how many bytes `r` has left, when it can tell, and -1 for a
// length unknown, which is a body sent chunked. [http.NewRequest] already
// knows the three readers of the standard library that hold their bytes; this
// is the one more that has a length: a file, from where it has got to.
func lengthOf(r io.Reader) int64 {
	if r == nil {
		return 0
	}
	if v, ok := r.(interface{ Len() int }); ok {
		return int64(v.Len())
	}

	f, ok := r.(interface {
		Stat() (fs.FileInfo, error)
		io.Seeker
	})
	if !ok {
		return -1
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return -1
	}
	at, err := f.Seek(0, io.SeekCurrent)
	if err != nil || at > info.Size() {
		return -1
	}

	return info.Size() - at
}

// refusal is an answer that is not the file, as a status.
//
// The handler's is Connect's JSON of the status it refused with, read back
// into it, details and all. Anything else -- a proxy's page, a gateway that
// timed out -- is the code its HTTP status means, as Connect's client reads
// one, and the beginning of what it said.
func refusal(res *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))

	if t, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type")); t == "application/json" {
		if st, ok := fromJson(b); ok {
			return grpcstatus.ErrorProto(st)
		}
	}

	msg := fmt.Sprintf("%s %s answered %s, and not as payday's server does", res.Request.Method, res.Request.URL.Redacted(), res.Status)
	if s := clip(b); s != "" {
		msg += ": " + s
	}

	return grpcstatus.Error(codeOf(res.StatusCode), msg)
}

// wire is a refusal as the handler writes it; see `asset.Handler`.
type wire struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Details []struct {
		Type  string `json:"type"`
		Value string `json:"value"`
	} `json:"details"`
}

// fromJson is the status `b` is the JSON of, and false for a body that is not
// one: not JSON, or a code no status has.
func fromJson(b []byte) (*status.Status, bool) {
	var w wire
	if err := json.Unmarshal(b, &w); err != nil {
		return nil, false
	}
	c, ok := codeNames[w.Code]
	if !ok {
		return nil, false
	}

	st := &status.Status{Code: int32(c), Message: w.Message}
	for _, d := range w.Details {
		v, err := decodeBase64(d.Value)
		if err != nil || d.Type == "" {
			return nil, false
		}
		st.Details = append(st.Details, &anypb.Any{TypeUrl: "type.googleapis.com/" + d.Type, Value: v})
	}

	return st, true
}

// decodeBase64 reads base64 padded or not, as Connect writes it unpadded and
// reads either.
func decodeBase64(v string) ([]byte, error) {
	if b, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(v, "=")); err == nil {
		return b, nil
	}

	return nil, errors.New("not base64")
}

// codeNames are the codes as Connect writes them, which is how the handler
// names the code of a refusal. A test holds them to the handler's.
var codeNames = map[string]codes.Code{
	"canceled":            codes.Canceled,
	"unknown":             codes.Unknown,
	"invalid_argument":    codes.InvalidArgument,
	"deadline_exceeded":   codes.DeadlineExceeded,
	"not_found":           codes.NotFound,
	"already_exists":      codes.AlreadyExists,
	"permission_denied":   codes.PermissionDenied,
	"resource_exhausted":  codes.ResourceExhausted,
	"failed_precondition": codes.FailedPrecondition,
	"aborted":             codes.Aborted,
	"out_of_range":        codes.OutOfRange,
	"unimplemented":       codes.Unimplemented,
	"internal":            codes.Internal,
	"unavailable":         codes.Unavailable,
	"data_loss":           codes.DataLoss,
	"unauthenticated":     codes.Unauthenticated,
}

// codeOf is the code an HTTP status is read as when the answer says no code
// of its own: Connect's reading, and 413 -- which a proxy in front answers a
// body over its own limit with, as a page -- as the too large the handler
// says it is.
func codeOf(s int) codes.Code {
	switch s {
	case http.StatusBadRequest:
		return codes.Internal
	case http.StatusUnauthorized:
		return codes.Unauthenticated
	case http.StatusForbidden:
		return codes.PermissionDenied
	case http.StatusNotFound:
		return codes.Unimplemented
	case http.StatusRequestEntityTooLarge:
		return codes.ResourceExhausted
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return codes.Unavailable
	}

	return codes.Unknown
}

// clip is the start of a body, for a message: a proxy's page is kilobytes of
// markup, and the first line of it is what says which proxy.
func clip(b []byte) string {
	s := strings.TrimSpace(string(b))
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 200 {
		s = s[:200] + "..."
	}

	return s
}
