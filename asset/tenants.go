package asset

import (
	"context"
	"errors"
	"slices"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdid"
)

// TenantRule says whether the call of `ctx` -- an upload or an ask, as
// [MethodUpload], or a download, as [MethodDownload] -- may reach the
// namespace of `tenant`: nil admits it, and any error refuses it. A [Handler]
// asks one of every request, once the name in the path is resolved to a tenant
// and before the store is asked anything: [OwnTenant], or what [WithTenantRule]
// gave it.
//
// [ErrTenantRefused], or an error that wraps it, is a tenant the call may not
// name, and is answered as a tenant that is not there; any other error is
// answered as the handler answers an error of the chain's. A rule is handed
// the call's context inside the chain, so the frame authentication put there
// and the scope the gate worked out for this method are on it.
//
// Ready-made: [OwnTenant], [InScope], [TenantsBy] and [AnyTenant], and [ByMethod] to ask
// an upload one and a download another. A rule is a function, so an app's own
// is written as one, and may ask one of these first.
type TenantRule func(ctx context.Context, tenant pdid.Id, method string) error

// ErrTenantRefused is what a [TenantRule] refuses a tenant with. The handler
// does not say it: a refused download is answered NotFound in the words of a
// digest the namespace does not hold, and a refused upload or ask NotFound in
// the words of an alias that names no tenant. So a caller who names another
// tenant's namespace is told nothing of it -- not whether it holds the digest,
// which the store was not asked, and not whether there is such a tenant --
// which is what the wall says of a row of a tenant the caller may not see:
// not refused, not there (`docs/guide/permissions.md`).
//
// NotFound and not a PermissionDenied given whatever the digest, which would
// tell no more about the namespace: because it is the wall's answer, and the
// gate's for an `Add` naming a tenant the caller may not see. A client that
// reads the two alike reads one answer for "not yours" everywhere, and a
// download of a file it may not see is, to it, a file that is not there.
var ErrTenantRefused = errors.New("asset: this call may not reach this tenant's files")

// OwnTenant is what a [Handler] asks when it is told nothing else: the tenant
// a path names is the one the call's frame is of ([frame.Frame.Tenant]) and no
// other: `_` and nothing, which are
// the caller's own by definition, an identifier that is its own, and an
// `@alias` of its own tenant. Every other tenant is refused, whatever the
// caller may otherwise see -- an operator whose policy answers several
// tenants, or every one, names its own here or none.
//
// A call of no tenant -- an account calling as itself, a configuration
// principal -- is refused every tenant it names, and `_` is what it is
// refused anyway ([Handler]). Such a caller, where it uploads or downloads at
// all, is the app's to admit with a rule of its own: [InScope], where the
// wall is told what it may see, or [TenantsBy] with the app's own question.
// A call with no frame at all, which only a public method's is, is refused
// Unauthenticated: there is nobody whose tenant to compare with.
//
// A represented call is of the person's tenant, the one its frame holds.
func OwnTenant(ctx context.Context, tenant pdid.Id, _ string) error {
	f, ok := frame.From(ctx)
	if !ok {
		return errNobody
	}
	if f.Tenant.IsZero() || f.Tenant != tenant {
		return ErrTenantRefused
	}

	return nil
}

// AnyTenant is the rule that a caller may name any tenant: the chain alone
// admits. Whoever it admits downloads a file of any tenant whose identifier
// and digest it knows, and puts bytes in any tenant's namespace; and a public
// method, which has no caller, is served.
//
// It is for files that are nobody's secret -- pictures anybody may see, by
// [ByMethod] for the download alone -- and for an app whose own interceptor
// decides.
func AnyTenant(context.Context, pdid.Id, string) error { return nil }

// InScope is the rule that the tenant a path names is one the wall lets the
// call see: in [frame.Frame.Scope], or the scope is every tenant. That is
// what every generated read of the call would be narrowed by ([frame.Narrow]),
// so files follow rows: a caller downloads from, and uploads to, the
// namespace of a tenant whose rows it may read.
//
// The scope is the one `gate.Interceptor` worked out for this call, which is
// a call of [MethodUpload] or [MethodDownload]: the policy's `Where`, asked
// with that method as `gate.Call.Action`, met with the credential's grant.
// With no policy it is the caller's own tenant, and this is [OwnTenant]. A
// policy whose `Where` answers alike for every method answers alike here; one
// that answers by method may let the files of a tenant be reached more or less
// widely than its rows, and that is the policy saying so.
//
// A call an account makes as itself sees no tenant (`gate.Decide`), and is
// refused every one. A chain without the gate's interceptor leaves the scope
// authentication put on the frame, which is nothing unless it said otherwise:
// refused, rather than open. A call with no frame is refused Unauthenticated,
// as the wall refuses it ([frame.Scope]).
func InScope(ctx context.Context, tenant pdid.Id, _ string) error {
	s, err := frame.Scope(ctx)
	if err != nil {
		return err
	}
	if s.All() || slices.Contains(s.Ids(), tenant) {
		return nil
	}

	return ErrTenantRefused
}

// TenantsBy is a rule made of the app's own question, whether the call of
// `ctx` may reach `tenant`'s files: false is refused as every rule here
// refuses ([ErrTenantRefused]), and an error is answered as it is. It is
// asked of an upload and a download alike; [ByMethod] tells them apart.
//
// It is for an answer the wall does not have -- a caller of no tenant the app
// admits by an account's memberships, a tenant that shares its files with
// another -- and the app writes it as it would a `Where`, by the frame on
// `ctx`.
func TenantsBy(may func(ctx context.Context, tenant pdid.Id) (bool, error)) TenantRule {
	return func(ctx context.Context, tenant pdid.Id, _ string) error {
		ok, err := may(ctx, tenant)
		switch {
		case err != nil:
			return err
		case !ok:
			return ErrTenantRefused
		}

		return nil
	}
}

// ByMethod is `upload` for [MethodUpload] -- an upload of the bytes and an
// ask alike -- and `download` for [MethodDownload]: an app that lets whoever
// may read a tenant's rows download its files, and only its members put files
// there, writes
//
//	asset.ByMethod(asset.OwnTenant, asset.InScope)
//
// Nil for either panics: a method asked nothing is [AnyTenant], said.
func ByMethod(upload, download TenantRule) TenantRule {
	if upload == nil || download == nil {
		panic("asset.ByMethod: a rule for uploads and one for downloads, and one of them is nil; a method that may name any tenant is asset.AnyTenant")
	}

	return func(ctx context.Context, tenant pdid.Id, method string) error {
		rule := download
		if method == MethodUpload {
			rule = upload
		}

		return rule(ctx, tenant, method)
	}
}

// errNobody is a rule asked of a call nobody vouched for, which has no tenant
// to be compared with: the wall's words for it ([frame.Scope]).
var errNobody = status.Error(codes.Unauthenticated, "who is asking?")

// admit is the handler's rule asked of `tenant`, inside the chain, once the
// path's name is resolved and before the store is asked anything. A refusal is `refused`, the words of the method's own "not
// there", and any other error is the rule's.
func (h *Handler) admit(ctx context.Context, tenant pdid.Id, method string, refused error) error {
	err := h.tenants(ctx, tenant, method)
	if errors.Is(err, ErrTenantRefused) {
		return refused
	}

	return err
}
