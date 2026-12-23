// Package web is the app on a port a browser can reach.
//
// gRPC is not a protocol a browser speaks. There is no way to write the frames
// from a page -- not a library that is missing, a thing the platform does not
// expose -- so a UI in front of a payday app needs something in between, and
// this is it: the **same** gRPC server, the same interceptors, the same wall,
// answering Connect and gRPC-Web as well.
//
// It is a translation and not a second implementation of anything. A call
// arrives as Connect or gRPC-Web, is read into the request message, and is made
// again as a gRPC call to the server's own `ServeHTTP` in this process; what
// comes back goes the other way. So a screen and a `grpcurl` are talking to one
// server, and there is no second door for a rule to be missing from. See
// [Transcode] for how, and for the arrangement that would have been a door.
//
// # A second listener, and why
//
// gRPC is HTTP/2 and a browser will not speak cleartext HTTP/2, so this is its
// own address rather than the same one. [config.HttpConfig] is where it is
// said, and nothing is served at all unless an address is written down: an app
// with no UI has no reason to open a port.
//
// **Under TLS this listener carries native gRPC as well**, and that is worth
// knowing rather than guessing at: HTTP/2 arrives by ALPN, the transcoder takes
// gRPC as an incoming protocol like any other -- and hands it on as gRPC, the
// same way it hands on the rest -- and a `grpcurl` reaches it. So
// the two listeners are a decision about the transport gRPC brings -- Go's
// HTTP/2 server is not grpc-go's, and grpc-go says so about its own
// `ServeHTTP` -- and not about what is reachable where.
//
// # What it is not
//
// It is not authentication and it is not the wall. An origin says which page
// may make the call; who is calling and what they may see is decided in exactly
// the same place it is for anything else, because it **is** the same place.
package web

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/pprof"
	"slices"
	"strings"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/connect/v2/connectproto"
	"connectrpc.com/cors"
	"connectrpc.com/vanguard"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/lesomnus/payday/access"
	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/auth/authsession"
	"github.com/lesomnus/payday/config"
)

// Mux is the second listener: what the configuration asked for, plus whatever
// the app serves over HTTP, with the cross-origin answer over all of it.
//
// It embeds [http.ServeMux], so an app adds a route the way it adds one to
// anything -- `h.Handle("/login", ...)`. payday does not invent a router; what
// it owns here is the two things an app gets wrong by leaving them out, which
// are the transcoder's options and the cross-origin answer.
//
// **Every route on it is the app's, `/` included.** The transcoder is in front
// rather than mounted among them, and a request reaches it by saying what it is
// rather than by where it is addressed -- so a page may route on anything at
// all, and route on it at the root. See [Rpc].
//
// # Why the CORS is on the whole mux
//
// It used to be on the transcoder alone, and that is the arrangement where an
// app mounts `/login` and finds that **only that route** is refused by the
// browser while every RPC works. The two are not told apart by anything a
// reader can see, so the answer covers everything on this listener.
//
// # What it does not decide
//
// Whether there is anything here. An address with nothing behind it used to be
// refused, and that was right only while payday owned the whole mux: a
// deployment that serves a login endpoint and no browser RPCs is a real one,
// and payday has no way to know the app has routes. See [config.HttpConfig].
type Mux struct {
	*http.ServeMux

	// h is the mux with [Cors] over it, built once rather than per request.
	// It closes over the *inner* mux, so a route added after this was made is
	// dispatched like any other -- a `ServeMux` resolves at request time.
	h http.Handler
}

