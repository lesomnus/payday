package pdcmd_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"syscall"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectproto"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/auth/authoidc"
	"github.com/lesomnus/payday/pdcmd"
	"github.com/lesomnus/payday/pderr"
)

func refusal(t *testing.T, code connect.Code, domain string, reason pderr.Reason) error {
	t.Helper()
	detail, err := connectproto.NewErrorDetail(&errdetails.ErrorInfo{Reason: string(reason), Domain: domain})
	require.NoError(t, err)
	return fmt.Errorf("tail: %w", connect.NewError(code, "ended").WithDetail(detail))
}

func TestReopeningNeverRetriesARefusalOrCancellationByAccident(t *testing.T) {
	for _, err := range []error{
		context.Canceled,
		fmt.Errorf("tail: %w", context.Canceled),
		connect.NewError(connect.CodeCanceled, "stopped").WithCause(context.Canceled),
		connect.NewError(connect.CodePermissionDenied, "not allowed"),
		connect.NewError(connect.CodeUnauthenticated, "credential expired"),
		refusal(t, connect.CodeUnauthenticated, "app", pderr.CredentialExpired),
		refusal(t, connect.CodePermissionDenied, pderr.Domain, pderr.CredentialChanged),
		refusal(t, connect.CodeUnauthenticated, pderr.Domain, "ANOTHER_REASON"),
		connect.NewError(connect.CodeUnauthenticated, "bad detail").WithDetail(&connect.ErrorDetail{
			Type: "google.rpc.ErrorInfo", Value: []byte{0xff},
		}),
	} {
		var policy pdcmd.Reopening
		_, again := policy.After(pdcmd.Opening{Err: err, Received: 1, Lasted: time.Hour})
		require.False(t, again, "%v", err)
	}
}

// What ended is told from who read it: an error that is neither transport's is the
// command's own, whether or not anything had arrived.
func TestReopeningReadsOnlyAnEndedStreamAsAGap(t *testing.T) {
	const quarter = 250 * time.Millisecond
	plain := errors.New("the connection went")
	for _, tc := range []struct {
		what  string
		o     pdcmd.Opening
		again bool
	}{
		{"an error of the command's", pdcmd.Opening{Err: plain}, false},
		{"a full disk", pdcmd.Opening{Err: fmt.Errorf("write: %w", syscall.ENOSPC)}, false},
		{"no sign-in, as it is", pdcmd.Opening{Err: authoidc.ErrNotSignedIn}, false},
		{"an issuer that is away, as it is", pdcmd.Opening{Err: authoidc.ErrIssuerUnavailable}, false},
		{"an issuer that is away, as a status", pdcmd.Opening{Err: authoidc.CredentialsError(authoidc.ErrIssuerUnavailable)}, true},
		{"no error", pdcmd.Opening{}, true},
		{"EOF", pdcmd.Opening{Err: io.EOF}, true},
		{"a wrapped EOF", pdcmd.Opening{Err: fmt.Errorf("decode: %w", io.EOF)}, true},
		{"EOF as Connect says it", pdcmd.Opening{Err: connect.NewError(connect.CodeUnknown, "EOF").WithCause(io.EOF)}, true},
		{"a deadline", pdcmd.Opening{Err: context.DeadlineExceeded}, true},
		{"a status", pdcmd.Opening{Err: status.Error(codes.Unavailable, "gone")}, true},
		{"a Connect error", pdcmd.Opening{Err: connect.NewError(connect.CodeUnavailable, "gone")}, true},
		{"cut by a peer", pdcmd.Opening{Err: status.Error(codes.Canceled, "RST_STREAM")}, true},
		{"reset under Connect", pdcmd.Opening{Err: connect.NewError(connect.CodeCanceled, "reset").WithCause(syscall.ECONNRESET)}, true},
		{"another transport's, with its code", pdcmd.Opening{Err: plain, Code: codes.Unavailable}, true},
		{"another transport's, with its reason", pdcmd.Opening{Err: plain, Reason: pderr.FellBehind}, true},
		{"another transport's refusal", pdcmd.Opening{Err: io.EOF, Code: codes.PermissionDenied}, false},
	} {
		t.Run(tc.what, func(t *testing.T) {
			for _, n := range []int{0, 1} {
				o := tc.o
				o.Received = n
				var policy pdcmd.Reopening
				wait, again := policy.After(o)
				require.Equal(t, tc.again, again, "received %d", n)
				if again {
					require.Equal(t, quarter, wait)
				}
			}
		})
	}
}

