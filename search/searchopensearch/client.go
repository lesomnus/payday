package searchopensearch

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// client is the cluster's HTTP API: a handful of calls -- make an index, move
// aliases, write in bulk, search -- which is why there is no client library
// under it. Several nodes, and a request one of them does not answer goes to
// the next.
type client struct {
	nodes   []*url.URL
	user    string
	pass    string
	http    *http.Client
	timeout time.Duration

	// next is the node a request tries first: the one after the last that
	// did not answer, so that a node which is down is not every request's
	// first try.
	next atomic.Int64
}

func newClient(c Config) (*client, error) {
	if len(c.Addrs) == 0 {
		return nil, errors.New("addrs: names no node; say where the cluster is, such as [https://search-0:9200]")
	}
	nodes := make([]*url.URL, 0, len(c.Addrs))
	for _, v := range c.Addrs {
		u, err := url.Parse(strings.TrimSpace(v))
		if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
			return nil, fmt.Errorf("addrs: %q is not a node's address such as https://search-0:9200", v)
		}
		if u.User != nil {
			// An address is printed with the configuration and in errors; a
			// password in it would be printed too.
			return nil, fmt.Errorf("addrs: %q signs in in the address; say who in username and password", u.Redacted())
		}
		u.Path = strings.TrimSuffix(u.Path, "/")
		nodes = append(nodes, u)
	}
	if c.Password != "" && c.Username == "" {
		return nil, errors.New("password: is set and username is not; a password signs in as somebody")
	}
	if c.Password != "" {
		// Basic authentication sends the password with every request, as it
		// is: over `http://` it crosses the network in the clear. A node on
		// this host's loopback is the one place that is not a network -- a
		// laptop, a sidecar -- and is let through.
		for _, u := range nodes {
			if u.Scheme == "http" && !loopback(u.Hostname()) {
				return nil, fmt.Errorf("addrs: %s is plain http, and the password would cross the network in the clear; use https:// (a node on this host's loopback may be http)", u.Redacted())
			}
		}
	}

	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	if c.CA != "" {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(c.CA)) {
			return nil, errors.New("ca: holds no PEM certificate; write the bundle, or name its file in ca_file")
		}
		tc.RootCAs = pool
	}

	// How long a node may take is said per request, by its context: a bulk
	// write of a reindex takes longer than a search may. What is bounded here
	// is a node that does not answer at all.
	var rt http.RoundTripper = &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig:       tc,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 2 * time.Minute,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConnsPerHost:   16,
		ForceAttemptHTTP2:     true,
	}
	if c.Wrap != nil {
		rt = c.Wrap(rt)
	}

	timeout := time.Duration(c.Timeout)
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	return &client{
		nodes:   nodes,
		user:    c.Username,
		pass:    c.Password,
		http:    &http.Client{Transport: rt},
		timeout: timeout,
	}, nil
}

// loopback says `host` is this host itself: `localhost`, or an address of the
// loopback network. A name is not looked up -- what it resolves to is the
// resolver's to say, and can change.
func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Error is a request the cluster answered and refused. Its text is the
// cluster's own, which can hold what was asked -- a query's text in a parse
// error -- so it is answered to the caller, which payday does not log, and
// never logged here.
type Error struct {
	Status int

	// Type is what OpenSearch calls it, such as
	// `resource_already_exists_exception`; empty when the answer did not
	// say.
	Type   string
	Reason string
}

func (e *Error) Error() string {
	if e.Type == "" {
		return fmt.Sprintf("opensearch: %d: %s", e.Status, e.Reason)
	}
	return fmt.Sprintf("opensearch: %d %s: %s", e.Status, e.Type, e.Reason)
}

// isStatus says whether err is the cluster answering `status`.
func isStatus(err error, status int) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == status
}

// isType says whether err is the cluster answering a refusal of kind `typ`.
func isType(err error, typ string) bool {
	var e *Error
	return errors.As(err, &e) && e.Type == typ
}

