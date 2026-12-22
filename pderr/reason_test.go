package pderr_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/lesomnus/payday/pderr"
)

// TestAReasonIsBesideTheCodeAndTheMessage: every reason is answered with its
// one code, and is read back off the error, wrapped or not.
func TestAReasonIsBesideTheCodeAndTheMessage(t *testing.T) {
	for _, r := range pderr.Reasons() {
		x := require.New(t)

		err := pderr.Refusef(r, "said %d times", 2)
		x.NotEqual(codes.Unknown, r.Code(), r)
		x.Equal(r.Code(), status.Code(err), r)
		x.Equal("said 2 times", status.Convert(err).Message())
		x.Equal(r, pderr.ReasonOf(err))
		x.Equal(r, pderr.ReasonOf(fmt.Errorf("asking: %w", err)))
	}
}

func TestAnErrorThatSaysNoReasonHasNone(t *testing.T) {
	x := require.New(t)

	x.Empty(pderr.ReasonOf(nil))
	x.Empty(pderr.ReasonOf(errors.New("no")))
	x.Empty(pderr.ReasonOf(status.Error(codes.FailedPrecondition, "no")))

	// The app's own, which is not payday's to read.
	s, err := status.New(codes.FailedPrecondition, "no").
		WithDetails(&errdetails.ErrorInfo{Domain: "app.example", Reason: string(pderr.RowInUse)})
	x.NoError(err)
	x.Empty(pderr.ReasonOf(s.Err()))

	_, ok := pderr.RetryAfter(s.Err())
	x.False(ok)
	x.Equal(codes.Unknown, pderr.Reason("NOT_ONE").Code())
}

// TestBecauseAddsAReasonAndChangesNothing, and adds none that is not what the
// refusal is.
func TestBecauseAddsAReasonAndChangesNothing(t *testing.T) {
	x := require.New(t)

	x.NoError(pderr.Because(pderr.RowInUse, nil))

	plain := errors.New("no")
	x.Equal(plain, pderr.Because(pderr.RowInUse, plain))

	other := status.Error(codes.NotFound, "no")
	x.Equal(other, pderr.Because(pderr.RowInUse, other), "a reason of another code")

	first := pderr.Refusef(pderr.PatchTestFailed, "no")
	x.Equal(pderr.PatchTestFailed, pderr.ReasonOf(pderr.Because(pderr.RowInUse, first)), "a second reason")

	invalid := pderr.Because(pderr.CallTooCostly, pderr.Invalidf("items", "too many"))
	x.Equal(pderr.CallTooCostly, pderr.ReasonOf(invalid))
	x.Equal([]pderr.Violation{{Field: "items", Why: "too many"}}, pderr.Violations(invalid))
	x.Equal("items: too many", status.Convert(invalid).Message())
}

func TestAfterSaysHowLongToWait(t *testing.T) {
	x := require.New(t)

	x.NoError(pderr.After(time.Second, nil))

	err := pderr.After(250*time.Millisecond, pderr.Refusef(pderr.RateLimited, "wait"))
	d, ok := pderr.RetryAfter(err)
	x.True(ok)
	x.Equal(250*time.Millisecond, d)
	x.Equal(pderr.RateLimited, pderr.ReasonOf(err))
}

// TestPlacingARefusalKeepsWhatWasBesideIt: a reason is still why, wherever the
// field sat; and the sentence is about the field and not about the status that
// said it.
func TestPlacingARefusalKeepsWhatWasBesideIt(t *testing.T) {
	x := require.New(t)

	err := pderr.At("batch", pderr.Because(pderr.CallTooCostly, pderr.Invalidf("items", "too many")))
	x.Equal(pderr.CallTooCostly, pderr.ReasonOf(err))
	x.Equal("batch.items", pderr.Violations(err)[0].Field)

	err = pderr.At("after", status.Error(codes.InvalidArgument, "not a cursor"))
	x.Equal("after: not a cursor", status.Convert(err).Message())
	x.Equal([]pderr.Violation{{Field: "after", Why: "not a cursor"}}, pderr.Violations(err))
}