// The wait is when and not whether, and both transports carry it.
func TestReopeningWaitsAsLongAsTheServerSaid(t *testing.T) {
	const quarter = 250 * time.Millisecond
	asStatus := func(err error) error { return fmt.Errorf("tail: %w", err) }
	asConnect := func(err error) error {
		s := status.Convert(err)
		e := connect.NewError(connect.Code(s.Code()), s.Message())
		for _, d := range s.Proto().GetDetails() {
			v, err := connectproto.NewErrorDetail(d)
			require.NoError(t, err)
			e = e.WithDetail(v)
		}
		return fmt.Errorf("tail: %w", e)
	}
	for name, as := range map[string]func(error) error{"gRPC": asStatus, "Connect": asConnect} {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)
			limited := pderr.Refusef(pderr.RateLimited, "too many calls")
			first := func(err error, received int) (time.Duration, bool) {
				var policy pdcmd.Reopening
				return policy.After(pdcmd.Opening{Err: as(err), Received: received})
			}
			again := func(want time.Duration, err error, received int) {
				t.Helper()
				wait, ok := first(err, received)
				x.True(ok)
				x.Equal(want, wait)
			}
			ends := func(err error) {
				t.Helper()
				_, ok := first(err, 0)
				x.False(ok)
			}

			again(30*time.Second, pderr.After(30*time.Second, limited), 0)
			again(quarter, pderr.After(100*time.Millisecond, limited), 0)
			again(quarter, limited, 0)
			again(30*time.Second, pderr.After(30*time.Second, pderr.Refusef(pderr.CredentialChanged, "changed")), 1)

			// The policy's own goes on doubling under it.
			var policy pdcmd.Reopening
			for _, tc := range []struct {
				err  error
				want time.Duration
			}{
				{limited, quarter},
				{pderr.After(30*time.Second, limited), 30 * time.Second},
				{pderr.After(100*time.Millisecond, limited), 4 * quarter},
			} {
				wait, ok := policy.After(pdcmd.Opening{Err: as(tc.err)})
				x.True(ok)
				x.Equal(tc.want, wait)
			}

			ends(pderr.After(time.Second, status.Error(codes.PermissionDenied, "no")))
			ends(pderr.Refusef(pderr.TooLarge, "too large"))
			ends(pderr.After(time.Second, pderr.Refusef(pderr.TooLarge, "too large")))

			// A reason of a newer server is none, and its code is still read.
			newer := func(c codes.Code) error {
				s, err := status.New(c, "newer").WithDetails(&errdetails.ErrorInfo{Reason: "ANOTHER_REASON", Domain: pderr.Domain})
				x.NoError(err)
				return s.Err()
			}
			again(quarter, newer(codes.Unavailable), 0)
			again(time.Second, pderr.After(time.Second, newer(codes.Unavailable)), 0)
			ends(newer(codes.PermissionDenied))
		})
	}

	var policy pdcmd.Reopening
	_, ok := policy.After(pdcmd.Opening{Code: codes.Unavailable, Reason: "ANOTHER_REASON"})
	require.True(t, ok)
}

func TestReopeningUsesTheSamePolicyAcrossTransports(t *testing.T) {
	for _, tc := range []struct {
		name    string
		attempt func(pderr.Reason) pdcmd.Opening
	}{
		{"gRPC", func(r pderr.Reason) pdcmd.Opening {
			return pdcmd.Opening{Err: fmt.Errorf("tail: %w", pderr.Refusef(r, "ended"))}
		}},
		{"Connect", func(r pderr.Reason) pdcmd.Opening {
			return pdcmd.Opening{Err: refusal(t, connect.Code(r.Code()), pderr.Domain, r)}
		}},
		{"by code and reason", func(r pderr.Reason) pdcmd.Opening {
			return pdcmd.Opening{Code: r.Code(), Reason: r}
		}},
		{"by reason", func(r pderr.Reason) pdcmd.Opening {
			return pdcmd.Opening{Reason: r}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const quarter = 250 * time.Millisecond
			var policy pdcmd.Reopening
			after := func(o pdcmd.Opening, want time.Duration) {
				t.Helper()
				wait, again := policy.After(o)
				require.Equal(t, want > 0, again)
				require.Equal(t, want, wait)
			}
			expired := tc.attempt(pderr.CredentialExpired)
			expired.Lasted = 5*time.Second - time.Nanosecond
			after(expired, quarter)
			after(expired, 0)
			// A second stream's first attempt gets its own retry.
			var another pdcmd.Reopening
			wait, ok := another.After(expired)
			require.True(t, ok)
			require.Equal(t, quarter, wait)

			expired.Lasted = 5 * time.Second
			after(expired, quarter)
			after(expired, quarter)
			changed := tc.attempt(pderr.CredentialChanged)
			for _, delay := range []time.Duration{quarter, 2 * quarter, 4 * quarter, 8 * quarter, 16 * quarter, 32 * quarter, 32 * quarter} {
				after(changed, delay)
			}
			changed.Received = 1
			after(changed, quarter)
			after(tc.attempt(pderr.CredentialExpired), quarter)
			after(tc.attempt(pderr.CredentialExpired), 0)
			after(tc.attempt(pderr.UnknownToken), 0)
			after(tc.attempt(pderr.TenantNotGranted), 0)
			after(pdcmd.Opening{Code: codes.Unauthenticated}, 0)
			after(pdcmd.Opening{Reason: "ANOTHER_REASON"}, 0)
			after(pdcmd.Opening{Code: codes.PermissionDenied, Reason: pderr.CredentialExpired}, 0)
		})
	}
}
