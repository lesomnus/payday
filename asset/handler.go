package asset

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"uuid"

	"github.com/lesomnus/otx/log"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/grpcx"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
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
// inbox, and a download of what a tenant's rows have claimed. Made with
// [NewHandler], and put on a mux with [Handler.Mount].
//
//	POST <path>                     the inbox of the caller's own tenant
//	POST <path><tenant>             the inbox of `tenant`
//	GET, HEAD <path><tenant>/<digest>  a file `tenant` holds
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
// it. The messages an interceptor sees are a [pdpb.Asset] each way.
//
// Rather than the limiter, the record and the policy wired again beside the
// chain, which is a handler every new interceptor would have to be added to
// by hand, and the one an app forgot would be the door it was missing from.
//
// What the chain does is admit. Inside it, a tenant the call may not see is
// refused, and for a download a digest the tenant does not hold -- the two in
// the same words, so that a file of a tenant out of sight cannot be told from
// none. The bytes are moved once it has answered, on a context that keeps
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
// # The answers
//
// A refusal is written as a transcoded call's is -- the status a code is
// given over HTTP and Connect's JSON of it -- so a client reads both alike.
// One status differs from the code's, as it does for a call: an upload larger
// than the store takes is 413 and not 429, the rate limit's, though both are
// `resource_exhausted`; a client told 429 waits and sends the same request
// again.
//
// An upload is answered 201 for bytes the inbox did not hold and 200 for bytes
// it did, with the [pdpb.Asset] as JSON -- its digest and size, and no URL,
// since nobody can download it until a row has claimed it -- and its digest
// as the ETag.
//
// A download is the file as `http.ServeContent` serves one: ranges, a
// conditional request on the digest, `HEAD`. Every header is of the
// handler's own writing: the type is `application/octet-stream` whatever the
// file is, the content is told not to be sniffed, rendered or framed, and
// nothing a request said or a row stored is written into a header.
type Handler struct {
	store *Store
	chain grpc.UnaryServerInterceptor
	app   context.Context
}

// NewHandler serves `s`'s files through `chain`, the unary half of the chain
// the app's gRPC server runs; nil runs none.
//
// `ctx` is the app's, and each request is served with what it carries -- the
// logger and the telemetry -- as a gRPC call is handed what the server was
// started with by its stats handler. A request otherwise logs to nowhere;
// nil is that.
func NewHandler(ctx context.Context, s *Store, chain grpc.UnaryServerInterceptor) *Handler {
	return &Handler{store: s, chain: chain, app: ctx}
}

