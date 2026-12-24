package asset

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/lesomnus/flob"
	"github.com/lesomnus/otx/log"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pderr"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/webcall"
)

// The names an upload and a download are asked about by: what a policy is
// handed as `gate.Call.Action`, what the limiter's cost and the closed methods
// are asked of, and what `grpc.Method` answers inside the chain.
//
// Two methods of a service no `.proto` declares. A declared service would be
// one a gRPC client can call and a transcoder can route, and neither can carry
// the bytes: the point of the handler is that they do not travel in a
// message. So the names are only names, in gRPC's shape so that everything
// that reads one reads these without knowing they are different.
const (
	MethodUpload   = "/payday.AssetService/Upload"
	MethodDownload = "/payday.AssetService/Download"
)

// Handler serves the files of a [Store] over HTTP: an upload to a tenant's
// namespace, and a download of what one holds. Made with [NewHandler], and
// put on a mux with [Handler.Mount].
//
//	POST <path>                        the namespace of the caller's own tenant
//	POST <path><name>                  the namespace `name` names
//	GET, HEAD <path><name>/<digest>    a file the namespace `name` names holds
//
// A name is one of three spellings of a tenant: its identifier, as payday
// writes one; `_`, the caller's own; and `@alias`, the tenant of that alias,
// on a handler given [WithAliases]. A digest is `sha256:` and 64 lower-case
// hex digits. A path that is none of these is 404 -- an identifier in another
// spelling among it, and `@alias` on a handler that resolves none -- and a
// method a path does not take is 405.
//
// `_` and `@alias` are resolved inside the chain, as the call's last word,
// after the app's interceptors admitted it: the caller's own tenant is what
// authentication put there, and an alias is looked up only for a caller the
// limiter and the policy let through, rather than for anybody who sends one.
// What the chain sees as the request's `ref.url` is therefore the path as it
// was sent. Every URL the handler writes -- in an answer to an ask, and every
// `ref.url` a claim writes -- holds the identifier: an alias can change, and
// a URL a row keeps cannot.
//
// # Through the app's chain
//
// Each request is a call of [MethodUpload] or [MethodDownload] through the
// unary interceptors the app's gRPC server runs -- the same instances, so the
// same limiter's bucket and the same access record -- made to look as a call
// the HTTP transcoder hands over looks: its headers are the incoming
// metadata, by the rules grpc-go's own `ServeHTTP` reads them by, the
// connection is the peer, and what an interceptor sets with `grpc.SetHeader`
// or `grpc.SetTrailer` is written on the response, whether the call was
// admitted or refused -- a session cookie cleared on the way to a 401 among
// it. The messages an interceptor sees are a [pdpb.Asset] each way, and the
// request's `ref.url` is the path the request was sent to -- the name in it,
// and for a download the digest too, which is also `ref.digest`; an ask's
// request carries its digest and size -- so that an interceptor of the app's
// own can decide by either. It is `webcall` that does it, which an app's own
// route is served through too.
//
// Rather than the limiter, the record and the policy wired again beside the
// chain, which is a handler every new interceptor would have to be added to
// by hand, and the one an app forgot would be the door it was missing from.
//
// What the chain does is admit, and the handler adds one thing to it: the
// tenant in the path is the caller's own ([OwnTenant]), asked once the name is
// resolved. An app whose callers reach another tenant's files says which with
// [WithTenantRule] -- the tenants the wall lets the call see ([InScope]), or
// any ([AnyTenant]) -- rather than in an interceptor of its own, which is
// handed the path as it was sent, `_` and `@alias` unresolved.
// What the handler does hold to is the namespace: an upload lands in the one
// the path names, or is signed for it, and an ask and a download look in it
// and nowhere else (see the package comment). Inside the chain, a download of
// a digest the namespace does not hold is refused NotFound, in the same words
// as an alias that names no tenant and as a tenant the rule refused -- and in
// the same words whether another tenant holds that digest or nobody does.
//
// The bytes are moved once the chain has answered, on a context that keeps
// what the chain put there and not its deadline: the deadline a unary call is
// given is a call's, and a file of a gigabyte is not one call's worth of
// time. It ends when the request does.
//
// # What it does not run
//
// The stream interceptors, which no request here is, and the server's stats
// handlers: neither the trace nor the log's record of a call is made of a
// request here, because gRPC calls those and gRPC is not what serves it.
//
// # An upload, and asking where to send one
//
// A POST is one of two bodies, told apart by its type; any other type is 415.
//
// `application/octet-stream` is the bytes. They are answered 201 for bytes
// the namespace did not hold and 200 for bytes it did, with the [pdpb.Asset]
// as JSON -- its digest and size, and no URL, which is a row's to hold -- and
// its digest as the ETag.
//
// `application/json` is an ask: a [pdpb.Asset] whose `ref` says the digest and
// the size of the file the client holds, and nothing else. It is answered 200
// with one of three, as JSON:
//
//	{"asset": {"ref": {"digest": "sha256:…", "size": "12"}}}
//	{"upload": {"method": "PUT", "url": "https://bucket.example/…", "headers": {…}, "expires": "2026-12-11T10:05:00Z"}}
//	{"upload": {"method": "POST", "url": "/files/<tenant>"}}
//
// The first is that the namespace the path names holds the file, and nothing
// is to be sent: the answer is what the bytes would have been answered with.
// The second is a request the store signed for that namespace
// ([flob.NamespaceUploader]): the bytes are its whole body, sent with exactly
// the headers given -- the size and the digest among them, which the bucket
// holds the bytes to -- and nothing else, the credential of this server above
// all, until `expires`. The bytes are then the namespace's own upload, which a
// claim of a row of that tenant takes in, and nobody else's. The third is
// this server's own upload path, with the identifier in it, where the bytes
// are sent as above: a store that cannot sign. One that can and does not is a
// refusal ([pderr.NoDirectUpload], or Unavailable where it gave no answer). A
// URL that is a path is this server's; any other is not,
// and is sent nothing of the app's.
//
// Which is asked of that namespace alone: a digest another tenant holds is
// answered as one nobody holds, the second or the third, by the same requests
// to the store. See [Store.ask] for which, and why.
//
// An ask is held to [Store.UploadLimit] by the size it says, 413 as for the
// bytes. It is a call of [MethodUpload] as the upload of the bytes is, and an
// upload by the third answer is a second.
//
// # A download
//
// A `GET` admitted of a store that signs URLs ([flob.Presigner], S3's) is
// answered 307 to a URL the store signed, good for [Options.RedirectTTL]:
// the bytes go from the bucket to the client and not through this server.
// The response the client then reads is the bucket's, its headers among it.
// That is for a link followed and an `<img src>`.
//
// A client that sends headers of its own -- a credential, `payday-identity`
// -- follows a 307 with them, to the bucket, where they are of no use, and
// a browser asks the bucket's CORS about each of them first. So it asks for
// the location instead: `Accept: application/json` and no other type. A
// store that signs is then answered 200 with `{"url": "…", "expires": "…"}`,
// and the client GETs that URL with nothing of its own. A store that signs
// none, or failed to, is answered with the bytes, as below; the client tells
// the two apart by the answer's type.
//
// A `HEAD`, a store that signs none, and a store that failed to sign are
// answered with the bytes. A download served here is the file as
// `http.ServeContent` serves one: ranges, a conditional request on the
// digest, `HEAD`. Every header is of the handler's own writing: the type is
// `application/octet-stream` whatever the file is, the content is told not to
// be sniffed, rendered or framed, and nothing a request said or a row stored
// is written into a header.
//
// # A refusal
//
// A refusal is written as a transcoded call's is -- the status a code is
// given over HTTP and Connect's JSON of it -- so a client reads both alike.
// One status differs from the code's, as it does for a call: an upload larger
// than the store takes is 413 and not 429, the rate limit's, though both are
// `resource_exhausted`; a client told 429 waits and sends the same request
// again.
type Handler struct {
	store   *Store
	door    *webcall.Door
	aliases func(ctx context.Context, alias string) (pdid.Id, error)
	tenants TenantRule
}

