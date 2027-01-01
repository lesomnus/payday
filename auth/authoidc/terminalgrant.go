package authoidc

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// ErrRevocationUnconfirmed accompanies the original error when a sign-in or
// renewal could not be kept and the new tokens may still work at the issuer.
var ErrRevocationUnconfirmed = errors.New("authoidc: revocation was not confirmed. The new tokens may remain valid at the issuer")

// ErrLoginKept accompanies a cleanup error from Login or Finish after the
// login was saved. The caller can finish its own bookkeeping and report the
// cleanup problem without asking the person to sign in again.
var ErrLoginKept = errors.New("authoidc: the login was kept")

// Keep the file error's text and cause. State alone cannot say whether this
// call wrote the file or whether it was a previous login.
type keptLoginError struct{ error }

func (e keptLoginError) Unwrap() []error { return []error{ErrLoginKept, e.error} }

func (f loginFile) afterLogin() error {
	if err := f.removePending(); err != nil {
		return keptLoginError{err}
	}
	return nil
}

// LoginReplacement is the outcome for the previous login when a terminal
// successfully stores a new one.
type LoginReplacement string

const (
	// ReplacementNone means there was no login to revoke or the option was off.
	ReplacementNone LoginReplacement = ""
	// ReplacementRevoked means the issuer accepted the revocation requests.
	ReplacementRevoked LoginReplacement = "revoked"
	// ReplacementUnconfirmed means the old login may still work at the issuer.
	ReplacementUnconfirmed LoginReplacement = "unconfirmed"
	// ReplacementSkipped means the old login belonged to another issuer or client.
	ReplacementSkipped LoginReplacement = "skipped"
)

// Replacement reports the result of [WithReplacedLoginRevoked] for the last
// login stored by this Terminal. It starts at [ReplacementNone] and stays in
// this process. A renewal, a failed write or another process's write leaves
// the result alone.
func (t *Terminal) Replacement() LoginReplacement {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.replacement
}

// replace is called under both locks after the new login is in the file.
// The previous file is never a source of endpoints or client configuration.
func (t *Terminal) replace(ctx context.Context, pub *published, old, now login, readErr error) LoginReplacement {
	switch {
	case !t.revokesReplaced || errors.Is(readErr, ErrNotSignedIn):
		return ReplacementNone
	case readErr != nil:
		return ReplacementUnconfirmed
	case old.AccessToken == "":
		return ReplacementNone
	case old.Issuer != t.config.Issuer || old.ClientId != t.config.ClientId:
		return ReplacementSkipped
	}
	ctx, cancel := context.WithTimeout(ctx, IssuerTimeout)
	defer cancel()
	if !t.revoke(ctx, pub, old, now) {
		return ReplacementUnconfirmed
	}
	return ReplacementRevoked
}

// refusedIdToken is an ID token that was read and is not this login's: its
// signature, or what it says. One whose keys could not be fetched was not
// judged, and is another error.
type refusedIdToken string

func (e refusedIdToken) Error() string { return string(e) }

// refresh asks for a renewal. ctx bounds the wait for the answer to begin, and
// not the reading of it: by then the refresh token may be spent, and the answer
// is the only copy of what replaces it. A ctx that ends before then may still
// lose an answer that was on its way.
func (t *Terminal) refresh(ctx context.Context, pub *published, token string) (*oauth2.Token, error) {
	asked, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	begun := context.AfterFunc(ctx, cancel)
	defer begun()

	c := *t.disc.client
	c.Transport = onAnswer{base: c.Transport, begun: func() { begun() }}

	return t.oauth(pub, "").TokenSource(oidc.ClientContext(asked, &c), &oauth2.Token{RefreshToken: token}).Token()
}

// onAnswer says when an answer has begun to arrive.
type onAnswer struct {
	base  http.RoundTripper
	begun func()
}

