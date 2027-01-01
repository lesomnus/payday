package authoidc_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/auth/authoidc"
)

// A transport inside synctest lets the client's actual IssuerTimeout run
// on the same clock as the waits between polls. Each call of the returned
// function starts another command with only the files in common.
func pollingDevice(t *testing.T, poll roundTrip) func() *authoidc.Terminal {
	t.Helper()
	run, _ := pollingDeviceOf(t, 5, 120, poll)
	return run
}

// pollingDeviceOf is pollingDevice at an interval and for a life, both in
// seconds, and the file its request is kept in.
func pollingDeviceOf(t *testing.T, interval, life int, poll roundTrip) (func() *authoidc.Terminal, string) {
	t.Helper()
	cfg := authoidc.TerminalConfig{
		Issuer: "https://issuer.example", ClientId: "device", File: filepath.Join(t.TempDir(), "app", "login.json"),
	}
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case discoveryPath:
			return deviceReply(r, 200, `{"issuer":"https://issuer.example","device_authorization_endpoint":"https://issuer.example/device","token_endpoint":"https://issuer.example/token"}`)
		case "/device":
			return deviceReply(r, 200, fmt.Sprintf(`{"device_code":"device","user_code":"USER","verification_uri":"https://issuer.example/approve","interval":%d,"expires_in":%d}`, interval, life))
		case tokenPath:
			return poll(r)
		default:
			return deviceReply(r, 404, "")
		}
	})}
	return func() *authoidc.Terminal {
		t.Helper()
		term, err := authoidc.NewTerminal(cfg, authoidc.WithTerminalClient(client))
		require.NoError(t, err)
		return term
	}, cfg.File + ".pending"
}

func seconds(vs ...int) []time.Duration {
	out := make([]time.Duration, len(vs))
	for i, v := range vs {
		out[i] = time.Duration(v) * time.Second
	}
	return out
}

func deviceReply(r *http.Request, status int, body string) (*http.Response, error) {
	return &http.Response{
		Request: r, StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(body)),
	}, nil
}

func TestUnansweredDevicePollsBackOffAcrossRuns(t *testing.T) {
	for name, tc := range map[string]struct {
		fail roundTrip
		cost time.Duration
	}{
		"issuer timeout": {func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}, authoidc.IssuerTimeout},
		"connection closed": {func(*http.Request) (*http.Response, error) { return nil, io.EOF }, 0},
		"bare 503":          {func(r *http.Request) (*http.Response, error) { return deviceReply(r, 503, "") }, 0},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				x := require.New(t)
				start := time.Now()
				var polls []time.Duration
				run := pollingDevice(t, func(r *http.Request) (*http.Response, error) {
					polls = append(polls, time.Since(start))
					if len(polls) <= 3 {
						return tc.fail(r)
					}
					return deviceReply(r, 200, `{"access_token":"approved"}`)
				})
				first := run()
				_, err := first.Begin(t.Context())
				x.NoError(err)
				// Leave one second into the first backoff. The next run
				// must wait out the remaining nine and double the ten.
				until := start.Add(6*time.Second + tc.cost)
				x.ErrorIs(first.Finish(t.Context(), until), authoidc.ErrLoginPending)
				x.Equal(until, time.Now())
				x.NoError(run().Finish(t.Context(), time.Time{}))
				x.Equal([]time.Duration{
					5 * time.Second, 15*time.Second + tc.cost,
					35*time.Second + 2*tc.cost, 75*time.Second + 3*tc.cost,
				}, polls)
			})
		})
	}
}

func TestDeviceBackoffKeepsTheIssuersInstructions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := require.New(t)
		start := time.Now()
		var polls []time.Duration
		run := pollingDevice(t, func(r *http.Request) (*http.Response, error) {
			polls = append(polls, time.Since(start))
			switch len(polls) {
			case 1:
				return nil, io.EOF
			case 2:
				return deviceReply(r, 400, `{"error":"authorization_pending"}`)
			case 3:
				return deviceReply(r, 400, `{"error":"slow_down"}`)
			default:
				return deviceReply(r, 200, `{"access_token":"approved"}`)
			}
		})
		term := run()
		_, err := term.Begin(t.Context())
		x.NoError(err)
		x.NoError(term.Finish(t.Context(), time.Time{}))
		x.Equal([]time.Duration{5 * time.Second, 15 * time.Second, 25 * time.Second, 40 * time.Second}, polls)
	})
}

