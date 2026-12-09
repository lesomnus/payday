# Files

A row that refers to a file keeps the file's **digest**, and the bytes go
over HTTP: a client uploads the file, writes the row with the digest the upload
answered, and downloads it again by the URL the row then holds
(payday#410, #411). payday keeps the bytes, a namespace per tenant, and serves
the two requests through the same interceptors every call goes through.

The runtime is the [`asset`](../../asset) package; its comments are the detail.
The snippets use `pd` for your generated `server/pd` package and `acme` for
your app, as the [server guide](server.md) does.

- [1. Why a file is not uploaded through an RPC](#1-why-a-file-is-not-uploaded-through-an-rpc)
- [2. Turning it on](#2-turning-it-on)
- [3. Up, told, read, down](#3-up-told-read-down)
- [4. Claiming a file in an RPC of your own](#4-claiming-a-file-in-an-rpc-of-your-own)
- [5. Who may: the two methods](#5-who-may-the-two-methods)
- [6. What the requests go through](#6-what-the-requests-go-through)
- [7. The limits, which are decisions](#7-the-limits-which-are-decisions)
- [8. What is not here yet](#8-what-is-not-here-yet)

## 1. Why a file is not uploaded through an RPC

It is the obvious way, a `bytes` field on a request, and every app that took it
regretted it:

- **A message is held whole in memory**, on the client and on the server, and
  is capped by the server's message size: 4 MiB unless a deployment raises it
  for everything at once to let one call through.
- **A page sends it as JSON**, where `bytes` is base64: a third larger again,
  and parsed whole before the handler sees a byte of it.
- **A unary call has a deadline**, the server's call timeout for one that named
  none, and a large file on a slow connection is a call that times out.

An upload over HTTP is streamed into the store, has a limit of its own, and is
not a call's worth of time. What the row is written with is then a digest --
a few dozen bytes -- in an ordinary call that is held to everything a call is.

The one exception is `embedded`, the other half of `payday.Asset`: a file small
enough -- 64 KiB by default -- that a second request costs more than its bytes,
which a CLI or a test sends inside the call. Its limit is what keeps it from
becoming the door again; raise it and the reasons above are back.

## 2. Turning it on

`pd new` writes the block commented out in `<app>.yaml`, and an app made before
it has the field to add (see [migrating](../migrating.md)):

```yaml
assets:
  dir: /var/lib/acme/assets     # empty: no files, and no route
  path: /assets/                # on server.http
  max_upload_size: 67108864     # 64 MiB
  max_embedded_size: 65536      # 64 KiB
  hold: 24h                     # how long an upload waits for a row
  every: 1h                     # how often what waited too long is erased
```

Only `dir` has to be written; the rest are the defaults. `cmd.Build` opens the
store, `s.Assets`, and puts the sweep on the spin list as `payday.asset`, which
runs in one process of the deployment under the lease. The files are served on
the second listener, so a `dir` with no `server.http.addr` is refused as the
server starts: every URL a claim wrote would be a dead link.

The files are a flob store in the directory. Files anywhere else -- S3, or
memory for a page that is the whole server -- are handed in by the app,
`c.Assets.On(stores)` in place of `c.Assets.Store()`. There is no `memory` to
write in the file: a deployment that wrote it by mistake would find out at the
first restart.

## 3. Up, told, read, down

**Up.** A `POST` of the bytes, as `application/octet-stream`, to the path -- the
caller's own tenant -- or to the path and a tenant the caller sees:

```sh
curl -X POST http://localhost:8080/assets/ \
  -H 'Authorization: Bearer …' \
  -H 'Content-Type: application/octet-stream' \
  --data-binary @report.pdf
```

```json
{"ref": {"digest": "sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08", "size": "20481"}}
```

It is answered 201, or 200 for bytes already uploaded and not yet claimed, and
`ETag` is the digest. There is no URL in it: an upload is downloaded by nobody
until a row has claimed it, so the upload is not a way of handing a file to
whoever has the digest. A caller of no tenant -- an account calling as itself --
names the tenant: `POST /assets/<tenant>`.

**Told.** The row is written with the digest, by a call like any other, and the
server *claims* the file for the row's tenant ([section 4](#4-claiming-a-file-in-an-rpc-of-your-own)):

```json
{"report": {"ref": {"digest": "sha256:9f86…"}, "name": "report.pdf", "media_type": "application/pdf"}}
```

`name` and `media_type` are what the client says the file is; the server holds
them to being one file name and one media type and does not compare them with
the bytes.

**Read.** What the row keeps is what the claim answered, with the URL written by
the server -- never one a request sent:

```json
{"ref": {"digest": "sha256:9f86…", "size": "20481", "url": "/assets/01a257fa-…/sha256:9f86…"}, "name": "report.pdf", "media_type": "application/pdf"}
```

The URL is relative to the server's HTTP address, which the server does not
know; a client resolves it against the address it reached the server by.

**Down.**

```sh
curl http://localhost:8080/assets/01a257fa-…/sha256:9f86… \
  -H 'Authorization: Bearer …' -o report.pdf
```

`Range` is answered 206, an `If-None-Match` of the ETag 304, and `HEAD` with the
length and no body. The headers are the handler's own; see
[section 7](#7-the-limits-which-are-decisions).

A refusal of either is the JSON a transcoded call's is, `{"code": ..., "message":
...}`, at the status that code is answered with, so a page reads both alike. An
upload larger than the limit is 413 and `resource_exhausted` -- not 429, the
rate limit's, which a client answers by waiting and sending the same request
again -- and a body that is not `application/octet-stream` is 415. A page on
another origin may send `Range` and `If-None-Match` and read `ETag`,
`Content-Range` and `Accept-Ranges`; `web.Cors` says so for every route.

## 4. Claiming a file in an RPC of your own

Today the claim is the app's code, in an RPC of its own -- an
[overlay](schema.md#an-rpc-of-your-own) of the entity the file belongs to --
with the tenant **of the row**, which is not always the caller's: one call may
see several tenants and write in any of them.

```go
func (s *reports) Attach(ctx context.Context, req *acme.ReportAttachRequest) (*acme.ReportAttachResponse, error) {
	r, err := s.Next.Report().Get(ctx, acme.ReportGetRequest_builder{Ref: req.GetRef()}.Build())
	if err != nil {
		return nil, err
	}
	tenant, err := pdid.From(r.GetTenant().GetId())
	if err != nil {
		return nil, err
	}

	file, err := s.Assets.Claim(ctx, tenant, req.GetFile())
	if err != nil {
		return nil, asset.At("file", err)
	}

	// `file` is what the row keeps: its digest, its size and its URL.
	...
}
```

`s.Assets` is the server's store, handed to the layer where it is built. The
claim finds the digest among what the tenant holds, or links it from the
tenant's uploads -- reading and copying nothing, so a gigabyte costs what a
byte does -- and answers with a `ref` of its own writing. A digest uploaded for
another tenant, or never, or swept, is `FailedPrecondition` at `ref.digest`.
`asset.At` puts the refusal under your field, `file.ref.digest`, where
`pderr.At` would leave the `FailedPrecondition` where it was.

## 5. Who may: the two methods

An upload and a download are each a call of a method of no declared service:

| | |
| --- | --- |
| `asset.MethodUpload` | `/payday.AssetService/Upload` |
| `asset.MethodDownload` | `/payday.AssetService/Download` |

They are what a policy is asked about, as `gate.Call.Action`, what the limiter
counts and what the closed methods are asked of. With no policy, as `pd new`
writes the app, a caller may do both within the tenants it sees. A policy that
names methods names these too:

```go
func (p policy) May(ctx context.Context, c gate.Call) error {
	switch c.Action {
	case asset.MethodDownload:
		return nil
	case asset.MethodUpload:
		if p.mayWrite(ctx, c) {
			return nil
		}
	...
	}
	return status.Errorf(codes.PermissionDenied, "%s: not for this caller", c.Action)
}
```

and a role in a [file policy](file-policy.md) lists them as it lists any
other. The tenant a request names is held to what `Where` answers, as a read
is: a tenant the caller does not see is answered as a tenant with no such file,
404, in the same words as a digest that is not there.

A credential whose grant lists the methods it is for -- a token with scopes, a
delegation -- lists these two as well, or an upload with it is refused 403
where it is authenticated, as any call its grant does not name is
(`frame.Grant.Allows`).

**What an upload costs the limiter** is what any call costs: one. The limiter
asks `pd.Cost` of the method and the request, as for a call, and the generated
`Cost` answers one for every method it does not know -- these two among them --
whatever the file's size; a gigabyte and a byte draw the same from the
caller's bucket. The request it is handed is the empty `payday.Asset` the chain
sees, since the cost is charged before a byte is read, so what an upload can
be made to weigh is a number per upload and not per byte. An app that wants an
upload to weigh more writes a `Cost` of its own that answers for
`asset.MethodUpload` and asks `pd.Cost` for the rest, as the generated
`Cost`'s comment says an app that weighs RPCs of its own does, and hands that
to `grpcx.LimitUnary` in place of `pd.Cost`:

```go
func cost(method string, req any) int {
	if method == asset.MethodUpload {
		return 4
	}
	return pd.Cost(method, req)
}
```

A cost is charged at once, so one above the deployment's `server.limit.burst`
is an upload refused for ever ([the interceptors](server.md#4-the-interceptors);
`grpcx.Cost`).

## 6. What the requests go through

The unary interceptors of the app's chain, the same instances the gRPC server
runs: one limiter, so an upload draws on the bucket a caller's RPCs draw on;
one access record; the authentication, the gate, the closed methods. The
request is made to look as a call the HTTP transcoder hands over looks -- its
headers are the incoming metadata, its connection the peer -- and what an
interceptor sets with `grpc.SetHeader` reaches the response: a session cookie
cleared on the way to a 401 is cleared in the browser.

The chain admits, and that is all it does. The bytes are moved after it has
answered, without the deadline it was given: `server.timeout` is a call's, and
a file larger than one call's worth of time is not cut by it. The transfer
ends when the request does.

Not run: the stream interceptors, which no request here is, and the server's
stats handlers -- no trace and no line of the call log is made of an upload or
a download. A panic while the bytes move is logged as a call's is and answered
`Internal`, or cuts the response where some of it had left. See
[the interceptors](server.md#4-the-interceptors).

## 7. The limits, which are decisions

- **Who can read a file is whoever sees its tenant and knows its digest.** A
  digest is learnt by reading a row that has it, so the row's wall is the first
  gate. What is accepted with it: somebody who could read the row once and has
  lost the right, and kept the digest, can still download the file while it
  is the tenant's. A download that asks the row again is for the app that
  needs it.
- **A file is always served as `application/octet-stream`**, as an attachment,
  with `X-Content-Type-Options: nosniff`, `Content-Security-Policy: default-src
  'none'; sandbox` and `Cache-Control: private, no-cache`. The type the client
  wrote is kept on the row and not served, and nothing a request said or a row
  holds becomes a header: a file served as the type its uploader chose is an
  HTML page on the app's origin, running in whoever opens it. A page that wants
  to show a picture reads the bytes and makes a `blob:` URL of the row's
  `media_type`.
- **A file is narrowed by tenant and by method, and not by set.** The handler
  holds a request to the tenants the call sees (`frame.Narrow`), and
  authentication to the methods the credential's grant names; it does not
  ask about sets (`frame.NarrowSet`), the second axis a schema may declare
  inside a tenant, because a file is a tenant's and not a set's. So a
  credential narrowed to one set of a tenant is, to the file handler, a
  credential of the tenant: it can download any file of that tenant whose
  digest it knows. It learns a digest only from a row it can read, which its
  set does narrow; what it cannot learn that way it cannot name. An app whose
  sets have to keep files apart from each other keeps them in tenants of
  their own until a download asks the row again.
- **An abandoned upload lingers.** Its bytes are kept for `hold` from the last
  time they were uploaded, then until the sweep after that, and then on a
  directory store until the store's reclaim lets the bytes go, whose grace is
  the hold again. A file a row claimed is not touched by any of it.
- **One limit for every upload.** `max_upload_size` is the deployment's; there
  is no per-tenant quota, and no resumable upload.
- **No fetching.** The server never downloads a file from a URL a client names.

## 8. What is not here yet

A field of an entity that is a `payday.Asset` -- written by the generated
`Add` and `Patch`, claimed as they write it -- is refused by `pd gen` today
([schema](schema.md#8-what-generation-refuses)); it is step 2 of payday#410.
Until then a file is claimed by an RPC of your own, as above, and kept in what
your row has for it. What happens to the bytes when the row that referred to
them is erased is a later step too: today they stay in the tenant's namespace.

## Where to go next

| | |
| --- | --- |
| [`asset`](../../asset) | the store, the claim, the sweep and the handler, and what each refuses |
| [server.md](server.md) | the chain, the spin list the sweep goes on, the second listener |
| [errors.md](errors.md) | a refusal's field path, which `asset.At` builds |
