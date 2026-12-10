package webcall

import (
	"encoding/base64"
	"net"
	"net/http"
	"strings"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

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
// Kept rather than refused, as `grpcx.AsMethod`'s is when there is no call on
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

var errSent = status.Error(codes.Internal, "webcall: the answer's headers have been written")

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
