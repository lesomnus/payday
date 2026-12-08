package asset

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"syscall"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/pderr"
	"github.com/lesomnus/payday/pdpb"
)

// HTTPS fetches an https URL.
type HTTPS struct {
	// Client makes the request. Nil is the client [PublicClient] makes, which
	// is the one to want for a URL a client chose. One given is used as it is:
	// where it may connect is then its transport's to decide.
	Client *http.Client
}

var defaultClient = PublicClient()

func (h HTTPS) Open(ctx context.Context, ref *pdpb.Asset_Ref) (io.ReadCloser, error) {
	u, err := url.Parse(ref.GetUrl())
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, pderr.Invalidf("url", "not an https URL: %q", ref.GetUrl())
	}
	c := h.Client
	if c == nil {
		c = defaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, pderr.Invalidf("url", "%s", err)
	}
	res, err := c.Do(req)
	switch {
	case errors.Is(err, ErrNotPublic):
		return nil, pderr.Invalidf("url", "%s is not a public address", u.Host)
	case errors.Is(err, errNotHTTPS):
		return nil, pderr.Invalidf("url", "%s redirects to a URL that is not https", u.Host)
	case err != nil && ctx.Err() != nil:
		return nil, status.FromContextError(ctx.Err()).Err()
	case err != nil:
		return nil, status.Errorf(codes.Unavailable, "fetching from %s: %v", u.Host, errors.Unwrap(err))
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, status.Errorf(codes.FailedPrecondition, "%s answered %s", u.Host, res.Status)
	}
	return res.Body, nil
}

// ErrNotPublic is what [Public] refuses a connection with.
var ErrNotPublic = errors.New("not a public address")

var errNotHTTPS = errors.New("a redirect away from https")

// PublicClient is a client for URLs somebody else chose. It connects only to
// public addresses ([Public]), follows at most five redirects and only to
// https, uses no proxy -- a proxy is a connection to the proxy, so where the
// request goes after it is nothing this could check -- and gives up after two
// minutes.
func PublicClient() *http.Client {
	return client(&net.Dialer{Timeout: 30 * time.Second, Control: Public})
}

func client(d *net.Dialer) *http.Client {
	return &http.Client{
		Timeout: 2 * time.Minute,
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           d.DialContext,
			ForceAttemptHTTP2:     true,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
			MaxIdleConns:          10,
			IdleConnTimeout:       90 * time.Second,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" {
				return errNotHTTPS
			}
			if len(via) >= 5 {
				return fmt.Errorf("more than 5 redirects")
			}
			return nil
		},
	}
}

// Public is a [net.Dialer] Control that refuses every address that is not on
// the public internet: loopback, private (RFC 1918, fc00::/7), link-local --
// where a cloud's metadata service answers -- the shared address space carriers
// and some clusters use (100.64.0.0/10), unspecified, and multicast.
//
// It is a Control rather than a check of the URL's host because it sees the
// address actually connected to. A name is resolved again when the connection
// is made, and one that answered a public address to a check and a private one
// to the dial would otherwise get through.
func Public(network, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrNotPublic, address)
	}
	if !isPublic(ap.Addr()) {
		return fmt.Errorf("%w: %s", ErrNotPublic, ap.Addr())
	}
	return nil
}

var shared = netip.MustParsePrefix("100.64.0.0/10")
var thisNetwork = netip.MustParsePrefix("0.0.0.0/8")

func isPublic(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsValid() &&
		!a.IsLoopback() && !a.IsPrivate() &&
		!a.IsLinkLocalUnicast() && !a.IsLinkLocalMulticast() && !a.IsInterfaceLocalMulticast() &&
		!a.IsMulticast() && !a.IsUnspecified() &&
		!shared.Contains(a) && !thisNetwork.Contains(a)
}
