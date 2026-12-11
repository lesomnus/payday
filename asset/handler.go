package asset

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"

	"github.com/lesomnus/otx/log"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/lesomnus/payday/frame"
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
//	POST <path><tenant>                the namespace of `tenant`
//	GET, HEAD <path><tenant>/<digest>  a file the namespace of `tenant` holds
//
// A tenant is an identifier as payday writes one, and a digest is `sha256:`
// and 64 lower-case hex digits; a path that is neither is 404, and a method a
// path does not take is 405.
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
// request's `ref.url` is the path the request was sent to -- the namespace
// in it, and for a download the digest too, which is also `ref.digest` -- so
// that an interceptor of the app's own can decide by either. It is `webcall`
// that does it, which an app's own route is served through too.
//
// Rather than the limiter, the record and the policy wired again beside the
// chain, which is a handler every new interceptor would have to be added to
// by hand, and the one an app forgot would be the door it was missing from.
//
// What the chain does is admit, and the handler adds nothing to it: which
// tenants the call may see is not asked of the namespace in the path, since
// the namespace says where a file is and the digest is the access right (see
// the package comment). Inside the chain, a download of a digest the
// namespace does not hold is refused NotFound. The bytes are moved once the
// chain has answered, on a context that keeps what the chain put there and
// not its deadline: the deadline a unary call is given is a call's, and a
// file of a gigabyte is not one call's worth of time. It ends when the
// request does.
//
// # What it does not run
//
// The stream interceptors, which no request here is, and the server's stats
// handlers: neither the trace nor the log's record of a call is made of a
// request here, because gRPC calls those and gRPC is not what serves it.
//
// # The answers
//
// A refusal is written as a transcoded call's is -- the status a code is
// given over HTTP and Connect's JSON of it -- so a client reads both alike.
// One status differs from the code's, as it does for a call: an upload larger
// than the store takes is 413 and not 429, the rate limit's, though both are
// `resource_exhausted`; a client told 429 waits and sends the same request
// again.
//
// An upload is answered 201 for bytes the namespace did not hold and 200 for
// bytes it did, with the [pdpb.Asset] as JSON -- its digest and size, and no
// URL, which is a row's to hold -- and its digest as the ETag.
//
// A `GET` admitted of a store that signs URLs ([flob.Presigner], S3's) is
// answered 307 to a URL the store signed, good for [Options.RedirectTTL]:
// the bytes go from the bucket to the client and not through this server.
// The response the client then reads is the bucket's, its headers among it.
// A `HEAD`, a store that signs none, and a store that failed to sign are
// answered with the bytes, as below.
//
// A download served here is the file as `http.ServeContent` serves one:
// ranges, a conditional request on the digest, `HEAD`. Every header is of
// the handler's own writing: the type is `application/octet-stream` whatever
// the file is, the content is told not to be sniffed, rendered or framed,
// and nothing a request said or a row stored is written into a header.
type Handler struct {
	store *Store
	door  *webcall.Door
}

// NewHandler serves `s`'s files through `chain`, the unary half of the chain
// the app's gRPC server runs; nil runs none.
//
// `ctx` is the app's, and each request is served with what it carries -- the
// logger and the telemetry -- as a gRPC call is handed what the server was
// started with by its stats handler. A request otherwise logs to nowhere;
// nil is that.
func NewHandler(ctx context.Context, s *Store, chain grpc.UnaryServerInterceptor) *Handler {
	return &Handler{store: s, door: webcall.New(ctx, chain)}
}

// Mount puts the handler on `mux` at [Store.Path], and at the path without its
// last slash, for an upload to the caller's own tenant's namespace written
// either way.
//
// Both, because a mux given only the first answers `POST /assets` with a
// redirect to `/assets/`, and a client that follows a 301 to a POST follows it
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

	tenant, digest, ok := h.route(r.URL.Path)
	switch {
	case !ok:
		webcall.Answer(rw, http.StatusNotFound, status.New(codes.Unimplemented,
			fmt.Sprintf("%s is not a route of this server", r.URL.Path)))

	case digest == "":
		if r.Method != http.MethodPost {
			refuseMethod(rw, r, http.MethodPost)
			return
		}
		h.upload(ctx, rw, w, r, tenant)

	default:
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			refuseMethod(rw, r, http.MethodGet, http.MethodHead)
			return
		}
		h.download(ctx, rw, r, tenant, digest)
	}
}

// route is what `path` names: a tenant, or none for the caller's own, and a
// digest, or none for an upload. A path that names neither shape is not ok.
func (h *Handler) route(path string) (pdid.Id, string, bool) {
	rest, ok := strings.CutPrefix(path, h.store.path)
	if !ok {
		// The path without its last slash, which [Handler.Mount] puts here
		// too, and nothing else.
		if path != strings.TrimSuffix(h.store.path, "/") {
			return pdid.Nil, "", false
		}
		rest = ""
	}
	if rest == "" {
		return pdid.Nil, "", true
	}

	t, digest, _ := strings.Cut(rest, "/")
	tenant, err := pdid.Parse(t)
	// The one spelling: an identifier parsed from another -- upper case, no
	// dashes -- would be a second URL of the same files, and a URL is what a
	// row keeps.
	if err != nil || tenant.IsZero() || tenant.String() != t {
		return pdid.Nil, "", false
	}
	if strings.Contains(rest, "/") && checkDigest(digest) != "" {
		return pdid.Nil, "", false
	}

	return tenant, digest, true
}

