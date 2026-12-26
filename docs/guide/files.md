# Files

A row that refers to a file keeps the file's **digest**, and the bytes go
over HTTP: a client uploads the file, writes the row with the digest the upload
answered, and downloads it again by the URL the row then holds
(payday#410, #411). payday keeps the bytes, a namespace per tenant, and serves
the two requests through the same interceptors every call goes through. A
field of an entity that is a `payday.Asset`, or holds them inside a message, a
list or a map, is claimed by the generated gate as a write sets it (payday#413,
#510). On a store that signs URLs -- S3 -- the bytes do
not pass through the server: a client uploads to the bucket and downloads from
it, by URLs the server hands out once its interceptors have admitted the call
(payday#447).

**A file is reached by its tenant and its digest.** A file is in a tenant's
namespace because bytes were sent for that tenant -- uploaded for it, written
inside a call that writes one of its rows, or copied there by the app's own
code -- and a row of that tenant takes only a file its namespace holds. A
digest alone gets nothing: one only another tenant holds is, to this tenant's
asks, claims and downloads, a digest nobody holds. **A caller
reaches its own tenant's files**, and those of another only where the app says
so, in one line where it makes its handler
([section 6](#which-tenants-files-a-caller-reaches)); access decided
file by file the app builds itself. And **payday does not remove a file nothing refers to**:
one uploaded and never written on a row, or let go of by its row, stays in its
namespace until the app erases it; the store's own reclaim takes only bytes no
namespace holds ([section 9](#9-when-a-file-goes)).

The runtime is the [`asset`](../../asset) package; its comments are the detail.
The snippets use `pd` for your generated `server/pd` package and `acme` for
your app, as the [server guide](server.md) does.

- [1. Why a file is not uploaded through an RPC](#1-why-a-file-is-not-uploaded-through-an-rpc)
- [2. Turning it on](#2-turning-it-on)
- [3. Up, told, read, down](#3-up-told-read-down)
- [4. A file on an entity](#4-a-file-on-an-entity)
- [5. A write that does not pass the gate](#5-a-write-that-does-not-pass-the-gate)
- [6. Who may: the two methods](#6-who-may-the-two-methods)
- [7. What the requests go through](#7-what-the-requests-go-through)
- [8. The limits, which are decisions](#8-the-limits-which-are-decisions)
- [9. When a file goes](#9-when-a-file-goes)
- [10. From a page](#10-from-a-page)
- [11. From Go](#11-from-go)
- [12. From the command line](#12-from-the-command-line)
- [13. What not to do instead](#13-what-not-to-do-instead)
- [14. What is not here yet](#14-what-is-not-here-yet)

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

An upload over HTTP is a body and not a message, has a limit of its own, and is
not a call's worth of time. On a bucket it does not reach the server at all: the
client sends it straight there ([section 2](#2-turning-it-on)). What the row is written with is then a digest --
a few dozen bytes -- in an ordinary call that is held to everything a call is.

The one exception is `embedded`, the other half of `payday.Asset`: a file small
enough -- 64 KiB by default -- that a second request costs more than its bytes,
which a CLI or a test sends inside the call. Its limit is what keeps it from
becoming the door again; raise it and the reasons above are back.

## 2. Turning it on

`pd new` writes the block commented out in `<app>.yaml`, and an app made before
it has the field to add:

```yaml
assets:
  dir: /var/lib/acme/assets     # empty: no files, and no route
  path: /files/                # on server.http
  max_upload_size: 67108864     # 64 MiB
  max_embedded_size: 65536      # 64 KiB
  redirect_ttl: 5m              # a download URL a bucket signed is good for
  upload_ttl: 5m                # an upload URL a bucket signed is good for
  upload_through_server: false  # true: where a bucket signs no upload, take it here
```

Only `dir` -- or `database`, below -- has to be written; the rest are the
defaults. `cmd.Build` opens the
store, `s.Assets`, and hands it to the gate (`pd.GateBuild(pd.GateAssets(assets))`).
Nothing runs on the spin list for the files. A schema with a `payday.Asset` field does not
start without a store: the gate says which fields it would have claimed, and
that neither `assets.dir` nor `assets.database` names one. The files are served on
the second listener, so a `dir` or `database` with no `server.http.addr` is refused as the
server starts: every URL a claim wrote would be a dead link.

The files are a flob store in the directory -- or in the app's own database,
with `database: true` in place of `dir`:

```yaml
assets:
  database: true        # the files are kept in the app's database (`db:`)
```

The same namespaces, in tables beside the app's (`flob_blob`, `flob_chunk`,
`flob_ref`, `flob_meta`), made where the app's are: by `cli.Migrate`, which
`<app> init` and `<app> migrate` run, and `serve` with `db.migrate: true`. A serving process
that may not create a table has them made by whatever migrates its database,
as the app's own are. `dir` and `database` together are refused as the server
starts.

A `serve` without `db.migrate` asks for them as it starts, after it has
checked the app's own tables, and makes nothing: where one is missing, or of a
layout this build does not know, it does not start, and says which tables and
what makes them --

```
assets: the files' tables are not this build's (sql tables not initialized: tables flob_blob, flob_chunk, flob_ref, flob_meta are missing; Init makes them); a migration of the app's makes them: `init` on a new store, `serve` with `db.migrate: true`, or the app's own command that migrates (`migrate`, where `pd new` wrote it)
```

-- which is what a deployment that took `database: true` on a database it
migrated before is told, until its migration has run once. It is asked once,
at the start: tables dropped under a server that is running are found by the
first upload, as a dropped table of the app's is.

Choose it for **small files** -- an avatar, a logo, a manual -- in an app that
has a database and **no disk to promise**: there is no volume, one backup holds
the rows and their files from the same moment, and every replica of a
PostgreSQL deployment reads the same files. What it costs is the database's:

- **The bytes are in the database's backups, its replication and its WAL**,
  and count toward each. A file erased leaves no copy in the tables once the
  store's reclaim has run; the copies in backups are the operator's.
- **An upload is written a chunk a statement**, 256 KiB each, and a download
  read a chunk a query. On SQLite each chunk is a write in its turn with every
  other write.
- **`max_upload_size` is the limit** of the tables as well as of an upload --
  one number -- and it is 64 MiB unless written; a database is not where large
  files are best kept, and raising it is a decision about the database.

`cmd.Build` opens either with `c.Assets.In(db, dialect)`, handed the
connection and dialect `c.Db.Open` answered. Files anywhere else -- S3, or
memory for a page that is the whole server -- are handed in by the app,
`c.Assets.On(stores)` in place of `c.Assets.In(db, dialect)`; `pd new` writes
`cmd.Config.AssetStores` for it, a field set by code and never read from the
file, which a test sets to `flob.NewMemStores()`, and so does a sandbox of a
tab's own. A sandbox the tabs share keeps its database in a directory of the
browser's private file system, one per generation of data, and keeps its files
in the same directory beside the database -- flob's OPFS store, under `files/`
(`dbsqlite3wasm.SandboxFiles`) -- so that a row and its bytes are reset
together: a reset removes the directory, and both go with it. There is no
`memory` to write in the file: a deployment that wrote it by mistake would find
out at the first restart.

**Where each tenant's files go** is the `flob.Stores` the store is made on. A
tenant's files are the flob namespace `asset-<tenant>` (`asset.NamespaceOf`),
the same tenant that is the segment of a file's URL before its digest, and the
store asks the stores to `Use` that name. A namespace is what a file is
found in: a row's claim, an ask and a download each look in the one of the
tenant they are for, and nowhere else. Which tenants a caller may name in a
path is the handler's rule, the caller's own unless the app says otherwise
([section 6](#which-tenants-files-a-caller-reaches)).
A deployment that keeps some tenants' files in another bucket hands in stores
whose `Use` routes by it, through `c.Assets.On(stores)`; payday has nothing to
be told about it.

**On S3**, a store that signs URLs (flob's `S3Stores`, handed in with
`c.Assets.On(stores)`), the bytes go between the client and the bucket:

- **Up.** A client that asks where to send a file ([section 3](#3-up-told-read-down))
  is answered with a `PUT` the bucket signed for the tenant's namespace, good
  for `upload_ttl` -- five minutes unless written -- whose signature covers
  the file's SHA-256, its length and `content-type: application/octet-stream`.
  The bucket refuses other bytes. The bytes land at `up/<namespace>/…`, a key
  of that tenant's own, and stay there until a row of the tenant claims the
  file: the claim takes them in (flob's `TakeUpload`, a copy inside the
  bucket to the one shared `blob/` where it has not got them, and the upload
  deleted), and a claim of any other tenant finds nothing there. flob signs
  one only where it has seen the bucket check the checksum
  (`S3Config.DirectAdd`; see flob's `s3.md`), and what happens where it has not
  is [below](#a-bucket-that-will-not-sign). A file over 5 GiB, more than one
  `PUT` takes, is refused at the ask: 413, `TOO_LARGE`.
- **Down.** An admitted `GET` of a file is answered `307` to a URL the bucket
  signed, good for `redirect_ttl`, and the bytes go from the bucket to the
  client. A client that asks where the file is instead
  (`Accept: application/json`) is answered with the URL, and fetches it with
  nothing of its own -- which the clients below do, so that a credential or
  `payday-identity` never goes to the bucket. A `HEAD`, and a `GET` the store
  fails to sign, are answered with the bytes as on every other store.

What the operator gives the bucket for this:

- **It is reachable by the clients**, at `public_endpoint` where that is not
  the address the server reaches it by.
- **For a page, CORS** that allows the page's origin to send `PUT` with the
  request headers `content-type` and `x-amz-checksum-sha256` -- to the keys
  under `up/`, where the uploads go -- and `GET` with none, of the keys under
  `blob/` and `trash/`, which the downloads are signed for. A rule that names
  keys, rather than the bucket, covers both. Nothing else is sent: no
  credential (`credentials: 'omit'`), and `content-length` is the browser's
  own. No response header has to be exposed. For MinIO,
  `MINIO_API_CORS_ALLOW_ORIGIN=https://app.example`.
- **The rights of the server's own credential**, under the store's prefix:
  - `blob/`, `refs/` and `trash/`: read, write and delete.
  - `up/`: read, write and delete. A claim reads an upload, copies it to
    `blob/` and deletes it; an upload is signed with this credential, so the
    client's `PUT` needs its right to write; and **erasing a file deletes the
    tenant's upload of it**, so `s.Assets.Erase` fails without the right to
    delete, whether or not there was an upload.
  - `probe/`: write and delete. flob writes `probe/checksum` to see that the
    bucket refuses bytes that are not their checksum's, before it signs an
    upload. Without the right to write it, nothing is signed; without the right
    to delete it, one small object stays.
  - Listing the bucket, for `s.Assets.Empty` and a reclaim.
- **A lifecycle rule, if it wants one**, knowing that an upload straight to
  the bucket is kept under `up/` until a row of its tenant claims it, and
  that flob's reclaim removes one older than its grace ([section 9](#9-when-a-file-goes)):
  a rule that expires `up/` after longer than that grace does the same. A rule
  on `blob/` is a rule on files rows hold.

### A bucket that will not sign

A bucket is chosen so that files do not pass through the server. So one that
signs no upload is refused, and not worked around:

| what the bucket says to the probe | `serve`, as it starts | an ask |
| --- | --- | --- |
| no: a credential without the right to `probe/`, a bucket that stores bytes that are not their checksum's, `S3DirectAddNever` | does not start, and says what the bucket answered | `FailedPrecondition`, `NO_DIRECT_UPLOAD` |
| nothing: it cannot be reached, or answers 5xx or 429 | starts, and logs a warning | `Unavailable`, with a delay to ask again after |

A client does nothing about the first: it does not ask again, nor send the bytes
elsewhere, but says that files cannot be uploaded now. The cause is on the
server's log, at `ERROR`, for the operator: once for each cause and again each
hour it lasts, not once a request. After it is put right an ask finds out within
a minute, with no restart.

The start asks what the probe asks and no more. It **does not prove the right to
write `up/`**: a URL signed by a credential without it is refused by the bucket
as the client uses it, `403`, which no log of the server's has. Upload one file
after changing a policy. Stores of your own that route a tenant to a bucket are
asked at the start only if they have an `Unwrap() flob.Stores`, or answer
`CheckPresign` themselves; an ask is refused alike without either.

**`upload_through_server: true`** takes the uploads here instead, wherever the
bucket signs none, for either reason, with a warning on the log in place of the
error. Each upload is then written whole to the server's temporary directory
(`S3Config.SpoolDir`, or `TMPDIR`) before it is sent to the bucket, since its
digest comes first: room for `max_upload_size` times the uploads at once, which
a container may not have. It is for a bucket that cannot be made to check a
checksum. A bucket that signs is sent the uploads directly whether or not it is
set, and a directory or a database, which cannot sign, has every upload through
the server without it.

That is what an ask answers. The server's own upload path takes a `POST` of bytes
on every store ([section 3](#3-up-told-read-down)), and on a bucket it goes
through the same temporary directory: it is what a client that cannot read its
file twice uses.

### How long a signed URL is good for

Whoever holds a signed URL uses it until it expires -- downloads the file, or
uploads those exact bytes -- so both are kept short; neither is taken back,
[by an erasure either](#9-when-a-file-goes).

### In the sandbox

The sandbox -- the server inside a page -- has no listener, and serves the
page the same handler another way: each request a page's file client would
send over HTTP goes on the connection the page's calls take, and the server
hands it to the handler as a request (`asset.Handler.RegisterBridge`, which
`pd sandbox init` writes). So **a page uploads and downloads under the
sandbox as it does against a server** -- the same client, the same chain
admitting each request, the same limit, kept in the page's store: memory in a
sandbox of a tab's own, the database in one the tabs share. What it cannot do
is serve a URL: a row's `url` names nothing a browser opens there, so a page
under the sandbox shows a file by a `blob:` URL of what it downloaded
([section 10](#10-from-a-page)).

## 3. Up, told, read, down

**Up.** The clients below ask first, and a client of your own may: a `POST` of
the file's digest and size, as `application/json`, to where the bytes would
go -- the path, for the caller's own tenant's namespace, or the path and a
tenant:

```sh
curl -X POST http://localhost:8080/files/ \
  -H 'Authorization: Bearer …' \
  -H 'Content-Type: application/json' \
  -d '{"ref": {"digest": "sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08", "size": "20481"}}'
```

It is answered 200 with one of three:

```json
{"asset": {"ref": {"digest": "sha256:9f86…", "size": "20481"}}}
{"upload": {"method": "PUT", "url": "https://bucket.example/up/asset-01a257fa-…/sha256/9f86…?X-Amz-…", "headers": {"content-length": "20481", "content-type": "application/octet-stream", "x-amz-checksum-sha256": "n4bQgYhMfWWaL+qgxVrQFaO/TxsrC4Is0V1sFbDwCgg="}, "expires": "2026-12-11T10:05:00Z"}}
{"upload": {"method": "POST", "url": "/files/01a257fa-…"}}
```

- **`asset`**: the tenant's namespace holds the file, and there is nothing to
  send. It is the answer an upload of the bytes would have had.
- **`upload` to a URL**: the bucket's, signed for the tenant's namespace. Send
  the bytes as the whole body, with exactly those headers and nothing else --
  no credential of the app's -- before `expires`. 2xx is done, and anything else is a refusal.
  The file is then the tenant's upload and in no namespace yet: a row of that
  tenant claims it, and it downloads from then on. Sending the same bytes
  again is harmless, and an ask before the claim is signed again.
- **`upload` to a path**: the server's own upload path, with the tenant's
  identifier in it, on a store that cannot sign. Send the bytes there, as
  below.

A bucket that can sign and does not is a refusal, `NO_DIRECT_UPLOAD` or
`Unavailable` ([section 2](#a-bucket-that-will-not-sign)).

Only the tenant's namespace is asked. A digest another tenant holds -- which
the store keeps once for every tenant, in its pool -- is answered as one
nobody holds, with the same answer and by the same requests to the store, so
an ask tells a caller nothing of what anybody else has, nor whether a size
they guessed for a digest is right.

The size an ask says is held to `max_upload_size` as the bytes are: 413. A
body that is not an ask -- not a `payday.Asset` with a `ref` of a digest and a
size -- is 400. A field the server does not know is ignored, as in a call's
JSON, so a client may be newer than the server it asks.

**Up, the bytes.** A `POST` of the bytes, as `application/octet-stream`, to the
path -- the caller's own tenant's namespace -- or to the path and a tenant,
whatever the store:

```sh
curl -X POST http://localhost:8080/files/ \
  -H 'Authorization: Bearer …' \
  -H 'Content-Type: application/octet-stream' \
  --data-binary @report.pdf
```

```json
{"ref": {"digest": "sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08", "size": "20481"}}
```

It is answered 201, or 200 for bytes the namespace already holds, and `ETag` is
the digest. The file is in the namespace from then on, and downloads by its
digest; there is no URL in the answer, since a URL is what a row holds. It is
that tenant's: a row of another tenant does not find it (section 4), so a
file is uploaded for the tenant of the row that will refer to it. A caller of
no tenant -- an account calling as itself -- names the tenant: `POST
/files/<tenant>`, and so does a caller writing a row of a tenant not their
own; the app has to admit either
([section 6](#which-tenants-files-a-caller-reaches)).

**The tenant in a path** is written one of three ways, in an upload, an ask
and a download alike: its identifier; `_`, the caller's own; and `@alias`, the
tenant of that alias, which `pd new`'s `serve.go` resolves with the app's own
lookup of a tenant by alias (`asset.WithAliases`). Both are resolved inside the
chain, after the interceptors admitted the call, so an alias is looked up only
for a caller the limiter and the policy let through, and the tenant it names
is what a rule of which tenants a caller may name is asked about
([section 6](#which-tenants-files-a-caller-reaches)). An alias of no tenant is
answered as a file that is not there, in the same words. What the server
writes -- the path in an ask's answer, a row's `url` -- always holds the
identifier: an alias can change, and a URL a row keeps cannot. Any other
spelling, an identifier in capitals among it, is 404.

**Told.** The row is written with the digest, by a call like any other, and the
server *claims* the file for the row's tenant ([section 4](#4-a-file-on-an-entity)):

```json
{"report": {"ref": {"digest": "sha256:9f86…"}, "name": "report.pdf", "media_type": "application/pdf"}}
```

`name` and `media_type` are what the client says the file is; the server holds
them to being one file name and one media type and does not compare them with
the bytes.

**Read.** What the row keeps is what the claim answered, with the URL written by
the server -- never one a request sent:

```json
{"ref": {"digest": "sha256:9f86…", "size": "20481", "url": "/files/01a257fa-…/sha256:9f86…"}, "name": "report.pdf", "media_type": "application/pdf"}
```

The URL is relative to the server's HTTP address, which the server does not
know; a client resolves it against the address it reached the server by.

**Down.**

```sh
curl http://localhost:8080/files/01a257fa-…/sha256:9f86… \
  -H 'Authorization: Bearer …' -o report.pdf
```

From a store that signs nothing, `Range` is answered 206 and an `If-None-Match`
of the ETag 304. On a store that signs URLs a `GET` is answered `307` to the
bucket whatever it carries, and the bucket answers both. `HEAD` is the length
and no body, on every store. The headers are the handler's own; see
[section 8](#8-the-limits-which-are-decisions).

**Where it is.** A `GET` with `Accept: application/json`, and no other type,
asks where the file is rather than for it. On a store that signs URLs it is
answered 200 with `{"url": "https://bucket.example/…", "expires":
"2026-12-11T10:05:00Z"}`: fetch that URL with nothing of the app's -- no
credential, no `payday-identity` -- before it expires. On any other store, and
where the store failed to sign, it is answered with the bytes, as
`application/octet-stream`: the type of the answer tells the two apart. A
browser's navigation and an `<img src>` accept several types, and are
redirected as before.

A refusal of either is the JSON a transcoded call's is, `{"code": ...,
"message": ...}`, at the status that code is answered with, so a page reads both
alike. An upload larger than the limit is 413 and `resource_exhausted`, for the
reason `TOO_LARGE` -- not 429, the rate limit's, which a client answers by
waiting and sending the same request again -- and a body that is neither
`application/octet-stream` nor the `application/json` of an ask is 415. A page on
another origin may send `Range` and `If-None-Match` and read `ETag`,
`Content-Range` and `Accept-Ranges`; `web.Cors` says so for every route.

## 4. A file on an entity

Declare the field, and the generated gate claims what a write sets on it:

```proto
import "payday/asset.proto";

message Report {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  payday.Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  payday.Asset file = 8 [(orm.field) = {nullable: true}];
  ...
}
```

On an `Add`, on each item of an `AddMany`, on a `Patch` and on an `Apply` that
writes the field, the gate hands the request's `payday.Asset` to the store's
claim **for the tenant of the row** -- not the caller's: one call may see
several tenants and write in any of them -- and passes on a copy of the request
with what the claim answered, before the row is stored. The caller's message is
not changed. What the row keeps, and what the trail records the write as, is
the claimed file: its digest, the size the store has and the URL the server
writes. A URL or a size the request said is never kept; a size that is not the
store's is refused. An `embedded` file is stored and kept as a `ref`, so its
bytes are in the store and never on the row or the trail.

The tenant of the row is the request's for an `Add` -- the tenant it names, or
the row the first step of the entity's `tenanted.via` path names, read through
the wall -- and the row's own for a `Patch` and an `Apply`, read through the
wall step by step to the tenant. The tenant entity's own file is its own, on a
`Patch` and an `Apply`; on an `Add` it is refused, since there is no tenant yet
to have uploaded it for. A `Patch` that clears the field (`file_null`) or does
not mention it, and an `Apply` that does not write it, ask the store nothing.

The claim asks whether the row's tenant's namespace holds the digest -- or,
where it does not and the store takes uploads straight to it (S3), whether
that tenant uploaded it there, and then takes the upload in -- and whether its
size is what the request said; nothing else. It does not look at another
tenant's namespace, nor at the store's pool, where the same bytes uploaded for
another tenant are kept: a file is a row's because bytes were sent for the
row's tenant. A refusal is at the field: a digest the row's tenant holds
nowhere -- never uploaded for it, uploaded for another tenant, or erased --
is `FailedPrecondition` at `file.ref.digest`, and in an `AddMany` at
`items[1].file.ref.digest`, in the same words whichever it is. An `Apply` is
claimed where the document writes the field once, in an entry of its own; a
document that writes it twice, or with other columns in one entry, is refused
`Unimplemented`, since the document is what the trail records and the other
writes would stay in it unclaimed.

A file of one tenant that a row of another should hold -- a template a
headquarters shares with its branches, a caller who sees two tenants and
uploaded for the wrong one -- is uploaded again for the row's tenant, or
copied there by the app's own code once it has decided the caller may:

```go
// In a layer or an RPC of the app's, after its own check.
if _, err := s.Assets.Copy(ctx, hq, branch, digest); err != nil {
	return nil, err
}
```

`Store.Copy` links the file -- no bytes are read on a store that keeps both
tenants in one pool, and they are read and added where it keeps them apart --
and nothing in the handler or the gate calls it. A file `from` does not hold
is `NotFound`, as its download is.

A file field may be `personal`, which keeps its value off the trail as any
personal field's is, and `stamped`, which a request does not set and the
gate does not claim (section 5). An immutable one is claimed by the `Add`
alone, which is the one write that sets it.

### A file inside a field

A field may hold files rather than be one: a message with a `payday.Asset` in
it, a list of them, a map whose values are them or hold them, at any depth --
an image and the variants made of it, in one field (payday#510). The shape
below is an app's own; payday ships one for an edited picture, `payday.EditableImage`
([below](#an-image-with-its-original-and-its-sizes)):

```proto
message Picture {
  Image original = 1;
  string caption = 2;
  repeated Image variants = 3;

  message Image {
    payday.Asset file = 1;
    uint32 width = 2;
    uint32 height = 3;
  }
}

message Robot {
  ...
  Picture picture = 36 [(orm.field) = {nullable: true}];
  repeated payday.Asset photos = 37;
  map<string, payday.Asset> sheets = 38;
}
```

The column is one document, and **it is written whole**. A write that sets it
-- an `Add`, an item of an `AddMany`, a `Patch` that sets the field, an
`Apply` entry that assigns it -- has every file in it claimed, as one that is
the field is: for the row's tenant, in a copy of the request, with the size
the store has and the URL the server writes in place of what the request
said. What is beside them -- `caption`, `width` -- is kept as it was written.
A refusal names the place of the file in the field: a digest the store holds
nowhere is `FailedPrecondition` at `picture.variants[1].file.ref.digest`, at
`photos[0].ref.digest`, at `sheets["front"].ref.digest`, and in an `AddMany`
at `items[1].picture.original.file.ref.digest`. A field with no file set in
it asks the store nothing.

**A write inside such a field is refused**, `Unimplemented`, and nothing is
stored: an `Apply` entry whose path goes into the field, an append to a list,
an element of one set or removed, a key of a map set or removed, a `nest`
into it, the field written twice in one document or with other columns in
one entry. Each would be a part of the document merged into what the row
holds, and the gate would have to find a file in a change of a document it
does not read. It is refused by which field it is and not by what it writes:
an element with no file in it is refused too, since what one entry leaves
without a file the next can fill. **Set the whole field**, with what it holds
now -- which is how an image and its variants are meant to change, together.
A `Patch` sets a field whole already; it cannot write inside one. Removing the
field, as an entry of its own, is passed as it is: there is nothing to claim.
Of a field that is a message, a path into it is refused before the gate reads
the document, by the patch engine, which writes the message as one column with
nothing inside it to address; the gate's own refusal is what covers a list or
a map, which the engine would write into. Either way it is `Unimplemented` and
nothing is stored.

`pd gen` refuses a file field the gate could not claim safely
([schema](schema.md#8-what-generation-refuses)): `secret`, whether it is a
file or holds them; on an entity behind no wall or one that names its tenant
by a column, or on one whose path to the tenant has a step that may be empty
or repointed. The last follow from the namespace being the row's tenant: a
row with no tenant, several, or one it can leave has no one namespace for its
file to be in. A message that holds itself is accepted with the rest: what is
walked is the value, which ends where the type need not.

**A write that fails after the claim** -- refused behind the gate, or by the
database -- leaves the file in the namespace with no row referring to it. One uploaded
straight to a bucket was in no namespace before the claim and is in the tenant's
after it, so a reclaim no longer takes it. Nothing takes it away
([section 9](#9-when-a-file-goes)); the same digest written again finds it.

### An image, with its original and its sizes

A picture a person edits -- a profile photo cropped to a square, a cover cut to
a band -- is kept as three things: the file it was made from, the crop chosen
of it, and the files made of that crop at the sizes the pages draw it at. Kept
so, a second device opens the editor where the first left it, and can bring
back what the crop cut away. payday ships the message for it,
`payday.EditableImage` in `payday/image.proto` (payday#499), which an app
declares as a field like any other:

```proto
import "payday/image.proto";

message Profile {
  ...
  payday.EditableImage portrait = 9 [(orm.field) = {nullable: true}];
  payday.EditableImage banner = 10 [(orm.field) = {nullable: true}];
}
```

```proto
message EditableImage {
  Image original = 1;           // may be unset
  ImageCrop crop = 2;           // unset or all zero: the whole image
  repeated Image variants = 3;  // ascending by width
}
message Image {
  payday.Asset file = 1;
  uint32 width = 2;             // the size the file is, in pixels
  uint32 height = 3;
}
message ImageCrop {
  double left = 1;              // fractions of the original cut from each edge
  double top = 2;
  double right = 3;
  double bottom = 4;
  double rotation = 5;          // degrees clockwise
}
```

It is a field that holds files, so it is what the section above says: every
file in it claimed as a write sets it, and **written whole** -- a write of the
crop alone, or of one variant, is refused. That is also what keeps the
original, the crop and the variants one edit: a row never holds variants made
of a crop it no longer has.

**The app makes the variants.** payday does no image work: it decodes nothing,
measures nothing, resizes nothing, strips no metadata, and checks none of the
numbers against the bytes or against each other. An edit is, in the page or
the app's own server:

1. Apply the original's EXIF orientation to its pixels, strip what it should
   not keep -- a location, a camera's serial -- and upload it. Its `width` and
   `height` are of that upright image.
2. Let the person choose the crop, and write it as fractions of that size.
3. Render the crop at each size the app shows it at, measure each result,
   upload each.
4. Write the field once, with all of it.

A page can do all four with a canvas and `files.upload`. A server that must
know the bytes are clean -- a page can be bypassed -- does them itself: it
downloads the original the page uploaded, makes the rest, and writes the field
through the gate. Neither is payday's; what the field holds is the writer's
word, as `name` and `media_type` are.

**The crop is of the oriented original**, the image upright with its
orientation in its pixels, `W` × `H` (`original.width` × `original.height`).
`left` and `right` are the fractions of `W` cut from those edges, `top` and
`bottom` of `H`, so what is kept is

```
x ∈ [left·W, (1−right)·W]     y ∈ [top·H, (1−bottom)·H]
```

with x to the right and y down from the top-left corner. **All zero is the
whole image, unedited**, and an unset `crop` is the same: a number left unset
reads zero, so a crop is written as insets for zero to mean that nothing was
done. A banner kept at its own proportions has no crop. The edited image has
the proportions `(1−left−right)·W : (1−top−bottom)·H`, and so has every
variant, up to rounding.

`rotation` turns the image, in degrees clockwise, about the centre of the kept
rectangle; what is kept is what a frame of the kept rectangle's size, upright,
centred on that point, shows of it. Written out, so that two editors agree: a
point of the edited image at `(u, v)` from its centre -- in pixels of the
original, y down -- shows the original at

```
c + (u·cos θ + v·sin θ,  −u·sin θ + v·cos θ)
```

where `c` is the centre of the kept rectangle and `θ` the rotation in radians.
Turned, the frame's corners can fall outside the original; what fills them, or
whether the editor refuses such a crop, is the app's.

For example, a photo 3000 × 2000 cut to a square in its middle is

```
left: 0.25  right: 0.25  top: 0.125  bottom: 0.125
```

which keeps x from 750 to 2250 and y from 250 to 1750: 1500 × 1500, centred on
(1500, 1000). With `rotation: 10` as well, the top-left corner of the edited
image, at (−750, −750) from its centre, shows the original at
(1500 − 750·0.985 − 750·0.174, 1000 + 750·0.174 − 750·0.985) ≈ (631, 392):
still inside the photo, so nothing has to be filled there. Its variants are
square, say 128, 512 and 1024 on a side.

**payday checks no range.** An app refuses what makes no rectangle: an inset
below zero, `left + right ≥ 1` or `top + bottom ≥ 1`, and NaN or an infinity
in any of the five.

**A variant's size is the size its file is**, not the size it was made for.
An app that makes a 128-pixel variant of a 100 × 100 original stores 100 ×
100 and says so; a page that took the 128 at its word would draw it blurred
without knowing. Ascending by width, no two alike. `original` and a variant may
be one file, by the same digest -- a small original shown as it is -- which is
two references to it ([section 9](#9-when-a-file-goes)).

**Choosing one.** A page draws the smallest variant at least as large as it
draws in device pixels, and where none is, the largest. `pick` in
`@lesomnus/payday/asset` is that choice, and does not trust the order:

```tsx
import { pick } from '@lesomnus/payday/asset'

const shown = pick(row.portrait, 96 * devicePixelRatio)     // a width, in device pixels
const cover = pick(row.banner, 1200 * devicePixelRatio, 300 * devicePixelRatio) // a frame to fill
const src = useAssetSrc(files, shown?.file)
```

At a `devicePixelRatio` of 2, the 96-pixel avatar asks for 192 and is shown
the 512; drawn at 1200 device pixels, it is shown the 1024, the largest there
is. `undefined` is an unset field, or one with no variants. A server
that answers with the picture -- a route that redirects to it -- has
`asset.Pick(v.GetVariants(), width, height)`, which chooses alike.

**What `original` gives away.** A row holds the URL of each of its files, and
a field is not answered to one caller and kept from another: whoever may read
the row may download the original, **with what the crop cut away**. A person who cut
someone out of a photo has not removed them from what the row serves. An app
that minds leaves `original` unset and keeps it elsewhere -- a row of its own
only the person's editors read -- and an editor that finds no original starts
from the largest variant, uncropped. So does a picture written before the app
kept originals.

**When a file goes.** As for every file: nothing removes the variants an edit
replaced, nor an original cleared. `pd.AssetErase` counts each place a file
is in the field ([section 9](#9-when-a-file-goes)), so an app that erases the
files of the edit before passes their digests and is answered which are still
held.

## 5. A write that does not pass the gate

The gate claims what a caller's request sets. A write that does not pass it --
the deployment's own, through `Ungated`, or one an app's layer behind the gate
makes, an [overlay](schema.md#an-rpc-of-your-own) RPC's or a stamped field's --
is stored as it was written, so it claims its file itself, with the tenant
**of the row**:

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
claim finds the digest among what the tenant's namespace holds, or that
tenant's own upload straight to a bucket, as above -- reading nothing of the
bytes, so a gigabyte costs what a byte does -- and answers with a `ref` of its
own writing. A digest the row's tenant holds nowhere -- another tenant's
among them -- is `FailedPrecondition` at `ref.digest`. A layer that means to
put another tenant's file on the row copies it first (`s.Assets.Copy`,
section 4), having decided the caller may.
`asset.At` puts the refusal under your field, `file.ref.digest`, where
`pderr.At` would leave the `FailedPrecondition` where it was. A row written
with an unclaimed `payday.Asset` keeps what the request said, a URL that
downloads nothing among it.

## 6. Who may: the two methods

An upload and a download are each a call of a method of no declared service:

| | |
| --- | --- |
| `asset.MethodUpload` | `/payday.AssetService/Upload` |
| `asset.MethodDownload` | `/payday.AssetService/Download` |

They are what a policy is asked about, as `gate.Call.Action`, what the limiter
counts and what the closed methods are asked of. With no policy, as `pd new`
writes the app, a caller who is authenticated may do both. A policy that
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
other, as does a delegation's `Covers` ([representing](representing.md)).

To what the chain admits the handler adds one thing: **a caller reaches the
files of its own tenant and of no other**, by download, upload and ask alike.
What an app may want instead is the next part. What the handler holds to under
any rule is the namespace: an upload lands in the one the path names, or is
signed for it, and an ask and a download look in it and in no other. The
request an interceptor is handed is a `payday.Asset` whose `ref.url` is the
path the request was sent to -- the tenant in it as it was written, `_` and
`@alias` among them, and for a download the digest, which is `ref.digest` as
well; an ask's carries its digest and size -- so an interceptor of the app's
own can decide by either. A digest the namespace does not hold is 404,
`not_found`, in the same words whichever tenant the path names and whether
another tenant holds it or nobody does, and so is an alias of no tenant.

### Which tenants' files a caller reaches

Its own tenant's, unless one option says otherwise where `cmd/serve.go` makes
the handler, in `Files` -- which the HTTP listener and the sandbox's bridge both
serve, so both hold it:

```go
return asset.NewHandler(ctx, s.Assets, chain,
	asset.WithAliases(tenantByAlias(s.Ungated)),
	asset.WithTenantRule(asset.InScope),
)
```

It is not an interceptor of the app's because an interceptor is handed the path
as it was sent: `_` is whoever's frame it is and `@acme` is a lookup, and the
handler makes both only inside the chain, as its last word. The rule is asked
then, with the call's context and the tenant the path names, for an upload of
the bytes, an ask and a download alike, and **before the store is asked
anything**: no namespace is asked whether it holds the digest, no `PUT` is
signed for an ask and no redirect for a download, for a call the rule refuses.

| rule | admits | refuses |
| --- | --- | --- |
| `asset.OwnTenant`, the default | the caller's frame's tenant: `_`, nothing, its identifier, its `@alias` | every other, whatever the caller may see; every tenant, to a caller of none |
| `asset.AnyTenant` | every caller the chain admits, one with no credential among them, to every tenant | nobody |
| `asset.InScope` | a tenant in the scope the gate worked out for the call (`Frame.Scope`), or every tenant if that is `frame.Everything` | every other; every tenant, to an account calling as itself, whose scope is nothing |
| `asset.TenantsBy(f)` | what the app's `f(ctx, tenant) (bool, error)` says yes to | what it says no to; its error is answered as it is |
| `asset.ByMethod(up, down)` | `up` for an upload and an ask, `down` for a download | |

A nil rule, in the option or in `ByMethod`, panics as the server is built: files
open to every tenant are `asset.AnyTenant`, written out.

**`InScope` is the wall's question.** The scope is what every generated read of
the same call would be narrowed by, so files follow rows: whoever may read a
tenant's rows reaches its files. It is the policy's `Where` asked with
`asset.MethodUpload` or `asset.MethodDownload` as the action, met with the
credential's grant -- so with no policy it is the caller's own tenant and the
same as `OwnTenant`, and a policy that answers by method may let files be
reached more or less widely than rows. A chain without `gate.Interceptor` leaves
whatever scope authentication put on the frame, which is nothing unless it said
otherwise: refused, not open.

**One for uploads and another for downloads** is the common shape for an app
whose operator, or a tenant shared with, may read another tenant's rows:

```go
asset.WithTenantRule(asset.ByMethod(asset.OwnTenant, asset.InScope))
```

**Files anybody may reach** are `asset.AnyTenant`: whoever the chain admits
downloads any tenant's file by the tenant and the digest, and puts bytes in any
namespace. Where that is meant, it is mostly of the download:

```go
asset.WithTenantRule(asset.ByMethod(asset.OwnTenant, asset.AnyTenant))
```

**A caller of no tenant** -- an account calling as itself, a configuration
principal -- has no tenant `OwnTenant` could compare with and is refused every
one. Where such a caller uploads or downloads at all, the app says so with a
rule of its own: `InScope` where its `Where` answers for it, or `TenantsBy`
with the app's own question, asked of the frame on `ctx`. A call with no frame
-- only a public method's is one -- is refused `unauthenticated` by `OwnTenant`
and `InScope`: there is nobody to compare. So an app whose
`asset.MethodDownload` is public, for pictures anybody may see, gives the
download `AnyTenant` as above.

**A refusal is a tenant that is not there**, not a 403. A refused download is
404 in the words of a digest the namespace does not hold; a refused upload or
ask is 404 in the words of an alias of no tenant. The same whether the other
tenant's namespace holds the digest or not -- the store was not asked -- and
whether there is such a tenant at all. That is what the wall says of a row of a
tenant the caller may not see, and what the gate says of an `Add` that names
one ([permissions](permissions.md#3-where-it-is-enforced-and-why-in-two-places)):
narrowing is not refusing. A rule of the app's returns `asset.ErrTenantRefused`
to be answered so; any other error it returns is answered as it is.

**What it does not cover, because it is decided elsewhere.** A claim -- of the
generated gate, an app's own write, an `embedded` file -- is for the tenant of
the row, which the wall and the gate already decided the caller may write;
no path names it, and the rule is not asked. `Store.Copy` is called by the
app's own code, which decides before it calls.

A credential whose grant lists the methods it is for -- a token with scopes, a
delegation -- lists these two as well, or an upload with it is refused 403
where it is authenticated, as any call its grant does not name is
(`frame.Grant.Allows`).

**What an upload costs the limiter** is what any call costs: one. The limiter
asks `pd.Cost` of the method and the request, as for a call, and the generated
`Cost` answers one for every method it does not know -- these two among them --
whatever the file's size; a gigabyte and a byte draw the same from the
caller's bucket. An ask is a call of `asset.MethodUpload` too, so an upload
that asks and is then sent to the server's own path is two. The request it is handed is the `payday.Asset` the chain sees,
which names the path and no size, since the cost is charged before a byte is read, so what an upload can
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

## 7. What the requests go through

The unary interceptors of the app's chain, the same instances the gRPC server
runs: one limiter, so an upload draws on the bucket a caller's RPCs draw on;
one access record, which has [no row of a file](#a-file-download-is-on-no-access-record);
the authentication, the gate, the closed methods. The
request is made to look as a call the HTTP transcoder hands over looks -- its
headers are the incoming metadata, its connection the peer -- and what an
interceptor sets with `grpc.SetHeader` reaches the response: a session cookie
cleared on the way to a 401 is cleared in the browser.

The chain admits, and then the rule of
[section 6](#which-tenants-files-a-caller-reaches). The bytes are moved once
both have answered, without the deadline it was given: `server.timeout` is a call's, and
a file larger than one call's worth of time is not cut by it. The transfer
ends when the request does.

Not run: the stream interceptors, which no request here is, and the server's
stats handlers -- no trace and no line of the call log is made of an upload or
a download. A panic while the bytes move is logged as a call's is and answered
`Internal`, or cuts the response where some of it had left. See
[the interceptors](server.md#4-the-interceptors).

### A file download is on no access record

[The access record](../runtime.md#the-access-record-111) says whose personal
data a call carried, and the file methods carry a digest: nothing in one says
whose the bytes are, so no row is written of an upload or a download, and
neither may be named in `s.Downloads`. One that is panics as the server is
built.

Where a file is somebody's data and each time it leaves has to be recorded, hand
it out by a method of your own: one that reads the row the file is on, says
`access.Saw(ctx, access.Subject{Id: key, Tenant: tenant})`, and answers with the
bytes -- in its answer, or by a route of yours that is served as that method
([`webcall`](server.md#a-route-of-your-own-as-a-call)). Name that method in
`s.Downloads`, and it is asked for a reason and its row is written before the
answer leaves. A method that answers only the file's URL records that the URL was
handed out, and not what was fetched by it.

The file's own URL still answers whoever may reach it. Refuse
`asset.MethodDownload` in your `gate.Policy` where it must not be a way round,
which refuses it for every file: a policy is told the method and not the digest.

## 8. The limits, which are decisions

- **Who can read a file is any caller of the tenant whose namespace holds it who
  knows its digest** -- its URL, `/files/<tenant>/<digest>`, which every row
  that refers to it holds -- and may call `asset.MethodDownload`; and callers of
  other tenants where the app's rule admits them
  ([section 6](#which-tenants-files-a-caller-reaches)). A digest
  alone is nothing: a file is not found in a namespace it was not sent to,
  whoever else holds the same bytes. What is
  accepted with it: somebody of the tenant who could read the row once and has
  lost the right, and kept the URL, can still download the file unless the app's
  policy says otherwise; and so can anybody of the tenant the URL was passed to.
  A file fits this when whoever has seen it may go on seeing it -- a portrait, a
  logo. **An app that needs access decided file by file builds
  it itself**: a route of its own that reads the row through the chain as the
  row's `Get`, and serves the file the row holds
  ([a route of your own, as a call](server.md#a-route-of-your-own-as-a-call)).
- **A file is always served as `application/octet-stream`**, as an attachment,
  with `X-Content-Type-Options: nosniff`, `Content-Security-Policy: default-src
  'none'; sandbox` and `Cache-Control: private, no-cache`. The type the client
  wrote is kept on the row and not served, and nothing a request said or a row
  holds becomes a header: a file served as the type its uploader chose is an
  HTML page on the app's origin, running in whoever opens it. An image element
  decodes a picture by its bytes and shows PNG, JPEG and WebP served so; but
  for a download, nothing else in a page makes use of the response. An SVG is
  not shown. Section 10 has both ways to show a picture.
- **A download sent to the bucket** (S3, `307` or the URL an ask is answered
  with) is answered by the bucket, with the bucket's headers: the ones above
  are the handler's, for a file it serves itself. The signed URL is a bearer's
  until it expires.
- **Straight to the bucket only on S3**, and one `PUT` a file: at most 5 GiB,
  the limit of one, and never multipart, since a multipart object's checksum
  is not of its bytes. A larger file is refused at the ask, 413, whatever
  `max_upload_size` says. The bucket has to be reachable by the clients, and its
  CORS opened for a page (section 2). A URL signed for an upload sends those
  bytes and no others, for that tenant, by whoever holds it, until it expires.
- **A file uploaded straight to the bucket is the tenant's upload, in no
  namespace,** until a row of that tenant claims it: it downloads once a row
  refers to it, and is the reclaim's after its grace if none does. A row of
  another tenant does not take it, whatever it knows of the digest.
- **Bytes another tenant holds are sent again.** The store keeps one copy of
  each file for every tenant, but a tenant is not told another has it: an
  upload for a tenant that does not hold a file sends the bytes, on every
  store, and the bucket or the server keeps them once.
- **A file nothing refers to stays.** An upload never written on a row, and a
  file whose rows let go of it, are kept; see [section 9](#9-when-a-file-goes).
- **One limit for every upload.** `max_upload_size` is the deployment's; there
  is no per-tenant quota, and no resumable upload. With `assets.database` it is
  the tables' limit too, so a file of a database is at most that, a chunk a
  statement.
- **No fetching.** The server never downloads a file from a URL a client names.
- **No URL in the sandbox.** A page that is the whole server has no listener:
  its client reaches the handler over the sandbox's own connection, and a
  row's `url` there names nothing a browser opens -- no link, no `<img src>`,
  both of which work against a server for a download the chain admits without
  a header (section 10). A file under the sandbox
  is in the page's store: gone at a reload in a sandbox of a tab's own, kept
  with the rows in one the tabs share, and gone with them on a reset.

## 9. When a file goes

When it is erased, and not before. payday does not remove a file nothing
refers to: an upload never written on a row, a file a row let go of -- erased
hard, the field changed or cleared -- and one claimed for a write that then
failed all stay where they are, and download by their digest. No loop compares
the rows with the store, and nothing is erased on the write path: rows of a
tenant share a file, so no single row's letting go is the file's end.

**Reclaiming room** is the operator's, with the store's own tools: flob's
`Reclaim` gives back the bytes no namespace holds any more on a directory store,
in the database (`assets.database`) and in a bucket, and a bucket has its
lifecycle rules. A file uploaded straight to a bucket is kept under `up/`,
for its tenant and in no namespace, until a row of that tenant claims it, so a
reclaim removes it once it is older than the reclaim's grace; a claim after
that is refused, and the client uploads it again. What a reclaim does not take is a file a namespace holds: one uploaded
through the server, which lands in the namespace its path names, and one a row
claimed and then let go of both stay in that namespace, whatever their age,
until the app erases them (below).
Neither knows which files rows refer to; a rule that expires what a row still
refers to leaves the row's file downloading nothing.

**Erasing now.** Forgetting a person is the app's. Erase or empty the rows that
held their files, commit, and then erase the files:

```go
erased, kept, err := pd.AssetErase(ctx, client, s.Assets, tenant, digests)
```

It reads what the rows refer to (`pd.AssetRefs`: every `payday.Asset` column,
and every file inside a column that holds them, the gate's and a `stamped` one
an app's layer writes, a row erased softly among them -- one file in two places
of a document, or on two rows, is referred to by each), passes over a digest a row of the tenant still refers to --
answered in `kept` -- and takes the rest out of the tenant's namespace at
once. A digest you keep somewhere the schema's columns do not say -- a column
of your own -- is not read: ask your own rows, and call `s.Assets.Erase(ctx,
tenant, digests...)`, which asks no row. Not inside the transaction: a
rollback brings rows back, and no file. A tenant that leaves is
`s.Assets.Empty(ctx, tenant)`, everything its namespace holds and every upload
of its own no row claimed, beside the trail's `PurgeTenant`.

An erased file cannot be downloaded from the namespace from the moment the call
returns, nor claimed for the tenant, though another tenant holds the same bytes
and though the same bytes were sent straight to the bucket again: that upload is
erased with it. Its bytes go at once on a memory store, as a rule with the erase
on a directory store, and otherwise at the store's reclaim.

**A URL signed earlier works until it expires.** Erasing asks the bucket to take
none back: a download URL serves the bytes for the rest of its `redirect_ttl`,
as long as the bucket has them, and an upload URL takes the same bytes again for
the rest of its `upload_ttl`, after which a row of the tenant can claim them. To
be sure of a file forgotten, let both pass, erase again, and reclaim.

## 10. From a page

`@lesomnus/payday/asset` is the page's half (payday#415), in
`@lesomnus/payday` 0.1.8: an `AssetClient` that uploads and downloads, and
`embed` for a file written inside the call. The ask, the upload straight to a
bucket and the download from one are in 0.1.11, and so is the sandbox's
`box.assets` (below). The page `pd new` writes makes one where it makes its transport, from the same address and the same credential
-- a transport says neither back, so the client is handed them again -- and
hands it to `Page` as a prop beside `who`. A page made before that adds the
same lines; here they are.

In `main.tsx`, which holds a token, the client gets the header the transport's
interceptor sets:

```ts
import { AssetClient, embed } from '@lesomnus/payday/asset'

const transport = createConnectTransport({ baseUrl: ADDR, ... })
const files = new AssetClient({ baseUrl: ADDR, headers: { authorization: `Plain ${who}` }, blobSrc: true })
```

`blobSrc` (from 0.1.12) says the page is admitted by a
header no `<img>` carries, so `src` shows a file by its bytes (below).

In `session.tsx`, signed in by a cookie, it gets the transport's `fetch` --
the one that includes the cookie -- **and the store's identity**, which is the
part that is easy to leave out (below):

```ts
import { IDENTITY_HEADER } from '@lesomnus/payday/query'

const transport = createConnectTransport({ baseUrl: ADDR, fetch: send, ... })
const app = await open(transport, identity)
const files = new AssetClient({ baseUrl: ADDR, fetch: send, headers: { [IDENTITY_HEADER]: identity } })
```

and each hands it to whatever draws a file: `<Page who={who} files={files} ... />`.

`baseUrl` is `server.http` -- the address a page's Connect transport is given,
which serves the calls and the files both -- and a file's path is appended to
it as a method's is, so an app behind a proxy at a prefix is one address for
both. `fetch` is the platform's when none is given. `headers` is a record or a
function asked on every request to the server; `path` is `assets.path` when it
is not `/files/`. `directFetch` is what a request to the bucket is sent with:
the platform's `fetch` unless given, and not the page's `fetch` -- the one a
page has add its credential -- unless the platform has none, with
`credentials: 'omit'` and only the headers the server said.

**Up, and onto a row.**

```ts
const manual = await files.upload(input.files[0], { signal })   // the digest, the File's name and type
await robots.patch({ ref, manual })                                 // the gate claims it for the row's tenant
```

`upload` hashes the file in the page -- SHA-256, read 4 MiB at a time, so a
large file is not held twice -- asks the server, and sends the bytes where it
is told: nowhere, for a file the tenant's namespace holds; straight to the
bucket, signed for that tenant; or to the server. The answer is the same `Asset` whichever way they went: the digest
and size, and a `name` and `mediaType` that are the `File`'s, or what `upload`
is told, since the server's answer has neither. `tenant` names the namespace
for a caller of no tenant, or for a row of a tenant other than the caller's:
a row takes only a file uploaded for its own tenant, and the server takes one
for another tenant only where the app's rule admits it (section 6). A small file
goes inside the call instead, with no second request: `manual: await embed(file)`.

**Shown, by its URL.** Against a server, a row's URL is the `src` of an
`<img>` as it is:

```tsx
<img src={files.url(row.portrait)} />           // the row's ref.url, on the server's address
<img src={`${ADDR}/profile/${alias}`} />        // a route of the app's that redirects to it
```

The second is a route of the app's own -- served through the chain, as
[a route of your own, as a call](server.md#a-route-of-your-own-as-a-call)
says -- that answers `302` to the current picture's URL, so the address of a
person's picture stays when the picture changes. On a store that signs URLs
the `<img>` follows the server's `307` on to the bucket. An image element needs
no CORS, from the server on another origin or from the bucket: the page never
reads the bytes. An `embedded` asset has no URL; `files.url` is for a `ref`.

What it needs is **a download admitted without a header.** An `<img>` sends
the cookies the browser holds for the server, and nothing a page adds -- no
`Authorization`, no `payday-identity`. So it serves:

- a page signed in by a session cookie (`session.tsx`), on the server's own
  site -- the cookie is `SameSite=Lax`, and is not sent on an image request
  from another site. The download is admitted as the session the browser
  holds, whoever signed in last; the row's URL names the tenant and the
  digest, which is all a download asks of a caller of that tenant (section 8),
  so that is all a picture needs. A picture on a row of another tenant the
  caller may read is shown where the app's rule is `asset.InScope`
  ([section 6](#which-tenants-files-a-caller-reaches)).
- any page, where the server's public set (`s.Public`, the methods served to
  a caller with no credential) names `asset.MethodDownload` and the app's
  rule admits any tenant's download (`asset.AnyTenant`, section 6): pictures
  anybody may see.

A page holding a token (`main.tsx`) has it on no image request, and the
download is refused `unauthenticated`.

PNG, JPEG and WebP render this way in Chromium 160 and Firefox 162 -- from the
handler's own response, straight, from another origin, and through a `302`
and a `307` to another origin. An SVG does not: both answer the element with
`error`, so a page does not show an SVG by its URL. A browser takes an SVG for
an image only when it is served as `image/svg+xml`, and every file here is
`application/octet-stream` (section 8).

**Shown, by its bytes.** Under the sandbox no URL reaches the server in the
page (below), and a page holding a token has nothing to put on an image
request. A page that must run under both, or that holds a token, reads the
bytes and makes a `blob:` URL of them. `download` answers them as a `Blob` of the
row's `media_type` -- the server sends every file as
`application/octet-stream`, section 8 says why:

```tsx
const blob = await files.download(row.portrait)
const src = URL.createObjectURL(blob)        // <img src={src}>, and URL.revokeObjectURL(src) when it goes
```

A `blob:` URL names the `Blob` and does not copy the bytes into a string, so
it serves a file of any size; it holds the bytes until it is revoked, or until
the page is unloaded. A `data:` URL would put them in the DOM as base64, a
third larger. A page that sets a CSP allows it in `img-src` (`img-src 'self'
blob:`). A `blob:` URL says nothing of which file it is, so a page being
debugged gives the element the digest -- `data-asset={digest}`, or a `title`.

`download` asks where the file is, and fetches it from the bucket by
`directFetch` where the server answers with a URL; from the server otherwise.
An `embedded` asset is answered from its own bytes, without a request.

**Shown, by one call under both.** From 0.1.12, `src`
makes the choice between the two above, so a page's code is the same against
a server and under the sandbox:

```tsx
const shown = await files.src(row.portrait, { signal })
<img src={shown.url} data-asset={shown.digest} />
shown.revoke()                                // when the element goes

const src = useAssetSrc(files, row.portrait)  // @lesomnus/payday/react: undefined until it is made
```

Against a server it is `files.url` -- shown by its URL, and nothing fetched.
Under the sandbox -- the client given `box.assets`, which says the server is
in the page (`inPage`) -- it downloads the bytes and answers a `blob:` URL of
them, as shown by its bytes. A page whose download is admitted only by a
header says so once, where it makes its client: `blobSrc: true`, which the
`main.tsx` `pd new` writes, and `src` answers a `blob:` URL against a server
too. A call's `{ blob: true }` or `{ blob: false }` decides for that call, on
any client but the sandbox's, where a `blob:` URL is the only one there is.
An `embedded` asset is a `blob:` URL of its own bytes, without a request.

Each call answers a URL of its own, and the caller revokes each one it was
answered when the element showing it goes; `revoke()` of the server's URL does
nothing, so a page revokes whatever it got, and twice is harmless. The hook
does it for a component: when it unmounts, when the asset changes -- a
download still on its way is stopped, and a URL made for an asset since
replaced is revoked and never shown -- and under StrictMode's second run. A
download that fails leaves the hook's URL undefined; a page that says why
calls `files.src` itself. `signal` stops the download as it stops
`download`'s, and no URL is made.

A `blob:` URL is of the page's origin, so its bytes opened in a frame or a
tab of their own are a document of the app's -- typed `text/html` or
`image/svg+xml`, an uploader's page running as the app. So `src` types the
blob by the row's `media_type` only for a raster image -- `image/png`,
`image/jpeg`, `image/gif`, `image/webp`, `image/avif` -- and
`application/octet-stream` otherwise, which a browser downloads rather than
opens. An `<img>`, `<video>` or `<audio>` reads the bytes for what they are
whatever the type, so this costs a page nothing it shows; audio, video and PDF
are left off the list because a tab opening one runs a player or a viewer.
`download` answers the row's own type, for a page that knows what it does
with it. `shown.digest` is the digest the debugging tip above puts in
`data-asset`.

**Refused.** Every failure is a `ConnectError`, read as a call's is: the code the
server refused with, its message and its details, so `@lesomnus/payday/pderr`
reads the field violations as it does a call's. An upload over the limit is
`resource_exhausted`, no credential `unauthenticated`, a file that is not there
`not_found`; an answer that is not the server's -- a
proxy's page -- is the code its HTTP status means (a proxy's 413 too is
`resource_exhausted`); a network that is not there is `unavailable`, and an
upload stopped by its `signal` is `canceled`. A URL a row holds that is not a
path on the server is refused rather than followed, so the page's credential
goes to its own server and nowhere else.

**The identity header.** A session cookie is the browser's, so it is whoever
signed in last, in any tab, and the query layer says on each call which store
the call is for (`payday-identity`); `auth/authsession` serves a call only to
the session that store is of. The transport does not say it -- the query
layer does -- so a file client made from the transport's address and `fetch`
alone does not either. Given the same header, as above, an upload or a
download made for one person's store under the next person's cookie is
refused `unauthenticated` as the call would be. Left out, the upload goes
into the next person's tenant, and the write the page then sends as the first
person finds nothing there. A credential that is not a session reads nothing
of it, which is why a page holding a token need not send it.

**Under the sandbox** there is no HTTP to upload to (section 2), and the
sandbox answers what reaches its server instead (from 0.1.11): `box.assets`, an address and
a `fetch`, which the page gives its client in place of the server's -- where
it chooses `box.transport` in place of a Connect transport:

```ts
const box = await start({ server })
const files = new AssetClient({ ...box.assets, headers: { authorization: `Plain ${who}` } })
```

Everything else is the page's code as against a server: `upload` hashes,
asks and sends the bytes; a row claims what it answered; `download` reads it
back. Each request is carried on the sandbox's connection to the handler the
server serves over HTTP, and admitted by the page's chain as
`/payday.AssetService/Upload` or `/Download`; in `shared` a follower's goes
through the tab running the server, as its calls do, as the caller its own
headers say. The bytes move a chunk of 64 KiB at a time under the
connection's flow control, so what is in flight of a file is 2 MiB however
large it is; a download is then one `Blob` of the chunks, as `res.blob()`
over HTTP is. A transfer in flight when the sandbox is disconnected --
`reachable = false`, the tab running it closed, a `reset()` -- ends
`unavailable`, as a call does, and is not sent again.

The server's half is two lines `pd sandbox init` writes into `wasm/main.go`
(`files.RegisterBridge(srv)`, and `asset.SkipBridge` around the stream
interceptors). A server without them refuses the client `unimplemented`,
saying so. A client made with no `baseUrl` at all -- `new AssetClient()` -- reaches nothing, and
refuses `upload` and the `download` of a `ref` with a sentence that says to
give it `box.assets`, rather than failing a `fetch` at a relative URL.
`AssetClient.url` under the sandbox is `payday-sandbox:/files/...`, which no
browser opens; show a file by a `blob:` URL, as above.

## 11. From Go

`asset/assetclient` is the same for Go: a command line, a service calling
another, a test.

```go
files, err := assetclient.New(httpAddr, assetclient.WithAuth(auth.BearerProvider(key)))

a, err := files.Upload(ctx, f, assetclient.Name("manual.pdf"), assetclient.MediaType("application/pdf"))
// write the row with `a`, by a call like any other
r, err := files.Download(ctx, row.GetManual())      // io.ReadCloser; an embedded asset is its own bytes
u, err := files.URL(row.GetManual())
```

`httpAddr` is the server's HTTP address and not its gRPC one. The credential
is an `auth.Provider`, the one the calls are made with: what it puts in the
outgoing metadata is sent as headers, as the handler reads a call's. A reader
that can be read again -- bytes, a string, a regular file, any `io.Seeker` --
is hashed, asked about and sent where the server says, as from a page; any
other is sent to the server as it is read. What goes to the server is sent
with a `Content-Length` where the reader can tell it, which a server refuses
413 before reading any of it; any other is sent chunked. A request to the
bucket is made anew, carrying only the headers the server said; it is sent
with the same `http.Client`, so a transport of your own that adds a credential
to every request adds it there too. `assetclient.Tenant(id)` names the
namespace, as above. `WithHTTPClient` and `WithPath` are the transport and
`assets.path`.

A refusal is a gRPC status: `status.Code(err)` is the server's code and
`pderr.Violations(err)` its violations, and a failure that got no answer is
`Unavailable`, or the context's code. The package carries nothing of the
server -- neither `asset` nor flob -- and a test holds it to that.

## 12. From the command line

Where a `payday.Asset` is expected in a command's request, `"@path"` is that
file ([commands](commands.md#a-file-where-a-paydayasset-is-expected)):

```sh
app robot patch @acme/arm-01 '{"manual": "@./manual.pdf"}'
```

`name` is the file's base name and `media_type` what its extension says, or
nothing for an extension the table does not know. A file that cannot be read is
an error before anything is uploaded or called. With a file client handed to
`pdcmd` it is uploaded first and written as the `ref` the upload answered;
with none, its bytes go inside the call, `embedded`, and one over the server's
`max_embedded_size` is refused by the server -- the message says to configure
the server's HTTP address. `--in protojson` reads no `"@path"`.

A file goes to the namespace of the caller's own tenant, as an upload that
names none does (section 3), and a row takes only a file uploaded for its own
tenant. A caller who writes a row of another tenant, or who is of none, names
the row's tenant by identifier with `--files-for`; without it the write is
refused at `<field>.ref.digest` and the command says the flag. The server has to
admit the caller to that tenant's files, which its default does not
([section 6](#which-tenants-files-a-caller-reaches)): `asset.InScope` does for a
caller who may read the tenant's rows, and the app's own rule for an account of
no tenant.

```sh
app robot add --files-for 01a0011c-5078-8018-ad01-940b1f868ded @other/arm-01 '{"manual": "@./manual.pdf"}'
```

The app hands the client over in `pdcmd.Options.Files`, asked for when a
command has a file to send, as the connection is asked for when a command runs
-- the HTTP address is in the configuration, read after the tree is built:

```go
// files is the file server of the deployment this command line reaches, off
// this app's own configuration -- `Remote` is a block of its own, beside the
// address its Connector dials -- once that has been read.
type files struct{ c *Config }

func (f files) Files(ctx context.Context) (*assetclient.Client, error) {
	if f.c.Remote.Http == "" {
		return nil, nil // small files go inside the call
	}
	return assetclient.New(f.c.Remote.Http, assetclient.WithAuth(auth.BearerProvider(f.c.Remote.Token)))
}

t, err := pdcmd.New(to, pdcmd.Options{Files: files{c}})
```

`pd new`'s command line mounts no entity commands, so it has no such block to
read; an app that mounts them writes one with its Connector.

## 13. What not to do instead

Each of these has been written by an app, and each is the reason this page
exists.

- **A `bytes` field on an entity.** The row is then the file: every read of it
  carries the bytes whole, a list carries every one of them, the trail records
  them on every write, and the call that writes it has the limits of section 1.
  A `payday.Asset` field keeps a digest on the row and the bytes in the store.
- **An RPC that streams a file in chunks.** It is an upload protocol of the
  app's own -- reassembly, a limit, a deadline, a resume, a digest -- over a
  transport a browser speaks only through a transcoder that holds each message
  whole; the HTTP upload is all of that, already, through the same chain.
- **An upload route of the app's own,** on the mux beside the files. It is a
  second door, which the chain's limiter, access record and policy are not on
  unless they are wired again by hand, and which the gate's claim does not
  know: a row written with what it stored keeps a file no claim found. A
  route of the app's own that has to exist -- a download that asks the row,
  a picture served as an image -- is served through the chain as a call
  ([a route of your own, as a call](server.md#a-route-of-your-own-as-a-call)),
  and is the same door.
- **The URL into `<img src>` on a page holding a token.** The browser sends
  that request with its cookies and no header, so the token is not on it and
  the download is refused. Download the file with the client and show a `blob:`
  URL of the bytes, or let a cookie or the public set admit the download
  (section 10).

## 14. What is not here yet

A file on an entity whose tenant can change is refused by `pd gen` until a
claim of it is written. A write of one file inside a field that holds several
-- replacing a variant and leaving the rest -- is refused: the field is set
whole ([section 4](#a-file-inside-a-field)). Which row a downloaded file
belongs to is not asked: a download names a tenant and a digest, and there is
no index from a digest to the rows that hold it, so a file inside a field is
downloaded by whoever may read the row, as one that is the field is.

"At any depth" is of the schema's types. A `payday.Asset` carried where the
descriptor says no `payday.Asset` is -- packed in a `google.protobuf.Any`,
inside a `google.protobuf.Struct` or `Value`, or marshalled into `bytes` --
is not a file field: `pd gen` cannot see it, the gate does not claim it,
`pd.AssetErase` does not count it, and its digest and URL are whatever its
writer put there. Declare a file as a `payday.Asset` the schema names.

The page `pd new` writes makes a file client and draws no file with it: its
`Thing` has no `payday.Asset` field until the app declares one. An upload is
not resumed and reports no progress, and a file's URL opens nothing under the
sandbox (section 10).

## Where to go next

| | |
| --- | --- |
| [`asset`](../../asset) | the store, the claim, the erasures and the handler, and what each refuses |
| [`asset/assetclient`](../../asset/assetclient) | the Go client |
| [client.md](client.md#9-files) | the page's file client beside its transport |
| [commands.md](commands.md#a-file-where-a-paydayasset-is-expected) | `"@path"` on the command line |
| [server.md](server.md) | the chain, the second listener |
| [errors.md](errors.md) | a refusal's field path, which `asset.At` builds |
