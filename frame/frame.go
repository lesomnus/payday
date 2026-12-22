// Package frame carries who a request is from.
//
// A frame is put into the context once, by whatever authenticated the caller,
// and read from it by whatever has to decide what the caller may do or see. A
// context without one is a request nobody has vouched for.
//
// # It holds identifiers, not rows
//
// Almost everything that reads a frame wants an identifier: the wall narrows a
// query by tenant, the trail stamps who acted, a rate limit counts against
// somebody. The row itself is wanted in exactly one place -- an app's own
// policy, which knows its own types -- so that is the one thing carried
// untyped.
//
// The alternative is a type parameter, and it does not stay in one place: a
// generic Frame makes every function that touches one generic too, all the way
// out to the interceptors. Two identifiers and a [proto.Message] cost a type
// assertion in the one spot that needs the row, and nothing anywhere else.
//
// # A call an account makes as itself
//
// In an app whose holders are memberships of accounts an identity provider
// keeps (payday#184), a call is ordinarily served as one membership: the
// holder in [Frame.Actor], its tenant in [Frame.Tenant], and the account it is
// a membership of in [Frame.Account]. A few methods are called by the account
// itself, outside any tenant -- what it asks before it is anybody's member --
// and [OfAccount] is their frame: the account where a holder would be, and no
// tenant. It sees nothing until the layer serving it says what it reads, and
// it may be of no method but the ones it was made for; see [OfAccount].
//
// # One app's
//
// Two payday apps can share a process (`docs/guide/packages.md` §3), and both
// read this one type out of a context. So a frame says which app it is of
// ([Frame.App]): the chain that makes it records the app it serves, and an
// app's generated stacks read a frame of another app as no frame ([For]).
// [From] answers whatever frame the context holds; behind an app's stacks
// that is the app's own or none, and code that can be reached with another
// app's context without passing through them reads with [Of].
//
// What else a call carries for the app serving it -- its access record's
// call, its reason, what it wrote -- is one app's in the same way: the chain
// says which app serves the call ([Serving]), and those stacks read a call
// another app serves with none of it ([For], [OfTheCall]).
package frame

import (
	"context"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/lesomnus/payday/pdid"
)

type key struct{}