// errorOf is the refusal in an answer's body, which OpenSearch writes either
// as an object or, for a few calls, as a sentence.
func errorOf(status int, body []byte) *Error {
	var v struct {
		Error json.RawMessage `json:"error"`
	}
	e := &Error{Status: status}
	if json.Unmarshal(body, &v) != nil || len(v.Error) == 0 {
		e.Reason = strings.TrimSpace(string(body))
		return e
	}
	var o struct {
		Type   string `json:"type"`
		Reason string `json:"reason"`
	}
	if json.Unmarshal(v.Error, &o) == nil {
		e.Type, e.Reason = o.Type, o.Reason
		return e
	}
	var s string
	if json.Unmarshal(v.Error, &s) == nil {
		e.Reason = s
		return e
	}
	e.Reason = string(v.Error)
	return e
}

// do sends one request -- a JSON body, or the NDJSON a bulk write is, by
// ctype -- and decodes the answer into out when there is one to decode.
//
// A node that does not answer is passed over for the next one, and every node
// is tried once. A node that answers with a refusal is not: the next one would
// refuse the same, and what the cluster said is the error. A 503 is a refusal
// too -- a shard not yet allocated, a cluster with no manager -- which the
// next node would say as well.
func (c *client) do(ctx context.Context, method, path string, body []byte, ctype string, out any) error {
	ctx, cancel := c.bound(ctx)
	defer cancel()

	first := int(c.next.Load())
	var last error
	for i := range c.nodes {
		n := (first + i) % len(c.nodes)

		var r io.Reader
		if body != nil {
			r = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.nodes[n].String()+path, r)
		if err != nil {
			return err
		}
		if body != nil {
			req.Header.Set("Content-Type", ctype)
		}
		req.Header.Set("Accept", "application/json")
		if c.user != "" {
			req.SetBasicAuth(c.user, c.pass)
		}

		res, err := c.http.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("opensearch %s: %w", c.nodes[n].Host, ctx.Err())
			}
			last = fmt.Errorf("opensearch %s: %w", c.nodes[n].Host, err)
			c.next.Store(int64((n + 1) % len(c.nodes)))
			continue
		}
		b, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil {
			return fmt.Errorf("opensearch %s: %w", c.nodes[n].Host, err)
		}
		if res.StatusCode >= 300 {
			return errorOf(res.StatusCode, b)
		}
		if out == nil || len(b) == 0 {
			return nil
		}
		if err := json.Unmarshal(b, out); err != nil {
			p, _, _ := strings.Cut(path, "?")
			return fmt.Errorf("opensearch %s: %s %s answered what is not JSON: %w", c.nodes[n].Host, method, p, err)
		}
		return nil
	}
	return last
}

// bound is `ctx`, or, when it sets no deadline, `ctx` ending after the
// configured timeout: what every method of the engine's begins with, so that
// the timeout is of the whole call -- every request it makes, every node each
// is tried on -- and not of each request. Bounded per request, a Write of a
// type new to the generations (list, make the index, wait for its shard,
// write) could take several timeouts, and payday's argument that a removal's
// second write comes after every put on its way stands on a write landing
// within a minute of when it began ([search.Reindexer]).
func (c *client) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, c.timeout)
}

// bulkTimeout is the `timeout` of a bulk request: how long the cluster may
// wait, for a shard to be there, before it gives up a write -- by default a
// minute, whatever the client's context says. Set to what is left of the
// context, so that a write the client stopped waiting for is not applied by
// the cluster a minute later. It bounds that wait and not the rest: a bulk the
// cluster has begun to apply is applied, whether or not anybody still waits
// for its answer, which OpenSearch does not let a client take back.
func bulkTimeout(ctx context.Context) string {
	dl, ok := ctx.Deadline()
	if !ok {
		return "1m"
	}
	return strconv.FormatInt(max(time.Until(dl).Milliseconds(), 1), 10) + "ms"
}

// call is a request with a JSON body, or none when in is nil.
func (c *client) call(ctx context.Context, method, path string, in, out any) error {
	var body []byte
	if in != nil {
		var b bytes.Buffer
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(false)
		if err := e.Encode(in); err != nil {
			return err
		}
		body = b.Bytes()
	}
	return c.do(ctx, method, path, body, "application/json", out)
}

func (c *client) close() { c.http.CloseIdleConnections() }
