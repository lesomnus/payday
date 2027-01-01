# Known limits

How far each part of payday goes today, in one list. A limit here is how a
supported feature behaves, and nothing on this page is a fault to wait out: build
on what it says. It is not [what is
experimental](migrating.md#what-is-experimental), which is about features that may
change or go away, nor [what payday was decided not to
be](runtime.md#7-what-payday-does-not-do).

- [The schema and generation](#the-schema-and-generation)
- [The wire](#the-wire)
- [Stored data](#stored-data)
- [Authentication](#authentication)
- [Tenancy and authorization](#tenancy-and-authorization)
- [Live data, the past and meters](#live-data-the-past-and-meters)
- [Search and notifications](#search-and-notifications)
- [The trail and audit](#the-trail-and-audit)
- [Files](#files)
- [Configuration, serving and operations](#configuration-serving-and-operations)
- [The commands and the templates](#the-commands-and-the-templates)
- [The browser](#the-browser)
- [Dependencies](#dependencies)

## The schema and generation

- **Option numbers may meet another project's.** payday's options are extensions
  46001 to 46301 of protobuf's options messages and protobuf-orm's are 45001 to
  45102. They are in neither protobuf's global extension registry nor the range it
  leaves for use inside one organization, 50000 to 99999, so nothing keeps another
  project from the same number. A schema that imports both is refused by the compiler
  (`extension with tag 46001 for message google.protobuf.MessageOptions already
  defined`), and a Go program that links the generated code of both stops as it
  starts. An app cannot renumber payday's: use the other project's options in a
  schema and a program that payday's are not in, or have that project move.
- **The option schema has one label, and it moves.** `buf.build/payday/payday:dev`
  is payday's `main`, and no label names a release. What an app builds with is the
  commit in its `buf.lock`; `buf dep update` takes whatever `main` is then, and
  `pd upgrade --payday` is the way to move it with payday.
- **Which exported Go names are for an app is not marked.** The ones the guides
  use are. Others, in payday and in the generated `server/pd`, are exported
  because generated code in another package calls them, and one may change with no
  entry in [Migrating](migrating.md).
- **`formerly` keeps an entity's table and word, not its command.** A renamed
  entity's command on the app's binary takes the new name. Add the old one with
  [`Tree.Alias`](guide/commands.md#another-word-for-a-command).
- **An option that names a field by name alone follows the name.** In `list` a
  field is `{name, number}` or either half, and `tenanted` and `search` take a name
  and nothing else. Rename a field and give its old name to another, and such an
  option reads the other one, with nothing said. Write both halves where an option
  takes them, as meters and accounts require: `pd gen` then refuses the two when
  they disagree. For the rest, look at the options when you reuse a name.

## The wire

- **A patch on the wire is only as stable as `protobuf-patch`.** The `Apply`
  requests hold a `patch.Patch`, a message of a library that is before its v1.0.0
  and says that its schema changes in place, field numbers included. payday
  promises nothing of that message beyond the version payday itself requires: a
  client and a server built with different ones may misread each other's patches.
  Move both together, or use `Patch`, which has none of it.
- **The session endpoint and the sign-in page refuse in plain text.** The JSON
  body of a refusal ([errors](guide/errors.md#what-status-a-code-is-over-http)) is
  a call's. `auth/authsession` and `authoidc.Page` answer a status and a line of
  text, so a page reads their status.
- **The functions a CEL filter may use are the CEL library's.** They are the
  standard library of the `cel-go` payday requires. Both the set and what an
  expression costs against the limit of 100,000 can change with that version. Keep
  a filter an app stores to comparisons and field access.
- **A cursor does not know its filters.** It is refused with another order or
  direction and not with other filters, which then answer a page that belongs to
  neither list. Keep the filters the same from the first page to the last.

## Stored data

- **Stored patches follow the same library.** A line of the trail keeps the patch
  of its write as bytes (`Audit.patch`), in the database and in the archive; a row
  of the outbox keeps one until it is published; and a browser's queue keeps an
  `Apply` it has not sent. If `protobuf-patch` changed its schema, those written
  before could be unreadable, or read as something else, and payday has no
  migration for them. The rest of the line stays readable, and a queued write that
  no longer decodes is refused to the person rather than sent.
- **The archive is read by a build that knows every field in it.** `pd.TrailOf`
  and `pd.AccessOf` refuse a line that holds a field this build's `Audit` or
  `Access` does not have. Keep a field an app added to them, or read the old
  chunks with a build that has it.
- **A digest of a row depends on how protobuf-go writes one.** It is made over
  protobuf-go's deterministic encoding, which is not promised to be the same from
  one version to the next. An upgrade that changed it would make rows nobody
  touched read as changed; look, and accept them with `pd.Record`.
- **The time format of a SQLite database is a default of its DSN.** payday sets
  `_timefmt=unixepoch_nano` where a DSN says nothing, and keeps what a DSN says. A
  database written in one format and opened in another is neither converted nor
  detected, so do not set or change `_timefmt` on one that has rows.
- **A row holds its file's URL, path and all.** Changing `assets.path` does not
  change the URLs already on rows, which then lead nowhere. Keep the path, or
  serve the old one too.
- **An enum in a JSON column is stored by name.** Where a field is a message, a
  list or a map kept as JSON, renaming an enum value makes the ones stored under
  the old name read as unset. `rename.Members` moves the names of fields and not of
  values; rewrite those rows in a migration.
- **Nothing locks the numbers stored rows name a field by.** A `Fact` of the past
  keeps its entity's domain and the field's number, and a line of the trail the
  numbers in `Audit.fields` and `Audit.digest_fields`. The past's `past.lock` holds
  [the event messages](guide/past.md) and none of these: renumber a field, or give
  its number to another, and the old rows are about the wrong one. Keep an entity's
  domain and its fields' numbers, and `reserved` the number of a field you drop.
- **`tx.Do` begins, commits and rolls back, and no more.** It does not try again
  after a conflict and takes no isolation level. For either, begin the transaction
  yourself with `dialect.BeginTx` and `enttx.Rebind`.
- **A row of the outbox a build cannot read stops the queue.** The drain goes
  oldest first and does not step over one, so what is behind it waits; it is an
  error in the log, and the queue is said to be late once it is. Let the queue
  empty before going back to an older build.

## Authentication

- **A revocation ends an open stream up to one interval late**, where the app
  wires [`gate.Recheck`](guide/signing-in.md#checking-an-open-stream-again), and
  while what it asks can be asked: an outage ends no stream. `pd new` wires it at a
  minute. In an app without it, an open stream ends when the expiry read as it
  opened has come, when the handler that read the credential said how it would tell
  of a change (`Identity.Changed`, which `auth.Remote` does not carry), or when its
  connection ends. `server.keepalive.max_connection_age` with
  `max_connection_age_grace` bounds the last for gRPC clients; without the grace, a
  stream outlives its connection's age.
- **Every open stream is asked about by itself.** `gate.Recheck` costs a timer and
  one asking per stream per interval, and two streams of one caller share nothing:
  with `auth.Remote` each asking is an introspection. Give it a longer interval
  where that is too many.
- **An open stream keeps the frame it opened with.** `gate.Recheck` asks whether the
  caller may still call the method, and nothing of the request: a policy that reads
  the request is not asked again, and a caller who may still call it but now sees
  fewer tenants, or holds a narrower grant, goes on as before until the stream is
  opened again.
- **A handler of your own that counts use counts being asked again.** What payday
  ships does not, when `gate.Recheck` asks. Yours has to look at `auth.IsRecheck`,
  or an open stream keeps the credential it renews alive.
- **payday has no `auth:` block.** The guide's page sign-in and terminal sign-in
  both show `auth.oidc:`, and both are the app's to name: an app with the two gives
  them two keys.
- **A session store is handed the key itself.** It is a live credential, and
  payday does not hash it on the way. Store and look up `authsession.Digest` of it,
  or a copy of the table is every session in it.
- **payday has no session store on a table.** `authsession.MemStore` is one
  process's and `Sealed` is the cookie; a table is the app's, [held to the rules by
  `authsession/storetest`](guide/testing.md#12-a-session-store-of-your-own).
- **A sealed session says nothing of which app sealed it.** Any `authsession.Sealed`
  with the key opens it. Give each app, and each environment, a key of its own.
- **The keys sessions are sealed under are read once.** `authsession.SealedFrom`
  reads a file a reference names as the server starts, and not when it changes.
  Restart to rotate, with the old key kept after the new one.
- **A cookie a browser drops is not noticed.** `authsession.New` accepts a path
  other than `/` with a name that begins `__Host-`, and a sealed session of any
  size; a browser refuses the first and most refuse a cookie past about 4 KiB, and
  the person is then never signed in. Try the cookie in a browser when changing
  either.
- **A sign-in kept or under way says no version.** Neither the terminal's
  `login.json` nor the cookie that carries a page's sign-in to the issuer and back,
  for ten minutes, says which build wrote it. Where a build changed what they hold,
  the person is asked to sign in again: the terminal says that the login file does
  not read or that nobody is signed in, and the page that the sign-in did not
  complete. Signing in again is all there is to do.
- **A terminal stopped as it renews can lose its login.** A command that is
  killed, or canceled before the issuer's answer begins, leaves the refresh token it
  sent in the file, and an issuer that rotates them may have spent it: the person
  signs in again. An answer that has begun is [read and
  kept](guide/signing-in.md#signing-a-terminal-in-through-the-issuer) whatever
  becomes of the call.
- **A device sign-in that was slowed down stays slow.** Polls the issuer does not
  answer are spaced out to a minute, and its answering again does not bring them
  closer. An approval after an outage can take that long to be noticed.
- **`authoidc.Page` neither retries a sign-in nor chooses `prompt=none`.** The app
  asks for it with `WithAuthParams`, and decides in `WithRefused` what follows [a
  sign-in the issuer refused](guide/signing-in.md#signing-a-page-in-through-the-issuer).
- **A server with no presence verifier answers `Unauthenticated`.** One with a
  verifier refuses a presence with `PermissionDenied`. A page's queue waits on the
  first and gives up on the second, so work queued at a shared device waits for
  ever against a server nobody gave a verifier.
- **A token to be introspected can land on the access record.** The record of a
  read keeps its request, and `TokenIntrospectRequest` is the token. It is written
  when the store's `Introspect` says whose data it showed (`access.Saw`), so do
  not say it there.
- **A handler that could not check a credential has to say so.** An error that
  does not wrap `auth.ErrUnavailable`, a plain gRPC `Unavailable` among them, is
  read as a bad credential, and a public method is then served as nobody. Wrap it
  in a handler of your own.
- **`authoidc.Verifier` takes whatever its verifier verifies.** An ID token is
  among it. Only `authoidc.New` and `AccessVerifier` (`UntypedAccessVerifier` for
  an issuer that types its access tokens `JWT`) hold a token to the access-token
  profile. Use [`AccessVerifier`](guide/access-tokens.md) for an API.
- **`authoidc.OnlyJwt` tells tokens apart by shape alone.** Three dot-separated
  parts are the issuer's and anything else is passed on, so an issuer whose access
  tokens are opaque is not served by it, and an app's own key with exactly two dots
  is refused. Keep [a handler that reads
  bearers](guide/access-tokens.md#beside-opaque-keys-of-your-own) after it.
- **The issuer for tests has no command and no login form.** `oidctest` signs in
  whoever `SignInAs` named, and `Start` serves on a loopback address alone. A
  browser test that needs it writes the program that starts it, and [its own way to
  call `SignInAs`](guide/testing.md#11-an-issuer-for-a-test).
- **`authoidc.New` does not hold the issuer to HTTPS.** It takes an `http://`
  issuer, and follows a redirect as it fetches the issuer's metadata and keys; the
  sign-in page and the terminal refuse the first, but on loopback, and do not
  follow the second. Whoever can answer in the issuer's place can then sign tokens
  this server believes. Name an `https://` issuer outside a cluster.

## Tenancy and authorization

- **What a layer's `Get` hides, the streams still show.** The resource stream and
  an entity's own `Watch` read at the sink, beneath every layer, and a file is
  asked for by tenant and digest. Say which rows a caller may see with a
  `bare.Scope` or a relation, and wrap the [projector](guide/resources.md) for a
  field a layer takes out.
- **An entity's `Watch` asks the policy once.** `gate.Policy` is asked as the
  stream opens and not again, so a permission taken away since does not end it;
  the rows are still read through the scope the call opened with. The resource
  stream asks for each row, and ends where the policy could not answer rather than
  refused ([which errors refuse](guide/permissions.md#5-what-a-caller-may-see)).
- **`gate.Policy` has no default half.** It is asked `May` and `Where` together.
  With no policy a caller sees their own tenant, and a policy that only means to
  refuse methods has to answer that from `Where` itself.
- **`closed` closes a write, and to everybody.** An entity's reads are not among
  what it names, and nor is a verb some callers may use and others not: say either
  with a `gate.Policy`. It is for your own entities. An overlay cannot say it of
  payday's `Holder` or `Tenant`; refuse their writes with a policy too.
- **`closed` refuses where its layer is.** A stack without `pd.ClosedBuild()` --
  `Ungated`, as `pd new` writes it -- serves the write. The command is left out all
  the same, so a tool that dials such a stack adds one of its own with `Tree.Add`.
- **A caller of a tenant reads that tenant's records.** With no policy that is its
  trail, its past and its access record, for every holder in it. Refuse
  `AuditService` and the others to whoever should not
  ([the trail](guide/permissions.md#8-the-audit-trail)).
- **A relation checker of your own is asked once for a represented call.** payday
  does not ask again for the other party: a checker that looks at the subject
  alone grants whatever the person may, from any device. Ask about both, as
  `pd.Grouped` does.
- **`pd new` makes two sinks, and admission goes on one.** `cmd/serve.go` calls
  `pd.NewSink` for the ungated stack and again for the walled one. An app that adds
  [admission](guide/admission.md) installs it once and copies that sink.
- **payday lists a tenant's tables and does not erase them.** `pd.Tables` says of
  each table of the schema whether its rows are a tenant's, nobody's or payday's own
  records, children before parents. There is no call that removes a tenant: how a
  row says its tenant, what is kept, the transaction and the lines on the trail are
  the app's ([a tenant leaving](guide/operator.md#5-a-hold-and-a-tenant-leaving)).
- **`pd.Tables` holds what the schema makes.** A table the app makes beside it, with
  SQL of its own, is not there. Tables whose keys go round in a circle are in no
  order among themselves: clear a key of the circle before deleting.

## Live data, the past and meters

- **An entity's `Watch` begins with pages.** What matches comes as one message for
  each page of the `List`, and as no message at all where nothing matches, so a
  client cannot wait for a first message to know the stream is open.
- **With `skip_snapshot`, a row erased before the stream sent it is not said.** A
  removal is said only of a row the stream has carried. Leave the snapshot on, or
  `Get` the rows after the stream is open.
- **A `Watch` that names a row that is gone does not open.** One missing row out of
  many refuses all of them with `NotFound`. Take it out and ask again.
- **A change the app's selector refuses is on no stream.** The selector handed to
  `pd.ResourceRecorder` decides for the entity's own `Watch` too, and for the
  notifications the change would have woken. Refuse only what nobody watches.
- **A row whose event is over 4 MiB cannot be written.** The event is made in the
  write's transaction and an error there fails the write (`resource.MaxEventBytes`),
  the row before and after counted together where the recorder keeps both. Put what
  is large in a [file](guide/files.md).
- **The confirmed publish on PostgreSQL opens a connection for each change.** The
  outbox's drain with `watch.broker: postgres` connects anew for every row it
  publishes. Leave room for it in the database's connections.
- **A permission error of NATS stays.** Once the server refused one publish or
  subscription, the broker reports that error until it connects again, though the
  permission is fixed. Restart the process after fixing it.
- **The past knows what was written, not when it committed.** "As known at" is
  the writing process's clock as the operation began, so an operation that commits
  late is known from before anybody could read it.
- **Two operations at once can both stand.** Each replaces the facts it can see.
  Two that set one field from the same moment, neither having seen the other, leave
  two facts for it. Serialize such operations in the app, on a row they both lock.
- **A state from before the window is partial.** `past.StateAt` answers a moment
  the [window](guide/past.md#12-letting-it-go) has let go of with what is left, and
  does not say that something is missing. Refuse such a moment in the app.
- **The meters of a tenant are not one snapshot.** They carry one moment and are
  measured one after another, so a write between two is in one of them. Do not
  subtract one from another to the unit.

## Search and notifications

- **payday provides one search engine, OpenSearch, and an app does not write
  another.** `search.Engine` and the interfaces beside it are the seam between
  payday, its adapter (`search/searchopensearch`) and the engine `pdtest` has for
  tests. They are exported because the adapter is a module of its own, not as an
  extension point: what they ask of an engine may change in any release, with no
  entry in [Migrating](migrating.md). Holding the engine payday built and calling
  its `Find` from [an RPC of the app's
  own](guide/search.md#asking-the-engine-from-an-apps-own-rpc) is supported.
- **Without an engine, a search reads rows.** payday then answers by reading each
  type's `List` as the caller, up to 1000 rows of a type and 5000 of a search
  unless the app sets other `resource.SearchLimits`, and says in `incomplete` what
  it did not finish. That is [for the browser sandbox, development and
  tests](guide/search.md#8-with-no-engine). A test that needs an engine has
  `pdtest.NewSearchEngine`.
- **A search does not say that its index is behind.** With an engine, a row just
  written may be missing from an answer whose `more` and `incomplete` are both
  empty. With `search.Fresh` in the chain a call waits up to two seconds for the
  index to hold what it wrote, up to 500 rows; past either, the row is found when
  the loop gets to it. Read by reference or with a `List` where it has to be there.
- **`keep` needs its loop.** `notify.keep` erases nothing by itself: the app runs
  `pd.NotificationExpirer`. `pd doctor` says when nothing does, and the server
  does not.
- **There is no call that takes one notification back.** payday erases by age
  alone. An app that removes one sooner deletes from payday's tables, receipts
  first, and puts it on the trail with `pd.RecordErased`; the streams showing it
  are not told until they query again.
- **Nothing locks the messages notifications hold.** The past has a lock file that
  refuses a schema its rows cannot be read with, and a notification's payload has
  none: renamed, moved or renumbered, the ones kept are unreadable. Leave such a
  message as it is for as long as `notify.keep` keeps them.
- **A payload has no size limit of its own.** It is bounded by what a gRPC message
  and the database take. Keep identifiers in it and let the page read the rest.

## The trail and audit

- **A digest does not cover who, where or why.** `Audit.digest` binds a line's
  identifier, moment, action and object, and the row it left. The actor, the
  tenants, the patch, the value and the reason are not in it: whoever can write
  the database can change them, and no check finds it.
- **A line that is gone is not missed.** A check compares each row with the newest
  line about it that is there. It does not find an older line taken out, nor the
  newest write undone together with its line and its seal, nor a row taken out with
  every line and seal of it. What finds a line gone is what the archive holds: a
  line in a chunk is held by its manifest and checkpoints.
- **Rows removed on a condition are removed by the app.** payday generates no
  `EraseWhere`: the predicate, deleting a page at a time and the transaction are the
  sweep's, which hands the identifiers to `pd.RecordErased`.
- **Without a frame, a line about a row that is gone is filed by the trail in the
  database.** `pd.RecordErased` then finds the tenant in the newest line about the row.
  One whose lines have all left for the archive (or been discarded) is filed under no
  tenant, where the deployment reads it and the tenant does not. Where rows can go
  unwritten for longer than the trail is kept in the database, frame the context as
  the row's tenant.
- **Archiving signs what it finds.** A pass copies the lines as the database has
  them and does not check them first, so a line changed before then is signed as it
  was changed. Run `trail rows` on a schedule, let lines leave for the archive
  sooner, and keep who may write the database few.
- **With no digest key, no row is checked.** `audit.digest.key` is not set by
  `pd new`, and nothing says at the start that it is missing.
- **Some tables are never checked, and only some are listed.** `Rows.Skipped`
  names the kinds declared `trail: off`. payday's own records -- the trail itself,
  the access record, the outbox, the seals, what is owed an erasure, the archive's
  manifest, the search queue and the store's mark -- are neither checked by
  `pd.Digests` nor listed there.
- **`trail` is four commands.** `verify`, `accept`, `rows` and `owed`
  ([the operator guide](guide/operator.md#6-showing-that-the-archive-is-what-it-was)).
  Reading the trail, pruning, purging, exporting and listing the profiles are the
  app's to write: who may do each, and what record it leaves, differ from app to
  app. An app `pd new` did not write mounts the four itself, and `pd doctor` does
  not say when it has not.
- **What the `trail` commands print is not for scripts, but for `-o json`.** The
  text and the messages on stderr may change.
- **`--by` is believed.** Whoever can run `trail accept` or `trail rows --accept`
  can write any name there. An app that knows its operators hands over
  `trailcmd.Options.Who`.
- **An acceptance of rows is not one transaction.** `trail rows --accept` checks,
  and then writes a line for each row as it is by then: a row changed in between
  is accepted as changed, and a failure part of the way leaves the lines already
  written. Run `trail rows` again after one that failed.
- **What a pass finds is in the log and a receipt, and in no metric.** One that
  finds the archive is not what its manifest says warns, writes a receipt
  (`finding`) and goes on, and no health signal changes. The gauge
  `payday.trail.checkpoint`, which the `log:` witness records, is the number of the
  newest checkpoint and does not say that something was found. Run `trail verify`
  on a schedule as well, and alert when it fails.
- **With `log:` as the only witness, nothing is `unheard`.** That finding is of a
  checkpoint no witness that answers heard, and `log:` answers nothing. Alert when
  the gauge it records, `payday.trail.checkpoint`, stops moving, or name a `store:`
  beside it ([witnesses](runtime.md#witnesses)).
- **The time of a checkpoint is the deployment's own.** It is the clock of the
  process that took it. payday proves that a Rekor log holds the checkpoint and
  does not verify the time the log gives.
- **The key `init` makes is beside the archive.** The app `pd new` writes puts it
  there so that a first run works. Whoever can write that directory can sign
  whatever they put in it: move the key before the archive matters.

## Files

- **payday never reclaims the files' storage.** Bytes no row claimed and bytes an
  erasure let go of stay until the operator runs flob's `Reclaim`, or a bucket's
  lifecycle rules do; a file still in a tenant's namespace stays until the app
  erases it ([when a file goes](guide/files.md#9-when-a-file-goes)). Neither
  `config.AssetsConfig` nor the `asset.Store` it opens hands out the flob store or
  a reclaim: the app opens the same one itself, `flob.NewOsStores` on `assets.dir`
  or `flob.NewSqlStores` on its database, and calls `Reclaim` on that.
- **A `POST` of bytes to a bucket goes through the server's disk.** The digest
  comes first, so the whole file is written to the temporary directory and then
  sent in one `PUT`, which takes 5 GiB. Where `assets.max_upload_size` was raised
  past that, a larger file is written to disk whole and then fails. Have clients
  [ask first](guide/files.md#3-up-told-read-down) and upload to the bucket, which
  refuses one that large before a byte is sent.
- **A file's download is on no access record.** It names a digest and nobody whose
  data the bytes are, so no row is written, and `asset.MethodDownload` in
  `s.Downloads` stops the server as it is built. Hand out a file that has to be on
  record [by a method of your own](guide/files.md#a-file-download-is-on-no-access-record).
- **A store has to be able to do what a feature needs.** `asset` takes any flob
  store and finds out as it goes: without a walk, a tenant's files cannot be
  emptied; without signing, or uploads of a namespace, every byte passes through
  the server; without a link, a copy between tenants reads and writes the bytes.
  flob's directory, database and S3 stores are the ones payday configures.
- **An image has one file for each size.** No two of `EditableImage.variants` are
  the same size, so there is no place for one size in a second format. Choose a
  format every reader takes.
- **A picture from a bucket is fetched again each time.** The redirect is
  `no-store` and the URL is newly signed, so a browser's cache does not match the
  next one. Serve pictures that repeat through a cache of your own.
- **Timing can tell that bytes are held.** On a bucket, taking in an upload of
  bytes some tenant already keeps skips the copy and is faster. Only somebody who
  has the bytes, and sent them, can measure it, and it does not say who keeps
  them.

## Configuration, serving and operations

- **Secrets are not all given one way.** `audit.digest.key` and
  `audit.checkpoints.key` take a path; the TLS keys take a value or
  `${file:path}`; `db.dsn` takes `${env:NAME}` and no file; OpenSearch has
  `password` and `password_file`. Look at the field's comment before mounting
  one.
- **A misspelt variable does not stop the app.** The refusal of unknown keys is
  the file's. A variable of the app's prefix that nothing reads is a line on
  stderr, and an unknown key inside `otel:` is not mentioned.
- **There is no page of every setting.** The comments on the structs in `config`
  are the reference, `<app> config env` lists every variable, and `<app> config`
  prints what came out.
- **The names in the logs and traces are not fixed.** A message, an attribute or a
  span may be renamed with no entry in [Migrating](migrating.md). Alert on the
  gauge `payday.trail.checkpoint` and on what the guides name, and expect to look at
  the others when upgrading.
- **An origin is named whole.** `server.http.origins` takes no `*`, neither for
  every page nor for the subdomains of a host (`https://*.example.com`): the server
  does not start. Name the origin of each page that may call. A page served from the
  listener's own origin needs none.
- **The order of the interceptors is not checked.** The limiter and the gate read
  who is calling from what `auth` put there. Before it, the limiter counts nobody
  and the gate decides nothing, with no error. Keep the order in
  [the server guide](guide/server.md#4-the-interceptors).
- **`pd.GeneralWrite` knows one app's methods.** A server with the services of two
  apps closes the general writes of the one whose function it was given, and serves
  the other's. Give `Closed` [a function that asks
  both](guide/server.md#why-patch-and-apply-are-closed-at-the-transport).
- **OTLP is an import.** What `pd new` writes links no OTLP exporter, so `otel:`
  naming one is refused as an unknown type until the app imports mkot's.
- **`service.name` is on payday's own providers.** payday adds it to the default
  tracer and meter. A provider the configuration spells out has the processors it
  names and no others, and the default logger has none: name
  `resource/<service>` among them.
- **`service.version` is what the build was stamped with.** It is what the app's
  `version` command answers, without the commit, and a build that has none sends
  none. It goes where `service.name` does. To send another, set `Version` in the
  `config.Service` that `cli/telemetry.go` hands to `Otel.Build`.
- **`spin.Tolerate` only logs.** It waits no longer after a failure and counts none,
  so a pass that fails every time is a warning each time and nothing else. Watch the
  log for it, or have the pass count what you alert on.
- **`grpc.health.v1` is not served.** `serve.Live` and `serve.Ready` are HTTP
  handlers, for the app to mount on a listener a probe reaches; what `pd new`
  writes mounts them at `/healthz` and `/readyz` of `server.http.addr`. payday lets
  `grpc.health.v1` through without a credential and keeps it out of the call log,
  and registers none. For what probes over gRPC, register one in `Server.Grpc`, and
  decide there what being ready means.
- **Ready is what the app's checks say.** payday asks nothing of its own: not the
  broker, not the file store, not an engine. What `pd new` writes pings the
  database. The checks run on every probe, one after another, and have 800
  milliseconds between them.
- **The probes share the page's listener.** Where `server.tls` requires a client's
  certificate, a prober needs one too, and with no `server.http.addr` there is
  nowhere to ask. Mount them on a listener of their own.
- **A stop closes the listeners at once.** What sends calls to the process has no
  time to notice unless the app says `serve.Stop{Drain: ...}`, in which it still
  answers and `serve.Ready` says 503. A drain moves whoever probes: a gRPC client
  that holds a connection goes on calling over it until the drain is over.
- **A stop knows no connection a handler took over.** A WebSocket is neither waited
  for nor closed. End it with `http.Server.RegisterOnShutdown`.
- **A cut HTTP handler is waited for where it is the whole plane.** One in a
  `serve.Plane` with no gRPC server has `CutGrace` to end. One beside a gRPC server
  is cut at the end of the grace and only the gRPC calls are waited for. A route
  that must finish what it writes goes on a plane of its own.
- **`web.Page` serves one page, as it was built.** It compresses nothing and does
  not choose a `.br` or `.gz` beside a file, and nothing else in payday does: put a
  proxy that compresses in front of it. It renders nothing on the server. Each
  handler has one `index.html`, so mount one for each page.
- **`web.Page` sets no security policy.** `Content-Security-Policy`, who may frame
  the page and `Referrer-Policy` are the app's to set
  ([the page itself](guide/server.md#the-page-itself)); it sends
  `X-Content-Type-Options: nosniff`, and the two headers of `web.PageIsolated`
  where asked.
- **The operator guide is about tenants and evidence.** Telemetry, health, the
  brokers and the outbox, and reclaiming files are not in it; they are in the
  server guide, [watch routing](watch-routing.md) and [files](guide/files.md),
  where they are anywhere.
- **The migration's lock needs PostgreSQL itself.** `valid.Migrate` holds a
  session's advisory lock so that two processes do not migrate at once. Through a
  pooler in transaction mode a session is nobody's: two may migrate beside each
  other, and a lock left on the pooler's connection keeps the next one waiting.
  Migrate through an address that reaches the database directly, and with no
  `idle_session_timeout` shorter than the migration, which would end the session
  that holds it. The lock is the database's, so two deployments in two schemas of
  one take turns too, and a role's `CONNECTION LIMIT` needs room for one more.
- **Two processes that migrate one SQLite file at once are not made to wait.** One
  may fail on a table the other has just made. Nothing is left half made, and it
  goes through when it is started again; have one process migrate the file.
- **MySQL is a name and nothing else.** `config.DialectMySql` exists and a
  configuration may say it; payday comes with no driver for it and runs nothing on
  it in its tests. Use PostgreSQL or SQLite.

## The commands and the templates

- **Only four output formats are for scripts.** `json`, `protojson`, `prototext`
  and `name` are the same in every app. `pretty`, `table` and `wide`, and every
  message on stderr, are for people and may change.
- **A command exits with one of eight codes.** 0 to 7, [in the
  guide](guide/commands.md#9-what-a-command-exits-with), unless an error of the
  app's names another: a wrong command line, a refusal and a server that is down
  are told apart, and which refusal it was is not. A limit that was reached, an RPC the server does not have and a fault in
  the server are all 1. A script that has to know more reads the error, or calls
  the server itself.
- **`client:` is one address and one credential.** There is no list of named
  servers and no switching between them: another deployment is another file, with
  `--config`, or the variables of the block.
- **`client:` keeps no session.** Its credential is read when a command runs and is
  neither renewed nor written. `authoidc.Terminal` keeps a login and `pdcmd.Login` a
  token; what another sign-in answered is the app's to keep, with `pdcmd.WriteSecretFile`.
- **A command does not choose between a server and this process.** What `pd new`
  writes dials, and fails where no server answers. An app that would rather run
  against its own database writes that choice in its connector, with `grpcx.Pipe`.
- **`client.addr` is a host and a port.** Not a Unix socket, which `server.addr` is
  not either, nor a gRPC target (`dns:///`, `xds:///`). A path behind a proxy is
  refused. Dial those with `grpc.NewClient`.
- **`pd doctor` fails only on what stops a generation, unless it is told
  `--strict`.** Without it, everything else is printed and it exits 0. With it,
  anything found fails that `--accept FILE` does not list.
- **`--accept` knows a finding by its sentence.** One that payday words
  differently, or that names a version, a file or a line of yours that changed, is
  not accepted any more, and `--strict` fails until the file holds the new one. Run
  it on the same directory argument everywhere, and accept nothing that stops a
  generation: that fails still.
- **An app `pd new` just wrote has one finding.** `Holder.idp_subject`, in
  `proto/ext/payday/holder.ext.proto`, does not say whether it is about a person, so
  the CI `pd new` writes runs `pd doctor` without `--strict`. Declare it and add the
  flag. An app with a sandbox builds that first: `wasm_exec.js` is ignored by git,
  and its absence is a finding.
- **What `pd new` wrote is the app's.** An upgrade does not touch those files, and
  only some are looked at by `pd doctor`. [Migrating](migrating.md) says what an
  app changes in them by hand.
- **The CI `pd new` writes checks, and does no more.** `.github/workflows/ci.yml`
  is one GitHub workflow: `pd gen --check --ts`, `pd doctor`, gofmt, vet, `go test`
  and the page's build. It builds and pushes no image, deploys nothing, and tests on
  SQLite alone. For PostgreSQL, link `config/dbpgx` in `cli/driver.go` and add a job
  that names a server in
  [`PDTEST_POSTGRES`](guide/testing.md#the-database-is-one-tests-own).
- **The Dockerfile `pd new` writes is one binary, for the platform it is built on.**
  It builds with public modules only and holds no configuration. The built page is
  under the image's working directory, `/home/nonroot/ts/dist`, and a server started
  in another, or with a volume mounted over that one, finds no page. `.git`
  is not in the build, so `version` answers the `VERSION` and the `REVISION` it was
  given, with no commit time, and says of uncommitted changes only what `VERSION`
  does: pass `git describe --tags --always --dirty` as that.
- **`pd new` writes one test.** `cmd/serve_test.go` adds a row and reads it back. It
  shows how an app is served in a test, and covers none of the app's rules.
- **`pdtest.Cert` is one server's certificate.** It signs itself: there is no chain,
  and it is no client's identity. A test about either makes its own.
- **A request on stdin is read to 1 MiB.** Past that `REQ -` is cut, and fails as
  JSON that does not end. Send more in several calls.
- **The Renovate preset is payday's `main`.** `github>lesomnus/payday//renovate/app`
  names no release, so a rule changed there reaches an app that has not upgraded.
  Copy it into the app to hold it still.

## The browser

- **A new credential starts with no queued writes.** A store named by its
  credential (`identityOf`) is another store when the credential is another, and
  writes the old one kept are not sent; `deleteOtherDisks` deletes them. Send what
  waits before changing it. A page signed in by cookie does not meet this, since
  its store is named by what the session may see.
- **A queued write whose RPC is gone waits for ever.** The page keeps one for a
  method it does not know, in case a later page does, and says nothing. List
  `queries.writes()` and let the person dismiss it.
- **A page from before a deploy can write into the mirror after it.** The two
  share one mirror when the browser keeps both open, and a row the older one
  writes is of its own shape. A read puts it right, or it goes when the mirror
  expires it, after seven days unless the app says otherwise.
- **A stream that goes silent is taken for quiet.** One that ends is opened again.
  One that stays open while nothing arrives, a proxy that lost its server, is drawn
  as live. Where that matters, call `queries.forget()`, which reads again, on an
  event of the browser's such as `online`.
- **A row somebody else added arrives by polling.** A `Watch` is about the rows its
  filters name, so a list does not hear of one that was not there when the stream
  opened. `useQuery(..., { every })` [reads it again on a
  timer](guide/client.md#reading-it-again-on-a-timer), which is a call per interval
  from each page that is open and not hidden.
- **A list that grows is a query for each page.** `useList` reads every page it
  has again after each write of the page's to that entity, takes no `every`, and
  has no way back a page. Filter a list that would grow long.
- **Which exports of `@lesomnus/payday` are for an app is not marked.** The ones
  the docs use are. A type it exports may gain a field or a member of a union, so
  leave a `default` in a `switch` over one.
- **A session's end is heard from a refused call or an open tab.** `caller` of
  `@lesomnus/payday/session` asks who is signed in when a call is refused, and
  hears a sign-out in another tab of the same browser. A refusal that ends a
  stream already open is not one it sees: the query layer follows its own with a
  read, and an app that opens a stream itself follows it with a call. A page that
  calls nothing goes on drawing what it has.
- **`signInMark` allows one trip to the issuer, and renews nothing.** A page whose
  session ends goes there by itself once, and only a page that then has a session
  may go again. Renewing one before it ends, as `prompt=none` does, is the app's.
- **The Vite plugin does not tell a port in the file from `--port`.** Both reach
  `payday()` of `@lesomnus/payday/vite` as `server.port`, and it lets that win over
  `PORT`. Write no `server.port` where a tool starts the page.
- **The page and the server are not compared.** Nothing at run time says that a
  page's package does not fit its server. `pd doctor` names one below the floor in
  the app's tree, and that is all. Move the two together, and deploy the server
  first.
- **The two halves of `grpc-dgram` are not compared.** The sandbox has one in Go
  and one from npm. A floor is checked for the page's, and nothing checks that the
  two fit. Move both in one change.
- **`pd sandbox build` reads what a sandbox imports, not what is linked of it.** It
  refuses the migration engine, payday's two database drivers for a process, and
  what `--deny` names. What makes the linker keep more of a package it was given,
  such as [a method called by index](client.md#what-it-costs-measured), it does not
  see, nor the module's size. A build with `go build` itself is not checked.
- **What a page leaves for another says no version.** Neither a queued write nor a
  message between the tabs of a shared sandbox says which build wrote it. And a page
  older than the mirror it finds, as after a deploy was taken back, gets the
  browser's own `VersionError` from `openDisk` where the newer package had raised the
  mirror's version; the page `pd new` writes does not catch it and draws nothing.
  Catch it, and open the store with no `disk`.
- **Apps on one origin share what is not named for the app.** The developer panel
  keeps its state in `localStorage` under `payday.devtools`, the page `pd new` writes
  its credential under `credential`, and every sandbox its module in the cache
  `payday-sandbox`, by URL. So one app's page signs in with what was typed into the
  other's, and two served in turn at one address download their modules again. Give
  each app an origin, a port being enough, or rename the key in `main.tsx` and set
  `cache` in the sandbox's `opts`.
- **Two apps in one UI: what you must do by hand today.** `start` runs two servers
  in one page when their names differ. The files payday writes are for one app:
  - Build the second app's sandbox with `pd sandbox build -o`, and ignore its
    output in git. `pd doctor` compares `ts/public/wasm_exec.js` and no other.
  - Give each app a proto package of its own. `pd new` calls it `app` for every
    app, and two entities of one full name are refused as the page loads or, with
    one number, are taken for the same.
  - Give each app's store another name than the other's. Stores of one name delete
    each other's mirror, unsent writes with it.
  - `follow` in the template's `sandbox.ts` starts the whole page again on a new
    generation of either, and in `tab` mode the other's data goes too. Drop the one
    app's store instead.
  - No hook reads two apps in one component. Each has a `<Provider>` and a subtree.
  - Two `SandboxOverlay`s sit on one corner and look alike: give them another
    `corner` and `labels`. Two `SandboxScreen`s cover each other, the later on
    top. Two `Devtools` overlap and keep one saved state. Mount one.
  - In `shared`, two sandboxes of one `name` are one: the second is answered by the
    first's server, and nothing says so.
- **A sandbox is told by its main module alone.** Progress counts that module and
  no other the worker fetches, and only it is kept in the browser. A new build of
  anything else, the worker or a second module, does not start a new generation or
  replace the tab running the old one.
- **The URL of a sandbox's module has to be the same in every build.** With a
  content hash in it, a tab of the old build never hears of the new one, and each
  build's module stays in the cache.
- **The page package dials `app` and `dev` and no other door.** For one an app adds,
  dial it on `box.sock`, which only the tab running the server has. Nothing carries it
  to the other tabs of a shared sandbox.
- **A door is no protection.** Any code in the page can dial `dev`.
- **A sandbox server is not told to stop.** The page terminates its worker. The next
  one may find the directory still held for a moment, and has to try again.

## Dependencies

- **The page's package is installed with npm or pnpm, and not with Yarn.**
  `@lesomnus/payday` carries `@protobuf-orm/runtime` inside it, built from a git
  commit, because that runtime is not on npm. npm and pnpm use the copy. Yarn
  looks for the runtime on the registry instead and the install fails. That holds
  until the runtime is published.
- **The generators' runtime is not held to the generator.** The generated servers
  use protobuf-orm's ent runtime, a module of its own, and an app's `go.mod` may
  take a newer one than payday was tested with. `pd doctor` compares
  `protocompile` and `protobuf-patch` and not this. Keep the commit payday's test
  app has.
- **Dependencies by the same author are required by commit.** Only
  `protobuf-patch` is required by a release, v0.1.0, and that one promises nothing
  about its schema. Go picks the newest anything in the app asks for, and that may
  be one payday never ran with. Keep to the ones in payday's `go.mod`.