// Frame is what is known about a request other than what it asks for.
type Frame struct {
	// Authentication records how and when Actor authenticated. It is evidence
	// supplied by trusted authentication code, never additional authority.
	// In a represented call these are the person's facts; Caller carries the
	// device's. An unknown time remains zero.
	Authentication Authentication

	// Actor is who the request is from, by identifier. A verified configuration
	// principal can have no persistent actor; then Actor is Nil and Name
	// identifies it. Applications must require a persistent actor for writes
	// that record an owner or an audit identity.
	Actor pdid.Id

	// Tenant is who the actor is held by.
	Tenant pdid.Id

	// Name and TenantName are trusted names established by the resolver, never
	// unverified request headers. They let configuration principals be logged,
	// rate limited and authorized without manufacturing database identifiers.
	Name       string
	TenantName string

	// Row is the actor as it was read, for whatever knows what kind of thing
	// that is. It is nil for a request that has an identifier and nothing
	// else, which is what a credential naming somebody who was not loaded
	// looks like.
	//
	// An app that consults it type-asserts, and owns both sides of that.
	Row proto.Message

	// Grant is what the credential the caller came with allows, which is at
	// most what the Actor allows. See [Grant].
	Grant Grant

	// Scope is which tenants this request may see: what the Actor may see, met
	// with what the Grant allows of it.
	//
	// It is worked out once, in front, and read from here by everything after
	// rather than asked again -- the hooks that narrow a query run once per
	// *query* and a request makes several, so a scope computed there would
	// consult whatever answers it several times for one call.
	//
	// The zero value sees nothing, so a frame built by hand that says nothing
	// about this is a frame that reads no rows.
	Scope Tenants

	// Account is the account the caller signed in as, in an app whose holders
	// are memberships of accounts an identity provider keeps (payday#184), and
	// Nil in every other.
	//
	// A call served as one of the account's memberships holds the membership in
	// [Frame.Actor] and the account here, so that a layer can tell which
	// account a membership's call came from without reading the holder again.
	// A call the account makes as itself ([OfAccount]) holds the account here
	// and in [Frame.Actor] both, and no tenant.
	Account pdid.Id

	// Caller is the verified device or agent whose credential admitted this
	// call, when Actor is a person it represents. Nil is a direct call.
	// Only trusted authentication/resolution code sets this; a header naming
	// a person is not proof that the caller may represent them.
	Caller *Principal

	// Delegated says Caller acts by a delegation the app's verifier held this
	// call to, rather than as a party with authority of its own: the gate and
	// the wall ask Actor alone. Caller is still who made the call, and the
	// trail says so. Unset, both are asked.
	//
	// Both parties are asked by default because a station is two questions --
	// what the device may do and what the person at it is qualified for -- and
	// neither answer stands in for the other. An agent holding a delegation
	// is one: it acts for the person within what the delegation names, and is
	// deliberately given nothing of its own, so that its key alone opens
	// nothing. Asked as a party, it would have to be bound everything its
	// people do through it, which is the authority the design kept from it.
	// What bounds it instead is the verifier and what it says the delegation
	// covers ([Frame.Covers]), which every method decided for the call is held
	// to; this is a claim about that verifier, so only it, or whatever builds
	// the frame in its place, sets this.
	//
	// The credential's grant still narrows a delegated call, and a method
	// marked direct is still refused to it: neither is a question asked of
	// the caller as a party.
	//
	// It means nothing without a Caller, and a resolver that answers with one
	// set and no Caller is refused where its answer is first read (`auth`).
	Delegated bool

	// Covers is which methods the delegation a [Frame.Delegated] caller acts
	// by covers, by the names gRPC knows them by. Nil covers nothing.
	//
	// It is the one list a delegated call is held to (`gate.Covered`), asked
	// of every method `gate.Decide` decides: the one gRPC dispatched, and the
	// per-type reads of `ResourceService/Watch` and `ResourceService/Search`,
	// each held to the `Get` or `List` it stands for (`resource.Guard`). A
	// method it does not cover is refused, PermissionDenied. It is not asked
	// of a frame that is not delegated, whose two parties the gate asks for
	// every read.
	//
	// Nil covers nothing: a verifier that said nothing has not said
	// everything its person may do. The verifier sets it, from the delegation's own
	// list; the composed frame is built from the verifier's (`auth.Represent`),
	// so a value on the credential holder's frame is not carried onto it.
	//
	// A function and not a set, as what [OfAccount] is given is one: a frame
	// is copied by value at every step that narrows it and kept by whoever
	// caches one, and a function is copied as a reference to the delegation's
	// own answer, where a map would be one more thing every copy shares and
	// anybody holding one could write to. Frames are not compared by value
	// anywhere -- one already holds a function -- so it costs nothing there.
	// A delegation that lists patterns answers with [Covers], as a grant does.
	Covers func(method string) bool

	// Presence names the app-verified presence or delegation under which the
	// call was made. It is a reference, never a bearer token or other secret.
	// Queued calls keep their original reference across an operator change.
	Presence string

	// PresenceExpires bounds a represented call, and PresenceChanged closes when
	// its app-owned presence is revoked. The verifier sets these; queued writes
	// may receive a new acceptance deadline under an explicit late-write policy.
	PresenceExpires time.Time
	PresenceChanged <-chan struct{}

	// asAccount says this is a call an account makes as itself. Only
	// [OfAccount] sets it, so no frame written out field by field is one, and
	// a frame that is one stays one through every copy.
	asAccount bool

	// calls is which methods a call framed as an account may be of; see
	// [OfAccount].
	calls func(method string) bool

	// tokenScope is the app's own word about the token this call came with;
	// see [Frame.TokenScope]. Unexported, unlike Grant, because nothing but
	// `auth` has a reason to set it and a field anybody may set is one a
	// resolver sets by mistake -- from a frame it keeps by actor, which is
	// another token's. A copy of a frame keeps it, as it keeps the rest.
	tokenScope string

	// credentialId is which credential this call came with; see
	// [Frame.CredentialId]. Unexported for tokenScope's reason, and a string
	// rather than bytes so that the copies of a frame share nothing anybody
	// could write to.
	credentialId string

	// app is the app this frame is of; see [Frame.App]. Unexported for
	// tokenScope's reason: `auth` sets it as it makes the frame, and generated
	// code as it reads one, and a resolver that set it would be saying which
	// app it serves -- which it does not know.
	app string
}

