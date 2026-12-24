// Package gate decides what the caller of a request may do with it.
//
// Who the caller is was settled before this: `auth` put it in the frame. What
// is left is whether that caller may see or change the thing being asked about,
// and payday's answer is one rule -- a tenant is a wall, and what is inside one
// is not visible from outside.
//
// # Most of that rule is stated here and enforced elsewhere
//
// Narrowing what a caller may see is a predicate, and a predicate belongs in
// the query, so the wall is generated onto the innermost server and never runs
// here. What is left in a gate layer is what is genuinely not a predicate:
// whether a tenant may be put up or taken down, and which tenant a holder may
// be added to. Both are about a row that does not exist yet, so there is
// nothing to narrow. And whether a row in no tenant may be written by a caller
// at all, where there is no tenant to narrow by ([ErrGlobal]).
//
// # What is here and what is generated
//
// The judgement is here, as functions. The layer that calls them is generated
// into an app, because a layer is a `struct{ app.Overlay }` and `app.Server` is
// an interface generated per app -- payday cannot name it, and a type parameter
// does not help, since an overlay has to forward services payday has never
// heard of.
//
// So a reader looking for what a rule *is* comes here. What is generated is the
// wiring that calls it.
package gate

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdid"
)

// ErrNotFound is what is answered about something the caller may not see --
// that it exists is itself something not to say -- and about something that is
// not there, which is the point of the two being the same answer.
//
// Most of the time nothing says it: what a caller may not see is a row the
// query did not match, and the server that ran the query says so. It is for the
// places that ask about a row before writing a different one.
func ErrNotFound(what string) error {
	return status.Errorf(codes.NotFound, "%s not found", what)
}

// ErrDeployment is the answer to putting a tenant up or taking one down.
//
// A tenant is the wall every other rule is about, so neither is something that
// happens from inside one -- and from behind this layer, inside one is the only
// place there is. Both are refused to **everybody**, the way the trail refuses
// its own writes, and for the same reason: it is not about who is asking, and
// no credential changes it.
//
// What does them is a server this layer is not in front of. An app builds one
// -- it is what puts the first tenant there before anything is served -- and a
// deployment that wants an operator's path serves that one somewhere only an
// operator can reach. The capability is then a server instance somebody was
// handed, which can be taken away, rather than a row somebody is, which cannot.
func ErrDeployment(what string) error {
	return status.Errorf(codes.Unimplemented,
		"a tenant is %s by whoever runs this deployment, "+
			"which is not something asked for from inside one", what)
}

// ErrGlobal is the answer to a generated write of an entity that is `global`,
// where the schema does not say its writes are for callers
// (`global: {writes: {}}`).
//
// The wall narrows a write to the rows a caller may see, and a row in no tenant
// is one everybody may see: there is nothing left to narrow by, and a holder of
// any tenant would change what every other reads. So it is refused to everybody
// and before anything is read, as [ErrDeployment] is.
//
// The schema opens it and a policy does not. One answer in one place is what a
// reader of the schema can check; a policy admits methods by name or by role,
// and one that admits everything would open these without anybody having meant
// it. What a policy does with an open one is refuse it, as of any method.
//
// PermissionDenied and not Unimplemented, which is what a tenant's own two
// answer: the method is served to a deployment that opens it, and a client
// reads the one as an app that has no such write.
func ErrGlobal(method string) error {
	return status.Errorf(codes.PermissionDenied,
		"%s: this entity is global, its rows in no tenant, and its writes are not open to callers", method)
}

// Actor is who the request is from.
//
// A request that got this far without a frame is a server built without
// anything in front of it that says who is calling, so it is refused rather
// than served as nobody.
func Actor(ctx context.Context) (*frame.Frame, error) {
	f, ok := frame.From(ctx)
	if !ok {
		return nil, status.Error(codes.Unauthenticated, "who is asking?")
	}

	return f, nil
}

// ByTenant is what a call is counted against, for a rate limit.
//
// The tenant, and not the holder or the credential: a tenant makes as many of
// either as it likes, so counting one of those is a limit anybody can raise by
// asking for another one. The other direction -- one runaway client inside a
// tenant starving the rest of it -- is a second key, not a different one.
//
// A call with no frame is not counted. It is one that got past authentication
// without being anybody, which means it is public, and public calls are the
// health check and the reflection listing.
//
// A call an account makes as itself is in no tenant (`frame.OfAccount`), so it
// is counted against the account: by the tenant it would be every such call of
// every account in one count, and one account asking often would be all of
// theirs.
func ByTenant() func(ctx context.Context, method string) string {
	return func(ctx context.Context, _ string) string {
		f, ok := frame.From(ctx)
		if !ok {
			return ""
		}

		if f.AsAccount() {
			return "account:" + f.Account.String()
		}
		if f.Tenant.IsZero() && f.TenantName != "" {
			return "name:" + f.TenantName
		}
		return f.Tenant.String()
	}
}