// HandlerOption is how a [Handler] is set up besides its store and chain.
type HandlerOption func(*Handler)

// WithAliases resolves the name `@alias` in a path to the tenant of that
// alias, by `resolve`: an app hands in its own lookup of a tenant by alias,
// the generated `Ungated.Tenant().Get`. Without it, `@alias` is no route.
//
// It is called inside the chain, after the interceptors admitted the call,
// with the call's context. An alias that names no tenant is answered by
// `resolve` as the app's `Get` answers it, NotFound -- or a nil identifier --
// and the handler answers that as it answers a digest that is not there.
func WithAliases(resolve func(ctx context.Context, alias string) (pdid.Id, error)) HandlerOption {
	return func(h *Handler) { h.aliases = resolve }
}

// WithTenantRule holds the tenant a path names to `rule`, in place of
// [OwnTenant]: which tenants' namespaces a caller may upload to and download from, which the chain does
// not decide, since what it is handed is the path as it was sent. The rule is
// asked inside the chain, after the interceptors admitted the call, once `_`
// or `@alias` is resolved to the tenant it names, and before the store is
// asked anything of the digest -- for an upload of the bytes, an ask, and a
// download, the one answered with a URL the store signed among it, which is
// signed only for a call the rule admitted. So a bucket is not signed a URL,
// and a namespace is not asked whether it holds a digest, for a call that may
// not name it.
//
//	asset.NewHandler(ctx, s.Assets, chain, asset.WithAliases(…), asset.WithTenantRule(asset.InScope))
//
// A refusal ([ErrTenantRefused]) is answered as a tenant that is not there:
// see there for the words, and why. Nil panics: a caller that may name any
// tenant is [AnyTenant], said.
//
// The handler is the one door a caller names a tenant by, so it is the one
// this holds. A claim is asked for the tenant of the row, which the wall and
// the gate already decided the caller may write; [Store.Copy] is the app's
// own code, which decides before it calls.
func WithTenantRule(rule TenantRule) HandlerOption {
	if rule == nil {
		panic("asset.WithTenantRule: a rule, and this is nil; leave the option out for the caller's own tenant, or say asset.AnyTenant")
	}

	return func(h *Handler) { h.tenants = rule }
}