// CredentialId is which credential this call came with, as whatever keeps it
// answered (`payday.TokenIntrospectResponse.credential_id`): the identifier of
// its row for the key, the delegation, the session -- what the app names back
// to the store to end it, say. Nil is a credential whose store did not say,
// or one that has no row: a header, a certificate.
//
// payday does not read it and compares it with nothing; what it identifies is
// the store's. It is not a secret: it names a row and opens nothing.
//
// In a represented call ([Frame.Caller] set) it is the credential the caller
// presented -- the device's, the agent's -- since that is what admitted the
// call; the person's side of it is [Frame.Presence].
//
// It is the credential's and not the actor's, as [Frame.TokenScope] is: two
// keys of one person answer two, so whatever an app keeps by [Frame.Actor]
// must not keep this.
//
// The answer is a copy, and may be written to.
func (f *Frame) CredentialId() []byte {
	if f == nil || f.credentialId == "" {
		return nil
	}

	return []byte(f.credentialId)
}

// WithCredentialId answers with this frame carrying `id` as its credential's;
// see [Frame.CredentialId]. `auth` calls it with what the credential said,
// over whatever the resolver answered, so a resolver that calls it changes
// nothing; a test or an in-process caller calls it to frame a call as a
// credential's. `id` is copied.
func (f *Frame) WithCredentialId(id []byte) *Frame {
	v := *f
	v.credentialId = string(id)

	return &v
}

// App is the app this frame is of, by its proto package (the name
// `pdcmd.NewIn` takes), and empty for a frame no authentication chain made: one
// built by hand, which every app reads as it is ([For]).
//
// It is what keeps two payday apps in one process from reading each other's
// frames (`docs/guide/packages.md` §3). The authentication chain records the
// app it serves on every frame it makes (`auth.Interceptor`), and an app's
// generated servers read a frame of another app as no frame ([For]). A frame
// copied by any With method keeps it, as it keeps the rest.
func (f *Frame) App() string {
	if f == nil {
		return ""
	}

	return f.app
}

// WithApp answers with this frame saying it is of `app`; see [Frame.App].
// `auth` calls it as it makes a frame, and `gate` and [Narrow] for the
// caller's frame of a represented call, which is of the app its person's is.
// A test, or app code that builds a frame by hand, has no need to: a frame
// with none is read as it is ([For]).
func (f *Frame) WithApp(app string) *Frame {
	v := *f
	v.app = app

	return &v
}

// For answers with `ctx` as the servers of `app` read it, which is what every
// stack an app's generated code builds is entered with:
//
//   - a frame of `app` is left as it is, and so is a context with no frame;
//   - a frame of **another app** is taken off ([Without]): what that app's
//     authentication made is nothing this one vouched for, however much its
//     identifiers look like this app's own;
//   - a frame of **no app** -- one built by hand, by a test or by app code,
//     rather than by an authentication chain -- is left as it is, and read as
//     it always was. What was built by hand was built on purpose, by code
//     that holds the servers it hands it to; taking it off would not be
//     safer, since a server called by nobody is the deployment's own door
//     wherever the wall is not installed. Nor is it given `app`: that would
//     be another frame on every call, and what is kept by frame -- `seen`'s
//     answers within a transaction -- would be asked again on each.
//
// And what else is one app's call goes with it: a call **another app serves**
// ([Serving]) is read here with none of the values [OfTheCall] names -- its
// access record's call, its reason, what it wrote -- whatever its frame, and
// as served by no app. Those are that app's, put there by its chain and its
// layers for its own to read. A call no chain served is read as it is, as a
// frame of no app is.
//
// Two instances of one app share its name, and read each other's frames as
// they always have.
func For(ctx context.Context, app string) context.Context {
	f, ok := From(ctx)
	switch s := servedBy(ctx); {
	case ok && f != nil && f.app != "" && f.app != app:
		return Without(ctx)
	case s != "" && s != app:
		return taken{ctx, false}
	default:
		return ctx
	}
}

// Of is [From] as the servers of `app` read it; see [For]. It is for code of
// an app's own that can be entered with another app's context without
// passing through that app's generated servers -- a service written by hand,
// handed to the other app -- and is not needed anywhere behind them. Such code
// that goes on to write through the app's own sink, rather than its stacks,
// enters it with [For] instead, which takes off the rest of the other app's
// call too.
func Of(ctx context.Context, app string) (*Frame, bool) {
	return From(For(ctx, app))
}

