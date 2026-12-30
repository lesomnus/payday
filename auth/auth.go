// Package auth says who a caller is.
//
// It is two steps, kept apart because they change for different reasons. A
// [Handler] reads whatever the transport carries - a header, a certificate, a
// token - and says who the caller claims to be. A [Resolver] looks that claim
// up and answers with the frame the request is served in, or with nothing.
// What the second one hands back is what the request is served as, and it
// comes from the database rather than from the caller.
//
// Three handlers are written here, and they differ in one thing: where the
// name comes from.
//
//	Plain   the caller writes it in a header, and is believed
//	MTls    the certificate the connection was made with carries it
//	Bearer  the token carries nothing, and is exchanged for a name
//
// The first two read a name that is already there, so they are pure functions
// of the request. [Bearer] has to ask something, which is what makes it the
// interesting one: it can fail in a way the caller did not cause, and
// [ErrUnavailable] is how it says so.
//
// Two more live beside this package because they carry a dependency this one
// should not: `auth/authoidc` reads a token an external provider signed, and
// `auth/authsession` reads a cookie -- which is what a browser has, since it
// has nowhere safe to keep anything else.
//
// [Plain] believes whatever it is told, and is for development and for tests.
// It must not be reachable by anyone who is not already trusted to say the
// truth -- a deployment that serves it where anybody can reach it has no
// authentication at all, whatever else is configured.
//
// # What this package cannot name
//
// payday owns the schema and the app owns the Go types that come out of it, so
// the actor a credential names has no name here; see docs/schema.md. What is
// left is what this package talks in, and it is deliberately little: an
// [Identity] is a tenant alias, an actor alias, or an identifier, as text, and
// a [frame.Frame] is two identifiers, a grant, and a row that nothing here
// looks inside.
//
// That is also why the second step is an interface rather than a function.
// Looking an actor up is a query against the app's own generated servers, so
// the app writes it. What payday supplies is the shape of the question, the
// shape of the answer, and the interceptor that puts the answer where
// everything behind it can read it -- see [Resolver] and [Interceptor].
//
// # What a credential says, and what it does not
//
// Every handler here answers the same question -- who is this. What a caller
// may then do is the wall's, and whatever a deployment puts above it, and this
// package has nothing to say about it.
//
// What a credential *can* say is that it should be able to do less than the
// actor it names. A token meaning "john, but only for reading" needs somewhere
// to put the "only", and that is [frame.Grant]: a set of tenants and a set of
// methods, carried on the frame beside the actor and intersected with whatever
// the wall decides. It is an attenuation and never a widening -- a token that
// says "every tenant" held by somebody who may see one still sees one.
//
// Only [Bearer] can carry one, because only a token has anywhere to put one. A
// header and a certificate name somebody and stop, so [Plain] and [MTls]
// answer [frame.Whole] and say so.
//
// What issues such a token, and who decided what it should be narrowed to, is
// not here and should not be. [MemTokenStore] is a sample of the shape, and a
// real one is a table or an issuer.
//
// # What payday will and will not hand out
//
// It will not issue a credential **somebody else verifies**. A token with an
// issuer, a signing key and an audience is what an identity provider is, and
// there is no version of payday that is one.
//
// It will hand a browser a **handle to state this server keeps**, which is what
// `auth/authsession` does, and the difference is not a technicality: a session
// key is opaque, means nothing to anybody else, and is revoked by deleting a
// row. Nothing about it has to be believed, so nothing about it has to be
// signed.
//
// Checking the secret is the app's either way. payday has no name for the
// people in an app's schema, which is the same reason [Resolver] is an
// interface.
package auth

import (
	"context"
	"errors"
	"time"

	"github.com/lesomnus/payday/frame"
)

// ErrNoCredential is what a handler reports when the request carries nothing
// it knows how to read. It is not a refusal: the next handler is asked, and if
// none of them find anything the call is Unauthenticated.
//
// A credential that is there but wrong is a different thing entirely, and must
// be reported as itself so that it is not read as "nobody asked".
//
// It is a value of its own and no other package's: whatever a store, a driver
// or a connection fails with may be wrapped in what a handler answers, and none
// of them can fail with this. And it says nothing beside [ErrUnavailable],
// which is looked for first wherever either is read: an error that is both is a
// handler that could not answer, whoever the request turns out to be from.
var ErrNoCredential = errors.New("auth: the request carries no credential")