// NewHandler serves `s`'s files through `chain`, the unary half of the chain
// the app's gRPC server runs; nil runs none.
//
// `ctx` is the app's, and each request is served with what it carries -- the
// logger and the telemetry -- as a gRPC call is handed what the server was
// started with by its stats handler. A request otherwise logs to nowhere;
// nil is that.
func NewHandler(ctx context.Context, s *Store, chain grpc.UnaryServerInterceptor, opts ...HandlerOption) *Handler {
	h := &Handler{store: s, door: webcall.New(ctx, chain), tenants: OwnTenant}
	for _, o := range opts {
		o(h)
	}

	return h
}

// Mount puts the handler on `mux` at [Store.Path], and at the path without its
// last slash, for an upload to the caller's own tenant's namespace written
// either way.
//
// Both, because a mux given only the first answers `POST /files` with a
// redirect to `/files/`, and a client that follows a 301 to a POST follows it
// with a GET: the upload is lost and a 405 is all that is said about it.
func (h *Handler) Mount(mux *http.ServeMux) {
	mux.Handle(h.store.path, h)
	if bare := strings.TrimSuffix(h.store.path, "/"); bare != "" {
		mux.Handle(bare, h)
	}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := h.door.Context(r)

	rw := &webcall.Response{ResponseWriter: w}
	method := MethodDownload
	if r.Method == http.MethodPost {
		method = MethodUpload
	}
	// The bytes are moved after the chain, whose own recovery covers only
	// what ran inside it.
	defer webcall.Recover(ctx, rw, method)

	n, digest, ok := h.route(r.URL.Path)
	switch {
	case !ok:
		webcall.Answer(rw, http.StatusNotFound, status.New(codes.Unimplemented,
			fmt.Sprintf("%s is not a route of this server", r.URL.Path)))

	case digest == "":
		if r.Method != http.MethodPost {
			refuseMethod(rw, r, http.MethodPost)
			return
		}
		h.upload(ctx, rw, w, r, n)

	default:
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			refuseMethod(rw, r, http.MethodGet, http.MethodHead)
			return
		}
		h.download(ctx, rw, r, n, digest)
	}
}

// name is the tenant a path names, in one of its three spellings: an
// identifier, the caller's own, or an alias. The zero value is the caller's
// own, which is also what a path that names none means.
type name struct {
	id    pdid.Id
	alias string
}

