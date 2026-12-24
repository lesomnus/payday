# Accepting an SSO access token

An API should require an access token intended for that API. An OIDC ID token
is the sign-in client's proof of authentication and should not substitute for
an API credential. `authoidc.New` holds a token to the
[RFC 9068 profile](https://www.rfc-editor.org/rfc/rfc9068.html#section-4), and so
refuses an ID token, unless its `Config` says otherwise:

```go
const resource = "jobs-api"
h, err := authoidc.New(ctx, authoidc.Config{
    Issuer: "https://sso.example.com",
    Audience: resource,
    Claims: func(ctx context.Context, token *oidc.IDToken) (auth.Identity, error) {
        c, err := authoidc.ReadAccess(token, resource)
        if err != nil {
            return auth.Identity{}, err
        }
        var actions []string
        for _, scope := range c.Scope {
            switch scope {
            case "jobs.read":
                actions = append(actions, "/app.JobService/Get", "/app.JobService/List")
            case "jobs.approve":
                actions = append(actions, "/app.JobService/Approve")
            }
        }
        return auth.Identity{
            Authority: "company-sso",
            Id: c.Subject,
            Grant: frame.Whole().To(actions...),
        }, nil
    },
})
if err != nil {
    return err
}
```

The handler verifies the signature, issuer, audience and validity window, then
requires protected `typ` equal to `at+jwt` or `application/at+jwt`, a nonempty
subject, client ID and token ID, and numeric issuance and expiry dates. The
claims mapper runs only after those checks. `ReadAccess` exposes `ClientId`,
`Subject`, `Audience`, `Scope`, `Id` (`jti`), `DateIssued`, `DateExpired` and
`DateAuthenticated`. It accepts a verified token, not an untrusted JWT string.
`Scope` is read from an optional space-separated `scope` string, or, when the
token has no `scope`, from an `scp` array of strings, which is what Hydra
writes; any other form of either is refused. Its meaning remains yours. An
unrecognized scope in the example grants no operation. The holder's policy and
tenant wall still apply even to an operation the token permits.

The identity ends when the token does. A mapper may answer an earlier
`DateExpired`, and a later one is read as the token's.

For a static or custom key set, use
`authoidc.AccessVerifier(verifier, resource, mapper)`. The supplied verifier must
check issuer, signature and expiry; the wrapper also requires the resource
audience. An issuer whose access tokens are this profile but typed `JWT` is the
next section.

An endpoint that is meant to be called with OIDC ID tokens says
`AcceptIdToken: true`, or uses `authoidc.Verifier` over a key set of its own.
Either takes whatever the issuer signed for the audience and asks for nothing
else of the profile. Any other proprietary access-token profile needs an
explicit mapper and validation for that profile; accepting ID tokens is not
equivalent protection.

## An issuer that does not type its access tokens

Ory Hydra signs its JWT access tokens with protected `typ` `JWT`, the same as
its ID tokens, and no setting changes it. The default refuses all of
them. Say so with `UntypedAccessToken`:

```go
h, err := authoidc.New(ctx, authoidc.Config{
    Issuer: "https://hydra.example.com",
    Audience: "urn:example:jobs:api",
    UntypedAccessToken: true,
    Claims: mapper,
})
```

For a static or custom key set it is
`authoidc.UntypedAccessVerifier(verifier, resource, mapper)`. Beside
`AcceptIdToken` it is a configuration error.

A token typed `at+jwt` or `application/at+jwt` is checked as before. A token
typed `JWT` -- exactly that; `jwt`, a missing type and any other type stay
refused -- is held to everything else above, and is refused besides when its
`aud` contains its own `client_id`, or it carries `nonce` or `at_hash`.

This departs from [RFC 9068 §4](https://www.rfc-editor.org/rfc/rfc9068.html#section-4),
which requires the type. What separates the two kinds of token instead is the
audience, as [RFC 8725 §3.12](https://www.rfc-editor.org/rfc/rfc8725.html#section-3.12)
allows: an ID token's `aud` is the client it was issued to, and an access
token's is the API. That holds only if your deployment keeps it true:

- **The API's audience is no client's id at that issuer.** Use an identifier
  such as `urn:example:jobs:api`, registered as an audience on the clients
  that call the API, and never the id your page or terminal signs in as. If a
  client were called what the API is, its ID tokens would be the API's.
- **The login and consent app is trusted.** Hydra copies the claims it is
  given into the ID token; one that wrote a misleading `aud` or `client_id`
  there could make an ID token look like an access token.

Hydra writes the scopes as an `scp` array and no `scope` by default, and
`ReadAccess` reads it. It writes no `auth_time` in access tokens, so
`DateAuthenticated` is zero, and [a recent sign-in](fresh-authentication.md)
cannot be required from the access token alone.

## Beside opaque keys of your own

An app that also issues keys -- to a script, a device -- is sent both kinds as
`Authorization: Bearer`. The handler of `authoidc.New` refuses every bearer it
cannot verify, so a key would never reach the handler after it. `OnlyJwt` lets
through what is no JWT:

```go
chain := auth.Seq(authoidc.OnlyJwt(h), auth.Bearer(keys))
```

A bearer that is not three dot-separated parts is no credential to `h`, and the
next handler reads it. One that is three parts and does not verify is refused
there, as it is without `OnlyJwt`, and does not fall through.

- **Keep a handler that reads bearers after it.** Followed by `auth.MTls()`
  alone, an opaque token is refused by nobody, and its caller is served as their
  certificate.
- **Your keys never have exactly two dots**, or they are read as JWTs.
- **An issuer whose access tokens are opaque is not served by this.** Such a
  token has to be asked about, which is [`auth.Remote`'s
  job](signing-in.md#accepting-a-token-another-server-issued) for an issuer that
  speaks `payday.TokenService`, and a `TokenStore` of your own for any other.

## Start during an issuer outage and follow key rotation

Reuse one handler for the server's lifetime. `New` discovers the issuer at
startup by default; JWKS is fetched when the first token needs a key. Set
`Lazy: true` to defer discovery too, so public routes or another authentication
method can serve during an issuer outage:

```go
h, err := authoidc.New(ctx, authoidc.Config{
    Issuer: "https://sso.example.com",
    Audience: resource,
    Lazy: true,
    RefreshInterval: time.Minute,
    Claims: directoryClaims, // your mapper from the previous example
})
```

The default interval is one minute. Remote discovery and JWKS responses,
including failures, are reused during that interval; simultaneous misses share
one fetch. Random `kid` values and bad signatures under a known `kid` cannot
cause a remote fetch for every request. Known cached keys continue to verify
valid tokens during an outage. A newly published signing key can take up to the
interval to be fetched after the previous attempt, so publish replacement keys
before issuing tokens that need them. This is a refresh limit, not a token
revocation mechanism or a maximum age for already cached signing keys.

With lazy discovery, a request carrying no Bearer credential does not contact
the issuer. An unavailable discovery endpoint returns `auth.ErrUnavailable`
for token-bearing calls and can be retried after the interval.

**A signing key that could not be fetched is the same answer**, whichever way
discovery is done: the caller is told `Unavailable`, and not that its token is
bad, which would send it for another to the issuer that is down. That holds
however the fetch failed -- the issuer not reached, a status other than 200, a
document that is not a key set -- and for as long as the failure is reused,
which is the interval. What is fetched for is a key: a token that a key already
in hand verifies is served through the outage, and one that none does, for a
`kid` not seen before or a signature that does not fit, cannot be told from one
under a key the issuer has just rotated to, and is `Unavailable` until the
issuer answers. What failed is on the log.

Canceling one
caller does not cancel shared discovery for others. `oidc.ClientContext` still
selects your HTTP client; payday copies it, preserves its settings, and supplies
a ten-second timeout only when it had none. `Verifier`/`AccessVerifier` with a
caller-supplied key set retain that key set's own fetching policy, and a fetch
of its that fails reads as a token that does not verify; these limits, and that
answer, belong to `New`.

## Map a directory subject to the local holder

`Authority` is a trusted namespace chosen in the verified claims mapper. Keep
it stable for an issuer, such as `company-sso`; do not copy a request header or
an arbitrary token claim into it. `Id` is the directory's original opaque
subject, which need not be a payday ID. Your `auth.Resolver` looks up the pair
`(Authority, Id)` in your directory-link table and resolves the resulting local
Holder through your ordinary holder resolver. Only that local actor and its
tenant enter `frame.Frame`. Two issuers can use the same subject text without
naming the same person.

The default `authoidc.Subject` assumes the issuer already uses this app's own
IDs. Use the explicit mapper above for an external directory. Never derive a
local payday ID by parsing or hashing an arbitrary external subject. A token
with an empty or absent `sub` is refused even with a custom mapper, and does not
fall through to another handler in `auth.Seq`.

## Approval, devices and refresh

- A person approves a Job: map the external subject to their Holder, apply the
  local approver policy, and require [a recent sign-in](fresh-authentication.md).
  `auth_time` is preserved as `DateAuthenticated`; missing evidence stays zero.
- A Robot uses client credentials: `ClientId` names the OAuth client and `sub`
  can name a service account. Map it to a local machine identity. Neither a
  client ID nor a scope establishes that a human approved anything.
- A refreshed token carries a new `iat` but an older `auth_time`: its validity
  can continue while an approval still requires another sign-in. Issuance is
  not substituted for authentication time.
