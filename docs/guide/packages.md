# More than one proto package

Most apps have one, never think about it, and can stop reading here. Three
situations need a decision, and they are different problems that look alike:

| | What you have | What settles it |
| --- | --- | --- |
| **1** | One app, one package | nothing — this is the default |
| **2** | One app, entities in **two packages** | `option (payday.app)` |
| **3** | **Two apps** in one process | their packages must differ |

The first two are about where payday copies its own entities. The third is
about a registry that panics before `main`.

---

## 1. One package

`pd new` writes `proto/app/thing.proto`, package `app`, and payday reads that
package off your schema. Its own entities — the tenant, the holder, the trail,
the queue — are copied **into** it, so a caller of your app says
`app.TenantService/Get` and never learns the name of the framework you built it
with.

There is nothing to configure and nothing to declare. Skip to
[the schema guide](schema.md).

---

## 2. One app, two packages

An app may keep entities in more than one proto package. Then payday cannot
read which one is "the app's", because there are two, and the answer decides
where its own entities are copied and where `pd entity add` writes.

So the app says:

```proto
edition = "2023";

package acme;

option (payday.app) = {};
```

One file in the package is enough — the option is about the **package**, and for
this question its presence is the whole of the answer. What is written inside it
is what the app opts into, such as [a past](past.md) or [meters](meters.md).
Setting it in two packages is refused: two answers to "where do payday's
entities go" is the thing it exists to prevent.

### Why you would want two

Because a name can outlive the service holding it. Several services may want
one word for the thing they are all about — `fleet.Robot`, read off a
certificate by a service that did not issue it — while everything each service
keeps for itself stays in a package of its own.

Without this the choice was between naming everything after one app and putting
one app's bookkeeping in the shared vocabulary.

```
telemetry    proto/telemetry/     option (payday.app)  ← the app's own
             proto/fleet/         Robot                ← the shared word
```

payday's own test app is the demonstration rather than the description: it holds
entities in `app` and in `shared`, and it is one app, because `app/robot.proto`
declares the option. `shared.Thing` generates, serves and reaches TypeScript
like any other entity.

### A shared package is a shared *schema*, and this is the trap

Putting a message in a package two services both use is a claim that
`fleet.Robot` **means the same thing** in both. Nothing enforces it. Each
service compiles its own copy of the `.proto` and a fully-qualified name is what
tells anyone they agree — so two copies that have drifted publish two different
messages under one name, which is the one thing a fully-qualified name exists to
prevent.

It is worth being concrete, because this has already happened (a real pair of
services; the names here are stand-ins). `dispatch` and `telemetry` both declare
`fleet.Robot`, and they are not the same message:

| | `dispatch` | `telemetry` |
| --- | --- | --- |
| tenancy | behind the wall, by a `tenant` edge | `global: {}` |
| the tenant | field 2, an edge | field 12, `string tenant_ref` — "as last seen in a certificate" |
| what else | `model`, `serial`, `keeper`, `attested` | `channels`, `agent_version`, `date_seen` |

Both are right about their own service. Neither is wrong. What is wrong is the
name: a wire message from one decoded as the other is not a Robot with fields
missing, it is a different row shape at the same numbers.

Two things follow.

- **They must never be linked into one process**, and if they are, the failure
  is the loud one from §3 rather than a silent mis-decode: two files at
  `fleet/robot.proto`, and a panic before `main`.
- **A shared package needs one owner.** One repository holds the `.proto`, the
  rest copy it and nobody edits their copy — the same discipline payday holds
  itself to for its own entities, which is why `pd gen` writes the copies back
  on every run, and why `pd gen --check` lists a copy that was edited as **out
  of date** and fails the build that asked. A package shared by editing two
  copies is a package that agrees until somebody is in a hurry.

If what two services actually have is two different concepts, the fix is two
names. A shared vocabulary is worth having when it is shared; it costs more than
it saves when it is only spelled the same.

### The `go_package` is still one

Two proto packages, **one** Go package. That is not a limitation payday chose:
every entity generates an ent schema, an edge is a relation between two of them,
and ent cannot hold an edge to a schema in another Go package. The wall between
tenants is an edge.

```proto
// proto/app/robot.proto        proto/shared/thing.proto
package app;                   package shared;
option (payday.app) = {};
option go_package = "github.com/acme/thing";   // ← the same in both
```

`pd gen` refuses two, naming both files.

### What a second package does not get you