// An issuer away for the first 380 seconds of a code's 600, and a person who
// approves at 400.
func TestADeviceSignInOutlivesAnIssuersOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := require.New(t)
		start := time.Now()
		var polls []time.Duration
		run, _ := pollingDeviceOf(t, 5, 600, func(r *http.Request) (*http.Response, error) {
			at := time.Since(start)
			polls = append(polls, at)
			switch {
			case at < 380*time.Second:
				return nil, io.EOF
			case at < 400*time.Second:
				return deviceReply(r, 400, `{"error":"authorization_pending"}`)
			}
			return deviceReply(r, 200, `{"access_token":"approved"}`)
		})
		term := run()
		_, err := term.Begin(t.Context())
		x.NoError(err)
		x.NoError(term.Finish(t.Context(), time.Time{}))
		x.Equal(seconds(5, 15, 35, 75, 135, 195, 255, 315, 375, 435), polls)
	})
}

func TestTheDeviceBackoffHasALimitTheIssuersIntervalHasNot(t *testing.T) {
	const pending, slow = `{"error":"authorization_pending"}`, `{"error":"slow_down"}`
	for name, tc := range map[string]struct {
		interval int
		answers  []string // "" is none; the one after these approves
		polls    []time.Duration
	}{
		"answers do not shorten it":              {5, []string{"", "", "", "", "", pending, pending}, seconds(5, 15, 35, 75, 135, 195, 255, 315)},
		"slow_down goes past it":                 {5, []string{"", "", "", "", slow, "", slow}, seconds(5, 15, 35, 75, 135, 200, 265, 335)},
		"an interval the issuer began with":      {90, []string{"", "", pending}, seconds(90, 180, 270, 360)},
		"slow_down alone, from under it to over": {50, []string{slow, slow, slow, "", pending}, seconds(50, 105, 165, 230, 295, 360)},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				x := require.New(t)
				start := time.Now()
				var polls []time.Duration
				run, file := pollingDeviceOf(t, tc.interval, 600, func(r *http.Request) (*http.Response, error) {
					polls = append(polls, time.Since(start))
					if len(polls) > len(tc.answers) {
						return deviceReply(r, 200, `{"access_token":"approved"}`)
					}
					if a := tc.answers[len(polls)-1]; a != "" {
						return deviceReply(r, 400, a)
					}
					return nil, io.EOF
				})
				_, err := run().Begin(t.Context())
				x.NoError(err)
				// Every poll is by a run of its own, which has the file alone to
				// know the pace from. The first waits nothing by itself.
				time.Sleep(tc.polls[0])
				for i := range tc.answers {
					x.ErrorIs(run().Finish(t.Context(), start.Add(tc.polls[i]+time.Second)), authoidc.ErrLoginPending)
					b, err := os.ReadFile(file)
					x.NoError(err)
					var kept struct{ Interval, Backoff time.Duration }
					x.NoError(json.Unmarshal(b, &kept))
					x.LessOrEqual(kept.Backoff, time.Minute)
					x.Equal(tc.polls[i+1]-tc.polls[i], max(kept.Interval, kept.Backoff))
				}
				x.NoError(run().Finish(t.Context(), time.Time{}))
				x.Equal(tc.polls, polls)
			})
		})
	}
}

// The code is asked about once more before it expires where only the backoff
// stands in the way, and not where the issuer's interval does.
func TestADeviceCodeIsAskedAboutOnceMoreBeforeItExpires(t *testing.T) {
	const slow = `{"error":"slow_down"}`
	for name, tc := range map[string]struct {
		interval, life int
		answers        []string // as above, and none after these
		polls          []time.Duration
	}{
		"five seconds before":                     {5, 120, nil, seconds(5, 15, 35, 75, 115)},
		"once, whatever the interval would allow": {1, 60, nil, seconds(1, 3, 7, 15, 31, 55)},
		"later where the interval says so":        {20, 82, nil, seconds(20, 60, 80)},
		"not sooner than the interval":            {25, 80, nil, seconds(25, 75)},
		"not sooner than slow_down allows":        {5, 60, []string{"", slow, slow}, seconds(5, 15, 30, 50)},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				x := require.New(t)
				start := time.Now()
				var polls []time.Duration
				run, _ := pollingDeviceOf(t, tc.interval, tc.life, func(r *http.Request) (*http.Response, error) {
					polls = append(polls, time.Since(start))
					if len(polls) <= len(tc.answers) && tc.answers[len(polls)-1] != "" {
						return deviceReply(r, 400, tc.answers[len(polls)-1])
					}
					return nil, io.EOF
				})
				term := run()
				_, err := term.Begin(t.Context())
				x.NoError(err)
				x.ErrorContains(term.Finish(t.Context(), time.Time{}), "expired")
				x.Equal(time.Duration(tc.life)*time.Second, time.Since(start))
				x.Equal(tc.polls, polls)
			})
		})
	}
}

