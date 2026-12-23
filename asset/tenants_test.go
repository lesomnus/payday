package asset

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lesomnus/flob"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdid"
)

// The handler given a rule of which tenants a caller may name
// (WithTenantRule): asked of an upload, an ask and a download once the name is
// resolved, before any store is reached, and refused as a tenant that is not
// there.

// using is stores that count each time a namespace is taken, which every
// request to a store begins with: a request answered with none asked the
// store nothing.
type using struct {
	flob.Stores
	n atomic.Int64
}

func (u *using) Use(id string) flob.Store {
	u.n.Add(1)
	return u.Stores.Use(id)
}

// take is how many namespaces were taken since the last take.
func (u *using) take() int64 { return u.n.Swap(0) }

// framed is a chain of one interceptor that puts `f` on the call.
func framed(f *frame.Frame) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		return next(frame.Into(ctx, f), req)
	}
}

// aliasesOf is a lookup of a tenant by alias, from `m`; an alias it does not
// hold is NotFound, as the app's `Get` answers one.
func aliasesOf(m map[string]pdid.Id) func(context.Context, string) (pdid.Id, error) {
	return func(_ context.Context, alias string) (pdid.Id, error) {
		if id, ok := m[alias]; ok {
			return id, nil
		}
		return pdid.Nil, status.Error(codes.NotFound, "Tenant not found")
	}
}

// ruled is `s`'s handler through `icp` given `rule`, with the aliases `a` and
// `b`, on a server.
func ruled(t *testing.T, s *Store, icp grpc.UnaryServerInterceptor, rule TenantRule, a, b pdid.Id) (*Handler, string) {
	t.Helper()
	h := NewHandler(context.Background(), s, icp, WithAliases(aliasesOf(map[string]pdid.Id{"a": a, "b": b})), WithTenantRule(rule))
	mux := http.NewServeMux()
	h.Mount(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	return h, srv.URL
}

// send is one request, a redirect not followed: `kind` is the body's type,
// for a POST.
func sendTo(t *testing.T, method, url, kind string, body []byte, h ...string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, bytes.NewReader(body))
	require.NoError(t, err)
	if kind != "" {
		req.Header.Set("Content-Type", kind)
	}
	for i := 0; i+1 < len(h); i += 2 {
		req.Header.Set(h[i], h[i+1])
	}
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	require.NoError(t, err)

	return res, string(b)
}

const (
	octets = "application/octet-stream"
	asJson = "application/json"
)

