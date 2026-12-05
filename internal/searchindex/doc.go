// Package searchindex holds the tests of `search`'s index -- the loop,
// `Fresh`, and making an index again -- that need pdtest's engine, and
// nothing else.
//
// They are here, and not beside `search`, because `go mod tidy` loads the
// tests of every package a module reaches: `relation` imports `search`
// through `resource`, the SpiceDB adapter is a module of its own that imports
// `relation`, and a test in `search` importing `pdtest` would put `pdtest`'s
// database drivers and configuration in that adapter's `go.sum`. Nothing
// outside this repository reaches a package under `internal/`.
package searchindex