func TestAnExplicitDeviceErrorStopsPollingEvenOn503(t *testing.T) {
	for _, code := range []string{"temporarily_unavailable", "access_denied"} {
		t.Run(code, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				x := require.New(t)
				start := time.Now()
				polls := 0
				run := pollingDevice(t, func(r *http.Request) (*http.Response, error) {
					polls++
					if polls == 1 {
						return deviceReply(r, 503, `{"error":"`+code+`"}`)
					}
					return deviceReply(r, 200, `{"access_token":"approved"}`)
				})
				first := run()
				_, err := first.Begin(t.Context())
				x.NoError(err)
				err = first.Finish(t.Context(), time.Time{})
				x.Equal(1, polls)
				if code == "temporarily_unavailable" {
					x.ErrorIs(err, authoidc.ErrIssuerUnavailable)
					x.ErrorIs(err, authoidc.ErrLoginPending)
					x.NoError(run().Finish(t.Context(), time.Time{}))
					x.Equal(10*time.Second, time.Since(start))
				} else {
					x.ErrorContains(err, "turned away")
					x.ErrorContains(run().Finish(t.Context(), time.Time{}), "begin a new sign-in")
				}
			})
		})
	}
}

func TestDeviceBackoffStopsAtTheCodeExpiry(t *testing.T) {
	for name, resume := range map[string]bool{"in this run": false, "in a later run": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				x := require.New(t)
				run := pollingDevice(t, func(*http.Request) (*http.Response, error) { return nil, io.EOF })
				term := run()
				d, err := term.Begin(t.Context())
				x.NoError(err)
				if resume {
					// Polls at 5, 15, 35 and 75 leave the next one due at
					// 135, beyond the code's 120 seconds, and so at 115.
					x.ErrorIs(term.Finish(t.Context(), time.Now().Add(80*time.Second)), authoidc.ErrLoginPending)
					term = run()
				}
				x.ErrorContains(term.Finish(t.Context(), time.Time{}), "expired")
				x.True(d.Expires.Equal(time.Now()), "waited past expiry by %s", time.Since(d.Expires))
				x.ErrorContains(run().Finish(t.Context(), time.Time{}), "no device sign-in")
			})
		})
	}
}

// A command may be given less time than the HTTP client. Neither giving
// up nor cancelling resets a prior backoff, and neither doubles it again.
func TestAnAbandonedDevicePollKeepsThePreviousBackoff(t *testing.T) {
	for _, stop := range []string{"until", "deadline", "cancel"} {
		t.Run(stop, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				x := require.New(t)
				start := time.Now()
				var polls []time.Duration
				run := pollingDevice(t, func(r *http.Request) (*http.Response, error) {
					polls = append(polls, time.Since(start))
					switch len(polls) {
					case 1:
						return nil, io.EOF
					case 2:
						<-r.Context().Done()
						return nil, r.Context().Err()
					default:
						return deviceReply(r, 200, `{"access_token":"approved"}`)
					}
				})
				first := run()
				_, err := first.Begin(t.Context())
				x.NoError(err)
				const budget = 17 * time.Second
				ctx := t.Context()
				var until time.Time
				var want error
				switch stop {
				case "until":
					until, want = start.Add(budget), authoidc.ErrLoginPending
				case "deadline":
					timed, cancel := context.WithTimeout(ctx, budget)
					defer cancel()
					ctx, want = timed, context.DeadlineExceeded
				case "cancel":
					cancellable, cancel := context.WithCancel(ctx)
					defer cancel()
					timer := time.AfterFunc(budget, cancel)
					defer timer.Stop()
					ctx, want = cancellable, context.Canceled
				}
				x.ErrorIs(first.Finish(ctx, until), want)
				x.Equal(budget, time.Since(start))
				x.NoError(run().Finish(t.Context(), time.Time{}))
				x.Equal([]time.Duration{5 * time.Second, 15 * time.Second, 27 * time.Second}, polls)
			})
		})
	}
}

func TestADevicePollDoesNotWaitForHeadersBeyondExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := require.New(t)
		run := pollingDevice(t, func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		})
		first := run()
		d, err := first.Begin(t.Context())
		x.NoError(err)
		time.Sleep(time.Until(d.Expires) - authoidc.IssuerTimeout/2)
		x.ErrorContains(first.Finish(t.Context(), time.Time{}), "expired")
		x.True(d.Expires.Equal(time.Now()))
		x.ErrorContains(run().Finish(t.Context(), time.Time{}), "no device sign-in")
	})
}
