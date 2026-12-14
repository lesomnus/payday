# Working on payday

payday is a gRPC application framework. Most of what an app does is **generated
from its schema**, so a change here usually means changing a generator and then
proving it against `internal/apptest`, which is a real app.

## Two modules

`internal/apptest` is a module of its own — it owns the `ent` dependency payday
does not. **`go test ./...` at the root does not reach it**, and it is where
nearly every claim payday makes is actually demonstrated.

## Checking your work

```sh
./scripts/test.sh            # both modules, gofmt, vet
```

**Read the exit code. Do not grep the output.** `scripts/test.sh` aborts on a
vet error whose text does not start with `FAIL`, so a grep for `^FAIL` matches
nothing on a broken tree and reads as success. This has produced four false
"all green" reports; the exit code was correct every time.

After anything that touches a schema, a generator, or `schema/payday/`:

```sh
go tool pd gen --check --ts internal/apptest    # exit 0 or the commit is incomplete
```

On the database an app is deployed on, whenever a change touches what gets
written -- the trail, the outbox, a generated write path, a migration, anything
to do with nullability or ordering:

```sh
./scripts/with-postgres.sh                       # the gate, on PostgreSQL
./scripts/with-postgres.sh go test ./pdtest/...  # or anything narrower
```

It brings a database up on whatever Docker engine is reachable, or uses the one
`PDTEST_POSTGRES` names. Not every change is worth the minute -- SQLite needs no
server and that is what keeps the loop above fast -- but SQLite is permissive in
exactly the directions a write goes wrong: no real types, NULLs sort the other
way round, and a nil `[]byte` is an empty blob to it where pgx sends SQL NULL.
Twice now that last one has reached main. The long version is on
`pdtest.Postgres`.

The TypeScript halves:

```sh
npm --prefix ts run check && npm --prefix ts test
npm --prefix internal/apptest/ts run check && npm --prefix internal/apptest/ts test
```

Two are opt-in, one because it writes rather than checks and one because it is
slow:

```sh
PDTEST_UPDATE=1 go test -C internal/apptest ./...    # rewrite golden files
npm --prefix internal/apptest/ts run test:sandbox      # the script sets PDTEST_SANDBOX
```

`-C internal/apptest` because the golden files are the app's, and `./...` at the
root does not reach it.

`buf breaking` runs in CI against two baselines and both are worth running
locally before changing a `.proto`:

```sh
buf breaking --against '.git#ref=origin/main' --exclude-imports
buf breaking proto --against buf.build/payday/payday:dev
```

A break that is meant goes in `buf.yaml`'s `breaking.ignore_only`, for that one
change, and comes out once main and the registry's `dev` both have it.

