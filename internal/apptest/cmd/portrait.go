package cmd

import (
	"context"
	"io"
	"net/http"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/lesomnus/payday/asset"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/webcall"

	app "github.com/lesomnus/payday/internal/apptest"
)

// portrait is a holder's picture as an image a page puts in `<img src>`: a
// route of this app's own, `GET /holders/{id}/portrait`, served as the
// holder's `Get` through the chain the gRPC server runs (`webcall`).
//
// As the RPC and not as a method of its own, because there is an RPC to name:
// a picture of somebody is a read of the holder that asked for the picture.
// So whoever may not read the holder may not see it -- a policy, a role and a
// scoped credential that say `HolderService/Get` say it of this too -- the
// wall hides a holder of another tenant here as it does there, the limiter
// counts it from the caller's bucket, and the access record files it under
// the RPC, with whose picture it was. A download of `/assets/` asks nothing
// of the caller about the tenant in its path -- whoever the chain admits and
// names a tenant and a digest that tenant's namespace holds downloads it;
// this asks the row.
//
// `next` is the RPC's own handler, [Server.Walled]'s, which is what the gRPC
// server was handed: a route that named the RPC and did something else would
// make every rule about the RPC a rule about something it does not do.
func (s *Server) portrait(ctx context.Context) http.Handler {
	door := webcall.New(ctx, s.unary)
	const method = app.HolderService_Get_FullMethodName

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := door.Context(r)
		rw := &webcall.Response{ResponseWriter: w}
		defer webcall.Recover(ctx, rw, method)

		// The one spelling, as `/assets/` takes a tenant: another would be a
		// second URL of the same picture.
		id, err := pdid.Parse(r.PathValue("id"))
		if err != nil || id.String() != r.PathValue("id") {
			webcall.Refuse(ctx, rw, method, status.Error(codes.InvalidArgument, "a holder is named by its identifier"))
			return
		}

		req := app.HolderGetRequest_builder{
			Ref:    app.HolderRef_builder{Id: id.Bytes()}.Build(),
			Select: app.HolderSelect_builder{Portrait: proto.Bool(true)}.Build(),
		}.Build()

		var admitted context.Context
		v, err := webcall.Call(door, rw, r, method, req, func(ctx context.Context, req *app.HolderGetRequest) (*app.Holder, error) {
			admitted = ctx
			return s.Walled.Holder().Get(ctx, req)
		})
		if err != nil {
			webcall.Refuse(ctx, rw, method, err)
			return
		}

		ref, ok, _ := asset.RefOf(v.GetPortrait())
		if !ok {
			// A holder with no picture, or one this server did not write: the
			// holder is there, and the caller was allowed to know that much.
			webcall.Refuse(ctx, rw, method, status.Error(codes.NotFound, "this holder has no portrait"))
			return
		}

		// The file is opened once the chain has answered, on a context with
		// the chain's values and not the call's deadline.
		ctx, stop := webcall.Transfer(admitted, r)
		defer stop()
		f, _, added, err := s.Assets.Open(ctx, ref.Tenant, ref.Digest)
		if err != nil {
			webcall.Refuse(ctx, rw, method, err)
			return
		}
		defer f.Close()

		// What the bytes are, and not what the upload said they were: a type a
		// request names is the uploader's word, and `image/svg+xml` is a
		// document that runs script. Only the kinds an `<img>` renders and
		// nothing executes are said; anything else is bytes, which no page
		// renders.
		head := make([]byte, 512)
		n, err := io.ReadFull(f, head)
		if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
			webcall.Refuse(ctx, rw, method, status.Error(codes.Internal, "the portrait could not be read"))
			return
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			webcall.Refuse(ctx, rw, method, status.Error(codes.Internal, "the portrait could not be read"))
			return
		}
		kind := http.DetectContentType(head[:n])
		switch kind {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
		default:
			kind = "application/octet-stream"
		}

		// The rest is `/assets/`'s: told not to be sniffed or framed, run
		// nothing if opened as a document, and asked for again each time,
		// since whoever asks next may not be somebody who sees this holder.
		hd := rw.Header()
		hd.Set("Content-Type", kind)
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("Content-Security-Policy", "default-src 'none'; sandbox")
		hd.Set("Cache-Control", "private, no-cache")
		hd.Set("ETag", `"`+ref.Digest+`"`)

		http.ServeContent(rw, r, "", added, f)
	})
}
