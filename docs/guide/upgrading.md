# Upgrading

Two things move under an app: payday, and the packages its page is built with.
`pd upgrade` moves both by running the tools that own them — `go` for payday,
`npm` for the page — rather than by editing what those tools write, and it
commits nothing.

```sh
go tool pd upgrade --payday <commit> # payday, then what that payday needs of the page
go tool pd upgrade                   # what this payday needs of the page
go tool pd upgrade --dry-run         # what would run
go tool pd versions .                # the floors, the targets, and what this app has
```

---

## 1. Floors and targets

For each page package payday depends on, it knows two versions:

- **the floor**: the oldest version payday builds a page with;
- **the target**: the version `pd new` writes today.

`pd upgrade` moves a package only when it is **below its floor**, and moves it
**to the floor, in the major it is in**: `^<floor>`. TypeScript 5.8 goes to
`^5.9.3`, not to the 7 that `pd new` writes. A later major is a migration, and
the app's to make. Only a package whose floor is itself a later major than the
one it is in moves **to its target**, since it has a major to cross anyway:
Vite 6 is below 7.2.0, and goes to what `pd new` writes.

A package at or above its floor is left alone, however far behind the target
it is. A floor is where payday's code stops being something payday has built.
Anything above that is the app's business, and Renovate's.

| package | why it has a floor |
| --- | --- |
| `@bufbuild/protobuf`, `@bufbuild/protoc-gen-es` | the generator `pd gen --ts` writes with, and the runtime its code imports |
| `@connectrpc/connect`, `@connectrpc/connect-web` | the client a page makes of the services, and the browser's transport for it |
| `@lesomnus/payday` | payday's half of the page, which the template's `src` is written against |
| `typescript` | what payday's declarations and the template's `tsconfig.json` are compiled with |
| `vite`, `@vitejs/plugin-react` | the `vite.config.ts` that `pd new` and `pd sandbox init` write |

`go tool pd versions` prints the numbers, with the app's own beside them. A `!`
marks one that is below its floor, and `--json` gives the same rows to a
script. Node has a floor as well, but `pd upgrade` only reports it: it is the
machine's to install.

### Why the numbers can be trusted

- **A target is the template's.** It is what `pd new` writes. Renovate keeps it
  current (a regex manager reads `package.json.tmpl`), and CI's `new` job builds
  an app with it.
- **A floor is a version payday has built a page with.** CI's `floor` job:
  1. makes an app with `pd new`;
  2. writes every floor into its `package.json` exactly;
  3. installs from nothing on Node 22, then generates and builds.

  The first run of that job found a floor that npm never published: Vite 7.1.14,
  the lower bound the template had declared. That is why a floor is built rather
  than written down.
- **A floor is raised when payday comes to need something newer**, never because
  something newer exists. Raising one is a change to `pdcli.Floors`, and the
  same job proves it.

## 2. What moves together

Three pairs move as one:

- `vite` and `@vitejs/plugin-react`;
- `@bufbuild/protobuf` and `@bufbuild/protoc-gen-es`;
- `@connectrpc/connect` and `@connectrpc/connect-web`.

A major release of one is a major release of the other, and npm refuses the half
of a pair that moved alone. So when one of a pair crosses a major to its target,
the other goes to its target too. When one only moves to its floor, in its
major, the other is left where it is unless it is below its own floor.

Whatever moves is resolved once. `pd upgrade` sets each range with `npm pkg
set`, in the section the page has it in, so a dev dependency stays one. Then a
single `npm install` resolves the lot as one tree. That matters for
`@bufbuild/protobuf`, which is a dependency, and `@bufbuild/protoc-gen-es`, a
dev dependency, whose every release names its own release of the runtime
exactly. They are two sections and one resolution.

## 3. Where the floors are enforced

- **`pd doctor`** says which packages are below their floors. These findings
  stop nothing.
- **`pd gen --ts`** refuses to write with a generator, or against a runtime, that
  is below its floor (`pdcli.ErrBelowFloor`). What it writes is committed and
  then compiled against that runtime, so an older generator's output would be
  found out at somebody else's compile. The generator's version is that of the
  plugin about to run, read from its own package, and not the lockfile's: a
  lockfile says what the next install makes, and a `node_modules` that no
  install has caught up with writes with what it has.