// Mount puts the handler on `mux` at [Store.Path], and at the path without its
// last slash, for an upload to the caller's own tenant written either way.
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
	ctx := r.Context()
	if h.app != nil {
		ctx = served{Context: ctx, app: h.app}
	}

	rw := &written{ResponseWriter: w}
	method := MethodDownload
	if r.Method == http.MethodPost {
		method = MethodUpload
	}
	defer func() {
		p := recover()
		if p == nil {
			return
		}
		if p == http.ErrAbortHandler {
			panic(p)
		}

		// What `grpcx.RecoverUnary` does for a call, for the part of a
		// request that is not one: the bytes, moved after the chain, whose own
		// recovery covers only what ran inside it. Said as a call's panic is,
		// and answered `Internal` if nothing of the answer has left. If some
		// has, the response is cut rather than ended: a body that stopped
		// early and ended cleanly is a file a client keeps as whole.
		log.From(ctx).ErrorContext(ctx, "panic",
			slog.String("grpc.method", method),
			slog.Any("panic", p),
			slog.String("stack", string(debug.Stack())),
		)
		if rw.wrote {
			panic(http.ErrAbortHandler)
		}
		fail(ctx, rw, method, status.Error(codes.Internal, "internal error"))
	}()

	tenant, digest, ok := h.route(r.URL.Path)
	switch {
	case !ok:
		answer(rw, http.StatusNotFound, status.New(codes.Unimplemented,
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

// upload is a POST: admitted by the chain, and then the body, into the inbox
// of `tenant`, or of the caller's own for none.
//
// `raw` is the writer net/http handed over, which [http.MaxBytesReader] has to
// be given to tell the server to stop reading a body that is too long; `w` is
// the same writer, watched.
func (h *Handler) upload(ctx context.Context, w *written, raw http.ResponseWriter, r *http.Request, tenant pdid.Id) {
	// What the request is before who sent it, as a call's body that does not
	// parse is refused before any interceptor is called: neither says
	// anything of what the server holds.
	//
	// The one type, so that a page on another origin cannot send it without
	// asking first: a form posts `multipart/form-data`, `text/plain` or
	// `application/x-www-form-urlencoded` with no preflight, and a cookie
	// along with it.
	if t, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || t != "application/octet-stream" {
		answer(w, http.StatusUnsupportedMediaType, status.New(codes.InvalidArgument,
			fmt.Sprintf("%s takes a body of application/octet-stream, and this is %q", r.URL.Path, r.Header.Get("Content-Type"))))
		return
	}
	if r.ContentLength > h.store.upload {
		fail(ctx, w, MethodUpload, &tooLarge{limit: h.store.upload})
		return
	}

	var (
		admitted context.Context
		target   pdid.Id
	)
	err := h.through(ctx, w, r, MethodUpload, &pdpb.Asset{}, func(ctx context.Context) (*pdpb.Asset, error) {
		t, err := seen(ctx, tenant, errUnseenTenant)
		if err != nil {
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

	ctx, stop := transfer(admitted, r.Context())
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
func (h *Handler) download(ctx context.Context, w *written, r *http.Request, tenant pdid.Id, digest string) {
	req := pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Digest: digest}.Build()}.Build()

	var admitted context.Context
	err := h.through(ctx, w, r, MethodDownload, req, func(ctx context.Context) (*pdpb.Asset, error) {
		// A tenant out of sight is the answer a digest it does not hold is,
		// word for word: told apart, the difference would say which
		// identifiers are tenants, and which of them hold which files.
		if _, err := seen(ctx, tenant, errNotFound); err != nil {
			return nil, err
		}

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
			Url:    h.store.URL(tenant, digest),
		}.Build()}.Build(), nil
	})
	if err != nil {
		fail(ctx, w, MethodDownload, err)
		return
	}

	ctx, stop := transfer(admitted, r.Context())
	defer stop()

	f, _, added, err := h.store.Open(ctx, tenant, digest)
	if err != nil {
		// Erased between the two, which only the end of a tenant's files
		// does: NotFound, as it would have been a moment earlier.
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
	// whoever asks next may not be somebody who sees this tenant.
	hd := w.Header()
	hd.Set("Content-Type", "application/octet-stream")
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Content-Disposition", "attachment")
	hd.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	hd.Set("Cache-Control", "private, no-cache")
	hd.Set("ETag", `"`+digest+`"`)

	http.ServeContent(w, r, "", added, f)
}

// through runs `next` as the call `method` of `req` through the chain, on a
// context that is what a call the transcoder hands over is served with, and
// writes on the response what the chain said in headers and trailers.
func (h *Handler) through(ctx context.Context, w *written, r *http.Request, method string, req *pdpb.Asset, next func(context.Context) (*pdpb.Asset, error)) error {
	md, err := incoming(r)
	if err != nil {
		return err
	}

	st := &stream{method: method}
	ctx = metadata.NewIncomingContext(ctx, md)
	ctx = peer.NewContext(ctx, peerOf(r))
	ctx = grpc.NewContextWithServerTransportStream(ctx, st)

	_, err = grpcx.RunUnary(ctx, h.chain, nil, method, req, func(ctx context.Context, _ *pdpb.Asset) (*pdpb.Asset, error) {
		return next(ctx)
	})

	// What the chain said, on the response, before anything else is: a
	// refusal carries it as much as an answer does.
	st.writeTo(w.Header())

	return err
}

// seen is `named`, or the caller's own tenant for the nil identifier, once
// the call may see it; one it may not is `unseen`.
func seen(ctx context.Context, named pdid.Id, unseen error) (pdid.Id, error) {
	vs, all, err := frame.Narrow(ctx)
	if err != nil {
		return pdid.Nil, err
	}

	t := named
	if t.IsZero() {
		// Narrow found a frame, or it would have refused.
		f, _ := frame.From(ctx)
		if f.Tenant.IsZero() {
			return pdid.Nil, errNoOwnTenant
		}
		t = f.Tenant
	}
	if !all && !slices.Contains(vs, uuid.UUID(t)) {
		return pdid.Nil, unseen
	}

	return t, nil
}

var (
	// errUnseenTenant is an upload to a tenant the call may not see. Not the
	// download's sentence, which is about a digest an upload has none of; the
	// same code, so that a tenant out of sight and one that is not there are
	// one answer.
	errUnseenTenant = status.Error(codes.NotFound, "this call sees no tenant of this identifier")

	// errNoOwnTenant is an upload that named no tenant from a caller who is of
	// none -- an account calling as itself -- for whom there is no inbox it
	// could mean.
	errNoOwnTenant = status.Error(codes.FailedPrecondition, "this call is of no tenant, so an upload names the tenant it is for: POST <path><tenant>")
)

// transfer is the context the bytes are moved on: the values of `admitted`,
// which the chain made -- the frame, the logger -- with neither its deadline
// nor its cancellation, ended when the request is.
func transfer(admitted, req context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(admitted))
	unhook := context.AfterFunc(req, cancel)

	return ctx, func() {
		unhook()
		cancel()
	}
}

// served is the request's context with the app's values beneath it: its own
// cancellation, and what net/http put there, first.
type served struct {
	context.Context
	app context.Context
}

func (c served) Value(k any) any {
	if v := c.Context.Value(k); v != nil {
		return v
	}

	return c.app.Value(k)
}

// incoming is the request's headers as gRPC's `ServeHTTP` makes the incoming
// metadata of a call out of them: each key in lower case, the content type and
// the authority under gRPC's names, the keys gRPC keeps for itself left out
// but the user agent, and a `-bin` key's value decoded from base64.
//
// And the hop-by-hop headers left out besides, which an HTTP/2 request -- the
// only kind gRPC's reads -- cannot carry, and which a call the transcoder
// hands over does not.
func incoming(r *http.Request) (metadata.MD, error) {
	md := metadata.MD{}
	if v := r.Header.Get("Content-Type"); v != "" {
		md.Append("content-type", v)
	}
	if r.Host != "" {
		md.Append(":authority", r.Host)
	}

	for k, vs := range r.Header {
		k = strings.ToLower(k)
		if reserved(k) && k != "user-agent" {
			continue
		}
		switch k {
		case "connection", "keep-alive", "proxy-connection", "transfer-encoding", "upgrade":
			continue
		}

		for _, v := range vs {
			if strings.HasSuffix(k, "-bin") {
				b, err := decodeBin(v)
				if err != nil {
					return nil, status.Errorf(codes.InvalidArgument, "the header %q is not base64, which a key ending in -bin is", k)
				}
				v = string(b)
			}
			md.Append(k, v)
		}
	}

	return md, nil
}

// reserved is a key gRPC keeps for itself, which is neither read from a
// request into the metadata nor written from it onto a response.
func reserved(k string) bool {
	if strings.HasPrefix(k, ":") {
		return true
	}
	switch k {
	case "content-type", "user-agent", "grpc-message-type", "grpc-encoding", "grpc-message", "grpc-status", "grpc-timeout", "te":
		return true
	}

	return false
}

// decodeBin reads base64 padded or not, as gRPC does.
func decodeBin(v string) ([]byte, error) {
	if len(v)%4 == 0 {
		return base64.StdEncoding.DecodeString(v)
	}

	return base64.RawStdEncoding.DecodeString(v)
}

// peerOf is the request's connection as gRPC's `ServeHTTP` makes a call's
// peer of it: the remote address as `tcp`, the local one, and the TLS state
// as gRPC's own TLS credentials say it, which is what reads a client
// certificate.
func peerOf(r *http.Request) *peer.Peer {
	p := &peer.Peer{Addr: remote(r.RemoteAddr)}
	if v, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
		p.LocalAddr = v
	}
	if r.TLS != nil {
		p.AuthInfo = credentials.TLSInfo{
			State:          *r.TLS,
			CommonAuthInfo: credentials.CommonAuthInfo{SecurityLevel: credentials.PrivacyAndIntegrity},
		}
	}

	return p
}

// remote is an address as net/http says it, `ip:port`, which gRPC's peer of a
// call over HTTP is too.
type remote string

func (a remote) Network() string {
	if a == "" {
		return ""
	}

	return "tcp"
}

func (a remote) String() string { return string(a) }

// stream is the [grpc.ServerTransportStream] of a request: the method it is
// served as, and what the chain says in headers and trailers, kept until the
// chain has answered and written on the response then.
//
// Kept rather than refused, as [grpcx.AsMethod]'s is when there is no call on
// the wire beneath it: here there is a response for them to go on, and a
// session cookie cleared by `grpc.SetHeader` on the way to a refusal is one
// the browser has to be told about.
type stream struct {
	method string

	mu      sync.Mutex
	header  metadata.MD
	trailer metadata.MD
	sent    bool
}

var errSent = status.Error(codes.Internal, "asset: the answer's headers have been written")

func (s *stream) Method() string { return s.method }

func (s *stream) SetHeader(md metadata.MD) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sent {
		return errSent
	}
	s.header = metadata.Join(s.header, md)

	return nil
}

// SendHeader is SetHeader: there is no sending a header before the answer,
// which is written once the chain has answered.
func (s *stream) SendHeader(md metadata.MD) error { return s.SetHeader(md) }

func (s *stream) SetTrailer(md metadata.MD) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sent {
		return errSent
	}
	s.trailer = metadata.Join(s.trailer, md)

	return nil
}

