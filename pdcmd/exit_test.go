package pdcmd_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/lesomnus/xli"
	"github.com/lesomnus/xli/flg"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/pdcmd"
)

// names is an error that names its own code.
type names int

func (names) Error() string   { return "named" }
func (v names) ExitCode() int { return int(v) }

func TestWhatACommandExitsWith(t *testing.T) {
	// Every code gRPC has, so that one left out here is a choice.
	of := map[codes.Code]int{
		codes.Canceled:           1,
		codes.Unknown:            1,
		codes.InvalidArgument:    2,
		codes.DeadlineExceeded:   7,
		codes.NotFound:           5,
		codes.AlreadyExists:      6,
		codes.PermissionDenied:   4,
		codes.ResourceExhausted:  1,
		codes.FailedPrecondition: 6,
		codes.Aborted:            6,
		codes.OutOfRange:         1,
		codes.Unimplemented:      1,
		codes.Internal:           1,
		codes.Unavailable:        7,
		codes.DataLoss:           1,
		codes.Unauthenticated:    4,
	}
	for c := codes.OK + 1; c <= codes.Unauthenticated; c++ {
		t.Run(c.String(), func(t *testing.T) {
			x := require.New(t)
			x.Contains(of, c)
			err := status.Error(c, "no")
			x.Equal(of[c], pdcmd.ExitCode(err))
			x.Equal(of[c], pdcmd.ExitCode(fmt.Errorf("robot: %w", err)))
		})
	}

	usage := &xli.UsageError{Cmd: &xli.Command{Name: "app"}, Err: xli.ErrNeedCmd}
	for _, c := range []struct {
		name string
		err  error
		want int
	}{
		{"nothing failed", nil, 0},
		{"any other error", errors.New("no"), 1},
		{"usage", usage, 2},
		{"usage, wrapped", fmt.Errorf("app: %w", usage), 2},
		{"a check that found something", names(3), 3},
		{"a named code over a status", errors.Join(status.Error(codes.NotFound, "no"), fmt.Errorf("check: %w", names(3))), 3},
		{"a named code over usage", errors.Join(usage, names(9)), 9},
		{"a failure that names success", names(0), 1},
		{"a process that was killed", names(-1), 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			require.Equal(t, c.want, pdcmd.ExitCode(c.err))
		})
	}
}

// TestACommandLineThatIsWrongExits2, as the library that reads it answers one.
func TestACommandLineThatIsWrongExits2(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"robott"},
		{"get", "--no-such-flag"},
		{"get", "--n", "many"},
		{"get"},
		{"get", "--n", "1", "extra"},
	} {
		t.Run(fmt.Sprint(args), func(t *testing.T) {
			root := &xli.Command{
				Name: "app",
				Commands: xli.Commands{{
					Name:  "get",
					Flags: flg.Flags{&flg.Int{Name: "n", Required: true}},
				}},
				Handler: xli.RequireSubcommand(),
			}
			err := root.Run(context.Background(), args)
			require.Error(t, err)
			require.Equal(t, 2, pdcmd.ExitCode(err), "%v", err)
		})
	}
}
