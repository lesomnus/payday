//go:build js && wasm

package asset

import "google.golang.org/grpc"

// RegisterBridge serves the handler to the page this server runs inside, on
// `r` -- the server the page's calls reach it by, grpc-dgram's in an app's
// `wasm/main.go`. It is how `@lesomnus/payday/sandbox` hands a page's
// `AssetClient` a `fetch` (`box.assets`): the same uploads and downloads, of
// the same handler, admitted by the same chain, as over HTTP, where a page
// has no listener to send them to.
//
// One method of no declared service, carrying one HTTP request a stream; the
// note on `bridge.go` has the wire. It is in a build for a page and nowhere
// else, so a server with a listener has no way to serve bytes in messages by
// mistake. The stream interceptors are to pass it by: see [SkipBridge].
func (h *Handler) RegisterBridge(r grpc.ServiceRegistrar) {
	r.RegisterService(&bridgeDesc, h)
}

// SkipBridge is the stream interceptors `is`, each passing the method
// [Handler.RegisterBridge] serves on untouched, and every other stream as it
// would have:
//
//	drpc.ChainStreamInterceptor(asset.SkipBridge(chain.Stream...)...)
//
// The stream is not a request of the app's: it carries one, which is a call
// of [MethodUpload] or [MethodDownload] through the unary chain the handler
// was made with, and that is what authenticates it, asks the policy and is
// recorded -- once, as over HTTP, where the connection a request arrives on
// is not asked anything either. Asked of the stream interceptors as well, it
// would be refused by every policy that does not name a method no app
// declares, and authenticated by headers the stream does not carry.
func SkipBridge(is ...grpc.StreamServerInterceptor) []grpc.StreamServerInterceptor {
	return skipBridge(is)
}
