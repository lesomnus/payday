package asset

import (
	"fmt"
	"strings"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
)

// Ref is a file a row refers to: a digest, in the namespace of a tenant.
//
// A Ref of no tenant is a digest some row holds whose tenant could not be
// read -- a `ref` this server did not write ([RefOf]) -- and a reader that
// has to know which files a tenant's rows refer to counts that digest as
// every tenant's rather than guess which one it is.
type Ref struct {
	Tenant pdid.Id
	Digest string
}

// RefOf is the file the stored asset `a` refers to, and whether it refers to
// one this server keeps.
//
// The tenant is read off `ref.url`, the two segments a claim wrote last --
// `<tenant>/<digest>` -- and not off the path the store serves under now: a
// row written before the path changed holds its file all the same.
//
// Nil, `embedded` and an asset that is neither refer to nothing, and are not
// ok with no error. A `ref` this server did not write -- a digest that is not
// one, a URL whose last two segments are not a tenant and that digest -- is
// not ok either, and the error says why, for a caller to count and log. It
// is never a reason to stop: one row an app wrote by hand is not every row.
// The Ref answered with it carries the digest and no tenant.
func RefOf(a *pdpb.Asset) (Ref, bool, error) {
	if a == nil || !a.HasRef() {
		return Ref{}, false, nil
	}

	d := a.GetRef().GetDigest()
	r := Ref{Digest: d}
	if why := checkDigest(d); why != "" {
		return r, false, fmt.Errorf("ref.digest %s", why)
	}

	u := a.GetRef().GetUrl()
	rest, last, ok := cutLast(u)
	if !ok || last != d {
		return r, false, fmt.Errorf("ref.url %q does not end in the digest the row holds, so this server did not write it", u)
	}
	_, seg, ok := cutLast(rest)
	if !ok {
		return r, false, fmt.Errorf("ref.url %q names no tenant before the digest", u)
	}
	tenant, err := pdid.Parse(seg)
	if err != nil || tenant.IsZero() || tenant.String() != seg {
		return r, false, fmt.Errorf("ref.url %q names no tenant before the digest", u)
	}

	return Ref{Tenant: tenant, Digest: d}, true, nil
}

// cutLast is `s` before its last `/` and after it.
func cutLast(s string) (string, string, bool) {
	i := strings.LastIndexByte(s, '/')
	if i < 0 {
		return "", "", false
	}

	return s[:i], s[i+1:], true
}
