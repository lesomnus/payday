package audit_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/audit"
	"github.com/lesomnus/payday/pdid"
)

// TestAReasonIsKeptWholeOrRefused: what [audit.Because] takes is what a line
// of the trail says, trimmed and nothing else -- a sentence that cannot be
// kept whole is refused where it enters, rather than cut or dropped by the
// recorder, which trusts what it finds.
func TestAReasonIsKeptWholeOrRefused(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()

	x.Empty(audit.Reason(ctx), "a context nobody said anything in")

	said, err := audit.Because(ctx, "  10월 급여 정산\n")
	x.NoError(err)
	x.Equal("10월 급여 정산", audit.Reason(said), "trimmed, and the words as they were")

	again, err := audit.Because(said, "a correction the tenant asked for")
	x.NoError(err)
	x.Equal("a correction the tenant asked for", audit.Reason(again), "what a layer says replaces what the caller said")

	none, err := audit.Because(said, " \t ")
	x.NoError(err)
	x.Empty(audit.Reason(none), "and nothing takes it out")

	at := strings.Repeat("a", audit.MaxReason)
	v, err := audit.Because(ctx, at)
	x.NoError(err)
	x.Equal(at, audit.Reason(v), "kept at the limit")

	for _, bad := range []string{"\xff\xfe", at + "a", strings.Repeat("가", audit.MaxReason/3+1)} {
		v, err := audit.Because(said, bad)
		x.Equal(codes.InvalidArgument, status.Code(err), "%q", bad)
		x.Equal("10월 급여 정산", audit.Reason(v), "a refusal leaves the context as it was")
	}

	_, err = audit.Because(ctx, at+"a")
	x.ErrorContains(err, "1024", "the refusal says the limit")
}

// TestALineSaysWhyTheContextSays: [audit.Of] reads it, so every line made from
// one context says the same -- and a line that said nothing carries no value
// for its nullable column, rather than an empty one.
func TestALineSaysWhyTheContextSays(t *testing.T) {
	x := require.New(t)
	key := pdid.New(pdid.Domain(7))

	v, err := audit.Of(t.Context(), "/app.RobotService/Patch", key, nil)
	x.NoError(err)
	x.Empty(v.Reason)
	x.Nil(v.ReasonValue(), "NULL, not an empty string")

	ctx, err := audit.Because(t.Context(), "the arm was moved by hand")
	x.NoError(err)
	for range 2 {
		v, err := audit.Of(ctx, "/app.RobotService/Patch", key, nil)
		x.NoError(err)
		x.Equal("the arm was moved by hand", v.Reason)
		x.Equal("the arm was moved by hand", *v.ReasonValue())
	}
}