- **Not a second wall.** Tenancy is per entity, wherever it is declared.
- **Not a second database.** One app is one ent schema and one connection.
- **Not a second `payday/` copy.** The tenant and the holder are copied into the
  declared package only, and an entity in the other package reaches them by an
  ordinary edge: an edge names its target in full — `app.Tenant` from a file in
  `shared` — so crossing the package boundary is nothing the schema has to be
  told about. It is one Go package either way, which is what makes that true.

---

## 3. Two apps in one process

This is the other problem entirely. `dispatch` embeds `directory` — the real
`directory`, built from `directory`'s own `cmd.Build`, answering over a
`bufconn` instead of a socket — so two payday apps are linked into one binary.
(Another real pair, and the names are stand-ins again.)

**It works when their proto packages differ, and it panics before `main` when
they do not.** A protobuf registry is per process and keys files by their path,
so two apps that both kept the default package each register
`app/payday/holder.proto` and the second one to init blows up. Nothing you write
prevents it and no test of either app alone catches it. What registers is the
file and not the instance, so two of the *same* app in one process were never
the problem: one file path is registered once, at init, however many times the
app is built.

```
directory     proto/directory/payday/holder.proto     package directory
dispatch      proto/fleet/payday/holder.proto         package fleet
```

That is the whole rule. It follows from §1 without being an extra thing to
remember: the package name is the path on disk, so distinct packages are
distinct paths.

### What is shared and what is not

| | |
| --- | --- |
| **Identifiers** | already compatible. A tenant is domain 1 in every payday app and a `pdid` is unique without coordination, so a row minted by one is nameable by the other |
| **`payday.` on the wire** | shared by name: `payday.ResourceService`, `payday.TokenService` and `payday.GrantService`, the methods of a file's request, and the field types `payday.Asset` and `payday.EditableImage`. Deliberate — none is a domain concept, there is nothing per app in any, and a generic client finds them by those names. [The whole list](../schema.md#3-whose-names-these-are) |
| **Everything else** | separate. Two schemas, two databases, two walls, two sets of servers |

`directory.Holder` and `fleet.Holder` are two messages with two histories, and
that is correct: one is the identity store's person and the other is this app's.

### Two apps means two of everything above them

A `Conn` reaches one of them, so:

```go
mine, err := pdcmd.NewIn(local{c}, "fleet")
// ...
theirs, err := pdcmd.NewIn(embedded{c}, "directory")
```

`pdcmd.New` guesses only when there is one answer, and refuses naming both when
there is not: a connection cannot say which app it speaks to.
`pdcmd.Packages()` lists every package with entities in it.

**§2 and §3 stack, and the order they are read in is the useful part.** `New`
asks for a package declaring `option (payday.app)` first, and falls back to
counting packages only when no one package declares it:

| in the process | `pdcmd.New` |
| --- | --- |
| one package | that one |
| two packages, one declares | the declared one — this is §2, and it is one app |
| two packages, none declares | refused, naming both — this is `dispatch` today |
| two packages, both declare | refused: two apps, and each said so |

So an app that embeds another and wants `New` to keep working declares its own
package, even though it has only one. That is not a workaround; it is the same
sentence the option always says — *this package is the app's own* — being useful
in a second place.

### A frame is one app's

Both apps read payday's one frame type out of the context, and the frame of the
request a handler is serving is in its `ctx`. Called over the `bufconn`, it
stays behind: a context's values do not cross a connection. Called as Go — the
embedded app's `Walled` or `Ungated`, handed to `dispatch` — it would go along,
and the two share identifiers: the embedded app would recognise the person
signed in to `dispatch` as one of its own people and act as them, with the
tenants `dispatch` worked out for them.

So **a frame says which app it is of, and an app's servers read another app's
frame as no frame.** The app is the proto package, the name `pdcmd.NewIn`
takes, which the generated code says as `pd.App`:

- **The authentication chain records it.** `auth.Interceptor` is told the app
  it serves — `auth.InterceptorUnary(pd.App, h, r, public)` — and every frame
  it makes is of that app (`frame.Frame.App`). A frame another app's chain made
  is nothing this chain vouched for: it is taken off, and the call is served as
  nobody.
- **The stacks read it.** A stack built with `pd.GateBuild()` or
  `pd.AuditBuild()` — the walled one and the ungated one, as `pd new` writes
  them — is entered as its app reads a context (`frame.For`): its own frame as
  it is, another app's as none. Everything beneath reads what that entry
  passes on: the wall, the trail, the relations, and every layer of the app's
  own.
