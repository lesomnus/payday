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
//
// An image is where the toolchain has no answer: `.git` is not in what it is
// built from. So a revision can be given to the linker as well, and is used
// only where the toolchain recorded none:
//
//	go build -ldflags "-X github.com/lesomnus/payday/version.revision=$(git rev-parse HEAD)"
//
// Such a revision comes with no time and no word of whether the tree was clean:
// [Build.Dirty] is false for it whatever the tree was.
package version

import (
	"errors"
	"fmt"
	"runtime/debug"
	"strings"

	"golang.org/x/mod/semver"
)

// version is what a release is called, and is set by the linker. Left unset it
// falls back to the module version the toolchain recorded, which for a build
// from source is "(devel)".
var version string

// revision is the commit where the toolchain recorded none, and is set by the
// linker. See the package comment for why the toolchain's comes first.
var revision string

// Build is what is known about the binary that is running.
type Build struct {
	// Version is what this release is called. It is [Unknown] for a build that
	// was neither given one nor made from a module.
	Version string

	// Revision is the commit the tree was at, and is empty when the build
	// happened outside a repository and was not given one -- which is what a
	// `go install` of a published module looks like.
	Revision string

	// Dirty says the tree had uncommitted changes, which makes [Build.Revision]
	// a place the build started from rather than a thing it is. It is the
	// toolchain's word alone, and false for a revision the linker was given.
	Dirty bool

	// Time is when the commit was made, in RFC 3339, and empty when the
	// toolchain recorded no commit.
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
		return Build{Version: fallback(version, ""), Revision: strings.TrimSpace(revision)}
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
	if v.Revision == "" {
		v.Revision = strings.TrimSpace(revision)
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
// schema keeps for a client another app generated"). Until v1.0.0 no break is
// held back for such a client, and each is counted here all the same.
const Schema = 1

// Store is the number of what payday stores: raised by one when payday changes
// that in a way the shape of its tables does not show -- the bytes a digest is
// made of, the name of a member in a JSON column, what a value of a column
// means -- and by nothing else. A table or a column added is in the shape, and
// the migration makes it.
//
// `valid.Migrate` writes it into the store as it migrates (payday's
// `StoreMark`), and a build refuses a store with a higher number than its own:
// a newer payday has changed what is in it. So raising it comes with the step
// that moves a store from the number before, in the same change: an entry of
// `steps` in `valid/store.go`, which a test of that package asks for.
//
// It is not [Schema], which is payday's protobuf as another app's client reads
// it. Neither moves with the other.
const Store = 1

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

// SameIn refuses a binary whose payday is not the one the package `pkg` was
// generated by.
//
// `generated` is the constant `pd gen` wrote into the app; see the `Payday`
// constant in an app's `server/pd`. What this closes is the one failure that
// has no symptom: an app that upgraded its payday dependency and did not
// regenerate compiles, links and serves on a domain table, a minter and a wall
// that a different payday wrote.
//
// The refusal names `pkg` with what to upgrade first. A binary can hold more
// than one app's generated servers -- an app that runs roster's in its own
// process holds roster's `server/pd` beside its own -- and "run `pd gen`" only
// helps with the app's own. So the refusal says whose package it is: the app's
// own, generated again with `pd gen`; or another module's, which is upgraded
// first to its version generated with the payday linked, or which was generated
// by a later payday than the one linked, which is then the one to move.
//
// It says nothing when either side cannot say, which is [Of]'s four cases plus
// a generated tree that predates the stamp. A guard that refused those would be
// a guard nobody could develop against, and the case it is for -- a released
// payday against a released app -- is the one where both are known.
func SameIn(generated, pkg string) error {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return nil
	}

	return sameIn(info, generated, pkg)
}

func sameIn(info *debug.BuildInfo, generated, pkg string) error {
	linked, ok := of(info, Module)
	if !ok {
		return nil
	}

	generated = strings.TrimSpace(generated)
	if generated == "" || generated == "(devel)" || generated == linked {
		return nil
	}

	head := fmt.Sprintf("%s was generated by payday %s, and this binary links payday %s", pkg, generated, linked)
	if within(pkg, info.Main.Path) {
		return fmt.Errorf("%w: %s -- generate it again with this payday: go tool pd gen", ErrStale, head)
	}

	var owner *debug.Module
	for _, d := range info.Deps {
		if within(pkg, d.Path) && (owner == nil || len(d.Path) > len(owner.Path)) {
			owner = d
		}
	}
	if owner == nil {
		return fmt.Errorf("%w: %s -- generate it again with payday %s", ErrStale, head, linked)
	}
	if owner.Replace != nil {
		return fmt.Errorf("%w: %s -- it is %s's, replaced by %s: generate it again there with payday %s", ErrStale, head, owner.Path, owner.Replace.Path, linked)
	}

	switch c := compare(generated, linked); {
	case c < 0:
		return fmt.Errorf("%w: %s -- it is %s's (%s): upgrade %s first, to a version of it generated with payday %s", ErrStale, head, owner.Path, owner.Version, owner.Path, linked)
	case c > 0:
		return fmt.Errorf("%w: %s -- it is %s's (%s), generated by a later payday than this binary links: go get %s@%s", ErrStale, head, owner.Path, owner.Version, Module, generated)
	default:
		return fmt.Errorf("%w: %s -- it is %s's (%s): upgrade %s to a version of it generated with payday %s, or payday to %s", ErrStale, head, owner.Path, owner.Version, owner.Path, linked, generated)
	}
}

// within says `pkg` is the module `mod` or a package of it.
func within(pkg, mod string) bool {
	return mod != "" && (pkg == mod || strings.HasPrefix(pkg, mod+"/"))
}

// compare orders two versions as Go does, and answers 0 for two it cannot
// order.
func compare(a, b string) int {
	if !semver.IsValid(a) || !semver.IsValid(b) {
		return 0
	}

	return semver.Compare(a, b)
}
