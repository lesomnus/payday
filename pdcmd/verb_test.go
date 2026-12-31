package pdcmd

import (
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/pderr"
)

// TestAStreamThatEndedCleanlyIsStillAGap.
//
// The failure this guards is the quiet one, and it is quiet in both directions:
// a server that closed the subscription hands back [io.EOF], which reads as "no
// error", and a `RecvMsg` loop that stopped on nil would return as though the
// command had finished. A watch never finishes -- it is a gap or it is still
// running -- so the transport's own answer is the one thing that cannot be
// passed along.
//
// Written against the function rather than a server because the case is one a
// test cannot easily arrange: what ends a payday Watch in practice is a
// connection going, which arrives as a status and not as EOF.
func TestAStreamThatEndedCleanlyIsStillAGap(t *testing.T) {
	x := require.New(t)

	for _, tc := range []struct {
		what string
		err  error
	}{
		{"the server closed it", io.EOF},
		{"the loop stopped without saying why", nil},
	} {
		t.Run(tc.what, func(t *testing.T) {
			err := ended(tc.err)
			x.Error(err)

			// And it says what to do about it, because there is something to do
			// and nothing else is going to say so.
			x.Contains(err.Error(), "backlog")
			x.Contains(err.Error(), "--retry")
		})
	}

	// Anything that already said what happened says it. A status carries a code
	// somebody may be switching on, and wrapping it in a sentence about
	// backlogs would take that away to add nothing.
	s := status.Error(codes.Unavailable, "the connection went")
	err := ended(s)
	x.Equal(codes.Unavailable, status.Code(err))
	x.NotContains(err.Error(), "backlog")

	// And an EOF that arrived wrapped is the same ending as a bare one. It is
	// what a decoder in the middle does to it, and a stream that ended is a gap
	// whichever layer noticed first.
	x.Contains(ended(fmt.Errorf("decode: %w", io.EOF)).Error(), "backlog")
}

// TestRetryGoesPastACredentialThatEndedAndNotOneThatHad: the server says the same
// of a stream it cut when its credential ended and of one opened with a credential
// that had, and only the first is answered by opening it again.
func TestRetryGoesPastACredentialThatEndedAndNotOneThatHad(t *testing.T) {
	const quarter, soon = 250 * time.Millisecond, 10 * time.Millisecond
	expired := pderr.Refusef(pderr.CredentialExpired, "it has expired")
	changed := pderr.Refusef(pderr.CredentialChanged, "it changed")
	down := status.Error(codes.Unavailable, "the connection went")

	attempt := func(err error, n int, d time.Duration) Opening {
		return Opening{Err: err, Received: n, Lasted: d}
	}
	type want struct {
		wait  time.Duration
		again bool
	}
	final := want{}
	for _, tc := range []struct {
		what  string
		tries []Opening
		want  []want
	}{
		{
			"cut every hour, and never slower for it",
			[]Opening{attempt(expired, 3, time.Hour), attempt(expired, 1, time.Hour), attempt(expired, 1, time.Hour)},
			[]want{{quarter, true}, {quarter, true}, {quarter, true}},
		},
		{
			"cut every hour with nothing to say in any of them",
			[]Opening{attempt(expired, 0, time.Hour), attempt(expired, 0, time.Hour), attempt(expired, 0, time.Hour)},
			[]want{{quarter, true}, {quarter, true}, {quarter, true}},
		},
		{
			"short credentials, each of which was served",
			[]Opening{attempt(expired, 1, time.Second), attempt(expired, 1, time.Second), attempt(expired, 1, time.Second)},
			[]want{{quarter, true}, {quarter, true}, {quarter, true}},
		},
		{
			"refused at the door",
			[]Opening{attempt(expired, 0, soon), attempt(expired, 0, soon)},
			[]want{{quarter, true}, final},
		},
		{
			"refused at the end of a slow way there",
			[]Opening{attempt(expired, 0, 2*time.Second), attempt(expired, 0, 2*time.Second)},
			[]want{{quarter, true}, final},
		},
		{
			"cut, with no other credential to go on with",
			[]Opening{attempt(expired, 1, time.Hour), attempt(expired, 0, soon), attempt(expired, 0, soon)},
			[]want{{quarter, true}, {quarter, true}, final},
		},
		{
			"one that ended on its way, now and then",
			[]Opening{attempt(expired, 0, soon), attempt(expired, 1, time.Hour), attempt(expired, 0, soon), attempt(expired, 1, time.Hour)},
			[]want{{quarter, true}, {quarter, true}, {quarter, true}, {quarter, true}},
		},
		{
			"a server that goes down between two refusals does not take the first back",
			[]Opening{attempt(expired, 0, soon), attempt(down, 0, soon), attempt(expired, 0, soon)},
			[]want{{quarter, true}, {2 * quarter, true}, final},
		},
		{
			"a cut stream is not a connection going, and unwinds what one wound up",
			[]Opening{attempt(down, 0, soon), attempt(down, 0, soon), attempt(expired, 0, time.Hour), attempt(down, 0, soon)},
			[]want{{quarter, true}, {2 * quarter, true}, {quarter, true}, {quarter, true}},
		},
		{
			"changed while it was open, and changed again at the door",
			[]Opening{attempt(changed, 1, time.Hour), attempt(changed, 0, soon), attempt(changed, 0, soon), attempt(changed, 0, soon)},
			[]want{{quarter, true}, {quarter, true}, {2 * quarter, true}, {4 * quarter, true}},
		},
		{
			"refused for anything else, however long it was open",
			[]Opening{attempt(status.Error(codes.Unauthenticated, "who is asking?"), 1, time.Hour)},
			[]want{final},
		},
		{
			"a token the server does not know",
			[]Opening{attempt(pderr.Refusef(pderr.UnknownToken, "no"), 1, time.Hour)},
			[]want{final},
		},
	} {
		t.Run(tc.what, func(t *testing.T) {
			var r Reopening
			got := []want{}
			for _, o := range tc.tries {
				wait, again := r.After(o)
				got = append(got, want{wait, again})
			}
			require.Equal(t, tc.want, got)
		})
	}
}

// Without --retry the command ends, and the server's words do not say that there
// was a way on.
func TestAWatchThatEndedWithItsCredentialSaysHowToGoPastIt(t *testing.T) {
	x := require.New(t)
	expired := pderr.Refusef(pderr.CredentialExpired, "it has expired")

	err := Opening{Err: expired, Received: 1, Lasted: time.Second}.ended()
	x.ErrorContains(err, "ended with its credential")
	x.ErrorContains(err, "--retry")
	x.ErrorContains(err, "it has expired")
	x.Equal(4, ExitCode(err), "and is still what the server answered")
	x.Equal(pderr.CredentialExpired, pderr.ReasonOf(err))

	// Refused at the door, there is nothing for --retry to go past.
	x.Equal(expired, Opening{Err: expired, Lasted: time.Millisecond}.ended())
}
