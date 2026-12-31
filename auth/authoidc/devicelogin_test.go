package authoidc_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/auth/authoidc"
	"github.com/lesomnus/payday/auth/authoidc/oidctest"
)

// another is a terminal of another process: the same file and clock, and
// nothing in memory shared.
func (tm *term) another(ft *fakeTime) *authoidc.Terminal {
	t := tm.terminal()
	authoidc.TerminalClock(t, ft.Now, ft.Sleep)
	return t
}

func (tm *term) pendingFile() string { return tm.file + ".pending" }

func (tm *term) pending() map[string]any {
	b, err := os.ReadFile(tm.pendingFile())
	require.NoError(tm.t, err)
	var v map[string]any
	require.NoError(tm.t, json.Unmarshal(b, &v))
	return v
}

func TestADeviceSignInIsBegunInOneRunAndFinishedInAnother(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)
	first, ft := tm.deviceTerminal()

	d, err := first.Begin(t.Context())
	x.NoError(err)
	x.True(d.Fresh)
	x.Equal(tm.is.URL+"/device", d.VerificationUri)
	x.Contains(d.VerificationUriComplete, "user_code=")
	x.NotEmpty(d.UserCode)
	x.True(d.Expires.Equal(ft.Now().Add(10 * time.Minute)))
	x.Zero(tm.is.Polls())
	x.Empty(ft.slept, "nothing is waited for")
	_, err = first.State()
	x.ErrorIs(err, authoidc.ErrNotSignedIn)

	// What is kept is a credential until it is spent.
	st, err := os.Stat(tm.pendingFile())
	x.NoError(err)
	x.Equal(os.FileMode(0o600), st.Mode().Perm())
	st, err = os.Stat(filepath.Dir(tm.file))
	x.NoError(err)
	x.Equal(os.FileMode(0o700), st.Mode().Perm())

	// The next run takes it up rather than showing the person another code.
	second := tm.another(ft)
	d2, err := second.Begin(t.Context())
	x.NoError(err)
	x.False(d2.Fresh)
	d2.Fresh, d2.Expires = true, d.Expires
	x.Equal(d, d2)
	x.Len(tm.is.DeviceAuthorizations(), 1)

	x.True(tm.is.Approve(d.UserCode))
	x.NoError(second.Finish(t.Context(), time.Time{}))
	x.Empty(ft.slept, "nobody had asked yet, so it is asked at once")
	x.NoFileExists(tm.pendingFile())

	tok, err := first.Token(t.Context())
	x.NoError(err)
	_, err = tm.api().Handle(bearer(tok))
	x.NoError(err)

	// The one that began it finds it finished, and does not redeem it again.
	polls := tm.is.Polls()
	x.NoError(first.Finish(t.Context(), time.Time{}))
	x.Equal(polls, tm.is.Polls())

	// And there is nothing left to finish.
	x.ErrorContains(tm.another(ft).Finish(t.Context(), time.Time{}), "no device sign-in")
}

func TestAFreshDeviceSignInWaitsAnIntervalBeforeItAsks(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)
	term, ft := tm.deviceTerminal()
	d, err := term.Begin(t.Context())
	x.NoError(err)
	x.True(tm.is.Approve(d.UserCode))
	x.NoError(term.Finish(t.Context(), time.Time{}))
	x.Equal([]time.Duration{time.Second}, ft.slept)
}

func TestADeviceSignInNobodyApprovedYetIsFinishedLater(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)
	tm.is.Interval(5)
	term, ft := tm.deviceTerminal()
	d, err := term.Begin(t.Context())
	x.NoError(err)

	began := ft.Now()
	x.ErrorIs(term.Finish(t.Context(), began.Add(7*time.Second)), authoidc.ErrLoginPending)
	x.Equal(7*time.Second, ft.Now().Sub(began), "as long as it was told, and no longer")
	x.Equal(1, tm.is.Polls())
	x.FileExists(tm.pendingFile())

	x.True(tm.is.Approve(d.UserCode))
	x.NoError(tm.another(ft).Finish(t.Context(), time.Time{}))
	x.Equal(10*time.Second, ft.Now().Sub(began), "the issuer's interval is between two runs' asks too")
	_, err = term.Token(t.Context())
	x.NoError(err)
}

