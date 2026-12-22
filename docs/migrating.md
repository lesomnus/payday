# Migrating

What an app has to change when payday does, newest first, each entry saying how
to tell whether it applies to you.

Until the first app built on payday launches, payday keeps nothing for an
earlier payday -- a store, a format, a lock, configuration or generated code an
earlier payday made is not carried forward -- and so nothing here says how to
bring one forward. What is entered before then is a change in what payday does
that an app's own code may have leaned on. From that launch on, every change
that asks something of an app is entered here.

One thing is kept already, by the owner's decision of 2026-12-14
(payday#475): payday's own schema, for the Go client another app generated
with an earlier payday.

What holds for every version is below: [what payday's own schema keeps for a
client another app generated](#what-paydays-own-schema-keeps-for-a-client-another-app-generated),
and how a rename is carried.

## The sandbox's screen and overlay, and the panel, draw in shadow roots

**It applies to you** if your page draws `SandboxScreen` or `SandboxOverlay`
from `@lesomnus/payday/react/sandbox`, or `Devtools` from
`@lesomnus/payday/react/devtools`, or if its code or its tests read the steps
`onBoot` is told, and it moves to `@lesomnus/payday` 0.1.15. `npm ls
@lesomnus/payday` in `ts` says which it has. `go tool pd upgrade` does not move
a page that is above the floor, 0.1.8; `^0.1.14` takes 0.1.15 at the next `npm
update`, and `pd new` asks for `^0.1.15` from now on. A page that uses none of
these asks nothing, and no export was taken away or renamed.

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

## An app stops when it is told to, and the stop ends

**It applies to you** if your app was made by `pd new` before this, and its
`cmd/serve.go` and `cmd/<name>/main.go` stop as it wrote them: `main` names
`os.Interrupt` alone, and `Serve` calls `GracefulStop` with nothing beside it.
Both files are the app's, and so are `cli/serve.go` and `cli/telemetry.go`, so
upgrading payday changes none of them.

Four things are wrong with them. `docker stop` and every orchestrator send
`SIGTERM`, which nothing took: the process died where it stood, as PID 1 of an
image too, and what was read in its last second is on no access record. And the
stop Ctrl-C began had no end: it waited for every call, and one `Watch` over
gRPC held the process until it was killed. A call through the HTTP listener was
the other way round, and was cut at once. What came after `Serve` had no end
stated either: a loop that does not look at its context held the process for
good, and the PostgreSQL broker took five seconds more to leave a database that
does not answer. Last, the telemetry was shut down with the context the signal
had ended, and an exporter handed that gives up its last batch: what was logged
and traced in the last second or so never reached a collector. An app that logs
to its console alone lost nothing by it.

In `cmd/<name>/main.go`, take both signals:

```go
ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
```

In `cmd/serve.go`, take these from
[the template](../internal/pdcli/template/cmd/serve.go.tmpl):

- **`ShutdownGrace`** and the constants with it, and **`stopGrpc`**, which cuts
  what is still open when the grace is over: as they are.
- **`Serve`**, in place of yours where you changed nothing in it. Where you did:
  `s.Grpc` is given two options, the tap that refuses a new call once the stop
  has begun, **`refuseOnceStopped`**, as it is, and the time a connection has to
  say something, five seconds where gRPC gives it two minutes, and that while
  the app is up too; `g.Serve` is run beside and not waited for once a stop has
  begun, since it waits for gRPC's `Stop`; the stop is, in this order and under
  one deadline, `l.Close()`, the HTTP listener's, and `stopGrpc`; the access
  record's last write is given `LastWrite`; and all of it, the lines it logs
  too, is done under `context.WithoutCancel(ctx)`. Your `Grpc` has to hand its
  options to `grpc.NewServer`, as the template's does, and gRPC takes one tap:
  an app with an `InTapHandle` already asks both in it. Since 1.86 gRPC asks the
  tap of a page's call too, which is why it lets through what an `http.Server`
  is serving: without that, a call the HTTP listener had taken is refused as the
  app stops.
- **`serveHttp`** answers a `func(context.Context) bool` where it answered a
  `func()`: what stops it, which is **`drainHttp`**, as it is, and says whether
  there was nothing left to cut. Whatever else calls it, a test among them,
  hands it one.
- **A listener of your own** beside these two stops under the same context: one
  that calls into the gRPC server before `stopGrpc`, and any other beside it
  rather than after, or each adds a grace of its own.

In `cli/serve.go`:

- `defer s.CloseWithin(ctx)` where it says `defer s.Close()`. Take
  **`CloseWithin`** from the template's `cmd/serve.go`, as it is: your `Close`
  stays what it is, and the commands that are not a server go on calling it.
- `return cmd.Beside(ctx, ...)` where it makes an `errgroup` of `spin.Run` and
  `s.Serve`. Take **`Beside`** from the template's `cmd/serve.go` and the call
  from [the template's](../internal/pdcli/template/cli/serve.go.tmpl).

In `cli/telemetry.go`, take **`TelemetryGrace`** and **`stopTelemetry`** from
[the template](../internal/pdcli/template/cli/telemetry.go.tmpl), and answer
`func() { stopTelemetry(ctx, o) }`.

The parts add up to nine and a half seconds, under the ten `docker stop` waits
before it kills. An app that gives back something else on its way out, or bounds
one of the parts otherwise, keeps the sum there. That is with the telemetry's
queue on, which is the default. With `sending_queue: {enabled: false}` and a
collector that does not answer, what is being answered keeps its five seconds,
and the stop is longer by the exporter's `timeout` for each line it writes, ten
seconds where nothing says otherwise: set that to what the stop can wait.

**How to see that it worked**: start the app, open a page or a `watch` command
on it, and send the process `SIGTERM`. It exits within about five seconds, with
status 0 where it was 143; the log says `stopping:` as it begins and once more
that the grace ran out; and a read answered just before the signal is a row of
the access record. With nothing open it is gone at once, and says only that it
began. What a stop does is
in [the server guide](guide/server.md#11-stopping).

An app with a page open now takes the whole grace to stop, where Ctrl-C cut the
page and was done.

## A file's path may be held to the caller's tenant

**It applies to you** if your app keeps files and a caller of one tenant must
not download another tenant's files, or upload into its namespace, by naming
it in the path -- and you hold that in an interceptor of your own, or do not
hold it at all. Nothing breaks if not: without the option the handler does
what it did.

`asset.WithTenantRule` is asked once the path's `_` or `@alias` is resolved,
before the store is asked anything: `asset.OwnTenant`, the caller's own tenant
only; `asset.InScope`, the tenants the wall lets the call see;
`asset.ByMethod` for one rule for uploads and another for downloads. A tenant
refused is answered 404, as one that is not there. An interceptor of yours that
read `ref.url` saw `_` and `@alias` unresolved, and can go. A `serve.go` that
`pd new` writes from now on shows the line in `Files`; one made before it is
the app's, and the guide is
[holding the tenant in a path to the caller's](guide/files.md#holding-the-tenant-in-a-path-to-the-callers).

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
named tenant's namespace alone, and is as it was; payday still does not hold
the tenant in a file's URL to the caller's, which is your policy's to say
([files](guide/files.md#6-who-may-the-two-methods)).

- **A flow that uploads under one tenant and writes the row under another**
  is refused at the row's file field. Upload for the row's tenant: the path
  `/assets/<tenant>`, `assetclient.Tenant(id)`, `{ tenant }` in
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
`ts/src/sandbox-page.tsx` as it is; `opts` and `follow` from `ts/src/sandbox.ts`,
with `start` calling `follow`; and from `ts/src/main.tsx` the `Backend`
interface, `direct`, the `backend` line and the three places `boot` reads it
-- the transport, `...b.files` and `b.store(...)`. The page needs
`@lesomnus/payday` 0.1.14, the first with `@lesomnus/payday/react/sandbox`.

A sandbox page built with `vite build` never ran: the worker was named with
`new URL('./sandbox-worker.ts', import.meta.url)`, which `vite build` inlines
as the file's TypeScript, and the worker's build dropped
`@lesomnus/grpc-dgram/wasm/worker`, whose package said through 0.1.2 that it
has no side effects. The dev server showed neither. For a build, take from the
same scratch app the `import worker from './sandbox-worker.ts?worker&url'` in
`sandbox.ts` in place of the `new URL(...)`, and install
`@lesomnus/grpc-dgram` 0.1.3 or later (`cd ts && npm install
@lesomnus/grpc-dgram@^0.1.3`), the first that says that module has side
effects. `vite.config.ts` needs nothing new. `pd doctor` names a page below
0.1.3.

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
  non-string element -- by `ReadAccess` and by the handler `Config.AccessToken`
  makes, where it was read with no scopes.

An issuer that types its access tokens `JWT`, as Hydra does, is now taken with
`Config.UntypedAccessToken`; nothing is asked of an app that does not set it.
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
which carries `Entity.List.range` (see [`pd upgrade --payday` moves
`buf.lock`](#pd-upgrade---payday-moves-buflock)). Payday's `Audit` says
`range:`, so an app whose pin is older than that option fails its next
generation on the copy of `audit.proto`, and `pd gen` says the pin is behind.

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

## The trail is listed by `action`, `domain`, `trace_id` and `caller_id`

**It applies to you** if your app reads its trail with `AuditService.List`, in
Go or in a page.

Nothing is to be changed. `pd gen` writes four fields more on `AuditFilter`
(payday#489): `action` at 6, `domain` at 7, `trace_id` at 8 and `caller_id` at
9, each an equality, ANDed within a filter and ORed between filters as the five
before them. The five keep their numbers, so a client generated before -- your
own not yet regenerated, or another app's linked in -- sends what it sent and
is answered as it was: a field it does not know is a condition it does not set.
Regenerate (`pd gen`, and `--ts` for a page) to ask by the four. What they
answer, and what a read with no wall costs by one, is in
[the permissions guide](guide/permissions.md#8-the-audit-trail).

Two things to know before asking. A field a filter sets is a condition even at
its zero -- `domain: 0` is the lines about no object and an empty `trace_id`
the untraced ones -- so a filter narrows by every field it sets, whatever the
value. And a direct call's line has no `caller_id`: no filter on one matches
it.

## A call's access record is one app's, as its frame is

**It applies to you** if your app links another payday app into its process
and calls that app's servers in Go -- its `Walled`, its `Ungated`, a layer of
it, a service of it written by hand -- from code that can be serving a request
of yours. shale and loft call roster's. Otherwise nothing is asked.

Nothing is to be changed, and nothing is generated differently: no `pd gen`.
What your request carries for your app besides its frame -- the access
record's call, the reason its caller gave, what a layer said the write
concerns, what it wrote for the watch and for search -- is your app's, and the
other app's servers read your call with none of it, as they read your frame
as none; see [a call is one app's](guide/packages.md#a-call-is-one-apps).
`auth.Interceptor` says which app serves each call it lets through, and the
stacks `pd.GateBuild()` and `pd.AuditBuild()` build read that; `frame.Without`
takes all of it off as well as the frame.

What you may see:

- **Your access record** says what your call showed and wrote, whatever the
  other app did on the way. What the other app wrote is on its trail, made by
  nobody, and on no access record: say on your call what you show of it
  (`access.Saw`), as for anything no `personal` declaration of yours
  describes.
- **The other app's access record** has no rows of your calls.
- **The other app's trail** does not say your caller's reason, nor what a
  layer of yours said a write concerns. Say what it should on the context you
  call it with, after `frame.Without`: `audit.Because(frame.Without(ctx), ...)`.
- **A helper of your own** that called the other app with a context of its own
  making, to leave all of this behind (`unframed` in loft), may become
  `frame.Without(ctx)`, which keeps the cancellation, the logger and the
  trace too.
- **Code of your app's own** that the other app's context can reach without
  passing through one of your stacks, and that writes through your sink,
  enters with `frame.For(ctx, pd.App)`, as the stacks do.

## A terminal signs in through the issuer with `authoidc.Terminal`

**It applies to you** if your app's command line signs in through an OIDC
issuer with code of its own -- a loopback listener or a device-code poll, a
file the tokens are kept in, a refresh, a revocation on logout.

Nothing breaks and nothing is to be changed. What you may delete: that code,
for an `authoidc.TerminalConfig` in your configuration, `pdcmd.NewCmdLogin` and
`pdcmd.NewCmdLogout` on your root, and `Terminal.Credentials()` on the
connection your `pdcmd.Connector` dials; see [signing a terminal in through the
issuer](guide/signing-in.md#signing-a-terminal-in-through-the-issuer). A
terminal login the app approves itself, rather than the issuer, is not this and
stays.

What it does that yours may not, and which a person signing in may meet: the
login file is `<user config dir>/<app>/login.json` unless `file` says another,
so a login kept elsewhere is not found and the person signs in once more; a
file another user can read, or a link or anything but a regular file at the
path, is refused rather than used; the client is a public
one with `http://127.0.0.1/callback` and `http://[::1]/callback` as redirects;
and what is presented to the API is the access token, never the ID token, so an
API that took the ID token takes `Config.AccessToken` instead.

## A page signs in through the issuer with `authoidc.Page`

**It applies to you** if your app signs a browser in through an OIDC issuer
with handlers of its own -- a login that redirects to the issuer, a callback
that exchanges the code, a logout that sends the browser to the issuer's
end-session endpoint -- or keeps a fake issuer for its tests.

Nothing breaks and nothing is to be changed. What you may delete: the three
handlers and what they carry (the state cookie, the nonce, the PKCE verifier,
the client secret in the header, the ID token kept for `id_token_hint`), for
an `authoidc.PageConfig` in your configuration, `authoidc.NewPage` and
`page.Mount` -- with `WithPageSession` for who `sub` is in your rows and
`WithAuthParams` for anything you add to the authorization request, such as
`connection=`; see [signing a page in through the issuer](guide/signing-in.md#signing-a-page-in-through-the-issuer).
And your test issuer, for `auth/authoidc/oidctest`
([testing §11](guide/testing.md#11-an-issuer-for-a-test)).

If your app shares its issuer with other apps, pass `WithPageSession`: without
it, everybody the issuer signs in is served as their `sub` with the whole
grant.

What it does that a hand-written one may not have, and which a page of yours
may meet: the routes are `/oidc/...` unless `path` says another, so a link to
`/sso/login` either moves or the path is configured; the sign-out is a POST
from the app's own origin, so a link that signed out by GET becomes a form; the
flow's cookie is `__Host-pd_oidc`, sealed under a key drawn from the client's
secret, so it is a confidential client; it is one per browser, so a sign-in
begun in a second tab ends the first's; and a response without `iss` from an
issuer that announces it is refused.

## `Check` says whose generated code is behind, and what to upgrade first

**It applies to you** if your app runs another app's server in its process --
shale and loft run roster's -- or matches the words of the error `NewSink` or
`Check` answers. Code that reads it with `errors.Is(err, version.ErrStale)`
asks nothing.

`pd gen` writes `Check` to call `version.SameIn(Payday, "<its package>")`
where it called `version.Same(Payday)`. The rule is the one it was: a binary
whose payday is not the one that generated the package is refused, and
nothing is said where either side cannot be named -- a checkout, a `replace`,
a workspace. What changes is the words, which name the package, both paydays
and what moves first:

```
this was generated by a different payday than the one linked in: github.com/lesomnus/roster/server/pd was generated by payday v0.0.0-20261201000000-aaaaaaaaaaaa, and this binary links payday v0.0.0-20261214000000-cccccccccccc -- it is github.com/lesomnus/roster's (v0.1.3): upgrade github.com/lesomnus/roster first, to a version of it generated with payday v0.0.0-20261214000000-cccccccccccc
```

The app's own package says `go tool pd gen`; another module's generated by a
later payday than the one linked says to move payday to that one; a module
under a `replace` says to generate it again where the replace points. Code
generated before this calls `version.Same` still, and says `run pd gen` as
before. Nothing in your code is to be changed; `pd gen` writes the new call.

## A frame is one app's

**It applies to you** if your app builds its authentication chain with
`auth.Interceptor`, `auth.InterceptorUnary` or `auth.InterceptorStream` --
every app `pd new` wrote does, in `cmd/serve.go` and the sandbox's
`wasm/main.go` -- and it does not compile until it is told which app it
serves:

```go
WithUnary(auth.InterceptorUnary(pd.App, h, Resolver(s.Ungated), s.Public)).
WithStream(auth.InterceptorStream(pd.App, h, Resolver(s.Ungated), s.Public)).
```

`pd.App` is generated: the app's proto package, the name `pdcmd.NewIn` takes.
Run `pd gen` first. An empty app panics as the chain is built.

What changes, for an app with one payday app in its process: nothing it can
see. Every frame its chain makes says it is of the app (`frame.Frame.App`),
and its stacks read their own frames as before. For one that links another
payday app into its process (`docs/guide/packages.md` §3):

- A stack built with `pd.GateBuild()` or `pd.AuditBuild()` reads a frame of
  another app as no frame, so a handler of yours that calls the other app's
  `Walled` or `Ungated` with its own `ctx` calls it as nobody; see
  [a frame is one app's](guide/packages.md#a-frame-is-one-apps). A helper that
  took the frame off before such a call (`unframed` in loft and shale) is no
  longer needed for a call into those stacks. It is still needed -- as
  `frame.Without` -- for a call into code of the other app that reads the
  frame without passing through one: a hand-written service, its policy, its
  resolver.
- A call that reaches your chain with a frame another app's chain made is
  served as nobody: a public method as nobody, any other refused with
  `Unauthenticated`. The credential in its context is not read.
- A frame built by hand (`frame.New`, `frame.Into`) records no app, and is
  read as it is by any app, as every frame was. Nothing is asked of a test or
  of code that builds one; code that builds one for its own app and then calls
  the other app's servers calls them with `frame.Without(ctx)`.

## An embedded app is called without the caller's frame

**It applies to you** if your app links another payday app into its process
and calls that app's servers in Go -- its `Walled`, its `Ungated`, a layer of
it -- from code that can be serving a request of yours. Otherwise nothing is
asked.

Such a call is made with `frame.Without(ctx)`: the context with the frame of
your request taken off and the rest -- deadline, cancellation, values -- kept,
all but what is your call's besides its frame ([a call's access record is one
app's](#a-calls-access-record-is-one-apps-as-its-frame-is)).
Made with `ctx` itself, the embedded app reads your request's frame as one of
its own, and acts as the person signed in to your app; see
[a frame is one app's](guide/packages.md#a-frame-is-one-apps).
A helper of your own that does this -- a context made from
`context.Background()` with the deadline carried over -- can become
`frame.Without`, which also keeps the cancellation and the values that are
not your call's.

## A call says which credential it came with

**It applies to you** if your app is an identity store that answers
`TokenService/Introspect` or keeps a `TokenStore`, keeps sessions in an
`authsession.Store` of its own, or has a handler that would name the
credential a call came with. Otherwise nothing is asked: the change only adds.

`TokenIntrospectResponse` has `credential_id` (bytes, optional),
`auth.Identity` has `CredentialId` and the frame answers it as
`frame.Frame.CredentialId()`: the identifier of the store's row for the key,
the delegation or the session the call was made with, carried as it came and
read by nothing payday has. In a represented call it is the caller's. See
[which credential a call came with](guide/permissions.md#which-credential-a-call-came-with).

- **A store answering `Introspect`** (roster, say) fills it to be read: set
  `Identity.CredentialId` to the row's identifier -- the key's, not the
  token's, and nothing made from the token -- in what it hands
  `auth.Introspection`, or `CredentialId` in a message it builds itself. One
  that does not answers what it answered before, and the apps in front of it
  read nil.
- **An `authsession.Store` of your own** keeps `Session.CredentialId` as it
  keeps the rest and answers it from `Get`; `Mint` fills it with a fresh UUID
  when the session has none, and a table may make it the row's identifier. A
  store that drops it is a session whose calls carry none. `MemStore` and
  `Sealed` keep it; a cookie sealed before this carries none.
- **A handler** reads `frame.Must(ctx).CredentialId()`. Like the token's
  scope it is the credential's and not the person's: keep none of it in
  anything kept by `frame.Actor`.

## `pd gen` stamps a client, and `pd doctor` says whether another app's generated code fits

**It applies to you** if your app links Go code another app generated with
payday -- its client, as an app calling roster links `rstr`, or its server --
or if another app links yours.

`pd gen` writes one more file into each Go package of the schema,
`payday.stamp.g.go`: the payday that generated it, and the number of payday's
own schema it was generated against (`version.Schema`). Two unexported
constants; nothing reads them at run time. Commit it with the rest -- `pd gen
--check` asks for it.

`pd doctor` reads, for each package another app generated that your app builds
with, whether it fits the payday your app links, and names the module to
upgrade first when it does not:

- **Another app's server** fits only the payday that generated it, which its
  `NewSink` refuses otherwise ([upgrading](guide/upgrading.md#4-upgrading-payday)).
  Nothing is said of it while your payday is replaced or in a workspace,
  where `Check` says nothing either.
- **Another app's client** fits any payday at the schema number it was written
  at ([what payday's own schema keeps](#what-paydays-own-schema-keeps-for-a-client-another-app-generated)).
  One generated before this payday has no stamp, and is reported as one whose
  fit cannot be told until that app generates with this payday or a later one.

Nothing in your code is to be changed.

## A row's version is read under the lock its write takes

**It applies to you** if your app runs on PostgreSQL and has an entity with a
version field that another entity refers to by an edge -- payday's own
`Tenant`, which every row of a tenant refers to, among them. On SQLite, or
with no such pair, nothing is asked.

A `Patch`, an `Apply` and a soft `Erase` of a versioned row read its version
under `FOR NO KEY UPDATE`, the lock their `UPDATE` takes anyway; see
[what a version orders](guide/schema.md#what-a-version-orders-and-what-it-does-not).
A transaction that has added a row referring to it does not hold such a write
up, and two transactions that each add a row referring to it and then each
write it both commit, one after the other, unless the write changes a column
under a unique index that is not partial or its recorders ask for the row as
it was. The payday before this one read the version under `FOR UPDATE`, under
which those two were `deadlock detected` (40P01) every time.

Nothing in your code is to be changed. It needs a payday whose `go.mod`
requires `github.com/protobuf-orm/protoc-gen-orm-ent`
`v0.0.0-20261214031950-348288ed9ecf` or later, and `pd gen` run again.

## A route's Internal status over a cause is logged as a call's is

**It applies to you** if a log query or alert of yours matches
`asset: the file store failed`, or code of yours compares the error
`webcall.Call` answers with `==`. Code that reads it with `status.Code`,
`errors.Is` or `errors.As` asks nothing.

`webcall.Refuse` and `webcall.StatusOf` log the cause beneath an `Internal`
status once at `ERROR`, as the gRPC chain does
([what a handler's error becomes](guide/server.md#what-a-handlers-error-becomes)):
`answered Internal over a cause its words do not say`, the cause under `err`.
A file route's store failure is that line, where it was
`asset: the file store failed`. An error `webcall.Call` answers whose cause
the chain said already is handed back wrapped, so that it is not said twice:
the same status, the same words, and the same error beneath for `errors.Is`
and `errors.As`, but not `==` to the error the handler returned.

## A name is resolved within the wall by the server behind, for every verb

**It applies to you** if an entity of yours is named through another row -- a
unique index over an edge, such as a slug through its tenant -- and a layer of
yours behind the gate reads, counts or refuses the `Get`s it is called with, or
you serve a walled sink with no gate in front. Otherwise nothing is asked.

The server behind resolves a reference by name within the scope it is built
with: the row and every row the name goes through, each narrowed by its own
entity's scope (`bare.<Entity>PickWithin`), in a `Get`, an `Erase`, a `Patch`
and an `Apply` alike. A name through a row the caller cannot see is a name of
no row, answered as a name nobody has is answered. So:

- The gate reads nothing for a call's own name. A `Patch` or an `Apply` by
  name calls no `Get` of the rows the name goes through on the layers behind
  the gate, and the relations are asked about the call's own row only, as
  ever. An entity whose only question at the gate was its name -- no edge that
  moves, no file, not a holder -- has no `Patch` or `Apply` of the gate's.
- A walled sink with no gate in front answers a write by a name through
  another tenant as the gated stack does: as a name nobody has. A write of
  yours through such a sink needs no read of its own for it.
- `seen.Walled` is gone: nothing asks it. `seen.Visible` is the one question
  a transaction remembers.

Nothing in your code is to be changed unless it called `seen.Walled`. It
needs a payday whose `go.mod` requires
`github.com/protobuf-orm/protoc-gen-orm-ent`
`v0.0.0-20261213143016-d9c87bb622ec` or later, and `pd gen` run again.

## A row's version never goes back

**It applies to you** if your app has an entity with a version field
(`date_updated`, `(orm.field).version`) and something of yours compares two
versions of a row, or relies on a write stamping exactly what its clock says
-- a test with `bare.WithClock`, most often. An app that only hands a version
back in a `Patch` or an `Apply` asks nothing.

A `Patch`, an `Apply` and a soft `Erase` stamp the later of the clock and a
microsecond past the version the row holds, read under the write's own lock
(`FOR NO KEY UPDATE` on PostgreSQL); see [what a version orders](guide/schema.md#what-a-version-orders-and-what-it-does-not).
What changes for code that leaned on the clock alone:

- A write from a clock behind the row's version, or in the same microsecond
  as the last write, stamps a microsecond past the version, not the clock. A
  test that hands in a constant clock and expects each write to stamp it
  expects the step instead, or moves its clock.
- A soft `Erase` stamps its erased field with the same time as the version,
  so with a clock that has not moved since the last write, both are a
  microsecond past it.
- A version a row held is never the one it holds again, so a checked write
  naming one read two states ago is `FailedPrecondition`, whatever the
  clocks of the writes between.
- A soft `Erase` of a versioned entity is one transaction, and every write of
  a versioned row reads the version first: one statement more each.

Nothing is to be done to the rows: what is stored keeps its shape. It needs a
payday whose `go.mod` requires `github.com/protobuf-orm/protoc-gen-orm-ent`
`v0.0.0-20261213142531-731c971faae4` or later, and `pd gen` run again.

## A recorder's failure answers fixed words

**It applies to you** if code of yours reads the words of the error a write
answers when a recorder fails -- the trail, the outbox, the access record, or
one of yours -- a test that compares them most often. Code that reads the code,
or reaches the recorder's error with `errors.As` or `errors.Is`, asks nothing.

The words are *record the write by <the RPC>*, and nothing of what the
recorder said: that is the store's, and not the caller's to read. The code is
what it was -- `Internal`, or `Canceled` or `DeadlineExceeded` for a call
whose context ended -- and in the same process the error still unwraps to the
recorder's. The recorder's error is on the server's log: an `Internal` status
that keeps an error beneath its words is logged once, at `ERROR`, as
`answered Internal over a cause its words do not say`, with the cause under
`err` ([what a handler's error becomes](guide/server.md#what-a-handlers-error-becomes)).
A test that held the words with the cause in them holds the fixed words, or
the code, and reads the cause with `errors.As`.

It needs a payday whose `go.mod` requires
`github.com/protobuf-orm/protoc-gen-orm-ent`
`v0.0.0-20261213142531-731c971faae4` or later, and `pd gen` run again.

## A search queue is wired with `pd.NewSearcher`

**It applies to you** if your app keeps a search queue
(`option (payday.app) = {search: {queue: N}}`). An app that declares a search
and no queue, or none, asks nothing: it hands `pd.Search` nil as before.

`pd gen` writes `pd.NewSearcher` and `pd.Searcher` for an app that keeps a
queue: the engine the `search` block names and everything decided from it,
made in one place ([the search guide](guide/search.md#in-servego)). The
functions it is made of -- `pd.SearchRecorder`, `pd.SearchQueue`,
`pd.SearchRows`, `pd.Search` -- stay, so a `serve.go` wired by hand keeps
building and serving. `pd doctor` no longer checks the hand-built
`search.Indexer`, `search.Unkept` and `search.Fresh` piece by piece; it asks
for `pd.NewSearcher`, and for its `Recorder()` and `Loops`. To move:

```go
// before, in Build
engine, err := c.Search.Build(ctx)
if err != nil { /* … */ }
content.Search = engine != nil
rec := bare.Recorders{pd.Recorder(content), pd.SearchRecorder(content), /* … */}
// …
if engine != nil {
	s.Index = &search.Indexer{Queue: pd.SearchQueue(client), Rows: pd.SearchRows(client), Engine: engine, Shape: search.ShapeOf(pd.SearchNames), Log: log.From(ctx)}
	s.Spin = append(s.Spin, s.Index)
	s.Fresh = &search.Fresh{Indexer: *s.Index}
} else {
	s.Spin = append(s.Spin, search.Unkept{Queue: pd.SearchQueue(client), Log: log.From(ctx)})
}
// …
if s.Index != nil {
	s.Index.Lease = p.Lease
}

// in Grpc
var fresh []grpc.UnaryServerInterceptor
if s.Fresh != nil {
	fresh = append(fresh, s.Fresh.Unary())
}
// … WithUnary(fresh...) …

// in Resources
searching, err := pd.Search(s.Walled, guard, s.searchEngine)
if err != nil { /* … */ }
searching.Log = log.From(ctx)
return pd.Resources(s.Watch, walled.ResourceProjector(guard), resource.WithGuard(guard), resource.WithSearch(searching))
```

```go
// after, in Build
searcher, err := pd.NewSearcher(ctx, c.Search, client, &content)
if err != nil { /* … */ }
rec := bare.Recorders{pd.Recorder(content), searcher.Recorder(), /* … */}
// … once the lease is known
s.Spin = append(s.Spin, searcher.Loops(p.Lease)...)

// in Grpc
// … WithUnary(searcher.Unary()...) …

// in Resources
searched, err := searcher.Search(ctx, s.Walled, guard)
if err != nil { /* … */ }
return pd.Resources(s.Watch, walled.ResourceProjector(guard), resource.WithGuard(guard), searched)
```

Keep the searcher where `Grpc` and `Resources` reach it -- a field of
`Server`; the test app embeds `*pd.Searcher`, so `s.Index` and `s.Fresh` are
still there for what read them -- and delete the `Index`, `Fresh` and engine
fields the hand wiring kept.

## A delegated call is held to `Covers` for every method

**It applies to you** if your app has a `Presence` verifier that marks a frame
`Delegated` ([representing](guide/representing.md#let-a-delegation-be-an-agents-whole-authority)).
One that never sets `Delegated` asks nothing.

`gate.Decide` asks `frame.Frame.Covers` of every method it decides for a
delegated call -- the method gRPC dispatched, unary or stream, the file
methods `/payday.AssetService/Upload` and `/Download` included -- as it does
of the per-type reads of `ResourceService/Watch` and `Search`. A
method `Covers` does not cover is refused, `PermissionDenied`, before the
policy is asked; a verifier that sets no `Covers` has every call it lets in
refused.

A verifier that sets `Covers` from the delegation's own list keeps working.
The check it made of `c.Method` against the same list can go:

```go
// before
if !delegation.Covers(c.Method) {
	return nil, status.Error(codes.PermissionDenied, "not delegated")
}
...
person.Covers = delegation.Covers

// after
person.Covers = delegation.Covers
```

A verifier that held the method itself and set no `Covers` sets it now, to
the same list, or every delegated call is refused. A `Covers` that named only
the reads made under other names -- a type's `Get` or `List` -- names the
methods the agent calls as well: `ResourceService/Watch` or `Search`, and each
entity method it is delegated.

## The gate clears what a field declared `secret` holds

**It applies to you** if your schema declares a field
`(payday.field) = {secret: true}`, or a layer of yours is stacked above
`pd.SecretBuild()` and beneath `pd.GateBuild()`.

**Nothing to do.** `pd.NewGate`, and so `pd.GateBuild()`, puts the Secret
layer directly beneath the gate: every stack with a gate clears a secret out
of whatever it answers, whatever its list of layers names. `pd.SecretBuild()`
may go from a stack with a gate; left in, it clears what is already clear. It
stacks the layer itself, for a stack with no gate that is to clear a secret
all the same. A layer of yours stacked above `pd.SecretBuild()` and beneath
the gate reads a secret as stored, as every layer beneath the Secret layer
does, and what the gate answers is cleared. A stack with no gate -- the one a
deployment does its own work through -- reads a secret as stored. See
[the schema guide](guide/schema.md#a-field-about-a-person).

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

## A page under the sandbox uploads and downloads its files

**It applies to you** if your app has a sandbox (`pd sandbox init`, a
`wasm/main.go`) and keeps files. A sandbox that serves none asks nothing.

The sandbox serves the page the same `asset.Handler` a server serves over
HTTP, on the connection the calls take (payday#447, the third step): a page's
`AssetClient` given `box.assets` -- what `start` from
`@lesomnus/payday/sandbox` answers, from `@lesomnus/payday` 0.1.11 -- uploads,
downloads and asks as against a server, in `tab` and `shared` mode and from any
tab, admitted by the page's own chain as `/payday.AssetService/Upload` and
`/Download`. See [files](guide/files.md#10-from-a-page). A page that wrote its
files with `embed` under the sandbox because nothing else worked may now use
`upload` and `download` there as it does against a server, and read back what
it wrote; `embed` works as it did.

Three things in an app made before it:

- **`cmd/serve.go`** has `Server.Files`, the handler both the listener and the
  sandbox serve. One `pd new` writes from now on has it; one written before
  adds it beside `Http`, and mounts with it:

  ```go
  func (s *Server) Files(ctx context.Context, chain grpc.UnaryServerInterceptor) *asset.Handler {
  	if s.Assets == nil {
  		return nil
  	}

  	return asset.NewHandler(ctx, s.Assets, chain, asset.WithAliases(tenantByAlias(s.Ungated)))
  }
  ```

  ```go
  s.Files(ctx, s.unary).Mount(h.ServeMux)
  ```

- **`wasm/main.go`** serves it. One `pd sandbox init` writes from now on does;
  one written before chains its unary interceptors once, into the value both
  the server and the files go through, passes the bridge by the stream
  interceptors, and registers it:

  ```go
  unary := grpcx.ChainUnary([]grpc.UnaryServerInterceptor{ /* the interceptors it chained */ })
  files := s.Files(ctx, unary)

  srv := drpc.NewServer(gw,
  	drpc.UnaryInterceptor(unary),
  	drpc.ChainStreamInterceptor(asset.SkipBridge( /* the stream interceptors */ )...),
  )
  app.RegisterServer(srv, s.Walled)
  if files != nil {
  	files.RegisterBridge(srv)
  }
  ```

  `asset.Handler.RegisterBridge` and `asset.SkipBridge` exist only in a build
  for `GOOS=js`, so a server with a listener cannot serve the bridge by
  mistake. Without `SkipBridge` the bridge's stream is put to the stream
  interceptors, which authenticate it by a credential it does not carry --
  the request inside it does -- and refuse it; without `RegisterBridge` a
  page's client is refused `unimplemented` with a sentence that names both. Delete `wasm/` and run
  `pd sandbox init` again to have it written whole.
- **The page** gives its `AssetClient` what the sandbox answers in place of
  the server's address, where it chooses the transport:

  ```ts
  const files = new AssetClient({ ...box.assets, headers: { authorization } })
  ```

  A client made with no address -- `new AssetClient()`, what a page under the
  sandbox was told to make -- still refuses an upload and a download, now
  saying to give it `box.assets`.

`pd doctor` does not look for any of it: each one missing fails at the first
upload with a refusal that names what is missing, and an app that keeps no
files has nothing to add. A file's URL still names nothing a browser opens
under the sandbox (`box.assets.baseUrl` is `payday-sandbox:`), so a page shows
a file there by a `blob:` URL of what `download` answers, even where it puts
the URL in an `<img src>` against a server.

## Files go straight to S3, and a row takes a file from wherever the store holds it

**It applies to you** if your app keeps files. What changed (payday#447, the
second step):

- **A claim takes a file from the store's pool.** A digest the row's tenant's
  namespace does not hold, and another namespace does -- uploaded for another
  tenant, or straight to a bucket -- is taken into the row's namespace and
  claimed, where it was `FailedPrecondition` before. Whoever knows the digest
  may write it on a row. A test that expected the refusal for a file of
  another tenant now sees the write pass; `FailedPrecondition` is left for a
  digest the store holds nowhere. flob's memory, directory, database and S3
  stores all take from their pool (`flob.PoolLinker`); a store that does not
  finds only the namespace, as before. `--files-for` is now needed only by a
  caller of no tenant, or on such a store.
- **A client may ask where to send a file.** A `POST` of `application/json`
  with the file's digest and size is answered with the file, where the store
  holds it, or where to send the bytes: a URL the bucket signed, on S3, or the
  server's own upload path. A `POST` of the bytes is answered as it was, on
  every store. The shipped clients ask first -- `assetclient`, `pdcmd`'s
  `"@path"`, and `@lesomnus/payday/asset` from 0.1.11 -- and
  fall back to the bytes when a server before this answers the ask 415. An
  older client against this server sends the bytes, as it always did.
- **`assets.upload_ttl` is new**, five minutes unless written: how long an
  upload URL a bucket signed is good for.
- **A download may ask where the file is**: `Accept: application/json` is
  answered with the URL a signing store signed, rather than a `307` that a
  client follows with its own headers. The shipped clients ask, and fetch the
  bucket with nothing of the app's.
- **A path may name its tenant as `_`** -- the caller's own -- **or `@alias`.**
  `@alias` needs the app's lookup handed to the handler, which `pd new` now
  writes. In `cmd/serve.go`, where the files are mounted:

  ```go
  asset.NewHandler(ctx, s.Assets, s.unary, asset.WithAliases(tenantByAlias(s.Ungated))).Mount(h.ServeMux)
  ```

  and beside `Http`, with `pdid` imported:

  ```go
  func tenantByAlias(s app.Server) func(context.Context, string) (pdid.Id, error) {
  	return func(ctx context.Context, alias string) (pdid.Id, error) {
  		v, err := s.Tenant().Get(ctx, app.TenantGetByAlias(alias))
  		if err != nil {
  			return pdid.Nil, err
  		}

  		return pdid.From(v.GetId())
  	}
  }
  ```

  Without it, `@alias` is 404 as it was, and nothing else changes.
- **On S3 the bucket's CORS** has to allow a page's origin to `PUT` with
  `content-type`, `if-none-match` and `x-amz-checksum-sha256`, and to `GET`;
  see [files](guide/files.md#2-turning-it-on).

Nothing kept moves: the URL a row holds and the namespaces are as they were.

## Files are not taken away, and the digest is the access right

**It applies to you** if your app keeps files (`assets.dir`,
`assets.database`, or a store it hands in). What changed (payday#447):

- **Nothing removes a file nothing refers to.** The loop that compared the
  files with the rows and erased what no row referred to is gone, with the
  inbox an upload waited in. In `cmd/serve.go`, take out the line that puts
  it on the spin list -- it no longer compiles:

  ```go
  s.Spin = append(s.Spin, pd.AssetSweeping(client, s.Assets, c.Assets.Every))
  ```

  Gone from the generated package: `pd.AssetSweeping`, `pd.AssetTidy`,
  `pd.AssetsReferredBy` and `pd.AssetOption`; `pd.AssetErase` takes no
  options. From `asset`: `Sweeping`, `Tidying`, `Store.Sweep`,
  `Store.Compare`, `Store.Tidy`, `Compared`, `Tidied`, `DefaultHold`,
  `DefaultEvery`, `Options.Hold` and `Options.Now`. `pd doctor` no longer asks
  about the loop. Room is reclaimed by the operator with the store's own
  tools: flob's `Reclaim`, a bucket's lifecycle rules. A reclaim takes only
  bytes no namespace holds; a file in a tenant's namespace stays until the app
  erases it.
- **`assets.hold` and `assets.every` are gone.** A configuration that still
  writes either does not load -- `nothing reads this key` -- rather than be
  taken as though files still went; delete the line. `assets.redirect_ttl` is
  new.
- **An upload lands in the namespace its path names** -- the caller's own
  tenant's for none -- and is downloaded by its digest at once. A claim asks
  only that the row's tenant's namespace holds the digest at the size the
  request said. The upload's answer is as it was.
- **The handler no longer holds the tenant in the path to the tenants the
  call sees.** The chain admits a file request as it admits a call -- the
  authentication, the limiter, the policy, the closed methods -- and the
  handler adds nothing: whoever knows a digest and may call
  `/payday.AssetService/Download` downloads the file, whichever tenant's
  namespace it is in. An app that needs access decided file by file builds it:
  a policy or interceptor of its own, which now finds the path -- the tenant
  and the digest -- in the request's `ref.url`, or a route of its own that
  reads the row. See [files](guide/files.md#8-the-limits-which-are-decisions).
- **A download from a store that signs URLs is a redirect.** On S3 an admitted
  `GET` is `307` to the bucket, good for `assets.redirect_ttl`; a client that
  does not follow redirects, or a page whose bucket has no CORS for its
  origin, reads nothing. The clients payday ships follow it.

**Files already kept stay valid.** The URL a row holds is the same shape, the
tenant's namespace is the same, and a file a row refers to is where it was;
nothing moves. What an earlier payday left in an inbox -- an upload not yet
claimed, or a file the loop had moved out -- is no longer read: such an
upload is sent again, and the `inbox-<tenant>` namespaces may be removed by
the operator once nothing on the earlier payday runs.

## A shared sandbox keeps its database, and the page says where

**It applies to you** if your app has a sandbox (`pd sandbox init`, a
`wasm/main.go`) and you use, or mean to use, `mode: 'shared'`. A sandbox in
`tab` mode runs as it did, and asks nothing.

In `shared` the page now starts the server with `PAYDAY_SANDBOX_DIR`, a
directory in the origin's private file system, and the server keeps its
database there (payday#437); see
[what a shared sandbox keeps](client.md#what-a-shared-sandbox-keeps). Three
things in an app made before it:

- **`wasm/main.go`** reads the variable. One `pd sandbox init` writes from now
  on does; one written before keeps its database in memory whatever the page
  says, and a shared sandbox then loses its data at every change of the tab
  running it while the page reports the same generation. The lines to take
  from the template are the DSN and the seed:

  ```go
  dir := os.Getenv(dbsqlite3wasm.SandboxDir)
  dsn, err := dbsqlite3wasm.SandboxDsn(dir)
  // ... Dsn: dsn, and, for a kept database, its files beside it:
  if dir == "" {
  	c.AssetStores = flob.NewMemStores()
  } else {
  	c.Assets = config.AssetsConfig{Database: true}
  }
  // ... after cmd.Build:
  empty, err := dbsqlite3wasm.Empty(ctx, s.Db)
  if empty { /* create the schema, and seed */ }
  if s.Assets != nil { err = s.Assets.Init(ctx) }
  ```

  The import of `config/dbsqlite3wasm` stops being a blank one. Delete
  `wasm/` and run `pd sandbox init` again to have it written whole.
- **`@lesomnus/grpc-dgram` 0.1.1 or later** in `ts/package.json`, the first
  that starts the program with the environment a page hands it. An older one
  drops it in silence. `pd doctor` says so.
- **`ts/src/sandbox.ts`** reloads the page when `state.generation` changes,
  in the one `pd sandbox init` writes from now on: a reset or a rebuilt module
  is data the page kept nothing true about. One written before can add the
  same `watch`.

`Sandbox.reset()` is added and asks nothing. The generation now changes on a
reset and on a module with another validator, and no longer on a change of
leader in `shared`; a page that dropped its local state on every change keeps
working, and drops it less often.

## A sandbox's `sock` may be absent, and tabs may share one server

**It applies to you** if a page reads `sock` off what `start` from
`@lesomnus/payday/sandbox` answers -- to take the instance down, or to dial it
again -- or if your `ts/src/sandbox.ts` (`pd sandbox init`) declares it.

`Sandbox.sock` is `WasmSock | undefined` now (payday#432). A sandbox can be
shared by every tab of an origin (`mode: 'shared'`), and then only the tab
running the server has an instance; in `tab` mode, the default and what every
sandbox so far is, it is always there. A page that used it as a `WasmSock`
checks for `undefined` first, or uses `close()`, which does the right thing in
either mode. A `sandbox.ts` that declares `readonly sock: Instance['sock']`, as
`pd sandbox init` wrote it, needs no change: the type follows.

The rest is added and asks nothing: `state` and `watch` on the sandbox, and
`mode` and `name` on its options. A `sandbox.ts` `pd sandbox init` writes from
now on reads `VITE_PAYDAY_SANDBOX=shared` to share; one written before can pass
`mode` the same way. See
[one server for every tab](guide/client.md#two-people-at-once-one-server-for-every-tab).

## An app may keep its files in its own database

**It applies to you** if you want it: an app that keeps files and would
rather keep them in its database than in a directory. Nothing changes for one
that does not, and `assets.dir` is read as it was.

`assets.database: true` keeps the files in tables beside the app's, in the
database `db:` names, made where the app's are; what it is for and what it
costs is in [files](guide/files.md#2-turning-it-on). A `serve.go` `pd new`
writes from now on opens the store with the database it already opened:

```go
db, dialect, err := c.Db.Open(ctx)
// ...
assets, err = c.Assets.In(db, dialect) // was c.Assets.Store()
```

and `cli.Migrate` makes its tables after the app's:

```go
if err := entmigrate.NewSchema(s.Drv).Create(ctx); err != nil {
	return err
}
if s.Assets != nil {
	return s.Assets.Init(ctx)
}
return nil
```

and `serve`, where it does not migrate, asks for them after its own schema's
check, before `valid.Indexes`:

```go
} else if err := s.Assets.Check(ctx); err != nil {
	return err
} else if err := valid.Indexes(ctx, s.Db, s.Dialect, entmigrate.Tables); err != nil {
```

An app made before it that keeps `c.Assets.Store()` goes on keeping files in
`dir`, and is refused as it starts if its file says `database: true`. With the
`Check`, a `serve` without `db.migrate` on a database whose files' tables were
never made does not start, and says which are missing and that the app's
migration makes them; without it, it starts, and the first upload fails.
`Check` is nil for a directory, a bucket, memory and no store at all.

## A route of an app's own may be served through the chain

**It applies to you** if your app serves an HTTP route of its own that
answers for something the chain decides -- a row's file as an image, a
download that asks the row -- and wired the limiter, the access record or the
policy in front of it by hand, or did not. Nothing breaks if not.

`payday/webcall` runs such a route as a call through the unary chain the gRPC
server runs, `s.unary`: one bucket, one access record, the authentication, the
gate and the closed methods, and what the chain sets with `grpc.SetHeader` on
the response. Name it as the RPC it is another transport of, with that RPC's
own handler, and every rule about the RPC holds for it. The `Http` of a
`serve.go` `pd new` writes from now on says so beside the app's routes; one
made before it is the app's, and the guide is
[a route of your own, as a call](guide/server.md#a-route-of-your-own-as-a-call).

## A page on a named origin may send what payday's handlers take

**It applies to you** if a page on another origin than the browser listener's
(`server.http.origins`) signs out with `DELETE /session`, works for a person
at a shared device, or calls a route of your own that takes `PUT`, `PATCH` or
`DELETE`.

**Nothing to do.** `web.Cors` answers a preflight from a named origin with
connect's methods and `PUT`, `PATCH` and `DELETE`, and with every request
header the page package sends -- `payday-presence`, `payday-subject` and
`payday-recorded` among them. See
[serving a browser](guide/server.md#9-serving-a-browser).

## A line of the trail says why, and any call may say it

**It applies to you** if your app keeps a trail -- every app does -- and the
database it is deployed on is planned by migrations; if a client of it sends
`payday-reason-bin` on calls that are not downloads; or if your schema adds a
field to payday's `Audit` at 26.

`pd gen` copies payday's `Audit` with a column more (payday#429): `reason`,
text, nullable and with no default -- why the write was made, NULL for one that
said nothing. A deployment whose schema is planned by migrations plans the one
that adds it (`entschema.Migrations.Plan`); a line written before it reads as
having said nothing. The recorder writes it, and so do `pd.Record` and
`pd.RecordErased`; a line your own code writes through ent is NULL there and
needs no change. A field of your own on `Audit` at 26 is at a number payday
now declares: give it one of 27 or up.

The access interceptor now reads `payday-reason-bin` of **every** call, not
only a download's, and hands what it says to the trail (`audit.Because`). So a
call that sends one it cannot keep -- not text, or longer than
`access.MaxReason` (1024 bytes) -- is refused `InvalidArgument` before
anything runs, where it was served before and the header ignored. A call that
sends a sentence has it on every line of the trail it writes, and in the
archive that sentence is sealed and forgotten with `value` and `patch`. See
[the server guide](guide/server.md#why-a-write-was-made).

## `web.New` takes the server's configuration

**It applies to you** if your app serves a second listener (`server.http`) --
every app `pd new` made does -- or calls `web.New` anywhere else, a test
included. It does not compile until it is changed.

`web.New` is handed the whole of `server` rather than its `http` block, in
`serve.go`:

```go
// was: h, err := web.New(c.Server.Http, g)
h, err := web.New(c.Server, g)
```

A test that built a `config.HttpConfig` for it wraps it:
`web.New(config.ServerConfig{Http: config.HttpConfig{AllowWeb: true}}, g)`.

What it reads the rest for is `max_recv_msg_size`: **the browser listener
reads no more of a call than the server takes.** Each message of a call --
the body of a Connect unary call, each message of a stream, over Connect,
gRPC-Web or gRPC -- is read up to `server.max_recv_msg_size`, 4 MiB where
nothing is written, and one larger is refused as it arrives. A JSON body is
measured as it arrives, as JSON, and not as the protobuf it spells: a request
whose JSON is larger than the limit is refused though its message would fit.
The refusal is the one a page is told for a message the server refuses: 413
and `{"code":"resource_exhausted","message":"the request is larger than this
server takes, 4194304 bytes"}` over Connect unary, and `resource_exhausted`
with that sentence in every other protocol. No more of a refused call is read
than the limit: over HTTP/1.1, where more of it is left than `net/http` reads
past a handler (256 KiB), the answer says `Connection: close` and the next
request opens a new connection; over HTTP/2 the stream is ended after the
answer.

The number comes from the field the gRPC server is built from
(`ServerConfig.GrpcOptions`), which is why `web.New` takes the configuration:
the listener and the server cannot be told different numbers. `web.Transcode`,
for a listener an app puts together itself, is told it with
`web.WithMaxRecvMsgSize`, and without it reads up to gRPC's own default,
`web.DefaultMaxRecvMsgSize`.

## The browser listener answers through connect-go v2

**It applies to you** if your app serves a page or anything else over Connect
or gRPC-Web (`server.http.allow_web`), and reads more of an answer than a
generated client does -- its raw headers, the frames of a stream, the words of
a refusal.

**Nothing to do.** `web` now runs on connect-go v2 and vanguard v0.6, and still
hands every call to the same `*grpc.Server` as a gRPC call. The answers a page
reads are the same: the JSON of a message, every code and status, the
`details`, the headers and trailers a handler sets, the 400, 404, 405, 413 and
415 `web` writes itself. What moved is what connect-go says around them:

- Some refusals are better coded. An empty JSON body is 400
  `invalid_argument` (it was 500 `unknown`, "EOF"); a `Connect-Timeout-Ms` that
  is not a number is `invalid_argument` (it was `unknown`); a
  `Connect-Protocol-Version` other than 1 is 400 (it was 415); a body of the
  other Connect shape -- a stream's to a unary method, or the reverse -- is 415
  `invalid_argument` in `web`'s sentence (it was 415 `unknown`). A protobuf
  body that does not parse is refused before the gRPC server sees it, as a
  JSON one always was: 400 over Connect, `invalid_argument` and not `internal`
  over gRPC-Web, and no interceptor, log line or stats handler of the server
  sees the call.
- Headers: a 415 carries `Accept-Post`, and answers carry an empty
  `Accept-Encoding` (`Connect-Accept-Encoding`, `Grpc-Accept-Encoding`) --
  nothing is compressed either way, as before.
- gRPC-Web: the trailer frame is in lower case and leaves out an empty
  `grpc-message`; the `Content-Type` of an answer is the request's, so
  `application/grpc-web` is answered as itself and not as `+proto`; and a call
  that fails after its handler set a header carries its status in the trailer
  frame rather than in the headers.
- A Connect stream's last frame has no newline after its JSON, and its
  `metadata` names are in canonical case (`X-Tail`, not `x-tail`).
- gRPC over cleartext HTTP/1.1 on this listener is served where it was refused
  with 505. A gRPC client never sends it.

A generated client -- connect-es or anything else that follows the protocols --
reads all of these as it read the old ones.

## The page package's floor is 0.1.8

**It applies to you** if the app has a page (`ts/package.json`) and its
`@lesomnus/payday` is older than 0.1.8. Until 0.1.8 was out, the caret of
`^0.1.7` that the last floor set installed 0.1.7. `go tool pd doctor` says so:

```
ts has @lesomnus/payday 0.1.7, older than 0.1.8 -- payday's half of the page: on an older one there is no `@lesomnus/payday/asset`, the file client the page `pd new` writes imports

    go tool pd upgrade
```

0.1.8 is the release of the page's file client, `@lesomnus/payday/asset`
([its entry](#a-page-go-and-the-command-line-have-file-clients) is below), and the
page `pd new` writes makes one beside its transport and hands it to `Page`.
Below 0.1.8 that page does not build. Nothing else in the package changed and
nothing was taken away, so a page on 0.1.7 builds on 0.1.8 as it is.

`go tool pd upgrade` moves the page to `^0.1.8`, installs it, and says why as
it does:

```
pd: @lesomnus/payday 0.1.7 -> ^0.1.8: below 0.1.8, payday's half of the page: on an older one there is no `@lesomnus/payday/asset`, the file client the page `pd new` writes imports
```

**Nothing to write**, unless the page is to upload or show a file. A page made
before this one makes no file client; it adds one where it makes its
transport, as that entry shows -- the import, the client, and the prop
that hands it to what draws a file.

## The OpenSearch adapter reads a secret's file, and may refresh a write at once

**It applies to you** if your app names the `opensearch` engine
(`search/searchopensearch`).

**Nothing to do.** Two things are new in the adapter module alone; an app
takes them by moving that module, and its payday stays where it is.

- `password_file` and `ca_file` name the files the password and the CA bundle
  are in. The guide showed `password: ${file:/run/secrets/search}` in
  `search.options`, which the configuration refuses as the process starts
  (`a file is only read into a ref.String or a cfg.Secret field`): `options`
  is a map, and a file is read only into a field declared for one. A
  deployment that wrote it never started; it writes `password_file:
  /run/secrets/search` and `ca_file: /etc/app/search-ca.pem` instead.
  `${env:NAME}` is read in `options` as before.
- `force_refresh`, `false` unless said, makes a write refresh the shards it
  wrote to at once rather than wait for the index's next refresh, up to a
  second. An app whose calls a person waits on sets it in code, on the
  options before it builds the engine -- as `every_word` is set -- for a
  deployment that does not say it; a deployment that writes searched rows
  many times a second says `false`. [The
  guide](guide/search.md#a-write-and-when-it-is-found) says what each costs.

## A page, Go and the command line have file clients

**It applies to you** if your app's page, Go code or command line uploads or
downloads files with a `fetch` or an `http.Client` of its own. Nothing breaks
if not.

`@lesomnus/payday/asset` is the page's file client (payday#415), in
`@lesomnus/payday` 0.1.8; the page `pd new` writes makes one from then on, and
a page made before it makes its own. Make it next to the transport, from the
same address and credential. In a page that holds a token (`main.tsx`):

```ts
import { AssetClient } from '@lesomnus/payday/asset'

const files = new AssetClient({ baseUrl: ADDR, headers: { authorization: `Plain ${who}` } })
```

In a page signed in by cookie (`session.tsx`), with its cookie-including
`fetch` and the store's identity, which the server holds a file request to as
it holds a call -- leave the header out and an upload made under another
tab's sign-in lands in that person's tenant:

```ts
import { IDENTITY_HEADER } from '@lesomnus/payday/query'

const files = new AssetClient({ baseUrl: ADDR, fetch: send, headers: { [IDENTITY_HEADER]: identity } })
```

A page's own upload code can become `files.upload(file)` and
`files.download(asset)`. A file's URL in an `<img src>` stays where the
download is admitted without a header -- a session cookie, or a public
`asset.MethodDownload`; a page holding a token, or running under the sandbox,
shows a `blob:` URL of the download instead
([files](guide/files.md#10-from-a-page)).

Go has `asset/assetclient`, and a command line that mounts `pdcmd`'s tree
writes a file as `"@path"`, uploaded when `pdcmd.Options.Files` hands it a
client -- for the tenant `--files-for` names, or the caller's own -- and sent
`embedded` when not. See [files](guide/files.md#10-from-a-page).

## A file no row refers to is taken away

**It applies to you** if your app keeps files (`assets.dir`, or a store it
hands in) and its `cmd/serve.go` puts `asset.Sweeping` on the spin list -- every
app wired since files came. `go tool pd doctor` says so of an app whose schema
has a `payday.Asset` field:

```
the schema has files -- app.Report.file -- and nothing compares them with what the rows refer to: `pd.AssetSweeping` is called nowhere, ...
```

The loop that kept the files swept the uploads nobody claimed and nothing else,
so every file a row let go of -- a row erased for good, a field changed or
cleared, a write that failed after its claim -- stayed in its tenant's
namespace. The generated `pd.AssetSweeping` compares the files with what the
rows' `payday.Asset` columns refer to, and moves what nothing refers to out a
hold after it was last claimed (payday#416). In `cmd/serve.go`, in place of
`asset.Sweeping(s.Assets, c.Assets.Every)`:

```go
if s.Assets != nil {
	s.Spin = append(s.Spin, pd.AssetSweeping(client, s.Assets, c.Assets.Every))
}
```

`client` is the `*ent.Client` `Build` makes. It is the same lease name,
`payday.asset`, so while a deploy rolls one process runs one loop or the other.

**Until then** nothing is taken that was not before, and nothing is lost: the
files a row let go of stay where they are, and the first pass of the new loop
takes them all at once -- whatever no row refers to and was last claimed more
than a hold ago. So, before you switch:

- **A digest your app keeps in a column of its own** -- a file its own RPC
  claimed into a field that is not a `payday.Asset` -- is a file the pass sees
  nothing refer to. Say it, `pd.AssetSweeping(client, s.Assets,
  c.Assets.Every, pd.AssetsReferredBy(refs))`, with `refs` yielding a tenant
  and a digest for each; or it goes. A schema with no `payday.Asset` field
  compares nothing unless told.
- **`assets.hold`** is now also how long a file nothing refers to waits, and it
  has to be longer than two builds of the app ever run side by side: an older
  build's pass moves out what only a column it does not know refers to, and
  the newer one puts it back only within the hold.

A claim of a file the tenant holds already now refreshes the time it was last
claimed, which is what keeps it from a pass while the write that claimed it
commits; nothing to change for it. See [files](guide/files.md#9-when-a-file-goes).

## The gate claims a file a row refers to

**It applies to you** if an entity of your schema has a `payday.Asset` field --
which `pd gen` refused until now -- or if your app is to match `pd new`'s
`cmd/serve.go` as it now is. An app with no such field builds and runs as it
did: `pd.GateBuild()` with nothing given still builds its gate.

The generated gate claims each file a write sets, for the tenant of the row
(payday#413), so it is handed the store, and the store is opened **before** the
stack rather than at the end of `Build`. In `cmd/serve.go`:

```go
var assets *asset.Store
if c.AssetStores != nil {
	assets, err = c.Assets.On(c.AssetStores)
} else {
	assets, err = c.Assets.Store()
}
if err != nil {
	db.Close()
	return nil, err
}

stacked, err := app.Build(walled.WithWatch(w), pd.AuditBuild(), pd.GateBuild(pd.GateAssets(assets)))
```

with `Assets: assets` on the `Server` it returns, and the old
`s.Assets, err = c.Assets.Store()` at the end of `Build` gone; the sweep stays
where it was. In `cmd/config.go`, the field a test and the sandbox keep their
files in memory with, which is never read from the file:

```go
AssetStores flob.Stores `yaml:"-"`
```

A schema with a `payday.Asset` field does not start without a store: the gate
refuses to build, naming the fields and `assets.dir`. So a test that builds the
app with no directory sets `AssetStores: flob.NewMemStores()`, a test that
stacks its own gate passes `pd.GateBuild(pd.GateAssets(store))`, and the
sandbox's `wasm/main.go` sets `AssetStores: flob.NewMemStores()` -- a file
reaches a page `embedded`. A process that serves such an app, and not only
builds it -- a test server a page's tests talk to, say -- names
`server.http.addr` too, since a server that keeps files is refused without the
listener that serves them. A claim an app's own RPC made of a file the gate now
claims is a second claim of the same file, which answers the same; it can go.
See [files](guide/files.md#4-a-file-on-an-entity).

## The OpenSearch adapter may find by every word, and answers a limit past its window

**It applies to you** if your app names the `opensearch` engine
(`search/searchopensearch`).

**Nothing to do.** Two things are new in the adapter module alone; an app
takes them by moving that module, and its payday stays where it is.

- `every_word` (`Config.EveryWord`), `false` unless said, leaves "holding some
  of its words" out of what the unspecified mode finds: nori makes pieces of
  one typed word, and without it `kb-1` finds the row tagged `KB-2`, after
  `KB-1`. An app that puts what a search finds into a list of its own, rather
  than a ranked handful to pick from, sets it for every deployment of itself,
  in code, before it builds the engine. Nothing of the index changes; nothing
  is made again. [The guide](guide/search.md#how-it-finds) says what is found
  either way.
- A `Limit` of OpenSearch's result window (`index.max_result_window`, 10,000)
  or more was refused by the cluster, every search with it `Unavailable`. It
  is answered: at most 10,000 candidates, and `more` when more than that
  matched.

## A deployment may keep files

**It applies to you** if your app will keep files its rows refer to -- an
upload, a picture, a report -- or if it is to serve `pd new`'s `cmd/serve.go`
as it now is.

**Nothing changes until you name a directory.** The files are served by an
HTTP handler that runs your gRPC server's unary interceptors (payday#411), so
`cmd/serve.go` keeps the chain it built and mounts the handler on the second
listener. In `cmd/config.go`:

```go
Assets config.AssetsConfig `yaml:"assets"`
```

In `cmd/serve.go`, a field for the store and one for the chain on `Server`,
the store opened at the end of `Build`, and the chain kept in `Grpc`:

```go
Assets *asset.Store             // on Server
unary  grpc.UnaryServerInterceptor

// at the end of Build, before `ready = true`
if s.Assets, err = c.Assets.Store(); err != nil {
	db.Close()
	return nil, err
}
if s.Assets != nil {
	s.Spin = append(s.Spin, asset.Sweeping(s.Assets, c.Assets.Every))
}

// in Grpc, once `chain` is built
s.unary = grpcx.ChainUnary(chain.Unary)
```

And the second listener's mux made by a method of its own, `Server.Http`, which
`serveHttp` calls in place of `web.New`, and which refuses a store with no
listener to serve it on:

```go
func (s *Server) Http(ctx context.Context, c Config, g *grpc.Server) (*web.Mux, error) {
	h, err := web.New(c.Server.Http, g)
	if err != nil {
		return nil, err
	}
	if s.Assets != nil {
		asset.NewHandler(ctx, s.Assets, s.unary).Mount(h.ServeMux)
	}
	// ... your own routes, which were in serveHttp
	return h, nil
}

// at the top of serveHttp
if !c.Server.Http.Serves() {
	if s.Assets != nil {
		return nil, errors.New("files are kept (`assets.dir`, or the stores handed in as `AssetStores`), and server.http.addr names no listener to upload or download them on")
	}
	return func() {}, nil
}
h, err := s.Http(ctx, c, g)
```

`Server.Http` is what a test serves, so a test of a page goes through the
routes a deployment has; one that built a mux with `web.New` builds it with
this. One chain, kept rather than built again: `c.Server.Limiter()` is a new
limiter each call, and a chain made twice would give an upload buckets of its
own. A policy that names methods allows `asset.MethodUpload` and
`asset.MethodDownload` to whoever may; with none, a caller may within the
tenants it sees. `web.Cors` allows `Range` and `If-None-Match` and exposes
`ETag`, `Content-Range` and `Accept-Ranges` with nothing to write. See
[files](guide/files.md).

## The page package's floor is 0.1.7

**It applies to you** if the app has a page (`ts/package.json`) and its
`@lesomnus/payday` is older than 0.1.7. Until 0.1.7 was out, the caret of
`^0.1.6` that the last floor set installed 0.1.6. `go tool pd doctor` says so:

```
ts has @lesomnus/payday 0.1.6, older than 0.1.7 -- payday's half of the page: on an older one the store empties the fields a reply did not ask for and keeps a field the server cleared

    go tool pd upgrade
```

Below 0.1.7, a page can show what is not so, in two ways:

- **A field another view shows goes empty.** A list that selects part of a
  row, `alias` say, empties the `name` another view of the same row is
  showing.
- **A field the server cleared stays.** An edge or a moment set to nothing
  on the server is still shown as it was.

From 0.1.7, the store writes what each reply was asked for: a field asked for
takes what arrived, or is cleared when nothing did, and a field not asked for
stays as it is held.

`go tool pd upgrade` moves the page to `^0.1.7`, installs it, and says why as
it does:

```
pd: @lesomnus/payday 0.1.6 -> ^0.1.7: below 0.1.7, payday's half of the page: on an older one the store empties the fields a reply did not ask for and keeps a field the server cleared
```

**Nothing to write.** The query layer tells the store what each reply was
asked. `store.put` and `store.apply` with nothing said still mean the whole
row. An app that writes a reply to a request with a select itself can say what
was asked with `store.answer`. An app that worked around a cleared field by
erasing the row and writing it again can stop.

## A query under eight letters finds no row by its identifier

**It applies to you** if an entity of yours declares `id` in its
`search.fields`, or if your app has a search engine adapter of its own.

**Nothing to do.** A search compares a row's identifier only with a query of
at least eight letters once its dashes and white space are out
(`search.MinIDQuery`): a shorter one -- `0057`, typed to find `MOTOR-0057` --
no longer finds rows whose identifiers happen to hold those digits, in any
mode, and a request that names only `id` with one is answered with nothing of
that type rather than refused. A fragment of eight digits or more finds a row
by its identifier as before. The index is unchanged; nothing is made again.
[The search guide](guide/search.md#3-the-identifier) says why eight.

An app that took `id` out of its declaration to keep a number's digits from
matching identifiers can put it back.

An adapter of your own for another engine has one sentence more to keep, on
`search.Engine.Find`: it compares the identifier's line as `search.Line.Match`
does, and so not at all with a query under that length, in every mode -- the
unspecified one most, where payday shows what the engine answers as it is --
and a kind left with nothing to match matches no row. payday holds its own
engines to it with `FindComparesNoIdentifierWithAShortQuery` in
`internal/searchcontract`, which a module outside payday's repository cannot
import; the case is the one to copy.

## `pd upgrade --payday` moves `buf.lock`

**It applies to you** if your app has a `buf.lock` with entries in it -- every
app that has generated once -- and moves payday with `go tool pd upgrade
--payday`, or has a pin it moved ahead of payday's on purpose.

After `go get`, and before the new payday generates, the upgrade moves the
app's pins: each module payday's own `buf.lock` names (`buf.build/orm/orm`,
`buf.build/patch/patch`, ...) to the commit it names there,
`buf.build/payday/payday` to the newest commit of the label your `buf.yaml`
gives it, and every other module where it was. Each one it moved is said, and
`buf.lock` is in what `git diff` shows; nothing is committed. It needs the
registry, as `go get` needs the module proxy.

**Nothing to do** but read the diff of `buf.lock` with the rest. A pin you had
moved ahead of payday's -- `buf dep update` moves every pin to its label's
newest -- is moved back to payday's, which is the commit its generators are
written against; one that is ahead for a reason of your own is yours to move
again after the upgrade, and `pd gen` leaves it there. Before this, the upgrade
left `buf.lock` as it was, and an app whose `orm` pin was older than payday's
failed its first generation on an option the new generators write; see
[upgrading payday](guide/upgrading.md#buflock).

## The gate reads what a write's name goes through, and every edge it sets onto a row behind the wall

**It applies to you** if a caller writes by name -- a `Patch` or an `Apply`
whose `ref` is a slug, or names its row by another unique index over an
edge -- or if an entity of yours has a `Patch` or an `Apply` and no `Add`, or
is not behind the wall and has an edge onto an entity that is.

**Nothing to do.** The gate reads each row a write's name goes through -- a
slug's tenant, the parent an index names -- through the wall, before the write
goes on: one read more for each, once in a transaction for a row named by key,
none for a write by key, and no Check, since the relations are not asked about
it. A name through a row the caller cannot see is a name of no row the caller
can reach, and is answered as a name nobody has; a layer of yours behind the
gate receives such a step as the identifier of no row (`pdid.None`), and every
other as it was given. And what the gate asks of a
`Patch` and an `Apply` -- every edge it moves onto a row behind the wall, every
row its name goes through -- it asks of every entity that has the RPC, whether
or not the entity has an `Add`; and every edge an `Add` or an item of an
`AddMany` sets onto a row behind the wall is read whatever entity holds it, a
global one or one whose tenant is a column as well, and is answered as such an
edge of an entity behind the wall is: the target's `NotFound`. A stack with no
gate in front reads none of them; see [permissions](guide/permissions.md#what-the-gate-reads-and-what-it-does-not).

## A cross-type read is held to the public set and to what a delegation covers

**It applies to you** if your app serves `ResourceService/Watch` or
`ResourceService/Search` to callers with no credential (its `auth.Public` names
them), or has a `Presence` verifier that marks a frame `Delegated`.

**Nothing to do** unless your app means to serve them. `resource.Guard` -- what each row a
`Watch` sends and each type a `Search` reads is held to, by that type's `Get`
or `List` -- asks first who is calling, as authentication did of the method
dispatched: a caller with no credential is read for only by a method the
guard's public set (`Guard.Public`) names, and a delegated caller only by a
method its verifier said the delegation covers (`frame.Frame.Covers`). A guard
built by `c.Server.Guard(policy)` names none, and a verifier that sets nothing
covers nothing.

`ResourceService/Watch` now refuses as it opens the two callers it can send
nothing: one with no credential where the guard was told no public set
(`Unauthenticated`), and a delegated one whose verifier said nothing of what
its delegation covers (`PermissionDenied`). Such a subscriber watches each
entity by its own `Watch`, or the app says what is public or covered, below.
`Search` answers both as it did: every type left out, or refused where the
request names it. A row of a type behind the wall is not sent to nobody.

**One line to serve them.** A delegation's reads: the verifier sets what the
delegation covers, from the delegation's own list
([representing](guide/representing.md#let-a-delegation-be-an-agents-whole-authority)):

```go
person.Covers = delegation.Covers
```

Public reads: the guard is told the value the interceptor is given, and the
server the guard, in `Server.Resources`. A `serve.go` written by `pd new` from
now on keeps that value in `Server.Public`, which `Build` sets to
`auth.PublicDefault` and the chain is given, and does this:

```go
guard := c.Server.Guard(s.Policy)
guard.Public = s.Public // the value auth.InterceptorUnary and InterceptorStream are given
return pd.Resources(s.Watch, walled.ResourceProjector(guard), resource.WithGuard(guard))
```

A type is then sent to nobody, or found for nobody, only where the set names
its `Get` or `List` as well.

## An engine to name: OpenSearch

**It applies to you** if your app keeps a search queue and wants an engine
other than its own adapter, or has written one for OpenSearch.

payday ships one (payday#380): `search/searchopensearch`, a module of its own.
Import it for effect where the app's process links its database driver, and
not where the browser build links (`cmd`), and name it:

```go
import _ "github.com/lesomnus/payday/search/searchopensearch"
```

```yaml
search:
  engine: opensearch
  options: {addrs: [https://search-0:9200], username: app, password_file: /run/secrets/search, index: app}
```

`index` is required. The first process to start makes the index from the rows,
and searches are `Unavailable` until it is swapped in. The account's role, the
image with nori and the rest are in
[the guide](guide/search.md#15-opensearch-the-adapter-payday-ships). An
adapter of an app's own keeps working as it did; nothing in `search` changed.

## The search queue's lines say when they are due, and a server with no engine keeps saying so

**It applies to you** if your app keeps a search queue, implements
`search.Queue` itself, or writes a search engine's adapter.

The queue's entity has two fields more, `failed` (11) and `date_due` (16),
and an index on `date_due` and the key; `pd gen` writes them and the
migration adds them. `search.Queue` reads the database's clock, `Now(ctx)`,
which every time it holds is on; reads the lines that are due,
`Due(ctx, now, n)`, half a batch of those never looked at and half of those
put off (`search.DueSplit`); puts lines off, `PutOff(ctx, ids, until, why)`,
with a `search.PutOffFor` saying what becomes of their count; reads the lines
of a kind, `OfKind(ctx, kind)`; counts by what the loop does with them,
`Count(ctx, now)`; and keeps the line a server with no engine says so on, at
the database's now: `Mark(ctx)`, `Marked`, `Unmark`. The generated
`pd.SearchQueue` has them all (payday#379). `search.Stale` has `Due` and
`Failed`, below none for a removal whose second write waited on a fill;
`search.Behind` has `Due`, `PutOff`, `PutOffOldest`, `PutOffMost`, `Waiting`,
`WaitingOnFill` and `Unkept` in place of `Lines`, `Left` and `LeftOldest`.
`search.Unkept` has no clock of its own.

`pd.SearchUnkept` is gone. With no engine, run the loop that keeps the line,
in place of the call in `serve`:

```go
if engine != nil {
	// ... the search.Indexer ...
} else {
	s.Spin = append(s.Spin, search.Unkept{Queue: pd.SearchQueue(client), Log: log.From(ctx)})
}
```

`pd doctor` says when an app that keeps a queue runs none. A loop with an
engine leaves a line kept within three minutes and says so at ERROR, and makes
the index again once it is not. `search.Indexer.Grace` is the time between a
removal's two writes, on the database's clock; one shorter than two minutes is
refused. `search.Indexer.Now` is the version of a row with no version field,
and nothing the queue holds.

An adapter's contract says more, and the adapter checks it holds:
`Engine.Write` and `TenantRemover.RemoveTenant` choose the indexes they reach
as they begin, and `RemoveTenant` reaches one being filled; `IndexState` is
asked as the loop starts, once a minute, and in a pass with a removal due its
second write; `Begin` removes any index beside the one that answers, a live
fill's included, and a `Fill`'s `Swap` and `Abandon` act on its own index only;
and every write lands within a minute of when it began, or not at all. See
[the search guide](guide/search.md#what-becomes-of-a-line).

## A call's writes are indexed before it answers, and an index is made again

**It applies to you** if your app builds a `search.Indexer`, implements
`search.Rows` itself, or writes a search engine's adapter.

`search.Rows` has two methods more, `All` and `Count`, which the generated
`pd.SearchRows` has (payday#379). The indexer is told the shape of the index
this build makes, and a call's writes are put in the index before it answers
by an interceptor inside the watch's:

```go
s.Index = &search.Indexer{..., Shape: search.ShapeOf(pd.SearchNames)}
s.Fresh = &search.Fresh{Indexer: *s.Index}
// in the chain: .With(s.Watch.Interceptor()).WithUnary(s.Fresh.Unary())
```

With a shape, the loop makes the index again as it starts when the engine has
none or one of another shape; without one it never does, and a deployment that
has just named an engine answers every search that asks it `Unavailable` until
an operator calls `Indexer.Reindex`. The trail's lease is the indexer's too
(`Indexer.Lease`), so that two reindexes take turns. `pd doctor` says when an
indexer has no `Shape`, or the app builds no `search.Fresh`.

An adapter makes an index again by implementing `search.Reindexer`, and says
how many documents it holds and removes its indexes with `search.Counter` and
`search.IndexRemover`; its `Write` reaches an index being filled as well as the
one that answers, and its `Find` answers `search.ErrNoIndex` with none. See
[the search guide](guide/search.md#14-saved-then-searched-and-the-index-made-again).

## A deployment may name a search engine, and the queue is kept

**It applies to you** if your app keeps a search queue (the entry below), or
implements `search.Queue` itself.

A deployment names its engine in configuration (payday#379): the app carries
``Search config.SearchConfig `yaml:"search"` `` in its configuration, and an
adapter registers its name with `config.RegisterSearch` when it is imported.
Nothing named is no engine. The engine is built where the server is, and is
the one value the queue's switch, the loop that keeps the index and
`pd.Search` are given:

```go
engine, err := c.Search.Build(ctx)
content.Search = engine != nil
if engine != nil {
	s.Index = &search.Indexer{Queue: pd.SearchQueue(client), Rows: pd.SearchRows(client), Engine: engine, Log: log.From(ctx)}
	s.Spin = append(s.Spin, s.Index)
}
searching, err := pd.Search(s.Walled, guard, engine)
```

`pd gen` writes `pd.SearchRows` beside `pd.SearchQueue` for an app that keeps a
queue; an app that keeps none generates what it did. `search.Queue` has a third
method, `Count`, which the generated queue has. `pd doctor` says when an app that
keeps a queue builds no `search.Indexer`, or never spins it. See
[the search guide](guide/search.md#13-the-engine-and-the-index-it-keeps).

## An app may keep a search queue

**It applies to you** if your app will be deployed with a search engine, or if
your code writes an `audit.Contents` without field names.

`option (payday.app) = {search: {queue: 44}}` copies payday's `SearchStale`
into the app at that domain (payday#379): a line for each write of a row of an
entity that declares a search, in the write's transaction, for what keeps an
engine's index. An app that does not say it generates what it did before. One
that does puts the recorder in its servers' stack and tells it, on the trail's
content, whether the deployment has an engine:

```go
content.Search = engine != nil
rec := bare.Recorders{pd.Recorder(content), pd.SearchRecorder(content), ...}
```

`pd.Record` and `pd.RecordErased` then queue the searched rows they record,
and `pd.SearchTenantErased` and `pd.SearchTenantRestored` are the line an app
writes when it takes a tenant out whole or puts one back. With
`content.Search` false nothing is queued by any of them. `audit.Contents` has a
fourth field, `Search`; a literal that names its fields is unchanged, and one
that does not stops compiling. See
[the search guide](guide/search.md#12-the-queue-an-engines-index-is-kept-from).

## The sandbox serves `ResourceService`

**It applies to you** if your app has a sandbox (`pd sandbox init`), or if
your `cmd/serve.go` registers `ResourceService` inside `Server.Grpc`.

`pd new` writes the service's assembly as a method of its own,
`Server.Resources(ctx context.Context, c Config) (*resource.Server, error)`,
which `Server.Grpc` registers with its own `ctx`, and `pd sandbox init` writes
a `wasm/main.go` that registers it too. An app written before moves the lines
from `walled, ok := app.Find[pd.Sink](s.Walled)` to `pd.Resources(...)` out of
`Grpc` into that method, and has `Grpc` call it:

```go
resources, err := s.Resources(ctx, c)
if err != nil {
	return nil, err
}
pdpb.RegisterResourceServiceServer(g, resources)
```

Its sandbox builds from a `cmd.Config` it keeps (`c := cmd.Config{...}`, then
`cmd.Build(ctx, c)`), adds `s.Watch.Unary()` to the unary chain after
`gate.Unary(s.Policy)`, and registers the service after the app's own:

```go
resources, err := s.Resources(ctx, c)
if err != nil {
	log.Fatal(err)
}
pdpb.RegisterResourceServiceServer(srv, resources)
```

The interceptor is what publishes a call's changes. Without it a write in the
page published nothing, and an entity's `Watch` there sent what was there and
then nothing, ever; it is sent each write now. A search in the sandbox is
always the one with no engine. `ctx` is there for a search's logger: an app
that declares a search sets `searching.Log = log.From(ctx)` in `Resources`, so
what a search says of its engine goes where the server's own lines go. See
[the search guide](guide/search.md#10-serving-it-and-the-sandbox).

## `ResourceService` answers `Search`

**It applies to you** if you call `pd.Resources`, or implement
`pdpb.ResourceServiceServer` yourself.

`payday.ResourceService` has a second RPC, `Search`. `pd.Resources` takes
options after the projector -- `pd.Resources(w, project, opts...)` -- and a
call with none, which is every call written before, serves `Search`
`Unimplemented`. An app that declares a search (below) serves it by handing
over what the generated `pd.Search` makes of its served stack:

```go
guard := c.Server.Guard(policy)
searching, err := pd.Search(stack, guard, nil)
if err != nil { return err }
resources, err := pd.Resources(w, walled.ResourceProjector(guard), resource.WithSearch(searching))
```

A type implementing `pdpb.ResourceServiceServer` by hand gets `Search` from
the embedded `pdpb.UnimplementedResourceServiceServer`, or does not build
without one. A `gate.Policy` or an `rbac` role that lists methods allows
`/payday.ResourceService/Search` before a caller may search, and each type is
then held to its own `List` (or `Get`) as well. The access record reads a
hit's row as it reads a `WatchEvent`'s, and keeps a search's request without
what was typed. A `relation.Options.Skip` that says yes to
`/payday.ResourceService/Search` would open every type a search reads; leave
it out. Making `Search` public, or covering it by a delegation, finds nothing:
a search reads for no caller without a credential, no delegated call and no
account calling as itself. `pd.Cost` charges a search one call for each type
it searches, so a limit's burst below the number of searchable types refuses a
search of every type. With an engine, a type the app's own scope narrows for a
caller -- a `bare.Scope` beside the wall, a set -- is read by its `List` and
not asked of the engine; an app that hides whole rows from some readers does
it with relations or a scope, not in a layer. See [the search guide](guide/search.md#7-searching-resourceservicesearch).

## An entity may say what a search finds it by

**It applies to you** only if you declare it. An app that declares no search
generates what it generated before, byte for byte, and has nothing to do.

`(payday.entity) = {search: {fields: [...]}}` names the fields a search
matches in a row of the entity: its strings, a `map<string, string>` such as
`labels`, and `id`. For an app that declares one, `server/pd` holds
`pd.SearchNames`, the table of the entities that do, and `pd.Search<E>Doc` and
`pd.SearchDoc`, the document of a row of one; it imports payday's `search`
package. `ResourceService.Search` reads the table, and `pd.Search`, above. payday's `Holder` and `Tenant` are declared in
an overlay, which may now say `search:` beside their page, and no other entity
of payday's may declare one. A declaration that names a field a search cannot
match is refused, with what finds it instead; one that names a `personal` field
is a warning. See [the search guide](guide/search.md#4-what-an-entity-is-found-by).

## A contract imports the file that declares an enum it names

**It applies to you** if an entity of yours holds an enum declared in another
file, as a field, a part of an index or a map's value.

A contract, `<file>_svc.g.proto`, imports the file that declares every enum it
names now (protoc-gen-orm-service#14). Before, it did not, and an enum from
another file in a reference, an Add or a Patch did not compile: buf said
``sieve_svc.g.proto:47:3:cannot find `Grade` in this scope``. Nothing in
payday's test app moved.

## An entity is keyed by payday's identifier

**It applies to you** if `pd gen` refuses an entity's key. Nothing it
refuses built.

A row of payday's is keyed by what its Minter mints: a UUID that carries the
entity's domain ([the domain byte](schema.md#what-the-domain-byte-buys)),
which is how a reference is checked before the database is, how the trail
names a row that is gone, and how a page routes on one. What payday writes
reads the key as that: by its name (`GetId()`), by its number (the access
record reads field 1 of whatever a message names) and as sixteen bytes
(`pdid.From`, and `uuid.UUID(key)` handed to ent). So every entity is keyed
by

```proto
bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
```

named `id`, at 1, of `bytes` and TYPE_UUID; `default: ""` is not asked, as
a key without it built. `pd gen` refuses an entity keyed otherwise, by name
and every one at once, before anything is written: ``app.Dial: its key is
`app.Tier id = 1`, and a row of payday's is keyed by the identifier its
Minter mints, a UUID that carries the entity's domain, in bytes id = 1
[(orm.field) = {type: TYPE_UUID, key: true, default: ""}]: key it so``. Before, it generated, and did not build: an enum, a string or an
integer key in `server/pd` (`cannot use u.GetId() (value of int32 type
apptest.Tier) as []byte value in argument to pdid.From`), bytes that are not
a UUID there too, and a UUID named otherwise in `server/bare`.

**An enum key is the one this changes**: protoc-gen-orm-ent writes one now,
and payday refuses it, since an enum cannot carry a domain. Keep the enum as
a unique field, which [names the row](#an-enum-may-name-a-row) as well.

A key named otherwise than `id` is written by protoc-gen-orm-ent now too
(#38), and payday refuses it all the same: what payday writes reads the key
as `GetId()`, so `server/pd` would not build (`u.GetId undefined`).

## An entity named as what payday's contract declares for another is refused

**It applies to you** if `pd gen` refuses an entity's name as one payday
writes for another entity -- `UserFilter` beside `User`.

payday writes a List and a Watch of an entity into its contract, under names
made of the entity's: `<E>Filter`, `<E>ListOrder`, `<E>ListRequest`,
`<E>ListResponse`, `<E>Service`, `<E>WatchItem`, `<E>WatchRequest`,
`<E>WatchResponse`, read off what it writes rather than kept as a list -- and
of a read resource, what it writes of that. An entity named as one of
another's is refused, whether or not the other has a list or a watch, so that
giving it one is never the day an entity holding data has to be renamed:
`app.UserFilter: payday writes UserFilter for app.User already; name the
entity otherwise`. Before, beside a listed User it was buf's words about the
two declarations, ``named.proto:38:9: `UserFilter` declared multiple
times``, and beside one with no list it generated without a word.

Rename the entity; it keeps its rows by `formerly:`
([the schema guide](guide/schema.md#formerly--when-you-rename-an-entity)).

## What meets a name the generated code has is refused, by what it meets

**It applies to you** if `pd gen` refuses a field, an edge or an entity of
yours -- a field named `null` among them, which built.

Each generator refuses a name that meets one it writes in the same place,
naming the two and what they meet, whatever features are on, and all of a
schema's at once:

- **ent's**, from the fork (protobuf-orm/ent#30): any two names its code
  would give one place, or one it declares there itself -- a field `edges`,
  `string`, `update`, `unwrap` or `mutation`, which meet the row's own
  members and the package's `Mutation`; `query_<edge>` beside the edge;
  `field` beside `in`, which both give the package a `FieldIn`; `name`
  beside `set_name`; `exec_context`; an entity `UserFilter` beside `User`,
  which payday refuses first ([above](#an-entity-named-as-what-paydays-contract-declares-for-another-is-refused)):
  `entc/gen: Spool.in: its generated FieldIn in package spool meets
  Spool.field's FieldIn; name it otherwise`. It comes from `ent generate`,
  after every plugin has written its files, so the tree is half generated
  until the name is changed and `pd gen` runs again. An edge `added` or
  `removed`, a field `filter` and `name` beside `old_name`
  ([below](#a-name-is-made-to-work-if-it-can-be-and-refused-from-the-first-day-if-not))
  are this rule now, and said in its words.
- **protoc-gen-orm-ent's** (#37): a field `proto`, which meets the method
  the generator writes on the entity's ent type; a field `<edge>_id` beside
  the edge, whose key it keeps in a field of that name -- `app.Spool.tenant_id:
  protoc-gen-orm-ent keeps the key of the edge tenant in a field tenant_id,
  and this field is called that; name the field otherwise`. And what it
  stopped on with a panic is said in sentences, all at once: two indexes
  stored under one name, an index name too long for PostgreSQL, a default it
  cannot write, a field typed as a message or group-encoded, an edge with a
  default, an `on_delete` it does not know.
- **protoc-gen-orm-service's** (#13): a field named as a member its contract
  has already -- `ref`, `<prop>_null` and `<prop>_force` in the PatchRequest,
  `all` in the Select: `app.Spool.ref: the generated SpoolPatchRequest has a
  member named ref already; name the field otherwise`. It was buf's words
  about a contract you never wrote, ``named_svc.g.proto:74:12: `ref` declared
  multiple times``.

Before, `tenant_id` was a panic with its stack, and the rest of the fork's
and protoc-gen-orm-ent's generated without a word, in code that did not
build -- `Edges redeclared`, `FieldIn redeclared`, `field and method with
the same name Proto` -- all but `null`.

**A field `null` built, and is refused all the same**, so that turning a
feature on is never the day a field holding data has to be renamed. It built
as long as nothing turned on `sql/upsert`, which `pd gen` does not. Its
setter hides the `SetNull` of the `sql.UpdateSet` an upsert embeds, which
every upsert's `ClearX` calls: with upsert on, a string field so named was
set to its own column's name, and any other did not compile. `entc/gen:
Spool.null: its generated SetNull on SpoolUpsert meets ent's own SetNull;
name it otherwise`.

Rename what is refused. An entity keeps its rows by `formerly:`
([the schema guide](guide/schema.md#formerly--when-you-rename-an-entity)); a
stored field's column moves with what it holds by `rename.Columns`, given an
entry of your own before the migration, as for
[`filter`](#a-field-named-filter-is-refused).

## An enum may name a row

**It applies to you** if a field of yours is not unique, or is left out of a
unique index, only because it holds an enum.

protoc-gen-orm-ent hands ent an enum as the `int32` its column is, wherever it
hands one over (#37): a row picked by a unique field or index, Add's and
AddMany's setters, `GetKey`. So an enum -- at the top of its file or declared
inside its entity -- may be a unique field and a part of a unique index, and a
row is named by it, through everything `pd gen` writes: `CogRef{Slot: …}`,
`CogRefBySpot{Kind: …, Tier: …}`. It did not build, in `server/bare`:
`cannot use req.GetSlot() (value of int32 type apptest.Cog_Kind) as int32
value in argument to entCog.SlotEQ`.

A List is still filtered by no enum: `list: by:` refuses one, as it did. And
no entity is keyed by one: protoc-gen-orm-ent writes an enum key now, and
payday refuses it, since a row of payday's is keyed by an identifier that
carries its entity's domain, which an enum cannot
([above](#an-entity-is-keyed-by-paydays-identifier)).

## A contract takes its schema file's features

**It applies to you** if a schema file of yours says a feature other than
`field_presence`.

A contract, `<file>_svc.g.proto`, said `edition = "2023"` and none of its
schema file's features. It says every file-level feature its schema file says
now, but `field_presence`, which a request needs as the contract has it
(protoc-gen-orm-service#13); a feature of an extension, such as
`features.(pb.go).api_level`, is carried with the import that declares it. So
your contracts, and the code generated from them, move by what those lines
say. A file that says no feature, or presence alone, has the contract it had:
nothing in payday's test app moved.

What a contract cannot say is refused, naming the file and the feature, with
nothing written: a feature, or a value, edition 2023 does not have, and a
feature of an extension the plugin is not built with.

So a file that says `json_format = LEGACY_BEST_EFFORT` has contracts that
say it too. It does not let an entity hold two fields of one JSON name, such
as `x` and `x_`: ent gives them one Go name, and the fork refuses the two by
it, `entc/gen: Latch.x_: its generated X on Latch meets Latch.x's X; name it
otherwise`.

## A field or an edge may be named as Go names its own things

**It applies to you** if a field or an edge of yours was renamed, or not
declared, because its name did not build -- a Go keyword (`type`, `range`,
`func`), a function or a constant Go predeclares (`len`, `nil`, `iota`), or
a name the generated code gives its own locals (`x`, `ctx`, `err`) -- or if
your page reads a field named `constructor`, `toString`, `toJSON` or
`valueOf`.

Such a name works now, through everything `pd gen` writes, wherever a field's
name reaches: a field, a unique field, a part of a unique or a plain index,
an edge and an edge in a unique index, with a Guard installed or not, and
named in `list:` (`by`, `with`, `order`, `orders`), `columns:` and
`tenanted:`. A name that meets a member a generator gives the row or its
requests itself, rather than a local or a parameter, is not among these.
What there is to read of it:

- **A constructor's parameters.** `<E>By<Index>` and `<E>GetBy<Index>` name
  each parameter after its part of the index, and a part named as a Go
  keyword is the keyword with `_` after it (protoc-gen-orm-go#12):
  `SpoolByReel(x string, type_ string, range_ string, default_ *TenantRef)`.
  Every other part keeps its name. Before, a keyword was not Go at all
  (`expected ')', found 'type'`) and a part named `x` met the function's own
  local. A constructor is called by position, so nothing you call moves.
- **The page's names.** protobuf-es names a field `constructor` as
  `constructor$`, and so does `entities.ts` now; it wrote `constructor`,
  which no property of the message is. A secret so named was kept in the
  clear by a write waiting on disk, and an edge so named was not taken apart
  from its row. Regenerate with `pd gen --ts`.
- **A named order** (`orders:`) whose name, after its entity's, is another
  entity's name -- Spool's order `reel` beside an entity SpoolReel -- did not
  build (`orderSpoolReel redeclared`, in `server/pd`). It does; the names that
  give way are payday's own, and nothing calls them.

## An enum may be declared inside its entity

**It applies to you** if an enum of yours is declared at the top of its file
only because one declared inside the entity's message did not build.

protoc-gen-go names an enum declared inside a message `<Message>_<Enum>`. The
graph wrote it by its bare name, which is no type, so an entity holding one
did not build (`undefined: apptest.Kind`, in what protoc-gen-orm-ent writes
under `internal/ent`). It is written as protoc-gen-go names it now
(protobuf-orm#7): `Spindle_Kind`.

An enum at the top of a file is as good as it was. Moving one into its
message changes its Go name and its full name, and every line that names it.

## An entity's name is its Go name

**It applies to you** if `pd gen` refuses an entity's name. None of what is
refused generated anything that built.

Every generator writes an entity into Go by its name, so one Go knows by
another name is refused when the graph is parsed (protobuf-orm#7):

- **A name that is not its message's Go name**: `message spool`, which
  protoc-gen-go calls `Spool` -- `app.spool: an entity is written into Go by
  its name, and protoc-gen-go names this message "Spool": name the entity
  so`. The one nobody expects is a letter after a digit, which begins a word
  to protoc-gen-go: `O2m` is `O2M`, and refused the same way.
- **An entity declared inside another message** that an edge names, which Go
  knows as `Shelf_Box` and no entity is named: `app.Shelf.Box: … which a
  message declared inside another is never named: declare the entity at the
  top of its file`.

Each generated before, and did not build, in files the app cannot edit.

## Every app's ent code moves in its imports

**It applies to every app**, and asks nothing of one.

The fork of ent that `pd gen` runs imports every schema's package under an
alias now, `ent<pkg>`, in every file it writes under `internal/ent`
(protobuf-orm/ent#27): `entrobot "…/internal/ent/robot"`, and
`entrobot.FieldAlias` where it wrote `robot.FieldAlias`. The aliased imports
stand in a group of their own after the others, and `runtime/runtime.go`
carries the fork's version. Nothing else in those files moves, and nothing
outside `internal/ent`: your own code imports the packages as it did, under
whatever names it gave them.

To tell that this is all that moved, put the old names back over what `pd gen`
wrote and read what is left:

```sh
cd internal/ent
for p in $(ls -d */ | tr -d /); do
  git diff --name-only --relative -- . | xargs sed -i \
    -e "s/\bent$p\./$p./g" -e "s/^\(\s*\)ent$p \(\"\)/\1\2/"
done
git diff -- .
git checkout -- .   # and back to what pd gen wrote
```

What is left is imports standing in other groups, and the version in
`runtime/runtime.go`. In payday's test app, 107 of the 135 files that moved
were then what they had been, and the other 28 differed only there.

## A name is made to work if it can be, and refused from the first day if not

**It applies to you** if an entity of yours was renamed, or not declared,
because its name did not compile -- `Ctx`, `Err`, `Ok`, `M`, `I`, `T`,
`Name`, `Context` -- or if `pd gen` now refuses a name your schema has.

The rule the generators keep, in the owner's words: **a name is made to work
if it can be; what cannot work is refused from the first day and by name,
never later when a feature is turned on.**

What works now: an entity whose package, its name folded down, is a local or
a parameter of ent's own code, or a package it imports. ent imported the
package under that name, and its own declaration hid it -- `ctx.Id undefined
(type context.Context has no field or method Id)` in `client.go`. Each of
those names builds now, through everything `pd gen` writes.

What cannot work is refused, by the generator that writes what it would meet,
in a sentence `pd gen` says. ent's comes from `ent generate`, after every
plugin has written its files, so the tree is half generated until the name is
changed and `pd gen` runs again:

- **An entity named after what ent writes beside it**: `Tx`, `Dialect`,
  `Predicate`, `Migrate`, `Privacy`, `Runtime`, `Intercept`, `Internal`,
  `Enttest`, `Ent`, `Entql`, `Querier`, `Hooks`, `Interceptors`, `Ql`, `Sql`,
  `Main`, whatever features are on (protobuf-orm/ent#27): `entc/gen: create
  type Tx: schema lowercase name conflicts with the type Tx, and the method Tx
  of the generated Client, …`. Some broke only with a feature on, which is
  the day a schema holding data could least be renamed.
- **An entity named after what protoc-gen-orm-go's store already has**: a
  member, `Next`; a name of the app's package, `Client` or `Builder`; or
  another entity's form, `Box` beside `BoxServer` (protoc-gen-orm-go#11):
  `app.Client: the generated store declares Client in this package already;
  name the entity otherwise`. It generated, and did not build.
- **An edge named `added` or `removed`**, whose getter every mutation has,
  and **a field `name` beside a field `old_name`**, whose getters meet. Neither
  built.

A field named `filter` is one of these, and has an entry of its own below.

An entity renamed for this keeps its rows: say its old name in `formerly:`
([the schema guide](guide/schema.md#formerly--when-you-rename-an-entity)),
and `pd new`'s `Migrate` moves its table
([below](#a-rename-is-moved-before-the-migration-looks-for-it)).

## A field named `filter` is refused

**It applies to you** if an entity of yours has a field named `filter`.

entql gives every query and mutation a method `Filter`, which is also the
getter of a field named `filter`: with entql on, the builders called the wrong
one and did not compile; with it off, which is how `pd gen` runs ent, it
built. The fork refuses the field now whatever the features
(protobuf-orm/ent#27), so that turning entql on is never the day a field
holding data has to be renamed, in the words of what meets a name
([above](#what-meets-a-name-the-generated-code-has-is-refused-by-what-it-meets)):
`entc/gen: Spool.filter: its generated Filter on SpoolMutation meets ent's own
Filter; name it otherwise`.

Rename the field. Its column moves with what it holds by `rename.Columns`,
given an entry of your own beside payday's list, before the migration:

```go
cols := append(slices.Clone(pd.ColumnRenames), rename.Column{Table: "spool", From: "filter", To: "match"})
if err := rename.Columns(ctx, s.Db, s.Dialect, cols); err != nil {
	return err
}
```

## A unique index is a member of the reference, at a number of its own

**It applies to you** if `pd gen` refuses an index of yours. None of what is
refused generated anything an app could have built on.

Every unique index that is not hidden is a member of the entity's reference,
`<E>RefBy<Index>`, named after the index and numbered after its first field.
The graph and the service generator now refuse, by name, what that cannot be
(protobuf-orm#6, protoc-gen-orm-service#10):

- **Two unique indexes that begin with the same field**, or one that begins
  with a field unique by itself: two members of one number. `app.Spool: the
  reference would have 2 members of number 16, index "spot" and index "lit":
  put another field first in one of the indexes, or say its number`. It was
  `field number 16 used more than once`, in a contract you never wrote.
- **An index named `key`**, the reference's oneof, or named as another
  member: `app.Spool: index "key" is named as the oneof of SpoolRef already
  is: name the index otherwise`.
- **A unique index with no name**, which is a member with none: `… a unique
  index is a member of the reference, which is named after the index: name
  it, or hide it`. It was a syntax error in the merged contract.
- **A unique edge**, which no generator writes as a way to name a row:
  `app.Spool.cell: the edge is unique, and this generator does not write an
  edge as a way to name a row in SpoolRef`. It was a panic.

Of two indexes that begin alike, **put another field first in one of them**.
That orders its columns to suit the reference, and an index serves a
condition on its first column, so choose the one whose order you can give up.

The other way out is an index that says its member's number, `{name: "lit",
number: 20, refs: [...], unique: true}`, which the graph reads. **It waits on
the Buf registry**: `number` is in protobuf-orm's schema and not yet in the
copy of it `pd gen` compiles against, `buf.build/orm/orm`, so a schema that
says it does not compile today. Once it is there, a member's number is on the
wire and kept as a field's is.

## A hidden index names no row, and a disabled one is no index

**It applies to you** if an index of yours says `hidden: true` or `disabled:
true`.

A **hidden** unique index is kept unique by the database, and is no member of
the reference: no `<E>RefBy<Index>`, no case of the oneof, no `<E>By<Index>`
or `<E>GetBy<Index>`, in the Go, the contracts or the page's TypeScript
(protoc-gen-orm-service#10, protoc-gen-orm-go#10, protoc-gen-orm-ent#35). The
service generator wrote a member and a message for it all the same, though
the schema said a hidden index is excluded from them; code of yours that
names a row by one does not compile now. Name the row by its key, or make the
index visible. payday's own generator read a hidden index as a name a request
might carry and resolved one where a Guard is installed; it does not.

A **disabled** index is not there (protobuf-orm#6): not in the database's
schema, not in the reference, and not a member that meets another's number.
It was written everywhere, as if it were not disabled. A database made while
it was keeps the index, and a unique one goes on refusing what it refused:
the migration drops no index the schema no longer declares. Drop it once,
`DROP INDEX <table>_<name>;`, as the index an edge to its own kind left
([below](#an-edge-to-its-own-kind-is-many-to-one)).

## A zero in an index is a value in `Ref()`

**It applies to you** if your code calls `Ref()` or `Pick()` on a message
that has no key -- one you filled in part, to find the row it describes --
and an index of its entity holds an integer, a float or a bool.

`Ref()` names a row by the first of its keys the message holds, the key
first. An integer in an index was taken as held only when it was not 0, so
the row whose unique index holds a 0 -- a unit at ordinal 0 -- was not named
by the index that finds it: `Ref()` went on to the next key, or answered
nil. protoc-gen-orm-go asks now (protoc-gen-orm-go#9):

- **In an index of more than one field**, an integer or a float is asked as
  a bool is: by its `Has` where it has presence, and not at all where it has
  none. A zero there is a value.
- **The index is set when one of its parts says so**: a string that is not
  empty, an edge, a field with presence. Where no part can say -- integers,
  floats and bools without presence -- it is set when any part is not its
  zero, so the row at zero in every part is not named by it.
- **A field that is the whole key** -- a unique field, an index of that one
  field -- keeps `!= 0`, and a bool alone without presence is a key only when
  it is true: with no other part to say the key is meant, its zero has to go
  on meaning "not said". It was a key in every message, an empty one too. An
  enum keeps `!= 0` everywhere.

So a half-filled message names more than it did. `{kind: "arm"}`, its `rank`
left out, names the row `(arm, 0)` by an index over both where it named
nothing, and a Get by it answers that row, or NotFound. A message meant to
name nothing has to hold nothing that an index reads. payday itself decides
nowhere from a message whether a key is set: what it writes, and what the
page reads, name a row by its key.

## A list edge is refused for good

**It applies to you** if `pd gen` refused a list edge of yours, or you were
waiting for one to be written.

protoc-gen-orm-ent does not write a list edge and will not
(protoc-gen-orm-ent#35), and its refusal says how the list is read instead:
`app.Shelf.cells is a list edge, which protoc-gen-orm-ent does not write:
declare the single side alone, and read the list by the other entity's List
filtered by its edge`. A Shelf's cells are `CellService.List` with a filter
on Cell's `shelf`.

## An edge to its own kind is many-to-one

**It applies to you** if an entity of yours has a single edge to its own kind
and nothing declares its other side -- `Cell within = 20` on `Cell`, a
parent, a manager, a predecessor -- and a database was made before this
payday.

protoc-gen-orm-ent wrote such an edge as ent's one-to-one, with its column
UNIQUE: two cells could not be within one, and a second was refused
`AlreadyExists`. It writes it as ent's many-to-one now (protoc-gen-orm-ent#20):
any number of rows may point at one, and pointing a row at another writes
nothing of any other row. What it generates for it:

- **The ent schema** has two statements for the edge, `edge.To("<edge>_inverse",
  T)` holding the foreign key under the name it had, and `edge.From("<edge>",
  T)` reading it, so the ent code of the entity gains a `<edge>_inverse` edge
  (`QueryWithinInverse`, `WithWithinInverse`). Your Go that names the edge
  itself is unchanged. An entity that already has a field or an edge called
  `<edge>_inverse` is refused by `pd gen`, in a sentence naming both.
- **The column** `<edge>_id` is no longer UNIQUE in the schema, and a
  database made from it has no unique index on it.
- **A database made before** keeps the index, `<table>_<edge>_id_key`
  (`cell_within_id_key`), and with it the refusal: the migration drops no
  index the schema no longer declares, and the schema check a server makes
  before serving does not notice one. Drop it once, on SQLite or PostgreSQL:
  `DROP INDEX cell_within_id_key;`. `pd new`'s `Migrate` does not hand
  `schema.WithDropIndex(true)` to the migration, which would drop it and every
  other index the schema does not declare.
- **The foreign key** keeps its name, `<table>_<table>_<edge>`, so nothing else
  moves in the database.

## An entity may be called what the ent generator names its own, and a name it cannot take is refused

**It applies to you** if an entity of yours was renamed, or not declared,
because a name did not compile: `Record`, `Previous`, `Pred`, `Doc`, or
another name of something protoc-gen-orm-ent writes in `server/bare`. Or if
an entity is named after a member of the generated `Store` or `Server`, a
proto file of yours is `store.proto`, or an edge of yours is a list.

protoc-gen-orm-ent imports each entity's ent package as `ent<Entity>` in
every file it writes (protoc-gen-orm-ent#17), as payday has since payday#174,
so its locals and declarations meet no entity: `Record`, `Request`, `Doc`,
`Join`, `Previous`, `Pred`, `Req` and `Q` build, through everything `pd gen`
writes. What it writes into `server/bare` moves in every app, and only in
its imports and what they qualify.

What it cannot take, `pd gen` refuses, in the generator's words, before
anything is written:

- **An entity named after a member of the generated `Store` or `Server`** --
  `Db`, `Rec`, `Scope`, `Mint`, `Now`, `Store`, `WithDriver` -- since the
  `Server` has a method named after each entity: `app.Scope: the generated
  Server has a method named after each entity, and Scope is already a field
  of the generated Store; name the entity otherwise`. It generated, and did
  not build.
- **A proto file whose server would be written where the store is**, a
  `store.proto` with an entity in it: `app/store.proto: its
  server would be written to …, which is the generated store's own file; name
  the file otherwise`. buf kept one of the two files and dropped the other
  without a word.
- **A list edge**, `repeated Cell cells = 16 [(orm.edge) = {}]`, which no form
  of has built: `app.Shelf.cells is a list edge, and protoc-gen-orm-ent does
  not write one yet: declare the single side alone`. The single side is the
  other entity's edge to this one; a `repeated` field of messages with no
  `(orm.edge)` is a column, as it was. It is refused for good now, in other
  words ([above](#a-list-edge-is-refused-for-good)).

## A field's accessors are the ones protoc-gen-go wrote

**It applies to you** if an entity of yours has a field protoc-gen-go does not
name by folding its name -- `build`, whose accessors are `GetBuild_` and
`HasBuild_` and whose builder field is `Build_` -- or if your app runs the
generators with a buf template of its own and generates its messages with an
API other than the opaque one.

protoc-gen-orm-ent, protoc-gen-orm-go and payday's own generator wrote an
accessor as `Get` and the field's name, and a field like `build` did not
compile in `server/bare`, in the query code, or in `server/pd` where a List
filters on it. Each asks protogen now (protoc-gen-orm-ent#21,
protoc-gen-orm-go 80c9bae), and so takes the messages to be generated with
the API `pd gen` gives protoc-gen-go, the opaque one, unless told otherwise.
`pd gen` tells them nothing, and needs nothing.

A template of your own that gives protoc-gen-go `default_api_level` or
`apilevelM<file>` gives the same to `protoc-gen-orm-ent`, `protoc-gen-orm-go`
and `protoc-gen-pd`; a file's own `features.(pb.go).api_level` is read by all
of them. protoc-gen-orm-ent refuses messages of the open API, which writes
no setters.

## A reference that names nothing is InvalidArgument with relations installed

**It applies to you** if your app installs a `relation.Guard`
(`walled.WithRelations`) and your code, a client, or a test sends a reference
that names nothing -- an empty one, an empty key, a slug with nothing in it,
with no tenant, or with an empty or a malformed tenant -- as an edge an
`Add`, an `AddMany` or a `Patch` sets, or as a `List` filter's edge, and
reads the `NotFound` or the empty page that came back; or names the row of
a `Get`, `Patch`, `Apply` or `Erase` by a slug whose tenant is an empty
reference, where the Guard decides `Tenant`, and reads its `NotFound`, or
an `Erase` that succeeded.

Such a reference is now sent on as it is, not resolved and not asked about
as a row to read, and a request whose only fault it is is refused
`InvalidArgument`, in the words and field path the server answers with no
Guard (`"key not set: Robot"`, `"slug.tenant: key not set: Tenant"`). It was sent
on as a reference to no row: a write answered `NotFound` (`"Holder:
referenced entity not found"`, `"Robot not found"`), a `List` an empty page,
and an `Erase` erased nothing and succeeded. The adapter is no longer asked
about the target's `pdid.None` for it; a write's `relation.Item.Edges`
carries such an edge as a `Link` to the zero identifier, as it does a key
that is no identifier, and the write is still asked: on a sink with no gate
in front, an adapter that refuses a write whose parent it cannot name -- the
SpiceDB one does -- answers `PermissionDenied` before the request is
validated, as it did before. Through the gate, which reads an `Add`'s and a
`Patch`'s edge as a `Get` first and answers `InvalidArgument`, the one edge
whose answer changes is a slug with an empty tenant, where the Guard decides
`Tenant`. A request with a second fault may be answered for that one: an
`Add` on a sink with no gate in front that also names a row by a name nobody
has is now `InvalidArgument` for the edge where it was `NotFound` for the
name, as such an `Add` already could be for another mistake.
Nothing changes without a Guard. See
[What a caller is answered](guide/relationships.md#what-a-caller-is-answered).

## A write that takes a row out of its parent asks the row, on SpiceDB

**It applies to you** if your app installs `relationspicedb` and a `Patch` or
an `Apply` of an entity it decides clears one of the entity's parents -- a
robot's optional cell, by `cell_null` or by a document that removes `cell`.
With no such write, nothing changes.

Such a write is now asked `clear_<field>` of the row itself, beside its
`patch` -- `robot:<robot>#clear_cell` -- and needs both, where it was decided
by `patch` alone. Until your schema defines the permission, every such write
fails `Unavailable`, as a permission the schema lacks always has. Add it to
the row's definition, with the relation to the parent it is left under if
the rule names one, and write that relation's tuples:

```zed
definition robot {
	relation tenant: tenant
	relation cell: cell
	// ...
	permission clear_cell = cell->operator + tenant->admin
}
```

The parents are the table's, or the one `Options.Parents` names, as for
`add_<type>`; clearing an edge that is no parent asks nothing more. An
adapter of your own is handed the fields such a write clears in the new
`relation.Item.Cleared`. See
[What it asks](guide/relationships.md#what-it-asks).

## A read the relations refuse is PermissionDenied

**It applies to you** if your app installs a `relation.Guard`
(`walled.WithRelations`) and your code, a client, or a test reads `NotFound`
from a `Get`, `Patch`, `Apply` or `Erase` -- or an RPC of your own that reads
through one -- as "this caller may not see it".

A row the engine refuses the caller a read of, named by key or by a name of a
row in the caller's tenant, is now `PermissionDenied`, "relations: this caller
may not read this", where it was `NotFound` (an `Erase` erased nothing). It is
decided before the row is looked for, so by key it is the same whether the row
is there or not; a name of no row the caller can see is still `NotFound`, and
a `List` still answers without the row. An entity `Watch` opened on a refused
row is refused; one that sent the row says it gone when it is refused later,
as before. A key that is no payday identifier is not put to the engine, and
is answered as with no Guard. A reference that names nothing -- none, an empty
one, an empty slug -- as the row of the call is now refused `InvalidArgument`
as with no Guard, where it was `NotFound` and an `Erase` of it succeeded,
erasing nothing. Three answers still differed from no Guard's even when the
adapter allowed everything: a row whose key `pd.Minter()` did not make, which
still does, and a slug of the call's own row whose tenant is an empty
reference when the Guard decides tenants and an edge whose reference names
nothing, which no longer do (the entry above); see
[What a Guard that allows everything changes](guide/relationships.md#what-a-guard-that-allows-everything-changes).

Code that tells a refused read from any other `PermissionDenied` -- the
write's, "relations: this caller may not make this write" -- asks
`relation.IsUnread`; an `AddMany`'s item refused so carries the same words
after `items[i]: `, which it does not match. See
[What a caller is answered](guide/relationships.md#what-a-caller-is-answered).

## A relation adapter is asked about writes

**It applies to you** if your app installs a `relation.Guard`
(`walled.WithRelations`): an adapter that answered reads, and anything but
`relation.Read` with no, now refuses every `Add`, `Patch`, `Apply` and `Erase`
of the entities it selects, `PermissionDenied`.

The same Check a `Patch`, an `Apply` or an `Erase` makes of the row it names
now carries `relation.Patch` or `relation.Erase` beside the read, and an `Add`
and every item of an `AddMany` are asked as `relation.Add`, with the edges the
row is put under in the new `relation.Item.Edges`. Answer them -- an `Add` by
its parents, since the engine holds nothing about a row not made yet -- or
`Skip` the RPCs whose writes the relations are not to decide.
`relation.Item.Previous` and `relation.Item.Value` are gone; nothing ever set
them. See [Ask a relationship engine](guide/relationships.md#install-relations-reads-and-writes).

## A session's deadlines are what a store keeps

**It applies to you** if your session store is a table (`authsession.Store`
over a database) and your code or tests compare the session `Sessions.Mint` or
`Sessions.Read` answered with the row, to the nanosecond.

The deadlines `authsession` computes from the clock -- the `Expires` and `Idle`
that `Mint` fills when it is handed none, and the `Idle` a `Read` moves -- are
cut to the microsecond before they are stored, so what is answered is what a
later read gives on a store that keeps microseconds, as PostgreSQL's
`timestamptz` does. **A time you hand in is left exactly as it is**:
`DateAuthenticated` is when somebody proved who they are and is never touched,
and an `Expires` or `Idle` you set is yours. If your store is a table, hand in
what a table keeps (`t.Truncate(time.Microsecond)`), or cut it where the store
writes it. Nothing stored changes.

## A time written is what the database keeps

**It applies to you** if your app's tests or code compare a time an `Add`
answered, or a time you handed to a write, with the nanosecond -- with what a
clock said rather than with what was stored -- or keep a version taken from an
`Add`'s answer, or look a row up by a time. Regenerate (`go tool pd gen`) with
`protoc-gen-orm-ent` at `v0.0.0-20261128022808-7cf4f3348db4` or later
(protobuf-orm/protoc-gen-orm-ent#28) and this payday; `go get -tool
github.com/protobuf-orm/protoc-gen-orm-ent@main` brings the generator
(payday#324).

Every time the store writes is now cut to the microsecond, on SQLite as on
PostgreSQL, which keeps no more: the stamps (`date_created`, the version, an
erase's mark, whatever a `bare.WithClock` clock says), a time a caller hands to
an `Add` or a `Patch`, and what payday writes of its own -- the trail's archive,
what is owed an erasure, an entitlement's row and its window, the outbox and the
event it carries, the access record. An `Add` answered the row as it built it,
with the clock's nanoseconds, and on PostgreSQL that was a version no read gives
again; it is now the version a read gives, everywhere, and a test on SQLite sees
what PostgreSQL would. A read-back after an `Add` done only to have the stored
version is no longer needed. A version moves in steps of a microsecond, and two
writes of one row within one microsecond leave the same version.

Nothing stored before changes, and nothing is migrated: what is compared -- the
version a `Patch` tests, a filter, a cursor, a reference -- is compared as it is
sent, so a row written earlier, which on SQLite can hold nanoseconds, is read and
patched with the version a read gives of it, as before. The same rule means a
reference by a time names what is stored: a lookup by a time you handed in with
digits below the microsecond finds nothing on SQLite, and on PostgreSQL only
where the driver cuts the parameter. Look a row up by its key or by the time the
store answered. Two rows of a unique index over a time that are less than a
microsecond apart now collide on every database, as they always did on
PostgreSQL.

A test that compared an answer with a clock's nanoseconds compares it with the
time cut: `at.Truncate(time.Microsecond)`.

## A recorder's failure keeps its cause

**It applies to you** if your app reads the error of a write to decide what to
do with it -- tries a transaction again when the store aborted it, tells a
deadlock from a refusal -- or counts the `Internal`s it answers. Regenerate
(`go tool pd gen`) with `protoc-gen-orm-ent` at
`v0.0.0-20261127181046-80ed333182e8` or later
(protobuf-orm/protoc-gen-orm-ent#27); `go get -tool
github.com/protobuf-orm/protoc-gen-orm-ent@main` brings it.

The error a write answers when a recorder fails -- the trail, the outbox, the
access record, or one of yours -- was a status whose words were all that was
left of what the recorder returned. It now unwraps to it: `errors.As` and
`errors.Is` reach the driver's error and the context's, as they do for an
error of the row's own statement, so a deadlock reads the same whichever of
the transaction's statements the database aborted. And a caller who left while
the recorder wrote is answered `Canceled`, or `DeadlineExceeded` for a deadline
that passed, where it was `Internal`; a context's error from a recorder on a
call still live stays `Internal`.

Nothing on the wire moves otherwise: the code is `Internal`. What its words
are is [a recorder's failure answers fixed words](#a-recorders-failure-answers-fixed-words).

## A server's `Close` closes its `Watch`

**It applies to you** if your server's `Close` does not close its `Watch`. The
scaffold's has since the NATS broker (payday#279, `a2d0d83`):

```go
func (s *Server) Close() error { return errors.Join(s.Watch.Close(), s.Db.Close()) }
```

An app scaffolded before that, or one that wrote its own `Close`, does not --
two apps are in that state as this is written. Add `s.Watch.Close()`, before
the database pool is closed.

`(*watch.Watch).Close` closes the broker it was built on, and the `postgres`
broker can now be closed: it ends its listener and its publisher and closes
their connections. Without that, on `watch.broker: postgres`, every server
built kept two connections and two goroutines until the process exited --
nothing grows in a deployment that builds one server, and a test suite that
builds one a test ran out of PostgreSQL's connections about thirty tests in.
The `memory` broker closes too, and ends the subscriptions it handed out.

## A caller who left is answered `Canceled`, by `auth` too

**It applies to you** if the app has an `auth.TokenStore` of its own (or an
`auth.Resolver` that reads a store) and it returns `auth.ErrUnavailable` for a
read its caller cancelled, so that the caller is not told `Unauthenticated`.
It need not any more, though it may: with the call's context ended, whatever
the store returns ends the call `Canceled` or `DeadlineExceeded`, and returning
the context's error is enough. Nothing breaks if it is left as it is. A
cancelled call writes no record of the server's own; a passed deadline writes
the one it wrote before, which names the store that was slow.

## A service overlay no longer says a generated field again

**It applies to you** if a `proto/ext/<pkg>/*_svc.ext.proto` declares a
message the generated contract has -- an `Add` request, a `List` request --
and says in it a field that message already has: at a number it has, or under
a name it has at another number. `go tool pd gen` now refuses it, naming the
file, the message, the number and both lines:

```
machine_svc.ext.proto: message MachineAddRequest says field 9 again, which the contract's message already has.

    the contract's: int64 hours = 9 [features.field_presence = IMPLICIT];
    the overlay's:  int64 hours = 9 [deprecated = true];

The merge would take the overlay's field whole -- its type, its presence and its options -- and keep nothing the generator said of it: what the generator wrote, and every layer and client written against that, would be reading another field. Nothing would say so.

An overlay **adds**. Add what is wanted at a number MachineAddRequest leaves empty, under a name it does not use; or, if a different request is wanted, give it an RPC of its own under its own name
```

Before, the merge took such a line in place of the generator's field and `pd
gen` said nothing: the field had the overlay's type, presence and options, and
lost whatever the generator had said that the overlay did not.

**What to do:** take the line out. If something was wanted beside the
generated field, add it as a field of its own at a number and a name the
message does not have. If a different request was wanted -- another type,
another meaning -- declare an RPC of your own with its own request, as the
[schema guide](guide/schema.md#an-rpc-of-your-own) shows.

An overlay that only adds -- new fields at new numbers, messages and RPCs of
its own -- is untouched.

## The page package's floor is 0.1.6

**It applies to you** if the app has a page (`ts/package.json`) and its
`@lesomnus/payday` is older than 0.1.6. Until 0.1.6 was out, a caret of
`^0.1.2` through `^0.1.5` installed 0.1.5. `go tool pd doctor` says so:

```
ts has @lesomnus/payday 0.1.5, older than 0.1.6 -- payday's half of the page: on an older one a list opens a Watch the server refuses for every list over a tenant, an edge or a field, and reads each such list twice

    go tool pd upgrade
```

Before 0.1.6, a list query opened a `Watch` over whatever filters the list
had. A generated `Watch` takes only filters that each name a row and refuses
the rest with `InvalidArgument`. So every such list was refused at once, read a
second time, and never live. Nothing broke, but the server logged a refusal for
each list shown. From 0.1.6, a list opens a `Watch` only over the rows it names.

`go tool pd upgrade` moves the page to `^0.1.6`, installs it, and says why as
it does:

```
pd: @lesomnus/payday 0.1.5 -> ^0.1.6: below 0.1.6, payday's half of the page: on an older one a list opens a Watch the server refuses for every list over a tenant, an edge or a field, and reads each such list twice
```

An app that meets this floor coming from a payday before 2026-11-23 meets the
rename of a grant's end in the same run, in its page as in its Go:
[`date_expires` is `date_expired`](#date_expires-is-date_expired), below.

## An RPC of your own no longer answers a secret

**It applies to you** if an entity declares a field `(payday.field) = {secret:
true}` and an RPC of yours answers that entity, itself or inside a message of
yours -- or a generated verb of another entity answers it through an edge.

The Secret layer cleared a secret from the generated verbs of the entity that
declared it, and passed everything else through. It now clears one from every
answer that can hold it, at any depth and in each message a stream sends; see
[a field about a person](guide/schema.md#a-field-about-a-person). So an RPC
that answered a secret through the entity's message no longer does, and a
client that read it there reads an empty field.

- **An RPC meant to hand a secret over once** -- a key, at the moment it is
  made -- answers it in a field of the answer's own, beside the entity rather
  than in the entity's secret field. Only an entity's field can be declared
  `secret`, so the layer leaves that one alone.
- **A handler that cleared the field by hand** before answering may stop: the
  layer clears it on the way past.

## `crud` is gone, and so is an `Apply` nothing asked for

**It applies to you** if an `(orm.message)` of yours, in `proto/` or in an
overlay under `proto/ext/`, says `crud` in its `rpc`; if anything of yours
calls an `Apply` -- Go, a page, a test, a script; or if a layer, a policy or a
test of yours names one. `orm` no longer has `crud`
(protobuf-orm/protobuf-orm#4), and the generators payday builds on write each
verb only where the entity names it (payday `809d6b8`, `38c291d`, `4d273bd`).

- **Each verb is named.** `rpc: {crud: true}` was
  `rpc: {add: {}, get: {}, patch: {}, erase: {}}`, and what a verb takes is
  said inside it as before (`add: {many: {}}`, `erase: {hard: {}}`); a list
  and a watch are declared where they were. `go tool pd gen` and `go tool pd
  doctor` refuse a schema that still says `crud`, before buf runs, naming each
  place and the line to write instead, where buf alone would say only `cannot
  resolve message field name for orm.RpcOptions`:

  ```
  proto/app/thing.proto:12: says `crud` in an (orm.message)'s rpc
  ```
- **A verb not named is not served**, so a `disabled: true` that turned off one
  of `crud`'s four goes with it: name the ones you serve and leave the line out.
  An overlay of payday's `Holder` or `Tenant` is the one place `disabled` still
  means something, since payday names their verbs
  ([switching a verb](guide/schema.md#switching-a-verb-of-paydays-holder-and-tenant)).
- **An `Apply` is there only where the entity says `apply: {}`.** It came with
  every `Patch`; after `pd gen` an entity without the word has no
  `<E>ApplyRequest`, no RPC, no client method and no command. Search the app's
  code, its page and its tests for `Apply(`, `ApplyRequest` and
  `.method.apply`, and give `apply: {}` to the entities something calls it of.
  An `Apply` and no `Patch` is a shape of its own: `rpc: {add: {}, get: {},
  apply: {}}`.
- **payday's own entities serve none.** `Holder`, `Tenant` and a past's `Fact`
  have no `Apply`; `Audit` has `Add` and `Get` and none of `Patch`, `Apply` or
  `Erase`, which its layer refused to everybody. An overlay of `Holder` or
  `Tenant` asks for the `Apply` it calls with `rpc: {apply: {}}`.
- **What was written about an `Apply` nothing serves goes.** A layer's
  override of `Apply` on an entity that has none now overrides nothing and is
  never called, and a refusal of one -- in a layer, a policy rule naming
  `/<pkg>.<E>Service/Apply`, a test that it is refused -- is about an RPC that
  is not there. Delete them; a test that calls one no longer compiles.
- **`buf.build/patch/patch` may be unused.** A contract imports
  `patch/patch.proto` only for an `Apply`'s document, so an app none of whose
  entities says `apply: {}` may drop it from `deps` in its `buf.yaml`.
- **An `Erase` the database refuses** because another row still names the row
  is `FailedPrecondition`, where it was `Unknown` in the driver's words.

[Upgrading](guide/upgrading.md#8-onto-the-payday-where-each-verb-is-named) is
the same move in the order to do it.

## A `select` answers only what it names

**It applies to you** if your code, your page or your tests call a `Get` with a
`select` and read a field of the answer the select did not ask for, or send a
`List` request with a field 6 of their own. A `Get` or `List` with no `select`
answers every field, as before (payday `b678e55`, `4c03f01`, `6eac964`).

A `Get` that selected some fields answered every other field as its zero, read
from a row the query had not read it from: a `string` empty, a timestamp a
message of year one (`"dateUpdated": "0001-01-01T00:00:00Z"`), and sent back as
a `Patch`'s version it was refused. What the select did not ask for is now
**cleared** from the answer -- through the Sink, so on every port and for every
caller in the process: a column whose switch is off, unless `all` is on, and
inside an edge the select fills, what that edge's own select did not name, to
any depth. The identifier, an edge nobody selected (an identifier alone, as
before) and a field the select has no word for are left as they were.

- **A message field reads nil.** `GetDateUpdated()` is nil where it was a
  timestamp of year one, and `GetDateUpdated().AsTime()` is 1970-01-01, the
  zero of a nil timestamp, where it was `0001-01-01`. Over JSON the field is
  absent. A scalar reads its zero, as it did.
- **How to find such a read:** every `Select` your code builds -- in Go a
  `<E>Select` handed to a `Get` or a `List`, in a page the `select` of a query
  -- against the fields read off what it answers; and the tests that compare
  such an answer with `time.Time{}`, `0001-01-01` or a whole message. Select
  what is read, or `all: true`.
- **A `List` takes a `select` too**, at field 6 of every `<E>ListRequest`, and
  each row is what a `Get` of it with that select reads. An overlay that adds a
  field 6 to a list request is refused by `pd gen`; move it to a number the
  request leaves empty.
- **A select goes eight levels deep at most**, the entity's own fields the
  first and each edge one more; a deeper one is refused before anything is
  read, `InvalidArgument`: *select: 9 levels deep, and a select goes 8 at
  most*.

## An error that carries no status is answered `Internal`

**It applies to you** if a handler, a layer or an interceptor of yours returns
an error that is not a gRPC status -- `errors.New`, `fmt.Errorf` without a
status inside it, an error of a store or a library handed up as it came -- and
somebody reads what the caller is told: a page that shows an error's message,
a client or a test that compares the code or the words (payday `df29a8d`).

gRPC answered such an error `Unknown`, in the error's own words, so a sentence
written for the caller reached the caller -- and so did a store's, naming its
database, user and address. The outermost step of every chain `grpcx.Serving`
begins now answers it itself, and nothing of its words reaches the caller:
`Unavailable`, *the server could not reach what it stores in; try again*, where
the store or a connection was not reached; `Canceled` or `DeadlineExceeded`
where the call's context ended; `Internal`, *the server failed to answer this;
it is on its log*, for everything else. The error is logged once at `ERROR`
([what a handler's error becomes](guide/server.md#what-a-handlers-error-becomes)).

- **A sentence meant for the caller is a status.** Give it the code that says
  what kind of answer it is -- `status.Error(codes.FailedPrecondition, …)`, or
  `pderr`'s refusals, `pderr.Invalidf` for a field
  ([refusals](guide/errors.md#1-refusing-on-the-server)). A status wrapped in
  `fmt.Errorf("…: %w", err)` passes, in the wrapper's words.
- **How to find them:** the `return` statements of handlers, layers and
  interceptors whose error is `errors.New(` or `fmt.Errorf(` with no `%w` of a
  status, or a sentinel `var Err… = errors.New(…)` that reaches a caller; and
  the tests and page code that expect `codes.Unknown`, `Code.Unknown` or an
  error's words.

## TLS material is a value, not a file's name

**It applies to you** if a configuration of yours says `server.tls` or a
dial's `tls` (a `config.DialConfig`), or your own configuration types embed or
build one (payday `6365b6e`).

| was | is |
| --- | --- |
| `server.tls.cert_file`, `key_file`, `client_ca_file` | `server.tls.cert`, `key`, `client_ca` |
| a dial's `tls.ca_file`, `cert_file`, `key_file` | `tls.ca`, `cert`, `key` |
| `config.TlsConfig.CertFile`, `KeyFile`, `ClientCAFile` (`string`) | `Cert`, `Key`, `ClientCA` (`ref.String`) |
| `config.DialConfig.CAFile`, `CertFile`, `KeyFile` (`string`) | `Ca`, `Cert`, `Key` (`ref.String`) |

Each new key holds the PEM itself, `${file:/path}` or `${env:NAME}`, so a file
that named a path writes `cert: ${file:/run/tls/tls.crt}`. They are read when
the listener or the connection is built, as the files were.

- **A configuration file** that still says a `_file` key is refused where it is
  read, `nothing reads this key`, before anything is served.
- **An environment variable** of an old name (`<APP>_SERVER_TLS_CERT_FILE`) is
  read by nothing, which the loader reports and does not refuse: a deployment
  that set its certificate only that way comes up without TLS. Rename it with
  the key (`<APP>_SERVER_TLS_CERT`, holding `${file:…}` or the PEM).
- **Your own types** that held a `config.DialConfig` or a `TlsConfig` follow
  the fields: Go that read `CAFile` as a path reads `Ca`, and one that set a
  path sets `Ca.SetFile(path)`.
- **Your docs, charts and examples** that say the old keys say the new ones.

## `date_expires` is `date_expired`

**It applies to you** if anything of yours reads or writes the end of a grant
or of an identity: Go, a page, a test, a script reading JSON, or a deployment
with rows in the app's copy of payday's `Entitlement` (payday `25bdd81`).

A grant's end is named for its event in the past tense, at the same number and
of the same type, so protobuf on the wire is unchanged and every name moves:

- **The messages:** `date_expired` in `EntitlementGrant`,
  `TokenIntrospectResponse` and payday's `Entitlement` entity, so `GetDateExpired()` in Go and
  `dateExpired` in JSON and in a page, where it was `dateExpires`. A script
  that reads `.dateExpires` out of an answer reads nothing.
- **payday's Go:** `auth.Identity.DateExpired`, `entitle.Row.DateExpired`,
  and authoidc's claims of the same moment. `go build` names each place.
- **A page:** its own generated code, `ts/gen/<app>/payday/entitlement_pb.ts`,
  which `pd gen --ts` writes; `npm run check` names each place as a property
  `dateExpires` that does not exist on `Entitlement`. The package's own copies
  of `EntitlementGrant` and `TokenIntrospectResponse` are not among its
  exports.
- **Stored rows:** the column of the app's copy of `Entitlement` is renamed
  and nothing is carried for it (`pd.ColumnRenames` holds none), so a
  migration on this payday makes `date_expired` empty beside the old one. A
  deployment with data renames it once, before it migrates:
  `ALTER TABLE entitlement RENAME COLUMN date_expires TO date_expired;`

A standard's names stay: a JWT's `exp`, `expires_in`, a cookie's `Expires`.

## The HTTP listener serves `server.tls` too

**It applies to you** if your app serves HTTP (`server.http`) and was made by
`pd new` before payday `364852e`, or wrote its own `serveHttp`, and a
deployment of it says `server.tls`. `pd gen` writes no `cmd/serve.go`, so the
change is yours to make.

The gRPC listener used `server.tls` and the HTTP one did not: with a
certificate configured, the browser port served plaintext and asked for no
client certificate. In `serveHttp`, resolve `c.Server.Tls.Server()` before
`net.Listen` and return its error, set what it answers on
`http.Server.TLSConfig`, and serve with `srv.ServeTLS(l, "", "")` when it is not
nil and `srv.Serve(l)` when it is -- what `pd new` writes now, and [serving a
browser](guide/server.md#9-serving-a-browser) says why. With an empty `tls`
block both stay plaintext.

## `pd upgrade` needs the page's generator first

**It applies to you** if your app has a page (`ts/package.json`) and runs `go
tool pd upgrade`, with or without `--payday`, in a checkout where `ts` has not
been installed: a fresh clone, a CI job, a worktree.

The page is generated with the rest, so `pd upgrade` asks for its generator
(`protoc-gen-es`, in `ts/node_modules`) before anything moves, and stops at
once without it:

```
protoc-gen-es is not installed: the page is generated with the rest, so its generator has to be installed first -- npm ci, in ts
```

Run `npm ci` in `ts` first; where `ts/package.json` does not list
`@bufbuild/protoc-gen-es`, the line says to install it. It has been so since
payday `a9a2ebe`, and is entered here because apps moving in November 2026
met it all the same; see
[upgrading payday](guide/upgrading.md#4-upgrading-payday).

## What payday's own schema keeps for a client another app generated

An app's Go client -- the package `pd gen` writes beside its schema, the
`*.pb.go`, `*_grpc.pb.go` and `*.g.go` that roster ships as `rstr` -- is
linked by other apps. Their process has one payday, the newest any of its
modules asks for, so the client often runs on a later payday than the one that
generated it. For payday's own schema that holds: **a client generated by an
earlier payday runs unchanged in a process linking a later one** across every
change to it that is kept below. A change that is not kept is entered on this
page, as one that asks an app to upgrade another app first.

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

A change that is not kept is made on purpose or not at all. Its pull request
says so in `buf.yaml`'s `breaking.ignore_only`, for that one change, and enters
it here, newest first, naming each file the exception names, in this form:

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