// TestTheOwnTenantRule: a caller of A, who may see B, is refused a download,
// an upload and an ask of B's namespace -- by its identifier and by its
// alias -- in the words of a digest A does not hold and of an alias of
// nobody, the same whether B holds the digest or not, and with no store
// asked anything; and is admitted to its own, by identifier, `_`, nothing
// and its alias. On a store that is served from, one that signs downloads
// and one an upload goes straight to.
func TestTheOwnTenantRule(t *testing.T) {
	kinds := map[string]func(t *testing.T) flob.Stores{
		"memory":  func(*testing.T) flob.Stores { return flob.NewMemStores() },
		"signing": func(*testing.T) flob.Stores { return &signing{MemStores: flob.NewMemStores()} },
		"bucket":  func(t *testing.T) flob.Stores { return newBucketStores(t) },
	}
	for name, kind := range kinds {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)
			stores := &using{Stores: kind(t)}
			s := newStore(t, stores, Options{})
			a, b := newTenant(), newTenant()

			theirs := []byte("B's own file")
			d := upload(t, s, b, theirs)
			nobody := digestOf([]byte("nobody's own"))
			_, url := ruled(t, s, as(a, a, b), OwnTenant, a, b)
			stores.take()

			// What a digest A's namespace does not hold is answered, and an
			// alias of nobody: what every refusal below is to be word for word.
			notHeld, notHeldBody := sendTo(t, http.MethodGet, url+"/files/"+a.String()+"/"+nobody, "", nil)
			x.Equal(http.StatusNotFound, notHeld.StatusCode, notHeldBody)
			noTenant, noTenantBody := sendTo(t, http.MethodPost, url+"/files/@nobody", octets, []byte("x"))
			x.Equal(http.StatusNotFound, noTenant.StatusCode, noTenantBody)
			stores.take()

			for _, p := range []string{"/files/" + b.String(), "/files/@b"} {
				for _, digest := range []string{d, nobody} {
					for _, h := range [][]string{nil, {"Accept", asJson}} {
						res, body := sendTo(t, http.MethodGet, url+p+"/"+digest, "", nil, h...)
						x.Equal(http.StatusNotFound, res.StatusCode, "%s/%s: %s", p, digest, body)
						x.Equal(notHeldBody, body, "%s/%s", p, digest)
						x.Empty(res.Header.Get("Location"), "nothing signed")
					}
					res, body := sendTo(t, http.MethodHead, url+p+"/"+digest, "", nil)
					x.Equal(http.StatusNotFound, res.StatusCode, body)

					res, body = sendTo(t, http.MethodPost, url+p, asJson, []byte(askOf(digest, int64(len(theirs)))))
					x.Equal(http.StatusNotFound, res.StatusCode, "an ask of %s: %s", p, body)
					x.Equal(noTenantBody, body)
				}

				res, body := sendTo(t, http.MethodPost, url+p, octets, theirs)
				x.Equal(http.StatusNotFound, res.StatusCode, "an upload to %s: %s", p, body)
				x.Equal(noTenantBody, body)
				res, body = sendTo(t, http.MethodPost, url+p, octets, []byte("A's, for B"))
				x.Equal(noTenantBody, body)
				x.Equal(http.StatusNotFound, res.StatusCode)
			}
			x.Zero(stores.take(), "no store was asked anything for a refused call")
			x.False(in(t, s, NamespaceOf(b), digestOf([]byte("A's, for B"))), "nothing came into B's namespace")

			// A's own, every way it is named.
			mine := []byte("A's own file")
			for _, p := range []string{"/files/", "/files", "/files/_", "/files/" + a.String(), "/files/@a"} {
				res, body := sendTo(t, http.MethodPost, url+p, octets, mine)
				x.Contains([]int{http.StatusCreated, http.StatusOK}, res.StatusCode, "%s: %s", p, body)
			}
			md := digestOf(mine)
			for _, p := range []string{"/files/_/", "/files/" + a.String() + "/", "/files/@a/"} {
				res, body := sendTo(t, http.MethodGet, url+p+md, "", nil)
				x.Contains([]int{http.StatusOK, http.StatusTemporaryRedirect}, res.StatusCode, "%s: %s", p, body)
				if res.StatusCode == http.StatusOK {
					x.Equal(string(mine), body)
				}
				res, body = sendTo(t, http.MethodPost, url+strings.TrimSuffix(p, "/"), asJson, []byte(askOf(digestOf([]byte("to come")), 7)))
				x.Equal(http.StatusOK, res.StatusCode, "an ask of %s: %s", p, body)
			}
			x.NotZero(stores.take())

			v, err := read(t, s, b, d)
			x.NoError(err)
			x.Equal(theirs, v, "B's file is as it was")
		})
	}
}

