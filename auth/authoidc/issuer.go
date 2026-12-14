package authoidc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// What a sign-in may spend on one call to the issuer, and read of its answer.
//
// Every call a sign-in makes to the issuer is made while somebody waits for
// it -- a browser on the callback, a person at a terminal -- so none of them
// is allowed to hang, and an answer is read only as far as an answer to that
// call could reasonably go. A discovery document, a key set and a token
// response are each a few KiB; go-oidc reads the first two whole.
const (
	IssuerTimeout = 10 * time.Second
	IssuerLimit   = 1 << 20
)

// ErrInsecureIssuer is an issuer, or an endpoint it published, that is not
// HTTPS.
var ErrInsecureIssuer = errors.New("authoidc: the issuer is not HTTPS")

// issuerClient is the client every call to the issuer goes through: a
// deadline, a limit on what is read, no redirect followed, and HTTPS only --
// plain HTTP to a loopback address alone, which is a test's issuer or one on
// this machine and nothing anybody between here and there can read.
//
// The scheme is checked on each request rather than once on the issuer's
// address, because what is called is mostly what discovery published: a token
// endpoint at `http://` behind an `https://` issuer would send a code, a
// verifier and the client's secret in the clear.
//
// No redirect is followed: an issuer's endpoints are where discovery said, and
// a redirect from one to somewhere else is either a misconfiguration or the
// client's secret on its way to a host nobody named.
func issuerClient(base *http.Client) *http.Client {
	c := &http.Client{}
	if base != nil {
		*c = *base
	}
	if c.Timeout == 0 {
		c.Timeout = IssuerTimeout
	}
	rt := c.Transport
	if rt == nil {
		rt = http.DefaultTransport
	}
	c.Transport = issuerTransport{base: rt}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	return c
}

type issuerTransport struct{ base http.RoundTripper }

func (t issuerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := secureURL(r.URL); err != nil {
		return nil, err
	}
	res, err := t.base.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	res.Body = &limited{r: res.Body, n: IssuerLimit}

	return res, nil
}

// secureURL is an address a sign-in may send something to.
func secureURL(u *url.URL) error {
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if ip := net.ParseIP(u.Hostname()); ip != nil && ip.IsLoopback() {
			return nil
		}
	}

	return fmt.Errorf("%w: %s://%s", ErrInsecureIssuer, u.Scheme, u.Host)
}

// limited is a body that fails rather than ends at its limit: a document cut
// short can parse, and one that was too long is an answer nobody should act
// on.
type limited struct {
	r io.ReadCloser
	n int64
}

func (l *limited) Read(p []byte) (int, error) {
	if l.n < 0 {
		return 0, fmt.Errorf("authoidc: the issuer answered more than %d bytes", IssuerLimit)
	}
	if int64(len(p)) > l.n+1 {
		p = p[:l.n+1]
	}
	n, err := l.r.Read(p)
	l.n -= int64(n)
	if l.n < 0 {
		return n, fmt.Errorf("authoidc: the issuer answered more than %d bytes", IssuerLimit)
	}

	return n, err
}

func (l *limited) Close() error { return l.r.Close() }

// published is what discovery found, and what this package reads of it beyond
// what go-oidc does.
type published struct {
	provider   *oidc.Provider
	endpoint   oauth2.Endpoint
	endSession string
	revocation string
}

// issuerDiscovery asks the issuer once it is needed and keeps what it answered.
//
// Not at construction, so an app whose issuer is down as it starts still
// starts and serves everything else; and kept only once it worked, so an
// issuer that comes up later is asked again rather than remembered as down.
type issuerDiscovery struct {
	issuer string
	client *http.Client

	mu    sync.Mutex
	found *published
}

func (d *issuerDiscovery) context(ctx context.Context) context.Context {
	return oidc.ClientContext(ctx, d.client)
}

func (d *issuerDiscovery) get(ctx context.Context) (*published, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.found != nil {
		return d.found, nil
	}

	// Its own deadline and not the request's: a browser that gave up half way
	// should not leave the next one to ask again. Held under the lock, so the
	// requests that arrive meanwhile wait for this answer rather than each
	// asking.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), IssuerTimeout)
	defer cancel()
	p, err := oidc.NewProvider(d.context(ctx), d.issuer)
	if err != nil {
		return nil, fmt.Errorf("authoidc: discovery at %s: %w", d.issuer, err)
	}

	// The two go-oidc does not read.
	var doc struct {
		EndSession string `json:"end_session_endpoint"`
		Revocation string `json:"revocation_endpoint"`
	}
	if err := p.Claims(&doc); err != nil {
		return nil, fmt.Errorf("authoidc: discovery at %s: %w", d.issuer, err)
	}
	ep := p.Endpoint()
	for _, v := range []string{ep.AuthURL, ep.TokenURL, ep.DeviceAuthURL, doc.EndSession, doc.Revocation} {
		if v == "" {
			continue
		}
		u, err := url.Parse(v)
		if err != nil {
			return nil, fmt.Errorf("authoidc: discovery at %s: %w", d.issuer, err)
		}
		// The authorization and end-session endpoints are where a browser is
		// sent, not where this calls, so the transport never sees them.
		if err := secureURL(u); err != nil {
			return nil, err
		}
	}

	d.found = &published{provider: p, endpoint: ep, endSession: doc.EndSession, revocation: doc.Revocation}
	return d.found, nil
}

// checkIssuer is an issuer address a deployment may name: HTTPS, or HTTP on
// loopback.
func checkIssuer(issuer string) error {
	u, err := url.Parse(issuer)
	if err != nil || u.Host == "" {
		return fmt.Errorf("authoidc: %q is not an issuer", issuer)
	}

	return secureURL(u)
}
