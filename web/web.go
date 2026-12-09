// Package web is the app on a port a browser can reach.
//
// gRPC is not a protocol a browser speaks. There is no way to write the frames
// from a page -- not a library that is missing, a thing the platform does not
// expose -- so a UI in front of a payday app needs something in between, and
// this is it: the **same** gRPC server, the same interceptors, the same wall,
// answering Connect and gRPC-Web as well.
//
// It is a translation and not a second implementation of anything. A call
// arrives as JSON over POST, is re-encoded as protobuf, and is handed to the
// handler that a gRPC client would have reached; what comes back goes the other
// way. So a screen and a `grpcurl` are talking to one server, and there is no
// second door for a rule to be missing from.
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
// gRPC as an incoming protocol like any other, and a `grpcurl` reaches it. So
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

	"connectrpc.com/cors"
	"connectrpc.com/vanguard"
	"google.golang.org/grpc"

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

// New answers with the second listener's mux.
func New(c config.HttpConfig, s *grpc.Server) (*Mux, error) {
	mux := http.NewServeMux()

	if c.AllowPprof {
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
	if c.AllowWeb {
		t, err := Transcode(s)
		if err != nil {
			return nil, err
		}

		h = dispatch(t, mux, s.GetServiceInfo())
	}

	return &Mux{ServeMux: mux, h: Cors(c.Origin(), h)}, nil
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
	rpc = answered(rpc, at)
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
// method is whether the path names a method of a service this server has.
func method(at map[string]grpc.ServiceInfo, path string) bool {
	name, m, ok := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	if !ok {
		return false
	}
	for _, v := range at[name].Methods {
		if v.Name == m {
			return true
		}
	}

	return false
}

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

// Transcode is every service registered on `s`, answering the protocols a
// browser can speak.
//
// The two options are the whole of what makes this work against a gRPC server
// rather than a Connect one, and each of them fails in its own way when it is
// left out:
//
//   - the target protocol is gRPC, because that is the only one grpc-go knows.
//     Without it the transcoder hands a Connect request to a handler that reads
//     it as gRPC, and the frames do not line up.
//   - the target codec is protobuf, for the same reason. Without it a JSON body
//     is passed through to a handler that unmarshals it as protobuf, and the
//     error says the wire format is invalid -- which is true, and says nothing
//     about the option that caused it.
//
// The services are read off the server rather than listed, so an entity added
// to the schema is reachable from a page without anybody remembering this file.
func Transcode(s *grpc.Server) (http.Handler, error) {
	names := slices.Sorted(maps.Keys(s.GetServiceInfo()))
	if len(names) == 0 {
		return nil, fmt.Errorf("this server has no services on it")
	}

	vs := make([]*vanguard.Service, 0, len(names))
	for _, name := range names {
		vs = append(vs, vanguard.NewService(name, s,
			vanguard.WithTargetProtocols(vanguard.ProtocolGRPC),
			vanguard.WithTargetCodecs(vanguard.CodecProto),
		))
	}

	// A third option, and it is about whose a failure is: a body that is not
	// JSON, or JSON that is not the request, is the caller's (400), where the
	// transcoder's own codec says `unknown` (500). See [readable].
	t, err := vanguard.NewTranscoder(vs, vanguard.WithCodec(readable))
	if err != nil {
		return nil, fmt.Errorf("transcode: %w", err)
	}

	return t, nil
}

// Cors answers the preflight and says what a page may send and read.
//
// `is` decides which origins, and nil is none -- which is not "nothing works":
// a page served from the same origin as this listener makes no cross-origin
// request and needs no header from here. What it means is that a UI on a
// **different** origin, which is every `npm run dev`, has to be named.
//
// The header lists are `connectrpc.com/cors`'s rather than written out, with
// payday's own added: `Authorization`, because that is where payday reads a
// credential from; [authsession.IdentityHeader], because every call a page's
// store makes says which store it is for; and what the file handler (`asset`)
// is asked and answers with that no RPC is -- a page asks for part of a file
// with `Range` and for one it has with `If-None-Match`, and reads the
// `ETag` an upload is answered with, which is its digest, and the
// `Content-Range` and `Accept-Ranges` of a download. A list written out here
// is one that is right on the day it is written: a protocol adds a header,
// every app that copied the list refuses it, and the symptom is one browser
// failing on one call.
func Cors(is func(origin string) bool, next http.Handler) http.Handler {
	headers := strings.Join(append(cors.AllowedHeaders(), auth.Header, authsession.IdentityHeader, "Range", "If-None-Match"), ", ")
	methods := strings.Join(cors.AllowedMethods(), ", ")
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
