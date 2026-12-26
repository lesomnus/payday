package trailcmd_test

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/lesomnus/xli"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/audit"
	"github.com/lesomnus/payday/pdcmd/trailcmd"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/trail"
)

// The commands on a real store are tried in the test app
// (`internal/apptest/cli`). This is what they do with what the app hands over.

func TestWhoIsAskedOnceTheDeploymentIsOpenAndInPlaceOfTheFlag(t *testing.T) {
	x := require.New(t)

	k, err := audit.NewDigest(bytes.Repeat([]byte("k"), 32))
	x.NoError(err)

	order := []string{}
	reason := ""
	who := func(context.Context) (string, error) {
		order = append(order, "who")
		return "somebody", nil
	}
	o := trailcmd.Options{
		Open: func(context.Context) (*trailcmd.Deployment, error) {
			order = append(order, "open")
			record := func(ctx context.Context, _ string, ids []pdid.Id) (int, error) {
				reason = audit.Reason(ctx)
				return len(ids), nil
			}

			return &trailcmd.Deployment{
				Policy: trail.Policy{Digest: k},
				Rows: func(context.Context) (audit.Rows, error) {
					order = append(order, "rows")
					return audit.Rows{}, nil
				},
				Record:       record,
				RecordErased: record,
				Close: func() error {
					order = append(order, "close")
					return nil
				},
			}, nil
		},
		Who: func(ctx context.Context) (string, error) { return who(ctx) },
	}
	run := func(args ...string) error {
		order = []string{}
		c := trailcmd.New(o)
		c.Writer, c.ErrWriter = &bytes.Buffer{}, &bytes.Buffer{}
		return c.Run(t.Context(), args)
	}
	args := []string{"rows", "--accept", "--of", audit.Rows{}.Digest(), "--why", "looked"}

	x.NoError(run(args...))
	x.Equal([]string{"open", "who", "rows", "close"}, order)
	x.Equal("accepted by somebody: looked", reason)

	x.ErrorIs(run(append(args, "--by", "another")...), xli.ErrUnknownFlag)
	x.Empty(order, "a wrong flag opened the deployment")

	nobody := errors.New("nobody is signed in")
	who = func(context.Context) (string, error) { return "", nobody }
	x.ErrorIs(run(args...), nobody)
	x.Equal([]string{"open", "close"}, order, "the rows were read for nobody")

	who = func(context.Context) (string, error) { return " ", nil }
	x.ErrorContains(run(args...), "says who accepts")
}