// ErrUnavailable is what a handler reports when it could not find out whether
// the credential is good -- the store it would have asked is not answering.
//
// It is a third answer, and it exists because a handler that has to look
// something up can fail in a way the caller did not cause. Told
// Unauthenticated, a caller throws away a token that is perfectly good and
// goes to get another one, from the thing that is already down. Told
// Unavailable, it waits.
//
// It does not fall through to the next handler either. Somebody presented a
// credential; serving them as whatever the next handler makes of them would be
// answering a question nobody asked, possibly as somebody else.
var ErrUnavailable = errors.New("auth: cannot say whether the credential is good")

// Identity is who a caller claims to be, before anything has been looked up.
//
// The actor is named by identifier or alias within a tenant. A trusted handler
// may also attach local authority and change notifications. The resolver still
// decides what those verified claims mean in this application.
type Identity struct {
	// Authority is the trusted credential store that vouched for this
	// identity, when the application needs different resolution rules for
	// configuration and directory identities. Handlers set it after verifying
	// the credential; it is never accepted from an incoming claim by payday.
	Authority string

	// Changed closes when this credential or the policy attached to it changes.
	// Streams end and must authenticate again. Nil means the store does not
	// provide change notifications. This is process-local and not serialized
	// by TokenService.
	Changed <-chan struct{}
	// Method is the handler that admitted the credential. It is a recording
	// and credential-policy hint, not proof of a human, MFA, or a direct call.
	// Trusted handlers set it; it is never accepted from a request header.
	Method string

	// DateAuthenticated is the last authentication time the verifier knows,
	// not token issuance, session creation or the last use of a credential.
	// Zero means unknown and cannot satisfy a freshness check. Handlers that
	// merely trust a name or check a long-lived key must not invent a time.
	DateAuthenticated time.Time

	// Tenant is the alias of whoever holds the actor, and Alias is the actor's
	// name within it. They come as a pair: an alias with no tenant names one
	// row in every tenant there is, which is nobody in particular.
	Tenant string
	Alias  string

	// Id is the identifier the credential named, when it named one directly,
	// written the way [pdid.Id.String] writes one -- and empty when the
	// credential gave an alias instead. For local identities this must be a
	// string [pdid.Parse] can read: [ParseName] parses before it writes, and a
	// [TokenStore] that hands out local identifiers owes the same.
	//
	// An external directory can instead supply its opaque subject when
	// Authority identifies that verified directory. An authority-aware
	// Resolver maps the (Authority, Id) pair to a local actor before building
	// the frame; it must not parse that external subject as a payday ID.
	//
	// Text like the rest, and this is the one field where that costs
	// something: it was parsed here and whatever resolves it parses it again.
	// It is kept anyway, because what a resolver does with it is build a query
	// -- against a UUID column, against a request field of bytes -- so the
	// parsed value is not the shape either end holds, and one currency for the
	// three ways a credential can name somebody is worth more than the one
	// call it would save.
	Id string

	// TenantId is the tenant the credential said holds the actor, when it said
	// so by identifier, and empty otherwise -- which is nearly always. It is
	// [Identity.Tenant]'s other half, the way [Identity.Id] is [Identity.Alias]'s.
	//
	// Nothing resolves anybody with it. It is a **claim to be disagreed with**:
	// a resolver reads the row and knows which tenant really holds the actor,
	// and [Interceptor] refuses the call when the two differ. So a credential
	// cannot move an actor between tenants by saying it has moved, and one that
	// is merely out of date is refused rather than served under the tenant it
	// used to be in.
	//
	// That is why it is separate from Tenant rather than sharing it. A resolver
	// asked about `@acme/admin` looks up both halves together, so the alias is
	// checked by being used. An identifier resolves on its own and the tenant
	// beside it would never be read -- which is exactly the credential a device
	// certificate is, and exactly the check its issuer meant to be making.
	TenantId string

	// Grant is what this credential allows, which is at most what the actor it
	// names allows. A handler that reads a credential with nowhere to carry an
	// attenuation answers [frame.Whole]; see [frame.Grant].
	Grant frame.Grant

	// DateExpired is when this credential stops working, and the zero time is
	// one that does not. Only a [TokenStore] fills it: a header and a
	// certificate have nowhere to carry an expiry.
	//
	// It is here rather than being the store's private business because the
	// interceptor holds a caller to it, whether or not the store did: a call
	// or a stream whose credential has expired is refused as it begins, and a
	// **stream** needs it besides. A unary call carries its credential every
	// time and is refused at the next one; a stream reads it once, at the
	// handshake, and without this would go on being served for as long as it
	// stays open -- which for a Watch is until somebody hangs up. See
	// [Identity.Valid] and the note on cutting a stream in [InterceptorStream].
	DateExpired time.Time

	// Scope is the app's own word about this token, given when it was minted
	// and answered back as it was given; empty is a token that carries none.
	// Only a [TokenStore] fills it, as it does DateExpired: a header and a
	// certificate have nowhere to carry one.
	//
	// payday does not read it. The interceptor puts it on the frame, where a
	// handler reads it as [frame.Frame.TokenScope], and nothing in between
	// narrows by it or compares it: what it names is a row of the app's, and
	// only the app can apply that. It is beside the Grant rather than an axis
	// of it for that reason -- an axis is something payday applies on the
	// app's behalf. See `payday.TokenIntrospectResponse.scope`.
	//
	// It is the token's and not the actor's, so it is put on the frame the
	// call is served with, as the Grant is, and not on the one the [Resolver]
	// answered: a resolver that keeps frames by actor would otherwise hand
	// one token's to the next token of the same person.
	Scope string

	// CredentialId is which credential this is: the identifier of the row the
	// store keeps it as -- a key, a delegation, a session -- and nil for a
	// store that does not say or a credential that has no row, a header or a
	// certificate. A [TokenStore] fills it, and `authsession` with the
	// session's (`authsession.Session.CredentialId`).
	//
	// payday does not read it. The interceptor puts it on the frame, where a
	// handler reads it as [frame.Frame.CredentialId], for Scope's reason and
	// in Scope's way: it is the credential's and not the actor's. See
	// `payday.TokenIntrospectResponse.credential_id`.
	//
	// Not a secret: it names a row and opens nothing. A store fills it with an
	// identifier of its own, never with the token or anything a token could
	// be made from.
	CredentialId []byte

	// SignIn says that this credential is its person being signed in, as at a
	// terminal, and not a key made to be used without them. Only a
	// [TokenStore] fills it, with what it keeps of the token: a header and a
	// certificate have nowhere to carry it, and it is never accepted from a
	// request. False is a store that does not say as well as one that says no.
	// A session leaves it false: its Method says what it is.
	//
	// payday does not read it, and narrows and allows nothing by it. It is for
	// the app's [Handler] or [Resolver], which may serve a sign-in whose Grant
	// names no method as its person, where a key that names none is nobody's
	// leave to do anything. It is not on the frame, as Scope and CredentialId
	// are, because it is about how the credential is admitted and not about
	// what the call then does. See `payday.TokenIntrospectResponse.sign_in`.
	SignIn bool
}