- **Nothing else.** A page below the floor of `typescript` or `vite` still
  generates. Only `pd doctor` says so.

## 4. Upgrading payday

`--payday VERSION` runs, in order:

1. `go get github.com/lesomnus/payday@VERSION`;
2. `buf dep update`, for `buf.lock` (below);
3. `go tool pd gen`, the Go half;
4. `go mod tidy`;
5. `go tool pd upgrade`;
6. `go tool pd gen --ts` when the app has a page (`ts/package.json`), which
   writes the Go half again with the page's.

What the new payday asks of the app's own code, configuration and stored
rows -- what no step here writes -- is in [migrating](../migrating.md), newest
first: read the entries between the payday the app is on and the one it moves
to, each of which says how to tell whether it applies.

Steps 3, 5 and 6 run the payday that step 1 fetched, not the one you started
with. Its floors are the ones the page has to meet, and its runtime accepts the
code its generator writes and code any payday at the same contract wrote
(`version.Fits`; [the contract](#the-contract) below).

That is the app's own generated code. Another app's Go client the app links
-- roster's `rstr` -- is not generated again by this, and runs on the payday
the app moves to as far as payday's own schema goes: what that schema keeps
for such a client, and what it does not, is in
[migrating](../migrating.md#what-paydays-own-schema-keeps-for-a-client-another-app-generated),
where a payday that breaks it is entered as one that asks the other app to be
upgraded first. `pd doctor` says of each package another app generated that the
app builds with -- its client, and its server where the app runs it in its own
process -- whether it fits the payday the app links, and which module to
upgrade first when it does not.

The generation comes before `go mod tidy` because tidy reads every import, and
until the new payday writes it again the generated code imports what the old
one had. tidy does not leave an import of a package the new payday no longer
has missing: it asks for payday's `latest`, and moves the app there if that
has it. That is how an app moved to the payday without `batch` landed on
v0.1.0, which was `latest` until v0.1.1 published its retraction (below).

What no generator writes is asked about instead:

- **An import of a payday package the new payday does not have** refuses the
  upgrade before step 4, naming each and who imports it (`ErrPaydayLacks`). It
  may be the app's own code, or a dependency's: a roster generated with an
  older payday, in an app that links one. Change the app's code, move the
  dependency to its version generated with the new payday, and upgrade again.
- **tidy moving payday anyway** puts `go.mod` and `go.sum` back as step 1 left
  them, and refuses (`ErrPaydayMoved`). The usual cause is a file behind a
  build constraint: tidy reads it whatever the platform, and the question
  before step 4 does not.
- **A payday its module retracts** is refused as soon as step 1 lands on it,
  with `go.mod` and `go.sum` as they were (`ErrPaydayRetracted`): v0.1.0 or
  v0.1.1 (below).

- **A dry run fetches nothing.** `--dry-run` with `--payday` lists the steps
  and says that the rest after step 2 is the fetched payday's. What that would
  write and move is that payday's to say, and it is not shown -- nor are the
  pins of step 2, which are read off the payday step 1 would fetch.
- **The page comes from the page.** Whether `--ts` is passed depends on whether
  the app has a page, not on whether its generator is installed. A page whose
  generator is missing is refused before step 1, with the install to run,
  rather than left a payday behind its Go half: `npm ci` in `ts` first
  ([migrating](../migrating.md#pd-upgrade-needs-the-pages-generator-first)).

### The contract

The Go `pd gen` writes for a server -- `server/pd` -- says which payday wrote
it (`Payday`) and what it relies on in payday's runtime, as a number
(`Contract`, the runtime's `version.Contract` when it was written). Its `Check`,
which `NewSink` calls, refuses a runtime at another number:

```
this was generated by a different payday than the one linked in: github.com/lesomnus/roster/server/pd was generated by payday v0.0.0-20261201000000-aaaaaaaaaaaa at contract 2, and this binary links payday v0.0.0-20261214000000-cccccccccccc at contract 3 -- generate it again with a payday at contract 3; if it is another app's, upgrade that app first, to a version of it generated so
```

A binary links one payday, the newest any of its modules asks for, so the
question the number answers is whether code an earlier payday generated runs
on a later runtime. Until a change to what generated code relies on raises it,
it does: an app that runs another app's server in its process -- shale and loft
run roster's -- moves its payday without waiting for that app, and the two need
not have been generated by one payday. A server generated by a later contract
than the runtime is refused too, with the payday to move to.

The number is compiled in with the runtime, so `Check` answers in a checkout,
under a `replace` and in a workspace as well, where no version names payday;
code generated before there was a contract calls `version.Same` still, and is
held to the very payday that wrote it, silent where a side cannot be named.

What raises the number, and what a change that keeps it says instead, is in
`internal/compat/compatible.md`. CI's `contract` job fails a change to what the
generator writes for the reference app, or to the runtime's exported API that
generated code imports, that does neither; and, unless the number is raised,
runs the reference app as the main before had it -- its generated code and its
tests -- on the changed runtime, which is the direction a binary has. A raise is entered in
[migrating](../migrating.md). `pd doctor` reads the number of each server
another app generated that the app builds with.

### `buf.lock`

The options an app's schema is written in come from buf modules, not from Go:
`buf.build/payday/payday` for payday's, `buf.build/orm/orm` and
`buf.build/patch/patch` for the generators', each pinned to a commit in the
app's `buf.lock`. The generators a payday runs are written against the commits
**it** was built with -- payday's own `buf.lock`, at the root of its module --
so an app that moves payday and keeps its pins can fail its first generation on
a file it never touched. One that moved onto the payday where `apply` is named
kept a `buf.build/orm/orm` from before it, and `apply: {}` did not compile
(`cannot resolve message field name for orm.RpcOptions`).

So step 2 moves the app's `buf.lock`, run by the payday you started with
against the payday step 1 fetched:

- **every module payday's own `buf.lock` names** that the app reaches -- in its
  `buf.yaml`, or in its lock through another module -- to the commit payday's
  lock names;
- **`buf.build/payday/payday`** to the newest commit under the label the app's
  `buf.yaml` gives it, which for `dev` is `main` as it was after the last
  merge that touched the schema (CI pushes it, `.github/workflows/bsr.yaml`);
- **every other module** where it was.

buf writes the lock, not `pd`: `buf dep update`, given a `buf.yaml` with the
app's deps and each of payday's written as `name:commit`, in a directory of its
own, so nothing of the app is compiled before its pins have moved. Each pin it
moved is said (`pd: buf.lock: buf.build/orm/orm <was> -> <now>`). It needs the
registry, as step 1 needs the module proxy; where it fails, `buf.lock` is as it
was and `go.mod` and `go.sum` are put back as they were before step 1. An app
that has pinned nothing yet is left to `pd gen`, which pins it the first time;
a payday whose module has no `buf.lock`, or a `buf.yaml` or lock that is not
v2, is left as it was, and said.

`buf dep update` on its own is no substitute: it moves every pin to its label's
newest, which may be ahead of what payday was built against as the old pin was
behind it. Outside an upgrade a pin is the app's to move, and `pd gen` never
moves one. If the first generation after an upgrade still says the pinned
payday options lack something, the registry is behind the payday you moved to:
`pd gen` says how to tell, and it is payday's to fix.

`VERSION` is anything `go get` takes: a commit, a tag, or `latest`. It is
`go get` without `-u`, so payday's own dependencies move to what payday
requires and no further.

Name a commit. payday tags no versions of its Go module, so `latest` is no
version anybody chose: it is whatever `main` is the moment `go get` asks -- a
commit nobody upgrading has read, and not the one the next person to run the
same command gets. A commit is the payday you looked at, and it is what the
pull request can say it moved to. roster's upgrade to the payday that brought
`pd upgrade` was `--payday 56a32f4`.

Its two tags besides `ts/v*`, the npm package's, are retracted: v0.1.0, pushed
by accident on 2026-10-29 and deleted since, which the module proxy keeps, and
v0.1.1, which publishes that retraction in its `go.mod` and retracts itself.
Until v0.1.1 was published, `latest` was v0.1.0. The go command takes no
retracted tag for a commit's version or for the base of a pseudo-version, so a
commit is still `v0.0.0-<time>-<hash>`.

## 5. What it does not do

- **Commit.** What moved stays in the working tree: `go.mod`, `go.sum`,
  `buf.lock`, `package.json`, the lockfile, and the regenerated code. `git diff`
  shows it.
- **Add a package the page does not have**, or guess at a version it cannot
  read. A range like `latest` with nothing installed is one it leaves alone.
- **Move Node, a Dockerfile's base image, or the Node your CI runs.** Those are
  files and machines payday does not own.

## 6. Renovate and common Go dependencies

An app made with `pd new` has a
`renovate.json` that extends payday's preset, `github>lesomnus/payday//renovate/app`
(`renovate/app.json` in this repository), and any other app can extend the same
preset.

Go modules payday already requires, direct or indirect, are updated in payday
and follow into apps through `pd upgrade --payday`. The preset disables their
individual Renovate updates in apps. This does not pin the app to payday's
versions: Go chooses the highest minimum required anywhere in the graph, so
an app that already requires a newer version keeps it. App-only modules still
receive updates, and a later app-local package rule can opt a common module
back into individual updates.
Security fixes for common modules follow the same payday upgrade path.

`renovate/go-common.json` holds those module names, generated from the root
`go.mod` by `go run ./scripts/renovate-go-common.go`. Run it after adding or
removing a requirement; `scripts/test.sh` checks that it is current. Payday
itself extends `renovate/base` and enables indirect-module updates too, so the
common modules still receive updates here. The existing generator exceptions
remain manual.

The app preset leaves payday upgrades manual by default. A self-hosted runner
can opt an app in with a later rule enabling payday and a `postUpgradeTasks`
command that runs `pd upgrade --payday` at the exact proposed module version.
Install the page's dependencies first, include regenerated Go and TypeScript
in the PR, and gate it on the app's generation checks, tests and build. The
runner must allow the command and provide Go and Node. An app that embeds a
second payday app must still review that app's compatibility; updating payday
does not regenerate a dependency's committed code.

The preset also does these things:

- **It waits three days before it proposes a release** of an npm package or a
  Go module: time for a release published to do harm to be found and pulled,
  and the 72 hours in which npm lets a release be unpublished. That is what
  Renovate's own `security:minimumReleaseAgeNpm` waits. An update still
  waiting is on the dependency dashboard under "Pending Status Checks", where a
  tick opens it anyway. A fix for a known vulnerability is not held. A Go
  pseudo-version waits from the time in its name, which is its commit's.
- **It pins every GitHub Action by commit** (`helpers:pinGitHubActionDigests`).
  A tag is moved by whoever can push to the action's repository, and a commit
  is not. A workflow that names an action by its tag gets a pull request that
  names the commit instead, with the tag after it as a comment, and from then
  on an update moves the two together.
- **It asks osv.dev about vulnerabilities as well as GitHub**
  (`osvVulnerabilityAlerts`), and proposes fixes for enabled packages at once,
  whatever the app's schedule says. Common Go modules are fixed in payday and
  then brought into the app through its payday upgrade.
- **It leaves payday and protobuf-orm to `pd upgrade --payday` by default.** An
  upgrade of either has to generate the app's code again. Code a payday at
  another contract generated is refused when it runs, and `pd gen --check`
  refuses code the payday it moves to would write differently, so a pull
  request that only moves `go.mod` is incomplete. A self-hosted post-upgrade task can do the generation as above.
- **It holds the generators until somebody asks for them.** `protoc-gen-go`,
  `protoc-gen-go-grpc` and `protoc-gen-es` write their version into every file
  they write, so a pull request that moves one fails `pd gen --check` until it
  is generated on. They wait on the dependency dashboard, and a tick there opens
  their pull request, `generators`, which says to run `go tool pd gen --ts .`
  on its branch. `@bufbuild/protobuf` waits with them: `protoc-gen-es` names
  its own release of it exactly. In roster's `non-major`, `protoc-gen-es` 2.15
  to 2.16 held twenty other updates back.

  The two Go modules are common dependencies, so their individual updates in
  apps are disabled by `renovate/go-common`. `pd upgrade --payday` raises them
  to what payday requires when that is newer, and then generates. The dashboard
  group still applies to npm generators and to payday's own Go updates.
- **It leaves buf to payday.** `pd` runs the buf payday pins, checked against a
  digest of each file of its release, and never one on the `PATH`. An update
  that moved buf in a workflow -- Renovate reads the `version` of
  `bufbuild/buf-setup-action` -- would check the schema with a buf no
  generation runs. payday moves buf by hand, digests and all, and an app gets
  the new one with `pd upgrade --payday`; a workflow of its own that sets a buf
  up names that version.
- **It keeps vite and @vitejs/plugin-react in one pull request**, for the reason
  in §2.
- **It groups patches, digests, and minors from 1.0 on, into one `non-major`
  pull request.** A minor of a package before 1.0 is allowed to break, so it
  gets a pull request of its own and cannot hold the rest of the group back.
  go-webauthn's 0.17 to 0.18 changed `Verify` under roster, and held every
  other update in its group back.

  But golang.org/x is one pull request, `golang.org/x`. Every module of it is
  before 1.0 and most of them are tagged together about once a month, so a pull
  request each was four in one week in roster -- x/crypto, x/image, x/oauth2,
  x/sync -- and each conflicted in `go.mod` and `go.sum` with whichever was
  merged before it.

The rest of a Renovate configuration stays the app's: its schedule, its
reviewers, and rules of its own. A rule in the app's own `packageRules` is read
after the preset's and wins.

## 7. Copied schema formatting changed after another dependency moved

`go tool pd` and the Go generators share the app's module graph. A new client
library can raise `protocompile` or `protobuf-patch` through Go's minimum version
selection even if the payday version did not change. Their printers can then
format copied `.proto` files differently, and `pd gen --check` correctly reports
that the committed files no longer match this generation.

Run `go tool pd doctor` from the app. It compares the graph's selected printer
versions with the requirements in that app's selected payday `go.mod`. It also
reports forks and local `replace` directives; a version label on a local checkout
does not establish which printer is built. The check reads the graph, honors
`go.work`, and does not edit module or generated files. Findings are advisory,
not a promise that every other generator dependency is identical.

For example, adding a roster client can raise a printer while the app still
requires the old version directly. Inspect `go mod graph` and
`go list -m -json github.com/bufbuild/protocompile` to find that dependency.
Either align the dependency versions, or accept the selected printer by
regenerating, reviewing and committing the result:

```sh
go tool pd gen --ts
git diff -- proto
go tool pd gen --check --ts
```

Omit `--ts` for an app without a page. Do not edit the copied payday schema by
hand or add a forced downgrade without checking the client that required the
newer printer. This diagnostic makes the cause visible; it does not isolate the
generator from Go's module selection or pin all output to the payday version.

## 8. Onto the payday where each verb is named

`orm` no longer has `crud`, and an `Apply` no longer comes with every `Patch`
(protobuf-orm/protobuf-orm#4): each verb is there when the entity names it,
`apply` among them. The generators an app is built with follow it, and so does
everything payday writes for a general write -- the gate, the Sink, the Secret
layer, the trail, admission, the resource and access records -- which is
written for the verbs the entity has and for no other.

What an app does when it moves onto this payday, in the order to do it;
[migrating](../migrating.md#crud-is-gone-and-so-is-an-apply-nothing-asked-for)
has the same change as an entry, with how to tell whether it applies:

1. **Name the verbs where it says `crud`.** `pd gen` and `pd doctor` find each
   `crud` in an `(orm.message)`'s `rpc`, in the app's own files and its
   overlays, and refuse with the file and the line before buf is run.
   `rpc: {crud: true}` was `rpc: {add: {}, get: {}, patch: {}, erase: {}}`.
2. **Ask for `apply: {}` where something calls an `Apply`.** Every entity that
   had a `Patch` had an `Apply`, and after `pd gen` it has none unless it says
   `apply: {}`: its `ApplyRequest`, the RPC, the client's method and the
   command are gone. Search the app's code, its page and its tests for
   `Apply(`, `ApplyRequest` and `.method.apply`, and give `apply: {}` to the
   entities they name. An entity whose writes are all through `Patch` loses
   nothing it used. An `Apply` and no `Patch` is a shape of its own now:
   `rpc: {add: {}, get: {}, apply: {}}`.
3. **Read what an `Erase` answers.** One the database refuses because another
   row still names the row was `Unknown`, in the driver's words. It is
   `FailedPrecondition` now (see [refusals](errors.md#5-what-this-is-not-for)).

4. **Know what payday's own entities serve now.** Each has the verbs payday
   calls or an app serves, and no more: the trail (`Audit`) has `Add`, which
   its recorder calls, and `Get`, and no `Patch`, `Apply` or `Erase`, which
   its layer refused to everybody. `Holder` and `Tenant` have `Add`, `Get`,
   `Patch` and `Erase`, and no `Apply` unless the app asks for one (below); a past's `Fact` keeps the `Patch` that
   supersedes one, and no `Apply`. Their RPCs, clients' methods and commands
   are gone with them.

5. **Switch what it does not serve, and ask for the Apply it calls.** An
   overlay of payday's `Holder` or `Tenant` may now say
   `rpc: {patch: {disabled: true}}` or `rpc: {erase: {disabled: true}}`, and
   `rpc: {apply: {}}` for an app that writes either with a patch document; see
   [switching a verb](schema.md#switching-a-verb-of-paydays-holder-and-tenant).
   `add` and `get` are payday's, and refused.

Nothing is kept for the old spelling: a schema that says `crud` is refused
until it names its verbs.

## 9. The resource stream's projector is the sink's

`ResourceService.Watch` reads through no `Get` of the sink's, so a
`relation.Guard` installed with `walled.WithRelations` reaches it only through
the projector the walled sink makes, `walled.ResourceProjector(guard)`. The
function an app's `cmd/serve.go` has called until now,
`pd.ResourceProjector(db, scope, guard)`, keeps its signature and what it does:
it asks no relationship engine. **An app that installs relations and still
serves the function streams to a subscriber the changes of rows its `Get`
answers `NotFound`.** It compiles, and nothing says so.

To tell whether it applies: search `cmd/` for `pd.ResourceProjector(`. An app
that installs no `relation.Guard` loses nothing by keeping it, and gains by
moving all the same -- the scope is then the sink's rather than written out a
second time.

To switch, make the projector where the gRPC server is built, from the sink
the served stack stands on -- found through the stack, so that what was
installed on the sink, inline where the stack is built or anywhere else, is
what the stream reads with. What `pd new` writes now does this, in `Grpc`:

```go
// in place of pd.ResourceProjector(s.Ent, pd.Wall(), …)
walled, ok := app.Find[pd.Sink](s.Walled)
if !ok {
	return nil, errors.New("the resource stream needs the walled sink Walled is stacked on, and found none: …")
}
if walled.Store.Scope == nil {
	return nil, errors.New("… Walled stands on a sink with no scope at all: build it with bare.WithScope(pd.Wall())")
}
resources, err := pd.Resources(s.Watch, walled.ResourceProjector(c.Server.Guard(s.Policy)))
```

`app.Find` walks the stack through each layer's `Next`, which every layer
that embeds `app.Overlay` has. A layer of the app's own that hides what is
behind it leads nowhere, and so does a stack standing on a pointer to the
sink rather than the sink itself; the server refuses to start rather than
stream rows held to nothing. So it does for a sink with no scope at all, whose
stream would be narrowed by the method guard alone (it checks for a scope,
not that the scope is the wall) -- the projector used to
take `pd.Wall()` whatever the sink held, and now takes the sink's. Do not keep a second copy of the sink for this: one
given a Guard where the stack is built, and not the copy, streams what the
`Get` hides.

A projector the app wraps around the function wraps the method instead.

One more thing a subscriber may now see: a projector error whose code is
`Unavailable`, `DeadlineExceeded` or `ResourceExhausted` ends the subscription
with that code and payday's own message, where every projector error used to
be `Internal`. Each means "subscribe again, and reconcile with `List`"; a
client that gave up on `Internal` and retried on the rest needs nothing.
