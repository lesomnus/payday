# Commands on your binary

Every app ends up needing the same commands — read a row, list a page, add one,
fix a typo in an alias — and every app has written them by hand. `payday/pdcmd`
builds them from what is already in the binary:

```go
t, err := pdcmd.New(to)
if err != nil {
	return err
}

if err := t.Mount(root); err != nil {
	return err
}
```

That is the whole of it. `robot get`, `robot list`, `holder add`, `tenant
patch`, and so on for every entity your schema declares — at the root of your
binary, or under a command of your own if that is where you mount it. Both
words are the schema's: the entity's name, and the RPC the verb calls.

For what these commands are and why they are in `pdcmd` rather than in `pd`, see
[the server guide](server.md#8-the-commands). This page is how to use them.

---

## 1. The connection is yours, and it is opened late

`pdcmd.New` takes a `Connector` — one method, answering with a
`grpc.ClientConnInterface` and how to let it go. It does not dial, does not
authenticate, and reads no configuration file.

```go
type Connector interface {
	Connect(ctx context.Context) (Conn, func(), error)
}
```

That is not an omission. **Where to connect, as whom, and what that credential
may do are the three decisions that make an admin command safe or unsafe**, and
they belong to the deployment. A package that made them for you would be making
them the same way for every app.

### Why this and not a connection

Because of *when*. The tree is built while the app is assembling its commands —
before a flag has been parsed and before the configuration file has been read —
and the address to dial is in that file. An app handing over a connection would
have to open one before it knew where to.

`xli` reads configuration in a handler on the root, so by the time a leaf runs
the answer is there. `Connect` runs then:

```go
// remote is this deployment's data plane, over the wire.
type remote struct{ c *cmd.Config }

func (r remote) Connect(context.Context) (pdcmd.Conn, func(), error) {
	// r.c is filled in by now: `cfg.Load` ran on the root.
	conn, err := r.c.Client.Dial()
	if err != nil {
		return nil, nil, err
	}

	return conn, func() { conn.Close() }, nil
}
```

`Client` is a [`config.ClientConfig`](#the-address-and-the-credential), and
`pd new` writes this connector and mounts the tree on it, in `cli/client.go`.

It is an interface rather than a function type because what goes in it is not a
callback: it is which address, which credential, and whether the server is in
this process at all. Those want a name and a comment saying why, carried to the
place they are read. payday ships no `ConnectorFunc` for the same reason.

Two more things follow from it, and neither is available to a stored
connection:

- **`--help` opens nothing.** The connector is asked only when a command is
  actually running. Printing usage or completing a word must not be able to
  hang on a server that is not there.
- **Nor does a wrong flag.** On a command the tree builds, and one `Unary`
  builds, a `-o` that names no format, a template that does not parse, a
  `--tz` that names no zone and an `--in` that names no input format are
  refused as a wrong flag is (an `xli.UsageError`) before the connector is
  asked for anything: a typo does not open a database or ask who is at the
  terminal.
- **Something closes it.** The second answer is called when the command is
  done. A connection stored in a tree belongs to whoever built the tree, and
  nothing says when they are finished with it.

### The address and the credential

`config.ClientConfig` is a block for a person's terminal:

```yaml
client:
  addr: https://widget.example.com
  auth:
    credential: ${file:/home/me/.config/widget/token}
```

| `addr` | |
| --- | --- |
| `https://host[:port]` | TLS; port 443 when it names none |
| `http://host[:port]` | plaintext, to this machine; port 80 when it names none |
| `host:port` | TLS, or plaintext where `host` is this machine |
| `:port` | `localhost:port` |

This machine is `localhost` or a loopback address. An empty `addr` is refused:
where a command goes then is yours to say, before you call `Dial`.

- **`insecure: true`** is plaintext to another machine. Nothing that says who is
  calling goes with it: `client.auth`, and a call whose metadata has an
  `authorization` or a `cookie`, are refused before anything is sent.
- **`tls`** is a `config.DialConfig`: `ca`, `cert`, `key` and `server_name`. It
  needs no `enabled`, but to use TLS with this machine.
- **`auth`** is a `credential` and its `scheme`: `bearer`, which is what an
  unwritten one is, or `plain`, for a server that reads `auth.Plain`. A person's
  own token goes in a file or the environment (`${file:}`, `${env:}`), and
  `<app> config` does not print it.

What a login keeps is an option of `Dial`'s, in place of `client.auth`:

```go
conn, err := r.c.Client.Dial(grpc.WithPerRPCCredentials(login.Credentials()))
```

`login` is a [`pdcmd.Login`](#10-signing-in), which the app's sign-in commands are
written over.

An [`authoidc.Terminal`](signing-in.md#signing-a-terminal-in-through-the-issuer)
sends its token over transport security only, and gRPC takes plaintext for none
wherever it goes. A connection `Dial` makes to this machine carries it all the
same, once it is seen to end at a loopback address, so `http://localhost:50051`
is all a checkout writes. A connection made with `grpc.NewClient` and
`insecure.NewCredentials()` does not.

A credential may also ride on the context the root is run with, which every call
starts from:

```go
return root.Run(as.Provide(ctx), os.Args[1:])
```

### A server in this process

`grpcx.Pipe` serves a `*grpc.Server` in the process and answers a connection to
it, for a command that works with no server running:

```go
func (l local) Connect(ctx context.Context) (pdcmd.Conn, func(), error) {
	s, err := cmd.Build(ctx, *l.c)
	if err != nil {
		return nil, nil, err
	}

	g := grpc.NewServer(grpcx.Otel(ctx), grpc.WaitForHandlers(true))
	app.RegisterServer(g, s.Ungated)

	conn, done, err := grpcx.Pipe(g)
	if err != nil {
		s.Close()
		return nil, nil, err
	}

	// The database after the server that reads it.
	return conn, func() { done(); s.Close() }, nil
}
```

**The server is the one you hand over**, with what you put on it. This one has no
wall, and whoever runs the command is in every tenant; a walled one behind
`auth.PlainInProcess` is the other choice. When a command uses this one rather
than the one over the wire is yours too, and is worth saying on stderr. For what
an access record has to say of it, see [a command at a
shell](server.md#a-command-at-a-shell).

### When you already have one

A test, or an app embedded in this one, has the connection before there is a
tree and keeps it for the life of the process. `pdcmd.Static` is the connector
for that, and it closes nothing:

```go
t, err := pdcmd.New(pdcmd.Static(conn))
```

### A command of your own reaches the same one

Chain `t.WithConn()` in front of it and read `pdcmd.MustConn(ctx)`. Opening its
own would be a second socket, a second credential to get right, and — for a
connector that hands out an in-process server — a second server, which is a
different database.

```go
t.Add("robot/resend", &xli.Command{
	Name: "resend",
	Handler: xli.Chain(t.WithConn(), xli.OnRun(func(ctx context.Context, cmd *xli.Command, next xli.Next) error {
		c := app.NewRobotServiceClient(pdcmd.MustConn(ctx))
		...
	})),
})
```

It is idempotent, so chaining it costs nothing where a parent already has it.

One app can have several trees, and this is why. A deployment that answers
operators on one port and machines on another has two policies in front of one
app, and a tree per connection is a command tree per policy. An in-process
server over `bufconn` hands back a `*grpc.ClientConn` like any other, so an
embedded deployment needs no different code.

**The wall is untouched.** A command is a caller like any other: without a
credential the same call comes back `Unauthenticated`, from the server.

---

## 2. What you get, and what you do not

Six verbs, and only where the schema declared them and did not
[close them to callers](schema.md#closed--when-a-write-is-your-operations-and-no-callers):

| | |
| --- | --- |
| `get <REF>` | one row |
| `list` | a page, with `--size` and `--next`; `--reverse` reads the order the other way round, and `--order NAME` in another order the schema declared. `ls` runs it too |
| `watch [REF]` | the same rows, kept current — see [below](#watch-and-what-an-ending-means) |
| `add [NAME]` | a new row |
| `patch <REF>` | change one |
| `erase <REF>` | remove one |

Each is the RPC it calls, in the case a command is typed in: `list` for `List`,
with `ls` its alias, the shorthand a shell is used to.

`list` exists only for an entity that declared `list:`, and `watch` only for
one that declared `watch:`. In payday's own test app, seven of the eleven
entities in the `app` package have no list, so `robot list` is built and
`cell list` is not; `Tenant` has a list and no watch, so `tenant watch` is not
there either — and nobody decided any of that twice. The commands are read
from the descriptors your `.pb.go` files register at init, so a verb exists
exactly when the method does.

**Paging is a cursor and not a page number.** A `list` with more to give answers
with a `next`, printed under the rows by the default format, and `--next` hands
it back: the page carries on from the last row of the one before. `-o table`,
`wide` and `name` print the rows alone and say on stderr that there are more,
with the cursor, so `robot list -o name | xargs …` acts on one page and says
when that was not all of them. A request
with no cursor field for the flag to write — a hand-written service that is a
`List` in name only — is refused rather than sent, because a `--next` that fell
out silently would answer the first page again, which reads as a one-page list
and not as a mistake.

One is deliberately absent:

- **`apply`** is one of payday's two general writes and is
  [closed at the transport](server.md#why-patch-and-apply-are-closed-at-the-transport)
  unless an app opts in. A command for it would fail on every app that took the
  default, and an app that did opt in means something particular by it.

It can be mounted anyway — see [§5](#5-an-rpc-of-your-own).

### `watch`, and what an ending means

`watch` is `list` kept current, and it is the only command here that does not
end on its own:

```sh
$ app robot watch @acme/arm-01
$ app robot watch -o table '{"filters":[{"ref":{"slug":{"alias":"arm-01","tenant":{"alias":"acme"}}}}]}'
```

**Every filter has to name a row.** A watch runs its filters again for every
write that touches the entity, for as long as the stream is open, so one with no
filters is the whole table forever — the one shape with no cap at all, and the
one the server refuses. That is why the reference is an argument: naming a row
on the line is the shortest request there is.

The first message is what is already there. After that, one message per write,
and a row that is **gone** arrives with its identifier and nothing else. Erased
and moved out of the filters this stream named are one thing to a watch, which
is [the schema's rule](schema.md#6-watch--the-page-kept-current) rather than
this command's.

```
$ app robot watch -o table @acme/arm-01
ACTION                        ALIAS    AGE   ID
-                             arm-01   3d    019ff7c9-8a1e-8c3d-9f07-2b6c1f0a4d51
/app.RobotService/Patch       arm-02   3d    019ff7c9-8a1e-8c3d-9f07-2b6c1f0a4d51
/app.RobotService/Erase       -        -     019ff7c9-8a1e-8c3d-9f07-2b6c1f0a4d51
```

The identifier is a column here rather than an `-o wide` one, for the row that
is gone: every other column is read through a value that is not there. The
header is printed once for the whole stream rather than between every event.

**It fails when the stream ends.** A watch has no backlog — a notification
reaches whoever is listening and is then forgotten — so a stream that stopped
and a stream where nothing is happening look exactly alike on the screen. A
command that returned quietly would leave you reading an empty one and believing
it, so this exits non-zero instead.

`--retry` is the other answer. It reconnects and **takes the snapshot again**,
which is the only thing that says what was missed; a reconnect that resumed
without it would leave you holding a row that is wrong until the next write
happens to correct it. Neither half is the default by accident: exiting is what
a script needs, and reconnecting is what somebody watching one wants.

```sh
$ app robot watch --retry @acme/arm-01     # reconnection notices go to stderr
```

`--retry` is about the connection going, and about the credential ending. The
server ends a stream when the credential it was opened with does, which for [a
sign-in through an issuer](#10-signing-in) is usually within the hour, and
`--retry` opens it again with the one there is then. An issuer that cannot be asked
for that one just then is waited for as a server that is down is. Where
there is no other, as with a token in a variable that has ended, the server refuses
it as it opens, and the command ends on the second time.

A request the server refused for anything else — a filter naming a row that is not
there, a credential that may not read it — fails the same way it would without the
flag, because asking again with the same words is a command that never stops and
never works.

#### Reopening a stream

For a command that follows a log or a job, use the same `pdcmd.Reopening`
as `watch --retry`. Keep one per stream across attempts. Here `follow`
opens the stream once, obtains the current credential, and returns the
number of messages received on that attempt and the error that ended it.

```go
var retry pdcmd.Reopening
for {
    began := time.Now()
    n, err := follow(ctx)
    if ctx.Err() != nil {
        return ctx.Err()
    }
    delay, again := retry.After(pdcmd.Opening{
        Err: err, Received: n, Lasted: time.Since(began),
    })
    if !again {
        return err
    }
    select {
    case <-ctx.Done():
        return ctx.Err()
    case <-time.After(delay):
    }
}
```

It opens the stream again after a gap, and any other error ends it. A gap is:

- no error, or `io.EOF`, wrapped or not;
- a gRPC status or a Connect v2 error, passed as it came. The code and the
  payday reason are read from it, and a refusal that the same request would
  meet again ends the stream;
- `context.DeadlineExceeded`;
- any error you give a `Code` or a `Reason`. Another transport's error is read
  only through these: supply the equivalent gRPC code and payday reason.

So an error of the command's own, such as a message that could not be written
to a full disk, can be returned from `follow` as it is. `context.Canceled` ends
the stream too. The code `Canceled` alone does not, because a proxy that cuts
the stream or a reset connection is reported with it. gRPC reports a context
you cancelled the same way, so if `follow` cancels a context of its own, check
that before calling `After`.

In a Connect app, return the error of obtaining a credential through
`authoidc.CredentialsError`. It makes an issuer that is away `Unavailable`,
which is waited for, and a missing sign-in `Unauthenticated`, which ends. Your
app's gRPC credentials do this already when they are `pdcmd.Login`'s or
`authoidc.Terminal`'s.

When the server says how long to wait, as it does with `RATE_LIMITED`, the
delay is at least that long, even past eight seconds. It never turns a refusal
into a retry. It is read from a gRPC or Connect error only: `Opening` has no
field for it, so another transport's stream waits the policy's own delay.
`TOO_LARGE` ends the stream, since waiting does not make the message smaller.
A reason this version does not know is ignored when there is a code beside it,
and ends the stream when it was given alone.

After a message or five seconds, either credential reason reopens the
stream after 250 ms. An earlier expiry with no message gets one retry.
Repeated early changes back off from 250 ms up to eight seconds.

Your command decides which cursor to resume from and which repeated
messages to skip. Handle a completed job before calling `After`, which
treats a clean end as a gap in an ongoing subscription.

### `search`

One more command, beside the entities rather than under one: `search`, built
when an entity of the app declares what a search finds it by
(`(payday.entity).search`; [the search guide](search.md)). It calls
`payday.ResourceService/Search`, which reads every type that declares one.

```sh
$ app search arm
$ app search -t robot -f alias --match prefix -n 5 arm
$ app search -t app.Robot -t shared.Thing 019ff7c9
```

| | |
| --- | --- |
| `QUERY` | what to find |
| `-t`, `--type` | a type to search, again for another: by its command's word (`robot`) or its message's full name (`app.Robot`, `shared.Thing`); every type that declares a search when none. A word no entity of the tree answers to is refused before anything is sent |
| `-f`, `--field` | a field to match, again for another; every declared field when none |
| `--label-key` | of a `map<string, string>` such as `labels`, a key whose value is matched |
| `--match` | `exact`, `prefix` or `contains`; what the deployment's engine thinks best when not given |
| `-n`, `--limit` | the most rows answered; the server's default when not given |

`-o`, `--tz`, `--in` and the trailing request are what they are everywhere
here. A hit is a row of whichever type it is, so the table is what every row
has: its type, its alias or its name, and its identifier -- which is a column
of its own and not behind `wide`, since two types may have rows of one alias.
`pretty`, the default, is that table; `name` is the identifiers; `json`,
`protojson`, `prototext` and a template write the answer whole, each hit's row
as the `Any` it is.

```
$ app search -n 1 arm
TYPE        NAME     ID
app.Robot   arm-01   019ff7c9-8a1e-8c3d-9f07-2b6c1f0a4d51
search: more rows may match than are shown; narrow the query or raise --limit
search: app.Machine was not searched to the end: it has no List, and this search could read it only by its List
```

**It says when the answer is not the whole of it**, on stderr and whatever
`-o` is: `more`, that a row past the last one shown may have matched -- with
no engine one did, and with one the search may have stopped reading candidates
short ([the search guide](search.md#what-more-tells)) -- and each type the
search did not read to the end, with why. On stderr so that a `-o json` piped
somewhere is the answer and nothing else, which holds both anyway. A server
that serves no search -- the app declares none, or hands `pd.Search` to
nothing -- answers `Unimplemented`, and the command says that in words.

An entity of the app's own called `search` keeps the word, and the command is
not built; `t.Unary("payday.ResourceService.Search")` mounts the call under
another.

---

### Naming a row

Anywhere a command takes a `REF`:

```sh
$ app holder get 019ff7c9-8a1e-8c3d-9f02-2b6c1f0a4d51
$ app holder get @acme/alice
$ app holder get @acme/alice#holder
$ app tenant get @acme
```

The tenant travels with the alias because an alias is unique inside one and
names somebody else in every other. An entity that is not inside a tenant — a
Tenant itself — takes `@alias` alone.

The name is a [slug](../../slug), read by the same code that reads one out of
a header or a certificate, so it behaves the same way everywhere: the parts
fold the way the database folded them on the way in — `@ACME / Alice` names
what `@acme/alice` names — and the optional `#kind` is an assertion, checked
rather than obeyed. Both written forms carry one — a slug in its `#`, an
identifier in its ninth byte — and the command is where the check runs,
because the server cannot: it narrows to rows of its own entity, finds
nothing, and answers a NotFound that is true and says nothing about the
mistake. `holder get @acme/arm-01#robot` is refused with both kinds in the
message, and so is `holder get` of a robot's identifier.

A unique key can be explicit too. For a generated `PartRef` with a `number`
key, these select the same row:

```sh
$ app part get number=MOTOR-0042
$ app part patch number=MOTOR-0042 '{"name":"Spindle motor"}'
```

The key is a member of the generated reference's `key` oneof. A single-field
index accepts its scalar value; a composite index accepts JSON:

```sh
$ app part get 'slot={"tenant":"@acme","number":"MOTOR-0042"}'
```

Use the index name from the generated `PartRef`, which may differ from its
column name. Misspelled keys are errors. There is no implicit default key for
a bare word. A `key=value` selects an existing row; creation fields belong in
an `add` request's JSON.

`add` takes the same syntax for the name the new row is to have:

```sh
$ app holder add @acme/bob
```

---

## 3. The request is an argument

A flag per field would be a second copy of your schema, and the copy is what
goes stale the day somebody adds a field. So the typed arguments cover what is
written constantly — which row, what it is called — and everything else the
request can hold is protojson, merged over them:

```sh
$ app robot add @acme/arm-01 '{"cell":{"id":"01a0010f-fd1e-8f1b-a60a-44424d2ababd"}}'
$ app robot patch @acme/arm-01 '{"alias":"arm-02"}'
$ app holder add - < holder.json
```

The JSON wins where the two overlap, which is what makes it a complete escape
hatch: any field a command sets can be overridden without the command growing a
flag to unset it.

The cell is named by identifier because that is the only way a `CellRef` can
name one: what a reference may say is what the schema made unique, and `Cell`
declares no unique index over its alias — see
[`alias`](schema.md#4-alias--the-name-a-person-writes).

### References can be written directly

A field whose type is a generated `XxxRef` accepts the same spelling as `REF`:

```sh
$ app holder add '{"tenant":"@acme","alias":"bob"}'
$ app part list '{"filters":[{"ref":"number=MOTOR-0042"}]}'
```

The rule also applies in repeated fields and map values. A one-field unique
index can be written as `{"ref":{"number":"MOTOR-0042"}}`; its expanded
protobuf form is `{"ref":{"number":{"number":"MOTOR-0042"}}}`. Composite
indices keep their object shape. Ordinary messages and free-form `Struct`
values keep their own JSON contract. `--in protojson` disables these shortcuts.

### A file where a `payday.Asset` is expected

```sh
$ app robot patch @acme/arm-01 '{"manual": "@./manual.pdf"}'
```

A string beginning with `@` where the schema has a `payday.Asset` is that file
(payday#415): its `name` is the file's base name and its `media_type` what the
extension says -- nothing, for an extension the table does not know. A file
that cannot be read is refused before anything is uploaded or called, whatever
else the request names.

How it reaches the server is the app's to say, as the connection is.
`pdcmd.Options.Files` is asked for a file client -- an `assetclient.Client` on
the server's **HTTP** address, with the commands' credential -- when a command
has a file to send. With one, the file is uploaded first and written as the
`ref` the upload answered. With none, or none handed over, its bytes go inside
the call as `embedded`, which a server takes only of a small file (64 KiB
unless `assets.max_embedded_size` says otherwise); a larger one is refused by
the server at `manual.embedded`, and the command says the server's HTTP address
is what it is missing. `pdcmd.StaticFiles(c)` is the one for a client already
made. [Files](files.md#12-from-the-command-line) has an app's wiring of it.

The client asks the server first, with the file's digest and size: a file the
tenant's namespace holds already is not sent again, and on a store that signs
URLs -- S3 -- the bytes go straight to the bucket.

An upload goes to the namespace of the caller's own tenant, and a row takes
only a file uploaded for its own tenant. A caller who writes a row of another
tenant, or who is of no tenant, says which tenant with `--files-for`, the
tenant's identifier, on `add`, `patch` and an app's methods. The server admits
that only where its [file rule](files.md#which-tenants-files-a-caller-reaches)
does -- `asset.InScope`, for a caller who may read that tenant's rows -- and by
default takes files for the caller's own tenant alone:

```sh
$ app robot add --files-for 01a0011c-5078-8018-ad01-940b1f868ded @other/arm-01 '{"manual": "@./manual.pdf"}'
```

Without it the write is refused at `manual.ref.digest`, and the command says
`--files-for`. An identifier and not `@alias`: the Go client names a tenant by
its identifier (`assetclient.Tenant`). One of something other than a tenant is
refused as a wrong flag is, before anything is uploaded.

`--in protojson` reads no `@path`, as it reads no reference.

### Identifiers can be written as uuids

```sh
$ app holder add '{"tenant":{"id":"01a0011c-5078-8018-ad01-940b1f868ded"}}'
```

A field declared `(orm.field).type = TYPE_UUID` accepts this spelling regardless
of its name: `subject` and `account` work as well as `subject_id`. Generated
Add/Patch requests, reference keys and List/Watch filters retain that type.
After updating payday, run `pd gen` to update these descriptors. Storage options
such as `unique`, `nullable` and `default` stay on the entity. An explicitly
`TYPE_BYTES` field remains base64 even if its name ends in `_id`.

protojson reads `bytes` as base64, so without this the app would print an
identifier one way and refuse to be told it that way. Only an exact uuid is
converted — base64 of sixteen bytes is 24 characters ending in `==` and never
parses as one — so nothing you meant as base64 is reinterpreted.

`--in protojson` asks for the stricter contract instead. It is worth knowing what
that gets you: protojson accepts URL-safe base64, `-` is in that alphabet, and a
uuid string decodes to 27 bytes of nothing. The refusal then comes from the
server, about a value nobody wrote:

```
id: invalid UUID (got 27 bytes)
```

---

## 4. Output

`-o` on any command:

| | |
| --- | --- |
| `pretty` | the default. Identifiers as uuids, timestamps as times, a nested entity on one line |
| `json` | protojson with the identifiers as uuids |
| `protojson` | exactly protojson, but for an empty list (below) |
| `prototext` | exactly prototext, but for an empty list (below) |
| `name` | the identifier of each row, one per line |
| `table` | columns |
| `wide` | the same table, with the identifiers |
| `template=...` | `text/template` over the JSON |

`pretty` prints a `bytes` field as an identifier where it is one -- its
`(orm.field)` says `type: TYPE_UUID`, as every entity's key and edge does, or
a field of a message that is no entity is called `id` or `<something>_id` --
and as `(n bytes)` where it is not. An element of a list or a value of a map
is printed the same, and is an identifier only where the field says so: a
plural such as `sites` is no name the rule reads, so an answer carrying a list
of identifiers says it on the field:

```proto
repeated bytes sites = 1 [(orm.field) = {type: TYPE_UUID}];
```

A field declared `(payday.field) = {secret: true}` is never printed element by
element: a list of them is how many there are, `(2 values)`.

A name that is none of these, or a template that does not parse, is refused
before the command asks for a connection, as a wrong flag is (an
`xli.UsageError`): nothing is opened or sent, by a command that writes as much
as by one that reads.

```
$ app holder get @acme/bob            $ app holder list -o table
id           01a00104-e385-8595-…     ALIAS   NAME        AGE
tenant       01a00104-e380-8aa9-…     admin   -           3d
alias        bob                      bob     Bob Vance   2h
name         Bob Vance
date_updated 2026-08-14T16:04:52Z
date_created 2026-08-14T16:04:52Z
```

**An empty list is a list.** `json` and `protojson` print `{"items": []}` for a
list with nothing in it, the key a list with rows has, `prototext` prints
`items: []`, and a template reads the `items` `json` writes. The encoders
write an empty repeated field as nothing, which made an empty list `{}`; both
libraries read the key back. `table` and `wide` print `(none)`, and `pretty`
and `name` print nothing.

**There are two JSONs on purpose.** `-o protojson` is base64 for every
identifier, because that is what protojson is and a script that feeds it back
somewhere depends on it. `-o json` is the same document with the uuids written
out, which is what a person or a `jq` needs. Changing the first would have been
the easy answer and would have broken the round trip.

`pretty` is the default rather than `prototext` for a reason worth stating: every
payday identifier is a `bytes` field, and prototext prints bytes as an escaped
string. The exact format was also the one nobody could use.

**An entity's own `items` are its own.** What makes an answer a list is that it is
a list response and not the word: an entity with a repeated field called `items`
is one row, in every format, and its items are a field of it.

`Struct`, `Value`, `ListValue`, `Any`, and wrapper messages retain their protobuf
JSON representation in both `json` and `pretty`, including when nested in lists
or maps. An `Any` payload keeps its canonical protojson representation, including
base64 identifiers inside the packed message. Singular timestamps and durations
keep their existing human-readable form in `pretty`.

### Choosing table columns

Declare the columns with the entity, then run `pd gen`:

```proto
option (payday.entity) = {
  domain: 19
  columns: [
    {field: "model"},
    {field: "hours"},
    {field: "running"},
    {field: "spec.axes", title: "AXES"},
    {field: "id", wide: true}
  ]
};
```

This is the test app's `Machine`. Its normal table shows MODEL, HOURS, RUNNING
and AXES; `-o wide` adds ID. These columns replace the defaults. Titles default
to the uppercase field path. Paths can cross singular messages and must end in
a scalar, timestamp, duration or scalar wrapper. Generation rejects missing
paths, collections, secrets and a declaration with only wide columns. A missing
optional value prints `-`; present zero and false values remain visible.

Table padding measures terminal cells, including Hangul, other wide text,
combining marks and joined emoji. The gap between columns stays three cells.

Human-readable timestamps use UTC unless you select a zone:

```sh
app robot get --tz Asia/Seoul @acme/zone
APP_TZ=Asia/Seoul app robot list -o table
app robot get --tz UTC @acme/zone
```

`--tz` takes precedence over `<APP>_TZ`, then UTC. `<APP>` is the root command
name in uppercase with punctuation replaced by underscores, so `my-app` reads
`MY_APP_TZ`, and a generated command's help names it as it names any other
variable a flag reads: `[$MY_APP_TZ]`. The process `TZ` is not an implicit
default. For example,
`2026-10-31T23:30:00Z` displays as `2026-11-01T08:30:00+09:00` in Seoul.
Named zones also apply their daylight-saving rules for the instant shown.
Put flags before positional arguments, as with `-o`.

This setting applies to pretty, table and wide timestamps. Relative age
columns still show elapsed time. JSON, protojson, prototext and templates keep
their existing serialization. A bad zone is rejected as a wrong flag is, before
the command calls the server, including commands that write.

An application's own command can add `pdcmd.TimeZoneFlag()` and call
`pdcmd.Location(cmd)` before doing work. Its help names no variable, since a
flag is made before it knows which root its command is under. Use the resulting
`*time.Location` in its renderer, or pass it to a built-in printer:

```go
loc, err := pdcmd.Location(cmd)
if err != nil {
    return err
}
printer, err := pdcmd.PrinterNamed("pretty", pdcmd.PrintOptions{Location: loc})
```

`pdcmd.Table(wide, pdcmd.PrintOptions{Location: loc})` accepts the same option.
Without an option, standalone printers retain UTC.

A custom RPC response without entity metadata prints its scalar fields as
columns. If it holds exactly one repeated message field, those messages become
the rows. If it holds multiple such fields, no list is guessed: its own scalar
fields are shown. An empty list prints `(none)`.

Templates use the same values as `-o json`, including UUID identifiers:

```sh
$ app holder get -o 'template={{.id}} {{.name}}' @acme/bob
```

A custom command can reuse a built-in printer by name:

```go
printer, err := pdcmd.PrinterNamed("table")
if err != nil { return err }
return printer.Print(w, response)
```

### Adding a format

An app's own format is not a lesser kind of format — it is the same one-method
interface the built-in ones implement:

```go
t, err := pdcmd.New(to, pdcmd.Options{
	Printers: map[string]pdcmd.Printer{
		"csv": pdcmd.PrinterFunc(func(w io.Writer, m proto.Message) error {
			for _, row := range pdcmd.Rows(m) {
				// ...
			}
			return nil
		}),
	},
})
```

`pdcmd.Rows` is what makes a printer work for both a `get` and a `list`: a `Get`
answers with the entity and a `List` with the response that holds them, and this
hands back rows either way. An entity is one row, whatever it holds.

A name here is listed in `-o`'s help, and `Options.Default` may be one. It may
also be `pretty`, `table` or `wide`, which are for a person to read and so an
app's to say differently. `json`, `protojson`, `prototext` and `name` are not:
`-o json` means the same in every app, so `pdcmd.New` refuses `Printers` that
hold one of the four. It refuses an `Options.Default` that names no format too.

### Rendering one message your own way

`Options.Renderers` is a format for a single message type, used **only when the
person did not ask for a format**:

```go
pdcmd.Options{
	Renderers: map[protoreflect.FullName]pdcmd.Printer{
		"app.Robot": myRobotPrinter,
	},
}
```

Only then, and that line is worth keeping: `-o json` means JSON, and a renderer
that changed what `-o json` produced would make a script's output depend on which
app it ran against. kubectl draws the same line — its typed print handlers shape
the human-readable table and never the serialisations.

---

## 5. An RPC of your own

The six verbs are the general ones: what an entity can be asked for without
knowing what it is. An operation that *means* something is not one of them:
payday closes the general writes on purpose, so "put this robot in another
cell" is an RPC you
[declare in an overlay](schema.md#an-rpc-of-your-own) and implement in
[a layer](server.md#3-writing-a-layer).

This is payday's own test app, and it is a real one:

```proto
// proto/ext/app/robot_svc.ext.proto
service RobotService {
  rpc Move(RobotMoveRequest) returns (Robot);
}

message RobotMoveRequest {
  RobotRef ref = 1;
  CellRef  to  = 2;
}
```

`Robot.cell` is field 3 — the set a row is in, payday's second narrowing. A
`Patch` could write it, which is exactly why the general writes are closed: a
rule attached to one field is a rule a general write walks past.

Nothing can generate a command for it, because nothing knows what it means. What
*can* be shared is everything around it — the reference argument, the trailing
protojson, `-o`, `--in`, the call, the printing — and that is `Unary`:

```go
c, err := t.Unary("app.RobotService.Move")
if err != nil {
	return err
}

if err := t.Add("robot/move", c); err != nil {
	return err
}
```

```sh
$ app robot move @acme/arm-07 '{"to":{"id":"01a0010f-fd1e-8f1b-a60a-44424d2ababd"}}'
```

The verb is the RPC's name, as the six are: `Unary` calls the command what the
method is called in the case a command is typed in — `Move` is `move`,
`AddMany` is `add-many` — and `Add` calls it by its path, so the path is where
a method of yours is named in kebab-case too.

**It does not care where the method came from.** A method you declared in an
overlay and a method `pd gen` wrote land in the same `ServiceDescriptor` — the
overlay is merged before generation — so there is no second path for a
hand-written RPC. It is the same property that lets the tree know `Robot` has a
`List` and `Cell` does not.

Two things it works out for itself:

- **Whether to take a `REF`.** A request with a `ref` field takes one; a request
  without takes only the trailing JSON. That is not a convention this package
  invented — it is the shape `pd gen` writes, and the shape
  `RobotMoveRequest` follows, because an RPC about a row names it the way
  every other RPC names one. What kind of thing the reference names comes from
  the field's own type — the `ref` of `RobotMoveRequest` is a `RobotRef` — so
  `robot move @acme/arm-07#holder` is refused the way it is on every verb that
  takes one: five of the six, since `list` takes none.
- **Whether it can be a command at all.** A stream is refused **while you are
  wiring it**, not when somebody runs it — and so is a name that is not there
  at all:

  ```
  pdcmd: app.RobotService.Watch: is a stream, and this builds one call; a
  stream needs a command that says what its ending means, as `watch` does of
  an entity's

  pdcmd: app.RobotService.Nope: app.RobotService has no such method
  ```

A custom RPC may accept no reference, for example when it resolves the caller's
current job. Opt in to omission explicitly; protobuf field presence does not
say whether the handler requires a reference:

```go
c, err := t.Unary("app.JobService.Current", pdcmd.OptionalArg())
// app job current
// app job current @acme/job-42
// app job current '{"otherField":"value"}'
```

For an RPC that looks up a part by its number, choose that request field as the
positional argument:

```go
c, err := t.Unary("app.PartService.Resolve", pdcmd.Arg("number"))
// app part resolve MOTOR-0042
```

`Arg` accepts a singular field, using its protobuf scalar type. Strings retain
leading zeros. A message field takes JSON or, for a generated reference, the
reference syntax above. Combine `Arg` with `OptionalArg()` when the handler
allows omission. The trailing JSON still overrides the positional value.

This is also how the absent verb is mounted, if your app wants it:

```go
c, _ := t.Unary("app.RobotService.Apply")
t.Add("robot/apply", c)
```

---

## 6. Changing the tree

What goes in is an `*xli.Command` and so is everything that came out, so a
hand-written command is not a lesser kind of command here:

```go
t.Command("robot/list")          // one of it, to mount elsewhere or to wrap
t.Replace("holder/erase", mine)  // this deployment means something else by it
t.Add("robot/transfer", mine)    // yours, beside the rest
t.Drop("audit")                  // the whole group, verbs included
t.Alias("tenant", "ws")          // another word that runs it
t.Hide("fact")                   // there, and not in the help
t.After("robot/add", note)       // kept, and one more thing said after its call
```

A path reads the way the command line does, by name or by alias at each step:
`robot/ls` is the `list` that `app robot ls` runs.

`Replace` refuses a path that is not there rather than adding it, because a typo
would otherwise be a command that silently never runs — and a typo and a
deliberate addition look identical at the call site. What it puts there takes
the place as it was: its name, its aliases, and whether it is hidden.

That everything is one type is deliberate, and it is the lesson of
`kubectl describe`: its typed describers are in-tree, a custom resource falls
back to a generic one whose output is noticeably worse, and so the fallback
exists and nobody wants it. `kubectl get` avoided it by letting the resource
declare its own columns.

### A line after the call

Sometimes what your app means by a verb is the verb, and a line after it: once a
role is written, a note that it hands over more than its name reads as. That is
not a reason to replace the command — the replacement would be the same command
written again, with one line more. `After` is the line:

```go
err := t.After("role/add", func(ctx context.Context, c pdcmd.Call) {
	if wide(c.Answered.(*app.Role)) {
		fmt.Fprintln(os.Stderr, "note: this role hands over more than it reads as")
	}
})
```

The function is called once the command has made its call, the call succeeded,
and its answer was printed. It is handed the connection the call was made on,
still open, and the command's context, so a second question it asks is asked of
the same server as the same caller; the method, as `/app.RoleService/Add`; and
the request as it was sent and what came back. It reads those two and does not
change them.

It returns nothing, on purpose. The call was made, and a note that could not be
written is not the write failing: a write that was made and then reported as
failed is one somebody makes twice. So the command exits as it would have. The
note goes to stderr, where it does not join an answer somebody is piping into
something else.

It is not called when nothing was sent — a flag that is none, an `-o` that is
no format, a `--help` — nor when the server refused the call.

The path reads as every other does, by name or by alias, and `Alias` and `Hide`
keep what was said of it. It is for a command that makes one call and is the
tree's: a verb it built, or one `Unary` made, wherever you added it. Refused,
naming the path, where it is said:

- **A path that is none**: `pdcmd: robot/addd: nothing to run after`.
- **A stream**, `watch`, which has no one answer to be after.
- **A group**.
- **A command of your own**, put there with `Add` or `Replace`: it is yours,
  and says what it likes after its own call.
- **A second `After` on one command.** One function, and when two things are
  to be done it does both.

Like `Alias`, it is said before `Mount`. And a command it was said of is not
replaced: `Replace` refuses it, since the function would go with the command and
never be called.

---

## 7. Where it goes, and the words it answers to

### Mount it where you want it

`t.Mount(at)` appends the tree to any command: your root, for `app robot list`,
or a command of your own — `app api robot list` under one called `api`.
Nothing in the tree names what it is under. The usage line and the name in the
help are xli's, read off the path a command was run by, and no brief spells a
parent.

```go
root := &xli.Command{Name: "app", Commands: xli.Commands{version, config, serve}}
if err := t.Mount(root); err != nil {
	return err
}
```

**Mount last.** At the root an entity sits beside `version`, `config` and
whatever you wrote yourself, and xli runs the first command a word matches and
says nothing about the second — so an entity, or an alias, that is also one of
your commands would be one that silently never runs. `Mount` refuses that,
naming both, before it moves anything:

```
pdcmd: mount on app: "tenant" already runs tenant there, and is the tree's tenant
```

It can only see what `at` holds when it is called, and the tree cannot be
changed after it: a group added once it is mounted would be in the tree and not
on `at`, so every method that would change it refuses instead.
`root.Commands = append(root.Commands, t.Commands()...)` still works, and checks
nothing.

### Beside commands payday gives functions for

Some of what an operator does is a function of payday's rather than a command
-- a search index's `Reindex`, `Status` and `RemoveIndexes` -- since what it
needs to run is the app's: its database, its configuration, its engine. The app writes the command, mounts it beside the tree, and the tree
refuses a word that is both. The test app's search commands are one such:

```go
Commands: []*xli.Command{version, cfg.NewCmdConfig(l), NewCmdServe(c), NewCmdSearch(c)},
```

each building the server from the deployment's configuration and calling one
function; see [the search guide](search.md#commands).

The commands that sign a person in and out are such, over a `pdcmd.Login` that the
tree's connection carries; see [signing in](#10-signing-in).

`trailcmd.New` is another, `trail`: the archive and the rows checked against the
trail, and what a check found accepted. The app hands over how its trail is
opened; see
[the operator guide](operator.md#6-showing-that-the-archive-is-what-it-was).

### Another word for a command

A command is called what the schema calls it. An alias is another word that
runs it:

```go
t.Alias("tenant", "workspace", "ws")
t.Alias("tenant/configure", "conf", "config")   // after the Add that put it there
```

`ls` for `list` is payday's own, and the help lists them together:

```
Commands:
    get                  get one Robot
    list,ls              list Robot
    watch                watch Robot
```

What is refused, where it is said rather than when somebody types it:

- **A path that is not there**, which would be an alias of nothing:
  `pdcmd: cell/list: nothing to alias`.
- **A word another command at the same level already answers to**, by its
  name or by an alias of its own:
  `pdcmd: robot/get: "ls" already runs robot/list, as an alias`. `Add` and
  `Replace` hold the words they bring in to the same rule, so `t.Add("robot/ls",
  mine)` is refused rather than added where nothing would reach it.
- **A word that cannot be typed as one**: empty, with a space or a `/` in it,
  or beginning with `-`, which is read as a flag.

A word the command already answers to is nothing to add, and not an error.

An alias is for typing, and that is all it is. Completion offers each command
once, by its name; the documentation xli writes (`xli.WriteMarkdown`,
`xli.WriteMan`) names it by its name; and the `#word` of a slug is the schema's
name and nothing else, so `@acme#ws` is no reference. An alias that abbreviates
the name reads back to it — `ls`, `conf` — and one that does not is a second
vocabulary to keep in step, so it is worth being one the app means to have.

**Why in Go, and not in the schema.** The schema is the contract every client
is generated from, and none of the others has a use for `ws`. The entity an app
most wants a word for is as often payday's as its own — `Tenant` is copied in
whole from payday's protos, so an option on it is not the app's to set — and
the check could not be made there anyway: the words that collide are the ones
beside your own `version` and `config`, which `pd gen` never sees. The longer
version is on `Tree.Alias`.

### Kept out of the help

```go
t.Hide("fact")
```

A hidden command is left out of `--help`, `--help-all`, the help an AI agent's
`--help` prints, the shell's completion and the documentation xli writes, and
it runs by name. It is for the rows an app keeps that other commands write — the
facts an operation records, the allocation a reservation makes: real, readable,
and not what a person reading `app --help` came for. Its own help still lists
its verbs, and whether a call is allowed is the server's to say, as it is of
every other.

`Drop` is the other answer, for what a deployment does not serve at all: a
dropped command is gone, and a hidden one is there and not shown.

---

## 8. Two payday apps in one process

An app that embeds another is one binary with two payday apps in it: `dispatch`
serves its own entities in the `fleet` package, and `directory`, the identity
store it embeds, serves its own. `New` refuses there, and names them:

```
pdcmd: 2 payday apps are in this process (directory, fleet), so which one this
connection speaks to has to be said: use NewIn
```

A connection cannot say which of them it speaks to: it is a
`grpc.ClientConnInterface` and knows nothing about schemas. The proto package is
what says — an app may choose its own, which is
[whose names these are](../schema.md#3-whose-names-these-are) — so the app names
it:

```go
mine, err := pdcmd.NewIn(local{c}, "fleet")
// ...
theirs, err := pdcmd.NewIn(embedded{c}, "directory")
```

Which is the right shape anyway: a process with two servers wants two trees.

That two apps *can* share a process, and what they share when they do, is
[two apps in one process](packages.md#3-two-apps-in-one-process).

---

## 9. What a command exits with

`pdcmd.ExitCode(err)` is what `main` exits with, and `pd new` writes it there:

```go
os.Exit(pdcmd.ExitCode(err))
```

| | |
| --- | --- |
| 0 | it did what was asked |
| 1 | it failed, and nothing below says how |
| 2 | what was asked is wrong: the command line, or `InvalidArgument` |
| 3 | a check ran and found something |
| 4 | refused: `PermissionDenied`, `Unauthenticated` |
| 5 | `NotFound` |
| 6 | what is there is in the way: `AlreadyExists`, `FailedPrecondition`, `Aborted` |
| 7 | no answer: `Unavailable`, `DeadlineExceeded` |

A command of yours that has a code to say returns an error with a method
`ExitCode() int`, which wins over the rest wherever it is in the chain. That is
how a check says 3.

---

## 10. Signing in

For a person's CLI using OIDC, use [`authoidc.Terminal`](signing-in.md#signing-a-terminal-in-through-the-issuer)
so ordinary token renewal needs no interaction. If you supply your own
client, follow [the same renewal rules](#11-a-credential-of-your-own).

payday has no `login` command. What there is to ask a person — which way in, a
password, a code — is known to whoever signs them in, so the commands are your
app's to write, or its identity store's to give you. What payday has is what they
are written over: `pdcmd.Login`, which every other command's calls are sent with.
It asks nothing and prints nothing.

```go
login := func() (*pdcmd.Login, error) {
	// c is filled in by now: `cfg.Load` ran on the root.
	file, err := authoidc.DefaultLoginFile("widget")
	if err != nil {
		return nil, err
	}
	token, err := pdcmd.DefaultTokenFile("widget")
	if err != nil {
		return nil, err
	}

	oidc := c.Auth.Oidc // an authoidc.TerminalConfig
	oidc.File = file
	t, err := authoidc.NewTerminal(oidc)
	if err != nil {
		return nil, err
	}

	return &pdcmd.Login{SignIn: t, TokenFile: token, Env: "WIDGET_TOKEN"}, nil
}

// and in the Connector, whose connection every other command is sent on:
l, err := login()
if err != nil {
	return nil, nil, err
}
conn, err := c.Client.Dial(grpc.WithPerRPCCredentials(l.Credentials()))
```

`SignIn` is an interface of two methods, `Token` and `Logout`. An
[`authoidc.Terminal`](signing-in.md#signing-a-terminal-in-through-the-issuer) is
one, for an app whose people sign in through an OIDC issuer, and a client of an
identity store that signs a terminal in some other way is another. What an app does
not have it leaves out: `SignIn`, `TokenFile` and `Env` are each optional.

### What a call is sent with

| | |
| --- | --- |
| `Env` | the variable, for automation: `WIDGET_TOKEN=... widget robot list`. Name yours `<APP>_TOKEN`. One that is blank is not set |
| `TokenFile` | or else the kept token: one made elsewhere, such as an API key for a script |
| `SignIn` | or else the sign-in, renewed when it has to be |

A kept token that others may read fails the call, and so does a variable or a kept
token that is not one token and nothing else (`Bearer` before it, a second line).
None of these is passed over for what is behind it, which may be somebody else's. With none of the
three the error is `authoidc.ErrNotSignedIn`. On a local credential failure,
both unary and streaming calls keep this error. Use
`errors.Is(err, authoidc.ErrNotSignedIn)` to suggest your own login command.
The exit code is 4. A refusal from the server has its own meaning even
when its gRPC code is also `Unauthenticated`.

A stream keeps the credential it was opened with and is ended with it, so a `watch`
that is to outlast an access token is run with
[`--retry`](#watch-and-what-an-ending-means).

### Writing the commands

| A command that | calls |
| --- | --- |
| signs a person in | the sign-in's own way in — for a `Terminal`, `Login`, or [`Begin` and `Finish`](signing-in.md#signing-a-terminal-in-through-the-issuer), which print nothing — and then `Login.UseSignIn`, which drops the kept token and says whether `Env` is still ahead |
| keeps a token made elsewhere | `Login.KeepToken`, which also ends the sign-in |
| signs out | `Login.DropToken` and the `SignIn`'s `Logout`, each though the other failed |
| says how it is signed in | `Login.Source`: `SourceEnv`, `SourceToken`, `SourceSignIn`, or `SourceNone` |

**One sign-in at a time.** A token under a sign-in, or a sign-in under a token, is a
person who believes they are somebody they are not. `KeepToken` sees to its half;
`UseSignIn` after a sign-in is yours.

**The variable is ahead of whatever is kept.** While `Source` says `SourceEnv`,
signing in changes nothing that a call is sent with, so refuse to, and say so after
signing out. `UseSignIn` answers whether it is, for a command that signs in
anyway.

**`SourceSignIn` is not that somebody is signed in.** It is that neither of the
others is there. Ask the sign-in: `Token` answers `ErrNotSignedIn`, and a
`Terminal` has [`State`](signing-in.md#signing-a-terminal-in-through-the-issuer).

**Read a token from standard input, or a prompt that does not echo.** One that is a
flag's value is in the shell's history and in `ps`. `KeepToken` trims it and refuses
what is not one token. `pdcmd.ParseToken` is that check alone, for a command that
asks the server about a token before it keeps it.

**Ask your server who signed in.** An issuer signs in everybody it knows, and your
app may not know all of them. Ask with the credential the person just got and not
with `Login.Credentials`, which may still be somebody else's, and undo the sign-in
when the server refuses it.

**What is kept** is in `<user config dir>/widget/`, each file its owner's alone:
`token`, the kept token; and a `Terminal`'s `login.json` and, while a sign-in is begun
and not yet approved, `login.json.pending`.

---

## 11. A credential of your own

When implementing an **OIDC command line** yourself, including in another
language, keep the login renewable across commands and server restarts.
Use the access token for the API. Leave the page's session cookie in the
browser.

1. Register the CLI for the `refresh_token` grant and request `openid` and
   the issuer's offline scope (`offline_access`, or `offline` on some
   registrations). [Check the registration and API audience](signing-in.md#signing-a-terminal-in-through-the-issuer).
   Check the **first response** for a refresh token. A successful login
   alone proves nothing about renewal. If it is missing, tell the person
   the login will expire. In Go, check `Renews` on the state returned by
   `Terminal.State`.
2. Before expiry, lock the login file across processes, read it again and
   renew only if still necessary. Save the new credentials atomically
   before unlocking. Replace a rotated refresh token. If the **renewal**
   response omits one, keep the existing refresh token.
3. On `invalid_grant`, forget the unusable login and ask the person to sign
   in again. On a temporary failure such as a timeout, a 5xx response or
   `temporarily_unavailable`, keep the login for a retry.
4. On logout, clear the local login and any pending sign-in, and attempt
   to revoke both the refresh token and the access token. Report local
   removal and remote revocation separately if the issuer cannot confirm it.

To check your implementation, restart the app and run two commands as the
access token expires. Both should work after a single refresh, without a
browser prompt.

An `authoidc.Terminal` keeps its login itself, and `Login.KeepToken` a token. An app
that signs a terminal in some other way keeps what it was given with
`pdcmd.WriteSecretFile(path, b)`, and reads it with `pdcmd.ReadSecretFile(path)`: a file that is its owner's alone and
is written whole or not at all, and is refused when others may read it or it is
not a regular file. One that is not there is an `fs.ErrNotExist`. What is in the
file, and which server it is for, is yours. With a `Token` and a `Logout` over it, it
is a [`SignIn`](#10-signing-in).

---

## Where to go next

- [Declaring an entity](schema.md) — including
  [an RPC of your own](schema.md#an-rpc-of-your-own)
- [The server](server.md) — the stack that answers these calls, and the rest of
  the commands on your binary
- [More than one proto package](packages.md) — when a tree has to be told which
  app it is for
- [Permissions and the wall](permissions.md) — what a command may do, which is
  never this package's decision