// TokenScope is the app's own word about the token this call came with: what
// the app had its identity store keep when the token was minted, answered back
// by the store as it was given (`payday.TokenIntrospectResponse.scope`). Empty
// is a token that carries none, or a call that came with no token at all -- a
// header, a certificate or a session carries none.
//
// payday does not read it, and nothing payday generates narrows by it: what it
// names is the app's -- the identifier of a row that lists what the token
// reaches, say -- so the app's own scope or handler is what applies it. The
// [Grant] is the part of a credential payday applies.
//
// It is the token's and not the actor's. Two tokens of one person carry two,
// so whatever an app keeps by [Frame.Actor] -- what a person may see, worked
// out once and kept a while -- must not keep this, nor an answer that depends
// on it.
func (f *Frame) TokenScope() string {
	if f == nil {
		return ""
	}

	return f.tokenScope
}

// WithTokenScope answers with this frame carrying `scope` as its token's; see
// [Frame.TokenScope]. `auth` calls it with what the credential said, over
// whatever the resolver answered, so a resolver that calls it changes nothing;
// a test or an in-process caller calls it to frame a call as a token's.
func (f *Frame) WithTokenScope(scope string) *Frame {
	v := *f
	v.tokenScope = scope

	return &v
}

// Principal is a verified party without a credential or computed access scope.
// The credential's Grant remains on Frame and narrows both parties' authority.
type Principal struct {
	Authentication Authentication
	Actor          pdid.Id
	Tenant         pdid.Id
	Name           string
	TenantName     string
	Row            proto.Message
	Account        pdid.Id
}

// Principal answers the party this frame is being served as.
func (f *Frame) Principal() Principal {
	return Principal{Authentication: f.Authentication, Actor: f.Actor, Tenant: f.Tenant, Name: f.Name, TenantName: f.TenantName, Row: f.Row, Account: f.Account}
}

// Frame builds a direct frame for checking this party's own permissions.
func (p Principal) Frame(grant Grant) *Frame {
	f := New(p.Actor, p.Tenant, grant)
	f.Authentication = p.Authentication
	f.Name = p.Name
	f.TenantName = p.TenantName
	f.Row = p.Row
	f.Account = p.Account
	return f
}

// New answers with the frame of a request from `actor`, held by `tenant`,
// carrying a credential that allows `grant`.
//
// The grant is an argument rather than a field set afterwards because there is
// no safe thing for it to default to: [Grant]'s zero value allows nothing, so a
// caller who forgot builds a frame that can do nothing -- which is the right
// way round, and still better not left to whether somebody remembered.
func New(actor, tenant pdid.Id, grant Grant) *Frame {
	return &Frame{Actor: actor, Tenant: tenant, Grant: grant}
}

// WithScope answers with this frame, seeing `t`.
//
// It is set apart from [New] because it arrives later and from somewhere else:
// a credential says what it allows as it is read, and what a caller may see is
// worked out afterwards, by whatever holds those rules.
//
// A call an account makes as itself keeps [Nothing] whatever it is given: it
// is in no tenant, and what it reads is said by the layer serving it rather
// than by a scope (see [OfAccount]). A policy answering every tenant for it
// would otherwise be the one line that opened the whole deployment to a
// caller who is nobody's member.
func (f *Frame) WithScope(t Tenants) *Frame {
	v := *f
	v.Scope = t
	if v.asAccount {
		v.Scope = Nothing
	}

	return &v
}

// WithRow answers with this frame carrying `v` as the row the actor was read
// from.
func (f *Frame) WithRow(v proto.Message) *Frame {
	u := *f
	u.Row = v

	return &u
}

