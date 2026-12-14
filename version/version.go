// Package version says what build is running.
//
// It reads what the Go toolchain already stamps into every binary rather than
// having a build script write a `.go` file with an `init()` in it. The
// generated-file approach works, and its cost is that the source tree is only
// correct after a script has been run: a plain `go build`, a `go test`, an
// editor's own build all produce a binary that says something false, and a
// stale generated file is indistinguishable from a fresh one.
//
// What the toolchain stamps is `vcs.revision` and `vcs.modified`, which it
// takes from the repository at build time and cannot be wrong. What it cannot
// know is what a release is called, so that -- and only that -- is left to
// `-ldflags`.
//
//	go build -ldflags "-X github.com/lesomnus/payday/version.version=$(git describe --tags)"
//
// # Why the revision is not left to ldflags too
//
// It could be, and then a build that forgot the flag would report nothing
// rather than something wrong. The toolchain's answer is better than both: it
// is there without being asked and it says whether the tree was clean, which is
// the part somebody reading a version actually needs. A binary built from
// uncommitted work is the one whose revision means the least, and it is exactly
// the one a hand-written stamp gets right least often.
package version

import (
	"errors"
	"fmt"
	"runtime/debug"
	"strconv"
	"strings"
)

// version is what a release is called, and is set by the linker. Left unset it
// falls back to the module version the toolchain recorded, which for a build
// from source is "(devel)".
var version string

// Build is what is known about the binary that is running.
type Build struct {
	// Version is what this release is called. It is [Unknown] for a build that
	// was neither given one nor made from a module.
	Version string

	// Revision is the commit the tree was at, and is empty when the build
	// happened outside a repository -- which is what a `go install` of a
	// published module looks like.
	Revision string

	// Dirty says the tree had uncommitted changes, which makes [Build.Revision]
	// a place the build started from rather than a thing it is.
	Dirty bool

	// Time is when the commit was made, in RFC 3339, and empty for the same
	// reason Revision can be.
	Time string
}

// Unknown is what a version nobody said and nothing recorded reads as. It is a
// word rather than an empty string so that a log line saying it looks like an
// answer instead of a missing field.
const Unknown = "unknown"

// Get answers with what is known about this binary.
func Get() Build {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		// Only for a binary the toolchain did not build, which in practice
		// means a test harness that linked this in by hand.
		return Build{Version: fallback(version, "")}
	}

	return read(info)
}

// read is [Get] with the build info handed in, which is what makes any of this
// testable: `debug.ReadBuildInfo` answers about the binary that is running and
// there is no way to make it answer about a different one.
func read(info *debug.BuildInfo) Build {
	v := Build{Version: fallback(version, info.Main.Version)}
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			v.Revision = s.Value
		case "vcs.modified":
			v.Dirty = s.Value == "true"
		case "vcs.time":
			v.Time = s.Value
		}
	}

	return v
}

// fallback is the linker's word, then the toolchain's, then [Unknown].
//
// "(devel)" is what the toolchain records for a build from a source tree, and
// it is passed over: it says less than nothing to somebody reading a version,
// since it looks like a release nobody has heard of.
func fallback(vs ...string) string {
	for _, v := range vs {
		v = strings.TrimSpace(v)
		if v != "" && v != "(devel)" {
			return v
		}
	}

	return Unknown
}

// Short is the revision as it is written in a log line: the first twelve
// characters, and a `+` for a tree that had uncommitted changes.
//
// Twelve rather than seven. Seven is what git shows and what everybody reads,
// and it stops being unique in a repository of any size -- which is noticed the
// first time two builds a week apart cannot be told apart.
func (v Build) Short() string {
	if v.Revision == "" {
		return ""
	}

	s := v.Revision
	if len(s) > 12 {
		s = s[:12]
	}
	if v.Dirty {
		s += "+"
	}

	return s
}

// String is the whole of it in one line.
func (v Build) String() string {
	s := v.Version
	if r := v.Short(); r != "" {
		s += " (" + r + ")"
	}

	return s
}

// Module is payday's own import path, which is what generated code is stamped
// against.
const Module = "github.com/lesomnus/payday"

// Schema is the number of payday's own schema (`pdpb`), as a Go client another
// app generated relies on it: raised by one at each change
// `docs/migrating.md` enters as a break of it, and by nothing else.
//
// `pd gen` writes it into the client package it generates, and `pd doctor`, in
// an app that links that client, compares the two: a client written at a
// lower number than this was generated before a break and does not fit, and
// the app that generated it is the one to upgrade first. Between breaks every
// payday has the same number, which is what lets a client generated by an
// earlier payday run on a later one (docs/migrating.md, "What payday's own
// schema keeps for a client another app generated").
const Schema = 1

// ErrStale is generated code that came out of a payday other than the one this
// binary links.
var ErrStale = errors.New("this was generated by a different payday than the one linked in")

