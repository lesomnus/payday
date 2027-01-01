# Refusals

A server talking to a server needs one sentence. A form does not — it has to
know which box to draw the red line around.

```
rpc error: code = InvalidArgument desc = slug.tenant: alias: must not be empty
```

There is no way to get the field out of that except by parsing it, which turns
the message into a wire format nobody declared and makes every rewording of it
break a page. So the field path travels **beside** the message, in the
`google.rpc.BadRequest` that is already in the dependency tree and already
understood by every gRPC tool. And where one code is several causes that a caller
answers differently, which cause it was travels there too, as a
[reason](#5-why-when-the-code-is-not-enough).

- [1. Refusing, on the server](#1-refusing-on-the-server)
- [2. Building a path up](#2-building-a-path-up)
- [3. Reading it, on the page](#3-reading-it-on-the-page)
- [4. The words are yours](#4-the-words-are-yours)
- [5. Why, when the code is not enough](#5-why-when-the-code-is-not-enough)
- [6. What this is not for](#6-what-this-is-not-for)

## 1. Refusing, on the server

```go
import "github.com/lesomnus/payday/pderr"

if req.GetAlias() == "" {
	return nil, pderr.Invalidf("alias", "must not be empty")
}
```

Several at once, which is what a form wants — one round trip, every box marked:

```go
return nil, pderr.Invalid(
	pderr.Violation{Field: "alias", Why: "must not be empty"},
	pderr.Violation{Field: "labels", Why: "at most 16"},
)
```

Both answer `InvalidArgument` with the violations attached as details. Nothing
about the transport changes: `grpcurl` shows them, and a Go client that knows
nothing about payday still gets a sensible `status.Error`.

An error that is not a status is not a refusal, and is not the caller's to
read: the server answers it `Internal`, or `Unavailable` where it was the store
not being reached, in words of its own, and logs it
([what a handler's error becomes](server.md#what-a-handlers-error-becomes)).
A write a recorder undid is `Internal` in the store's words, and code of yours
in the same process still reaches the recorder's error beneath them with
`errors.Is` and `errors.As` -- to try again a transaction the database aborted,
say ([what a recorder answers](server.md#changing-what-the-trail-records)).

## 2. Building a path up

A field path is relative to the request, and a request is a tree. When you
validate part of a request by handing it to something that validates that part,
what comes back is a refusal about `alias` that belongs at `slug.tenant.alias`.

`At` is that step:

```go
if err := validateSlug(req.GetSlug()); err != nil {
	return nil, pderr.At("slug", err)
}
```

It moves everything the error carries underneath a name. This is the only way
violations are meant to be built up — doing it by hand is how a path ends up
naming a box that is not there.

The generated servers work this way for the fields they introduce. `slug` knows
the rule an alias broke and names **no field**: it was handed a string, not a
request, and which box that string came out of is not something it can see. The
generated `Add` and `Patch` are the half that can, so both wrap what comes back:

```go
v, err := slug.ParseAlias(req.GetAlias())
if err != nil {
	return nil, pderr.At("alias", err)
}
```

A patch carrying `Arm 03` is refused with a violation at `alias`; the same
refusal, wrapped by a layer that held the slug somewhere else, lands at
`tenant.alias` instead. Neither half had to know the shape of the whole request.

### A `Pick` refusal carries its path in words

`Sink` wraps a server the ORM generates — the `bare` package — and that one
does not know `pderr`. A reference it cannot use is refused with the path
written **into** the message:

```
rpc error: code = InvalidArgument desc = slug.tenant: rpc error: code = InvalidArgument desc = id: invalid UUID (got 3 bytes)
```

`Violations` finds nothing beside that — it is the parsing problem this page
opens with, arriving from underneath. So a layer that hands a reference down
says where the reference was on the way back up:

```go
pick, err := bare.RobotPick(ref)
if err != nil {
	return nil, pderr.At("lead", err)
}
```

That is what the generated code does for every reference it reads a tenant
through, and it is what a layer of yours does with one it validates. The box
comes back at `lead`, while the half of the path the ORM wrote stays in the
sentence: **a path is only as long as the wrapping that was done**. A refusal
passed up untouched has not lost its message, but it has lost its box.

### `At` will not change what kind of error it is

An error that already answers `Unimplemented` or `NotFound` comes back
untouched. The code is what a caller acts on — retry, go get a credential, give
up — and a wrapper that overwrote it would be telling them to go and fix a field
over something that was never about a field.

## 3. Reading it, on the page

```ts
import { isInvalid, messages } from '@lesomnus/payday/pderr'
```

`isInvalid` is the check a form makes first:

```ts
try {
	await client.add(req)
} catch (err) {
	if (!isInvalid(err)) throw err     // gone, not allowed, not reachable
	setErrors(messages(err, say))
}
```

Everything that is not `InvalidArgument` is a different thing to show, and none
of it belongs under a box.

`messages` gives you a `Map<string, string[]>` keyed by field path, ready to
index by input name:

```tsx
<input name="alias" />
{errors.get('alias')?.map((m) => <span key={m}>{m}</span>)}
```

There is also `violations(err)` for the raw list and `byField(err)` if you want
the developer prose unchanged.

### What status a code is, over HTTP

A page that calls through `web` is answered in Connect's protocol: the code is
in the JSON body, `{"code": "not_found", "message": "..."}`, and the HTTP status
is the code's. Every failure of a call on that listener has that body, those
the listener answers itself included. The session endpoint and the issuer's
sign-in page (`auth/authsession`, `authoidc.Page`) are not calls, and refuse in
plain text with a status.

| code | status |
| --- | --- |
| `invalid_argument`, `failed_precondition`, `out_of_range` | 400 |
| `unauthenticated` | 401 |
| `permission_denied` | 403 |
| `not_found` | 404 |
| `already_exists`, `aborted` | 409 |
| `resource_exhausted` | 429 |
| `canceled` | 499 |
| `unknown`, `internal`, `data_loss` | 500 |
| `unimplemented` | 501 |
| `unavailable` | 503 |
| `deadline_exceeded` | 504 |

And five that are the listener's own, before any handler:

| what | code | status |
| --- | --- | --- |
| a body that is not JSON, or JSON that is not the request, or protobuf that does not parse | `invalid_argument` | 400 |
| a content type the call does not take | `invalid_argument` | 415 |
| a body larger than the server takes (`server.max_recv_msg_size`, 4 MiB unsaid) | `resource_exhausted` | 413 |
| a path no route and no method of a service takes | `unimplemented` | 404 |
| an HTTP method a route or a call does not take | `unimplemented` | 405 |

A message too large is the one refusal whose status is not its code's, `413` and
not `429`: it is refused however long a client waits. An upload is, and so is
whatever a route of yours refuses with `webcall.Refuse` for `TOO_LARGE`. So
`429` leaves two: a caller asking faster than it may, which says how long to
wait, and a stream whose subscriber fell behind, which is opened again at once --
and [the reason says which](#5-why-when-the-code-is-not-enough).

## 4. The words are yours

`messages` takes a table:

```ts
function say(field: string, why: string): string {
	switch (field) {
		case 'alias':
			return 'Pick a short name — letters, numbers and hyphens.'
		case 'slug.tenant.alias':
			return 'That organisation name does not look right.'
	}

	return 'Check this field.'
}
```

payday does not carry a language, a tone, or a set of translations, and a
framework that starts writing sentences for end users has taken on all three.
What the UI matches against is the **code and the field path**; the words are
the app's.

That is also why the fallback is `say`'s to decide. A violation whose path your
table does not recognise should get your general wording rather than leaking
developer prose onto a page — which is what happens when a UI shows
`err.message` because the field was not in its table.

## 5. Why, when the code is not enough

The code is what a caller acts on, and for most refusals it is all there is to
act on. A few codes are several causes with a different thing to do about each:
a patch refused because the row moved is read again and written again, and a row
that cannot be erased because another names it is not. Those refusals carry a
**reason**, a `google.rpc.ErrorInfo` beside the message whose `domain` is
`payday`.

**The reason is contract, and the message is not.** A reason keeps its spelling,
its meaning and its code. A sentence is reworded whenever a better one is found,
so nothing should compare one.

| reason | code | what happened | what to do |
| --- | --- | --- | --- |
| `PATCH_TEST_FAILED` | `FailedPrecondition` | the row is not at the version, or not in the state, the `Patch` or `Apply` tests for | read it again, and show the difference or write again |
| `ROW_IN_USE` | `FailedPrecondition` | another row still names the one to be erased | erase or move what names it first |
| `FILE_NOT_UPLOADED` | `FailedPrecondition` | nothing was uploaded under this digest for the row's tenant | upload the file, and write the row again |
| `NO_DIRECT_UPLOAD` | `FailedPrecondition` | a file goes straight to the deployment's file store, and [the store will not take it](files.md#a-bucket-that-will-not-sign) | do not ask again, nor send the bytes elsewhere: say that files cannot be uploaded now, and tell whoever runs the server |
| `NO_TENANT` | `FailedPrecondition` | the caller is in no tenant, and this is served in one | join one, or name the tenant where the call takes a name |
| `TOO_MANY_READABLE` | `FailedPrecondition` | the caller may read more rows than a `List` that names none [is narrowed by](relationships.md#a-list-that-names-no-rows) | name the rows |
| `RATE_LIMITED` | `ResourceExhausted` | the caller asks faster than it may | wait as long as it says, and send the same call; [`pdcmd.Reopening`](commands.md#reopening-a-stream) does for a stream |
| `FELL_BEHIND` | `ResourceExhausted` | the stream was ended, because its subscriber did not keep up or the broker lost its place | open it again at once, and reconcile |
| `TOO_LARGE` | `ResourceExhausted` | the message or the upload is larger than the server takes | send less |
| `CALL_TOO_COSTLY` | `InvalidArgument` | one call counts as more calls than a caller may make at once | fewer items in each call |
| `UNKNOWN_TOKEN` | `Unauthenticated` | the bearer token is not one the server knows, or honours any more | sign in again |
| `CREDENTIAL_EXPIRED` | `Unauthenticated` | the credential expired before or during the stream | [`pdcmd.Reopening`](commands.md#reopening-a-stream) allows one retry on an immediate refusal and reopens a running stream with a fresh credential |
| `CREDENTIAL_CHANGED` | `Unauthenticated` | the credential, or what it is allowed, changed while the call or the stream was served | ask again, using [the stream retry policy](commands.md#reopening-a-stream) for repeated changes |
| `NO_BROKER` | `Unimplemented` | the deployment publishes no changes, so there is nothing to watch | do not ask again; read when you need to |
| `METHOD_CLOSED` | `Unimplemented` | the server writes through the method itself, and [no caller may call it](server.md#a-verb-only-your-own-operations-call) | call the operation that does it; the message may say which |
| `METHOD_NOT_GRANTED` | `PermissionDenied` | the credential's grant omits this method | use a credential made for it |
| `TENANT_NOT_GRANTED` | `PermissionDenied` | the credential is bound to one tenant and the call names another or is the account's own | select the bound tenant or use a credential for this call |

These two reasons describe the credential. Neither tells you what the
person may do or which other tenants they belong to. Other `PermissionDenied`
answers from payday carry no reason, including a missing membership in the
bound tenant and refusals by policy.

`ResourceExhausted` always has one of the three, and a delay beside it -- a
`google.rpc.RetryInfo` -- exactly when waiting is the answer. There is one
exception, and it is not payday's to make: over the gRPC listener itself a
message larger than the server takes is refused by grpc-go before anything of
payday's runs, and that refusal has neither. Through `web` it has its reason.

`UNKNOWN_TOKEN` does not say whether the token was revoked, expired or never
one: told apart, they would say to whoever guessed a string that it had been a
token. A session cookie that has ended is `Unauthenticated` and nothing beside
it: for a page there is one thing to do about it.

On a page:

```ts
import { Reason, reasonOf, retryAfter } from '@lesomnus/payday/pderr'

try {
	await client.patch(req)
} catch (err) {
	if (reasonOf(err) === Reason.PatchTestFailed) return reload()

	const ms = retryAfter(err)          // undefined unless waiting is the answer
	if (ms !== undefined) return later(ms)

	throw err
}
```

In Go it is `pderr.ReasonOf(err)` and `pderr.RetryAfter(err)`:

```go
if pderr.ReasonOf(err) == pderr.PatchTestFailed {
	// somebody else wrote the row first
}
```

A server newer than its caller may answer a reason the caller does not know.
Treat it as none: the code still says what kind of refusal it is. That is what
[`pdcmd.Reopening`](commands.md#reopening-a-stream) does.

A layer of yours refuses for one of these with `pderr.Refusef(pderr.RowInUse,
"...")`, which answers the reason's code. For a cause of your app's own, put an
`ErrorInfo` with **your** domain beside your status; [the last
section](#read-application-reasons-and-preconditions) reads one on a page.

## 6. What this is not for

A field path is about **the request being wrong**. It is not for:

- **Authorization.** "You may not do this" is `PermissionDenied`, and it is not
  about a field. See [permissions](permissions.md).
- **A missing row.** `NotFound`, which the generated servers already answer.
- **A version conflict.** A patch whose `date_updated` no longer matches answers
  `FailedPrecondition` for `PATCH_TEST_FAILED`, and what a page does about it is
  re-read and show the difference, not draw a red line.
- **A row something still names.** An `Erase` the database refuses because
  another row's foreign key still points at the row answers `FailedPrecondition`
  for `ROW_IN_USE`, and says neither which row nor which table. A required edge
  refuses it, and so does one that says `on_delete: ON_DELETE_RESTRICT`. What a
  page does is say the row is in use; what an app does is erase or move what
  names it first, or say on the edge what an erase does to it (`on_delete`).

If you find yourself reaching for `Invalidf` to say one of those, the code is
the thing carrying the meaning and changing it will break a caller that was
acting on it correctly.

## Read application reasons and preconditions

The public `@lesomnus/payday/rpc` entry point exports the standard `google.rpc`
detail schemas and their message types. Connect already decodes them with
`findDetails`; no manual wire decoder or generated-file import is needed:

```ts
import { ConnectError } from '@connectrpc/connect'
import {
    ErrorInfoSchema,
    PreconditionFailureSchema,
} from '@lesomnus/payday/rpc'

if (err instanceof ConnectError) {
    for (const info of err.findDetails(ErrorInfoSchema)) {
        // The application's UI maps reason/domain to its own wording.
        showReason(info.reason, info.domain, info.metadata)
    }
    for (const detail of err.findDetails(PreconditionFailureSchema)) {
        for (const violation of detail.violations) {
            showCondition(violation.type, violation.subject, violation.description)
        }
    }
}
```

`showReason` and `showCondition` are application functions. For example, a
station screen can select instructions from an approval reason code and name
the revision in a precondition's subject. An administrative page can retain
the full metadata for a structured diagnostic. Multiple details and violations
remain separate; the framework does not guess which reason belongs to which
violation. A detail type absent from the error produces an empty array.

The same entry point includes `BadRequestSchema`, `RetryInfoSchema`,
`ResourceInfoSchema` and the other standard error-detail schemas. The existing
`pderr` helpers remain convenient for field validation and for payday's own
reasons.

## Where to go next

- [The page](client.md) — where a refusal ends up.
- [The server](server.md) — where validation runs, and in which layer.
