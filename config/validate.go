package config

import (
	"cmp"
	"fmt"
	"time"
)

// A value a block cannot do as it was told is refused, and not read as the
// default or as off: a deployment that wrote `-1` meant something, and one
// that wrote a `burst` with no `rate` believes it has a limit.
//
// Each block says so in a `Validate`, whose errors name the key within the
// block. Two things call it. Whatever reads the configuration does, as xli's
// `cfg` does of every block it loaded: that is before anything runs, with the
// name the app gave the block in front. And what builds something from the
// block does ([DbConfig.Open], [WatchConfig.Build], [ServerConfig.GrpcOptions]
// and so on), with the name the block has in every app, since a configuration
// an app makes in code was read by nothing.
//
// Only what is wrong wherever it is read belongs in one: every command that
// loads the configuration runs it, and a command that serves nothing is not
// the one to be told that a broker is missing.

// negative refuses a value below zero. `zero` is what zero means, which is
// what the refusal offers instead.
func negative[T int | int64 | time.Duration](key string, v T, zero string) error {
	if v >= 0 {
		return nil
	}

	return fmt.Errorf("%s: %v is less than nothing; say zero, which is %s, or more", key, v, zero)
}

// first is the first of the errors there is, so that a block says its checks
// as a list.
func first(errs ...error) error { return cmp.Or(errs...) }