// Runs one after another, each of less than the interval and more: were each to
// ask as it began, the issuer would slow every one of them down until none was
// late enough, and an approval would never be seen.
func TestRunsOneAfterAnotherKeepTheIssuersPace(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)
	tm.is.Interval(5)
	term, ft := tm.deviceTerminal()
	d, err := term.Begin(t.Context())
	x.NoError(err)
	for range 8 {
		x.ErrorIs(tm.another(ft).Finish(t.Context(), ft.Now().Add(7*time.Second)), authoidc.ErrLoginPending)
	}
	x.EqualValues(5*time.Second, tm.pending()["interval"], "never told to slow down")
	x.True(tm.is.Approve(d.UserCode))
	x.NoError(tm.another(ft).Finish(t.Context(), ft.Now().Add(7*time.Second)))
}

func TestASlowDownIsKeptForTheNextRun(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)
	term, ft := tm.deviceTerminal()
	d, err := term.Begin(t.Context())
	x.NoError(err)
	tm.is.SlowDown(1)
	x.ErrorIs(term.Finish(t.Context(), ft.Now().Add(2*time.Second)), authoidc.ErrLoginPending)
	x.EqualValues(6*time.Second, tm.pending()["interval"])

	x.True(tm.is.Approve(d.UserCode))
	ft.slept = nil
	x.NoError(tm.another(ft).Finish(t.Context(), time.Time{}))
	x.Equal([]time.Duration{5 * time.Second}, ft.slept, "a second of the six was waited by the run before")
}

// shortWait is a wait an issuer that stalls outlasts, with room in it for a loaded
// machine to get as far as the stall, and wellBefore is what says
// it was kept: far more than a loaded machine is late by, and less than
// [authoidc.IssuerTimeout], which is where a call nobody bounded ends.
//
// They are of the real clock. The time a request is given is a timer's, and the
// terminal's own clock stands still under it.
const (
	shortWait  = time.Second
	wellBefore = authoidc.IssuerTimeout / 2
)

// stall has the issuer receive each request to path and not answer it, until it
// is let go. asked has one for each that arrived, and left one for each whose
// caller hung up, which the issuer then does nothing for: one that got to it after
// all would spend the code on nobody.
func (tm *term) stall(path string) (asked, left chan struct{}, letGo func()) {
	asked, left = make(chan struct{}, 16), make(chan struct{}, 16)
	held := make(chan struct{})
	tm.is.Intercept(func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != path {
			return false
		}
		// The server sees that a caller hung up only once the body is read.
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(b))
		asked <- struct{}{}
		select {
		case <-held:
			return false
		case <-r.Context().Done():
			left <- struct{}{}
			return true
		}
	})
	letGo = sync.OnceFunc(func() { close(held); tm.is.Intercept(nil) })
	tm.t.Cleanup(letGo)
	return asked, left, letGo
}

const (
	discoveryPath = "/.well-known/openid-configuration"
	tokenPath     = "/token"
)

func TestASlowIssuerDoesNotKeepARunPastItsTime(t *testing.T) {
	for name, c := range map[string]struct {
		path string
		next time.Duration // what the next run waits before it asks
	}{
		// Nothing was asked of the token endpoint.
		"discovery": {discoveryPath, 0},
		// The issuer may have had it, and is not asked again too soon.
		"the poll": {tokenPath, 5 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)
			tm := newTerm(t)
			tm.is.Interval(5)
			first, ft := tm.deviceTerminal()
			d, err := first.Begin(t.Context())
			x.NoError(err)

			asked, left, letGo := tm.stall(c.path)
			second := tm.another(ft)
			began := time.Now()
			x.ErrorIs(second.Finish(t.Context(), ft.Now().Add(shortWait)), authoidc.ErrLoginPending)
			x.Less(time.Since(began), wellBefore)
			x.Len(asked, 1, "it was due, and was asked")
			x.Zero(tm.is.Polls())
			x.EqualValues(5*time.Second, tm.pending()["interval"])

			if c.path == tokenPath {
				<-left
			}
			letGo()
			x.True(tm.is.Approve(d.UserCode))
			ft.slept = nil
			x.NoError(tm.another(ft).Finish(t.Context(), time.Time{}))
			var slept time.Duration
			for _, v := range ft.slept {
				slept += v
			}
			x.Equal(c.next, slept)
			x.Equal(1, tm.is.Polls())
			_, err = first.Token(t.Context())
			x.NoError(err)
		})
	}
}

// What the files say is answered all the same: nothing is sent for it.
func TestARunWhoseTimeHasPassedAsksNothing(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)
	first, ft := tm.deviceTerminal()
	x.ErrorContains(first.Finish(t.Context(), ft.Now()), "no device sign-in")
	d, err := first.Begin(t.Context())
	x.NoError(err)
	x.True(tm.is.Approve(d.UserCode))

	var sent atomic.Int32
	tm.is.Intercept(func(http.ResponseWriter, *http.Request) bool { sent.Add(1); return false })
	was := tm.pending()
	for _, until := range []time.Time{ft.Now(), ft.Now().Add(-time.Hour)} {
		x.ErrorIs(tm.another(ft).Finish(t.Context(), until), authoidc.ErrLoginPending)
	}
	x.Zero(sent.Load())
	x.Empty(ft.slept)
	x.Equal(was, tm.pending())

	x.NoError(tm.another(ft).Finish(t.Context(), time.Time{}))
	n := sent.Load()
	x.NoError(first.Finish(t.Context(), ft.Now()), "another command finished it")
	x.Equal(n, sent.Load())
}