// TestTheOwnTenantRuleAndACallerOfNoTenant: an account calling as itself, or
// a principal of no tenant, is refused every tenant it names, as one that is
// not there, and `_` as before; a call nobody vouched for is asked who it is.
func TestTheOwnTenantRuleAndACallerOfNoTenant(t *testing.T) {
	x := require.New(t)
	stores := &using{Stores: flob.NewMemStores()}
	s := newStore(t, stores, Options{})
	a, b := newTenant(), newTenant()
	d := upload(t, s, a, []byte("A's"))
	stores.take()

	account := frame.OfAccount(pdid.New(pdid.Domain(3)), frame.Whole(), func(string) bool { return true })
	principal := frame.New(pdid.Nil, pdid.Nil, frame.Whole()).WithScope(frame.Everything)
	for name, f := range map[string]*frame.Frame{"account": account, "principal": principal} {
		_, url := ruled(t, s, framed(f), OwnTenant, a, b)

		res, body := sendTo(t, http.MethodGet, url+"/files/"+a.String()+"/"+d, "", nil)
		x.Equal(http.StatusNotFound, res.StatusCode, "%s: %s", name, body)
		res, body = sendTo(t, http.MethodPost, url+"/files/"+a.String(), octets, []byte("x"))
		x.Equal(http.StatusNotFound, res.StatusCode, "%s: %s", name, body)
		res, body = sendTo(t, http.MethodPost, url+"/files/_", octets, []byte("x"))
		x.Equal(http.StatusBadRequest, res.StatusCode, "%s: %s", name, body)
		code, _ := refusal(t, []byte(body))
		x.Equal("failed_precondition", code, "%s: `_` is of no tenant, as without a rule", name)
	}

	_, url := ruled(t, s, nil, OwnTenant, a, b)
	res, body := sendTo(t, http.MethodGet, url+"/files/"+a.String()+"/"+d, "", nil)
	x.Equal(http.StatusUnauthorized, res.StatusCode, body)
	res, body = sendTo(t, http.MethodPost, url+"/files/"+a.String(), octets, []byte("x"))
	x.Equal(http.StatusUnauthorized, res.StatusCode, body)

	x.Zero(stores.take())
}

// TestTheRuleOfWhatTheWallLetsACallerSee: a tenant in the frame's scope is
// admitted, another is refused as not there; every tenant is every tenant;
// and an account calling as itself, whose scope is nothing, is refused.
func TestTheRuleOfWhatTheWallLetsACallerSee(t *testing.T) {
	x := require.New(t)
	stores := &using{Stores: flob.NewMemStores()}
	s := newStore(t, stores, Options{})
	a, b, c := newTenant(), newTenant(), newTenant()
	content := []byte("everybody's own")
	for _, tenant := range []pdid.Id{a, b, c} {
		upload(t, s, tenant, content)
	}
	d := digestOf(content)
	nobody := digestOf([]byte("nobody's"))
	stores.take()

	_, url := ruled(t, s, as(a, a, b), InScope, a, b)
	for _, p := range []string{"/files/" + a.String(), "/files/" + b.String(), "/files/@b", "/files/_"} {
		res, body := sendTo(t, http.MethodGet, url+p+"/"+d, "", nil)
		x.Equal(http.StatusOK, res.StatusCode, "%s: %s", p, body)
		res, body = sendTo(t, http.MethodPost, url+p, octets, []byte("more"))
		x.Contains([]int{http.StatusCreated, http.StatusOK}, res.StatusCode, "%s: %s", p, body)
	}
	stores.take()

	_, notHeld := sendTo(t, http.MethodGet, url+"/files/"+a.String()+"/"+nobody, "", nil)
	stores.take()
	for _, digest := range []string{d, nobody} {
		res, body := sendTo(t, http.MethodGet, url+"/files/"+c.String()+"/"+digest, "", nil)
		x.Equal(http.StatusNotFound, res.StatusCode, body)
		x.Equal(notHeld, body)
		res, body = sendTo(t, http.MethodPost, url+"/files/"+c.String(), asJson, []byte(askOf(digest, int64(len(content)))))
		x.Equal(http.StatusNotFound, res.StatusCode, body)
	}
	res, body := sendTo(t, http.MethodPost, url+"/files/"+c.String(), octets, []byte("into C"))
	x.Equal(http.StatusNotFound, res.StatusCode, body)
	x.Zero(stores.take(), "nothing asked of C's namespace")

	_, url = ruled(t, s, framed(frame.New(pdid.New(pdid.Domain(2)), a, frame.Whole()).WithScope(frame.Everything)), InScope, a, b)
	res, body = sendTo(t, http.MethodGet, url+"/files/"+c.String()+"/"+d, "", nil)
	x.Equal(http.StatusOK, res.StatusCode, body)

	_, url = ruled(t, s, framed(frame.OfAccount(pdid.New(pdid.Domain(3)), frame.Whole(), func(string) bool { return true }).WithScope(frame.Nothing)), InScope, a, b)
	res, body = sendTo(t, http.MethodGet, url+"/files/"+a.String()+"/"+d, "", nil)
	x.Equal(http.StatusNotFound, res.StatusCode, body)
}

