# Files

A row that refers to a file keeps the file's **digest**, and the bytes go
over HTTP: a client uploads the file, writes the row with the digest the upload
answered, and downloads it again by the URL the row then holds
(payday#410, #411). payday keeps the bytes, a namespace per tenant, and serves
the two requests through the same interceptors every call goes through. A
field of an entity that is a `payday.Asset` is claimed by the generated gate as
a write sets it (payday#413).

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

Only `dir` -- or `database`, below -- has to be written; the rest are the
defaults. `cmd.Build` opens the
store, `s.Assets`, hands it to the gate (`pd.GateBuild(pd.GateAssets(assets))`),
and puts the files' pass on the spin list as `payday.asset`
(`pd.AssetSweeping`, [section 9](#9-when-a-file-goes)), which runs in one
process of the deployment under the lease. A schema with a `payday.Asset` field does not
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
`<app> init` runs and `serve` runs with `db.migrate: true`. A serving process
that may not create a table has them made by whatever migrates its database,
as the app's own are. `dir` and `database` together are refused as the server
starts.

A `serve` without `db.migrate` asks for them as it starts, after it has
checked the app's own tables, and makes nothing: where one is missing, or of a
layout this build does not know, it does not start, and says which tables and
what makes them --

```
assets: the files' tables are not this build's (sql tables not initialized: tables flob_blob, flob_chunk, flob_ref, flob_meta are missing; Init makes them); the app's own migration makes them: `init`, or `serve` with `db.migrate: true`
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
  reclaim has run; the copies in backups are the operator's.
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
tab's own. A sandbox the tabs share keeps its database, and keeps its files in
it, `database: true`, so that a row and its bytes are reset together. There is no
`memory` to write in the file: a deployment that wrote it by mistake would find
out at the first restart.

The sandbox -- the server inside a page -- has no listener, so nothing is
uploaded to it: a file there is written `embedded`, inside the call, and the
gate claims it into the page's store as the server's would. The row then
answers a `ref` whose `url` nothing in a page serves, so **the bytes cannot be
read back under the sandbox**.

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
[section 8](#8-the-limits-which-are-decisions).

A refusal of either is the JSON a transcoded call's is, `{"code": ..., "message":
...}`, at the status that code is answered with, so a page reads both alike. An
upload larger than the limit is 413 and `resource_exhausted` -- not 429, the
rate limit's, which a client answers by waiting and sending the same request
again -- and a body that is not `application/octet-stream` is 415. A page on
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

A refusal is at the field: a digest uploaded for another tenant, or never, or
swept, is `FailedPrecondition` at `file.ref.digest`, and in an `AddMany` at
`items[1].file.ref.digest`. An `Apply` is claimed where the document writes the
field once, in an entry of its own; a document that writes it twice, or with
other columns in one entry, is refused `Unimplemented`, since the document is
what the trail records and the other writes would stay in it unclaimed.

A file field may be `personal`, which keeps its value off the trail as any
personal field's is, and `stamped`, which a request does not set and the
gate does not claim (section 5). An immutable one is claimed by the `Add`
alone, which is the one write that sets it.

`pd gen` refuses a file field the gate could not claim safely
([schema](schema.md#8-what-generation-refuses)): in a list or a map, inside
another message, `secret`, on an entity behind no wall or one that names its
tenant by a column, or on one whose path to the tenant has a step that may be
empty or repointed -- a row moved to another tenant would keep a file the new
one never held.

**A write that fails after the claim** -- refused behind the gate, or by the
database -- leaves the file claimed for the tenant with no row referring to it.
The files' pass takes it away a hold after the claim, as it takes any file no
row refers to ([section 9](#9-when-a-file-goes)); until then the same digest
written again is answered from it.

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
claim finds the digest among what the tenant holds, or links it from the
tenant's uploads -- reading and copying nothing, so a gigabyte costs what a
byte does -- and answers with a `ref` of its own writing. A digest uploaded for
another tenant, or never, or swept, is `FailedPrecondition` at `ref.digest`.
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

## 7. What the requests go through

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

## 8. The limits, which are decisions

- **Who can read a file is whoever sees its tenant and knows its digest.** A
  digest is learnt by reading a row that has it, so the row's wall is the first
  gate. What is accepted with it: somebody who could read the row once and has
  lost the right, and kept the digest, can still download the file while it
  is the tenant's. A download that asks the row again is for the app that
  needs it: a route of its own that reads the row through the chain as the
  row's `Get`, and serves the file the row holds
  ([a route of your own, as a call](server.md#a-route-of-your-own-as-a-call)).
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
  time they were uploaded, then until the pass after that, and then on a
  directory store and in the database until the store's reclaim lets the bytes
  go, whose grace is the hold again. A file a row refers to is not touched by any of it; one no
  row refers to goes as [section 9](#9-when-a-file-goes) says.
- **One limit for every upload.** `max_upload_size` is the deployment's; there
  is no per-tenant quota, and no resumable upload. With `assets.database` it is
  the tables' limit too, so a file of a database is at most that, a chunk a
  statement.
- **No fetching.** The server never downloads a file from a URL a client names.
- **No download in the sandbox.** A page that is the whole server has no
  listener: a file written there `embedded` is claimed and kept in the page's
  memory, and its row's `url` is served by nothing, so the bytes cannot be read
  back.

## 9. When a file goes

A file is the tenant's while a row refers to it, and a loop takes away what no
row does (payday#416): `pd.AssetSweeping`, which `serve.go` puts on the spin
list. Each pass reads what the rows refer to, moves out what a tenant holds and
nothing refers to, puts back what a row refers to and was moved, and sweeps the
inboxes. Nothing is erased on the write path: rows of a tenant share a file, so
no single row's letting go is the file's end.

**What holds a file** is a `payday.Asset` field of a row that exists:

- **Any such field**, the gate's and a `stamped` one an app's layer writes.
- **A row erased softly** -- stamped, and kept -- still refers to its file, so
  the file stays: the stamp is an erasure that can be undone. A row erased
  hard holds nothing ([schema](schema.md#erasure--required-one-way-or-the-other)).
- **Nothing else.** The history of a row (`past`) and the trail say which file
  a row had; neither holds it, so a file replaced goes, and what the history
  says it was is a digest nobody can download. A digest copied into a column of
  your own -- a `string`, a message of yours -- holds nothing **unless you say
  it**: the pass cannot read it, and takes the file for one nothing refers to.

```go
s.Spin = append(s.Spin, pd.AssetSweeping(client, s.Assets, c.Assets.Every,
	pd.AssetsReferredBy(func(ctx context.Context) iter.Seq2[asset.Ref, error] {
		return reportDigests(ctx, client) // a tenant and a digest each
	})))
```

A sequence that fails is a pass that moves nothing. A schema with no
`payday.Asset` field compares nothing at all, and only sweeps the uploads,
unless an app says what it refers to this way.

**The timetable**, with `hold` (a day by default) and `every` (an hour), for a
file whose last row let go of it -- erased hard, the field changed or cleared,
or the write that claimed it refused:

| | when |
| --- | --- |
| it stops being downloaded, and a write naming it is claimed from the inbox | at the first pass once it was **last claimed** more than `hold` ago: within `every` of the row letting go of a file claimed long ago, and at most `hold` + `every` after the claim of one claimed a moment before |
| a row that refers to it again is downloaded again | at the next pass, for as long as it waits in the inbox |
| it is in neither namespace | at the first pass `hold` after it was moved: up to `hold` + `every` |
| its bytes are gone | at once on a memory store; as a rule with the erase on a directory store; in the database (`assets.database`), at the reclaim and never at the erase; on any store, at the latest by the reclaim of a pass a further `hold` on |

So the bytes of a file nothing refers to can stay up to three holds and three
passes after the last row let go of it. The hold counts from the **last
claim**, and every claim takes the file again: a write about to refer to a file
the tenant has held for a year has just claimed it, so a pass does not take it
from under the write before the write commits.

**Erasing now.** Forgetting a person cannot wait three days. Erase or empty the
rows that held their files, commit, and then erase the files:

```go
erased, kept, err := pd.AssetErase(ctx, client, s.Assets, tenant, digests)
```

It passes over a digest a row still refers to -- answered in `kept` -- and
takes the rest out of the tenant's namespace and inbox at once; a digest you
keep elsewhere is told to it as to the pass, `pd.AssetsReferredBy`. Not inside
the transaction: a rollback brings rows back, and no file. A tenant that leaves
is `s.Assets.Empty(ctx, tenant)`, everything it holds, beside the trail's
`PurgeTenant`. An erased file cannot be downloaded or claimed from the moment
the call returns; its bytes go as the last row of the table says. An app that
calls neither loses nothing by it: the pass takes the files once the rows are
gone.

**What has to stay true** for the pass to take nothing a row refers to:

- **Two builds must not run side by side for longer than `hold`.** While a
  deploy rolls, the build before may run the pass, knowing nothing of a
  `payday.Asset` field the new one added: it moves those files out, and the new
  build's pass puts them back -- within the hold. Past it they are erased, and
  each is said at WARN as held nowhere.
- **A write must not take longer than `hold`** from its claim to its commit.
- **Restoring only the database to an earlier time does not bring back the
  files cleaned since.** A row restored that refers to a file moved within the
  last hold is healed by the next pass; one whose file was erased refers to
  nothing, and the pass says so. Restore the files from the same moment, or
  stop the pass until they are: the loop off the list, or `spin.lease: none`
  in every process, which stops the other loops too. With the files in the
  database (`assets.database`), restoring the database restores the files with
  it, from the same moment.

A file the pass links back, and one it finds in neither namespace, is said in
the log at WARN by tenant and digest: either was a file somebody could not
download.

## 10. From a page

`@lesomnus/payday/asset` is the page's half (payday#415), in
`@lesomnus/payday` 0.1.8: an `AssetClient` that uploads and downloads, and
`embed` for a file written inside the call. The page `pd new` writes makes one
where it makes its transport, from the same address and the same credential
-- a transport says neither back, so the client is handed them again -- and
hands it to `Page` as a prop beside `who`. A page made before that adds the
same lines; here they are.

In `main.tsx`, which holds a token, the client gets the header the transport's
interceptor sets:

```ts
import { AssetClient, embed } from '@lesomnus/payday/asset'

const transport = createConnectTransport({ baseUrl: ADDR, ... })
const files = new AssetClient({ baseUrl: ADDR, headers: { authorization: `Plain ${who}` } })
```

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
function asked on every request; `path` is `assets.path` when it is not
`/assets/`.

**Up, and onto a row.**

```ts
const manual = await files.upload(input.files[0], { signal })   // the digest, the File's name and type
await robots.patch({ ref, manual })                                 // the gate claims it for the row's tenant
```

The answer's digest and size are the server's; its `name` and `mediaType` are
the `File`'s, or what `upload` is told, since an upload sends only bytes and
the server's answer has neither. Nothing is hashed in the page. `tenant` names
the inbox for a caller who sees more than its own tenant, or is of none -- the
tenant of the row that will refer to the file. A small file goes inside the
call instead, with no second request: `manual: await embed(file)`.

**Shown.** `download` answers the bytes as a `Blob` of the row's `media_type`
-- the server sends every file as `application/octet-stream`, section 8 says
why -- and a page shows it by a `blob:` URL:

```tsx
const blob = await files.download(row.manual)
const src = URL.createObjectURL(blob)        // <img src={src}>, and URL.revokeObjectURL(src) when it goes
```

An `embedded` asset is answered from its own bytes, without a request.
`files.url(asset)` is the absolute URL, for a link a person follows with a
cookie their browser sends on its own -- never for an `<img src>`.

**Refused.** Every failure is a `ConnectError`, read as a call's is: the code the
server refused with, its message and its details, so `@lesomnus/payday/pderr`
reads the field violations as it does a call's. An upload over the limit is
`resource_exhausted`, no credential `unauthenticated`, a tenant out of sight or
a file that is not there `not_found`; an answer that is not the server's -- a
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

**Under the sandbox** there is no HTTP to upload to (section 2). A page there
makes its client with no `baseUrl` -- `new AssetClient()` -- and writes its
files with `embed`. The row reads back as a `ref`, claimed into the page's
memory; `upload`, and `download` of that `ref`, are refused `unimplemented`
with a sentence that says so, rather than failing a `fetch` at a relative URL.
A page written for a server and run under the sandbox reads no file back.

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
that can tell its length -- bytes, a string, a regular file -- is sent with a
`Content-Length`, which a server refuses 413 before reading any of it; any
other is sent chunked. `assetclient.Tenant(id)` names the inbox, as above.
`WithHTTPClient` and `WithPath` are the transport and `assets.path`.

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

A file goes to the inbox of the caller's own tenant, as an upload that names
none does (section 3). A caller who sees several tenants and writes a row of
another, or who is of none, names the row's tenant by identifier with
`--files-for`; without it the write is refused at `<field>.ref.digest` and the
command says the flag:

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
- **The URL straight into `<img src>`.** The browser sends that request with no
  header, so a token credential is not on it, and what the server answers is
  `application/octet-stream` as an attachment, which no page renders -- by
  design (section 8). Download it, and show a `blob:` URL of the row's
  `media_type`.

## 14. What is not here yet

A file in a list, a map or a nested message, and one on an entity whose tenant
can change, are refused by `pd gen` until a claim of them is written. Which row
a downloaded file belongs to is not asked: a download is narrowed by tenant,
and there is no index from a digest to the rows that hold it.

The page `pd new` writes makes a file client and draws no file with it: its
`Thing` has no `payday.Asset` field until the app declares one. An upload is
not resumed and reports no progress, and nothing serves a file to a page under
the sandbox.

## Where to go next

| | |
| --- | --- |
| [`asset`](../../asset) | the store, the claim, the comparison, the sweep and the handler, and what each refuses |
| [`asset/assetclient`](../../asset/assetclient) | the Go client |
| [client.md](client.md#9-files) | the page's file client beside its transport |
| [commands.md](commands.md#a-file-where-a-paydayasset-is-expected) | `"@path"` on the command line |
| [server.md](server.md) | the chain, the spin list the sweep goes on, the second listener |
| [errors.md](errors.md) | a refusal's field path, which `asset.At` builds |