// TestWrittenReadsOnlyTheOrmsOwnSentences: a hook of an app's layer refuses
// under the same code, and gets no reason it did not say. That the sentences
// are the ORM's is held in the test app, where it says them
// (TestAPatchWhoseVersionMovedIsRefused, TestARowStillNamedIsInUse).
func TestWrittenReadsOnlyTheOrmsOwnSentences(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want pderr.Reason
	}{
		{nil, ""},
		{status.Error(codes.FailedPrecondition, "a test in the patch did not hold"), pderr.PatchTestFailed},
		{status.Error(codes.FailedPrecondition, "Robot is still named by another row and cannot be erased"), pderr.RowInUse},
		{status.Error(codes.FailedPrecondition, "the robot is moving"), ""},
		{status.Error(codes.FailedPrecondition, "no: a test in the patch did not hold"), ""},
		{status.Error(codes.InvalidArgument, "a test in the patch did not hold"), ""},
		{errors.New("a test in the patch did not hold"), ""},
	} {
		got := pderr.Written(tc.err)
		require.Equal(t, tc.want, pderr.ReasonOf(got), "%v", tc.err)
		if tc.want == "" {
			require.Equal(t, tc.err, got)
		}
	}
}

// TestAReasonSurvivesGrpc: what is beside a message is trailing metadata by the
// time a caller has it. The other entrances are held in `web`.
func TestAReasonSurvivesGrpc(t *testing.T) {
	x := require.New(t)

	s := grpc.NewServer()
	grpc_health_v1.RegisterHealthServer(s, limiting{})
	_, err := grpc_health_v1.NewHealthClient(served(t, s)).Check(t.Context(), &grpc_health_v1.HealthCheckRequest{})
	x.Equal(codes.ResourceExhausted, status.Code(err))
	x.Equal(pderr.RateLimited, pderr.ReasonOf(err))
	d, ok := pderr.RetryAfter(err)
	x.True(ok)
	x.Equal(time.Second, d)
}

// served is a client of `s`, over a connection in memory: `pdtest.Serve`, which
// is not used here because an adapter's module that imports this package would
// then list, in its own go.sum, every database pdtest drives.
func served(t *testing.T, s *grpc.Server) *grpc.ClientConn {
	t.Helper()

	l := bufconn.Listen(1 << 16)
	go func() { _ = s.Serve(l) }()
	t.Cleanup(s.Stop)

	conn, err := grpc.NewClient("passthrough://bufconn",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return l.DialContext(ctx) }))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	return conn
}

type limiting struct {
	grpc_health_v1.UnimplementedHealthServer
}

func (limiting) Check(context.Context, *grpc_health_v1.HealthCheckRequest) (*grpc_health_v1.HealthCheckResponse, error) {
	return nil, pderr.After(time.Second, pderr.Refusef(pderr.RateLimited, "wait"))
}

// TestTheListIsOneList: the page package's and the guide's are this one, with
// the same codes. A reason is a contract with whoever reads it, and those are
// the two places it is read from.
func TestTheListIsOneList(t *testing.T) {
	x := require.New(t)

	want := map[string]string{}
	for _, r := range pderr.Reasons() {
		want[string(r)] = r.Code().String()
	}

	read := func(path, row string) map[string]string {
		b, err := os.ReadFile(path)
		x.NoError(err)

		got := map[string]string{}
		for _, m := range regexp.MustCompile(row).FindAllStringSubmatch(string(b), -1) {
			// A reason before its code in the guide, and after it in the page's.
			reason, code := m[1], m[2]
			if want[reason] == "" && want[code] != "" {
				reason, code = code, reason
			}
			x.NotContains(got, reason, "%s says it twice", path)
			got[reason] = code
		}

		return got
	}

	x.Equal(want, read("../docs/guide/errors.md", "(?m)^\\| `([A-Z_]+)` \\| `(\\w+)` \\|"))
	x.Equal(want, read("../ts/src/pderr/index.ts", "(?m)^\t/\\*\\* `(\\w+)`: .*\\*/\n\t\\w+: '([A-Z_]+)',$"))
}
