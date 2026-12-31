package resource

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pderr"
	"github.com/lesomnus/payday/pdid"
)

const (
	getRobot = "/app.RobotService/Get"
	getThing = "/shared.ThingService/Get"
)

// delegated is `ctx` framed as an agent acting by a delegation for a person,
// which covers what `covers` says; nil is a verifier that said nothing.
func delegated(ctx context.Context, covers func(string) bool) context.Context {
	f := frame.New(pdid.New(1), pdid.New(1), frame.Whole())
	f.Caller = &frame.Principal{Actor: pdid.New(1), Tenant: pdid.New(1)}
	f.Delegated = true
	f.Covers = covers
	return frame.Into(ctx, f)
}

func only(methods ...string) func(string) bool {
	return func(m string) bool {
		for _, v := range methods {
			if v == m {
				return true
			}
		}
		return false
	}
}

// TestAGuardReadsForNobodyOnlyWhatThePublicSetNames: a read for a caller with
// no frame is made only by a method the guard's public set names, and a
// guard told none makes none -- Unauthenticated, where an interceptor told
// nothing would answer a call to that method.
func TestAGuardReadsForNobodyOnlyWhatThePublicSetNames(t *testing.T) {
	ctx := t.Context()

	_, err := Guard{}.Allow(ctx, getThing)
	require.Equal(t, codes.Unauthenticated, status.Code(err), "a guard told nothing")

	g := Guard{Public: only(getThing)}
	got, err := g.Allow(ctx, getThing)
	require.NoError(t, err)
	_, framed := frame.From(got)
	require.False(t, framed, "read as nobody, as a public call is served")

	_, err = g.Allow(ctx, getRobot)
	require.Equal(t, codes.Unauthenticated, status.Code(err), "a method the set does not name")

	// And the rest after it: a public method the deployment closed is closed.
	g.Closed = only(getThing)
	_, err = g.Allow(ctx, getThing)
	require.Equal(t, codes.Unimplemented, status.Code(err))
}

// TestAGuardRefusesANilFrame: a context made to hold a nil frame is refused,
// whatever the public set names, and never read through -- what follows the
// guard's first question reads the frame the context holds.
func TestAGuardRefusesANilFrame(t *testing.T) {
	ctx := frame.Into(t.Context(), nil)

	for _, g := range []Guard{{}, {Public: only(getThing)}} {
		_, err := g.Allow(ctx, getThing)
		require.Equal(t, codes.Unauthenticated, status.Code(err))
		require.Equal(t, codes.Unauthenticated, status.Code(g.opens(ctx)))
	}
}

// TestAGuardHoldsADelegationToWhatItCovers: a delegated caller is read for
// only by a method its delegation covers, PermissionDenied otherwise -- and a
// verifier that said nothing covers nothing. A frame that is not delegated is
// not asked, whatever it carries.
func TestAGuardHoldsADelegationToWhatItCovers(t *testing.T) {
	ctx := t.Context()
	g := Guard{}

	_, err := g.Allow(delegated(ctx, nil), getRobot)
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	require.Contains(t, status.Convert(err).Message(), "delegation")

	_, err = g.Allow(delegated(ctx, only(getThing)), getRobot)
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	require.Contains(t, status.Convert(err).Message(), "delegation")

	got, err := g.Allow(delegated(ctx, only(getRobot)), getRobot)
	require.NoError(t, err)
	f, ok := frame.From(got)
	require.True(t, ok)
	require.True(t, f.Delegated)

	// Asked first, where authentication stands: a delegation that does not
	// cover the method is what refuses it, before the credential's grant.
	f = frame.New(pdid.New(1), pdid.New(1), frame.Whole().To(getThing))
	f.Caller = &frame.Principal{Actor: pdid.New(1), Tenant: pdid.New(1)}
	f.Delegated = true
	_, err = g.Allow(frame.Into(ctx, f), getRobot)
	require.Contains(t, status.Convert(err).Message(), "delegation")
	require.Empty(t, pderr.ReasonOf(err))
	f.Covers = only(getRobot)
	_, err = g.Allow(frame.Into(ctx, f), getRobot)
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	require.Equal(t, pderr.MethodNotGranted, pderr.ReasonOf(err), "the grant, once the delegation covers it")

	// Represented and not delegated: both parties are the gate's to ask, and
	// what a frame carries of a delegation is not asked of it.
	f = frame.New(pdid.New(1), pdid.New(1), frame.Whole())
	f.Caller = &frame.Principal{Actor: pdid.New(1), Tenant: pdid.New(1)}
	_, err = g.Allow(frame.Into(ctx, f), getRobot)
	require.NoError(t, err)
}

// TestAWatchThatCouldBeSentNothingIsRefusedAsItOpens: a stream whose caller
// the guard would refuse every type is refused before it is subscribed, with
// the code each row would have been refused with; one some type may be read
// for opens.
func TestAWatchThatCouldBeSentNothingIsRefusedAsItOpens(t *testing.T) {
	s, _, _ := testServer(t)

	// Told no guard: the zero one, which reads nothing for nobody.
	err := refusedAs(t, s, "", t.Context())
	require.Equal(t, codes.Unauthenticated, status.Code(err))
	err = refusedAs(t, s, "", delegated(t.Context(), nil))
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	require.Contains(t, status.Convert(err).Message(), "says of none that it covers it")

	start(t, s, "", newStreamAs(t, delegated(t.Context(), only(getRobot))))
	start(t, s, "", newStream(t))

	// Told a guard with a public set, nobody's stream opens: which types it
	// is sent is the projector's to ask of the same guard, row by row.
	s, _, _ = testServer(t)
	require.NoError(t, WithGuard(Guard{Public: only(getThing)})(s))
	start(t, s, "", newStreamAs(t, t.Context()))
	err = refusedAs(t, s, "", delegated(t.Context(), nil))
	require.Equal(t, codes.PermissionDenied, status.Code(err), "a public set says nothing of a delegation")
}
