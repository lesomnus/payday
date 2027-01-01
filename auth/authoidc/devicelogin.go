package authoidc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/lesomnus/payday/internal/secretfile"
)

// ErrLoginPending means the code was kept for the next [Terminal.Finish].
// An explicit temporarily_unavailable also matches [ErrIssuerUnavailable].
var ErrLoginPending = errors.New("authoidc: the device sign-in is still pending")

// ErrDeviceCodeSpent accompanies a failed check or write after the issuer
// exchanged a device code. Even a cancellation at that point requires a new
// sign-in. [Terminal.Finish] cannot resume it.
var ErrDeviceCodeSpent = errors.New("authoidc: the issuer has spent the device code. Begin a new sign-in")

// DeviceLogin is a sign-in by the device grant that has been begun: where the
// person approves it, and until when. All of it is to be shown; the device
// code, which is the half that is redeemed, is not in it.
type DeviceLogin struct {
	VerificationUri         string
	VerificationUriComplete string // empty when the issuer gave none
	UserCode                string
	Expires                 time.Time
	Fresh                   bool // begun by this call, rather than taken up from an earlier one
}

// pending is a device sign-in begun and not yet over, as it is kept beside the
// login file.
//
// The device code is a credential until it is spent: whoever holds it when the
// person approves is who is signed in. So the file is kept as the login file
// is, and the code is in no error.
type pending struct {
	// Id names the request where its code must not be: in the login it ends in.
	Id string `json:"id"`

	// What was asked, and of whom. A configuration that says otherwise since
	// is not answered by it.
	Issuer   string `json:"issuer"`
	ClientId string `json:"client_id"`
	Scope    string `json:"scope"`
	Audience string `json:"audience,omitempty"`

	DeviceCode              string    `json:"device_code"`
	UserCode                string    `json:"user_code"`
	VerificationUri         string    `json:"verification_uri"`
	VerificationUriComplete string    `json:"verification_uri_complete,omitempty"`
	Expires                 time.Time `json:"expires"`

	// Interval is the least the issuer allows between two asks: what it said as
	// the request began, and more for each slow_down.
	Interval time.Duration `json:"interval"`

	// Backoff is the wait of our own making, after asks that got no answer. It
	// is beside Interval and not in it, because it has a limit
	// ([maxDeviceBackoff]) and the issuer's has none. The longer one holds.
	Backoff time.Duration `json:"backoff,omitempty"`

	// Next is when it may be asked about again, zero before the first time. It
	// is kept because the interval is the issuer's between any two asks, and it
	// does not know that they came from two processes. A command run again and
	// again that asked at once each time would be told to slow down each time,
	// until the interval was longer than any one run waits and every ask was
	// too early: a sign-in that is approved and never finishes.
	Next time.Time `json:"next,omitzero"`
}

// maxDeviceBackoff is as far as asks without an answer slow a sign-in down. An
// issuer that was away for a few minutes is asked again within one, while the
// code the person approves is still good.
const maxDeviceBackoff = time.Minute

// lastDeviceAsk is how long before the code expires it is asked about for the
// last time, where the backoff would pass that by. It leaves room for the
// answer, and for an issuer that began to count the code's life a little sooner.
const lastDeviceAsk = 5 * time.Second

// pace is the wait between two asks.
func (p pending) pace() time.Duration { return max(p.Interval, p.Backoff) }

// unanswered is an ask that got no answer: twice the wait, to the limit.
func (p *pending) unanswered() {
	p.Backoff = 2 * min(p.pace(), maxDeviceBackoff/2)
}

// slowDown is the issuer's slow_down: five seconds more than it was just asked
// at (RFC 8628 §3.5), and that much is the issuer's from then on. Saturated, so
// that an absurd interval cannot wrap around to an immediate retry.
func (p *pending) slowDown() {
	p.Interval = p.pace() + min(5*time.Second, math.MaxInt64-p.pace())
}