// writeTo puts what was set on `h`, as a Connect answer to a transcoded call
// carries it: a header as a header, `set-cookie` as `Set-Cookie`, and a
// trailer under `Trailer-`; a `-bin` value in base64. Nothing is taken after.
func (s *stream) writeTo(h http.Header) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = true

	put := func(prefix string, md metadata.MD) {
		for k, vs := range md {
			if reserved(k) || k == "content-length" {
				continue
			}
			for _, v := range vs {
				if strings.HasSuffix(k, "-bin") {
					v = base64.RawStdEncoding.EncodeToString([]byte(v))
				}
				h.Add(prefix+k, v)
			}
		}
	}
	put("", s.header)
	put("Trailer-", s.trailer)
}

// written is a response, and whether anything of it has been written.
type written struct {
	http.ResponseWriter
	wrote bool
}

func (w *written) WriteHeader(code int) {
	w.wrote = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *written) Write(b []byte) (int, error) {
	w.wrote = true
	return w.ResponseWriter.Write(b)
}

func (w *written) Unwrap() http.ResponseWriter { return w.ResponseWriter }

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

// fail answers `err`. A [StoreError]'s cause is logged, and never answered;
// an error that is not a status at all -- nothing here makes one, so a bug --
// is answered as the chain answers one, `Internal` in words of its own.
func fail(ctx context.Context, w http.ResponseWriter, method string, err error) {
	var se *StoreError
	if errors.As(err, &se) {
		log.From(ctx).ErrorContext(ctx, "asset: the file store failed",
			slog.String("grpc.method", method),
			slog.Any("err", se.Err),
		)
	}

	st, ok := status.FromError(err)
	if !ok {
		log.From(ctx).ErrorContext(ctx, "answered an error that carries no status",
			slog.String("grpc.method", method),
			slog.Any("err", err),
		)
		st = status.New(codes.Internal, "the server failed to answer this; it is on its log")
	}

	code := httpStatus(st.Code())
	if errors.Is(err, ErrTooLarge) {
		code = http.StatusRequestEntityTooLarge
	}
	answer(w, code, st)
}

