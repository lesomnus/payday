package pdcmd

import (
	"errors"

	"github.com/lesomnus/xli"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ExitCode is what a process whose command answered err exits with, so that a
// script can tell a refusal from a server that is down:
//
//	0  err is nil
//	1  it failed, and nothing below says how
//	2  what was asked is wrong: an [xli.UsageError], or InvalidArgument
//	3  a check ran and found something
//	4  refused: PermissionDenied, Unauthenticated
//	5  NotFound
//	6  what is there is in the way: AlreadyExists, FailedPrecondition, Aborted
//	7  no answer: Unavailable, DeadlineExceeded
//
// An error in the chain with a method `ExitCode() int` names its own code, and
// that wins: it is how a command says 3, which no status means, and what an
// `*exec.ExitError` says of the process it ran. One that names 0 or less names
// none, since what failed does not exit as what did not.
//
// The codes are read off gRPC statuses, wrapped or not.
func ExitCode(err error) int {
	if err == nil {
		return 0
	}

	var named interface{ ExitCode() int }
	if errors.As(err, &named) {
		if v := named.ExitCode(); v > 0 {
			return v
		}
	}

	var usage *xli.UsageError
	if errors.As(err, &usage) {
		return 2
	}

	switch status.Code(err) {
	case codes.InvalidArgument:
		return 2
	case codes.PermissionDenied, codes.Unauthenticated:
		return 4
	case codes.NotFound:
		return 5
	case codes.AlreadyExists, codes.FailedPrecondition, codes.Aborted:
		return 6
	case codes.Unavailable, codes.DeadlineExceeded:
		return 7
	}

	return 1
}