// asked sets when the request may be asked about next, after an ask that ended
// now. One the backoff would put past the expiry is put just before it instead,
// if the issuer's own interval allows an ask there. That is done once: an ask
// that ends in the last moments is followed by none the pace does not give.
func (p *pending) asked(now time.Time) {
	p.Next = now.Add(p.pace())
	if p.Next.Before(p.Expires) {
		return
	}
	last, soonest := p.Expires.Add(-lastDeviceAsk), now.Add(p.Interval)
	if !now.Before(last) || !soonest.Before(p.Expires) {
		return
	}
	if p.Next = last; soonest.After(last) {
		p.Next = soonest
	}
}

func (p pending) shown(fresh bool) DeviceLogin {
	return DeviceLogin{
		VerificationUri:         p.VerificationUri,
		VerificationUriComplete: p.VerificationUriComplete,
		UserCode:                p.UserCode,
		Expires:                 p.Expires,
		Fresh:                   fresh,
	}
}

// check holds what is printed for the person to act on as an endpoint is held:
// an address they are sent to sign in at is HTTPS, and nothing printed moves
// the cursor, rewrites the line or reorders what they read.
func (p pending) check() error {
	if err := shownAddress(p.VerificationUri); err != nil {
		return fmt.Errorf("authoidc: the issuer's verification_uri: %w", err)
	}
	if p.VerificationUriComplete != "" {
		if err := shownAddress(p.VerificationUriComplete); err != nil {
			return fmt.Errorf("authoidc: the issuer's verification_uri_complete: %w", err)
		}
	}
	if !printable(p.UserCode) {
		return errors.New("authoidc: the issuer's user_code is not text to show")
	}

	return nil
}

func (f loginFile) pendingPath() string { return f.path + ".pending" }

func (f loginFile) writePending(p pending) error {
	if err := f.dir(); err != nil {
		return err
	}
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if err := secretfile.Write(f.pendingPath(), b); err != nil {
		return fmt.Errorf("authoidc: the pending sign-in's file: %w", err)
	}

	return nil
}

func (f loginFile) removePending() error {
	if err := os.Remove(f.pendingPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("authoidc: the pending sign-in's file: %w", err)
	}

	return nil
}

// pending is the request kept here, if it is one this terminal would make.
//
// One that does not read, or that others may read, is none rather than an
// error: what it holds is minutes old and a new one costs nothing, where a
// login file is a sign-in the person would lose.
func (t *Terminal) pending() (pending, bool) {
	b, err := secretfile.Read(t.file.pendingPath())
	if err != nil {
		return pending{}, false
	}
	var p pending
	if json.Unmarshal(b, &p) != nil || p.Id == "" || p.DeviceCode == "" || p.Interval <= 0 || p.check() != nil {
		return pending{}, false
	}
	if p.Issuer != t.config.Issuer || p.ClientId != t.config.ClientId ||
		p.Scope != strings.Join(t.config.Scopes, " ") || p.Audience != t.config.Audience {
		return pending{}, false
	}

	return p, true
}

// redeemed says whether the login kept here is what the request id ended in.
func (t *Terminal) redeemed(id string) bool {
	v, err := t.kept()

	return err == nil && v.Device == id
}

// Begin starts a sign-in by the device grant (RFC 8628), or answers the one
// already begun here and not yet over. Nothing is waited for: the person is
// shown what it answers, and [Terminal.Finish], in this process or a later
// one, is what signs in.
func (t *Terminal) Begin(ctx context.Context) (DeviceLogin, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	// Two commands that begin at once show the person one code.
	unlock, err := t.file.lock(ctx)
	if err != nil {
		return DeviceLogin{}, err
	}
	defer unlock()

	if p, ok := t.pending(); ok && t.now().Before(p.Expires) && !t.redeemed(p.Id) {
		if t.device != p.Id {
			t.device, t.first = p.Id, time.Time{}
		}
		return p.shown(false), nil
	}

	pub, err := t.disc.get(ctx)
	if err != nil {
		return DeviceLogin{}, err
	}
	p, err := t.authorizeDevice(ctx, pub)
	if err != nil {
		return DeviceLogin{}, err
	}
	if err := t.file.writePending(p); err != nil {
		return DeviceLogin{}, err
	}
	t.device, t.first = p.Id, t.now().Add(p.Interval)

	return p.shown(true), nil
}