// OfAccount answers with the frame of a call `account` makes as itself,
// outside any tenant (payday#184): the account where a holder would be -- in
// [Frame.Actor] as well as [Frame.Account], so that the trail, the access
// record and the past name it as who acted -- and no tenant.
//
// `calls` is which methods it may be of, by the names gRPC knows them by:
// the generated `pd.AccountMethod`, which answers for the methods the schema
// marks `(payday.method) = {account: {}}`. Nil is none of them, which is the
// frame of a call that may do nothing at all. `gate.Decide` refuses it every
// other method, and the generated gate does again for every method it serves,
// so a frame made for one method is not a way into another.
//
// The grant is an argument for the reason it is one of [New]: a resolver is
// not asked for one, and `auth` puts the credential's own on the frame.
//
// # What it sees
//
// Nothing, by itself. Its scope is [Nothing] and stays so ([Frame.WithScope]),
// so a read of a tenant's rows is narrowed to none of them; and the generated
// wall answers every entity, global ones too, with nothing for it -- unless
// the layer serving the method said what it reads (`pd.AccountReads`). There
// is no tenant to narrow by, so what the wall would have said, the layer has
// to.
func OfAccount(account pdid.Id, grant Grant, calls func(method string) bool) *Frame {
	return &Frame{Actor: account, Account: account, Grant: grant, asAccount: true, calls: calls}
}

// AsAccount reports whether this is the frame of a call an account makes as
// itself; see [OfAccount].
func (f *Frame) AsAccount() bool { return f != nil && f.asAccount }

// Calls reports whether this frame may be of `method`: always for a call
// served as a membership, or as anybody else -- what such a caller may call is
// a policy's to say -- and for a call an account makes as itself, only when
// `method` is one the frame was made for.
func (f *Frame) Calls(method string) bool {
	if !f.AsAccount() {
		return true
	}

	return f.calls != nil && f.calls(method)
}

// WithAccount answers with this frame saying it is a membership of `account`:
// what a resolver adds to the frame of the membership a call was served as,
// once it has worked out which one that is.
//
// The frame of a call an account makes as itself is answered as it is. Its
// account is its actor, and one that held another would name two callers.
func (f *Frame) WithAccount(account pdid.Id) *Frame {
	if f.AsAccount() {
		return f
	}

	v := *f
	v.Account = account

	return &v
}

// AccountOf is the account of the call `ctx` belongs to, when it is framed as
// one making a call as itself. See [OfAccount].
func AccountOf(ctx context.Context) (pdid.Id, bool) {
	f, ok := From(ctx)
	if !ok || !f.AsAccount() {
		return pdid.Nil, false
	}

	return f.Account, true
}

func Into(ctx context.Context, v *Frame) context.Context {
	return context.WithValue(ctx, key{}, v)
}

// From answers the frame `ctx` holds, whichever app's it is: behind an app's
// generated stacks, which pass on only their own ([For]), that is the app's
// own or none. Code that can be reached with another app's context without
// passing through them reads with [Of].
func From(ctx context.Context) (*Frame, bool) {
	v, ok := ctx.Value(key{}).(*Frame)
	return v, ok
}

// none is what [Without] answers where a frame would be: a value of another
// type, so that [From] finds nothing there and does not look further out.
type none struct{}

// Without answers with `ctx` carrying nothing of the call it is part of: no
// frame, and none of what is one app's call as its frame is -- the app serving
// it ([Serving]) and the values [OfTheCall] names, which are its access
// record's call, its reason, what it wrote. Everything else it carries stays:
// its deadline, its cancellation, its logger and every other value.
//
// It is what a call into **another app's server in this process** is made
// with (`docs/guide/packages.md` §3). Both apps read this one frame type, and
// the two share identifiers -- a person is one identifier in both -- so a
// server handed the caller's context would read the caller's frame as one of
// its own: it would act as the person signed in to the calling app, with the
// tenants that app worked out for them. And what the call carries for the app
// serving it is that app's to read, which the other app's would read as its
// own. Called without them, the other app's server is called by nobody,
// which is what the calling app's own work there is: its walled server
// refuses it, and its ungated one is the deployment's own door, as for any
// call the calling app makes with no request behind it. What is put on the
// context afterwards -- a reason for the other app's trail -- is the other
// app's to read.
//
// A context that carries none of it is answered as it is.
func Without(ctx context.Context) context.Context {
	if !carries(ctx) {
		return ctx
	}

	return taken{ctx, true}
}

// Must is [From] for the places that are only reached behind authentication, so
// a missing frame is a wiring mistake rather than a request to refuse.
func Must(ctx context.Context) *Frame {
	v, ok := From(ctx)
	if !ok {
		panic("frame: no frame in context")
	}

	return v
}