// route is what `path` names: a tenant, and a digest, or none for an upload.
// A path that names neither shape is not ok.
func (h *Handler) route(path string) (name, string, bool) {
	rest, ok := strings.CutPrefix(path, h.store.path)
	if !ok {
		// The path without its last slash, which [Handler.Mount] puts here
		// too, and nothing else.
		if path != strings.TrimSuffix(h.store.path, "/") {
			return name{}, "", false
		}
		rest = ""
	}
	if rest == "" {
		return name{}, "", true
	}

	t, digest, _ := strings.Cut(rest, "/")
	if strings.Contains(rest, "/") && checkDigest(digest) != "" {
		return name{}, "", false
	}

	switch {
	case t == "_":
		return name{}, digest, true
	case strings.HasPrefix(t, "@"):
		if h.aliases == nil || len(t) == 1 {
			return name{}, "", false
		}
		return name{alias: t[1:]}, digest, true
	}

	tenant, err := pdid.Parse(t)
	// The one spelling: an identifier parsed from another -- upper case, no
	// dashes -- would be a second URL of the same files, and a URL is what a
	// row keeps.
	if err != nil || tenant.IsZero() || tenant.String() != t {
		return name{}, "", false
	}

	return name{id: tenant}, digest, true
}

// resolve is the tenant `n` names, inside the chain: the caller's own, which
// only the chain knows, since it is what put the frame there; and an alias's,
// by the app's lookup. `missing` is what an alias that names no tenant is
// answered with.
func (h *Handler) resolve(ctx context.Context, n name, missing error) (pdid.Id, error) {
	switch {
	case !n.id.IsZero():
		return n.id, nil
	case n.alias != "":
		id, err := h.aliases(ctx, n.alias)
		if status.Code(err) == codes.NotFound || err == nil && id.IsZero() {
			return pdid.Nil, missing
		}
		if err != nil {
			return pdid.Nil, err
		}
		return id, nil
	}

	f, ok := frame.From(ctx)
	if !ok || f.Tenant.IsZero() {
		return pdid.Nil, errNoOwnTenant
	}

	return f.Tenant, nil
}

// upload is a POST: the bytes, or an ask where to send them; see [Handler].
//
// `raw` is the writer net/http handed over, which [http.MaxBytesReader] has to
// be given to tell the server to stop reading a body that is too long; `w` is
// the same writer, watched.
func (h *Handler) upload(ctx context.Context, w *webcall.Response, raw http.ResponseWriter, r *http.Request, n name) {
	// What the request is before who sent it, as a call's body that does not
	// parse is refused before any interceptor is called: neither says
	// anything of what the server holds.
	//
	// Two types, neither of which a page on another origin can send without
	// asking first: a form posts `multipart/form-data`, `text/plain` or
	// `application/x-www-form-urlencoded` with no preflight, and a cookie
	// along with it.
	t, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	switch {
	case err == nil && t == "application/octet-stream":
		h.uploadBytes(ctx, w, raw, r, n)
	case err == nil && t == "application/json":
		h.ask(ctx, w, raw, r, n)
	default:
		webcall.Answer(w, http.StatusUnsupportedMediaType, status.New(codes.InvalidArgument,
			fmt.Sprintf("%s takes a body of application/octet-stream, or application/json to ask where to send one, and this is %q", r.URL.Path, r.Header.Get("Content-Type"))))
	}
}