// upload is a POST: admitted by the chain, and then the body, into the
// namespace of `tenant`, or of the caller's own for none.
//
// `raw` is the writer net/http handed over, which [http.MaxBytesReader] has to
// be given to tell the server to stop reading a body that is too long; `w` is
// the same writer, watched.
func (h *Handler) upload(ctx context.Context, w *webcall.Response, raw http.ResponseWriter, r *http.Request, tenant pdid.Id) {
	// What the request is before who sent it, as a call's body that does not
	// parse is refused before any interceptor is called: neither says
	// anything of what the server holds.
	//
	// The one type, so that a page on another origin cannot send it without
	// asking first: a form posts `multipart/form-data`, `text/plain` or
	// `application/x-www-form-urlencoded` with no preflight, and a cookie
	// along with it.
	if t, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || t != "application/octet-stream" {
		webcall.Answer(w, http.StatusUnsupportedMediaType, status.New(codes.InvalidArgument,
			fmt.Sprintf("%s takes a body of application/octet-stream, and this is %q", r.URL.Path, r.Header.Get("Content-Type"))))
		return
	}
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
		t := tenant
		if t.IsZero() {
			// The caller's own, which only the chain knows: it is what put
			// the frame there.
			f, ok := frame.From(ctx)
			if !ok || f.Tenant.IsZero() {
				return nil, errNoOwnTenant
			}
			t = f.Tenant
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

// download is a GET or a HEAD of the file `digest` of `tenant`.
func (h *Handler) download(ctx context.Context, w *webcall.Response, r *http.Request, tenant pdid.Id, digest string) {
	url := h.store.URL(tenant, digest)
	req := pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Digest: digest, Url: url}.Build()}.Build()

	var admitted context.Context
	_, err := webcall.Call(h.door, w, r, MethodDownload, req, func(ctx context.Context, _ *pdpb.Asset) (*pdpb.Asset, error) {
		// Whether it is there, as the call's last word; opened again once the
		// chain has answered, on a context whose end is the request's. One
		// opened here would be read after the call's deadline was cancelled,
		// and a store whose reader is bound to the context it was opened on
		// -- an S3 object's body -- would stop.
		size, err := h.store.held(ctx, tenant, digest)
		if err != nil {
			return nil, err
		}

		admitted = ctx
		return pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{
			Digest: digest,
			Size:   size,
			Url:    url,
		}.Build()}.Build(), nil
	})
	if err != nil {
		fail(ctx, w, MethodDownload, err)
		return
	}

	ctx, stop := webcall.Transfer(admitted, r)
	defer stop()

	if r.Method == http.MethodGet {
		// A HEAD is answered here: it moves no bytes, and a redirect would
		// send it to the bucket for headers this handler writes itself.
		switch loc, err := h.store.presign(ctx, tenant, digest); {
		case err == nil:
			// The URL is a bearer's for as long as it is good, so nothing
			// keeps it: a cache that did would hand it to whoever asked next.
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

// errNoOwnTenant is an upload that named no tenant from a caller who is of
// none -- an account calling as itself -- for whom there is no namespace it
// could mean.
var errNoOwnTenant = status.Error(codes.FailedPrecondition, "this call is of no tenant, so an upload names the tenant it is for: POST <path><tenant>")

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

// fail answers `err` as [webcall.Refuse] does, with two things of this
// package's own: a [StoreError]'s cause is logged, and never answered; and an
// upload larger than the store takes is 413, not the 429 its code is given.
func fail(ctx context.Context, w http.ResponseWriter, method string, err error) {
	var se *StoreError
	if errors.As(err, &se) {
		log.From(ctx).ErrorContext(ctx, "asset: the file store failed",
			slog.String("grpc.method", method),
			slog.Any("err", se.Err),
		)
	}

	st := webcall.StatusOf(ctx, method, err)
	code := webcall.HTTPStatus(st.Code())
	if errors.Is(err, ErrTooLarge) {
		code = http.StatusRequestEntityTooLarge
	}
	webcall.Answer(w, code, st)
}

// refuseMethod answers a method the path does not take, in the words the
// app's own routes are answered with (`web`).
func refuseMethod(w http.ResponseWriter, r *http.Request, allow ...string) {
	takes := strings.Join(allow, ", ")
	w.Header().Set("Allow", takes)
	webcall.Answer(w, http.StatusMethodNotAllowed, status.New(codes.Unimplemented,
		fmt.Sprintf("%s does not take %s; it takes %s", r.URL.Path, r.Method, takes)))
}