// New answers with the second listener's mux, in front of `s` as the server's
// configuration `c` says: what `c.Http` asks for, and a call's message read up
// to `c.MaxRecvMsgSize` and no further.
//
// The whole of the server's configuration and not its `Http` block, because
// that one field is two things that have to agree: the largest message `s`
// takes, which `s` was built with ([config.ServerConfig.GrpcOptions]), and how
// far this listener reads a call before it refuses it. Passed apart, the two
// are an app's to keep in step, and an app that raised the first and forgot the
// second would have a page refused what a gRPC client is served. Read off one
// field they cannot differ.
func New(c config.ServerConfig, s *grpc.Server) (*Mux, error) {
	mux := http.NewServeMux()

	if c.Http.AllowPprof {
		// One by one rather than by prefix, because `pprof.Index` serves the
		// named profiles itself and the three below are separate handlers.
		mux.HandleFunc("/debug/pprof/", pprof.Index)
		mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
		mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
		mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	}

	// The transcoder in **front** of the mux rather than mounted in it, and
	// reached by a request that both says it is a call and is addressed to a
	// service this server has. See [dispatch].
	var h http.Handler = routed(mux)
	if c.Http.AllowWeb {
		t, err := Transcode(s, WithMaxRecvMsgSize(c.MaxRecvMsgSize))
		if err != nil {
			return nil, err
		}

		h = dispatch(t, mux, s.GetServiceInfo())
	}

	return &Mux{ServeMux: mux, h: Cors(c.Http.Origin(), h)}, nil
}

func (m *Mux) ServeHTTP(w http.ResponseWriter, r *http.Request) { m.h.ServeHTTP(w, r) }

// dispatch is the transcoder for a request that is a call **and** is addressed
// to a service on this server, and the app for everything else.
//
// # Why both
//
// Because each alone gets one case wrong, and they are not the same case.
//
// The address alone cannot tell a call from a navigation. A page's route that
// looks like a gRPC address -- a first segment with a dot in it -- is taken for
// a call and the page does not load; and the rule that says that will not
// happen is a rule about the app's routes rather than about the request, which
// is unwritten and silent when it stops being true.
//
// What the request says alone cannot tell a call from an app's own endpoint. A
// listener serving `POST /session` beside its Rpcs -- roster's control plane
// does -- loses it the moment a client sends `Connect-Protocol-Version` with
// it, which is what somebody writing a client by hand does after reading that
// this is how you call the thing.
//
// Together there is nothing left over: a navigation never declares itself, and
// an app's route is not a service name.
//
// Preflights do not reach here at all: [Cors] answers `OPTIONS` itself, above.
//
// What either half answers that is not an answer -- a route that is none, a
// method a route does not take, a body too long or not JSON -- is the JSON every
// other failure is; see [answered].
func dispatch(rpc http.Handler, app *http.ServeMux, at map[string]grpc.ServiceInfo) http.Handler {
	rpc = answered(rpc)
	other := routed(app)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if Rpc(r) && addressed(at, r.URL.Path) {
			rpc.ServeHTTP(w, r)

			return
		}

		other.ServeHTTP(w, r)
	})
}

// routed is the app's mux, with what it answers for a request no route of it
// takes -- `404` for a path that is none, `405` for a method its route does not
// take -- written as the JSON every other failure is, in place of the mux's
// line of text. A request a route takes is the app's, whatever it answers.
func routed(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pattern := mux.Handler(r); pattern != "" {
			mux.ServeHTTP(w, r)

			return
		}

		a := &answer{ResponseWriter: w, r: r}
		mux.ServeHTTP(a, r)
		a.finish()
	})
}

// addressed is whether the path names a service this server has.
//
// A gRPC address is `/<package>.<Service>/<Method>`, so the first segment is
// the whole of the question and the names are known exactly. This is a lookup
// and not a guess about shape.
func addressed(at map[string]grpc.ServiceInfo, path string) bool {
	name, _, ok := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	if !ok {
		return false
	}
	_, ok = at[name]

	return ok
}

