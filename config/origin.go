package config

import (
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// checkOrigins refuses an origin no browser sends, which [HttpConfig.Origin]
// would compare with every request and find equal to none: the server starts,
// and the page is refused in a browser's console and nowhere else.
func checkOrigins(vs []string) error {
	for _, v := range vs {
		if err := checkOrigin(v); err != nil {
			return fmt.Errorf("http.origins: %w", err)
		}
	}

	return nil
}

// checkOrigin refuses what is not written as a browser writes it in `Origin`:
// a scheme, a host in lower case, and a port where it is not the scheme's own.
//
// The scheme is any, since a page in a webview is at one of its app's
// (`capacitor://localhost`).
func checkOrigin(v string) error {
	switch v {
	case "":
		return fmt.Errorf("%q names no page; write its origin, or leave it out", v)
	case "*":
		// Not "any origin, without credentials" either: every answer to a named
		// origin carries them, and that would be a second kind of answer.
		return fmt.Errorf("%q would let every page on the internet call, with whatever cookie the browser sends; write the origin of each page that may call", v)
	case "null":
		return fmt.Errorf("%q is what a browser says for any page that has no origin to say, a sandboxed frame of any site among them; write the origin of the page", v)
	}

	// Before it is parsed, since `localhost:5173` is a URL whose scheme is
	// `localhost`.
	if !strings.Contains(v, "://") {
		tls, err := originOf("https://" + v)
		if err != nil {
			return fmt.Errorf("%q is not an origin; write one as https://app.example.com", redacted(v))
		}
		plain, err := originOf("http://" + v)
		if err != nil {
			return err
		}

		return fmt.Errorf("%q has no scheme; write %q, or %q if that is how the page is served", redacted(v), tls, plain)
	}

	o, err := originOf(v)
	if err != nil {
		return err
	}
	if o != v {
		return fmt.Errorf("%q is not an origin as a browser sends it; write %q", redacted(v), o)
	}

	return nil
}

// originOf is the origin of the page at `v`, as a browser sends it.
func originOf(v string) (string, error) {
	u, err := url.Parse(v)
	if err != nil || u.Host == "" {
		// Without the parser's words, which quote the whole of it.
		return "", fmt.Errorf("%q is not an origin; write one as https://app.example.com", redacted(v))
	}

	host := strings.ToLower(u.Hostname())
	switch {
	case strings.Contains(host, "*"):
		return "", fmt.Errorf("%q: an origin is compared whole, and a * in it stands for nothing; write the origin of each page that may call", redacted(v))

	case strings.HasPrefix(u.Host, "["):
		ip, err := netip.ParseAddr(host)
		if err != nil || ip.Zone() != "" {
			return "", fmt.Errorf("%q: %q is not an address a browser sends", redacted(v), host)
		}
		host = "[" + ipv6(ip) + "]"

	case strings.ContainsFunc(host, func(r rune) bool { return r > 0x7f }):
		return "", fmt.Errorf("%q: a browser sends a host in ASCII; write it in its xn-- form", redacted(v))

	case host == "" || strings.ContainsFunc(host, notInHost):
		return "", fmt.Errorf("%q: %q is not a host a browser sends", redacted(v), host)
	}

	o := u.Scheme + "://" + host
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil {
			return "", fmt.Errorf("%q: %s is not a port", redacted(v), p)
		}
		if !(u.Scheme == "http" && n == 80 || u.Scheme == "https" && n == 443) {
			o += ":" + strconv.FormatUint(n, 10)
		}
	}

	return o, nil
}

// ipv6 is the address as a browser writes it, which differs from Go in one: an
// IPv4 address inside it is hexadecimal too.
func ipv6(ip netip.Addr) string {
	if !ip.Is4In6() {
		return ip.String()
	}
	b := ip.As16()

	return fmt.Sprintf("::ffff:%x:%x", uint16(b[12])<<8|uint16(b[13]), uint16(b[14])<<8|uint16(b[15]))
}

func notInHost(r rune) bool {
	return !('a' <= r && r <= 'z' || '0' <= r && r <= '9' || r == '-' || r == '.' || r == '_')
}

// redacted is `v` with no credential in it: a refusal is printed and logged.
func redacted(v string) string {
	scheme, rest := "", v
	if i := strings.Index(v, "://"); i >= 0 {
		scheme, rest = v[:i+3], v[i+3:]
	}
	end := strings.IndexAny(rest, "/?#")
	if end < 0 {
		end = len(rest)
	}
	if i := strings.LastIndex(rest[:end], "@"); i >= 0 {
		rest = "..." + rest[i:]
	}

	return scheme + rest
}
