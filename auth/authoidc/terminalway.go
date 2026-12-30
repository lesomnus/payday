package authoidc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
)

// TerminalWay is what an app's server says of signing a terminal in to it
// through its issuer: the issuer, the command line's client there, the
// audience the API reads, and the scopes to ask for.
//
// With it a command line is configured with its server's address and nothing
// else. The three are the deployment's, and a copy of them on every person's
// machine is one that is wrong the day the deployment moves its issuer.
//
// Nothing in it is a secret: the client is a public one, and the rest is what
// any sign-in shows in the address bar. So it is answered to anybody.
type TerminalWay struct {
	Issuer   string   `json:"issuer"`
	ClientId string   `json:"client_id"`
	Audience string   `json:"audience,omitempty"`
	Scopes   []string `json:"scopes,omitempty"`
}

// TerminalWayPath is where a server answers it by default.
const TerminalWayPath = "/.well-known/payday-terminal"

// ErrNoTerminalWay is a server that signs no terminal in through an issuer, or
// that is not one that says.
var ErrNoTerminalWay = errors.New("authoidc: the server names no issuer to sign a terminal in through")

// Handler answers the way as JSON to GET and HEAD and nothing else. A zero way
// (no issuer) answers 404: a deployment that signs nobody in through an issuer.
func (w TerminalWay) Handler() http.Handler {
	return http.HandlerFunc(func(res http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			res.Header().Set("Allow", "GET, HEAD")
			http.Error(res, "GET or HEAD", http.StatusMethodNotAllowed)
			return
		}
		if w.Issuer == "" {
			http.Error(res, "nobody is signed in through an issuer here", http.StatusNotFound)
			return
		}
		res.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(res).Encode(w)
	})
}

// AskTerminalWay asks the server at base, an address such as
// `https://widget.example.com`, for its [TerminalWay]: [ErrNoTerminalWay] when
// it answers 404.
//
// The server is held as an issuer is, since what it answers is where the
// person is sent to sign in: base is HTTPS, or HTTP on a loopback address, the
// call has [IssuerTimeout] unless client has a deadline of its own, the answer
// is read to [IssuerLimit], and no redirect is followed. A nil client is the
// usual one.
//
// An answer no sign-in could begin with -- an issuer that is neither HTTPS nor
// on loopback, no client id -- is refused here, where the server is the one to
// blame, rather than by a [Terminal] made of it.
func AskTerminalWay(ctx context.Context, client *http.Client, base string) (TerminalWay, error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return TerminalWay{}, fmt.Errorf("authoidc: %q is not a server's address", base)
	}
	u.RawQuery, u.Fragment = "", ""
	at := u.JoinPath(TerminalWayPath).String()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, at, nil)
	if err != nil {
		return TerminalWay{}, err
	}
	req.Header.Set("Accept", "application/json")
	res, err := issuerClient(client).Do(req)
	if err != nil {
		return TerminalWay{}, fmt.Errorf("authoidc: how to sign in could not be asked: %w", err)
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return TerminalWay{}, ErrNoTerminalWay
	default:
		return TerminalWay{}, fmt.Errorf("authoidc: %s answered %d when asked how to sign in", u.Host, res.StatusCode)
	}

	var w TerminalWay
	if err := json.NewDecoder(res.Body).Decode(&w); err != nil {
		return TerminalWay{}, fmt.Errorf("authoidc: what %s says of how to sign in does not read: %w", u.Host, err)
	}
	if err := checkIssuer(w.Issuer); err != nil {
		return TerminalWay{}, fmt.Errorf("authoidc: the issuer %s names: %w", u.Host, err)
	}
	if w.ClientId == "" {
		return TerminalWay{}, fmt.Errorf("authoidc: %s names an issuer and no client_id to sign in as", u.Host)
	}
	// Both are what a command line shows the person of their sign-in.
	if !printable(w.Issuer) || !printable(w.ClientId) {
		return TerminalWay{}, fmt.Errorf("authoidc: what %s says of how to sign in is not text to show", u.Host)
	}

	return w, nil
}

// Config is the [TerminalConfig] of this way, with the login kept in file.
//
// A login is kept for an issuer and a client, and not for a server. A command
// line that reaches several servers gives each a file of its own: with one for
// all, a server that named another's issuer and client would be sent the login
// made for the other.
func (w TerminalWay) Config(file string) TerminalConfig {
	return TerminalConfig{Issuer: w.Issuer, ClientId: w.ClientId, Audience: w.Audience, Scopes: w.Scopes, File: file}
}
