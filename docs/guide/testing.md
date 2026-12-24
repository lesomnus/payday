# Testing

Most of a payday app's behaviour is generated, which changes what is worth
writing a test for. The wall, the minter, the trail and the page are covered by
payday's own suite; what your tests are about is your rules, and whether the
declarations you wrote mean what you thought.

`payday/pdtest` holds the parts of a harness that do not know what app they are
for: a database for one test, a clock, assertions that know about gRPC, and a
connection that never leaves the process. What stays yours is the stack and who
a test travels as, because those are the things your app decides.

**Start from the test `pd new` wrote.** `cmd/serve_test.go` has one `setup(t)`:
the app's own `cmd.Build` on a database of the test's own, `cli.Migrate`, a tenant
and a holder put there through `Ungated`, and a client of the whole of it,
interceptors and wall included, over [a connection that never leaves the
process](#4-through-a-real-connection). A test calls as somebody:

```go
c := setup(t)
ctx := auth.PlainProvider("@acme/admin").Provide(t.Context())

v, err := c.Thing().Add(ctx, req)
```

`setup` reads callers with `auth.PlainInProcess`, which believes a call made in
this process and no other, so it does not change when `cli/serve.go` stops
believing its callers. The rest of this page is what to reach for past that.

- [1. The harness](#1-the-harness)
- [2. Travelling as somebody](#2-travelling-as-somebody)
- [3. Asserting on a refusal](#3-asserting-on-a-refusal)
- [4. Through a real connection](#4-through-a-real-connection)
- [5. The two seams that make an answer comparable](#5-the-two-seams-that-make-an-answer-comparable)
- [6. Golden files](#6-golden-files)
- [7. Testing the wall](#7-testing-the-wall)
- [8. The browser](#8-the-browser)
- [9. Relationships](#9-relationships)
- [10. A search engine for a test](#10-a-search-engine-for-a-test)
- [11. An issuer for a test](#11-an-issuer-for-a-test)
- [12. A session store of your own](#12-a-session-store-of-your-own)

## 1. The harness

Build the app twice: once as it is served, and once with no wall.

```go
type App struct {
	Db      *ent.Client
	Walled  app.Server   // what a caller reaches
	Ungated app.Server   // for arranging state
}

func New(t *testing.T) *App {
	x := require.New(t)

	drv, dsn := pdtest.DB(t)
	db, err := sql.Open(drv, dsn)
	x.NoError(err)

	dia := dialect.Postgres
	if drv == "sqlite3" {
		db.SetMaxOpenConns(1)
		dia = dialect.SQLite
	}

	c := ent.NewClient(ent.Driver(entsql.OpenDB(dia, db)))
	t.Cleanup(func() { c.Close() })
	x.NoError(c.Schema.Create(t.Context()))

	walled, err := bare.NewServer(c, bare.WithMinter(pd.Minter()), bare.WithScope(pd.Wall()))
	x.NoError(err)

	ungated, err := bare.NewServer(c, bare.WithMinter(pd.Minter()))
	x.NoError(err)

	return &App{Db: c, Walled: walled, Ungated: ungated}
}
```

Note what is **not** written by hand here: the minter comes out of
`(payday.entity).domain` and the wall out of the tenancy declared beside it. If
a test has to state either of them, something in the schema did not say what you
thought.

### The database is one test's own

`pdtest.DB(t)` answers a driver and a DSN. With nothing in the environment that
is an in-memory SQLite database of this test's own, so tests are independent and
there is nothing to tear down. `SetMaxOpenConns(1)` for that case only, because
such a database belongs to the connection that opened it — PostgreSQL has no
such rule and pooling is the point of it there.

Name a server and the same suite runs on it, with no test changed:

```sh
$ PDTEST_POSTGRES='postgres://app:app@127.0.0.1/app?sslmode=disable' go test ./...
```

Each test then gets a **schema of its own** inside that database, created when
it starts and dropped when it ends, named after the test so that a leak says
which one leaked, with eight hex digits after the name that keep two tests
apart whose names agree — in two packages, or for longer than the 63 bytes
PostgreSQL keeps of a name.

Worth doing, because everything payday generates is SQL and SQLite is permissive
in the directions that hide a mistake: no real types, NULLs sorted the other way
round, and a driver that turns a nil `[]byte` into an empty blob where pgx sends
SQL NULL. That last one was not hypothetical — the first time payday's own suite
met PostgreSQL, ten tests failed on two NOT NULL columns the trail and the
outbox had been writing nil into since they were written. It stays opt-in
because SQLite needs no server, and a suite nobody can run without one is a
suite nobody runs.

Which leaves knowing a DSN and having somewhere to get one, and that is enough
friction that the answer arrives from CI rather than from a desk. payday's own
[`scripts/with-postgres.sh`](../../scripts/with-postgres.sh) is that gap closed:
it uses the database `PDTEST_POSTGRES` already names, or starts one on whatever
Docker engine is reachable and takes it away afterwards. An app is welcome to
copy it — there is nothing payday-specific in it.

If your harness builds from your app's own configuration rather than from
`sql.Open`, the two answers go straight in: `config.DbConfig{Driver: drv, Dsn: dsn}`.

### `Ungated`, and why the harness goes beneath `pd`

`Ungated` is not a privilege. It is a server instance the wall was never
installed on, and a test needs it for the same reason a deployment does: there
is nobody to be inside a tenant before there are tenants. Why that is two
instances rather than a superuser flag is
[the server guide §2](server.md#2-the-two-servers-and-why-there-are-two).

This harness says `bare.NewServer` where a deployment says `pd.NewSink`, and the
two are not alternatives: `NewSink` calls exactly this constructor and wraps what
it answers with, adding the parts that are payday's rather than the ORM
generator's — the namer that decides an alias, the keyset paging behind a `List`,
and publishing to a `Watch` — after checking that the payday in the binary is the
one that generated the code. `pd.NewSink` is therefore the canonical way to build
a server. A harness may go beneath it while what a test is about is what `Add`,
`Get`, `Patch` and `Erase` do to a row; the moment it touches a `List`, a
`Watch` or an alias, it has to build the sink.

Naming is entirely up there — the name payday makes up when the request carried
none, the folding that makes `"  Acme "` and `"acme"` one row rather than two,
and the refusal of a given name that is not a name. Beneath the sink an alias is
whatever string arrived, stored as it arrived, so a test that asserts on a name
through a bare server is asserting on something the served app would never have
kept. A test about the interceptors builds the whole stack your `cmd` builds —
see [4](#4-through-a-real-connection).

## 2. Travelling as somebody

Every read through `Walled` narrows by what the frame says. So a test says who
it is:

```go
func As(ctx context.Context, ids ...pdid.Id) context.Context {
	f := frame.New(pdid.New(pd.TenantDomain), pdid.Nil, frame.Whole())

	return frame.Into(ctx, f.WithScope(frame.Only(ids...)))
}
```

```go
ctx := As(t.Context(), acme)
vs, err := a.Walled.Robot().List(ctx, req)
```

A context with no frame is a request nobody vouched for, and the generated
servers refuse it with `Unauthenticated`. That is the intended behaviour and it
is worth having one test that asserts it, because it is the failure mode of
forgetting to wire the auth interceptor.

## 3. Asserting on a refusal

`pdtest.X` is `require.Assertions` plus the one thing gRPC needs:

```go
x := pdtest.NewX(t)

_, err := a.Walled.Robot().Get(ctx, ref)
x.ErrCode(codes.NotFound, err)
```

`x.ErrCode` says which code came back when it is not the one you wanted, rather
than `Error(t, err)` passing for the wrong reason. Most of the interesting
assertions in a payday app are about a code: the wall answers `NotFound` rather
than `PermissionDenied` (a row you may not see does not exist as far as you are
concerned), a closed method answers `Unimplemented`, a stale patch answers
`FailedPrecondition`.

The last of those is worth a test of its own, and the test is two halves: the
patch whose `date_updated` no longer holds is refused, and **the same patch with
the version as it is now lands**. Without the second half a refusal proves only
that something was wrong, not that the premise was.

## 4. Through a real connection

When what you are testing is the interceptors — auth, limits, what is closed —
calling the server directly skips the thing under test.

```go
g, err := s.Grpc(ctx, c, pdtest.Logging(t))   // the server `cmd.Build` made, as it serves
x.NoError(err)

robots := app.NewClient(pdtest.Serve(t, g)).Robot()
```

`pdtest.Serve` gives a `*grpc.ClientConn` over an in-process listener — a
channel rather than a port, so tests can run in parallel and nothing needs a
free port. It is a real client and a real codec: a message that does not
round-trip fails here and not in staging. The server is stopped when the test
ends, because one left running leaves its goroutines running too, and what they
break lands in whatever test happens to be next.

`pdtest.Logging(t)` attaches what the server logged to the test that ran it, so
a failure comes with the server's side of it — including a recovered panic and
its stack, which is otherwise an `Internal` error and no hint of where.
`pdtest.Logger(t)` is the same thing as an `*slog.Logger` if you need to hand one
somewhere else.

What only a real listener shows — `server.tls`, the HTTP listener, a client that
dials TLS — needs a certificate. `pdtest.Cert(t)` is one for 127.0.0.1, ::1 and
localhost, good for an hour: `CertFile` and `KeyFile` for a configuration, `Pair`
and `Pool` for a `tls.Config` that serves and one that dials.

## 5. The two seams that make an answer comparable

Two things differ on every run, and both can be handed in:

```go
func told(t *testing.T, db *ent.Client) app.Server {
	ks := map[string]pdid.Id{
		"app.Tenant": pdid.MustParse("0199c3f4-2a10-8001-8a03-9f2e1c4d5b01"),
		"app.Robot":  pdid.MustParse("0199c3f4-2a10-8007-8a03-9f2e1c4d5b07"),
	}

	s, err := bare.NewServer(db,
		bare.WithClock(pdtest.Clock()),
		bare.WithMinter(bare.MinterFunc(func(_ context.Context, entity string, _ uuid.UUID, _ bool) (uuid.UUID, error) {
			v, ok := ks[entity]
			require.Truef(t, ok, "this test has no identifier for %s", entity)

			return v.Uuid(), nil
		})),
	)
	require.NoError(t, err)

	return s
}
```

**`WithMinter`** decides the identifier a row gets. **`WithClock`** decides what
a timestamp holds; `pdtest.Clock()` answers `pdtest.At` — 2001-02-03 04:05:06
UTC — forever. What a clock answers is stored, and answered, at the microsecond,
as every time the store writes is on every database: a clock with nanoseconds in
it is cut, so compare an answer with the time cut (`Truncate(time.Microsecond)`),
not with what the clock said.

A minter answers with a `uuid.UUID`, so a map of `pdid.Id` hands back `v.Uuid()`:
an identifier that says what kind of thing it names is a distinct type, and that
is the point of it. The missing key is asserted rather than shrugged at, because
the zero `pdid.Id` is a real UUID as far as the database is concerned — an entity
nobody thought of would be minted the nil one, quietly, and the golden file would
record it as if it had been meant.

Without a clock, the most a test can say about a stamp is that it is near now,
and the interesting questions are not near now. They are *did the version move*,
*does an erase stamp both fields together*, *is what came back the row that was
written*. Each is a comparison, and a comparison needs a value the test chose.

A constant rather than something that advances, because what these are for is
the answer and not the ordering. A test **about** ordering wants a clock it
moves itself, which is a closure over a variable and needs nothing from here:

```go
var now time.Time
s, _ := bare.NewServer(db, bare.WithClock(func() time.Time { return now }))

now = at
v, _ := s.Robot().Add(ctx, req)
now = at.Add(time.Hour)
u, _ := s.Robot().Patch(ctx, patch)
// u.DateUpdated moved, v.DateCreated did not
```

This is not about clock skew. What a deployment's clocks say to each other is
the deployment's business.

### Keying the minter by entity, not by a counter

A counter means a test that adds rows in a different order gets different
identifiers — so adding a setup line at the top changes every recorded answer
below it. Answering off the entity's name makes the setup order irrelevant.

The key is `app.Tenant` and not `payday.Tenant`: `pd gen` copies payday's
entities into your schema and rewrites their `package` line, so the name a
minter is asked about is the app's. See
[the generation contract §3](../schema.md#3-whose-names-these-are).

## 6. Golden files

With both seams handed in, the whole answer is comparable:

```go
t.Run("the robot", func(t *testing.T) { pdtest.Golden(t, robot) })
```

```sh
$ PDTEST_UPDATE=1 go test ./...
```

That writes `testdata/TestWhatever_the_robot.txtpb`; without it, the message is
compared against what is recorded, and a mismatch prints both — what was
recorded and what was answered, whole.

### Why the whole message

Because the fields a test asserts on are the ones somebody thought of. A
generated server answers with everything the schema declared, and the way that
answer goes wrong is a field nobody was asserting — an edge that came back
empty, a version that did not move, a column an overlay renamed. **A comparison
of the whole message is the only assertion that covers a field added after it
was written.**

### Two details

It is prototext rather than bytes, which is what makes those two blocks
something a person can read against each other. Bytes are read by nobody.

And it is an environment variable rather than a `-update` flag, which is the
usual Go idiom, because a flag has to be *registered* — `go test` refuses one it
has not been told about, before any of this runs. Registering it in `pdtest`
would put it on every binary that imports the package, including the ones that
never call `Golden`.

## 7. Testing the wall

The wall is generated, so what is worth testing is that you declared what you
meant. One test per entity, in the shape "two tenants, and one cannot see the
other's row":

```go
acme := a.tenantOf(ctx, x, "acme")
other := a.tenantOf(ctx, x, "other")
arm := a.robotOf(ctx, x, acme, "arm-01")

_, err := a.Walled.Robot().Get(As(ctx, other), ref(arm))
x.ErrCode(codes.NotFound, err)
```

If that test **fails**, the entity is not behind the wall: it said `global: {}`
and you did not mean it to. Leaving tenancy out is `tenanted: {via: "tenant"}`,
so the wall is on unless the dangerous answer was written down — and an entity
whose `tenant` edge is missing or goes somewhere that is not the tenant is
refused at generation rather than served openly. See
[what you get by saying nothing](permissions.md#1-what-you-get-by-saying-nothing).

The other half of the same declaration is worth one test too: an entity that
*did* say `global: {}` is readable from every tenant, and that test passing is
what says the word meant something. A pair like that turns a line of schema into
behaviour somebody can read.

An entity two steps from its tenant — `via: "robot.tenant"` — deserves the first
test more than the others do, because that is the case a hand-written wall gets
wrong quietly: easy to write for the entity that holds a tenant, easy to forget
for the one that reaches it through something else.

## 8. The browser

The TypeScript half runs under vitest, and what each layer is tested against is
a decision rather than a convenience.

The **store** is tested against no transport at all. It is a local copy of the
rows one caller may see, and nothing it does is a call; a transport in that test
would be scenery.

The **React bindings** and the **IndexedDB mirror** run against a fake transport,
deliberately. What those tests are about is who re-rendered and what landed in
the database, and a real server would make each of those a question about timing
as well. The mirror's IndexedDB is not faked in the same sense: it is
`fake-indexeddb`, an implementation of the specification rather than something
that agrees with whatever the test believes.

The **query layer** and the **client** start a real Go server and send it bytes.
A mock would agree with whatever the TypeScript believes, which is the one thing
not worth checking; what is worth knowing is whether the descriptors protobuf-es
wrote and the ones protoc-gen-go wrote describe the same thing, and when a row
changes, whether everything drawing it is told.

The sandbox — the whole app compiled to wasm, running in a page — is a test too,
and it has a script of its own rather than a place in `npm test`:

```sh
$ npm run test:sandbox
```

The script is what sets `PDTEST_SANDBOX`, and the test file skips unless that
variable is set, so it can sit beside the others and cost nothing on a plain
`npm test`. What it costs when it does run is a wasm build of the entire server,
a chromium and a dev server; CI builds the wasm and installs the browser first,
then runs the script exactly as written above.

That is the minute that buys the one thing neither half's own tests can say. The
wasm build says the app still compiles for the browser; this says the binary it
built actually runs, and that the two halves are the same program. Why that
distinction is worth paying for, and what a sandbox costs measured, are in
[the browser](../client.md#2-the-whole-app-in-a-page).

What a server that is not the Go one owes these suites, to be judged by them, is
in [`internal/apptest/ts/CONFORMANCE.md`](../../internal/apptest/ts/CONFORMANCE.md).

## 9. Relationships

An app that asks a relationship engine
([Ask a relationship engine](relationships.md)) tests its own rules -- this
caller may move that robot, that one may not -- and relies on three things
for the generated paths, each answering a different question:

1. **Is the sink's behaviour right?** payday's own tests of one entity in
   depth (`internal/apptest/cmd/relation_read_test.go`, `relation_write_test.go`,
   `relation_resource_test.go`: Robot, and Holder and Tenant where they
   differ). They are what show that a refused write by name is refused, that
   a `List` is narrowed on every page, that a `List`'s carried rows are
   asked about, that a `Watch` reads back through the decision, that an item
   carries the edges its request sets.
2. **Is that behaviour generated for every entity?** payday's generator test
   (`internal/pdgen/coverage_test.go`): for every entity the relations decide,
   each piece of the template is emitted -- on the generated text, which
   shows a piece is there and not that it is right.
3. **Is every RPC of *your* app asked about, and is the answer used?** The
   walk, `pdtest.Covered`, below: the one you run.

You have no copy of the first two. You rely on payday's, because your sink
comes from the same generator; the walk is what holds your app -- what it
serves, what it excepts, and how it is stacked. `pdtest` also gives you an
engine to write your own rules' tests with.

### An engine for a test

`pdtest.Engine` is a `relation.Checker` and a `relation.Lister` that answers
from what the test tells it and keeps what it was asked:

```go
e := pdtest.NewEngine(t).Refuse(arm) // everything else is allowed
g, err := pd.NewRelations(e, relation.Options{Entities: []string{"app.Robot", "app.Cell"}})
x.NoError(err)
walled = walled.WithRelations(g)

_, err = walled.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: arm.Bytes()}.Build()}.Build())
x.ErrCode(codes.PermissionDenied, err)
x.Len(e.Items("app.Robot"), 1) // asked once, by key, before the row was looked for
```

`internal/apptest/cmd/testing_guide_test.go` runs it.

**Allow, refuse.** It allows everything until it is told otherwise:
`Refuse(ids...)` refuses every action on those objects, `RefuseAction`,
`RefuseEntity` and `RefuseActionOf(action, entity)` what they say, `RefuseAll`
everything, and `RefuseWith(f)` whatever `f` says yes to -- the rule a test is
about, *an Add under this cell*. An item is refused when any of them refuses
it, and `Allow()` forgets them all.

**What it lists, and when that agrees with what it checks.** An open `List`
is narrowed by the Lister, so a fake whose Lister answered *every row* while
its Checker refused one would show that row in a list and refuse it to a
`Get`: a test that passes for a reason no adapter has. While every refusal it
was told decides by the item alone -- objects, actions, entities, and a
`RefuseWith` function that reads only the item and keeps no state -- **it never
lists a row a read of which `Check` would refuse, and lists fewer than `Check`
allows only of rows it was not told of.** It lists every object while nothing
it was told can refuse a read of one of the entity, none when a read of every
one is refused, and, when particular objects or a function are refused, the
rows told with `Exist(ids...)` that a read of is allowed -- so a row it was
not told of is left out. A function is asked about each of those rows as a
read under the `List`'s own method, so one that reads `q.By` or `q.Method`,
or keeps a count, is answered otherwise there than a `Get` would be: such a
function scripts a `Check`, and a test that uses one and lists says what it
lists with `ListWith`. With `RefuseWith` set an open `List` needs `Exist` even
when the function refuses no read; say a refused write with `RefuseAction`
or `RefuseActionOf` to keep open lists whole. Told of no rows where it needs
them, it **fails the test**, saying so -- the Guard would only have answered
`Unavailable` -- which is why `NewEngine` takes the test (and, asked after the
test ended, it answers the error alone). `ListWith(f)` is for
a test about a Lister that does disagree, and `Fail` for one that fails.

**No Lister.** `e.Checker()` is the same engine with no `Lister`, which is a
configuration an adapter may well be: an open `List` is then `Unimplemented`.

**What it was asked.** `Queries()`, `Listings()`, `Items(entity)` and `Checks()`
read everything since `Reset()`; `Take()` and `TakeListings()` are what one step
asked, and forget it.

**Failing.** `Fail(err)`, `Panic(v)` and `Delay(d)` -- which ends with the
context, as an adapter should -- fail every Check and every Readable as the
Guard says it fails one: `Unavailable` or `DeadlineExceeded`, never an
answer. `Short(true)` makes every Check answer one item too few, which is
`Unavailable`; a Readable has no length and is not touched. `Before(f)` runs
first and is how a test holds the engine, or makes one that ignores
cancellation. `Heal()` takes them all away.

### Walk what you serve

`pdtest.Covered` walks every service your server registers, by its
descriptors -- nobody lists them -- and calls each generated operation of an
entity the Guard decides with a key of that entity's domain that nobody made.
A call that names a row by key asks the engine before it looks for the row,
so what it asks and what it answers are there without a row to see them by:

```go
func TestNoGeneratedPathGetsRoundTheRelations(t *testing.T) {
	pdtest.Covered(t, pdtest.Coverage{
		Engine: pdtest.NewEngine(t).RefuseAll(),
		Serve: func(t *testing.T, engine relation.Checker) pdtest.Served {
			a := NewApp(t)
			guard, err := pd.NewRelations(engine, relation.Options{Entities: []string{"*.*"}})
			require.NoError(t, err)
			stack, err := app.Build(a.WalledSink.WithRelations(guard) /* your layers, as serve.go stacks them */, pd.GateBuild(pd.GateAssets(a.Assets)))
			require.NoError(t, err)
			return pdtest.Served{
				Server: a.Grpc(t, stack), // the *grpc.Server serve.go builds, interceptors and all
				Guard:  guard,
				Caller: a.As,        // ctx -> ctx carrying an ordinary caller's credential
				Tenant: a.Tenant,    // that caller's tenant
				Rows:   a.CountRows, // every row of every table, the trail's too
				Row:    a.RowOf,     // optional: a row of an entity the caller can see, from your fixtures
			}
		},
		Except: except,
	})
}
```

What you supply is your own harness ([section 1](#1-the-harness)) under any
names:

- `Serve` is called once a walk, on a fresh database, with the engine the
  walk asks; it builds the Guard from that engine for `*.*` and installs it on
  the walled sink the way `serve.go` does. `a.Assets` is the file store your
  harness built, in memory (`AssetStores: flob.NewMemStores()`): a gate whose
  schema has a `payday.Asset` field does not build without one. A test process
  that serves such an app -- `Serve`, not only `Build` -- names
  `server.http.addr` too (`127.0.0.1:0` will do), since a server that keeps
  files is refused without the listener that serves them.
- `Server` is the `*grpc.Server` your app serves -- its interceptors and every
  service registered, since what is registered is what is walked.
- `Guard` is the one installed: the walk asks it which entities it decides.
- `Caller` turns a context into one carrying an ordinary caller's credential,
  which your interceptors turn into a frame; `Tenant` is that caller's tenant.
  An `Add`'s reference to the tenant entity is set to it, so that an `Add` of
  an entity that must name its tenant reaches the relations; no other
  reference is set.
- `Rows` counts every row of every table, so a refused call that wrote is seen.
- `Row`, optional, makes a row of an entity the caller can see with your own
  fixtures, and a reference naming it by alias or slug where it has one.
  Without it, the walk holds each operation only to what it asks.
- `Except` is every RPC the walk does not call, each with why -- below.

`internal/apptest/cmd/testing_guide_test.go` runs this, and
`relation_coverage_test.go` is the test app's own spelling of it.

#### What the walk proves

Each call is held to **one Check by its own operation** (`Query.By`; a
`Watch`'s by its entity's `Get`) **under the RPC dispatched**
(`Query.Method`), whose items, compared by action, entity and object, are: a
`Get` a read; a `Patch` and an `Apply` a read and a patch; an `Erase` a read
and an erase; an `Add` an add of its key; an `AddMany`, sent two items, an
add of each. Each add must carry the edge to the caller's tenant the walk
set; no other edge is held -- one a `Patch` moves, an `Apply`'s document --
which is payday's own tests'. Any other Check of the call may only read, and
nothing of the key. A refused call writes nothing, by `Rows`. Then, walk by
walk:

- **Refusing everything** (your `Engine`): a `Get`, `Patch`, `Apply`, `Erase`
  and a `Watch` opened on the key are the refused read; an `Add` and an
  `AddMany` the refused write -- or, where the tenant they name is decided, the
  gate's refused read of it; an open `List` an empty page that asked the
  Lister, and `Unimplemented` when walked again with no Lister.
- **Allowing everything**: nothing is `PermissionDenied`, so the refusals
  above were the relations', not the gate's.
- **Reads allowed, writes refused**: an `Add` and an `AddMany` are the refused
  write; every other call answers with the code it got with everything
  allowed -- a write refused of a row the caller cannot see is not told. It
  needs the allowing walk to have run first, and fails, saying so, when it
  did not.
- **With a row**, for each entity `Row` makes one of, the engine scripted case
  by case:
  - a read refused, by key and by the row's name where `Row` gave one, is the
    refused read;
  - a `Patch`, `Apply` or `Erase` of the row, its read allowed and its write
    refused, by key and by name, is the refused write;
  - each of those wrote nothing: by the row counts, and, where the entity has
    a `Get`, by a `Get` of that row;
  - a `List` naming the row by key shows it on its first page when the read
    is allowed, and does not when it is refused;
  - an open `List`'s first page is the row alone when the Lister lists the row
    alone, and empty when it lists nothing; later pages are payday's own
    tests';
  - a `Watch` opened on the row refused is refused;
  - a row a `Get` selecting every edge carries, refused, comes back as its
    reference, or is left out of a list edge. A `List`'s carried rows are not
    held here.

**An entity walked without a row is held to what it asks and under which
method; nothing in the walk shows its answer is used.** The test's log says
what was not proven: the entities walked without a row; of those with one,
the ones that could be named and were given no name (no call by name was
made), the ones with no `List` by key, the ones with no `Get` (seen unchanged
by the row counts alone); and each excepted operation of an entity the
relations decide, with its reason.

An entity or an RPC added tomorrow is walked, or the walk fails until it is
excepted; an exception that excepts nothing served fails too.

#### With your adapter and a real engine

The two refusing walks run with your adapter too. Give `Engine` the adapter
on an engine that holds your schema and no relationships -- it refuses
everything, as `RefuseAll` does, and lists nothing through a real Lister --
with the same `Serve` and `Except`, and set `EngineOnly`. That leaves out the
other three walks: they script their engine for each call, about keys the walk
makes up as it goes, and a real engine allows an object only through a tuple
about it. They stay the fake's.

What the refusing walks prove beyond the fake's run: every entity the walk
decides is asked through the adapter, in your generated names, of the
engine's schema, and the refusal comes back. A type or a permission the
schema lacks, or a name the adapter spells otherwise, fails the whole call
`Unavailable`, and the walk wants the refused read or write. So the schema
must define every entity `*.*` selects. The test app's
`TestSpiceDBRefusesEveryGeneratedPath` does this with the SpiceDB adapter,
against the server `PDTEST_SPICEDB` names; `./scripts/with-spicedb.sh`
starts one and runs it.

#### Exceptions

`Except` names an RPC by its full method (`/app.RobotService/Move`) -- any RPC
-- or a service (`app.AuditService`), which excepts only that service's
generated operations of an entity the relations do not decide. Anything else
on such a service, added later, needs a line of its own. A method of an
entity's service that the walk does not know is reported as such: either
payday generates it and `pdtest` must learn it, or it is yours. Each generated
write of an entity whose schema says `global: {}` and not `writes` is excepted
too: the gate refuses it before the relations are asked. So is each write the
schema names in `closed`, which `pd.Closed` refuses.

```go
var except = map[string]string{
	"app.AuditService":              "the trail: a recording entity, which no pattern selects",
	"/app.TenantService/Add":        "the gate refuses it Unimplemented to everybody",
	"/app.FleetService/Add":         "the gate refuses it PermissionDenied to everybody: its schema says `global: {}`",
	"/app.RobotService/Move":        "this app's own: reads through the sink's Get and writes through its Patch",
	"/payday.ResourceService/Watch": "the resource stream: held by a test of the projector",
	// …
}
```

#### What payday's own tests prove

payday's generator test (`internal/pdgen/coverage_test.go`, payday's and not
yours) holds what the generator writes, for every entity the relations decide
in a schema of every shape, **on the generated text**: each operation calls
the decision before the server behind, by its own method and with the write
it makes; a bounded `List` decides its keys and an open one calls the Lister;
the relations scope keeps out the refused keys and all but what the Lister
listed; a `Get` and a `List` call `Carried` with what they read; a name is
looked up and its key asked with the others; a `Watch`'s key resolution and
read-back call the sink's own `Get` and `List`; the projector of the
resource stream asks; and which entities are decided is one rule. Text shows
a piece is there, not that it is right -- the expected call beside a wrong
argument passes -- so whether each piece behaves rightly is held, in
behaviour, by payday's tests of one entity in depth. Neither runs on your
schema: your walk is what holds your generated code.

#### What is left to you

- **Your own RPCs.** An RPC you wrote reads and writes whatever its code
  does: through the sink, and it is asked; through ent or a `bare` server, and
  nothing is. The walk calls none of them. Test each one's refusals as the
  test app tests `Move` (`TestAnRPCOfTheAppsWritesThroughWhatItAsks`), with an
  `Engine` refusing what it should.
- **Everything you excepted**, for the reason you wrote.
- **The resource stream.** It reads through no `Get`: hand the projector the
  walled sink makes an image of each kind -- its key and every other key
  filled from the descriptor, through a sink with relations and no wall --
  through an engine that allows everything, then one that refuses
  everything, and see it sent and then not, asked both times. The test app's
  `TestEveryResourceKindIsAskedAbout` is that.
- **An open `Watch` after a refusal.** The walk refuses a `Watch` opened on a
  refused row; that a row refused *after* it opened is said as gone needs a
  write of the row the walk does not know how to make. payday's
  `TestAWatchIsAskedThroughItsGetAndItsList` does it for Robot, and the
  generator test holds the call for every entity on the text.
- **An entity walked without a row**, and what the log lists as not proven:
  give `Row` a fixture for it, and a name where it has one.
- **Your adapter's rules** -- *an Add under this cell*, *a viewer may not
  edit* -- with an `Engine` scripted to them, or your adapter against a real
  engine.

## 10. A search engine for a test

`pdtest.SearchEngine` is a `search.Engine` -- not the relationship `Engine` of
section 9 -- that keeps the documents it is written, answers from them, and
keeps every op and query it was handed. Until it is told otherwise it is
honest, to the contract in [the search guide](search.md#5-what-an-engine-is-held-to):
a write older than what it holds of a row is dropped, a removal's included, and
a query is answered by `search.Line.Match`, held to each kind's tenants,
readable rows, fields and keys, and to the limit, with `more` true exactly when
it left a match out. Its order is the better degree first, then the kinds'
order in the query, then the identifier.

What it is for is a test that the code asking it shows nothing it should not,
**whatever the engine answers**. So it can be told to lie:

```go
e := pdtest.NewSearchEngine(t).IgnoreTenants() // answers the rows of every tenant
x.NoError(e.Write(ctx, []search.Op{search.Put(search.Doc{
	Type: "robot", ID: arm, Tenant: theirs, Version: now,
	Lines: []search.Line{{Field: 5, Text: search.Fold("Arm")}},
})}))

hits, _, err := e.Find(ctx, search.Query{Text: "arm", Limit: 10, Kinds: []search.Kind{{
	Type: "robot", Tenants: search.Only(mine), Readable: search.Every(), Fields: []int32{5},
}}})
x.NoError(err)
x.Equal([]search.Candidate{{Type: "robot", ID: arm}}, hits) // another tenant's row
```

`pdtest/search_example_test.go` runs it.

**Lie.** `Invent(candidates...)` answers those first, rows that are nowhere;
`IgnoreTenants()` and `IgnoreReadable()` answer as if the kind's set were
`search.Every()`; `IgnoreText()` answers, after the matches, the rows the other
conditions let through that do not match; `FlipMore()` says there were more
when there were none and none when there were; `IgnoreLimit()` answers every
candidate. `FindWith(f)` answers with `f` for anything those do not say.
`Honest()` takes every lie back.

**What it holds and was handed.** `Docs()` and `Doc(type, id)` are what it
holds now; `Clear()` forgets it, as an index lost and made again empty.
`Ops()` and `Queries()` are everything since `Reset()`, written or not,
answered or not; `TakeOps()` and `TakeQueries()` are what one step handed, and
forget it.

**Failing.** `Fail(err)`, `Panic(v)`, `Delay(d)` -- which ends with the
context -- and `Before(f)` fail every `Write` and every `Find`; `OnWrite()` and
`OnFind()` say the same of one of the two, so an engine can take no writes
while it answers from what it held, or the other way round. A failed write
applies nothing. `Heal()` takes the failures away; lies are not failures.

**Misuse fails the test.** A document with no type or identifier, a line not
folded or at no field, an identifier's line that is not `search.ID` of the
document's identifier, a query not folded or with a limit below zero: each is
answered `pdtest.ErrSearchMisused`, and the test is failed saying which -- the
caller would log the error and retry, or answer `Unavailable`, and the reason
would reach nobody. That is why `NewSearchEngine` takes the test.

**A whole tenant.** It is a `search.TenantRemover`: `RemoveTenant(ctx,
tenant)` takes out every document of the tenant and forgets its removals, and
`RemovedTenants()` is every tenant it was handed. It fails as `Write` does. A
test of an engine without the ability hides it: `struct{ search.Engine }{e}`.

**Named in configuration.** `searchtest.Named(t, e)`, of `config/searchtest`, registers `e` under a
name of its own, in the test binary alone, and answers the
`config.SearchConfig` that names it -- so a server is built with the engine
as a deployment's is, and the queue, the index loop and the search are all
given it ([the search guide](search.md#13-the-engine-and-the-index-it-keeps)).

## 11. An issuer for a test

`auth/authoidc/oidctest` is an OpenID Connect issuer on a loopback address:
discovery, a key set, the authorization code grant with PKCE, the device
authorization grant (RFC 8628), refresh, revocation (RFC 7009) and
RP-initiated logout. It is what a relying party -- `authoidc`'s sign-ins, or
an app's own -- is tried against, so it holds a client to what a real issuer
does rather than echoing what it is sent: a redirect is registered exactly
(a loopback one on any port, as RFC 8252 allows), PKCE is S256 and required,
a code and a refresh token are spent once -- a refresh token presented twice
ends every token rotated from the same sign-in, as Hydra does -- a
confidential client's secret is taken from the `Authorization` header and
nowhere else, and a device code is polled no faster than its interval and is
asked for with `client_id`, `scope` and `audience` alone.

```go
is := oidctest.New(t) // NewTLS for HTTPS, trusted by is.HTTPClient() alone
is.Register(oidctest.Client{
	Id: "app", Secret: "s",
	Redirects:  []string{"https://app.test/oidc/callback"},
	PostLogout: []string{"https://app.test/"},
})
is.SignInAs("0199c3f4-2a10-8002-...")
```

Nobody is asked to sign in: the authorization endpoint redirects back at once
with a code for that subject, so a test drives the round trip with an
`http.Client`. A device code waits for `Approve(userCode)` -- or for its
verification address to be opened -- or approves itself after
`ApproveAfter(n)` polls; `SlowDown(n)` answers the next polls `slow_down`.
`SignInAs("")` is nobody signed in: a request with `prompt=none` is then
answered `login_required`.

**A token of the test's own** is `Sign(typ, claims)`: exactly these claims, with
nothing filled in, under the key the issuer signs with, for what no sign-in here
would be issued. `KeyFetches()` is how many times the key set was fetched, for a
test of what a verifier keeps.

**A process of its own.** A browser test runs its issuer outside the test, where
there is no `testing.TB`:

```go
is, err := oidctest.Start("127.0.0.1:5556") // and is.Close() when it is done
```

`Start` takes a loopback IP and refuses every other address, and a name,
`localhost` too: this issuer signs in whoever it is told to, so an app that trusts it
lets in everybody who can reach it. payday has no command for it and no login
form. The program that calls `Start` is the test's, and so is the way the test
reaches `SignInAs` in it, an endpoint on loopback say.

**Misbehaving.** `Fault(...)` bends every token from then on until `Clear()`:
`WrongNonce`, `WrongAudience`, `WrongIssuer`, `WrongParty` (the client among
two audiences, `azp` the other), `SeveralAudiences` (the same, and no `azp`),
`Expired`, `WrongAccessHash`,
`IdTokenAsAccess` (and no `at_hash`), `NoIdToken`, `UnknownKey`, `Deny`, `NoIss`
(an authorization response without `iss`, which discovery says it sends;
`AnnounceIss(false)` is an issuer from before RFC 9207). `Rotate()` signs with
a new key published beside the old, `Retire()` drops the old,
`KeepRefreshToken(true)` is an issuer that does not rotate refresh tokens,
`SignedInAt(t)` is an issuer remembering a sign-in from `t`, and
`Intercept(f)` answers any request instead -- a stall, a body too large.
`Authorizations()`, `DeviceAuthorizations()`, `TokenRequests()`,
`Revocations()` and `Logouts()` are what it was sent; `Live(refreshToken)`
and `Revoked(token)` what became of a token.

## 12. A session store of your own

An app that keeps [its sessions](signing-in.md#where-sessions-live) in a table
implements `authsession.Store`, and `auth/authsession/storetest` holds that store to
every rule the interface states:

```go
func TestSessions(t *testing.T) {
	storetest.Run(t, func(t *testing.T) (authsession.Store, authsession.Session) {
		b := setup(t)

		return session.Store{Db: b.Ent}, authsession.Session{
			Id:       b.Holder.String(),
			TenantId: b.Tenant.String(),
		}
	})
}
```

The function is called once per rule and answers a store, and who signs in: an `Id`
the store can keep, which is a holder that is there where the row points at one, and
the `TenantId` your `Verify` sets, if it sets one. The rules are that a session comes
back as it was kept, `Key`, `Grant` and `DateAuthenticated` included; that an expired
one is forgotten or comes back expired; that `Renew` moves the idle deadline, moves
nothing else and never makes a row, also while a sign-out is under way; and what a
missing key answers. `Held` may be refused, with `ErrCannotHold`, and not dropped.

What it does not try is the store being down, which has to be any error but
`ErrNoSession`, and what your store does beside the interface: its sweep, its trail,
ending every session of one person.

## Where to go next

- [The server](server.md) — the stack a harness builds.
- [Permissions and the wall](permissions.md) — what the wall test above is
  asserting.
- [Declaring an entity](schema.md) — where the minter and the wall come from.
- [The browser](../client.md) — the client the TypeScript suite is about.
- [Ask a relationship engine](relationships.md) — what the engine of section 9
  stands in for.
- [Search](search.md) — the contract the engine of section 10 keeps.