// uploadBytes is a POST of the bytes: admitted by the chain, and then the
// body, into the namespace `n` names.
func (h *Handler) uploadBytes(ctx context.Context, w *webcall.Response, raw http.ResponseWriter, r *http.Request, n name) {
	if r.ContentLength > h.store.upload {
		fail(ctx, w, MethodUpload, &tooLarge{limit: h.store.upload})
		return
	}

	req := pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Url: r.URL.Path}.Build()}.Build()

	var (
		admitted context.Context
		target   pdid.Id
	)
	_, err := webcall.Call(h.door, w, r, MethodUpload, req, func(ctx context.Context, _ *pdpb.Asset) (*pdpb.Asset, error) {
		t, err := h.resolve(ctx, n, errNoTenantNamed)
		if err != nil {
			return nil, err
		}
		if err := h.admit(ctx, t, MethodUpload, errNoTenantNamed); err != nil {
			return nil, err
		}

		admitted, target = ctx, t
		// The answer the chain sees has no file in it: the bytes are not
		// read until it has answered, so there is no digest yet.
		return &pdpb.Asset{}, nil
	})
	if err != nil {
		fail(ctx, w, MethodUpload, err)
		return
	}

	ctx, stop := webcall.Transfer(admitted, r)
	defer stop()

	// The store holds to the limit whatever the request said; this is what
	// stops the server reading on past it. A body cut at the limit makes
	// net/http close the connection once the 413 is written, rather than
	// drain a body of any length to keep it open.
	body := &body{r: http.MaxBytesReader(raw, r.Body, h.store.upload)}
	a, created, err := h.store.Upload(ctx, target, body)
	if err != nil {
		if body.err != nil && !errors.Is(err, ErrTooLarge) {
			// The request's body and not the store: the client went away
			// or sent less than it said. Nobody is waiting for the answer,
			// and the store has nothing to be logged about.
			err = status.Error(codes.InvalidArgument, "the body could not be read whole")
			if r.Context().Err() != nil {
				err = status.FromContextError(r.Context().Err()).Err()
			}
		}
		fail(ctx, w, MethodUpload, err)
		return
	}

	b, err := protojson.Marshal(a)
	if err != nil {
		fail(ctx, w, MethodUpload, err)
		return
	}

	code := http.StatusOK
	if created {
		code = http.StatusCreated
	}
	hd := w.Header()
	hd.Set("Content-Type", "application/json")
	hd.Set("ETag", `"`+a.GetRef().GetDigest()+`"`)
	w.WriteHeader(code)
	_, _ = w.Write(b)
}

// The most an ask's body may be: a digest and a size are a hundred bytes, and
// this is room for a client that writes them with white space.
const maxAsk = 4 << 10

// ask is a POST of a JSON [pdpb.Asset] whose `ref` says the digest and the
// size of a file: answered with where its bytes go, or that they need not go
// anywhere. See [Handler] for the answers, and [Store.ask] for which.
func (h *Handler) ask(ctx context.Context, w *webcall.Response, raw http.ResponseWriter, r *http.Request, n name) {
	// Read and checked before the chain, as a call's body is parsed before
	// any interceptor is called; and held to the limit by the size it says,
	// as the bytes are held by the length they say.
	b, err := io.ReadAll(http.MaxBytesReader(raw, r.Body, maxAsk))
	if err != nil {
		fail(ctx, w, MethodUpload, status.Error(codes.InvalidArgument, "an ask is a file's digest and size, and this body is longer than one or could not be read whole"))
		return
	}
	// A field this server does not know is ignored, as a call's JSON body is
	// read (`web`): refused, a client newer than the server could not ask.
	said := &pdpb.Asset{}
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(b, said); err != nil {
		fail(ctx, w, MethodUpload, status.Errorf(codes.InvalidArgument, "an ask is a payday.Asset as JSON: %v", err))
		return
	}
	if err := checkAsk(said); err != nil {
		fail(ctx, w, MethodUpload, err)
		return
	}
	d, size := flob.Digest(said.GetRef().GetDigest()), said.GetRef().GetSize()
	if size > h.store.upload {
		fail(ctx, w, MethodUpload, &tooLarge{limit: h.store.upload})
		return
	}

	req := pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Digest: string(d), Size: size, Url: r.URL.Path}.Build()}.Build()

	var answer ticket
	_, err = webcall.Call(h.door, w, r, MethodUpload, req, func(ctx context.Context, _ *pdpb.Asset) (*pdpb.Asset, error) {
		t, err := h.resolve(ctx, n, errNoTenantNamed)
		if err != nil {
			return nil, err
		}
		// Before the store is asked: the answer says whether the namespace
		// holds the digest, and a signed one is a way into it.
		if err := h.admit(ctx, t, MethodUpload, errNoTenantNamed); err != nil {
			return nil, err
		}

		answer, err = h.store.ask(ctx, t, d, size)
		if err != nil {
			return nil, err
		}
		if answer.held != nil {
			return answer.held, nil
		}
		return pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Digest: string(d), Size: size}.Build()}.Build(), nil
	})
	if err != nil {
		fail(ctx, w, MethodUpload, err)
		return
	}

	var out askAnswer
	if answer.held != nil {
		v, err := protojson.Marshal(answer.held)
		if err != nil {
			fail(ctx, w, MethodUpload, err)
			return
		}
		out.Asset = v
	} else {
		out.Upload = &uploadTo{Method: answer.method, URL: answer.url, Headers: headers(answer.header)}
		if !answer.expires.IsZero() {
			out.Upload.Expires = answer.expires.UTC().Format(time.RFC3339)
		}
	}

	writeJson(ctx, w, MethodUpload, out)
}