// Rpc is whether this request is one of the protocols the transcoder speaks.
//
// It is half of what [dispatch] asks, and the half that tells a call from a
// **navigation**: a browser typing an address sends none of this, so a page may
// route on whatever it likes and `/foo.bar/baz` is a page's to use. The other
// half is where it is addressed.
//
// What it costs is that a call declaring nothing is not one. A `curl` by hand
// at a service address gets the app, which for a page-serving listener is HTML
// where JSON was wanted -- a person reading the answer rather than a client
// misbehaving, since every generated client sends one of these because the
// protocols require it.
//
// # What a page on another origin cannot send
//
// It is also what keeps another site's page from making a call with the cookie
// of whoever is looking at it. Every sign below is one a browser asks about
// before it sends -- a header, or a content type, that is not on the short list
// a page may send anywhere -- and [Cors] answers that question only for an
// origin somebody named. A form cannot write any of them. So nothing may be
// added here that a page could send unasked: a call read out of `text/plain`,
// or out of the address of a POST, is one every site on the web can make.
//
// The Connect GET is the exception and is harmless: it is served only for a
// method that declares it has no side effects, and the page that sent it cannot
// read the answer.
func Rpc(r *http.Request) bool {
	// gRPC, gRPC-Web and gRPC-Web-Text all begin `application/grpc`, and
	// Connect's streaming media type is its own.
	ct := r.Header.Get("Content-Type")
	if strings.HasPrefix(ct, "application/grpc") || strings.HasPrefix(ct, "application/connect+") {
		return true
	}

	// Connect unary is ordinary JSON or protobuf -- deliberately, so that a
	// call can be made with anything that speaks HTTP -- so it is this header
	// that says which it is.
	if r.Header.Get("Connect-Protocol-Version") != "" {
		return true
	}

	// And a Connect GET has no body to describe, so it says the same thing in
	// the query instead. Missing this reads as "the idempotent methods are the
	// broken ones", which is a long way from the cause.
	if r.Method == http.MethodGet && r.URL.Query().Get("connect") != "" {
		return true
	}

	return false
}

// DefaultMaxRecvMsgSize is the largest message a gRPC server takes when it was
// built with no `grpc.MaxRecvMsgSize`, in bytes: grpc-go's own default, 4 MiB,
// which is what `server.max_recv_msg_size` left unwritten means.
//
// It is written here because a `*grpc.Server` does not say what it was built
// with, so [Transcode] cannot read it back, and TestGrpcsDefaultIsTheOneWrittenDown
// holds it to grpc-go: a release that moves its default fails there rather than
// leaving a listener reading to a number the server no longer takes.
const DefaultMaxRecvMsgSize = 4 << 20

// Option is something [Transcode] is told.
type Option func(*options)

type options struct {
	maxRecvMsgSize int
}

// WithMaxRecvMsgSize is the largest message the server takes, in bytes -- the
// number it was built with `grpc.MaxRecvMsgSize`, which is
// `server.max_recv_msg_size` -- and so how far [Transcode] reads a call's
// message before refusing it.
//
// Not given, or not positive, is [DefaultMaxRecvMsgSize], which is what a
// server built with no limit takes; zero means what it means in
// [config.ServerConfig], "gRPC's own", and not "no limit". [New] passes it from
// the configuration, so an app that serves through [New] never says it.
func WithMaxRecvMsgSize(n int) Option {
	return func(o *options) { o.maxRecvMsgSize = n }
}