// Authentication returns the verified facts that travel with this party.
func (v Identity) Authentication() frame.Authentication {
	return frame.Authentication{Method: v.Method, Date: v.DateAuthenticated}
}

// Valid reports whether this credential is still good at `at`.
//
// An identity with no expiry is always good, which is what a header and a
// certificate are: neither has anywhere to carry one, and a certificate's own
// expiry is the transport's business rather than this package's.
//
// The interceptor asks it of every call and every stream as it begins. A stream
// carries its credential once, at the handshake, and is cut when it stops being
// good; see [InterceptorStream].
func (v Identity) Valid(at time.Time) bool {
	return v.DateExpired.IsZero() || at.Before(v.DateExpired)
}

// NamesNobody reports whether this identity says who the caller is at all.
//
// A tenant on its own does not: it says which tenant an alias would have been
// read under, and there is no alias.
func (v Identity) NamesNobody() bool { return v.Id == "" && v.Alias == "" }

// Handler reads a claim out of the context a call is served with.
type Handler interface {
	// Handle returns who the caller claims to be. It wraps
	// [ErrNoCredential] if the request carries nothing it can read.
	//
	// Any other error is a refusal, and its words are for the log. What the
	// caller is told is the [Refusal] it wraps, or one sentence of the
	// interceptor's when it wraps none; and a gRPC status that refuses the
	// caller, which is an answer to them already and is given as it is. So a
	// status another server answered with is not one to return.
	Handle(ctx context.Context) (Identity, error)
}