// TestARuleByMethod: whoever may see B downloads its files, and only its own
// uploads or asks; and an app's own question is asked, its error answered as
// it is.
func TestARuleByMethod(t *testing.T) {
	x := require.New(t)
	stores := &using{Stores: flob.NewMemStores()}
	s := newStore(t, stores, Options{})
	a, b := newTenant(), newTenant()
	d := upload(t, s, b, []byte("B's"))

	_, url := ruled(t, s, as(a, a, b), ByMethod(OwnTenant, InScope), a, b)
	res, body := sendTo(t, http.MethodGet, url+"/files/"+b.String()+"/"+d, "", nil)
	x.Equal(http.StatusOK, res.StatusCode, body)
	x.Equal("B's", body)
	stores.take()
	res, body = sendTo(t, http.MethodPost, url+"/files/"+b.String(), octets, []byte("into B"))
	x.Equal(http.StatusNotFound, res.StatusCode, body)
	res, body = sendTo(t, http.MethodPost, url+"/files/"+b.String(), asJson, []byte(askOf(d, 3)))
	x.Equal(http.StatusNotFound, res.StatusCode, body)
	x.Zero(stores.take())
	res, body = sendTo(t, http.MethodPost, url+"/files/_", octets, []byte("into A"))
	x.Equal(http.StatusCreated, res.StatusCode, body)

	// Downloads open to whoever the chain admits, uploads not.
	_, url = ruled(t, s, as(a, a), ByMethod(OwnTenant, AnyTenant), a, b)
	res, body = sendTo(t, http.MethodGet, url+"/files/"+b.String()+"/"+d, "", nil)
	x.Equal(http.StatusOK, res.StatusCode, body)
	res, body = sendTo(t, http.MethodPost, url+"/files/"+b.String(), octets, []byte("into B"))
	x.Equal(http.StatusNotFound, res.StatusCode, body)

	// The app's own question: B shares its files with whoever asks, and
	// another tenant's question fails.
	asked := 0
	shares := TenantsBy(func(ctx context.Context, tenant pdid.Id) (bool, error) {
		asked++
		if tenant == b {
			return true, nil
		}
		if tenant == a {
			return false, nil
		}
		return false, status.Error(codes.Unavailable, "the sharing table is away")
	})
	_, url = ruled(t, s, as(a, a), shares, a, b)
	res, body = sendTo(t, http.MethodGet, url+"/files/"+b.String()+"/"+d, "", nil)
	x.Equal(http.StatusOK, res.StatusCode, body)
	res, body = sendTo(t, http.MethodPost, url+"/files/_", octets, []byte("x"))
	x.Equal(http.StatusNotFound, res.StatusCode, body)
	res, body = sendTo(t, http.MethodGet, url+"/files/"+newTenant().String()+"/"+d, "", nil)
	x.Equal(http.StatusServiceUnavailable, res.StatusCode, body)
	x.Equal(3, asked)
}

