package authoidc_test

import (
	"context"
	"io"
	"net/http"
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
	cfg := authoidc.TerminalConfig{
		Issuer: "https://issuer.example", ClientId: "device", File: filepath.Join(t.TempDir(), "app", "login.json"),
	}
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case discoveryPath:
			return deviceReply(r, 200, `{"issuer":"https://issuer.example","device_authorization_endpoint":"https://issuer.example/device","token_endpoint":"https://issuer.example/token"}`)
		case "/device":
			return deviceReply(r, 200, `{"device_code":"device","user_code":"USER","verification_uri":"https://issuer.example/approve","interval":5,"expires_in":120}`)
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
	}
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
					// 155, beyond the code's 120 seconds.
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