func (t *Terminal) authorizeDevice(ctx context.Context, pub *published) (pending, error) {
	if pub.endpoint.DeviceAuthURL == "" {
		return pending{}, errors.New("authoidc: the issuer publishes no device authorization endpoint")
	}
	// The parameters RFC 8628 §3.1 gives the request, and Hydra's audience:
	// never `max_age`, `prompt` or anything an authorization request takes.
	scope := strings.Join(t.config.Scopes, " ")
	form := url.Values{"client_id": {t.config.ClientId}, "scope": {scope}}
	if t.config.Audience != "" {
		form.Set("audience", t.config.Audience)
	}
	var da struct {
		DeviceCode              string `json:"device_code"`
		UserCode                string `json:"user_code"`
		VerificationURI         string `json:"verification_uri"`
		VerificationURIComplete string `json:"verification_uri_complete"`
		ExpiresIn               int64  `json:"expires_in"`
		Interval                int64  `json:"interval"`
	}
	status, errCode, err := t.post(ctx, pub.endpoint.DeviceAuthURL, form, &da)
	if err != nil {
		return pending{}, err
	}
	if status != http.StatusOK || da.DeviceCode == "" || da.UserCode == "" || da.VerificationURI == "" {
		return pending{}, fmt.Errorf("authoidc: the issuer would not begin a device sign-in: %d %s", status, safe(errCode))
	}

	p := pending{
		Id:                      secretString(),
		Issuer:                  t.config.Issuer,
		ClientId:                t.config.ClientId,
		Scope:                   scope,
		Audience:                t.config.Audience,
		DeviceCode:              da.DeviceCode,
		UserCode:                da.UserCode,
		VerificationUri:         da.VerificationURI,
		VerificationUriComplete: da.VerificationURIComplete,
		Interval:                time.Duration(da.Interval) * time.Second,
		Expires:                 t.now().Add(TerminalLoginTimeout),
	}
	if p.Interval <= 0 {
		p.Interval = 5 * time.Second // RFC 8628 §3.2
	}
	if da.ExpiresIn > 0 {
		p.Expires = t.now().Add(time.Duration(da.ExpiresIn) * time.Second)
	}

	return p, p.check()
}

// Finish waits for the sign-in [Terminal.Begin] started: until it is approved,
// and the login is kept; until it is refused or expires, which is an error and
// the request is forgotten; or until `until` passes, which is
// [ErrLoginPending] and the request stays for the next call. A zero `until`
// waits until the code expires.
//
// An unanswered poll or a 5xx without an OAuth error doubles the interval, to a
// minute at most. The issuer's slow_down adds five seconds, with no limit, and
// an interval the issuer asked for is never shortened to the minute.
// Both increases carry over between processes, and neither is taken back when
// the issuer answers again. Where the doubling would put the next poll past the
// code's expiry, there is one more just before it, if the issuer's own interval
// allows. An explicit
// temporarily_unavailable stops this run with [ErrIssuerUnavailable] and
// [ErrLoginPending], so the caller can decide when to try again.
// A request nobody has asked about yet is asked about at once when an earlier
// run began it, and an interval after it was begun when this one did.
//
// `until` bounds what is waited for and not only the sleep between two asks: an
// issuer that is slow to answer, or another command that holds the login file,
// is left at `until`. Once it has passed the issuer is not asked at all, and
// what the files here say is still answered: a login another command finished,
// a request that expired or is not there. The one thing that may go on past it
// is an approval that has begun to arrive, which is read, checked and kept, each
// call to the issuer within [IssuerTimeout].
//
// A ctx that ends leaves the request too, and answers why it ended.
func (t *Terminal) Finish(ctx context.Context, until time.Time) error {
	for {
		wait, err := t.askDevice(ctx, until)
		if err != nil || wait <= 0 {
			return err
		}
		left := wait
		if !until.IsZero() {
			left = until.Sub(t.now())
		}
		if left > 0 {
			if err := t.sleep(ctx, min(wait, left)); err != nil {
				return endedDevice(err)
			}
		}
		// Both may have ended, and then it is ctx that is said.
		if err := ctx.Err(); err != nil {
			return endedDevice(err)
		}
		if left < wait {
			return ErrLoginPending
		}
	}
}