// refuseMethod answers a method the path does not take, in the words the
// app's own routes are answered with (`web`).
func refuseMethod(w http.ResponseWriter, r *http.Request, allow ...string) {
	takes := strings.Join(allow, ", ")
	w.Header().Set("Allow", takes)
	answer(w, http.StatusMethodNotAllowed, status.New(codes.Unimplemented,
		fmt.Sprintf("%s does not take %s; it takes %s", r.URL.Path, r.Method, takes)))
}

// answer writes `st` as a Connect error, which is what a transcoded call's
// failure is written as: `{"code": ..., "message": ..., "details": [...]}`,
// each detail its type, its bytes in base64 and, where it is known here, the
// same as JSON.
func answer(w http.ResponseWriter, code int, st *status.Status) {
	e := wireError{Code: codeNames[st.Code()], Message: st.Message()}
	for _, d := range st.Proto().GetDetails() {
		v := wireDetail{
			Type:  string(d.MessageName()),
			Value: base64.RawStdEncoding.EncodeToString(d.GetValue()),
		}
		if m, err := d.UnmarshalNew(); err == nil {
			if b, err := protojson.Marshal(m); err == nil {
				v.Debug = b
			}
		}
		e.Details = append(e.Details, v)
	}
	b, _ := json.Marshal(e)

	h := w.Header()
	h.Del("Content-Length")
	h.Del("ETag")
	h.Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(b)
}

