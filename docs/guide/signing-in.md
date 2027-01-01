# Putting a login in front of an app

For a command line, start with [who holds the credential](#do-i-need-hydra-or-an-oidc-provider-at-all)
and [how a terminal stays signed in](#signing-a-terminal-in-through-the-issuer).

A browser has nowhere safe to keep a credential. Script that can read a token is
script that can send it somewhere else, so what a browser gets is an opaque
cookie it cannot read, naming a session this server keeps.

`auth/authsession` is both halves of that: the endpoint that sets the cookie and
the handler that reads it back. You supply two things — how to check a secret,
and where sessions live.

## The short version

```go
sessions := authsession.New(store)

chain := grpcx.Serving(ctx).
	WithUnary(auth.InterceptorUnary(pd.App, sessions.Handler(), Resolver(s.Ungated), public)).
	WithStream(gate.Recheck(pd.App, time.Minute, sessions.Handler(), Resolver(s.Ungated), public, s.Policy)).
	WithStream(auth.InterceptorStream(pd.App, sessions.Handler(), Resolver(s.Ungated), public))

// ... and on the HTTP listener, which is the mux `web.New` answered:
h.Handle("GET /session", sessions.Serve(login))
h.Handle("POST /session", sessions.Serve(login))
h.Handle("DELETE /session", sessions.Serve(login))
```

`login` is yours:

```go
func login(ctx context.Context, r *http.Request) (authsession.Session, error) {
	var body struct{ Tenant, Alias, Password string }
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return authsession.Session{}, err
	}

	// Whatever checking a secret means in this deployment. Here, an identity
	// service the deployment already runs.
	v, err := directory.Verify(ctx, body.Tenant, body.Alias, body.Password)
	if err != nil || !v.GetOk() {
		return authsession.Session{}, errors.New("no")
	}

	who, err := pdid.From(v.GetHolder())
	if err != nil {
		return authsession.Session{}, err
	}
	tenant, err := pdid.From(v.GetTenant())
	if err != nil {
		return authsession.Session{}, err
	}

	return authsession.Session{
		Id:       who.String(),
		TenantId: tenant.String(),
		Grant:    frame.Whole(),
		DateAuthenticated: time.Now().UTC(), // the proof was just verified above
	}, nil
}
```

The recorded time is preserved when the session is used or its idle deadline
moves. See [requiring a recent sign-in](fresh-authentication.md) for approval
checks, OIDC authentication time and represented callers.

That is the whole of it. What follows is the parts people get wrong.

## Or serve it as an RPC

`Serve` is a wrapper. What it wraps is exported, so a sign-in does not have to
be the one endpoint in a different protocol from everything else your app
offers:

```go
func (s server) SignIn(ctx context.Context, req *app.SignInRequest) (*app.SignInResponse, error) {
	v, err := verify(ctx, req)   // whatever checking a secret means here
	if err != nil {
		return nil, status.Error(codes.Unauthenticated, "no")
	}

	_, c, err := sessions.Mint(ctx, v)
	if err != nil {
		return nil, err
	}

	return &app.SignInResponse{}, grpc.SetHeader(ctx,
		metadata.Pairs("set-cookie", c.String()))
}
```

It sounds as though it should not work — a cookie is an HTTP response header
and a gRPC handler has no response writer — and it does. `set-cookie` as
response metadata reaches the browser through [`web.Transcode`](../../web) as a
header like any other, and the cookie it sends back arrives as request
metadata, which is where `Sessions.Handler` already reads one.

`sessions.End(ctx, key)` is the other half, and returns the cookie that clears
it.

**Why you might want this.** A schema is one definition every language
generates from, so a sign-in declared there has the same shape in Go, in
TypeScript and in anything else — rather than one call somebody implements by
reading a document. In an app whose every other operation is an RPC, the odd
one out is the one that gets implemented differently in each client.

**What you give up.** `Serve` maps failures to statuses for you — 401 for a
refusal, 503 for a store that would not take it, 204 and no body. An RPC maps
them to whatever its own contract says, and `Mint` answers `ErrNobody` for a
session that names nobody so you can tell the two apart.

## Do I need Hydra, or an OIDC provider at all?

**One app: no.** The app checks the secret, sets its own cookie, and reads it
back. Nothing else is involved and nothing is signed.

**Several apps, one browser sign-in: yes.** App A's cookie means nothing to app
B, and the thing that fixes it for a *browser* — a redirect flow, an issuer, a
JWKS endpoint, refresh — *is* OIDC. Writing it yourself is writing Hydra.

When you do have one, the cookie does not go away: the provider hands your
backend a token, and the browser still carries a session your app set. Those are
two different cookies for two different jobs, and only the second one is this
package's.

**Several apps, one API token: no, and see below.** A token somebody pastes into
a script is not a browser sign-in and needs none of the redirect flow. What it
needs is for the app receiving it to find out what it means, which is
[`payday.TokenService`](#accepting-a-token-another-server-issued).

Choose by **who holds the credential**. A person may approve two sign-ins
in the same browser and need a different credential for each.

| Who holds it | What the app uses | How it lasts |
| --- | --- | --- |
| A page in a browser | A session cookie, with [`authoidc.Page`](#signing-a-page-in-through-the-issuer) for an OIDC sign-in | When the session ends, send the browser back to the issuer. It may still remember the person. |
| A person using a command line with an OIDC issuer | [`authoidc.Terminal`](#signing-a-terminal-in-through-the-issuer) presents an access token on each API call | The CLI uses a refresh token to renew access without asking the person again. |
| A script or CI job given a token | A token supplied through [the environment or a token file](commands.md#what-a-call-is-sent-with) | The token lasts as long as its issuer allows. The job's owner arranges replacement. |

An app without an OIDC issuer can use its identity store's own
[`pdcmd.SignIn`](commands.md#10-signing-in). Tell the person when that
credential ends and whether the command can renew it.

## Signing a page in through the issuer

`authoidc.Page` is the relying party: the sign-in that goes to the issuer, the
callback that comes back from it, and the sign-out, ending in the same session
`Serve` mints. What an app writes is its configuration and one function:

```go
// auth:
//   oidc:
//     issuer: https://sso.example.com
//     client_id: widget
//     client_secret: ${env:WIDGET_OIDC_SECRET}
//     origin: https://widget.example.com
var c authoidc.PageConfig // read from the app's file, as its other blocks are

sessions := authsession.New(store)
page, err := authoidc.NewPage(c, sessions,
	authoidc.WithPageSession(func(ctx context.Context, s authoidc.PageSignedIn) (authsession.Session, error) {
		// Who `sub` is here, and whether this app serves them.
		h, err := holders.BySubject(ctx, s.IdToken.Subject)
		if err != nil {
			return authsession.Session{}, err
		}
		return authsession.Session{Id: h.Id, TenantId: h.Tenant, Grant: frame.Whole()}, nil
	}))
if err != nil {
	return err
}
page.Mount(h) // the mux web.New answered, beside sessions.Serve
```

```
GET  /oidc/login?next=/somewhere   to the issuer: state, nonce, PKCE
GET  /oidc/callback                the code exchanged, the ID token checked, a session
POST /oidc/logout                  the session ended here, then at the issuer
```

The client is a confidential one with the authorization code grant, registered
with `client_secret_basic`, `page.Redirect()` (`<origin>/oidc/callback`) as its
redirect and `<origin>/` as where a sign-out may come back to.

**Who it serves.** Without `WithPageSession`, everybody the issuer signs in is
served, as their `sub`, with the whole grant. An app behind an issuer it
shares with other apps says who it serves with `WithPageSession`, and refuses
the rest there.

A button that names an issuer's connection, or a `login_hint`, is
`WithAuthParams`; the parameters a sign-in is held by -- `state`, `nonce`,
`redirect_uri` and the rest -- are not an app's to set, and a parameter given
twice refuses the sign-in, since an authorization request may not carry one
twice and an issuer reads it as it pleases.

**What it holds a sign-in to.** The round trip is carried in a cookie of its
own, `__Host-pd_oidc`, sealed under a key drawn from the client's secret: the
state the issuer must send back, the nonce the ID token must carry, the PKCE
verifier (S256) the code must be redeemed with, and where to land. It is
`HttpOnly`, `Secure` and `SameSite=Lax` -- not `Strict`, because the browser
comes back from the issuer by a redirect from another site, which carries a
`Lax` cookie and not a `Strict` one. A callback is refused without that
cookie, which is what stops somebody else's callback signing this browser in
as them (login CSRF); the callback clears it whatever it answers, and the code
is spent at the issuer, so a flow finishes once. It is one cookie per browser,
so one sign-in at a time: a second begun in another tab replaces the first's
flow, and the first's callback is refused. A response that names another
issuer as `iss`, or names none when the issuer's discovery says it always
does (RFC 9207), is refused before its code is redeemed. The ID token is
go-oidc's to verify -- signature, issuer, audience, expiry -- and then `azp`,
the nonce, `at_hash` when present, `sub`, and `auth_time` when `max_age` was
asked for. A session the browser held before is ended, not left beside the new
one.

**Where it lands.** `next` is a path on this origin and nothing else: an
absolute URL, `//elsewhere` and `/\elsewhere` land on `/`.

The return path travels in the sealed sign-in cookie. If the complete cookie
would exceed 4096 bytes, the page answers HTTP 414 before redirecting the
browser. Start from a shorter address. A custom `WithRefused` handler can
recognize this case with `errors.Is(err, authoidc.ErrPageFlowTooLarge)`.

**A sign-in the issuer refused.** `WithRefused` answers every sign-in that did
not complete, in place of a line of text. One the issuer itself refused is an
`*authoidc.Refused` there, with the issuer's code and where the browser was going:

```go
authoidc.WithRefused(func(w http.ResponseWriter, r *http.Request, err error) {
	var no *authoidc.Refused
	if errors.As(err, &no) && no.Code == "login_required" {
		http.Redirect(w, r, no.Next, http.StatusSeeOther) // on, as nobody
		return
	}
	refusedPage(w, r, err) // the app's own
})
```

`login_required` is what `prompt=none` is answered when nobody is signed in at the
issuer. `Page` does not choose `prompt=none` and does not try again without it:
the app asks for it with `WithAuthParams`, and a page that began the sign-in by
itself must not begin it again when it is landed on as nobody.

**The issuer.** HTTPS, or HTTP on a loopback address -- and the same of every
endpoint discovery publishes, since that is where the code, the verifier and
the secret go. The secret is sent in the `Authorization` header and nowhere
else. Every call has a deadline (ten seconds unless the client given with
`WithPageClient` says another), an answer is read to 1 MiB, and a redirect is
not followed. Nothing is asked until the first browser comes, so an app whose
issuer is down still starts; what discovery found is then kept for the life
of the process -- keys rotate under it, an endpoint the issuer moves takes a
restart. An issuer that did not answer is asked once for all the sign-ins
waiting on it, and remembered as down for five seconds (`IssuerRetry`), so a
burst is told at once rather than queueing. What a refused sign-in says to the browser is one
sentence; why, without any code or token, goes to the log.

**Signing out** is a form that posts to `/oidc/logout` from the app's own page:

```html
<form method="post" action="/oidc/logout"><button>Sign out</button></form>
```

It ends the session here, then sends the browser to the issuer's end-session
endpoint with the ID token as `id_token_hint` -- kept in `Session.Held` for that
and nothing else -- and back to `post_logout`. Ended here alone, the next
sign-in would find the issuer still remembering the browser and come back
signed in without asking anybody. It is refused from another origin: a cross-site
POST carries no `Lax` cookie, but its answer would still clear the cookie, which
is a sign-out any page could cause. A deployment whose pages are on other hosts of
the same site names them: `authoidc.WithPageOrigins("https://console.example.com")`.
A form posted with `Origin: null`, as a browser does under `Referrer-Policy:
no-referrer`, is taken when `Sec-Fetch-Site` says it is this origin's; a browser
sends that header over HTTPS and to a loopback address alone.

## Signing a terminal in through the issuer

Use `authoidc.Terminal` for a person's command line. **Do not save the
page's session cookie as the CLI login.** When that session expires, the
page can follow a redirect back to the issuer. A command holding only the
cookie needs the person to open a browser again. With sessions in server
memory, even restarting the app would require another sign-in.

The command line should get through ordinary access token expiry without
human intervention. A revocation or a [request for recent authentication](access-tokens.md#approval-devices-and-refresh)
can still require the person to sign in again.

Your app supplies its configuration, the commands a person types and the
credentials on the connection its `pdcmd.Connector` makes.

```go
// auth:
//   oidc:
//     issuer: https://sso.example.com
//     client_id: widget-cli
//     audience: widget
var c authoidc.TerminalConfig // read from the app's file, as its other blocks are

terminal := func() (*authoidc.Terminal, error) {
	if c.File == "" {
		f, err := authoidc.DefaultLoginFile("widget") // <user config dir>/widget/login.json
		if err != nil {
			return nil, err
		}
		c.File = f
	}
	return authoidc.NewTerminal(c)
}

// in the command that signs a person in, `cmd` being the *xli.Command:
t, err := terminal()
err = t.Login(ctx, authoidc.LoginOptions{Out: cmd.ErrWriter, Device: authoidc.Headless()})

// in the one that signs them out:
revoked, err := t.Logout(ctx)

// and where the Connector dials, `c.Client` being a config.ClientConfig:
conn, err := c.Client.Dial(grpc.WithPerRPCCredentials(t.Credentials()))
```

payday mounts no such command: they are yours to write, or your identity store's to
give you. An app that also takes a token in place of the issuer, from a file or a
variable, puts the terminal in a `pdcmd.Login` and dials with that one's credentials;
see [the commands guide](commands.md#10-signing-in). This section is what happens
between the terminal and the issuer.

`Dial` is [TLS, or plaintext to this
machine](commands.md#the-address-and-the-credential): the token is sent over
nothing else.

The client is a public one -- a terminal keeps no secret -- registered with the
authorization code grant and `http://127.0.0.1/callback` (and
`http://[::1]/callback`) as its redirect, any port, with the device grant, and
with refresh; the access tokens are for the API, which reads them with
[`authoidc.New`](access-tokens.md).

The scopes asked for are `openid offline_access` unless `scopes` says others.
Hydra's customary word for a refresh token is `offline`, and a client
registered with `offline` and not `offline_access` is answered `invalid_scope`
when it asks for `offline_access`. Ask for the word the client is registered
with: `scopes: [openid, offline]`. Hydra also needs `audience`, registered
among the client's audiences: without it the access token's `aud` is empty and
the API refuses it. Its access tokens are
typed `JWT`, which the API takes with [`UntypedAccessToken`](access-tokens.md#an-issuer-that-does-not-type-its-access-tokens).

**Two ways in.** With a browser on this machine, `Terminal.Login` opens it, and the
issuer sends it back to a listener on loopback on a port the system chose, with
a code redeemed by PKCE (RFC 8252). The listener binds `127.0.0.1` or `[::1]`
and nothing else, answers only its own host name, takes the one callback that
carries this sign-in's state -- and names the issuer, as the page's must -- and
closes; the page the browser is shown says signed in -- once the login is
kept, not when the code arrives -- or not, and nothing more. Over SSH or with
no display -- which `Headless` guesses, and `LoginOptions.Device` asks for -- it is
the device grant (RFC 8628): a code to approve in a browser anywhere, polled for no
faster than the issuer's `interval`, five seconds slower each time it says `slow_down`. The address and the code it prints are
the issuer's answer and are held before they are printed: the address HTTPS
(or HTTP on loopback), and neither with a control or format character in it,
or the sign-in is refused. The device authorization is sent
`client_id`, `scope` and `audience` and nothing else; never `max_age`, which
the grant has no way to honour.

**The device grant in two runs.** `Terminal.Begin` starts it, prints
nothing, and answers the address and the code to show, or those of one begun before
and not yet over;
`Terminal.Finish` waits for the approval, until a time it is given, and answers
`ErrLoginPending` when nobody approved by then. An issuer that is slow to answer does
not keep it past that time, and once the time has passed the issuer is not asked, so
give it a moment rather than now; only an approval that is already arriving is still
read and kept. They may be two processes. The
request is kept between them in `login.json.pending`, held as the login file is,
since its device code signs in whoever has it. It is forgotten once it is
approved, refused or expired, at a sign-out, and by `Terminal.Forget`, which leaves
the login there is alone: it is for a code that was given in and came to nothing,
which `Begin` would go on answering. The issuer's interval holds
between two runs as within one: a run that begins too soon after the last one
asked waits out the rest of it first.

The terminal doubles the polling interval after a transport failure, an
issuer timeout or an HTTP 5xx without an OAuth error, to 60 seconds at most, so a
sign-in approved after an outage is found within about a minute. An interval the
issuer asked for, at the start or with `slow_down`, is kept to even where it is
longer. The terminal keeps the interval for the next run and does not shorten it
when the issuer answers again: after an outage, the rest of that sign-in is polled
at the slower pace. Canceling a call or reaching the caller's deadline leaves the
interval unchanged.

Polling stops when the code expires. If the doubled interval would skip past
that, the terminal asks once more about five seconds before, or as soon after as
the issuer's own interval allows.

An explicit `temporarily_unavailable` stops the current run. Its error matches
both `ErrIssuerUnavailable` and `ErrLoginPending`. Call `Finish` again later.
Check for `ErrLoginPending` before suggesting a retry. Once the issuer has
issued tokens, the code is spent, even if checking or saving the tokens
fails. Start a new sign-in with `Begin` when the error matches
`ErrDeviceCodeSpent`, including a cancellation during verification.

**What it keeps.** The access, refresh and ID tokens, in the login file: 0600,
in a directory held to 0700, written to a temporary file and renamed over the
old one, and never printed. `Terminal.State` is what can be said of them: the
issuer, the client, whose login it is, when the access token ends and whether it
renews. It is opened once and what was opened is checked:
anything but a regular file -- a link at the path, say -- and a file another
user could read are refused rather than used. A token that is the ID token, or an ID token that does not verify,
is for another client, carries another nonce or after a renewal names somebody
else, is refused at sign-in and kept nowhere.

**If sign-in fails.** A loopback sign-in checks the login directory before
opening a browser. If fetching the issuer's signing keys fails, the terminal
retries verification once with the same ID token while the caller is still
waiting. A persistent outage returns `ErrIssuerUnavailable`. Cancellation or
a caller deadline returns the context error. An invalid ID token fails
verification without a retry.

Once the issuer has sent tokens for a sign-in, a failed check, file lock or write triggers
a revocation attempt with its own ten-second deadline, even if the caller
canceled. Handle the original error and also check
`errors.Is(err, authoidc.ErrRevocationUnconfirmed)`. If true, tell the person
the tokens may still work at the issuer. A failure to remove a pending request
after the new login has been written leaves that login in place. Its error
matches `ErrLoginKept`. Finish any local bookkeeping and report the cleanup
problem separately.

**Renewal.** Check `Renews` on the result of `Terminal.State` after login.
If the issuer omitted the refresh token, tell the person the login is
temporary. A successful first API call can hide that until the access
token is about to expire.

Within a minute of expiry, `Token` locks the file and reads it again.
Two commands at once spend the refresh token once, and the second finds
the first's renewal. Reusing a rotated token could end the entire login
at an issuer that checks for reuse. On
`invalid_grant`, the terminal forgets the login and returns
`ErrNotSignedIn` so the command can ask for a new sign-in. An
issuer that cannot be asked just then -- no answer, a 5xx, `temporarily_unavailable`,
or signing keys that cannot be fetched -- leaves the person signed in, and `Token` answers `ErrIssuerUnavailable`: the call
fails `Unavailable` rather than `Unauthenticated`, which a client may try again. A
`SignIn` of your own says the same by answering an error that is
`ErrIssuerUnavailable`.

Canceling a call ends a renewal the issuer has not begun to answer, and an
issuer that had already rotated the refresh token may then refuse the one in the
file. Once the answer has begun, the terminal reads, checks and stores it even
if the caller has gone. That can hold a canceled command while the signing keys
are fetched, for up to two calls to the issuer.

What a failure after the answer leaves depends on what failed:

| What failed | The login file | `Token` answers |
| --- | --- | --- |
| The signing keys could not be fetched | Keeps the login, with the new refresh token if it was rotated. | `ErrIssuerUnavailable` |
| The answer is not an access token for the API | The same. | The reason |
| The ID token was refused: its signature, client, access token or person | Left as it was. A rotated refresh token is revoked with its access token, which ends the login at the issuer: sign in again. | The reason |
| The file could not be written | Left as it was. Nothing is revoked. | The file's error, and `ErrRevocationUnconfirmed` |

In the first two rows the new access and ID tokens are not kept. `Terminal.State`
says what it said before, and the next `Token` renews again and checks the ID
token it gets. Nothing is revoked there because the new tokens and the login in the
file are one grant, and ending either may end both. For the same reason a
refused ID token revokes nothing when the refresh token was not rotated, and its
error also matches `ErrRevocationUnconfirmed`.

**Signing out** removes the local login and any pending request first, then
tries to revoke the refresh token and the access token (RFC 7009) within
ten seconds. If `Terminal.Logout` returns `false, nil`, the local sign-out
succeeded but remote revocation is unconfirmed.

**Signing in again** writes the new login over the one before and, unless the
app says otherwise, revokes nothing: the one before is held by nobody here and
is good at the issuer until it ends. `WithReplacedLoginRevoked` has a sign-in
revoke it once the new one is kept, as a sign-out does, when it is of the same
issuer and client. It is the app's to say, because how far one token's
revocation reaches is the issuer's: Hydra ends the one grant's tokens, and an
issuer that ended every login of the person at the client would end the new one
too. The new sign-in succeeds even if revocation fails.

After the terminal stores a new login, check `Terminal.Replacement()` on
that instance to decide whether to show a warning.

| Result | Meaning |
| --- | --- |
| `ReplacementNone` | No previous login to revoke, or the option was off. |
| `ReplacementRevoked` | The issuer accepted the revocation requests. |
| `ReplacementUnconfirmed` | The old login may still work at the issuer. |
| `ReplacementSkipped` | The previous login belonged to another issuer or client. |

Before changing issuer or client, sign out with the previous configuration
or give each registration its own login file. The terminal never uses a
server address found in a previous login file to send a revocation request.

**The issuer** is held as the page's is: HTTPS or loopback HTTP, every endpoint
it publishes too, a deadline on every call, 1 MiB to an answer, no redirect
followed, and no token or code in any error.

### Asking the server how to sign in

The issuer, the client and the audience are the deployment's, and its server can
say them, so that a command line is configured with the server's address and
nothing else. The server mounts the answer:

```go
way := authoidc.TerminalWay{Issuer: "https://sso.example.com", ClientId: "widget-cli", Audience: "urn:example:widget:api"}
mux.Handle(authoidc.TerminalWayPath, way.Handler()) // /.well-known/payday-terminal
```

and the command line makes its terminal of it, where the sample above read a
configuration:

```go
way, err := authoidc.AskTerminalWay(ctx, nil, "https://widget.example.com")
if err != nil {
	return nil, err
}
t, err := authoidc.NewTerminal(way.Config(file))
```

**The server is taken at its word.** The command line signs in where the answer
says, so the address it asks is one the person trusts as they would a sign-in page.
A server that is not the one they meant can name the real issuer and another API's
audience: the person approves at the real issuer, and the token made for that API
is sent to the server that asked. HTTPS holds the answer to that host and does
nothing about a wrong one. So the address comes from your app's configuration or
from the person, never from a link or another server's answer; and an app whose
deployment is fixed pins the issuer and the client in its build and uses the answer
only where it names those.

Nothing in it is a secret, and it is answered to anybody. A deployment that signs
nobody in through an issuer mounts a zero `TerminalWay`, which answers 404, and
asking is then `ErrNoTerminalWay`: leave the `SignIn` of your
`pdcmd.Login` out. The server is held as
the issuer is, HTTPS or HTTP to a loopback address -- `http://127.0.0.1:8080`, and
not `localhost` -- since its answer decides where the person signs in. Asking is a
call each time a command runs. Give each server a login file of its own when
the command line reaches more than one: a login is kept for an issuer and a client,
and a server that names another's would be sent that one's login.

## Accepting a token another server issued

An opaque token carries nothing. That is what makes it revocable and it is also
why the server it arrives at cannot read it: the string means something only to
whoever issued it, so that issuer has to be asked.

`payday.TokenService` is the asking, and `auth.Remote` is the client half:

```go
conn, err := grpc.NewClient(addr, creds, /* this app's own credential */)
h := auth.Bearer(auth.Remote(pdpb.NewTokenServiceClient(conn)))
```

That is the whole of the wiring. Everything downstream already works: the
interceptor checks `Grant.Allows(method)` against the method gRPC dispatched,
`gate` meets the grant with whatever your policy answered, and your resolver
looks the actor up in your own rows exactly as it does for every other
credential.

**The connection carries your app's credential, not the bearer's.** That is what
makes the service safe to serve — the issuer answers only apps it knows, and an
operator decides which of them may ask.

### What crosses, and what does not

| | |
| --- | --- |
| who the bearer is | an identifier, or a `tenant`/`alias` pair |
| which credential it is | the identifier of the store's row for it, opaque to payday |
| whether it is a sign-in | or a key made to be used without its person; false when the store does not say |
| what the token was narrowed to | the three axes of a `frame.Grant` |
| when it stops working | so that a stream is cut by it |
| **what they may do in your app** | **does not cross.** Your policy decides, unchanged |

The method names in a grant are *your* app's, and the issuer stores them without
checking them — it would need every app's service descriptors, and a token would
stop working the day you added an RPC it had not heard of. What makes that safe
is that a grant only ever takes away: a method named in one that the actor
cannot call is still refused.

### Implementing the other half

An identity store implements `Introspect` and answers with `auth.Introspection`:

```go
func (s server) Introspect(ctx context.Context, req *pdpb.TokenIntrospectRequest) (*pdpb.TokenIntrospectResponse, error) {
	id, err := s.store.Lookup(ctx, req.GetToken())
	if err != nil {
		return nil, status.Error(codes.NotFound, "no such token")
	}

	return auth.Introspection(id)
}
```

Use the encoder rather than filling the message out by hand. A `Grant` writes a
flag beside each list because "every tenant" and "no tenant at all" are the same
empty list on the wire, and the encoder is the one place that rule is applied.

`NotFound` for every refusal about the token — unknown, expired, revoked. Told
apart they are an oracle for "this string was a real token once".

A token the calling app had minted with a scope of its own answers it in
`Identity.Scope`, as it was given, and the encoder writes it. The store reads
nothing of it; it is the one that keeps it, so it bounds its length when the
token is minted. A store that keeps none leaves it empty, and the app reads an
empty scope; see [a token that reaches some of your
rows](permissions.md#a-token-that-reaches-some-of-your-rows).

Which credential the token is goes in `Identity.CredentialId`: the identifier
of the store's row for the key or the delegation, so that the calling app can
name it back — to end it, say. It is not a secret and must not be the token or
anything made from it. A store that leaves it empty is one the app reads no
credential from; see [which credential a call came
with](permissions.md#which-credential-a-call-came-with).

Whether the token is its person being signed in goes in `Identity.SignIn`: true for
what signing in at a terminal made, and false for a key somebody made for a script, or
where the store keeps no such fact. payday reads nothing of it. It is for the calling
app, whose handler reads it off the `Identity` that `auth.Remote` answers and may
serve a sign-in that names no method as its person, where a key that names none may
do nothing. It is not on the frame.

### It asks on every request

There is no cache, deliberately: a token revoked a second ago is refused on the
next call, which is the whole reason to carry an opaque one. A stream already
open is not asked about again ([limits](../limits.md#authentication)). A deployment that cannot pay a
round trip per request should wrap `auth.Remote` in a store where the window it
is accepting is written down — keyed by the token and never by who it names,
since two tokens of one person differ in what they allow and in their scope.

## Where sessions live

`authsession.MemStore` keeps them in the process. It is right for one replica
and **silently wrong** for two — a browser is signed in or out depending on
which one the load balancer picked, per request, with nothing in any log saying
so. It is the same trap `watch`'s memory broker carries.

A real store is a table with the key indexed, or a cache with one. Implement
four methods:

```go
type Store interface {
	Put(ctx context.Context, v Session) error                          // a new session
	Renew(ctx context.Context, key string, idle time.Time) error       // ErrNoSession if absent
	Get(ctx context.Context, key string) (Session, error)              // ErrNoSession if absent
	Del(ctx context.Context, key string) error
}
```

**`Renew` never makes a row.** It moves `Session.Idle` of a session that is
there and answers `ErrNoSession` for one that is not, in one step:

```sql
UPDATE session SET idle = $2 WHERE key = $1 -- no row changed is ErrNoSession
```

A request that read the session just before a sign-out deleted it goes on to
move its idle deadline. Written as an upsert, that would put the session back,
and a key that was signed out would work again. As an update it finds nothing,
and the request is refused as the next one would be.

A store may forget a session whenever it likes. Expiry is checked by the handler
regardless, so a cache with a TTL is a legitimate store and a table you never
sweep is too.

A store keeps `Session.CredentialId` as it keeps the rest; a table may make it
the row's identifier. `Mint` fills it with a fresh UUID when the session it is
given has none, and a sign-in that already knows its row sets it. It is what a
call made with the session carries as `frame.Frame.CredentialId`, so an app can
name "this session". It is never the key. A store that answers none is a
session the frame says nothing about.

payday ships no store on a table: the schema, what a row points at and what ending
one leaves behind are yours. What every such store does the same is three functions:

```go
row.Secret = authsession.Digest(v.Key)              // and looked up by the digest of the key asked for
row.Grant, err = authsession.MarshalGrant(v.Grant)  // and UnmarshalGrant on the way back
```

Keep the digest and never the key, and answer `Session.Key` with the key you were
asked for: the renewal is made by it. Keep `DateAuthenticated` as it came, since
nothing says it was lost until a method asks for [a recent
sign-in](fresh-authentication.md). A store that already keeps another digest signs
everybody out by changing to this one.

`authsession/storetest` is these rules as tests; run it against your store
([testing](testing.md#12-a-session-store-of-your-own)).

### Checking an open stream again

A stream carries its cookie once, as it opens, so a sign-out is not seen by one
that is open. `gate.Recheck`, in front of `auth.InterceptorStream`, asks again
every interval: the credential, the resolver, and the policy about the method. In
the app `pd new` writes the chain has it already, at a minute. It is given the
handler the calls are read by, whatever that is made of:

```go
s.Auth = auth.Seq(sessions.Handler(), auth.MTls())
```

**Being asked is not use.** `gate.Recheck` asks in a context that says so
(`auth.WithRecheck`), and a session's handler then checks everything it checks of a
call and does not renew the idle deadline, so a forgotten tab is signed out on time
while its stream is asked about every minute. The context goes through `auth.Seq`
and through a handler that wraps another. A handler of your own that writes when a
credential is used, a last use or a clock of its own, asks `auth.IsRecheck(ctx)`
first and does not.

A stream whose caller is refused ends with what a call made then would be
answered: `Unauthenticated` for a session that is gone or a holder who is not here
any more, and `PermissionDenied` for a method the grant or the policy now refuses.
A page then waits for a sign-in, or shows the refusal. A store, a resolver or a
policy that could not be asked ends nothing: the stream is asked about again at the
next interval, and the log says so once per stream. A session in the cookie
([below](#or-in-the-cookie)) has nothing on the server to revoke, so what is asked
again of it is its holder and the policy. What it costs and what it does not see is
in [the known limits](../limits.md#authentication).

To ask in an RPC of your own, `sessions.Recheck().Handle(stream.Context())`, which
does not renew either, answers the identity, which you resolve and hold to your
policy as usual.

For a cookie value already extracted, `sessions.Inspect(ctx, key)` returns the
live session and its existing clocks without a store write. Both methods refuse
expired or revoked sessions, and distinguish a store outage from a bad cookie.
They do not establish a new stream deadline or refresh an existing one.

New requests still use `Handler` or `Read`, which count as activity. A forgotten
tab checked every five minutes must still expire at its original idle deadline;
the server's check is not the person's activity. `Recheck` writes no response
cookie, so it also works after a stream's response headers have been sent.

### Or in the cookie

`authsession.NewSealed(key)` is a store with nothing to store: the session is
encrypted into the cookie under a key every replica holds, and reading it back
is opening it. The contract with the browser does not change — a key goes out
at sign-in and comes back on every call — only who makes the key does, which
is why it is a `Store` that also answers `Seal`.

```go
sessions := authsession.New(sealed)   // sealed, _ := authsession.NewSealed(key, older...)
```

What it gives up is the sentence the package comment leans on: nothing on the
server can end a sealed session before its clock does. `End` clears the cookie
in that browser and nothing else, and there is one clock rather than two,
since an idle deadline moves by being written back to a store. So it is right
for an app whose session is a **handle to something ended elsewhere** — a front
door holding a delegation an identity store can revoke — and wrong for one
where the session is the thing to revoke. The handle rides in `Session.Held`,
which every store either keeps or refuses with `ErrCannotHold`; `Sessions.Read`
is how the app gets it back from a cookie's value.

The first key seals and every key opens, which is rotation: put the new one
first, keep the old ones until what they sealed has expired, then drop them.

`authsession.SealedFrom` takes the keys as a configuration names them, each 32 bytes
in base64 (`openssl rand -base64 32`) or a reference to where that is kept:

```yaml
session:
  seal: ["${file:/run/secrets/session-new}", "${file:/run/secrets/session-old}"]
```

```go
sealed, err := authsession.SealedFrom(c.Session.Seal...)   // Seal []ref.String `yaml:"seal"`
```

The name of the key in the configuration is yours. The keys are read as the server
starts, so a rotation takes a restart.

## Serving over plain HTTP

The cookie is `Secure` and named `__Host-pd_session`, which a browser refuses to
store over `http://`. That is deliberate: a session cookie without `Secure` is
one anybody on the network can read and then be.

For a checkout:

```go
authsession.New(store, authsession.Insecure())
```

It logs a warning once per process and renames the cookie to `pd_session`, so a
deployment that left it on is visibly different rather than quietly weaker. A name
of your own loses its `__Host-` the same way: give `WithCookie` the name for TLS,
`__Host-app_session`, and add `Insecure()` where there is none.

## A page on another origin

Every `npm run dev` is one. Two things have to line up:

- **The server** names the origin, in `server.http.origins`. payday then sends
  `Access-Control-Allow-Credentials` for it. Write it as the browser sends it,
  `http://localhost:5173`, with no path and no `/` at the end. A server given
  anything else does not start, and the refusal says what to write. Nor does
  one given `*`: every page would be allowed to call with what cookie its
  visitor's browser sends, and to sign that visitor in.
- **The page** asks for it, on every call:

  ```js
  fetch(url, { credentials: "include" })
  ```

  A connect-es transport takes the same option. Leaving it out is a login that
  works in `curl` and does nothing in a browser, with no error anywhere.

Naming the origin is the whole of the decision. A page on it may send every
method payday's own handlers take -- `DELETE /session` among them -- and every
header payday's page package sends, and `web.Cors` allows `PUT`, `PATCH` and
`DELETE` on every route of the listener, so a route of your own beside
`/session` takes them from that page too. There is no second list to keep:
payday's tests hold the one it answers with to its handlers and to the page
package.

## CSRF

Three things, and none needs a token.

**An RPC** is served only when the request says it is one, in the
`Connect-Protocol-Version` header or in a content type of gRPC's or Connect's
own. A page on another origin may send neither without asking first: the browser
sends a preflight, and the server says yes only to an origin in
`server.http.origins`. A form cannot write either at all. So no other origin's
page makes a call with your user's cookie, whatever the cookie's attributes are,
and that is the rule RPCs rest on. A file upload is held the same way, by its
content type. (A method that declares `NO_SIDE_EFFECTS` is served by GET too,
and changes nothing.)

**Signing in** needs no cookie, so nothing about the cookie protects it: another
site's form could sign its visitor in as somebody else, who then reads what the
visitor writes. `Serve` refuses, with 403, a `POST` from a page that is neither
its own nor on an origin `server.http.origins` names, and `authoidc.Page` ties
its sign-in to the browser that began it. The origins are those that `web.Cors`
answers, so `Serve` mounted on `web.New`'s mux needs nothing said twice; mounted
anywhere else, put `web.Cors` in front of it for a page on another origin. Behind
a proxy that rewrites `Host`, a browser that sends no `Sec-Fetch-Site` -- any,
over plain HTTP -- needs the public origin named there too. A sign-in served as
an RPC is held as every RPC is.

**A route of your own** has the cookie's `SameSite=Lax` and nothing else: a
cross-site POST carries no cookie. A site is wider than an origin, though, and a
page on another host of your domain does send it. A route that matters asks for
what an RPC asks for -- `application/json`, or a header of its own -- and refuses
a request without it.

`Lax` still allows a top-level GET navigation, which is what keeps a link in an
email from landing somebody signed out, so a GET must change nothing. `Strict`
gives that up and buys little. `None`, for an app deliberately embedded
cross-site, leaves RPCs as they are and your own routes with nothing.

## Two clocks

```
DefaultIdle       30 minutes   how long an unused session survives
DefaultLifetime   12 hours     how long any session survives, used or not
```

The idle one moves forward as the session is used and never past the absolute
one. That is what makes a short idle window usable: somebody working does not
sign in again every half hour, and somebody who walked away is gone in one.

```go
authsession.New(store,
    authsession.WithIdle(15*time.Minute),
    authsession.WithLifetime(24*time.Hour))
```

`WithIdle(0)` turns the first one off, for a deployment that wants only the cap.

**Why both.** A sliding expiry alone is a stolen key that works for as long as
somebody keeps using it; the absolute cap is what closes that, and the pair is
the standard arrangement. An absolute-only session has to be long enough to be
usable, which makes ending one early a separate problem to solve -- and solving
it separately is how an app grows a push channel that becomes the only thing
between somebody leaving and their access ending.

**What it costs.** The idle deadline is a write, so it moves only once a session
is more than halfway to stale: at most one write per half-window per session,
and a deadline accurate to that half.

## Signing out

`DELETE /session` deletes the row and clears the cookie. Deleting the row is the
part that matters: the key is dead in every browser that had it, immediately,
which is the thing a self-contained token cannot do.

It answers 204 even when the store refuses, because the caller asked to be
signed out and the cookie is cleared either way — a 503 leaves somebody looking
at a page that says they are still signed in.

## A cookie the server has forgotten

A session that idled out, or was ended from the other side, leaves its cookie in
the browser, and the browser goes on presenting it. What that gets is not a dead
end. A method that asks nothing of the caller — `public`, which is what a
sign-in has to be and what "how do I sign in here" should be — is served as
nobody, exactly as it is to a browser carrying no cookie at all; and every
answer to the dead cookie, the refusals included, carries the header that clears
it. So the page learns how to sign in, does, and the browser stops carrying a
key nothing holds.

Where a method does ask who is calling, the answer is `Unauthenticated`, as it
was. A store that could not be asked is `Unavailable` wherever the call was
going, and clears nothing: the session may well still be there.

## What the endpoint answers

To a sign-in and a sign-out, 204 and no body. What a page needs about the person
is a request it should make, against the same server, behind the same wall. An
answer composed at sign-in is a second place that has to change when the app's
idea of a person does.

To a `GET`, which session the browser holds, and nothing about the person:

```json
{ "identity": "3fa6c1d9e0b24a17", "id": "<the actor>", "tenantId": "<who holds them>" }
```

401 when it holds none, with the cookie cleared when it holds one this server
has forgotten; 503 when the store cannot be asked. Why a page needs even this
much is the next section.

## A page signed in by cookie

A page keeps a store of what its caller may see, and names it by the
**credential** rather than by the person — the same holder with a narrowed
credential sees less, and keyed on the person the narrowed session would draw
the wide one's rows, from a mirror on disk after a reload. `identityOf` in
`@lesomnus/payday/store` is that argument at length.

A page signed in by cookie cannot read its credential. So the server says the
name: `identity` above is `authsession.IdentityOf(session)`, sixteen hex
characters of a SHA-256 of what the session lets its caller see — the actor, the
tenant, and the grant, each axis of it as a set — and never the key. A narrower
grant is a different name, as a narrower credential is. The same person signed
in again with the same grant is the **same** name, and that is the point of not
naming it by the key: a session that idles out, or that the next sign-in
replaces, would otherwise leave a store on disk that no later session opens —
the person's rows, and the writes they made offline and never sent. Named by
what it sees, their next sign-in opens it, sweeps it, and sends what was
waiting, as them.

`id` and `tenantId` are what the page asks its first question with, since the
sign-in answered nothing about the person:

```ts
const which = await (await fetch(`${addr}/session`, { credentials: 'include' })).json()
const me = await holders.get({ ref: { key: { case: 'id', value: parse(which.id).bytes } } })
const app = await open(transport, which.identity)
```

`pd new` writes this page as `ts/src/session.tsx`, beside `main.tsx`, which
holds a credential for `auth.Plain`; `index.html` points at the second until the
server serves sessions. Its transport carries no `authorization` header and
sends the cookie on every request (`credentials: "include"`), which a page on
another origin has to ask for.

## A call made for a store

The cookie is the browser's, so every tab sends whoever signed in last. A tab
still holding one person's store, after somebody else signed in in another,
would read the second person's rows into the first person's store and send the
writes it was keeping for the first as the second. So the store says which it
is: the query layer in `@lesomnus/payday` puts the identity on every call, in
`authsession.IdentityHeader` (`payday-identity`), and `Sessions.Handler` serves
such a call only as a session that identity names.

Anything else is refused as `ErrOtherIdentity`, which a caller sees as
`Unauthenticated`. It does not fall through to the next handler in the chain,
and it does not clear the cookie, which is alive and the browser's. A public
method is served as nobody, as it is to any credential that is refused, so a
page left behind can still sign in. A call that names no store is served as
before. `web.Cors` allows the header, so a page on another origin can send it.

A page reads `Unauthenticated` as its cue to ask `GET /session` again, and to
let go of the store when the answer is somebody else or nobody — and **not** to
forget it. A write the store was keeping is refused for the credential, not for
itself, so it waits; the person who made it signs in again, the same store
opens, and it goes. `session.tsx` does this, and forgets a store only when its
person signs out, saying so to every other tab over a `BroadcastChannel`.

A page of your own takes that part from `@lesomnus/payday/session`, in
`@lesomnus/payday` from 0.2.0:

```ts
import { caller } from '@lesomnus/payday/session'

// `which` asks `GET /session`, and answers null where it says 401.
const c = caller('acme', which)
const transport = createConnectTransport({ baseUrl, fetch: send, interceptors: [c.interceptor] })

async function boot() {
	c.drop() // nobody's store is drawn, until one is

	const session = await which()
	if (session === null) return askToSignIn()

	const app = await open(transport, session.identity)
	const held = c.hold(session.identity, (forget) => void leave(app, forget))

	// The button. The other tabs are told once the server has ended the session.
	const signOut = () => void send('/session', { method: 'DELETE' }).finally(held.out)
	draw(app, signOut)
}

async function leave(app: App, forget: boolean) {
	if (forget) void app.store.forget()
	await app.store.close()
	await boot()
}
```

A call refused `Unauthenticated` asks `which` once, however many are refused
together, and the callback is called with `false` when the answer is not the
identity held. A sign-out calls it with `true` here and in every tab that held
the same identity, and with `false` in a tab that held another's. It is called
once for each `hold`. `close()` rejects where the browser still holds what was
forgotten; `session.tsx` tells the person so.

## Going to an issuer by itself, once

A page that [signs in through an issuer](#signing-a-page-in-through-the-issuer)
can go there without being asked when it finds no session, and the issuer often
answers without a question. Going every time is a loop, when the issuer sends back somebody the
app then refuses. `signInMark`, in the same module, remembers that this browser
was signed in here, and is spent by one trip:

```ts
import { signInMark } from '@lesomnus/payday/session'

const mark = signInMark('acme')

if (session !== null) mark.set()
else if (mark.take()) location.assign('/oidc/login')
else drawTheButton()
```

Call `mark.forget()` before a sign-out is asked for, so that the page then stays
at its button. `mark.elsewhere(boot)` calls `boot` when another tab finds itself
signed in, and answers how to stop. The mark says nothing of who, and a browser
that refuses storage is one never signed in.

## Two cookies of the name

A browser holding a session cookie this server set and another of the same name
— one a sibling host set for the whole domain, or one left at another path —
sends both, in an order that is the browser's. All three readers of the cookie,
`Handler`, the `GET` and the `DELETE`, read it through `Sessions.KeyOf`, and two
of the name are no credential at all rather than whichever came first. A cookie
on the line that does not parse is skipped and hides nothing else.

The default name is `__Host-pd_session`, which no sibling host can set; a name
of your own (`WithCookie`) or `Insecure()`'s `pd_session` has no such guard.

## Mixing with other credentials

A deployment with a browser in front of it usually has services behind it:

```go
auth.Seq(sessions.Handler(), auth.MTls())
```

`Seq` takes the first handler that finds anything, and one that finds something
**wrong** — or that cannot tell — stops the search rather than falling through;
the rule is [permissions §4](permissions.md#4-who-is-asking). For a cookie that
means a request carrying none reaches the certificate, while one naming a
session that has expired, been signed out, or lives in a store that is down
does not — it is refused, or on a public method served as nobody, and either
way never as whoever the certificate says.

An app that also takes API tokens adds the third:

```go
auth.Seq(sessions.Handler(), auth.Bearer(auth.Remote(client)), auth.MTls())
```

Each reads a different place — a cookie, an `authorization` scheme, the peer's
certificate — so ordering decides only what happens to a request that carries
more than one, and a caller sending two has not decided what it is.

## See also

- [permissions.md](permissions.md) — what a caller may do once you know who they are
- [server.md](server.md) — the chain the handler goes in
- [`auth/authsession`](../../auth/authsession) — the package comment is the detail
- [`auth.Remote`](../../auth/remote.go) — the client half of `payday.TokenService`