// Forget drops the device sign-in begun here and not finished, so that the next
// [Terminal.Begin] asks the issuer for another code. A login that is kept stays
// as it is, which is what [Terminal.Logout] would not leave. With nothing begun
// it does nothing.
//
// It is for a code that is spent and came to nothing: whoever carries the person
// through the issuer's pages has given the code in before a password is known to
// be right, and Begin goes on answering that code until it expires. A command
// that is waiting for the same request is told that another ended it.
//
// The issuer is not told, because there is nothing to tell it with: RFC 8628 has
// no way to take a device code back, and RFC 7009 revokes tokens. The code is
// good there until it expires, and nobody has it any more to redeem.
func (t *Terminal) Forget(ctx context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	unlock, err := t.file.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()

	t.device, t.first = "", time.Time{}

	return t.file.removePending()
}

func endedDevice(err error) error {
	return fmt.Errorf("authoidc: nobody approved the code in time: %w", err)
}

// stopped is why a wait bounded by within, which is of ctx, is over: ctx's
// error where that ended, [ErrLoginPending] where only the time to wait did,
// and nil while neither has.
func stopped(ctx, within context.Context) error {
	if err := ctx.Err(); err != nil {
		return endedDevice(err)
	}
	if within.Err() != nil {
		return ErrLoginPending
	}

	return nil
}

// lockWithin takes the terminal's lock and the login file's, and gives up when
// within ends. They are tried once even when it has ended already, since what
// the files say is answered then too.
//
// Both are tried rather than waited on. Another goroutine of this process holds
// the first for as long as a slow issuer takes, as another process does the
// second, and a [sync.Mutex] cannot be waited on with a deadline.
func (t *Terminal) lockWithin(ctx, within context.Context) (func(), error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, endedDevice(err)
		}
		if t.mu.TryLock() {
			unlock, err := t.file.tryLock()
			if unlock != nil {
				return func() { unlock(); t.mu.Unlock() }, nil
			}
			t.mu.Unlock()
			if err != nil {
				return nil, err
			}
		}
		select {
		case <-within.Done():
			return nil, stopped(ctx, within)
		case <-time.After(lockRetry):
		}
	}
}