`proto/` is kept for the Go client another app generated with an earlier
payday: an addition passes, anything else is a break, and a break of a file
there is also entered in `docs/migrating.md` as one that asks an app to
upgrade the other app first -- `go test ./internal/compat` refuses the
exception without it, and holds each option to its number, which buf does not
see. The rule is
[there](docs/migrating.md#what-paydays-own-schema-keeps-for-a-client-another-app-generated).

The buf every generation runs is pinned: `pdcli.BufVersion`, and beside it in
`bufSums` the digest of each file of that release, from its `sha256.txt`.
Moving it is those two and the `version:` CI gives buf-action, which
`TestTheBufCIRunsIsTheBufThisPaydayPins` holds to it. Renovate leaves buf
alone (`renovate/base.json`). CI keeps the binary between runs, under its
version (`.github/actions/buf`), so a new one is fetched once.

`version.Contract` is what code `pd gen` writes for a server relies on in the
runtime, and a generated `Check` accepts any payday at the same number. So a
change to what the generator writes for `internal/apptest`, or one that takes
away or changes something of the runtime's exported API that generated code
imports (`internal/compat/testdata/surface.txt`, rewritten with
`PDTEST_UPDATE=1 go test ./internal/compat`), either raises the number or adds
an entry to `internal/compat/compatible.md` saying why earlier generated code
runs on it as it did. CI's `contract` job runs the guard against the main
before the change, and then that main's `internal/apptest` -- generated code
and tests -- on this runtime. The first, before a pull request:

```sh
go run ./internal/compat/cmd/contractguard -base origin/main
```

## Until the first app launches, nothing is kept for an earlier payday

The owner decided it on 2026-11-09: until the first app built on payday
launches -- loft -- payday keeps nothing for an earlier payday. A change that
breaks what an earlier payday made, or what an app made while on one -- a
store, a format, a lock, configuration, generated code -- carries no path for
it: no rename list for payday's own entities, no reader of an old format, no
JSON name kept for rows written before. Its pull request says once which payday
a deployment with data migrates on first, before it upgrades.

A wire break that is meant is still declared as above, in `buf.yaml`'s
`breaking.ignore_only` until main and the registry's `dev` both have it. That
says the break is meant. It is not a path for anything.

The features that carry a rename keep their rules: `formerly` and the `rename`
package, the past's lock -- `pd gen` admits only additions to it -- and what
`pd doctor` asks. An app uses them before the launch and after it.

From that launch on, the rules that keep an earlier version working apply
again, and each says so where it is written: the past's lock below, and
`columnRenames` in `internal/pdgen/rename.go`.

## Do not edit

- `internal/apptest/**/*.g.go`, `*.pb.go`, `server/bare/`, `server/pd/`,
  `internal/ent/`, `ts/gen/` — regenerate instead
- `internal/apptest/proto/app/payday/*.proto` — these are **copies**. The source is
  `schema/payday/`, and `schema/past/` for `event.proto` and `fact.proto`, and
  `pd gen` copies and rewrites the package line
- `internal/apptest/proto/app/payday/past.lock` — the past's lock (payday#151):
  `pd gen` only adds to it and refuses a schema that lost what it holds. From
  the first app's launch on, edit it by hand only to take back a type no
  deployment ever wrote a row of. Until then, a change that leaves it holding
  what only an earlier payday wrote deletes it, and `pd gen` writes it again
  from the schema

## Where things live

| | |
| --- | --- |
| `schema/payday/` | payday's own entities, as `.proto` sources apps copy -- `archived.proto` and `access.proto` at the domains an app gives them, when its own entities hold their 5 and 6 (`option (payday.app) = {domains: ...}`, payday#163) |
| `schema/past/` | its `Event` and `Fact`, copied only into an app that declares a past, at the domains it declares (`option (payday.app) = {past: ...}`, payday#151) |
| `internal/pdgen/` | the `protoc-gen-pd` plugin — layers, walls, `List`/`Watch` |
| `internal/pdcli/` | the `pd` command, and `template/` is what `pd new` writes |
| everything else at the root | a runtime package; the package comment is its documentation |

Upstream generators are `github.com/protobuf-orm/protoc-gen-orm-service` and
`protoc-gen-orm-ent`; `internal/apptest` is the app payday is tried against and
is the one in this repository.

## Documentation

Two kinds, and putting something in the wrong one is the usual mistake:

- `docs/guide/*.md` — **how to do something.** Task-shaped, for someone using
  payday.
- `docs/*.md` — **what a part is and why.** Reference, for someone deciding.

Both are English. Neither duplicates a package comment: godoc is the detail, the
docs are the shape of the whole. When adding a runtime package, its **package
comment** is the real documentation.

## Before adding an RPC to an app

The question comes up in every app built on payday, and the wrong answer is the
easy one: **a new RPC**. Three branches, and the first is the one that gets
missed:

- **The act is what a generated verb already means** -- `Add` that also writes
  the rows its row is useless without. That is a **layer** overriding the
  generated method, and no schema change at all. A second verb beside `Add`
  would be *do it properly* next to *do it*, which is two names for one act.
  `docs/guide/server.md` § *Completing a generated verb* has the shape, and the
  three things that make it safe: the extra writes go back **through** the layer
  so its own rules meet them, they are one transaction, and the row itself goes
  to the server **below** — sending it back through the layer is the method
  calling itself, and a stack overflow no compiler catches.
- **It is an act the generated four do not name** -- verifying a secret,
  spending a link. That is an **overlay** on the entity's own service:
  `docs/guide/schema.md` § *An RPC of your own*.
- **It belongs to no single entity.** Only then a service of its own.

This is worth saying here because the guide used to read as though every
operation that means something is an RPC to declare, and two apps in a row took
it that way.

## Two habits this repository holds to

**Verify by running it.** A claim about what code does is not a claim until the
thing has been run. When adding a check, confirm it fails without the check —
this has caught a test that asserted nothing and a `pd doctor` fix that did not
compile.

**Comments say why, not what.** The reasoning lives next to the code, including
the alternatives that were rejected and what they would have cost. Do not
summarise one when moving it.
