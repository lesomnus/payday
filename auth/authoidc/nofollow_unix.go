//go:build unix

package authoidc

import "syscall"

// oNoFollow opens the path itself and not what a link there points at: the
// open of a link fails.
const oNoFollow = syscall.O_NOFOLLOW