// checkAsk says what is wrong with `a` as an ask: a `ref` with a digest and a
// size, and no URL, which is the server's to write.
func checkAsk(a *pdpb.Asset) error {
	if !a.HasRef() {
		return pderr.Invalid(pderr.Violation{Field: "ref", Why: "an ask says the file's digest and size, in `ref`"})
	}

	var vs []pderr.Violation
	if why := checkDigest(a.GetRef().GetDigest()); why != "" {
		vs = append(vs, pderr.Violation{Field: "ref.digest", Why: why})
	}
	if a.GetRef().GetSize() < 0 {
		vs = append(vs, pderr.Violation{Field: "ref.size", Why: "is less than nothing"})
	}
	if a.GetRef().GetUrl() != "" {
		vs = append(vs, pderr.Violation{Field: "ref.url", Why: "is the server's to write"})
	}
	if len(vs) > 0 {
		return pderr.Invalid(vs...)
	}

	return nil
}

// askAnswer is the answer to an ask, as JSON: one of the two fields. Written
// in protojson's manner -- lower camel case, a time in RFC 3339, the file as
// protojson writes a [pdpb.Asset] -- and not a message of its own, which would
// be a type every client generates for an answer with three shapes.
type askAnswer struct {
	Asset  json.RawMessage `json:"asset,omitempty"`
	Upload *uploadTo       `json:"upload,omitempty"`
}

type uploadTo struct {
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
	Expires string            `json:"expires,omitempty"`
}

// location is the answer to a download that asked where the file is: a URL
// the store signed, and when it stops being good.
type location struct {
	URL     string `json:"url"`
	Expires string `json:"expires"`
}

func writeJson(ctx context.Context, w *webcall.Response, method string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		fail(ctx, w, method, err)
		return
	}

	hd := w.Header()
	hd.Set("Content-Type", "application/json")
	// A signed URL is a bearer's for as long as it is good, so nothing keeps
	// it: a cache that did would hand it to whoever asked next.
	hd.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}

// wantsLocation is whether a GET asks where the file is rather than for it:
// `Accept: application/json`, and no other type. A browser's navigation and
// its `<img src>` each accept several, and are answered as they always were.
func wantsLocation(r *http.Request) bool {
	vs := r.Header.Values("Accept")
	if len(vs) != 1 {
		return false
	}
	t, _, err := mime.ParseMediaType(vs[0])

	return err == nil && t == "application/json"
}