// A ctx that ends is not a time that ran out, though both have.
func TestAnInterruptedRunSaysItWasInterrupted(t *testing.T) {
	for name, path := range map[string]string{"discovery": discoveryPath, "the poll": tokenPath} {
		for when, wait := range map[string]time.Duration{"with time left": time.Hour, "with none asked for": 0} {
			t.Run(name+" "+when, func(t *testing.T) {
				x := require.New(t)
				tm := newTerm(t)
				first, ft := tm.deviceTerminal()
				d, err := first.Begin(t.Context())
				x.NoError(err)

				asked, left, letGo := tm.stall(path)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				go func() { <-asked; cancel() }()
				var until time.Time
				if wait > 0 {
					until = ft.Now().Add(wait)
				}
				began := time.Now()
				err = tm.another(ft).Finish(ctx, until)
				x.ErrorIs(err, context.Canceled)
				x.NotErrorIs(err, authoidc.ErrLoginPending)
				x.Less(time.Since(began), wellBefore)

				if path == tokenPath {
					<-left
				}
				letGo()
				x.True(tm.is.Approve(d.UserCode))
				x.NoError(tm.another(ft).Finish(t.Context(), time.Time{}))
			})
		}
	}
	t.Run("before it asks, its time past too", func(t *testing.T) {
		x := require.New(t)
		tm := newTerm(t)
		first, ft := tm.deviceTerminal()
		_, err := first.Begin(t.Context())
		x.NoError(err)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err = first.Finish(ctx, ft.Now())
		x.ErrorIs(err, context.Canceled)
		x.NotErrorIs(err, authoidc.ErrLoginPending)
		x.FileExists(tm.pendingFile())
	})
}

// Another command, or another goroutine of this one, holds the login file for as
// long as a slow issuer takes to answer it.
func TestARunWaitingBehindAnotherIsBackInTime(t *testing.T) {
	for name, same := range map[string]bool{"another command": false, "this one": true} {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)
			tm := newTerm(t)
			first, ft := tm.deviceTerminal()
			d, err := first.Begin(t.Context())
			x.NoError(err)

			asked, _, letGo := tm.stall(tokenPath)
			holds := tm.another(ft)
			behind := holds
			if !same {
				behind = tm.another(ft)
			}
			done := make(chan error, 1)
			go func() { done <- holds.Finish(t.Context(), time.Time{}) }()
			<-asked

			began := time.Now()
			x.ErrorIs(behind.Finish(t.Context(), ft.Now().Add(shortWait)), authoidc.ErrLoginPending)
			x.Less(time.Since(began), wellBefore)
			x.Empty(asked)

			x.True(tm.is.Approve(d.UserCode))
			letGo()
			x.NoError(<-done)
		})
	}
}

// slowBody is an issuer whose answers from the token endpoint begin at once and
// are read only well after: longer than the run was to wait.
type slowBody struct{ after time.Duration }

func (s slowBody) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := http.DefaultTransport.RoundTrip(r)
	if err == nil && r.URL.Path == tokenPath {
		res.Body = &lateBody{ReadCloser: res.Body, ctx: r.Context(), after: s.after}
	}
	return res, err
}

type lateBody struct {
	io.ReadCloser
	ctx   context.Context
	after time.Duration
	once  sync.Once
}

func (b *lateBody) Read(p []byte) (int, error) {
	b.once.Do(func() {
		select {
		case <-b.ctx.Done():
		case <-time.After(b.after):
		}
	})
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	return b.ReadCloser.Read(p)
}

// The code is spent as the issuer answers, so an answer dropped half read is a
// login nobody holds.
func TestAnApprovalThatIsArrivingAsTheTimeEndsIsKept(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)
	first, ft := tm.deviceTerminal()
	d, err := first.Begin(t.Context())
	x.NoError(err)
	x.True(tm.is.Approve(d.UserCode))

	// Long enough that the answer has begun by then on a loaded machine too.
	const wait = 2 * time.Second
	second := tm.terminal(authoidc.WithTerminalClient(&http.Client{Transport: slowBody{after: wait + shortWait}}))
	authoidc.TerminalClock(second, ft.Now, ft.Sleep)
	x.NoError(second.Finish(t.Context(), ft.Now().Add(wait)))
	x.NoFileExists(tm.pendingFile())
	_, err = first.Token(t.Context())
	x.NoError(err)
}