type wireError struct {
	Code    string       `json:"code"`
	Message string       `json:"message,omitempty"`
	Details []wireDetail `json:"details,omitempty"`
}

type wireDetail struct {
	Type  string          `json:"type"`
	Value string          `json:"value"`
	Debug json.RawMessage `json:"debug,omitempty"`
}

// codeNames are the codes as Connect writes them, which is what a page's
// client reads a code from.
//
// Written out rather than read off `connectrpc.com/connect`, which this is
// the only use of here: `asset` is reached through `config`, and so is in
// every module an adapter registers itself with `config` from, each of which
// would then require Connect for sixteen words.
var codeNames = map[codes.Code]string{
	codes.Canceled:           "canceled",
	codes.Unknown:            "unknown",
	codes.InvalidArgument:    "invalid_argument",
	codes.DeadlineExceeded:   "deadline_exceeded",
	codes.NotFound:           "not_found",
	codes.AlreadyExists:      "already_exists",
	codes.PermissionDenied:   "permission_denied",
	codes.ResourceExhausted:  "resource_exhausted",
	codes.FailedPrecondition: "failed_precondition",
	codes.Aborted:            "aborted",
	codes.OutOfRange:         "out_of_range",
	codes.Unimplemented:      "unimplemented",
	codes.Internal:           "internal",
	codes.Unavailable:        "unavailable",
	codes.DataLoss:           "data_loss",
	codes.Unauthenticated:    "unauthenticated",
}

// httpStatus is the status a code is answered with over HTTP, as the
// Connect protocol says and the transcoder answers a call.
func httpStatus(c codes.Code) int {
	switch c {
	case codes.Canceled:
		return 499
	case codes.InvalidArgument, codes.FailedPrecondition, codes.OutOfRange:
		return http.StatusBadRequest
	case codes.DeadlineExceeded:
		return http.StatusGatewayTimeout
	case codes.NotFound:
		return http.StatusNotFound
	case codes.AlreadyExists, codes.Aborted:
		return http.StatusConflict
	case codes.PermissionDenied:
		return http.StatusForbidden
	case codes.ResourceExhausted:
		return http.StatusTooManyRequests
	case codes.Unimplemented:
		return http.StatusNotImplemented
	case codes.Unavailable:
		return http.StatusServiceUnavailable
	case codes.Unauthenticated:
		return http.StatusUnauthorized
	}

	return http.StatusInternalServerError
}
