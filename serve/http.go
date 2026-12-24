package serve

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"time"
)

// NewHttp is an [http.Server] for a listener anybody can reach, answering with
// `h`, over TLS where `t` is not nil. Its fields are the caller's to change
// until it is served.
//
//   - A client has ten seconds to send a request's header, its TLS handshake
//     with it. With no bound, a connection left half way through one is kept
//     for ever, and costs whoever opens them nothing.
//   - A connection with nothing asked on it is closed after two minutes.
//   - Reading a body and writing an answer have no bound: a `Watch` is an
//     answer that does not end and an upload a body that takes what the
//     client's line takes, and net/http bounds a server's every request alike.
//     A route that wants one sets it with [http.ResponseController].
//   - A request's context carries what `ctx` carries, so what a route says with
//     `log.From(r.Context())`, and what it calls says, goes where `ctx` logs.
//     net/http's own carries nothing, and those lines are discarded. It does
//     not end with `ctx`: a stop lets what is being answered end.
//
// It is everything `ctx` carries: hand it the context the server runs under,
// and none with a caller on it.
func NewHttp(ctx context.Context, h http.Handler, t *tls.Config) *http.Server {
	base := context.WithoutCancel(ctx)

	return &http.Server{
		Handler:           h,
		TLSConfig:         t,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		BaseContext:       func(net.Listener) context.Context { return base },
	}
}