// Call is what a [Policy] is asked about.
type Call struct {
	// Actor is who is asking, by identifier, and Tenant is who they are held
	// by.
	Actor  pdid.Id
	Tenant pdid.Id
	// Name is the verified name carried by the frame, including when the
	// caller has no persistent Actor identifier.
	Name string

	// Row is the actor as it was read, for a policy that knows what kind of
	// thing that is. It is the app's own type and the app owns both sides of
	// the assertion; see [frame.Frame.Row].
	Row any

	// Action is the RPC gRPC dispatched, by the name it knows it by.
	Action string

	// Account is the account the call is from, in an app whose holders are
	// memberships of accounts (payday#184): the one a membership's call came
	// from, or the one making a call as itself -- and then AsAccount says so,
	// Actor is the account too, and Tenant is Nil. See [frame.OfAccount].
	Account   pdid.Id
	AsAccount bool

	// Caller and Subject identify both verified parties of a represented call.
	// May and Where are asked once for each, with Actor/Row naming the party
	// being checked -- or of Subject alone when the frame says the caller is
	// delegated ([frame.Frame.Delegated]), which the policy reads off the
	// frame in its context. Nil on direct calls. Presence is the app-verified
	// reference.
	Caller   *frame.Principal
	Subject  *frame.Principal
	Presence string
}

// Policy is what a deployment consults about a caller, and is the seam for
// anything payday does not decide.
//
// An error of either method is "no" when its code is PermissionDenied,
// Unauthenticated, NotFound, FailedPrecondition, InvalidArgument or
// Unimplemented, and any other error -- one with no status among them -- is a
// policy that could not answer ([IsRefusal]). A call ends with the error either
// way. Where one call reads many types for a caller, a resource stream or a
// search, a "no" leaves out what was asked about, and a policy that could not
// answer ends the whole of it.
//
// It is unset by default, and then the wall is what an app shows on its own:
// everybody sees their own tenant and nobody sees more. Injecting one is a
// deployment saying otherwise, which is why there is no identifier compared
// against a well-known one anywhere in here -- a privilege granted by being a
// particular row cannot be revoked, cannot be narrowed, and belongs to whoever
// finds the row.
type Policy interface {
	// May answers whether this call may be made at all, before anything is
	// read. An error is the caller's answer, so it may be a status.
	May(ctx context.Context, c Call) error

	// Where answers which tenants this caller may see. It is asked once per
	// call and read from the frame by everything after.
	//
	// It is not asked about a call an account makes as itself
	// ([Call.AsAccount]), which sees no tenant whatever the answer would be:
	// what it reads is said by the layer serving its method, and a policy
	// that could answer every tenant for it would be one line away from
	// handing the deployment to somebody who is nobody's member.
	Where(ctx context.Context, c Call) (frame.Tenants, error)
}

// IsRefusal answers whether `err`, from a [Policy] or from [Decide] and what
// else holds a call to its method (`resource.Guard`), says the call may not be
// made, rather than that nobody could say.
//
// The codes are listed and everything else is not a refusal, rather than the
// other way round. Read as a refusal, a failure is a row silently not sent, to
// a subscriber that cannot know it missed one; read as a failure, a refusal is
// a stream that ends, which is seen. So a code nobody thought of is the second.
//
// ResourceExhausted is not one: it is a policy out of its own capacity as often
// as anything, and is answered as one to ask again.
func IsRefusal(err error) bool {
	switch status.Code(err) {
	case codes.PermissionDenied, codes.Unauthenticated, codes.NotFound,
		codes.FailedPrecondition, codes.InvalidArgument, codes.Unimplemented:
		return true
	}

	return false
}

// ErrNotAsAccount is the answer to a call an account makes as itself, to a
// method that is not one it may make that way.
//
// PermissionDenied rather than NotFound: what is refused is the method, which
// the caller named, and saying so tells them nothing about any row.
func ErrNotAsAccount(method string) error {
	return status.Errorf(codes.PermissionDenied,
		"%s: an account calls this as one of its memberships, which a call made as the account itself is not", method)
}
