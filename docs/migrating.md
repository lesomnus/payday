# Migrating

What an app has to change when payday does, newest first, each entry saying how
to tell whether it applies to you.

Until v1.0.0 payday keeps no compatibility with an earlier payday: an old
spelling is deleted and not kept beside the new one, and a store, a format, a
lock, configuration or generated code an earlier payday made is not carried
forward. The entries here are a record for whoever upgrades an app that was not
moved together with the change: what breaks, how to tell, and what to write
instead. They are not exhaustive.

The entries start from payday `8afa3355d20d` (2026-12-15) and
`@lesomnus/payday` 0.1.12. Every app payday's owner knows of is past what came
before; an app older than that reads those entries in the repository's
history: `git show 9e659a702516:docs/migrating.md`.

From v1.0.0 on, payday's own schema is kept for the Go client another app
generated with an earlier payday (payday#475). Until then a break of it is not
held back, but it is still declared and counted as the section on it says, so
that `pd doctor` can name the app to upgrade first.

A heading that is a version marks a release: what is under it is in that
release, and an entry above the topmost one is in none yet.

Three sections below are not entries either: [what is
experimental](#what-is-experimental), [what payday's own schema keeps for a
client another app generated](#what-paydays-own-schema-keeps-for-a-client-another-app-generated),
and how a rename is carried.

## `server.http.origins` takes origins and nothing else

**It applies to you** if `server.http.origins` has `*` or `null`, or a value that is
not written as a browser sends an origin: with no scheme, with a `/`, a path or a
query after the host, with a user, an upper-case host, a `*.` host, or the port that
is the scheme's own (`:443`, `:80`). Whatever reads the configuration refuses it,
`serve` among it: `http.origins: "http://localhost:5173/" is not an origin as a
browser sends it; write "http://localhost:5173"`.

Write what the refusal says. In place of `*`, name the origin of each page that
calls. `*` allowed every page to call with what cookie the browser sends -- a `Lax`
one from another host of the same site, a `None` one from anywhere -- and to post a
sign-in; `null` allowed the same to any page in a sandboxed frame. The others matched
no request, so a page on that origin was already being refused and begins to work.

An app that builds its `config.ServerConfig` in code meets the same refusal from
`GrpcOptions`. In one that calls neither that nor `Validate`, `*` allows nobody.

## The server is told which methods are its general writes

**It applies to you** if your app was made with `pd new`, or calls
`ServerConfig.Closed` or `grpcx.GeneralWrite`: it does not compile. `Closed` takes
the function that names the general writes, which `pd gen` writes as
`pd.GeneralWrite`, and `grpcx.GeneralWrite` is gone.

Run `go tool pd gen .`, and pass it in `cmd/serve.go` and, if your app has a
sandbox, in `wasm/main.go`:

```go
grpcx.ClosedUnary(c.Server.Closed(pd.GeneralWrite))
```

- **An RPC of your own named `Patch` or `Apply` is now open**, and nothing says so as
  you build. It answered `METHOD_CLOSED` while `server.allow_general_writes` was off,
  and its handler is reached now. See that your `gate.Policy` says who may call it.
  If you turned the setting on for its sake, turn it off.
- **A server with the services of two apps** passes [a function that asks
  both](guide/server.md#why-patch-and-apply-are-closed-at-the-transport). The general
  writes of an app left out are open.
- `ServerConfig.Guard` leaves `resource.Guard.Closed` unset. It is asked only of
  reads, so nothing changes unless you read the field.

## `pdcmd.Reopening` ends on an error that is no transport's

**It applies to you** if your app calls `pdcmd.Reopening.After`. An error that is
not `nil`, `io.EOF`, `context.DeadlineExceeded`, a gRPC status or a Connect error
ends the stream, where it was opened again. It compiles as it was, and shows as a
command that ends at the first cut.

- For a transport of your own, give `Opening.Code` the equivalent gRPC code, or
  `Opening.Reason` the payday reason.
- In a Connect app, pass the error of obtaining a credential through
  `authoidc.CredentialsError`. A bare `authoidc.ErrIssuerUnavailable` ends the
  stream.
- The code `Canceled` opens the stream again, and only `context.Canceled` ends it.
  If you cancel a context inside the one your loop checks, check that one too.
- The delay can be longer than eight seconds, when the server says so.

[Reopening a stream](guide/commands.md#reopening-a-stream) has the whole rule.

## v0.3.0 (2027-01-01)

Upgrade the CLI and generator as described below. Applications with a
page need `@lesomnus/payday` 0.3.0 or later. Run `go tool pd gen --ts .`
after upgrading and commit the generated files. This release keeps the
current store format.

- [Terminal sign-in](guide/signing-in.md#signing-a-terminal-in-through-the-issuer)
  distinguishes issuer outages from failed verification, backs off after
  connection timeouts and reports when newly issued credentials could not
  be kept or their revocation could not be confirmed. Use
  `Terminal.Replacement()` to report the previous login's outcome.
- [Commands](guide/commands.md#10-signing-in) can recognise a local
  signed-out error. Handwritten streams can share the watch retry policy
  with `pdcmd.Reopening`. Account resolvers now distinguish
  [tenant and method restrictions](guide/errors.md) with
  `TENANT_NOT_GRANTED` and `METHOD_NOT_GRANTED`.
- [JSON member previews](guide/server.md#migrations) are optional.
  Existing migrations keep their current behaviour.

## `pdcmd` has no `login` and `logout`

**It applies to you** if your app mounts `pdcmd.NewCmdLogin` or
`pdcmd.NewCmdLogout`: it does not compile. They are gone, and `pdcmd.TerminalOf` with
them. What there is to ask a person as they sign in is known to whoever signs them
in, so the commands are your app's, or its identity store's.

Your `authoidc.Terminal` is what it was, and a sign-in it kept is still good. The
handlers of the two commands were these, `t` being your terminal:

```go
// login
if err := t.Login(ctx, authoidc.LoginOptions{Out: cmd.ErrWriter, Device: device || authoidc.Headless(), NoBrowser: noBrowser}); err != nil {
	return err
}

// logout
revoked, err := t.Logout(ctx)
```

An app that keeps a token of its own beside the login, or tells its command line the
issuer by an endpoint of its own, has both here now: see
[`pdcmd.Login`](guide/commands.md#10-signing-in) and
[`TerminalWay`](guide/signing-in.md#asking-the-server-how-to-sign-in).

## The page's store, queries and hooks are the ORM's runtime

**It applies to you** if your app has a page. They are `@protobuf-orm/runtime`'s
now, which `@lesomnus/payday` carries inside it. The entries and the names a page
imports are the same; what is different is below. After installing the release,
`go tool pd gen --ts .` and `npm run build`: `tsc` finds the changes marked with it.

**A row in the store has another shape.** Of `store.row`, `store.all` and the type
`Row`; a message, from `store.get`, `useRow` or a query, is as it was.

- A neighbour's key is under the edge's own name: `row.tenant`, and not
  `row.tenantId`. `tsc` does not see this one, since a row's fields are `unknown`:
  look for `Id` where a row is read.
- `Row` has no `id` that is known to be there (`tsc`). Read the key with
  `keyOf(Robot, row)` of `@lesomnus/payday/orm`.
- `store.apply(typeName, [{ key, value }])`, where it was `{ id, value }` (`tsc`).

**By hand, where you have them** (all `tsc`): `flatten` takes `store.entities` before
the select, and `key` of an `EntityDesc` you wrote yourself is required.

**Do not install `@protobuf-orm/runtime` beside payday.** Take what you need of it
from `@lesomnus/payday/orm`. Another copy has a React context of its own, and its
hooks find no `Provider`. If your `package.json` links payday from a directory,
have vitest inline the runtime, `server: { deps: { inline: ['@protobuf-orm/runtime'] } }`,
beside `resolve.dedupe` for `react`.

**Mirrors.** Each one is thrown away the first time it is opened, as at a schema
change, so the first page after the deploy waits for the server. Writes that were
waiting stay and are sent. The name and the identity of a store are escaped in the
name of its database and of its lock, as `encodeURIComponent` does it. An app whose
`name` holds anything but letters, digits and `-_.!~*'()` therefore opens a new
database: the old one, with the rows and the unsent writes in it, is neither read
nor swept. Have pages send what they hold before the deploy, and delete
`payday/<name>:<identity>` as it was with `indexedDB.deleteDatabase`.

**What a page may see differently**, and was a defect:

- A row that is erased leaves every answer drawing it at once, on an entity with
  no version field too (payday#620). A drawn `Get` of one had kept it for good.
- So does one erased by its alias or its slug (payday#627), where the page holds
  just one row under that name. Where it cannot tell which row it was, every drawn
  query with a row of that entity is read again, a `Get` included: a test that
  counts calls sees those.
- A `Get` that is refused `NotFound` has no `data`, where it kept what it last drew.
- An entity's `oneof` is kept, where the store dropped it (payday#621).
- A message inside a row reads its defaults after a reload, and not `undefined`
  (payday#622).
- `forget` while `hydrate` is on its way brings nothing back, and a row said to be
  gone meanwhile and written again is not filled in from the mirror (payday#623).
- A read answered after `store.forget()` stores nothing, where it put the rows back
  (payday#626). Its entry is an `error`, a `ConnectError` of `Canceled`: a page that
  draws errors while it signs out draws that one.
- After `store.forget()` nothing is sent: a read is that same error, and `call`
  rejects with it, where the call was made first. The message is
  `query: this caller is done`, and was `this operator is done`: match the code.
- A query nobody draws hears of its rows, so one drawn again does not show, for a
  moment, a row erased meanwhile, an older state of one, or the rows of a caller who
  signed out (payday#625).
- Two answers whose versions are under a microsecond apart are put in order.

**`Erase` is the contract's on the entity's own service alone.** One your app
declares on another service takes no row out by itself: say so with
`store.apply(typeName, [{ key }])`.

**The panel's store tab** shows the row an edge names, where it showed `—`.

## `pd gen --ts` runs `protoc-gen-orm-ts`

**It applies to you** if your app has a page. What the ORM's schema says of an
entity -- its key, version, edges, identifiers and contract -- is written by
`protoc-gen-orm-ts`, in `ts/gen/entities.g.ts`, and `ts/gen/entities.ts` adds
payday's fields to it. A page imports `entities.ts` as it did, and every
declaration says what it said.

It is a tool of the app, as the other generators are, and `pd gen --ts` refuses
without it; `pd upgrade --payday` stops there too, having moved the Go half. The
page's `@lesomnus/payday` has to be 0.3.0, whose `@lesomnus/payday/orm` the new
file imports. `^0.2.x` in `ts/package.json` does not take 0.3.0 at an
`npm update`: it is the floor, so `go tool pd upgrade` moves the page to
`^0.3.0`, and `pd doctor` names one that is below it.

```sh
go get -tool github.com/protobuf-orm/protoc-gen-orm-ts
go mod tidy
go tool pd upgrade
go tool pd gen --ts .
```

That moves `protobuf-orm` and `protoc-gen-orm-service` too where yours are
older than what it asks for.

## A write kept offline holds who made it and why under `meta`

**It applies to you** if a page of yours uses `Queries.send` and somebody may
hold a write it has not sent yet when you deploy, or if you read `Queued` from
`@lesomnus/payday/store` yourself.

`Queued.presence`, `Queued.reader` and `Queued.reason` are `presence`, `reader`
and `reason` of `Queued.meta`. A page does not read them where an earlier one
kept them: a write kept with a reason is sent without it, and one a
`DeviceQueue` kept is refused `DataLoss` and not sent. Have devices send what
they hold before you deploy the page. What `Queries.writes()` answers with is
as it was.

## v0.2.1 (2026-12-27)

The entry below is in this release, and `@lesomnus/payday` 0.2.1 with it. The rest
of it is fixes that ask nothing of an app (payday#604 to payday#609); a generated
Watch takes its fix when `pd gen` is run again.

## The past's lock records the `oneof` of each field

**It applies to you** if your app declares a past: `pd gen` writes
`proto/<pkg>/payday/past.lock` again, with a `version` and the `oneof` of each
field in one, and `pd gen --check` fails until that is committed. Run `pd gen` on
this payday before you change an event message, and commit the lock: the
generation that first writes the `oneof`s has nothing to compare them with, so it
does not refuse a field moved into one in the same change.

After it, a field of an event message put in a `oneof` it was not in is refused,
and so is a `oneof` renamed; a new field in a `oneof`, and a field taken out of one,
are not. If you put two existing fields in one `oneof` earlier, nothing says so: a
row that holds both does not read. Take them out of it again, which is allowed
([the lock](guide/past.md#4-the-lock)).

## v0.2.0 (2026-12-26)

Every entry below is in this release.

## A sandbox has a descriptor and two doors

**It applies to you** if your app has a sandbox, a `wasm/main.go`. What `pd
sandbox init` wrote is yours, and it refuses an app that has one, so these are
changes by hand. `pd doctor` names the two npm packages below their floors and
none of the rest.

**1. The packages**, the two halves of `grpc-dgram` in one change:

```sh
go get github.com/lesomnus/grpc-dgram@011355bfb7cf  # or later: what npm's 0.1.4 was built from
go mod tidy
cd ts && npm install @lesomnus/payday@^0.2.0 @lesomnus/grpc-dgram@^0.1.4
```

`npm install` of a named package does not run the page's own `postinstall`. If your
`ts/package.json` has one, run `npm ci` after it. From here on `reasonOf`,
`violations` and `retryAfter` find in a sandbox what they find against a server.

**2. The doors**, in `wasm/main.go`. `box.transport` is to serve what your real
server serves, with `Patch` and `Apply` closed, and `box.dev` the same with the two
open ([the guide](guide/client.md#the-two-doors-of-a-sandbox)). Make the server in a
function of its unary chain, and call it twice:

```go
asked := []grpc.UnaryServerInterceptor{ /* what is in grpcx.ChainUnary today */ }
unary := grpcx.ChainUnary(append(slices.Clone(asked), grpcx.ClosedUnary(c.Server.Closed())))
files := s.Files(ctx, unary)

door := func(unary grpc.UnaryServerInterceptor) *drpc.Server {
	srv := drpc.NewServer(gw /* and its interceptors, as today */)
	// Every registration there is today: the services, the files' bridge, ResourceService.
	return srv
}
gw.Door("dev", door(grpcx.ChainUnary(asked)))
log.Fatal(gw.Serve(ctx, door(unary)))
```

- **A page that writes with `Patch` or `Apply` through `box.transport`** is refused
  `Unimplemented`, `METHOD_CLOSED`, from then on, as your real server refuses it
  already. Call an RPC of your own from a screen, and use `box.dev` for a test's
  setup or the developer panel.
- **Until you do it**, `box.transport` has the two open and every call on `box.dev`
  fails `Unavailable`, "the sandbox server has no `dev` door".

**3. The descriptor**, a new `ts/src/sandbox-server.ts`, which takes from
`sandbox.ts` everything that says which server it is:

```ts
import type { Server } from '@lesomnus/payday/sandbox'

import worker from './sandbox-worker.ts?worker&url'

export const server: Server = {
	name: 'your-app', // the `name` in `opts` today: another one starts a shared sandbox's data empty
	worker,
	url: import.meta.env.BASE_URL + 'app.wasm',
	wasmExec: import.meta.env.BASE_URL + 'wasm_exec.js',
}
```

In `sandbox.ts`, drop the import of the worker, import `server` from
`./sandbox-server.js`, and leave in `opts` only `server` and the `mode` that is there.
`url`, `worker` and `wasmExec` beside a `server` are refused as it starts, so take the
`url` parameter out of `start` there too. A page that calls the package's `start`
itself says `start({ server })`. Nothing fails if you leave this for later:
`start({ worker, url, name })` is the same start.

**4. The developer panel**, if the page draws one, takes `dev`, or its edits are
refused as the page's own are:

```tsx
<Devtools entities={entities} registry={events} dev={withHeaders(box.dev, { authorization })} />
```

`withHeaders` is from `@lesomnus/payday/sandbox`. A new app's page draws the panel in
the sandbox. To have it in yours, give `Backend` in `main.tsx` a `panel?(who: string):
ReactNode`, draw `{b.panel?.(who)}` after `<Page>`, and answer it from
`sandbox-page.tsx`.

A `Sandbox` your tests make by hand needs a `dev`, or does not compile. To see each
file whole, run `pd new` and `pd sandbox init` into a scratch directory.

## `Opts.worker` of the sandbox may be absent

**It applies to you** if your page's code reads `worker` out of an `Opts` of
`@lesomnus/payday/sandbox`: its type now has `undefined`, since a start may be
given `server` instead, and that code stops compiling. A page that only passes
`worker` to `start` or `SandboxScreen` is as it was.

## `pd.RecordErased` with no frame files a line under the row's tenant

**It applies to you** if your app calls `pd.RecordErased` with a context that has no
frame: a background sweep, or `trail rows --accept`, which does. Each line was filed
under no tenant; it is now filed under the tenant of the newest line about the row in
the database, so the tenant reads it, and a purge or an export of the tenant's trail
takes it. Nothing fails. To keep a line the deployment's alone, frame the context
as no tenant: `frame.Into(ctx, frame.New(pdid.Nil, pdid.Nil, frame.Grant{}))`. A
call with a frame is as it was: an app whose operator stands in a frame of no
tenant, and which frames the context as that operator in the `RecordErased` it
hands `trailcmd`, still has the lines of `trail rows --accept` filed under no
tenant. Pass `RecordErased` a context with no frame there, or one framed as the
row's tenant, for the tenant to read them.

## Telemetry says `service.version`

**It applies to you** if your app sends telemetry and its `config.Service` has no
`Version`: the resource of its traces and metrics now has `service.version`, the
version the binary was stamped with, so a dashboard or an alert that groups by
every resource attribute splits at each release. Group by `service.name`, or set
`Version` in `cli/telemetry.go` to what you want sent.

## `pd sandbox build` refuses a sandbox that links the migration engine

**It applies to you** if you build a sandbox with `pd sandbox build` and its
`wasm/main.go`, or what that imports, reaches `internal/ent/migrate`,
`payday/valid`, or a database driver for a process; an app that never runs `pd
sandbox build` is refused nothing. A `wasm/main.go` that `pd sandbox init` wrote
before `wasm/schema` existed does reach them: it makes its tables with
`entmigrate.NewSchema(s.Drv).Create`. The build then ends before the compiler
runs, with the imports that lead there.

Have the tables as a script instead:

```sh
go tool pd sandbox init --schema .    # writes wasm/schema and nothing else
go mod tidy
PDTEST_UPDATE=1 go test ./wasm/schema # writes wasm/schema/schema.sql from your schema
```

In `wasm/main.go`, call `schema.Load(ctx, s.Db)` where the tables are made,
without `valid.Migrate` around it, and import `<your module>/wasm/schema` in place
of `internal/ent/migrate`.

- **Write the script again after every change to the schema**, once `pd gen` has
  run: `PDTEST_UPDATE=1 go test ./wasm/schema`. Until you do, `go test ./...` fails
  and the sandbox has the old tables.
- **A build script of yours that calls `go build` never sees the refusal**: `go
  build` with `GOOS=js GOARCH=wasm` builds a sandbox that links the engine as it
  did, megabytes larger. Have the script call `go tool pd sandbox build .` in its
  place, with `-o DIR` where the files do not go to `ts/public`, for the imports to
  be checked.

## Two migrations of one PostgreSQL database take turns

**It applies to you** if your app migrates PostgreSQL through `valid.Migrate` and
one of these is so:

- **It holds a lock of its own around the migration.** Take it out: `valid.Migrate`
  holds one from before it reads the store's mark until it has written it.
- **What it hands `valid.Migrate` calls `valid.Migrate` again on the same
  database**, another schema of it included. The inner call waits for the outer
  one for as long as its context lets it. Call one after the other.
- **It reaches the database through a pooler in transaction mode.** Migrate through
  an address that reaches the database directly: [the
  limit](limits.md#configuration-serving-and-operations).

A second process that starts meanwhile logs `valid: another process is migrating
this database; waiting for it` and goes on when the first is done. A probe that
gives a starting server less time than a migration takes kills it while it waits.

## `valid.Ready` is every check before serving, in one call

**It applies to you** if your app calls `valid.Store`, `entschema.Check` or
`valid.Indexes` itself before it serves, as an app `pd new` wrote earlier does, or
makes none of these checks. Nothing fails to compile. A check payday adds is one
you do not make until you add it, and `valid.Ready` makes it with the version.

- **A server that starts without migrating** (`db.migrate` off) asks `valid.Ready`,
  in place of all of them. An error is a server that must not start, and a warning
  is for the log:

  ```go
  warnings, err := valid.Ready(ctx, s.Db, s.Dialect, pd.App, entmigrate.Tables)
  if err != nil {
  	return err
  }
  for _, v := range warnings {
  	log.From(ctx).WarnContext(ctx, "db: serving over what a migration would refuse", slog.Any("err", v))
  }
  ```

  Keep your own checks, `s.Assets.Check` among them, after it. If you go on calling
  them by hand, add `valid.Columns` after `entschema.Check`: it refuses a column an
  earlier build declared that takes no row without a value, which `entschema.Check`
  passes and which fails every write to its table.
- **Every app's migration** asks `valid.Columns` too, since `valid.Migrate` does not
  ask it for you: beside `valid.Indexes` and before `Create` ([the
  order](#a-rename-is-moved-before-the-migration-looks-for-it)), or after `Apply`
  where you migrate with files, since a file may be what drops the column.
- **An app whose every server runs `valid.Migrate` before it serves** needs no
  `valid.Ready`. `pd doctor` cannot tell that it is one, and names the call once;
  its finding says so.

## The page package's next release is 0.2.0

**It applies to you** if your app has a page. `^0.1.x` in `ts/package.json` does
not take 0.2.0 at an `npm update`. 0.2.0 is the floor, so `go tool pd upgrade`
moves the page to `^0.2.0`, and `pd doctor` names one that is below it. Deploy the
server on this payday before the page. A page with a sandbox needs
`@lesomnus/grpc-dgram` 0.1.4 beside it, and [more](#a-sandbox-has-a-descriptor-and-two-doors).

What it has that 0.1.15 does not:

- **Files are sent to `/files/`** unless `AssetClient` is given a `path`. 0.1.15
  sends them to `/assets/`, which a server [on its
  default](#files-are-served-at-files) does not serve.
- **A live query opens its stream again** for as long as it is drawn, waiting
  longer each time, unless the server refused it; 0.1.15 did so once. `live`,
  beside `data`, says [whether it is
  current](guide/client.md#when-the-stream-ends).
- **`reasonOf`, `Reason` and `retryAfter`** in `@lesomnus/payday/pderr` read [why a
  call was refused](#a-refusal-says-its-reason-and-some-answer-another-code),
  `NO_DIRECT_UPLOAD` among them.
- **An upload a bucket answers 412** [is
  refused](#an-upload-to-a-bucket-does-not-fall-back-to-the-server), where 0.1.15
  took it for done.
- **An upload ask a server answers 415** [is
  refused](#what-payday-still-did-for-an-earlier-payday-is-gone), where 0.1.15
  sent the server the bytes.
- **`pdid.formerly`**, which `ts/gen/domains.ts` calls [where the schema has a
  `formerly:`](#an-alias-is-ascii-before-its-case-is-folded-and-the-page-reads-what-the-server-reads).

## An OIDC ID token is refused as a credential unless the app accepts it

**It applies to you** if your app calls `authoidc.New`. `Config.AccessToken` is
gone and what it turned on is the default.

- **You set `AccessToken: true`.** It does not compile; delete the line. Nothing
  else changes, with `UntypedAccessToken` or without.
- **You did not set it.** It compiles, and every token that is not an RFC 9068
  access token is refused: the caller gets `Unauthenticated` in the one sentence
  every bad token gets, and the log has the cause, *access token requires
  protected typ at+jwt*.
  - Callers that send an ID token should send the access token of the same
    sign-in, issued for this API's `Audience`.
  - Callers that send an access token an issuer types `JWT`, as Ory Hydra does,
    need `UntypedAccessToken: true`, or every one of them is refused. The API's
    `Audience` must then be no client's id at that issuer: read
    [what it asks of the deployment](guide/access-tokens.md#an-issuer-that-does-not-type-its-access-tokens).
  - An endpoint that is called with ID tokens on purpose says
    `AcceptIdToken: true`, and is what it was.

`authoidc.Verifier` is not changed: it takes whatever its verifier verifies, an
ID token too.

## A file method in `Downloads` does not start

**It applies to you** if `s.Downloads`, or an `access.Config` of yours, names
`asset.MethodDownload` or `asset.MethodUpload`. The server panics as it is built,
*access: Config.Downloads names /payday.AssetService/Download, ...*. Until this
change each such call was refused without a reason, and with one was answered and
**recorded nowhere**: no row of those downloads exists.

Take the method out, or hand the file out by a method of your own that says whose
it is; [files](guide/files.md#a-file-download-is-on-no-access-record) has how.

## A policy's `NotFound`, `FailedPrecondition` or `InvalidArgument` is a "no" on a resource stream

**It applies to you** if you serve `ResourceService`, and your `gate.Policy`
answers one of those codes or `s.Downloads` names an entity's `Get`. Run
`pd gen`. A write of such a type is not sent to that subscriber, where it ended
the stream with `Internal`; a search of every type leaves the type out, where the
first two failed it. A policy that answers one of the three for "I could not find
out" should answer `Unavailable`: any code `gate.IsRefusal` does not list ends
the stream, as before.

## `server.limit` counts the streams a caller opens

**It applies to you** if `cmd/serve.go` has `grpcx.LimitUnary` and no
`grpcx.LimitStream`, which `pd new` wrote. An app keeps the copy it was made
with, so nothing fails: until you add the other half, a deployment that sets
`server.limit` holds a caller to it for calls, and to nothing for the streams it
opens. `pd doctor` names the file.

In `Server.Grpc`, one limiter for both, since each call of `Limiter` makes
another:

```go
limiter := c.Server.Limiter()
chain := grpcx.Serving(ctx, grpcx.WithDeadline(c.Server.CallTimeout())).
	// ... as it is, and in place of the LimitUnary there:
	WithUnary(grpcx.LimitUnary(limiter, gate.ByTenant(), pd.Cost)).
	WithStream(grpcx.LimitStream(limiter, gate.ByTenant())).
```

From then on a stream counts against the same budget as the calls: one, as it
opens, whatever it carries. A tenant whose pages open many at once -- each live
query is one, and all of them again when a connection comes back -- may need a
larger `burst`. One past the limit is refused as a call is, `RATE_LIMITED` with
how long to wait. With no `server.limit` nothing changes.

## A sandbox is named for its app

**It applies to you** if `ts/src/sandbox.ts` is from `pd sandbox init` and its
`opts` has no `name`. Nothing changes until you give it one. Without, a shared
sandbox (`VITE_PAYDAY_SANDBOX=shared`) is called `payday`, and so is every other
app's: of two served in turn at `localhost:5173`, each starts the other's data
again, and while a tab of the first is open a tab of the second reaches the
first's server. `pd sandbox init` writes the name now, and refuses an app that
has a sandbox, so say it in [the descriptor](#a-sandbox-has-a-descriptor-and-two-doors),
or until you have one in `opts`:

```ts
export const opts: Opts = {
	// ...
	name: 'your-app',
}
```

The shared sandbox's data then starts empty, under the new name. What it held
stays in the browser under `payday`, until another app's sandbox of that name
sweeps it or you clear the site's data. A sandbox per tab keeps nothing and is
not affected.

## A notification policy is asked with a struct

**It applies to you** if your app implements `notify.Policy`. It does not
compile until each method takes the struct. What each one decides is unchanged.

```go
// before
Publisher(ctx context.Context, tenant pdid.Id, topic notify.Topic) (string, error)
Reader(ctx context.Context, tenant pdid.Id) (pdid.Id, error)
Read(ctx context.Context, tenant, reader pdid.Id, topic notify.Topic) error

// after
Publisher(ctx context.Context, req notify.PublisherRequest) (string, error) // Tenant, Topic, Kind
Reader(ctx context.Context, req notify.ReaderRequest) (pdid.Id, error)      // Tenant
Read(ctx context.Context, req notify.ReadRequest) error                     // Tenant, Reader, Topic, Kind
```

`Kind` is new, and an app that does not need it ignores it. In `ReadRequest` it
is set for `Get` and `Mark` alone; [the
reference](notify.md#the-apps-policy-contract) says what that means for a
policy that decides by it.

## The trail's sweep runs with an archive or a digest key and no window

**It applies to you** if a deployment sets `audit.archive` or
`audit.digest.key`, has no window anywhere (no `retain`, no `destroy`, and no
`profile` but `forever`, at the top or under `by`), and its app has no
`Policy.Tenants`. Nothing fails. The process logs `trail: retention` as it
comes up, and runs `payday.trail` at once and then every `audit.every`, a day
by default, where it ran nothing before.

No row leaves the database or the archive for its age, but for a tenant that
retired. The first pass:

- **pays every erasure owed**: what a `Forget` inside a transaction left in the
  archive and in the rows' seals is blanked, however long ago it was owed. Only
  what a legal hold is on stays.
  With `audit.digest.key` and no archive this is all a pass does: it looks for what
  is owed, once at start and then on the schedule, and otherwise leaves the trail
  alone.
- **with an archive**, checks it against its manifest and logs what it finds,
  folds the chunks of a month into one, takes a checkpoint, and tells the
  witnesses. A checkpoint follows with every pass.
- **with an archive, finishes the tenants that retired** (`RetireTenant`): what
  they left is kept as long as the floors say and no longer, so rows of theirs
  move from the database to the archive, what a floor has passed for is
  destroyed, and a tenant whose every floor has passed is purged with its key.

To see what is owed before the upgrade, read `Policy.Owing`.

Code of yours that calls `Policy.On` to learn whether there is a window, as a
test that the trail is kept forever or a prune command does, now hears true with
no window. Ask `Policy.Keep.On()`, that of each `Policy.By`, and whether
`Policy.Tenants` is set.

## A global entity's generated writes are refused to callers

**It applies to you** if your schema has an entity that says `global: {}` and
anything calls its generated `Add`, `AddMany`, `Patch`, `Apply` or `Erase`
through the gate: a page or another client, the command line (`app fleet add`),
or Go of yours that holds `Server.Walled`. **An app whose policy already says who
may write the entity is one of them**: a policy refuses and does not open, so
allowing the method is no longer enough. Nothing fails to compile or to
generate. The call answers `PermissionDenied`, *this entity is global, its rows
in no tenant, and its writes are not open to callers*.

Until this change such a write was served to a holder of any tenant the policy
did not refuse, and with no policy that was everybody.

For each `global: {}` entity, one of two:

- **Callers write it.** Say so, and the writes are what they were. Your policy is
  asked as before; with none, any holder of any tenant writes it.

  ```proto
  global: {writes: {}}
  ```

  What they were is, for `Patch` and `Apply`, `Unimplemented` over the wire unless
  the deployment sets `server.allow_general_writes`, as for every entity. A
  `buf.lock` from before this does not know `writes`: [move it
  first](#a-store-says-which-payday-migrated-it-and-a-server-asks-before-it-serves).

- **Only the app writes it.** Leave `global: {}`. A layer, `Server.Ungated`, the ent
  client, a migration and a seed are not refused. A service of its own that wrote
  through `Server.Walled` writes through `Server.Ungated`, having decided who may.

Reads are not affected. An entity with no generated write needs nothing, and
`pd gen` refuses `writes` on one. A test that walks your RPCs with
`pdtest.Covered` fails at each write left closed, until its `Except` names it.

## A configuration that says what nothing does is refused

**It applies to you** if a deployment's configuration, or a `config.*Config` your
code makes, holds one of the values below, or if a client reads the code of an
error that a route of yours answers with `webcall.Refuse`. Most are refused as
the configuration is loaded, so by every command and not only by `serve`; run
`<app> config` with each deployment's file and environment to see.

- **`db.dev_dsn` is no key.** Nothing ever read it. A file that has it is
  refused, `nothing reads this key`; delete it. Code that sets `DevDsn` does not
  compile. In the environment it is a line on stderr and no more:
  `<APP>_DB_DEV_DSN`.
- **`server.allow_reflection: true` needs a line in your app**, and does nothing
  until it is there; `pd new` writes it now. In `cmd/serve.go`, at the end of
  `Server.Grpc`, with `google.golang.org/grpc/reflection` imported:

  ```go
  if c.Server.AllowReflection {
  	reflection.Register(g)
  }
  ```

  It shows the schema to anybody who can reach a listener, with no credential.
  A deployment that had the key on and does not want that takes it out before
  the line goes in. `pd doctor` says when a configuration file in the app turns
  the key on and nothing registers the service.
- **A value below zero** is refused where it was read as the default or as off:
  the sizes, `limit` and `keepalive` of `server`; `db.max_open_conns` and
  `db.max_idle_conns`; `watch.drain_every`; every duration of `audit`, where a
  negative `retain` kept rows forever and a negative floor was no floor;
  `refresh` of `rbacfile` and `timeout` of `searchopensearch`. Write zero, or
  leave it out. `server.timeout` keeps its negative, which is no deadline.
- **A setting that does nothing without another** is refused: `server.limit.burst`
  with no `rate`, `server.keepalive.max_connection_age_grace` with no
  `max_connection_age`, `watch.drain_every` with no `outbox`, `watch.dsn` and
  `watch.namespace` beside `broker: memory` or `none`, `watch.namespace` beside
  `postgres`, `spin.dsn` beside `lease: local`, and, as the server or the
  connection is built, `client_cert_optional` with no `client_ca` and a
  `DialConfig`'s `server_name` with no TLS. Leave it out. Where the environment
  turns off what a file turns on -- `<APP>_SERVER_LIMIT_RATE=0` -- clear the other
  too: `<APP>_SERVER_LIMIT_BURST=`.

  `watch.drain_every` is how often the loop of `outbox: true` looks, and the app
  `pd new` writes has no such loop without it. An app of yours that runs
  `pd.Drain` with `outbox` off, for what its commands queue, leaves `drain_every`
  out and has `c.Watch.Every()`, a second; one whose deployments choose the
  interval reads it from a key of its own, outside `watch`, and hands that to
  `pd.Drain`.
- **`db.dialect`** is `mysql`, `postgres`, `sqlite3` or one a registered driver
  speaks; anything else is refused.
- **`webcall.Refuse` and `webcall.StatusOf` give an error with no status the
  chain's answer.** A store that was not reached is `Unavailable`, 503, and a
  request its caller left is `Canceled`, 499, where each was `Internal`, 500.

## An app that names no authenticator does not start

**It applies to you** if `cmd/serve.go` has `if h == nil { h = auth.Plain() }`,
which `pd new` wrote, or if anything of yours -- a test's helper among it --
builds a server with `Server.Auth` left unset. An app keeps the copy it was made
with, so nothing fails and nothing changes until you take the fallback out;
`pd doctor` names the line. Until then an app that never set `Server.Auth`, or
lost the line that did, believes whatever a caller writes about themselves.

In `Server.Grpc`:

```go
h := s.Auth
if h == nil {
	return nil, auth.ErrNoHandler
}
```

and in `cli/serve.go`, after `cmd.Build`, what the app reads -- or, for
development alone, `s.Auth = auth.Plain()`. A test that calls `Grpc` sets it as
well. `auth.InterceptorUnary`, `InterceptorStream` and `Interceptor` panic with
the same error, as the chain is built, when they are given a nil handler.

Code of yours that reads `s.Auth == nil` as "no issuer is configured, so `Plain`",
with a warning or without, has to say `auth.Plain()` itself in that branch, before
`Grpc` is called: a nil left for `Grpc` to fill is refused.

The server an app runs inside its own process, on a `bufconn`, for its commands or
for another app in it, had the fallback as well. Its handler is
`auth.PlainInProcess()`, which believes a name that came from this process and
refuses one that came any other way.

`pd new` also writes `server.addr` and `server.http.addr` on `127.0.0.1`. Your
configuration is yours and is not changed; one that reads `Plain` belongs there
too. A container on a file that has the new addresses answers nobody outside it
until it names its own, in the file or as `<APP>_SERVER_ADDR=:50051` and
`<APP>_SERVER_HTTP_ADDR=:8080`.

## Signing in is refused from a page on an origin nobody named

**It applies to you** if a browser posts to `authsession.Sessions.Serve` from
another origin than the one that serves it, and `Serve` is not behind `web.Cors`
with that origin allowed. The sign-in answers `403`, *a sign-in is posted from
this app's own pages*, before your `Verify` is asked.

Name the origin in `server.http.origins`, which a page on it needed already to
read an answer or send its cookie, and mount `Serve` on the mux `web.New` made,
or put `web.Cors` in front of it. An app whose page and server are one origin has
nothing to do, unless a proxy rewrites `Host` in front of a plain-HTTP server:
then the public origin is one to name. A client that is no browser sends no
`Origin` and is served as before.

## Authentication refuses in sentences of its own

**It applies to you** if a client, a page or a test reads the *message* of an
`Unauthenticated` or an `Unavailable` that authentication answers; if an
`auth.Handler` or an `auth.Resolver` of yours puts what the caller should do in
the text of an error; or if code of yours compares an error with `io.EOF` to ask
whether a request carried a credential. Nothing fails to compile.

- **The caller is told a fixed sentence** and the log the error: *this
  credential is not good here* where a handler's own words were, *cannot say just
  now whether this credential is good; try again* for `auth.ErrUnavailable`. The
  codes and the reasons are what they were. For a sentence of your own, wrap an
  `auth.Refusal`, or return a gRPC status that refuses the caller
  ([permissions](guide/permissions.md#4-who-is-asking)). A status that says a
  server failed (`Unavailable`, `Internal`, `Unknown`, `Unimplemented`,
  `DataLoss`) keeps its code and not its words.
- **`auth.ErrNoCredential` is not `io.EOF`.** A handler that answered `io.EOF`,
  or wrapped one, for "nothing here to read" now refuses the call: answer
  `auth.ErrNoCredential`. A resolver that did is `Internal`.
- **An identity whose `DateExpired` has passed is refused** on a call, as it was
  on a stream, whichever handler answered it; and an `authoidc.Claims` cannot
  answer one later than the token's own expiry. A token store that hands out
  rows past their expiry, on purpose, says so with a later one.
- **`authoidc.New` answers `Unavailable` where the issuer's signing keys could
  not be fetched**, which was `Unauthenticated`. On a public method that is
  `Unavailable` too, where the caller was served as nobody.
- **An operator** finds the cause in the log, as `could not say whether a
  credential is good`, `a credential was refused` or `could not resolve who is
  calling`, under `error`.

## A session store renews a session with a method of its own

**It applies to you** if your app has an `authsession.Store` of its own: a table
or a cache of sessions. It stops compiling: `missing method Renew`.

`Put` is asked only for a new session now. The idle deadline is moved with

```go
Renew(ctx context.Context, key string, idle time.Time) error
```

which sets `Session.Idle` of the row `key` names and nothing else of it, and
answers `authsession.ErrNoSession` when there is no such row. It must not make
one, and must not read and then write: the row may have been deleted by a
sign-out in between, and writing it again is the session coming back.

```go
func (s store) Renew(ctx context.Context, key string, idle time.Time) error {
	res, err := s.db.ExecContext(ctx, `UPDATE session SET idle = $2 WHERE key = $1`, digest(key), idle)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}

	return authsession.ErrNoSession
}
```

Whatever your `Put` did to keep a renewal from bringing a session back -- a
look for the row first, a mark on a deleted one -- goes, and `Put` is an insert.

## An outbox with no broker is refused, and a subscriber's backlog is counted in changes

**It applies to you** if a deployment's configuration has `watch.outbox: true`
with `watch.broker: none`, or if code of yours uses `watch.Backlog`.

- **`outbox: true` with `broker: none`** stops the server as it is built:
  `watch.outbox: true with watch.broker: none queues every change for a broker
  there is not ...`. Name a broker, or take `outbox` out. Rows such a deployment
  already queued are still in its `outbox` table: with a broker named they are
  published, oldest first, and otherwise delete them.
- **`watch.Backlog` is 4096 changes** and was 64 publications. A subscriber is
  cut once that many changes wait for it, or 32 MiB of them, on every broker. A
  test that publishes `watch.Backlog + 1` events to see one cut does as before,
  with more of them. A broker of your own that made its subscribers a
  `make(chan watch.Event, watch.Backlog)` compiles, counts publications still, and
  allocates 64 times as much for each: use `watch.Fanout`.
- **The outbox's drain publishes 2000 changes a second** at most. A test that
  waits for a long queue to empty waits that long.

## An alias is ASCII before its case is folded, and the page reads what the server reads

**It applies to you** if somebody writes an alias or a slug with a letter outside
ASCII in it, if your schema has a `formerly:` and a page, or if your page counts
on one of the refusals below. Nothing stored changes: an alias is stored folded,
and is ASCII already.

- **`İ` (U+0130) and the Kelvin sign `K` (U+212A) in an alias are refused**,
  `InvalidArgument`, `must begin with a lowercase letter and hold only ...`. The
  server read the first as `i` and the second as `k`, so `İstanbul` was
  `istanbul`; everything else outside ASCII was refused already. Write the letter.
- **Capitals outside ASCII in the word of a slug are not folded.** Only a schema
  that declares such a word (`name: "été"`) meets it: `#été` is read, and `#ÉTÉ`
  is no such kind.
- **`ts/gen/domains.ts` calls `pdid.formerly`** for each name a `formerly:` says,
  so `@acme/x#<old word>` is read in the page as the server reads it. `@lesomnus/payday`
  has it from 0.2.0; with an older one the page does not compile, `Property
  'formerly' does not exist`. An app that renamed nothing generates what it did.
- **A page that loads two apps' `gen/domains.ts` loads**, where a number or a word
  both use used to throw. As in Go, that number reads as `domain(7)`, and that word
  is no such kind; `pdid.lookup` answers each full name.
- **`pdid.parse` in the page refuses `URN:UUID:`** in capitals, as the server does.

## A file is its own tenant's callers' to reach, unless the app says otherwise

**It applies to you** if your app keeps files and any of these is true: a caller
who reads rows of several tenants sees or sends files on them; an account
calling as itself, or another caller of no tenant, uploads or downloads;
`asset.MethodDownload` is public (`s.Public`); a command line of yours uses
`--files-for`; or `Files` in your `cmd/serve.go` passes `asset.WithTenantRule`
a nil. An app whose callers each stay in one tenant asks nothing.

A handler told nothing let whoever the chain admitted name any tenant in a
file's path. It holds the path to the caller's own tenant now
(`asset.OwnTenant`). **Nothing fails to compile and the rows still read**: what
shows is a picture that is missing. A download, an upload or an ask of another
tenant is 404, in the words of a file or a tenant that is not there, and a public
download is 401.

Say what you want where the handler is made:

```go
return asset.NewHandler(ctx, s.Assets, chain,
	asset.WithAliases(tenantByAlias(s.Ungated)),
	asset.WithTenantRule(asset.InScope),
)
```

- **`asset.InScope`**: the tenants whose rows the caller may read, by your
  policy's `Where`. It is what a headquarters' operator, a tenant shared with and
  `--files-for` want. An account calling as itself is in no tenant's scope: give
  it `asset.TenantsBy` with your own question.
- **`asset.ByMethod(asset.OwnTenant, asset.AnyTenant)`**: downloads open to
  whoever the chain admits, which a public download needs.
- **`asset.AnyTenant`**: as it was, for uploads too.

A nil rule, given to `WithTenantRule` or to either side of `asset.ByMethod`,
meant any tenant and panics as the server is built. An interceptor of yours that
held the path to the caller's tenant can go.

## Files are served at `/files/`

**It applies to you** if your app keeps files and its configuration does not
write `assets.path`: the default was `/assets/`. That is where a page's build
puts its scripts, and one server that serves both had two owners of the path.

The path is in every row that refers to a file, `ref.url`, as it was when the row
was written. So do one of two things in this upgrade:

- **Keep the path**, which asks nothing of the rows:

  ```yaml
  assets:
    path: /assets/
  ```

  and tell the clients, whose default moved too:
  `new AssetClient({ path: '/assets/', ... })`, and
  `assetclient.New(addr, assetclient.WithPath("/assets/"))`.
- **Move, and write the rows again.** A write through the gate of the file a row
  holds claims it anew and writes the URL it has now:

  ```go
  s.Walled.Robot().Patch(ctx, app.RobotPatchRequest_builder{
  	Ref:              ref,
  	Manual:           v.GetManual(),
  	DateUpdatedForce: z.Ptr(true),
  }.Build())
  ```

  for every file field of every row, by a caller who may write it. A `stamped`
  field is set by no request, so the layer of yours that sets it does this. Pages
  open with the old rows ask at the old path until they read the rows anew.

**Do neither and every picture and link a row wrote before is broken**: the rows
read as they did, their `ref.url` begins `/assets/`, and nothing is served
there. New uploads work, so it is only the old files that are missing. No file is
lost: `pd.AssetRefs` and `pd.AssetErase` read the tenant and the digest, not the
path, and count an old row's file as referred to.

What else names the path: a proxy's rule for it, an access log's filter, a
Content-Security-Policy, and a body limit set on it.

## An upload to a bucket does not fall back to the server

**It applies to you** if your app keeps its files in a store that signs uploads:
flob's `S3Stores`, handed to `c.Assets.On`. A directory, a database and memory
are as they were.

An ask that the bucket would not sign was answered with the server's own upload
path, and the bytes went through the server with nothing said. It is refused:

- **`serve` does not start** on a bucket that refuses flob's probe, with

  ```
  assets: the file store can take an upload straight from a client and will not (presigned upload unavailable: s3 probe checksum: PUT probe/checksum: 403 Forbidden: ...); ...
  ```

  Most often the server's credential has no right to `probe/`: give it one to
  write and delete there, beside `blob/`, `refs/`, `trash/` and `up/`
  ([the list](guide/files.md#2-turning-it-on)). A bucket that does not answer is
  logged and served.
- **While it serves**, the ask is `FailedPrecondition` for the reason
  `NO_DIRECT_UPLOAD`, with the cause on the log at `ERROR`; or `Unavailable`,
  with a delay, where the bucket did not answer.
- **To have the uploads through the server**, as they were, write
  `assets.upload_through_server: true`. A server on
  `S3Config{DirectAdd: flob.S3DirectAddNever}` needs it to start.

A `serve` of yours asks this in `s.Assets.Check(ctx)`, which `pd new` wrote only
where `db.migrate` is off. Call it after `Migrate` too:

```go
if c.Db.Migrate {
	if err := Migrate(ctx, s); err != nil {
		return err
	}
	if err := s.Assets.Check(ctx); err != nil {
		return err
	}
}
```

Also of a bucket:

- **Erasing a file deletes the tenant's unclaimed upload of it**, and
  `s.Assets.Empty` all of the tenant's, so the credential needs the right to
  delete under `up/` (`s3:DeleteObject`): without it `Erase` fails. That is flob's
  own `Erase`, so an app that calls flob directly, and not payday's file store,
  needs it too, also where nothing was ever uploaded there.
- **A file over 5 GiB** is refused at the ask, `TOO_LARGE`.
- **A 412 from the bucket** is a refusal in both file clients, not an upload done.
  Nothing payday signs is answered so.
- **Stores of your own** that implement `flob.NamespaceUploader` need its
  `DropUploads`.

`asset.IsAsset` is not exported. A generated gate does not call it; code of yours
that did compares `fd.Message().FullName()` with `payday.Asset`.

## `pd gen --check` writes nothing, and `-o json` is not an app's to replace

**It applies to you** if a script relies on `go tool pd gen --check` leaving the
tree in step; or if your CLI calls `pdcmd.NewIn`, or gives `pdcmd.Options` a
`Printers` or a `Default`.

- **`pd gen --check` leaves the tree as it found it.** A script that ran it and
  then committed or built what it had written finds nothing written: run `go
  tool pd gen` (with `--ts` for a page) there, and keep `--check` where the
  answer is all that is wanted. It fails every time until somebody generates,
  not only the first, and it names `buf.lock` when a generation would write it.
- **`pdcmd.NewIn` answers with an error too**, as `pdcmd.New` does, which the
  compiler says: `t, err := pdcmd.NewIn(to, "app")`.
- **`Printers` may not hold `json`, `protojson`, `prototext` or `name`.** `New`
  and `NewIn` refuse it, so every command that needs the tree stops with the
  sentence. Give the format a name of its own, and make it the `Default` if it
  is what a person should see. A `pretty`, `table` or `wide` of yours is still
  used, and now also where it is the default and nobody typed `-o`.
- **A `Default` that is no format is refused** the same way, where it printed
  `prototext`. Write one `-o` takes, or a name in `Printers`.

An entity of yours with a repeated message field called `items` is printed as
the entity by `pretty`, `table`, `wide` and `name`, and not as its items: a
script that read the items of one there reads `.items` of `-o json`. That says
no `items` for an entity that has none, as it does of any other empty list.

## A store says which payday migrated it, and a server asks before it serves

**It applies to you** if your app has a database, which is every app. payday has
a new entity, `StoreMark`, with one row: your app, the number of what payday
stores (`version.Store`, 1), which payday last migrated the store, and when.

1. **Move `buf.lock`, then generate**: `go tool pd upgrade --payday VERSION` does
   both. **In an app with a page, `cd ts && npm ci` first**: the page's generator is
   one of its packages. Without it `pd upgrade --payday` stops before it moves
   anything, "protoc-gen-es is not installed", and `pd gen --ts` writes the Go half,
   leaves `ts/gen` as it was and fails with the same words.
   After a `go get` of your own, run `go tool pd buf dep update` beside
   `buf.yaml` and then `go tool pd gen`; on the old pin that stops at ``cannot find
   `OWN_STORE_MARK` in this scope``. The table `storemark` is in your schema, and
   your next migration makes it -- plan a file for it if you migrate with files.
   An entity of your own called `StoreMark` has to have another name.
2. **Mark the store as you migrate**, if your `cli` is older than this. Rename
   its `Migrate` to `migrate`, and put this in its place:

   ```go
   func Migrate(ctx context.Context, s *cmd.Server) error {
   	return valid.Migrate(ctx, s.Db, s.Dialect, pd.App, func(ctx context.Context) error { return migrate(ctx, s) })
   }
   ```

   With files, what goes inside is your `Apply`
   ([the server guide](guide/server.md#which-payday-the-store-was-migrated-by)).
   A sandbox made by `pd sandbox init` may do the same around its `Create`;
   nothing asks its store.
3. **Ask before serving**, in `serve`, where `db.migrate` is off:
   [`valid.Ready`](#validready-is-every-check-before-serving-in-one-call),
   which asks `valid.Store` first and then the rest, in place of the
   `entschema.Check` there. A command that opens the store and serves nothing asks
   `valid.Store` alone.

   An app with a second binary that serves asks in each: `pd doctor` is content
   with one.
4. **Tell your own code of the table**, where it lists payday's. It has no
   `tenant_id` and its row is no tenant's: a purge, an export or a restore of yours
   that decides for every table says so of `storemark`. A list of the kinds the
   trail holds no lines about, or that are never a fact of the past, has
   `store-mark`, `pd.StoreMarkDomain`. And the generated `Server` interface has a
   `StoreMark()`, which a fake of it written by hand needs too.

**An app with a second database** has a mark in each: wrap the migration of each
in `valid.Migrate`, which fails if what it ran made no `storemark` there, and ask
`valid.Store` of each one that is served without being migrated first. The mark
names the app and not which of its databases it is, so two given the wrong way
round are not refused by it.

`pd doctor` says so of an app that does not call `valid.Migrate`, or calls neither
`valid.Ready` nor `valid.Store`. Without them it migrates and serves as before, and
its store says nothing:
do both in this upgrade, since a store that says nothing is marked with the
number of whichever payday first makes the call, and no step from an earlier
number runs on it. An app whose every server runs `valid.Migrate` before it serves
needs neither `valid.Ready` nor `valid.Store`: the migration refuses a newer
payday's store and another app's, and migrates the rest. `pd doctor` names the missing call there too, and
does not fail for it.

**Migrate each deployment once before it serves this build.** With `db.migrate`
off, `serve` answers

```
this store is not migrated to this build's payday: nothing in it says which payday wrote it (no row in `storemark`). Migrate it before serving: ...
```

A test that makes its tables with `Schema.Create` and then runs `serve` meets
the same: have it call your `Migrate`.

## A refusal says its reason, and some answer another code

**It applies to you** if code of yours, a test, a page or a command line compares
the *message* of a payday refusal, or acts on `ResourceExhausted`, on `429`, or on
`Unavailable` from a `Watch` or a `Listen`. Nothing fails to compile: a
comparison goes on compiling, and the codes in the table arrive as others.

**Compare the reason, not the sentence.** Where one code is several causes payday
says which, as a `google.rpc.ErrorInfo` of the domain `payday`; the list is in
[refusals](guide/errors.md#5-why-when-the-code-is-not-enough):

```go
// before
status.Code(err) == codes.FailedPrecondition &&
	status.Convert(err).Message() == "a test in the patch did not hold"

// after
pderr.ReasonOf(err) == pderr.PatchTestFailed
```

On a page it is `reasonOf(err) === Reason.PatchTestFailed`, from
`@lesomnus/payday/pderr`.

| the refusal | was | is |
| --- | --- | --- |
| one call costs more than a caller may make at once | `ResourceExhausted` | `InvalidArgument`, `CALL_TOO_COSTLY` |
| a `List` for a caller who may read more than `relation.Options.Most`; a set past `relation.DefaultMost` | `ResourceExhausted` | `FailedPrecondition`, `TOO_MANY_READABLE` |
| every slot of an admission policy or a relationship engine is taken | `ResourceExhausted` | `Unavailable` |
| the resource stream's projector has no room now | `ResourceExhausted` | `Unavailable` |
| a `ResourceService/Watch` filter over its evaluation budget | `ResourceExhausted` | `InvalidArgument` |
| more than 100 topics in a notification request | `ResourceExhausted` | `InvalidArgument`, at `topics` |
| `watchnats`: one subscription's interest is more than a connection holds | `ResourceExhausted` | `InvalidArgument` |
| `watchnats`: the connection's subscriptions are used up | `ResourceExhausted` | `Unavailable` |
| `ResourceService/Watch` and `NotificationService/Listen` with no broker | `Unavailable` | `Unimplemented`, `NO_BROKER` |

- **What is left of `ResourceExhausted`** is a rate limit (`RATE_LIMITED`, always
  with a `RetryInfo`), a stream that fell behind (`FELL_BEHIND`: open it again at
  once) and what is too large (`TOO_LARGE`).
- **A client that reopened a `Watch` or a `Listen` on `Unavailable`** for ever,
  against a deployment with `watch.broker: none`, now has a code to stop on.
- **A refused `filters`, `after`, `order` or `select`** has its field path in a
  `BadRequest`, `filters[0].tenant.id` say. A path that was already in the
  sentence may be spelled more exactly there, and an interval that holds nothing
  is refused at its `<field>_until`.
- **The page's write queue** keeps a write the rate limit refused and sends it
  after the delay. A page that sent such a write again itself, on finding it
  refused, has nothing left to do.
- **A search** reports `REASON_TOO_MANY` for `TOO_MANY_READABLE` alone. A `List`
  of your own that answers `ResourceExhausted` for something else now fails the
  search, as any other error of it does.

## An app stops when it is told to, and the stop ends

**It applies to you** if your `cmd/serve.go` stops its servers itself: it calls
`GracefulStop` or `Stop` on a gRPC server, or `Shutdown` or `Close` on an
`http.Server`. `go tool pd doctor` says so and where, of the packages that serve
the app. `cmd/serve.go`, `cli/serve.go`, `cli/telemetry.go` and
`cmd/<name>/main.go` are the app's, so upgrading payday changes none of them,
and nothing fails to compile.

What a stop is held to -- that it ends with a `Watch` open, that a call through
the HTTP listener is answered and not cut, that what was read last is on the
access record, that a loop, a broker or a collector that does not answer holds
nothing up -- is [`payday/serve`](../serve)'s, and true of an app that calls it.
`docker stop` kills ten seconds after it asks, and an app that is still waiting
then does not say what it lost.

In `cmd/<name>/main.go`, take both signals. With `os.Interrupt` alone,
`docker stop` and every orchestrator end the process where it stands:

```go
ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
```

In `cmd/serve.go`, one value, and both ends of a server's life through it:

```go
var Stop serve.Stop

// in Grpc, where it says grpc.NewServer(os...)
g := Stop.NewServer(os...)

// Serve, in place of g.Serve(l) and everything that stops it
return Stop.Serve(ctx, serve.Plane{
	Grpc:   g,
	On:     []net.Listener{l},
	Http:   []serve.Http{{Server: srv, On: []net.Listener{hl}}},
	Access: s.Access,
})
```

- **`Http`** is the `http.Server` you made and the listener you opened, neither
  served yet: `Stop.Serve` does that, over TLS when the server has a
  `TLSConfig`. With no HTTP listener it is nil.
  [The template's](../internal/pdcli/template/cmd/serve.go.tmpl) `listenHttp`
  is what is left of `serveHttp`.
- **`Access`** is the access record's writer, and nil in an app that has none.
- **A second gRPC server** is a second `serve.Plane` in the same call, and an
  HTTP server in front of a gRPC one is in that one's plane.
- **A server `Stop.NewServer` did not make is refused** as `Stop.Serve` begins,
  and the error says which. gRPC takes one tap, and `NewServer` installs it: an
  `InTapHandle` of your own panics there, as gRPC does for any second one.

In `cli/serve.go`:

- `defer cmd.Stop.Close(ctx, s.Close)` where it says `defer s.Close()`. Your
  `Close` stays what it is, and the commands that are not a server go on
  calling it.
- `return cmd.Stop.Beside(ctx, loops, serve)` where it makes an `errgroup` of
  `spin.Run` and `s.Serve`, each now a function of the context;
  [the template's](../internal/pdcli/template/cli/serve.go.tmpl) has the call.
  Whatever else your `errgroup` ran goes in `loops`:

  ```go
  func(ctx context.Context) error {
  	g, ctx := errgroup.WithContext(ctx)
  	g.Go(func() error { return spin.Run(ctx, slices.Values(s.Spin), spin.WithLease(lease)) })
  	g.Go(func() error { return consume(ctx) })
  	return g.Wait()
  },
  ```

In `cli/telemetry.go`, answer `func() { cmd.Stop.Telemetry(ctx, o) }`. Shut down
with the context the signal ended, an exporter gives up its last batch.

**A stop of your own may stay** where `Stop.Serve` does not fit: it waits for the
servers it is handed, and not for a server or a consumer embedded beside them. A
phase in which readiness fails and calls are still taken is `Stop.Drain`, and a
door that is HTTP alone is a `Plane` with no `Grpc`. `pd doctor` goes on naming
the gRPC server such a package stops, and does not fail for it. It asks nothing of
a package that imports
`payday/serve`, and does not see one that stops an `http.Server` and has no gRPC
server, so look for those yourself. Such an app still takes the rest of this
upgrade: [one limiter for calls and
streams](#serverlimit-counts-the-streams-a-caller-opens), and [`valid.Migrate` and
`valid.Store`](#a-store-says-which-payday-migrated-it-and-a-server-asks-before-it-serves).

**A listener that fails while the app is up** ends `Stop.Serve` with its error if
it is gRPC's, or if it is the last one of an app that has HTTP listeners alone. An
HTTP listener that fails beside others is an `ERROR` in the log, `http`, and the
rest goes on. If your app exited there, wrap that listener: where `Accept` answers
an error that is neither `net.ErrClosed` nor temporary, keep it, cancel the context
`Stop.Serve` was given, and answer with it once `Serve` has returned.

**Delete what this replaces**, if you copied it from an earlier template:
`ShutdownGrace` and the constants with it, `refuseOnceStopped`, `Beside`,
`stopGrpc`, `drainHttp`, `CloseWithin`, `TelemetryGrace` and `stopTelemetry`. The
constants are in `payday/serve` under the same names, `cmd.ShutdownLimit` is
`cmd.Stop.Limit()`, and one you had changed is a field:
`serve.Stop{ShutdownGrace: ...}`.

The parts add up to nine and a half seconds, `Stop.Total()`, under the ten
`docker stop` waits before it kills. An app that gives back something else on its
way out, or bounds one of the parts otherwise, keeps the sum there. That is with
the telemetry's queue on, which is the default. With
`sending_queue: {enabled: false}` and a collector that does not answer, what is
being answered keeps its five seconds, and the stop is longer by the exporter's
`timeout` for each line it writes, ten seconds where nothing says otherwise: set
that to what the stop can wait.

Two things are different while the app is up, or as it stops: a connection to a
gRPC listener has five seconds to finish connecting, where gRPC gives it two
minutes; and an app with a page open takes the whole grace to stop, where one
that called `Stop` cut the page and was done.

**How to see that it worked**: start the app, open a page or a `watch` command
on it, and send the process `SIGTERM`. It exits within about five seconds, with
status 0; the log says `stopping:` as it begins and once more that the grace ran
out; and a read answered just before the signal is a row of the access record.
With nothing open it is gone at once, and says only that it began. `pd doctor`
no longer names it. What a stop does is in
[the server guide](guide/server.md#11-stopping).

## A filter's field has the number of the field it compares, and an order the number its name makes

**It applies to you** if an entity of yours says `list: {by: ...}` or `orders:`,
or if a client of yours filters payday's `Holder`, `Audit`, `Access`, `Event` or
`Fact`. The numbers in the generated `<E>Filter` and `<E>ListOrder` move at the
next `go tool pd gen`: a field of `by` was numbered by its place in the list and
has the number of the entity's field or edge now (`ref` has the key's, 1), and
an order by its place and now by its name. `ref` written first and a `tenant` at
2 written second stay where they were; `HolderFilter.labels` goes from 3 to 7.

**Generate the server and every client together, and deploy them so**: the
page, the command line, and any app that links your generated Go. A binary you
have handed out, a command line somebody downloaded, sends the old numbers until
it is replaced, and so does an app that imports another app's generated client
until it is built with that app's new one: deploy the two together. An agent or a
host of your own that runs for weeks and lists with a filter is such a binary as
well, and may find none of its rows until it is rebuilt and restarted. A client that
sends JSON by the fields' names is not affected. Nothing fails to compile, and a
client generated before asks the server something else:

- by a number no field has now: a filter that says only that is refused,
  `InvalidArgument`, `a filter that names nothing`. One that says more is
  **answered without it**: more rows than were asked for, never past the wall.
- by a number another field has now: that field's filter. A reference to a
  holder read as one to a tenant matches nothing, and the page is empty.
- in a named order: refused, `InvalidArgument`, `order: 1 is not an order this
  list is read in`.

`buf breaking` in your CI refuses the contract once (`FIELD_NO_DELETE`,
`FIELD_SAME_NAME`, `FIELD_SAME_JSON_NAME`, `ENUM_VALUE_NO_DELETE` on
`*_svc.g.proto`): except those files for the one change. Where a number now
belongs to a field of another type it says `FIELD_SAME_TYPE` too, and
`FIELD_SAME_CARDINALITY` where one of the two is a reference or `labels` and the
other is not.

`pd gen` now refuses three entries of `by`: the key (say `{name: "ref"}`), a
field numbered 1000 or above, and one said twice. [The
guide](guide/schema.md#5-list--the-page) has what the numbers keep from here on.

## payday's numbers are refused to an app: a domain outside 7..247, and 100..199 of its entities

**It applies to you** if an entity of your own says a `domain` in `1`..`6` or
`248`..`255`, or if an overlay in `proto/ext/payday/` has a field numbered 100 to
199. `go tool pd gen` refuses each by name.

- **The domain** has to be one in 7..247 that nothing of yours holds. It is in
  every identifier the entity ever issued, so a deployment with rows has to
  issue them again. An entity at 5 or 6 stays there where the app gives payday's
  `Archived` or `Access` another number, [as before](guide/schema.md#when-yours-hold-5-or-6-paydays-archived-and-access).
- **The field** moves to 8..12, 16..99 or from 200. The column is named by the
  field's name and keeps its rows; a client generated before reads the field by
  its old number, so generate them together.

## The outbox has no index of its own

**It applies to you** if a deployment of yours has a database made before this.
`outbox_queue` was the primary key's index a second time, and the schema does
not declare it any more. Nothing has to be done: a migration drops no index and
a server starts over one more than it declares, and until it is dropped each
write to the queue keeps it up for no reader. To drop it, on PostgreSQL:

```sql
DROP INDEX CONCURRENTLY IF EXISTS outbox_queue;
```

An app that writes its migrations as files gets a `DROP INDEX` in the next one.
**Once the index is dropped, the build before this one does not start** where it
checks the database before it serves: its schema still declares the index. To go
back, stop the app and run `CREATE INDEX outbox_queue ON outbox (id);`, on
PostgreSQL or SQLite, or restore the backup, which loses what was written since.
This build starts over the index again.

## The resource stream's projector is made by the walled sink alone

**It applies to you** if `cmd/`, or a test of yours, calls
`pd.ResourceProjector(`. After `go tool pd gen` it does not compile:
`undefined: pd.ResourceProjector`.

Make the projector from the walled sink the served stack stands on, with the
guard you passed before:

```go
// before
resources, err := pd.Resources(s.Watch, pd.ResourceProjector(s.Ent, pd.Wall(), guard))

// after
walled, ok := app.Find[pd.Sink](s.Walled)
if !ok {
	return nil, errors.New("no layer of the stack leads to the walled sink")
}
if walled.Store.Scope == nil {
	return nil, errors.New("the walled sink has no scope: build it with bare.WithScope(pd.Wall())")
}
resources, err := pd.Resources(s.Watch, walled.ResourceProjector(guard))
```

- **The scope is the sink's**, the one given to `bare.WithScope`, and no longer
  an argument. A scope you passed to the function and not to the sink has to go
  on the sink.
- **The relations are asked.** With a `relation.Guard` installed
  (`walled.WithRelations`), the stream now hides what `Get` hides; the function
  asked the Guard nothing, and sent it.
- **Find the sink through the stack**, not in a copy kept beside it: a copy
  without the Guard streams what `Get` hides. `app.Find` finds none behind a
  layer with no `Next` (embed `app.Overlay`), or where the stack stands on a
  pointer to the sink.
- **A projector of yours that wrapped the function** wraps the method.

What the projector does is in [the resource API](guide/resources.md#wire-the-server).

## What payday still did for an earlier payday is gone

**It applies to you** if a schema of yours says `crud` in an `(orm.message)`'s
`rpc`; if your app holds code generated by a payday from before 2026-12-14, its
own or that of another app whose server it runs in its process; if a page, a
command line or a Go program of yours uploads files to a server on a payday from
before 2026-12-11; or if anything of yours names `BatchService`, `pd.Batch`,
`ResourceService`'s `Batch` or `max_batch_`. An app on payday `8afa3355d20d` or
later, whose servers are too, asks nothing.

- **A schema that says `crud`** is refused by buf, with `cannot resolve message
  field name` and no word of what to write; `pd gen` and `pd doctor` no longer
  look for it. Name the verbs: `rpc: {crud: true}` is `rpc: {add: {}, get: {},
  patch: {}, erase: {}}`, and `apply: {}` beside them where something calls an
  `Apply`.
- **Generated code that calls `version.Same`** does not compile, `undefined:
  version.Same`. Run `go tool pd gen`; for another app's, move that app's module
  to its version generated with the payday you move to.
- **An upload to a server that does not know the ask** is refused,
  `InvalidArgument`, where the client used to send it the bytes after all:
  `asset/assetclient` and the commands from this payday on, and
  `@lesomnus/payday/asset` from 0.2.0. Upgrade the server before its clients.
- **The batch**, gone since 2026-11-11: `payday.BatchService`,
  `ResourceService`'s `Batch`, the Go package `batch`, `pd.Batch` and `pdpb`'s
  types for them do not compile, nor does an import of `BatchService` from
  `@lesomnus/payday/pdpb`, from 0.1.5. A client built before is answered
  `Unimplemented`. `server.max_batch_ops` and `server.max_batch_rows` in a
  configuration file are refused, `nothing reads this key`: delete them. Several
  writes that hold or fall together are [an RPC of your
  own](guide/schema.md#an-rpc-of-your-own), whose layer writes the rows in one
  transaction. `pd.Resources` takes the watch and the projector, and no stack,
  driver or guard before them.

## The sandbox's screen and overlay, and the panel, draw in shadow roots

**It applies to you** if your page draws `SandboxScreen` or `SandboxOverlay`
from `@lesomnus/payday/react/sandbox`, or `Devtools` from
`@lesomnus/payday/react/devtools`, or if its code or its tests read the steps
`onBoot` is told, and it moves to `@lesomnus/payday` 0.1.15. `npm ls
@lesomnus/payday` in `ts` says which it has. `go tool pd upgrade` moves a page
below the floor, 0.2.0, to `^0.2.0`, which has this too; `^0.1.14` takes 0.1.15
at the next `npm update`. A page that uses none of these asks nothing, and no
export was taken away or renamed.

**Each of the three draws in an open shadow root**, under an element of its own
in the page: `[data-payday="loading"]`, `[data-payday="overlay"]` and
`[data-payday="devtools"]`. What the page draws is where it was. See [the
guide](guide/client.md#a-loading-screen-and-an-overlay-ready-made).

- **`react-dom` has to be in `ts/package.json`**, at the version of `react`: the
  two modules import it now. It is an optional peer, so npm says nothing when it
  is missing. The page `pd new` writes has it.
- **The page's CSS does not reach them.** A `className` given to the screen or
  the overlay is still on its element, and no rule of the page's matches it.
  Say it in `style`.
- **A test does not find them from `document`**, and neither does
  testing-library's `screen`. Look inside the root:

  ```ts
  const root = document.querySelector('[data-payday="overlay"]')!.shadowRoot!
  within(root.querySelector('div')!).getByRole('button', { name: 'Sandbox' })
  ```

  Playwright's role locators work as they did.
- **The page's own code sees the host, not the control**, in
  `document.activeElement` and in the `target` of an event a listener on
  `document` or `window` is given. A keyboard shortcut that stands aside while
  an input has focus does not stand aside for the panel's until it asks
  `event.composedPath()[0]`.
- **Monaco's stylesheet served from another origin** is one the panel may not
  read, and the editor is drawn without it: pass it as
  [`monaco.cssText`](guide/client.md#an-editor-over-the-document).

**In the panel**, for a test that drives it:

- **A `<select>` is a combobox**: the entity, a `oneof`, an enum. A `change`
  fired on one only searches, and Playwright's `selectOption` fails: click the
  combobox, which has the label the select had, then the `option`. Its `value`
  is the name shown, where an enum's was the number.
- **A cell shows less than it holds**: an identifier its last seven
  characters, a time no offset, a boolean `✓` or `✕`. The whole value is the
  cell's accessible name, so ask for that and not the text; hovering an
  identifier or a time shows it.

**In the sandbox's screen and overlay:**

- **Labels in another language lack three**: `reopening` of the screen's, and
  `openTab` and `openTabHint` of the overlay's. Left out of `labels` they are
  drawn in English. An object typed as the whole `ScreenLabels` or
  `OverlayLabels` does not compile without them, nor does a `Phase` a test
  makes without `startupLog`, which is `[]` where there is nothing to show.
- **The English changed**, for a test that reads it. A start on data kept from
  before says `Reopening the saved sandbox` and not `Starting the server`,
  `startingHint` is another sentence, and `bytes` is laid out in columns, with
  the rate in megabits a second (`Mbps`) where it was megabytes. The count is
  drawn while the module is read and no longer while it compiles.
- **`starting` may carry `reopening`** in what `onBoot` is told: `true` or
  `false` from a `shared` sandbox, absent from a server of the tab's own. An
  assertion that the step equals `{ step: 'starting' }` fails; compare `step`.

`onStartupLog` and `cacheProgress`, new in what `start` takes, ask nothing: left
out, a start is as it was.

## A file is a row's only when its bytes were sent for the row's tenant

**It applies to you** if your app keeps files and any of these is true: a
flow of yours uploads a file under one tenant and writes it on a row of
another -- a caller who sees several tenants, a headquarters' template on its
branches' rows, a test that uploads for one tenant and writes for another;
your deployment keeps its files on S3; or rows of one tenant already hold
files that came from another's upload. An app of one tenant per caller that
uploads for the caller's own tenant asks nothing.

What changed: a claim -- the gate's on a write, `Store.Claim`, a file inside a
column (`asset.ClaimIn`) -- and an ask look only in the namespace of the
tenant they are for, and at that tenant's own upload straight to a bucket.
They no longer take a file the store's pool holds into the namespace by its
digest (flob's `LinkPool`), which let a caller of one tenant who knew a digest
of another's put the file in its own namespace and download it from there,
and told, by which of three answers an ask gave, whether anybody held a digest
and whether a guessed size was right. A digest only another tenant holds is
now, to this tenant, a digest nobody holds: an ask is answered to send the
bytes, and a claim is `FailedPrecondition` at `ref.digest`, `nothing was
uploaded under this digest`, in the same words. A download was already of the
named tenant's namespace alone, and is as it was; which tenant a
caller may name in a file's URL is
[a rule of its own](guide/files.md#which-tenants-files-a-caller-reaches).

- **A flow that uploads under one tenant and writes the row under another**
  is refused at the row's file field. Upload for the row's tenant: the path
  `/files/<tenant>`, `assetclient.Tenant(id)`, `{ tenant }` in
  `@lesomnus/payday/asset`'s `upload`, or `--files-for <tenant>` on the
  command line, whose refusal without it now says so. Or, where your code has
  decided the caller may, copy the file into the row's tenant before the
  write: `s.Assets.Copy(ctx, from, to, digest)`, which links it on a store
  that keeps both tenants in one pool and reads and adds it on one that does
  not. Nothing payday runs calls `Copy` for you.
- **On S3, uploads still go straight to the bucket**, now to
  `up/<namespace>/<algo>/<hex>`, a key of the tenant's own, and a claim of
  that tenant takes the upload into `blob/` and `refs/` (flob's
  `NamespaceUploader`, from flob `e4ec7d9`; payday needs that flob or later).
  For a page, the bucket's CORS has to allow `PUT` with `content-type` and
  `x-amz-checksum-sha256` on `up/` -- `if-none-match` is no longer sent --
  as it allowed it on `blob/`; an IAM policy for the server's own credential
  that names keys grants it `GetObject`, `PutObject` (and the copy it makes
  from `up/` to `blob/`) and `DeleteObject` on `up/`; and a lifecycle rule
  written for uploads that were never claimed, on `blob/`, is for `up/` now,
  and longer than flob's reclaim grace if it should not cut a client off
  between its upload and its write. A rule on `blob/` is now a rule on files
  rows hold. See [files](guide/files.md#2-turning-it-on).
- **An upload signed before the upgrade and not yet written on a row** is in
  `blob/` and no namespace, and no claim takes it any more: the write is
  refused at `ref.digest`, and the client uploads it again before writing the
  row: asked now, the server signs it for `up/`. flob's reclaim removes the bytes left in
  `blob/` once they are older than its grace.
- **Files already linked across tenants stay where they are.** A file a claim
  took from another tenant's upload is in the row's tenant's namespace, and
  the rows that hold it download it as before; nothing is unlinked. There is
  no record of how a file came to a namespace -- uploaded for it, or taken
  from the pool by an earlier payday -- so there is nothing to find them by,
  and a deployment that has to know asks its own rows.
- **Bytes another tenant holds are sent again** for a tenant that does not
  hold them -- the ask no longer answers that the store has them -- and are
  still kept once. The shipped clients need nothing new: they ask, send where
  they are told and write the row, as before, and a page on 0.1.8, which sends
  the bytes without asking, is answered as it was.

Run against a deployment whose callers write rows of other tenants, the
change shows as `FailedPrecondition` at `<field>.ref.digest` on writes that
passed before.

## The sandbox's page is payday's screen and overlay, chosen by `VITE_PAYDAY_SANDBOX`

**It applies to you** if your app has a sandbox (`pd sandbox init`, a
`wasm/main.go`) and its page starts it, or if `VITE_PAYDAY_SANDBOX` is in
`ts/.env.local`. An app with no sandbox, and a page that never starts one,
asks nothing: the `main.tsx` `pd new` writes from now on reaches the app
through a `Backend` and builds without a sandbox as it did.

`pd sandbox init` now writes `ts/src/sandbox-page.tsx` and, where `main.tsx` is
still what `pd new` wrote, changes one line of it, so a page served with
`VITE_PAYDAY_SANDBOX` set runs on the sandbox behind
`@lesomnus/payday/react/sandbox`'s loading screen and corner overlay; see [the
guide](guide/client.md#a-loading-screen-and-an-overlay-ready-made). Two things
change for a page that already has a sandbox:

- **The variable, set at all, puts the page on the sandbox.** It was only the
  mode `sandbox.ts` read. So it goes in `ts/.env.development.local`, which
  `npm run dev` reads and `vite build` does not: left in `.env.local`, a build
  for a real server is a sandbox. `tab` is the sandbox with a server per tab.
- **A new generation takes the page to its root**, not `location.reload()`:
  a URL that names a row from before a reset is a page about nothing. And the
  store's mirror is named for the generation, so a reload after a reset does
  not draw the rows it took away.

Nothing makes a page written before take them, and `pd doctor` does not look.
`pd sandbox init` refuses an app that has a sandbox, so to have them, run `pd
new` and `pd sandbox init` into a scratch directory and take from it:
`ts/src/sandbox-server.ts` and `ts/src/sandbox-page.tsx` as they are; `opts` and
`follow` from `ts/src/sandbox.ts`, with `start` calling `follow`; and from
`ts/src/main.tsx` the `Backend` interface, `direct`, the `backend` line and the
four places `boot` reads it -- the transport, `...b.files`, `b.store(...)` and
`b.panel?.(who)`. [The entry above](#a-sandbox-has-a-descriptor-and-two-doors) has
the packages it needs.

A sandbox page built with `vite build` never ran: the worker was named with
`new URL('./sandbox-worker.ts', import.meta.url)`, which `vite build` inlines
as the file's TypeScript, and the worker's build dropped
`@lesomnus/grpc-dgram/wasm/worker`, whose package said through 0.1.2 that it
has no side effects. The dev server showed neither. The `import worker from
'./sandbox-worker.ts?worker&url'` in `sandbox-server.ts` and the packages' floors
are what a build needs, and `vite.config.ts` needs nothing new.

## `ReadAccess` reads `scp` when there is no `scope`

**It applies to you** if your API reads access tokens with `authoidc.ReadAccess`
and the issuer writes the scopes in an `scp` claim and no `scope` -- Hydra does
by default. Decode one of its access tokens and look. A token with a
`scope` string is read as before, and `scp` beside it is not read.

Before, such a token was read with no scopes, and a mapper like the one in
[the guide](guide/access-tokens.md) granted it nothing. Now `Scope` holds the
`scp` array's words (payday#487). What you may see:

- **A token is granted what its scopes say** where it was granted nothing.
  Read your mapper with the issuer's scope words in mind before upgrading.
- **A token whose `scp` is not an array of scope words is refused** -- a string,
  as Entra writes it, a number, `null`, or an array with an empty, spaced or
  non-string element -- by `ReadAccess` and by the handler that takes access
  tokens, where it was read with no scopes.

An issuer that types its access tokens `JWT`, as Hydra does, is now taken with
`Config.UntypedAccessToken`, and [refused without
it](#an-oidc-id-token-is-refused-as-a-credential-unless-the-app-accepts-it).
See [an issuer that does not type its access tokens](guide/access-tokens.md#an-issuer-that-does-not-type-its-access-tokens).

## A Watch takes a `ref` and nothing beside it

**It applies to you** if a generated `Watch` of yours is called with a filter
that names its row by `ref` and sets another field too -- a tenant, an edge, a
map, a range bound -- or if a page lists by such a filter and counts on it
being live. Search for `Watch(` and for lists whose filters carry a `ref` beside
anything else. A filter of a `ref` alone is answered as before.

The `List` reads every field a filter sets as one more condition, and the
`Watch` read the `ref` alone and dropped the rest, so one filter meant two
things. It is refused now, `InvalidArgument`, naming the lowest-numbered field
set beside the `ref` (payday#494):

```
filters[0]: a watch takes a ref and nothing beside it, and this filter also sets tenant, which only a List applies
```

"Sets" is presence: `0`, `""` or `false` given on purpose is set, and a map or
a list is set when it holds something. It is not a permission -- the `Watch`
reads the row through its `Get` either way -- and the `List` is unchanged.

What you may see:

- **A watch over such a filter ends at once.** Name the rows by `ref` alone; a
  condition beside it is the `List`'s, and a row the condition would have left
  out is one the watch now does not carry.
- **The page package from 0.1.14 does not open one** for such a list, so it is
  current by the re-reads after this client's own writes, as a list over a
  tenant is. At an earlier version it opens a stream that is refused and falls
  back to the same re-reads.
- **Paydirt** carries this rule once its baseline is moved past this payday.

## A list may be filtered by a range of a field it declares

**It applies to you** if you want a generated `List` to answer "rows whose
time, or whose count, is in this interval", or to read your trail by period.
Otherwise nothing is asked: a schema of your own that declares no `range`
generates the same filters as before. `pd gen` writes two fields more on
`AuditFilter`, `date_created_from` (1030) and `date_created_until` (1031) --
payday declares the range on its `Audit` -- and the copy of payday's options
under `ts/gen/payday/` (`Entity.List.range`, which an app's own code does not
read). Its fields 1 to 9 keep their numbers, so a client generated before
sends what it sent and is answered as it was.

**Move your pin of payday's options** with the upgrade: `go tool pd upgrade
--payday` moves `buf.build/payday/payday` in `buf.lock` to its label's newest,
which carries `Entity.List.range` (see [upgrading
payday](guide/upgrading.md#buflock)). Payday's `Audit` says `range:`, so an app
whose pin is older than that option fails its next generation on the copy of
`audit.proto`, and `pd gen` says the pin is behind.

Declare it beside `by`, field by field, as
[the schema guide](guide/schema.md#5-list--the-page) shows:
`range: [{name: "date_created"}]`. The filter gains `date_created_from` and
`date_created_until`, the interval `[from, until)`, numbered `1000 + 2n` and
`1001 + 2n` from the field's number `n`, so no number your filter had moves.
`pd doctor` says when the field is in no index of the entity.

What you may see:

- **A Watch refuses a filter that bounds a range**, `InvalidArgument`, alone
  or beside its `ref`. The page package from 0.1.14 does not open one for a
  list that does; at an earlier version such a list opens a stream that is
  refused, and is current by its re-reads, as a list over a tenant is.
- **A filter whose `from` is not before its `until` is refused**,
  `InvalidArgument`: it can match no row.
- **Paydirt** answers these filters once its baseline is moved past this
  payday; until then, an app served by Paydirt declares no `range`.

## A shared sandbox keeps its files beside its database, not in it

**It applies to you** if your app has a sandbox (`pd sandbox init`, a
`wasm/main.go`) and keeps files. A sandbox that serves none asks nothing, and
a server that is not a sandbox asks nothing: `assets.database` is the
configuration it was.

A kept sandbox's files are in flob's store in the origin's private file
system now, under `files/` in the generation's directory, beside the database
rather than in its tables; see
[what a shared sandbox keeps](client.md#what-a-shared-sandbox-keeps). A reset
still takes a row and its bytes together, because it removes the directory
both are in. `wasm/main.go` from `pd sandbox init` does it; one written before
keeps working as it was -- its files in the database, `assets.database` --
until it changes these lines:

```go
// before
if dir == "" {
	c.AssetStores = flob.NewMemStores()
} else {
	c.Assets = config.AssetsConfig{Database: true}
}

// after
c.AssetStores, err = dbsqlite3wasm.SandboxFiles(ctx, dir)
if err != nil {
	log.Fatal(err)
}
```

and drops the import of `github.com/lesomnus/flob` if nothing else in it uses
it. `SandboxFiles` is memory for an empty `dir`, as before, and otherwise opens
the store, waiting up to two seconds for the last leader's worker to let go of
it. The block that calls `s.Assets.Init` may stay: it makes the tables of a
store that has them, and this one has none. It needs a payday whose `go.mod`
requires flob `v0.0.0-20261212083555-3b99bae74737` or later, the first with
the store.

Nothing is carried over, and nothing has to be: the changed module is a
rebuilt one, which the page starts on a new generation, so the files that
were in the old generation's database go with it.

`Keep.sweep` in `@lesomnus/payday/sandbox` tries again, for up to two
seconds, a generation's directory a just-terminated worker still holds: the
store holds its lock file for as long as its server runs, and a reset sweeps
right after it ends that server. The browser test has not met the hold yet --
the old directory was free by the time the sweep reached it -- so this is for
the run where the browser is slower. A page on `@lesomnus/payday` 0.1.12 or
earlier tries once, and if it met the hold, a reset there would leave the old
generation's directory behind until the next leader starts and removes it;
the data is gone from the page either way.

## What is experimental

These are built and tested here, and payday's owner knows of no app that runs
them. **Experimental** means that one may change, or go away, in a minor
release: what payday promises from v1.0.0 on does not cover it. Nothing else is
different -- none is behind a flag or a build tag. A feature leaves the list
when an app has run it. How far a **supported** feature goes today is another
list, [known limits](limits.md).

| | packages | guide |
| --- | --- | --- |
| **The NATS broker**, `watch.broker: nats` | `watch/watchnats`, `config/brokernats` | [Route live subscriptions with NATS](guide/nats.md) |
| **Checkpoints signed in a device**: a PKCS #11 token, a TPM, Vault's Transit, AWS KMS. A key in a file is not on this list | `trail/trailpkcs11`, `trail/trailtpm`, `trail/trailvault`, `trail/trailawskms`, `config/signerpkcs11`, `config/signertpm`, `config/signervault` | [Keys in a device](runtime.md#keys-in-a-device) |
| **The Rekor witness**, `rekor:`. The other witnesses are not on this list | `trail/witnessrekor`, `config/witnessrekor` | [Witnesses](runtime.md#witnesses) |
| **The archive sealed with a key per tenant**, `audit.keys`. The archive itself, and a tenant's purge, retirement and export, are not on this list | `trail.Keys` in `trail`, `config.AuditKeysConfig` in `config` | [Sealed contents](runtime.md#sealed-contents) |

## What payday's own schema keeps for a client another app generated

An app's Go client -- the package `pd gen` writes beside its schema, the
`*.pb.go`, `*_grpc.pb.go` and `*.g.go` that roster ships as `rstr` -- is
linked by other apps. Their process has one payday, the newest any of its
modules asks for, so the client often runs on a later payday than the one that
generated it. For payday's own schema that holds: **a client generated by an
earlier payday runs unchanged in a process linking a later one** across every
change to it that is kept below. A change that is not kept is entered on this
page, as one that asks an app to upgrade another app first. Until v1.0.0 none
is held back for such a client: an app moves payday together with the apps
whose clients it links.

Payday's own schema is the module in `proto/` -- `payday.proto`, which declares
the options (`(payday.entity)`, `(payday.field)`, `(payday.app)`,
`(payday.method)`, `(payday.event)`, `(payday.notification)`,
`(payday.resource)`), and `proto/payday/*.proto` -- generated into
`github.com/lesomnus/payday/pdpb` and published as `buf.build/payday/payday`.
Not the entities in `schema/payday`: `pd gen` copies those into the app, so
their Go is the app's own and moves when the app generates again.

This is about payday's schema only. What the code `pd gen` writes for a server
relies on in payday's runtime is another matter, held by the generated
`Check` ([upgrading](guide/upgrading.md#4-upgrading-payday)).

### What a client relies on

What a client holds of `pdpb`, and so what "unchanged" covers, is three things.

1. **The Go names it spells.** Generated code names `pdpb`'s types and nothing
   else of it: the type of a field of the app's message (`*pdpb.Asset`), the
   request or answer of an RPC, an enum value an explicit default names. It
   calls no accessor of a `pdpb` type and reads no field. Its import path is
   `github.com/lesomnus/payday/pdpb`.
2. **Its descriptor, resolved when the package initialises.** The descriptor a
   client embeds names each payday file it imports by path, and each payday
   type it uses by full name. protobuf-go resolves a type by its Go type and an
   import by its path, and puts a placeholder where a path is no longer
   registered; whatever builds the descriptors again strictly -- `protodesc`,
   which reflection clients and buf use -- refuses an import that is gone and a
   type that is not in the file imported for it. The options the app's schema
   wrote are in that descriptor as bytes, and the later payday reads them --
   `gate` reads `(payday.method)` off every method it serves -- by the
   extension's number and the option's own field numbers and types.
3. **The wire.** A payday message inside a client's request crosses to another
   process, which links a payday of its own: in binary, and from a page in
   JSON.

### Kept

- A new file, message, enum, enum value, field, oneof, service or RPC in
  payday's own schema, and a new option: a new extension, a new field of an
  option's message.
- A comment, and a name or number newly reserved.

These need no entry here and ask nothing of an app.

### Not kept

- Deleting or renaming a file, message, enum, enum value, field, oneof,
  extension, service or RPC, and moving a type to another file.
- Changing a field's number, type, cardinality or presence, default, JSON name
  or oneof; an RPC's request, answer or streaming; a file's `package` or
  `go_package`.
- Changing an extension's number. buf does not see this one -- it knows an
  extension by its name -- so `TestAnOptionKeepsItsNumber` (`internal/compat`)
  holds every option to its number.
- Changing what payday does with an option a schema already sets: the bytes an
  earlier client carries are read with a meaning they were not written with.
  No check sees this one; it is the review's.

CI's `sqlite` job holds the first two lists with `buf breaking` and buf's `FILE`
rules (`buf.yaml`), against the main before the change: a pull request against
its base, a push to main against the main before it. `FILE` is the strictest of
buf's categories, and each weaker one lets through something listed above:
`PACKAGE` moves a type to another file of the package, which keeps its Go name
and is refused by `protodesc` in a client's descriptor; `WIRE_JSON` and `WIRE`
delete a message, or a field whose number is reserved, which keeps the wire and
takes away a name generated code spells. `TestPaydaysSchemaIsHeldToFile`
(`internal/compat`) keeps `buf.yaml` at `FILE` with nothing excepted.

### When it is not kept

A change that is not kept is made on purpose or not at all. Until v1.0.0 the
clients it breaks are no reason against it; from then on they are. Its pull
request says so in `buf.yaml`'s `breaking.ignore_only`, for that one change,
and enters it here, newest first, naming each file the exception names, in this
form:

> **It applies to you** if your app links the Go client of another app built on
> payday -- roster's `rstr`, say.
>
> **Upgrade that app first**: move it to its version generated with this payday
> or a later one, then move your payday. A client generated before this payday
> (what breaks of it, and where that is seen: the compile, the start, or a
> call).

`TestABreakOfPaydaysSchemaIsEntered` (`internal/compat`) refuses an exception
for a file under `proto/` that no entry here names together with *upgrade that
app first*. The exception comes out of `buf.yaml` once main and the registry's
`dev` both have the change; the entry stays.

The same pull request raises `version.Schema` by one, the number of payday's
own schema: `TestTheSchemaNumberCountsTheBreaks` holds it to one more than the
entries here that say *upgrade that app first*. `pd gen` writes the number into
every client it generates (`payday.stamp.g.go`), and `pd doctor`, in an app
that links a client written at a lower number, says it does not fit and names
the module to upgrade first.

## A rename is moved before the migration looks for it

A migration finds a table, a column and an index each by its name, and drops
none of them. So a store an earlier build made holds what was renamed under its old
name, where the migration does not look, and it makes the new one, empty, beside
it: an entity's table with none of its rows, a column with none of its values,
an index built again from every row. Nothing fails, and the schema check a
server makes before serving passes. On SQLite a table whose index names a
renamed column is made again without the old column at all.

`pd gen` writes what was renamed, for an app's `Migrate` to move first:

| | what it holds | moved by |
| --- | --- | --- |
| `pd.TableRenames` | the table of each entity the schema renamed (`(payday.entity).formerly`) | `rename.Tables` |
| `pd.ColumnRenames` | each column of payday's own entities that payday renamed -- none so far | `rename.Columns` |
| `pd.IndexRenames` | each index stored under another name -- none so far | `rename.Indexes` |

`pd new`'s `Migrate` hands each over, in this order, before anything is made:

```go
if err := rename.Tables(ctx, s.Db, s.Dialect, pd.TableRenames); err != nil {
	return err
}
if err := rename.Columns(ctx, s.Db, s.Dialect, pd.ColumnRenames); err != nil {
	return err
}
if err := rename.Indexes(ctx, s.Db, s.Dialect, pd.IndexRenames); err != nil {
	return err
}
if err := valid.Indexes(ctx, s.Db, s.Dialect, entmigrate.Tables); err != nil {
	return err
}
if err := valid.Columns(ctx, s.Db, s.Dialect, entmigrate.Tables); err != nil {
	return err
}
return entmigrate.NewSchema(s.Drv).Create(ctx)
```

`valid.Columns` is yours to add if your `Migrate` is older than it: `valid.Migrate`
runs what you hand it and does not ask it itself.

All of it is what `valid.Migrate` runs, so a store of another app's or a newer
payday's is refused before anything is moved.

- **The tables first**, because the other two look for a column and an index on
  its table by the name the table has now, and find nothing on one still under
  its old name.
- **Each is the same call on any store**: one an earlier build made, one this
  build made, an empty one, and one it has moved already. What is not there
  under its old name is left alone.
- **A table** moves with its rows: on PostgreSQL with its indexes, its primary
  key, the foreign keys and (on 18) the NOT NULL constraints named after it,
  in one transaction of changes to the catalog; on SQLite renamed in place, its
  old indexes dropped for the migration to make again, while a foreign key keeps
  its name there, which nothing reads. A store holding both tables, the new one
  empty, has the empty one dropped; one with rows in both is refused
  (`rename.ErrBoth`).
- **A column** is renamed with what it holds: one change to the catalog on
  PostgreSQL, the table's definition rewritten in place on SQLite. One a
  migration already added beside the old takes what the old one held wherever
  it is empty, and the old one is dropped.
- **An index** is renamed on PostgreSQL, which builds nothing. SQLite renames
  none, so the old one is dropped and the migration makes the new one.
- **`pd doctor` says so** of an app with a renamed table or column whose own Go
  hands it to nothing.
- **A member of a message a column holds** is in none of the lists: payday
  knows no member's former name. An app that renames a field of such a message
  lists it itself for `rename.Members`, called after `rename.Columns` and
  before `rename.Indexes` ([the server guide](guide/server.md#migrations)).

What else an earlier build wrote down under an entity's old name reads as the
entity. `pdid.Formerly` registers each old word and full name, so `DomainOf`
and `Lookup` answer the entity's domain after what is registered now; the trail
reads a chunk of its archive labelled with an old word as the kind it was --
checked with its rows, cut by its window, and counted under its name now; and
`audit.by.<old word>` goes on configuring the kind, though a file that names one
kind under two of its words is refused where the process comes up.

[The schema guide](guide/schema.md#formerly--when-you-rename-an-entity) is how
to declare a rename.
