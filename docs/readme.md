# Documentation

Two kinds of page. **Guides** are how to do something; **references** are what a
part is and why it is shaped that way. Everything past that is the package
comments, which are where the detail actually lives.

## Guides

| | |
| --- | --- |
| [Permissions and the wall](guide/permissions.md) | who sees what, and where each part of that answer is enforced. **Start here** |
| [Read-only method policies](guide/file-policy.md) | roles, groups and bindings read from a file rather than the app's database, reloaded whole, and telling the holders of a role something |
| [Declaring an entity](guide/schema.md) | the options, the field numbers, `list:` and `watch:`, and everything generation refuses |
| [Admission](guide/admission.md) | refuse a write using its request, previous row, person and device |
| [Ask a relationship engine](guide/relationships.md) | SpiceDB, OpenFGA and the like: one adapter for who may read and write which rows, installed on the sink; and where else an answer goes -- the rows of a set, the resource stream, a list with no container -- and what it does not cover |
| [Search: folding, matching, and the engine contract](guide/search.md) | what text is made one before it is compared and what is left apart, the match modes and the one-letter rule, an identifier found by a fragment typed with dashes, what an entity declares it is found by and the document generated from a row of it, what payday's OpenSearch adapter is handed and held to: documents, versions, conditions whose zero value is nothing, no totals; and `ResourceService.Search` -- the path it takes so that a row leaves only as the caller's own read answers it, who it answers, the search with no engine, its limits, and hiding a field from some callers; the lines an app adds to serve it, the browser sandbox's search, and the `search` command; the queue an engine's index is kept from, naming an engine and the loop that keeps its index, a call's writes found before it answers, and the index made again |
| [The server](guide/server.md) | the stack, writing a layer, the interceptors, configuration, the commands |
| [The page](guide/client.md) | reads that keep themselves current, writes that need no invalidation rule |
| [Commands on your binary](guide/commands.md) | `get`/`list`/`watch`/`add`/`patch`/`erase` where the schema declared them, mounted wherever the app puts them, the output formats, aliases and hidden commands, and a command for an RPC of your own |
| [Walk every page in Go](guide/paging.md) | lazy iteration over generated List methods on a server or gRPC client |
| [Resource events](guide/resources.md) | the shared Watch API, CEL filters and mutation images, and where Search is wired |
| [Route live subscriptions with NATS](guide/nats.md) | a broker that sends a change only to the replicas that want it: connecting a deployment, recovering after a gap, and its capacity |
| [More than one proto package](guide/packages.md) | `option (payday.app)`, and two apps linked into one process |
| [Refusals](guide/errors.md) | a field-level error, from the server to a form field |
| [Files](guide/files.md) | a file a row refers to: uploaded over HTTP and never through an RPC, claimed by digest for the row's tenant, downloaded by the URL the row keeps; the config, the two methods a policy is asked about, what the requests go through, and the limits that are decisions |
| [Putting a login in front of an app](guide/signing-in.md) | browser sessions, [command-line sign-in and renewal](guide/signing-in.md#signing-a-terminal-in-through-the-issuer), [implementing a CLI login](guide/commands.md#11-a-credential-of-your-own), and when you need an identity provider |
| [Accepting an SSO access token](guide/access-tokens.md) | RFC 9068 verification, scopes and external directory subjects |
| [Requiring a recent sign-in](guide/fresh-authentication.md) | authentication facts, approval freshness and separate person/device evidence |
| [Work at a shared device, or through an agent](guide/representing.md) | a call made by one credential for somebody else: verifying a presence or a delegation, whose permissions apply, shift changes, and work that arrives late |
| [One sign-in, many tenants](guide/accounts.md) | holders that are memberships of an account: the field that names it, resolving a call to one membership by the tenant it names, and the methods an account calls as itself, which read what they declare and nothing else |
| [What the operator keeps about a tenant](guide/operator.md) | a plan, a contract, how long its history lasts: an entity the tenant reads and only the operator writes |
| [Keeping a past](guide/past.md) | an app's events and facts: declaring them, the messages an event holds, the lock that keeps old events readable, recording an operation and the facts it writes, reading them at a moment as known now or then, saying what happened in the reader's language, correcting them, taking a reason out, and letting them go by the tenant's window |
| [Adding notifications](guide/notifications.md) | opt-in setup, named and resource Topics, app policies, publication, and read-state synchronization |
| [Measuring what a tenant holds](guide/meters.md) | meters declared in the schema and what generation holds them to, the ones an app writes, the reader and its schedule, reading a tenant before it is destroyed, the sink, and the convention for flows |
| [What a tenant is entitled to](guide/entitlements.md) | opting in, what a grant is, reading the copy in the write's transaction -- a limit locked so two writes cannot both pass it -- the follower that keeps it, a source that cannot be reached, the trail, the tenant's lifecycle, and what a source serves |
| [Testing](guide/testing.md) | the harness, the two seams, and golden files |
| [Upgrading](guide/upgrading.md) | `pd upgrade`: the versions payday needs of a page's packages, what moves together, moving payday itself, and Renovate |

## References

| | |
| --- | --- |
| [The runtime](runtime.md) | every package, what is generated, and how each rule is enforced |
| [Tenancy](tenancy.md) | the model behind the wall, and the decisions around it |
| [The generation contract](schema.md) | what payday owns, overlays, identifiers, slugs |
| [Migrating](migrating.md) | what an app that was not moved together with payday has to change, how a rename is carried, and [what is experimental](migrating.md#what-is-experimental) |
| [Known limits](limits.md) | how far each supported part goes: what payday does not do or promise, what that means for an app, and what to do instead |
| [The browser](client.md) | the transports, the sandbox, and the client replica |
| [What a server owes a page](conformance.md) | what another implementation of payday has to keep, so that a page runs on it unchanged, and how that is judged |
| [Notifications](notify.md) | Topic keys, app policies, lazy receipts, and the notification RPCs |
| [Routing live changes](watch-routing.md) | what an open stream is promised with and without the outbox, how far behind a subscriber may be, and what a broker may narrow |

---

## What payday is

A framework for gRPC applications: declare an entity once, and what follows from
it — the messages, the database schema, the CRUD server, the wall around it, the
paging, the change stream, the TypeScript client — is generated rather than
remembered.

Most of that already existed as a well-made **template**: copy it, and after
copying it is yours. The problem with a template is that a bug fixed on one side
stays on the other. payday is the attempt to take the parts that do not vary from
app to app and make them a dependency, while giving the parts that do vary a
shape they have to fit.

### What it stands on

Most of a framework already exists, and payday deliberately owns very little of
it.

| Layer | What | Where | payday |
| --- | --- | --- | --- |
| contract | `orm.field`, `orm.message` | `protobuf-orm` | **does not touch it** |
| generators | service contracts, messages, ent schema, CRUD servers, a page's entity declarations | `protoc-gen-orm-{go,ent,service,ts}` | adds hooks, and its own fields to a declaration |
| runtime for generated code | `enttx`, `entpatch`, `entuuid`, `entpb` | `protoc-gen-orm-ent/runtime` | uses as-is |
| cross-cutting runtime | `otx`, `xli`, `mkot`, `z` | their own repositories | uses as-is |
| **app schema and runtime** | Tenant/Holder/Audit, `grpcx`, `config`, `frame`, `auth`, `pdid` | **was empty** | **this** |

Not touching `protobuf-orm` matters more than it looks. That schema is published
to a remote registry and pinned by `buf.lock`, so adding one field there means
**waiting for a publish** — which is where the predecessor app actually stalled,
on soft delete. An option of payday's own goes in payday's own proto and waits
for nobody.

It is not independence. payday's options import `orm/ref.proto` for the
references they are written in, so an app reads both, a break in that file is a
break in payday's, and `go.mod` and `buf.lock` name `protobuf-orm` at commits
that move together.

`protoc-gen-orm-ent` does get changed for payday's needs, but the changes are
kept **payday-unaware** — so they are upstream contributions rather than a fork
to maintain.

## What it costs

Worth reading before adopting it. These are real and none of them are going
away.

**Less of it is readable in your repository.** The best property of the template
payday came from was that every decision was readable next to the code. Now the
gate is a *generated file* in your app — open it and you see delegation rather
than judgement. Three things keep that bounded:

- the runtime holds itself to the same comment discipline; a decision that moved
  did not get summarised on the way
- generated layers stay thin, because the thicker they get the more of the
  reading leaks into generated code
- **the wiring stays in your repository** — the ten lines that stack the
  layers are hand-written on purpose

What is genuinely lost is that you now learn some of this by reading payday
rather than by reading your own app.

**The identity model is fixed.** You can add fields, but `id`, `tenant`, `alias`
and `date_erased` are read by auth and by the wall and cannot change shape. An
app whose *holder* is not "an actor belonging to a tenant" has no reason to use
payday — that is the condition that decides whether this fits at all.

**Enforcement is hard to walk back.** Making an entity declare its tenancy was
the first case of the framework breaking an app's build, and that kind of rule
only accumulates. It is why layer ordering is *not* enforced.

**Two repositories move in step.** Generated code cannot use a runtime that has
not been published yet. Adding nothing to `protobuf-orm`, and keeping the
generator changes payday-unaware, is what keeps that cost small.
