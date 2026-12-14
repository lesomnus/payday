package authoidc

import (
	"context"
	"net/http"
	"time"
)

// PageClock replaces a page's clock, for a test of a flow that ran out.
func PageClock(p *Page, now func() time.Time) { p.now = now }

// ReturnPath is returnPath, for a table of what a sign-in may land on.
func ReturnPath(v string) string { return returnPath(v) }

// IssuerClient is issuerClient, for a test of what it holds a call to.
func IssuerClient(c *http.Client) *http.Client { return issuerClient(c) }

// DiscoveryClock replaces the clock a page's discovery remembers a failure by.
func DiscoveryClock(p *Page, now func() time.Time) { p.disc.now = now }

// TerminalClock replaces a terminal's clock and its sleep, for a device grant
// that is polled without waiting.
func TerminalClock(t *Terminal, now func() time.Time, sleep func(context.Context, time.Duration) error) {
	t.now, t.sleep = now, sleep
}