// TestTheBridgeHoldsTheRule: the same handler over the sandbox's bridge,
// refusing as it refuses over HTTP.
func TestTheBridgeHoldsTheRule(t *testing.T) {
	x := require.New(t)
	stores := &using{Stores: flob.NewMemStores()}
	s := newStore(t, stores, Options{})
	a, b := newTenant(), newTenant()
	d := upload(t, s, b, []byte("B's"))
	nobody := digestOf([]byte("nobody's"))
	h, _ := ruled(t, s, as(a, a, b), OwnTenant, a, b)
	stores.take()

	get := func(path string) bridged {
		return fetch(t, h, bridgeAsk{Method: http.MethodGet, Path: path}, nil, 0)
	}
	notHeld := get("/files/" + a.String() + "/" + nobody)
	stores.take()
	for _, res := range []bridged{get("/files/" + b.String() + "/" + d), get("/files/@b/" + nobody)} {
		x.NoError(res.err)
		x.Equal(http.StatusNotFound, res.status, string(res.body))
		x.Equal(string(notHeld.body), string(res.body))
	}

	up := fetch(t, h, bridgeAsk{
		Method:  http.MethodPost,
		Path:    "/files/" + b.String(),
		Headers: map[string][]string{"Content-Type": {octets}},
		Length:  lengthOf(6),
	}, []byte("into B"), 4)
	x.NoError(up.err)
	x.Equal(http.StatusNotFound, up.status, string(up.body))
	asked := fetch(t, h, bridgeAsk{
		Method:  http.MethodPost,
		Path:    "/files/@b",
		Headers: map[string][]string{"Content-Type": {asJson}},
	}, []byte(askOf(d, 3)), 64)
	x.Equal(http.StatusNotFound, asked.status, string(asked.body))
	x.Equal(string(up.body), string(asked.body))
	x.Zero(stores.take())

	mine := fetch(t, h, bridgeAsk{
		Method:  http.MethodPost,
		Path:    "/files/_",
		Headers: map[string][]string{"Content-Type": {octets}},
		Length:  lengthOf(6),
	}, []byte("into A"), 4)
	x.Equal(http.StatusCreated, mine.status, string(mine.body))
}

// TestAHandlerToldNothingHoldsTheOwnTenant: with no rule given, a caller of A
// who may see B and knows a digest B holds is answered as [OwnTenant] answers
// it, with no store asked, and reaches its own; and a call with nobody on it is
// asked who it is.
func TestAHandlerToldNothingHoldsTheOwnTenant(t *testing.T) {
	x := require.New(t)
	stores := &using{Stores: flob.NewMemStores()}
	s := newStore(t, stores, Options{})
	a, b := newTenant(), newTenant()
	content := []byte("everybody's own")
	d := upload(t, s, a, content)
	upload(t, s, b, content)
	stores.take()

	srv := serve(t, s, as(a, a, b))
	res, body := sendTo(t, http.MethodGet, srv.URL+"/files/"+b.String()+"/"+d, "", nil)
	x.Equal(http.StatusNotFound, res.StatusCode, body)
	res, body = sendTo(t, http.MethodPost, srv.URL+"/files/"+b.String(), octets, []byte("into B"))
	x.Equal(http.StatusNotFound, res.StatusCode, body)
	res, body = sendTo(t, http.MethodPost, srv.URL+"/files/"+b.String(), asJson, []byte(askOf(d, int64(len(content)))))
	x.Equal(http.StatusNotFound, res.StatusCode, body)
	x.Zero(stores.take())

	res, body = sendTo(t, http.MethodGet, srv.URL+"/files/_/"+d, "", nil)
	x.Equal(http.StatusOK, res.StatusCode, body)

	srv = serve(t, s, nil)
	res, body = sendTo(t, http.MethodGet, srv.URL+"/files/"+a.String()+"/"+d, "", nil)
	x.Equal(http.StatusUnauthorized, res.StatusCode, body)
}

// TestNoRuleIsNotEveryTenant: a rule that is nil is a mistake said as the
// handler is made, and never files open to every tenant.
func TestNoRuleIsNotEveryTenant(t *testing.T) {
	for name, f := range map[string]func(){
		"option":    func() { WithTenantRule(nil) },
		"uploads":   func() { ByMethod(nil, OwnTenant) },
		"downloads": func() { ByMethod(OwnTenant, nil) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() { require.Contains(t, recover(), "asset.AnyTenant") }()
			f()
		})
	}
}