type HandlerFunc func(ctx context.Context) (Identity, error)

func (f HandlerFunc) Handle(ctx context.Context) (Identity, error) {
	return f(ctx)
}

// Seq asks each handler in turn and takes the first claim any of them finds. A
// handler that finds nothing is passed over; one that finds something wrong,
// or that cannot tell, stops the search.
//
// That is what makes a fallback safe. `Seq(Bearer(store), MTls())` means "the
// token if there is one, otherwise the certificate" -- not "the token, and if
// anything at all goes wrong, the certificate". A token that is expired, or
// one this server cannot check right now, must not quietly become a different
// caller with different authority.
func Seq(hs ...Handler) Handler {
	return HandlerFunc(func(ctx context.Context) (Identity, error) {
		for _, h := range hs {
			v, err := h.Handle(ctx)
			if err == nil {
				return v, nil
			}
			if !saidNothing(err) {
				return Identity{}, err
			}
		}

		return Identity{}, ErrNoCredential
	})
}

// saidNothing reports whether an error means that nobody was named, which is
// the one failure anything after it may go on from: the next handler is asked,
// or a public method is served. [ErrUnavailable] is asked for first, since
// "could not find out" is never "nobody asked", whatever else the error wraps.
func saidNothing(err error) bool {
	return !errors.Is(err, ErrUnavailable) && errors.Is(err, ErrNoCredential)
}

// Resolver turns a claim into the frame the request is served in. **The app
// implements it**, and it is the seam this package is arranged around.
//
// It cannot be written here. Answering "who is @acme/admin" is a query against
// the app's own generated servers, whose types payday cannot name, and there is
// no type parameter that fixes that -- see docs/schema.md, "It is a contract,
// not a Go type". So payday says what the question is and what the answer must
// hold, the app says how to find it, and [Interceptor] is what joins them.
//
// What the frame must carry:
//
//   - [frame.Frame.Actor] and [frame.Frame.Tenant], which is the whole reason
//     for asking for a persistent actor. They come from the app's trusted
//     directory, not an unverified claim. A configuration principal may have
//     no rows: its resolver sets Name and TenantName instead, leaves missing
//     identifiers Nil, and its app must refuse writes requiring those rows.
//   - [frame.Frame.Row], if the app has a policy that wants the row it read.
//     Nothing in payday looks inside it.
//
// What it must not bother with is [frame.Frame.Grant]: what a credential
// allows was read out of the credential, and [Interceptor] puts it on the
// frame itself. A resolver cannot widen a credential by answering with
// [frame.Whole], and cannot break one by forgetting.
//
// [frame.Frame.Scope] is nobody's business here either. It is the meet of what
// the actor may see with what the grant allows, and it is worked out by
// whatever holds the rules about who may see whom, which runs after this.
type Resolver interface {
	// Resolve returns the frame the identity is served in, or an error
	// wrapping [ErrNoCredential] if there is no such actor. A caller that
	// names somebody who does not exist is no better off than one that named
	// nobody.
	//
	// A store that could not be reached wraps [ErrUnavailable], for the reason
	// written there: it is not the caller's fault and they must not be sent to
	// fetch a new credential over it.
	//
	// A gRPC status that refuses the caller is given to them as it is. Of any
	// other error the caller is told that this server could not say who they
	// are, and the log is told the error.
	Resolve(ctx context.Context, id Identity) (*frame.Frame, error)
}

type ResolverFunc func(ctx context.Context, id Identity) (*frame.Frame, error)

func (f ResolverFunc) Resolve(ctx context.Context, id Identity) (*frame.Frame, error) {
	return f(ctx, id)
}

// Provider puts a credential into the context of an outgoing call, which is
// the other half of a [Handler]. It is what a client of this app, or this app
// calling another one, uses.
type Provider interface {
	Provide(ctx context.Context) context.Context
}

type ProviderFunc func(ctx context.Context) context.Context

func (f ProviderFunc) Provide(ctx context.Context) context.Context {
	return f(ctx)
}
