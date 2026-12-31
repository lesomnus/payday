package pdcmd_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectproto"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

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
		status.Error(codes.Canceled, "stopped"),
		connect.NewError(connect.CodeCanceled, "stopped"),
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