func (t onAnswer) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := t.base.RoundTrip(r)
	if err == nil {
		t.begun()
	}
	return res, err
}

// verifyID shares one key set between sign-ins and renewals. The issuer may
// have spent the code already. Retry only a failed key fetch, once, with
// the same ID token. A response body from the key endpoint can contain
// arbitrary text and is never included in a sign-in error.
func (t *Terminal) verifyID(ctx context.Context, pub *published, raw string) (*oidc.IDToken, error) {
	t.verifierOnce.Do(func() {
		t.verifier, t.verifierErr = verifierFor(t.disc.context(context.Background()), pub.provider, t.config.Issuer,
			oidc.Config{ClientID: t.config.ClientId, Now: t.now})
	})
	if t.verifierErr != nil {
		return nil, fmt.Errorf("%w: the issuer's signing configuration could not be read", ErrIssuerUnavailable)
	}
	for attempt := range 2 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		asked, unfetched := watchKeys(ctx)
		id, err := t.verifier.Verify(asked, raw)
		if err == nil {
			return id, nil
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if *unfetched == nil {
			return nil, refusedIdToken("authoidc: the ID token does not verify")
		}
		if errors.Is(*unfetched, ErrInsecureIssuer) {
			return nil, ErrInsecureIssuer
		}
		if attempt == 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	return nil, fmt.Errorf("%w: the issuer's signing keys could not be fetched", ErrIssuerUnavailable)
}

// unkept cleans up a grant a browser or device brought back, even when a
// canceled caller prevented key verification or locking. Only the original
// issuer's published endpoint receives the tokens. Preserve any tokens the
// previous file still carries.
func (t *Terminal) unkept(ctx context.Context, pub *published, tok *oauth2.Token, cause error) error {
	old, _ := t.kept()
	return t.discard(ctx, pub, tok, old, cause)
}

// failedRenewal is what becomes of a renewal whose answer was not accepted. The
// login in the file is of the same grant as the answer, so revoking the answer
// can end that login: nothing is revoked, and a rotated refresh token is put in
// the file in place of the one it spent.
//
// Only the refresh token is taken. The access token, its expiry and the ID token
// stay as they were, and so does what [Terminal.State] says: the login is still
// due a renewal, and the next [Terminal.Token] makes one and checks its ID token
// against the last one that verified. With the new access token kept, a login
// nobody checked would be presented until that token ran out.
//
// An ID token that was read and refused is the exception. An issuer that
// answers one for somebody else, or that is not its own, is not one to keep a
// login with, and a rotated refresh token is revoked. Where it was not rotated
// it is the login in the file, which is left alone: revoking even the new access
// token can end that grant at some issuers.
func (t *Terminal) failedRenewal(ctx context.Context, pub *published, tok *oauth2.Token, old login, cause error) error {
	rotated := tok.RefreshToken != old.RefreshToken
	var refused refusedIdToken
	switch {
	case errors.As(cause, &refused):
		if !rotated {
			return errors.Join(cause, ErrRevocationUnconfirmed)
		}
		return t.discard(ctx, pub, tok, old, cause)
	case !rotated:
		return cause
	}
	old.RefreshToken = tok.RefreshToken
	if err := t.file.write(old); err != nil {
		return errors.Join(cause, err, ErrRevocationUnconfirmed)
	}
	return cause
}

func (t *Terminal) discard(ctx context.Context, pub *published, tok *oauth2.Token, old login, cause error) error {
	v := login{RefreshToken: tok.RefreshToken, AccessToken: tok.AccessToken}
	if raw, _ := tok.Extra("id_token").(string); raw == v.AccessToken {
		v.AccessToken = ""
	}
	if v.AccessToken == "" && v.RefreshToken == "" {
		return cause
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), IssuerTimeout)
	defer cancel()
	if !t.revoke(ctx, pub, v, old) {
		return errors.Join(cause, ErrRevocationUnconfirmed)
	}
	return cause
}