// Of answers with the version of `path` this binary was built with, and with
// false when nothing can be said.
//
// Four things mean nothing can be said, and every one of them is a build
// somebody is working in rather than a deployment:
//
//   - there is no build info at all;
//   - `path` is the main module, so it is this program rather than a dependency;
//   - the toolchain recorded no version, or "(devel)";
//   - a `replace` or a `go.work` points it somewhere else, in which case the
//     recorded version is the one that was *required* and the code that is
//     actually compiled is whatever is in that directory. Both sides then agree
//     on a number that describes neither, which is worse than not knowing.
//
// Answering false for all four is deliberate. A comparison that ran in those
// builds would refuse `go test` in payday's own repository and in every app
// that develops against a checkout.
func Of(path string) (string, bool) {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "", false
	}

	return of(info, path)
}

func of(info *debug.BuildInfo, path string) (string, bool) {
	if info.Main.Path == path {
		return "", false
	}

	for _, d := range info.Deps {
		if d.Path != path {
			continue
		}
		if d.Replace != nil {
			return "", false
		}

		v := strings.TrimSpace(d.Version)
		if v == "" || v == "(devel)" {
			return "", false
		}

		return v, true
	}

	return "", false
}

// Contract is the number of what the Go code `pd gen` writes for a server
// relies on in payday's runtime: the exported API of the packages it imports,
// and what that API does with what the generated code hands it.
//
// Generated code is stamped with the number it was written at, and [Fits]
// accepts it on any payday at the same number. A binary links one payday --
// the newest any of its modules asks for -- so what the number answers is
// whether code an earlier payday generated runs on a later payday's runtime.
// It is raised by one when it does not: when the runtime takes away or changes
// something earlier generated code uses, when the runtime comes to rely on
// something only later generated code does, and when a fix to the generator is
// one earlier generated code must not go on running without. A change that
// adds to the runtime, or changes the generator's output in a way earlier
// output does not need, keeps it, and says why in internal/compat/compatible.md.
//
// CI holds it (`internal/compat/cmd/contractguard`): a pull request that
// changes what the generator writes for `internal/apptest`, or takes away or
// changes anything of the runtime's exported API that generated code imports,
// raises this or adds an entry to that file, and fails otherwise.
const Contract = 1

// Fits refuses generated code that relies on another contract than the
// runtime linked in: `contract` is the [Contract] `pd gen` wrote beside
// `generated`, the payday it was written by, into the package `pkg`.
//
// It is what generated code calls -- `Check`, from `NewSink` -- in place of
// [Same], which held it to the very payday that wrote it and so held every app
// whose servers share a binary to one payday. Code generated before there was
// a contract calls [Same] still, and is held to that.
//
// Unlike [Same] it answers whether or not payday can be named: the number is
// compiled in with the runtime, whatever a `replace` or a workspace points it
// at, and code generated from a checkout carries the number that checkout had.
func Fits(generated string, contract int, pkg string) error {
	linked, ok := Of(Module)
	return fits(generated, contract, pkg, linked, ok, Contract)
}

func fits(generated string, contract int, pkg, linked string, named bool, current int) error {
	if contract == current {
		return nil
	}

	gen := "payday " + strings.TrimSpace(generated)
	if g := strings.TrimSpace(generated); g == "" || g == "(devel)" {
		gen = "a payday no version names"
	}
	run := "payday " + linked
	if !named {
		run = "a payday no version names"
	}

	if contract < current {
		return fmt.Errorf("%w: %s was generated by %s at contract %d, and this binary links %s at contract %d -- "+
			"generate it again with a payday at contract %d; if it is another app's, upgrade that app first, to a version of it generated so",
			ErrStale, pkg, gen, contract, run, current, current)
	}

	fix := "upgrade payday to one at contract " + strconv.Itoa(contract)
	if g := strings.TrimSpace(generated); g != "" && g != "(devel)" {
		fix = "upgrade payday to " + g + " or later: go get " + Module + "@" + g
	}
	return fmt.Errorf("%w: %s was generated by %s at contract %d, and this binary links %s at contract %d, before it -- %s",
		ErrStale, pkg, gen, contract, run, current, fix)
}

// Same refuses a binary whose payday is not the one `generated` came out of.
//
// Generated code calls [Fits] now, and this is what code generated before
// there was a [Contract] calls.
//
// `generated` is the constant `pd gen` wrote into the app; see the `Payday`
// constant in an app's `server/pd`. What this closes is the one failure that
// has no symptom: an app that upgraded its payday dependency and did not
// regenerate compiles, links and serves on a domain table, a minter and a wall
// that a different payday wrote.
//
// It says nothing when either side cannot say, which is [Of]'s four cases plus
// a generated tree that predates the stamp. A guard that refused those would be
// a guard nobody could develop against, and the case it is for -- a released
// payday against a released app -- is the one where both are known.
func Same(generated string) error {
	linked, ok := Of(Module)
	if !ok {
		return nil
	}

	generated = strings.TrimSpace(generated)
	if generated == "" || generated == "(devel)" || generated == linked {
		return nil
	}

	return fmt.Errorf("%w: generated by %s, linked %s -- run `pd gen`", ErrStale, generated, linked)
}