// askDevice asks the issuer about the pending request once, if it may be asked
// yet, and answers how long to wait before the next time: zero is a login that
// is kept. It is [ErrLoginPending] when until, unless zero, passes first.
//
// The lock is held for the ask and not for the wait. Held, a second command
// finds what the first one made of the request rather than redeeming the code
// again; let go in between, commands that renew the login there already is do
// not stand still until the person has got to a browser.
func (t *Terminal) askDevice(ctx context.Context, until time.Time) (time.Duration, error) {
	// Beside ctx and not in its place: what follows an approval is not to be
	// cut short by it.
	within := ctx
	if !until.IsZero() {
		w, cancel := context.WithTimeout(ctx, until.Sub(t.now()))
		defer cancel()
		within = w
	}
	unlock, err := t.lockWithin(ctx, within)
	if err != nil {
		return 0, err
	}
	defer unlock()

	p, ok := t.pending()
	if t.device == "" {
		if !ok {
			return 0, errors.New("authoidc: no device sign-in is pending here. " +
				"A code already spent by the issuer cannot be reused. Please begin a new sign-in")
		}
		t.device, t.first = p.Id, time.Time{}
	}
	id := t.device
	if t.redeemed(id) {
		t.device = ""
		if ok && p.Id == id {
			return 0, t.file.afterLogin()
		}
		return 0, nil
	}
	if !ok || p.Id != id {
		t.device = ""
		return 0, errors.New("authoidc: the sign-in was ended by another command; begin it again")
	}

	// over forgets the request, whose code is of no more use.
	over := func(err error) (time.Duration, error) {
		t.device = ""
		return 0, errors.Join(err, t.file.removePending())
	}
	expired := errors.New("authoidc: the code expired before anybody approved it")
	now := t.now()
	if !now.Before(p.Expires) {
		return over(expired)
	}
	next := p.Next
	if next.IsZero() {
		next = t.first
	}
	if d := next.Sub(now); d > 0 {
		// No longer than the interval, whatever a clock set back says.
		return min(d, p.pace(), p.Expires.Sub(now)), nil
	}

	// Before discovery and again before the poll. Nothing has been asked of the
	// token endpoint by either, so Next stays and the next call may ask at once.
	if err := stopped(ctx, within); err != nil {
		return 0, err
	}
	// Discovery and a poll waiting for headers can both outlive the code.
	// Keep this deadline separate so expiry ends the request, while a
	// caller's shorter wait lets a later run resume it.
	poll, cancel := context.WithTimeout(within, p.Expires.Sub(now))
	defer cancel()
	pub, err := t.disc.get(poll)
	if why := stopped(ctx, within); why != nil {
		return 0, why
	}
	if poll.Err() != nil || !t.now().Before(p.Expires) {
		return over(expired)
	}
	if err != nil {
		return 0, err
	}

	// poll ends the wait for an answer, and not the reading of one. The issuer
	// spends the device code as it answers 200, so an answer dropped half read
	// is a login nobody holds and a code that is good for nothing; being late by
	// the rest of it is the smaller harm, and so everything after the poll goes
	// by ctx. What is left is a poll given up on that the issuer answers 200
	// after all, to nobody. It cannot be told from a slow "not yet", and is lost:
	// the next call is answered `invalid_grant`, and the person begins again.
	var res tokenResponse
	status, errCode, err := t.postWithin(ctx, poll, pub.endpoint.TokenURL, url.Values{
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
		"device_code": {p.DeviceCode},
		"client_id":   {t.config.ClientId},
	}, &res)
	switch {
	case err != nil:
		// RFC 8628 §3.5 requires slowing down on a connection timeout.
		// Treat a lost connection the same way. The HTTP client's own
		// timeout leaves poll live. A caller that cut the wait short
		// must not lengthen the interval on every run.
		if ctx.Err() == nil && poll.Err() == nil {
			p.unanswered()
		}
	case status == http.StatusOK:
		if err := t.keep(ctx, pub, res.token(t.now()), "", p.Id); err != nil {
			return over(fmt.Errorf("%w. %w", ErrDeviceCodeSpent, err))
		}

		t.device = ""
		return 0, t.file.afterLogin()
	case status >= 500 && errCode == "":
		// A bare 5xx may be an overloaded intermediary. Give it the
		// same backoff. An OAuth error takes precedence even on 503.
		p.unanswered()
	case errCode == "authorization_pending", errCode == "temporarily_unavailable":
		// Both keep the interval. Only the former continues this run.
	case errCode == "slow_down":
		p.slowDown()
	case errCode == "access_denied":
		return over(errors.New("authoidc: the code was turned away"))
	case errCode == "expired_token":
		return over(expired)
	default:
		return over(fmt.Errorf("authoidc: the issuer answered %d %s", status, safe(errCode)))
	}

	// The issuer may have received even an abandoned poll. Keep the
	// next permitted time under the same file lock before returning.
	now = t.now()
	if !now.Before(p.Expires) {
		if err := ctx.Err(); err != nil {
			return 0, endedDevice(err)
		}
		return over(expired)
	}
	p.asked(now)
	if err := t.file.writePending(p); err != nil {
		return 0, err
	}
	if err := stopped(ctx, within); err != nil {
		return 0, err
	}

	if errCode == "temporarily_unavailable" {
		// Only authorization_pending and slow_down allow automatic
		// polling under §3.5. A later Finish is an explicit retry.
		return 0, fmt.Errorf("%w (temporarily_unavailable): %w", ErrIssuerUnavailable, ErrLoginPending)
	}

	return min(p.Next.Sub(now), p.Expires.Sub(now)), nil
}