func TestAPendingSignInThatIsNotThisOnesIsReplaced(t *testing.T) {
	for name, change := range map[string]func(*authoidc.TerminalConfig){
		"another client":   func(c *authoidc.TerminalConfig) { c.ClientId = "other-cli" },
		"another audience": func(c *authoidc.TerminalConfig) { c.Audience = "" },
		"another issuer": func(c *authoidc.TerminalConfig) {
			is := oidctest.New(t)
			is.Register(oidctest.Client{Id: cliClient, Audiences: []string{resource}})
			c.Issuer = is.URL
		},
	} {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)
			tm := newTerm(t)
			tm.is.Register(oidctest.Client{Id: "other-cli", Audiences: []string{resource}})
			d, err := tm.terminal().Begin(t.Context())
			x.NoError(err)

			c := tm.config()
			change(&c)
			other, err := authoidc.NewTerminal(c)
			x.NoError(err)
			x.ErrorContains(other.Finish(t.Context(), time.Now()), "no device sign-in")
			d2, err := other.Begin(t.Context())
			x.NoError(err)
			x.True(d2.Fresh)
			x.NotEqual(d.UserCode, d2.UserCode)

			// The one it replaced is over for whoever was waiting on it.
			x.ErrorContains(tm.terminal().Finish(t.Context(), time.Now()), "no device sign-in")
		})
	}
	t.Run("one past its expiry", func(t *testing.T) {
		x := require.New(t)
		tm := newTerm(t)
		term, ft := tm.deviceTerminal()
		d, err := term.Begin(t.Context())
		x.NoError(err)
		x.NoError(ft.Sleep(t.Context(), 10*time.Minute))
		d2, err := tm.another(ft).Begin(t.Context())
		x.NoError(err)
		x.True(d2.Fresh)
		x.NotEqual(d.UserCode, d2.UserCode)
		x.ErrorContains(term.Finish(t.Context(), time.Time{}), "ended by another command")
	})
	t.Run("one others may read", func(t *testing.T) {
		x := require.New(t)
		tm := newTerm(t)
		_, err := tm.terminal().Begin(t.Context())
		x.NoError(err)
		x.NoError(os.Chmod(tm.pendingFile(), 0o644))
		d, err := tm.terminal().Begin(t.Context())
		x.NoError(err)
		x.True(d.Fresh)
	})
}

func TestADeviceSignInThatIsOverIsForgotten(t *testing.T) {
	for name, c := range map[string]struct {
		over func(*term, *fakeTime)
		says string
	}{
		"turned away": {func(tm *term, _ *fakeTime) { tm.is.Refuse("") }, "turned away"},
		"expired":     {func(_ *term, ft *fakeTime) { _ = ft.Sleep(t.Context(), 10*time.Minute) }, "expired"},
		"not a login": {func(tm *term, _ *fakeTime) { tm.is.Fault(oidctest.WrongParty); tm.is.Approve("") }, "authoidc:"},
	} {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)
			tm := newTerm(t)
			term, ft := tm.deviceTerminal()
			_, err := term.Begin(t.Context())
			x.NoError(err)
			code := tm.pending()["device_code"].(string)
			x.NotEmpty(code)
			c.over(tm, ft)
			err = term.Finish(t.Context(), time.Time{})
			x.ErrorContains(err, c.says)
			x.NotContains(err.Error(), code)
			x.NoFileExists(tm.pendingFile())
			x.NoFileExists(tm.file)
			d, err := term.Begin(t.Context())
			x.NoError(err)
			x.True(d.Fresh)
		})
	}
}

// An issuer that says the code back in its refusal does not get it printed.
func TestTheDeviceCodeIsInNoError(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)
	term, _ := tm.deviceTerminal()
	_, err := term.Begin(t.Context())
	x.NoError(err)
	code := tm.pending()["device_code"].(string)
	tm.is.Intercept(func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/token" {
			return false
		}
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant", "error_description": "no such code " + code})
		return true
	})
	err = term.Finish(t.Context(), time.Time{})
	x.ErrorContains(err, "invalid_grant")
	x.NotContains(err.Error(), code)
}

