package authsession_test

import (
	"encoding/hex"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/auth/authsession"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdid"
)

// TestADigestIsTheOneRowsAreKeptUnder: another one finds none of them.
func TestADigestIsTheOneRowsAreKeptUnder(t *testing.T) {
	require.Equal(t, "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad", hex.EncodeToString(authsession.Digest("abc")))
}

func TestAGrantIsReadBackAsItWasKept(t *testing.T) {
	x := require.New(t)
	for _, g := range []frame.Grant{
		{},
		frame.Whole(),
		frame.Whole().In(pdid.New(1), pdid.New(1)).Within(pdid.New(2)),
		frame.Whole().To("/app.ThingService/Get"),
	} {
		b, err := authsession.MarshalGrant(g)
		x.NoError(err)
		x.NotNil(b, "a NULL, in a column that may take none")
		got, err := authsession.UnmarshalGrant(b)
		x.NoError(err)
		x.Equal(g, got)
	}

	g, err := authsession.UnmarshalGrant(nil)
	x.NoError(err)
	x.Equal(frame.Grant{}, g, "a value that is not there widened a session")

	_, err = authsession.UnmarshalGrant([]byte("not a grant"))
	x.Error(err)
}