// download is a GET or a HEAD of the file `digest` of the namespace `n`
// names.
func (h *Handler) download(ctx context.Context, w *webcall.Response, r *http.Request, n name, digest string) {
	req := pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Digest: digest, Url: r.URL.Path}.Build()}.Build()

	var (
		admitted context.Context
		tenant   pdid.Id
	)
	_, err := webcall.Call(h.door, w, r, MethodDownload, req, func(ctx context.Context, _ *pdpb.Asset) (*pdpb.Asset, error) {
		// An alias that names no tenant is a digest that is not there, in
		// the same words: neither is a file to download.
		t, err := h.resolve(ctx, n, errNotFound)
		if err != nil {
			return nil, err
		}
		// Before the namespace is asked whether it holds the digest, so a
		// refusal is the same whether it does or not; and so before a URL is
		// signed, which is after the chain.
		if err := h.admit(ctx, t, MethodDownload, errNotFound); err != nil {
			return nil, err
		}

		// Whether it is there, as the call's last word; opened again once the
		// chain has answered, on a context whose end is the request's. One
		// opened here would be read after the call's deadline was cancelled,
		// and a store whose reader is bound to the context it was opened on
		// -- an S3 object's body -- would stop.
		size, err := h.store.held(ctx, t, digest)
		if err != nil {
			return nil, err
		}

		admitted, tenant = ctx, t
		return pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{
			Digest: digest,
			Size:   size,
			Url:    h.store.URL(t, digest),
		}.Build()}.Build(), nil
	})
	if err != nil {
		fail(ctx, w, MethodDownload, err)
		return
	}

	ctx, stop := webcall.Transfer(admitted, r)
	defer stop()

	if r.Method == http.MethodGet {
		// What is answered depends on what was accepted, so a cache keeps
		// the two apart.
		w.Header().Add("Vary", "Accept")

		// A HEAD is answered here: it moves no bytes, and a redirect would
		// send it to the bucket for headers this handler writes itself.
		switch loc, expires, err := h.store.presign(ctx, tenant, digest); {
		case err == nil && wantsLocation(r):
			writeJson(ctx, w, MethodDownload, location{URL: loc, Expires: expires.UTC().Format(time.RFC3339)})
			return
		case err == nil:
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, loc, http.StatusTemporaryRedirect)
			return
		case !errors.Is(err, errNoPresign):
			// The bytes are here as well, and a client given them late is
			// better off than one refused: the store's failure is logged
			// and the file served.
			log.From(ctx).WarnContext(ctx, "asset: the file store did not sign a download; serving it",
				slog.String("grpc.method", MethodDownload),
				slog.Any("err", err),
			)
		}
	}

	f, _, added, err := h.store.Open(ctx, tenant, digest)
	if err != nil {
		// Erased between the two: NotFound, as it would have been a moment
		// earlier.
		fail(ctx, w, MethodDownload, err)
		return
	}
	defer f.Close()

	// Each of these is the handler's own, and none is from the request or
	// from what the file is: the type a page would render by is the one no
	// page renders, the file is a download and not a document, and if a
	// browser opened it anyway it would run nothing and load nothing. The
	// digest is the ETag because it is what the bytes are, so a conditional
	// request needs nothing else; `no-cache` has a cache ask again, since
	// whoever asks next may not be somebody the chain admits.
	hd := w.Header()
	hd.Set("Content-Type", "application/octet-stream")
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Content-Disposition", "attachment")
	hd.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	hd.Set("Cache-Control", "private, no-cache")
	hd.Set("ETag", `"`+digest+`"`)

	http.ServeContent(w, r, "", added, f)
}

// errNoOwnTenant is a path that named the caller's own tenant -- `_`, or
// nothing for an upload -- from a caller who is of none, an account calling
// as itself, for whom there is no namespace it could mean.
var errNoOwnTenant = pderr.Refusef(pderr.NoTenant, "this call is of no tenant, so a path names the tenant it is for: <path><tenant>")

// errNoTenantNamed is an upload to an alias that names no tenant, and to a
// tenant the handler's rule refused ([ErrTenantRefused]).
var errNoTenantNamed = status.Error(codes.NotFound, "the path names no tenant")

// body is a request's body as the store reads it: reading past the limit is
// [ErrTooLarge], which is how the store tells a body too long from a store
// failing, and any other failure to read is kept, to be told from the store's.
type body struct {
	r   io.Reader
	err error
}

func (b *body) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	switch {
	case err == nil, err == io.EOF:
	case isMaxBytes(err):
		err = ErrTooLarge
	default:
		b.err = err
	}

	return n, err
}

func isMaxBytes(err error) bool {
	var e *http.MaxBytesError
	return errors.As(err, &e)
}

// fail answers `err` as [webcall.Refuse] does, which for an upload larger than
// the store takes ([ErrTooLarge]) is 413. A [StoreError] is an
// Internal status over the store's error, so its cause is logged where every
// such cause is, once ([webcall.StatusOf]), and never answered.
func fail(ctx context.Context, w http.ResponseWriter, method string, err error) {
	webcall.Refuse(ctx, w, method, err)
}

// refuseMethod answers a method the path does not take, in the words the
// app's own routes are answered with (`web`).
func refuseMethod(w http.ResponseWriter, r *http.Request, allow ...string) {
	takes := strings.Join(allow, ", ")
	w.Header().Set("Allow", takes)
	webcall.Answer(w, http.StatusMethodNotAllowed, status.New(codes.Unimplemented,
		fmt.Sprintf("%s does not take %s; it takes %s", r.URL.Path, r.Method, takes)))
}