- **Two instances of one app** share its name, and read each other's frames.
- **A frame of no app** — built by hand, by a test or by code of yours, rather
  than by an authentication chain — is read as it is, by any app. It was built
  on purpose by code that holds the servers it is handed to; read as none
  instead, it would be a wider call wherever no wall is installed, since an
  ungated server called by nobody is the deployment's own door. So code of
  yours that builds a frame for its own app does not hand that context to the
  other app's servers: it calls them with `frame.Without(ctx)`, as below.

So a handler of `dispatch` that calls the embedded app's stack with its own
`ctx` calls it as nobody: its walled server refuses that, as it refuses any
call nobody vouched for, and its ungated one is the deployment's own door,
which is what `dispatch`'s own work there is.

**What is not a stack is yours to say.** A service of the embedded app written
by hand, a policy, a resolver — code that reads the frame and is reached
without passing through one of those stacks — reads whatever frame it is
given. Call such a thing without your frame, as the embedded app's stack would
have read it anyway:

```go
// in a handler of dispatch's, serving a person signed in to dispatch
_, err := e.Policy.Check(frame.Without(ctx), req)
```

`frame.Without` takes the frame off, and what else is your call's (below), and
leaves the rest — the deadline, the cancellation, the logger — so the call is
bounded as the request is. Code of an app's own that may be entered with
another app's context reads its frame with `frame.Of(ctx, pd.App)`, which
answers none for another app's; code of its own that writes through its sink
rather than a stack enters with `frame.For(ctx, pd.App)`.

### A call is one app's

The frame is not all a request carries for the app serving it. Its context
holds the access record's call (`access.Call`), which the generated recorder
adds every write of the call to, and the interceptor writes the call's rows
from; the reason the caller gave (`audit.Because`) and what a layer said the
write concerns (`audit.Concerning`), which the trail's recorder writes on its
lines; and what the call wrote, which the watch announces and search indexes
before it answers. Each is found by a key of payday's, the same in both apps.

So **a call's access record is one app's, as its frame is**, and so is the
rest. `auth.Interceptor` says which app serves every call it lets through,
framed or not (`frame.Serving`), and a stack built with `pd.GateBuild()` or
`pd.AuditBuild()` reads a call another app serves with none of it — the same
entry that reads that app's frame as none (`frame.For`). A handler of
`dispatch` that calls the embedded app's stack with its own `ctx`:

- **adds nothing to `dispatch`'s access record.** What `dispatch`'s call
  showed and wrote is on `dispatch`'s record, written as it would be had the
  call not been made. What the embedded app wrote is on its trail, made by
  nobody, as any call through its own door is; it keeps no access record of
  the call, since the call is not its own. Whose data `dispatch` shows from
  what the embedded app answered is `dispatch`'s to record: read off its own
  answer by its own `personal` declarations, or said with
  `access.Saw(ctx, ...)` where it shows what no declaration of its own
  describes.
- **puts neither `dispatch`'s reason nor what `dispatch`'s layer said it
  concerns on the embedded app's trail.** What `dispatch` wants that trail to
  say, it says on the context it calls with, after the frame is off:

  ```go
  to, err := audit.Because(frame.Without(ctx), "linking the person")
  ```

- **announces nothing on `dispatch`'s watch, and has `dispatch`'s index asked
  about none of the embedded app's rows.**

`frame.Without` takes all of it off too, so the hand-written code above —
reached without passing through a stack — reads none of it either.

The transaction a write joins is not one of these: a server joins the one its
own database client is in, whatever the context says, so the embedded app's
writes commit with its own database and `dispatch`'s with `dispatch`'s.

---

## What is refused

The first three are refused at generation, with the way out named, because each
of them fails quietly if it is left to be noticed later. The fourth is not
something generation can see: `pd gen` reads one app, and nothing in that app
mentions the other. The process catches it instead, and loudly.

| | | caught by |
| --- | --- | --- |
| two proto packages, neither declaring `(payday.app)` | payday has nowhere to copy its entities and no answer that is not a guess | `pd gen` |
| two packages both declaring it | two answers to the question the option exists to settle | `pd gen` |
| two `go_package` | two sets of ent schemas, and no edge between them — so no wall | `pd gen` |
| two apps sharing a proto package | a duplicate file path in the registry | a panic before `main` |

---

## Where to go next

| | |
| --- | --- |
| [schema.md](schema.md) | declaring an entity, and everything else generation refuses |
| [commands.md](commands.md) | `pdcmd.NewIn`, and a command tree per connection |
| [schema.md](../schema.md) | the generation contract: what payday owns, overlays, identifiers |