// Transcode is every service registered on `s`, answering the protocols a
// browser can speak.
//
// It is two halves of connect-go, back to back. In front, a [connect.Server]
// that answers Connect, gRPC-Web and gRPC, on which every method of every
// service is registered as a **forward** (vanguard's [vanguard.ForwardService]):
// read the request message, call the same method through a [connect.Client],
// send back what that answers. Behind, that client speaks gRPC, and its HTTP is
// [hop] -- the request handed to `s.ServeHTTP` in this process. So a call from a
// page is a gRPC call to `s`, and goes through whatever a gRPC call goes
// through: its interceptors, its stats handlers, its message limits.
//
// Registering grpc-go's handlers on the connect server directly is what
// vanguard offers instead (`vanguardgrpc.NewServiceRegistrar`), and it was
// turned down: it calls a handler with no interceptor, so a page would reach the
// handlers past the wall, and the interceptors are not something that can be
// read back off a `*grpc.Server` to install twice.
//
// # How much of a call is read
//
// **No more than `s` takes.** The front reads each message of a call -- the
// body of a Connect unary call, each envelope of a stream, in every protocol it
// answers -- up to the largest message `s` takes ([WithMaxRecvMsgSize]) and
// refuses one larger as it arrives. Once a message is known to be larger --
// a body or an envelope that declares a larger length, or a body that has gone
// past the limit -- no more of the call is read: the refusal is answered, and
// what is left of the body is `net/http`'s to end, as it ends any request a
// handler did not read ([stopped]). The rule is the server's, as it says it to
// a gRPC client; the front holds it where the message is still bytes, because
// the server meets a message only once the front has read it whole.
//
// It is a bound on each message, and not on how many a stream sends or on
// their total: that is the handler's and its interceptors' to say, as it is for
// a gRPC client, and a stream the server has ended is read no further.
//
// A JSON body is measured as it arrives, not as the protobuf it spells: one
// number and one rule, "a body larger than `max_recv_msg_size` is refused". A
// limit on the message the JSON makes would need the JSON read whole first,
// and a multiple of the limit for JSON would be a second number for a deployment
// to reason about. The server still refuses the rare JSON body that fits and
// spells a protobuf that does not, and a page is told that in the same words
// ([answered]).
//
// The other half -- the client that reads what `s` answers -- reads a message
// of any size. What `s` sends is bounded by its own `max_send_msg_size`, and a
// response cut off here at a size of connect's that `s` sent whole would be a
// page told about a limit nobody set.
//
// The services are read off the server rather than listed, so an entity added
// to the schema is reachable from a page without anybody remembering this file.
// Their schemas are the ones the generated code registers; a service whose
// schema is not registered cannot be forwarded and is an error here, rather
// than a path that answers 404 later.
func Transcode(s *grpc.Server, opts ...Option) (http.Handler, error) {
	names := slices.Sorted(maps.Keys(s.GetServiceInfo()))
	if len(names) == 0 {
		return nil, fmt.Errorf("this server has no services on it")
	}

	o := options{}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	limit := o.maxRecvMsgSize
	if limit <= 0 {
		limit = DefaultMaxRecvMsgSize
	}

	client := connect.NewClient(connecthttp.NewTransport(hop{s}, inProcess,
		connecthttp.WithGRPC(),
		connecthttp.WithReadMaxBytes(0),
	), closedAfterSend)

	front := connect.NewServer(readably(limit))
	for _, name := range names {
		d, err := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(name))
		if err != nil {
			return nil, fmt.Errorf("transcode: service %s: %w", name, err)
		}
		sd, ok := d.(protoreflect.ServiceDescriptor)
		if !ok {
			return nil, fmt.Errorf("transcode: %s is not a service", name)
		}

		front.Register(vanguard.ForwardService(client, sd)...)
	}

	h := procedures{}
	connecthttp.Mount(h, front,
		connecthttp.WithReadMaxBytes(limit),

		// None, as there was none before: connect-go would gzip every answer
		// to a client that accepts it, and take a gzipped request, where the
		// entrance has answered as it was asked and refused a compressed body.
		// Whether a page's answers are compressed is a decision about the
		// listener -- a proxy in front of it makes it for every route at once --
		// and not one to arrive with a library.
		connecthttp.WithCompressors(),

		// What it cannot read is said to be the caller's in payday's words.
		// See [readable].
		connecthttp.WithCodecs(
			readable{connectproto.NewBinaryCodec(), "a protobuf"},
			readable{jsonCodec(), "JSON"},
		),
	)

	return stopped(h, limit), nil
}

// procedures is what [connecthttp.Mount] mounts on: a method by its exact path,
// and nothing for any other.
//
// Mount also puts a catch-all under every service, which answers a method the
// service does not have `unimplemented` -- 501, a method a server has not
// written -- where a path that is no method is 404, as a path that is no route
// is everywhere else on this listener ([answered]). And an [http.ServeMux]
// would answer a path it does not like the look of, `//`, with a redirect: a
// call is not a page and does not follow one. A lookup does neither.
type procedures map[string]http.Handler

func (p procedures) Handle(pattern string, h http.Handler) {
	if strings.HasSuffix(pattern, "/") {
		return
	}

	p[pattern] = h
}

func (p procedures) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h, ok := p[r.URL.Path]; ok {
		h.ServeHTTP(w, r)

		return
	}

	http.NotFound(w, r)
}

