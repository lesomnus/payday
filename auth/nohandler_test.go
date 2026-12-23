package auth_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/auth"
)

// TestAChainWithNoHandlerIsNotBuilt: as it is built and not at its first call,
// which is one it could only have served as nobody or as whoever it said.
func TestAChainWithNoHandlerIsNotBuilt(t *testing.T) {
	x := require.New(t)

	x.PanicsWithValue(auth.ErrNoHandler, func() { auth.InterceptorUnary("app", nil, nil, nil) })
	x.PanicsWithValue(auth.ErrNoHandler, func() { auth.InterceptorStream("app", nil, nil, nil) })
}