// Two commands finishing one sign-in: one redeems the code, and both end signed
// in.
func TestCommandsAtOnceFinishADeviceSignInOnce(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)
	d, err := tm.terminal().Begin(t.Context())
	x.NoError(err)
	x.True(tm.is.Approve(d.UserCode))

	// All of them have taken it up before any finishes it: one that came after
	// would begin another.
	terms := make([]*authoidc.Terminal, 6)
	for i := range terms {
		terms[i] = tm.terminal()
		d, err := terms[i].Begin(t.Context())
		x.NoError(err)
		x.False(d.Fresh)
	}
	var wg sync.WaitGroup
	errs := make([]error, len(terms))
	for i := range terms {
		wg.Go(func() { errs[i] = terms[i].Finish(t.Context(), time.Now().Add(20*time.Second)) })
	}
	wg.Wait()
	for _, err := range errs {
		x.NoError(err)
	}
	x.Equal(1, tm.is.Polls())
}

// Signing out, or in by the browser, leaves no code that could still be
// approved into a login.
func TestAnotherWayInOrOutForgetsThePendingSignIn(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)
	term := tm.terminal()
	_, err := term.Begin(t.Context())
	x.NoError(err)
	x.NoError(tm.login(term))
	x.NoFileExists(tm.pendingFile())
	x.ErrorContains(term.Finish(t.Context(), time.Time{}), "no device sign-in", "it was ended here")

	_, err = term.Begin(t.Context())
	x.NoError(err)
	_, err = term.Logout(t.Context())
	x.NoError(err)
	x.NoFileExists(tm.pendingFile())
	x.ErrorContains(term.Finish(t.Context(), time.Time{}), "no device sign-in", "it was ended here")
}

func TestAForgottenDeviceSignInIsBegunAgain(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)
	term, ft := tm.deviceTerminal()
	x.NoError(term.Forget(t.Context()), "nothing was begun")

	d, err := term.Begin(t.Context())
	x.NoError(err)
	other := tm.another(ft)
	_, err = other.Begin(t.Context())
	x.NoError(err)
	x.NoError(term.Forget(t.Context()))
	x.NoFileExists(tm.pendingFile())
	x.ErrorContains(term.Finish(t.Context(), time.Time{}), "no device sign-in")
	x.ErrorContains(other.Finish(t.Context(), time.Time{}), "ended by another command")
	x.NoError(term.Forget(t.Context()), "nor is anything left")

	d2, err := term.Begin(t.Context())
	x.NoError(err)
	x.True(d2.Fresh)
	x.NotEqual(d.UserCode, d2.UserCode)
	x.Len(tm.is.DeviceAuthorizations(), 2)
	x.True(tm.is.Approve(d2.UserCode))
	x.NoError(term.Finish(t.Context(), time.Time{}))
}

// What a sign-out would take with it.
func TestForgettingADeviceSignInLeavesTheLogin(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)
	term, ft := tm.deviceTerminal()
	d, err := term.Begin(t.Context())
	x.NoError(err)
	x.True(tm.is.Approve(d.UserCode))
	x.NoError(term.Finish(t.Context(), time.Time{}))
	was, err := os.ReadFile(tm.file)
	x.NoError(err)
	first, err := term.Token(t.Context())
	x.NoError(err)

	_, err = term.Begin(t.Context())
	x.NoError(err)
	x.NoError(term.Forget(t.Context()))
	is, err := os.ReadFile(tm.file)
	x.NoError(err)
	x.Equal(was, is)
	x.Empty(tm.is.Revocations())

	st, err := term.State()
	x.NoError(err)
	x.NoError(ft.Sleep(t.Context(), st.Expiry.Sub(ft.Now())))
	second, err := term.Token(t.Context())
	x.NoError(err)
	x.NotEqual(first, second, "and it renews")
}

func TestALoginSaysWhatItIs(t *testing.T) {
	x := require.New(t)
	tm := newTerm(t)
	term := tm.terminal()
	_, err := term.State()
	x.ErrorIs(err, authoidc.ErrNotSignedIn)

	x.NoError(tm.login(term))
	st, err := term.State()
	x.NoError(err)
	x.Equal(tm.is.URL, st.Issuer)
	x.Equal(cliClient, st.ClientId)
	x.Equal("alice", st.Subject)
	x.True(st.Renews)
	x.WithinDuration(time.Now().Add(time.Hour), st.Expiry, time.Hour)
	x.False(st.Expiry.IsZero())

	// As an issuer leaves it that gives no refresh token, nor an ID token.
	v := tm.kept()
	delete(v, "refresh_token")
	delete(v, "id_token")
	b, err := json.Marshal(v)
	x.NoError(err)
	x.NoError(os.WriteFile(tm.file, b, 0o600))
	st, err = term.State()
	x.NoError(err)
	x.False(st.Renews)
	x.Empty(st.Subject)
}