// Cors answers the preflight and says what a page may send and read.
//
// `is` decides which origins, and nil is none -- which is not "nothing works":
// a page served from the same origin as this listener makes no cross-origin
// request and needs no header from here. What it means is that a UI on a
// **different** origin, which is every `npm run dev`, has to be named.
//
// # What a named origin may send
//
// **Every method payday's own HTTP handlers take, and every request header
// payday's page package sends.** Naming the origin was the trust decision --
// the credentials below rest on it already -- and the two lists are not a
// second one. What one of them leaves off is not something a page is kept
// from doing on the server's behalf: it is a request the server would have
// served, stopped by the browser after the preflight, so the request itself
// never arrives and nothing on the server's side says it was made.
// TestAPageMaySendEveryMethodPaydaysHandlersTake and
// TestAPageMaySendEveryHeaderThePagePackageSends hold the lists to the
// handlers and to the page package's sources, so a list that falls behind
// fails there rather than in one browser on one call.
//
// The methods are connect's, and `PUT`, `PATCH` and `DELETE`. `DELETE` is what
// `auth/authsession` ends a session with. The other two are no handler's of
// payday's: they are here so that a route an app mounts beside those takes
// the methods in ordinary use, rather than every app meeting the same
// preflight the first time it writes one -- and with the three, every method
// in ordinary use that needs a preflight is allowed. `HEAD`, which the file
// handler takes, needs none: a browser sends it without asking.
//
// The header lists are `connectrpc.com/cors`'s rather than written out, with
// payday's own added: `Authorization`, because that is where payday reads a
// credential from; [authsession.IdentityHeader], because every call a page's
// store makes says which store it is for; [auth.PresenceHeader],
// [auth.SubjectHeader] and [auth.RecordedHeader], because a page working for a
// person at a shared device says on every call whom it represents and, for a
// write it queued, when that was made; [access.ReasonKey], because a page
// says in it what a download is for and why a write is made -- a download
// without it is refused, and a write's trail keeps it; and what the file
// handler (`asset`) is asked and answers with that no RPC is -- a page asks
// for part of a file with `Range` and for one it has with `If-None-Match`,
// and reads the `ETag` an upload is answered with, which is its digest, and
// the `Content-Range` and `Accept-Ranges` of a download. A list written out here
// is one that is right on the day it is written: a protocol adds a header,
// every app that copied the list refuses it, and the symptom is one browser
// failing on one call.
func Cors(is func(origin string) bool, next http.Handler) http.Handler {
	headers := strings.Join(append(cors.AllowedHeaders(),
		auth.Header, authsession.IdentityHeader,
		auth.PresenceHeader, auth.SubjectHeader, auth.RecordedHeader,
		access.ReasonKey, "Range", "If-None-Match",
	), ", ")
	methods := strings.Join(append(cors.AllowedMethods(), http.MethodPut, http.MethodPatch, http.MethodDelete), ", ")
	expose := strings.Join(append(cors.ExposedHeaders(), "ETag", "Content-Range", "Accept-Ranges"), ", ")

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && is != nil && is(origin) {
			h := w.Header()
			h.Set("Access-Control-Allow-Origin", origin)
			h.Set("Access-Control-Expose-Headers", expose)

			// Cookies, which is what a session is carried in; see
			// `auth/authsession`. Without this a page on another origin --
			// every `npm run dev` -- neither receives the cookie a sign-in sets
			// nor sends it back, and the symptom is a login that works in
			// `curl` and does nothing in a browser.
			//
			// It is not a second setting, because the trust decision was
			// already made: this branch is only reached for an origin somebody
			// wrote down, and the origin is echoed rather than `*` -- which a
			// browser refuses to combine with credentials anyway. An app that
			// named an origin it does not trust has a larger problem than this
			// header.
			h.Set("Access-Control-Allow-Credentials", "true")

			// The answer depends on who asked, so a cache in front of this must
			// not serve one origin's answer to another.
			h.Add("Vary", "Origin")

			if r.Method == http.MethodOptions {
				h.Set("Access-Control-Allow-Methods", methods)
				h.Set("Access-Control-Allow-Headers", headers)
				h.Set("Access-Control-Max-Age", "7200")
				w.WriteHeader(http.StatusNoContent)

				return
			}
		}
		if r.Method == http.MethodOptions {
			// A preflight from an origin nobody named. Answering it without the
			// headers is what a refusal looks like to a browser, and it is
			// better than 404: the console then says the origin was not
			// allowed, rather than that the endpoint is not there.
			w.WriteHeader(http.StatusNoContent)

			return
		}

		next.ServeHTTP(w, r)
	})
}
