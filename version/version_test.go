package version

import (
	"runtime/debug"
	"testing"

	"github.com/stretchr/testify/require"
)

// info is a build the toolchain might have recorded.
func info(main string, settings ...debug.BuildSetting) *debug.BuildInfo {
	return &debug.BuildInfo{
		Main:     debug.Module{Version: main},
		Settings: settings,
	}
}

func set(k, v string) debug.BuildSetting { return debug.BuildSetting{Key: k, Value: v} }

func TestRead(t *testing.T) {
	t.Run("takes what the toolchain stamped", func(t *testing.T) {
		x := require.New(t)

		v := read(info("v1.2.3",
			set("vcs.revision", "0123456789abcdef0123456789abcdef01234567"),
			set("vcs.modified", "false"),
			set("vcs.time", "2026-08-07T12:00:00Z"),
		))

		x.Equal("v1.2.3", v.Version)
		x.Equal("0123456789abcdef0123456789abcdef01234567", v.Revision)
		x.False(v.Dirty)
		x.Equal("2026-08-07T12:00:00Z", v.Time)
	})

	t.Run("says when the tree was not clean", func(t *testing.T) {
		x := require.New(t)

		v := read(info("v1.2.3", set("vcs.revision", "abc"), set("vcs.modified", "true")))
		x.True(v.Dirty)

		// A dirty build is the one whose revision means the least, which is
		// why saying so is most of what this is for.
		x.Equal("abc+", v.Short())
	})

	t.Run("a build outside a repository says nothing rather than something wrong", func(t *testing.T) {
		x := require.New(t)

		// What `go install github.com/...@v1.2.3` looks like: a version and no
		// commit, because there was no tree.
		v := read(info("v1.2.3"))
		x.Equal("v1.2.3", v.Version)
		x.Empty(v.Revision)
		x.Empty(v.Short())
		x.Equal("v1.2.3", v.String())
	})
}

func TestVersionFallsBack(t *testing.T) {
	t.Cleanup(func() { version = "" })

	t.Run("the linker's word wins", func(t *testing.T) {
		x := require.New(t)

		version = "v9.9.9"
		x.Equal("v9.9.9", read(info("v1.2.3")).Version)
	})

	t.Run("then the toolchain's", func(t *testing.T) {
		x := require.New(t)

		version = ""
		x.Equal("v1.2.3", read(info("v1.2.3")).Version)
	})

	t.Run("and a build from source is not a release nobody heard of", func(t *testing.T) {
		x := require.New(t)

		// "(devel)" is what the toolchain records for a tree, and passing it
		// through would put it in a log line looking like a version.
		version = ""
		x.Equal(Unknown, read(info("(devel)")).Version)
		x.Equal(Unknown, read(info("")).Version)
	})
}

func TestRevisionFallsBack(t *testing.T) {
	t.Cleanup(func() { revision = "" })
	revision = "fedcba9876543210fedcba9876543210fedcba98"

	t.Run("the toolchain's word wins", func(t *testing.T) {
		x := require.New(t)

		v := read(info("v1", set("vcs.revision", "abc"), set("vcs.modified", "true")))
		x.Equal("abc", v.Revision)
		x.True(v.Dirty)
	})

	t.Run("then the linker's, which says nothing of the tree", func(t *testing.T) {
		x := require.New(t)

		v := read(info("v1"))
		x.Equal(revision, v.Revision)
		x.False(v.Dirty)
		x.Empty(v.Time)
		x.Equal("v1 (fedcba987654)", v.String())
	})
}

func TestShort(t *testing.T) {
	x := require.New(t)

	// Twelve and not seven: seven is what git shows and stops being unique in
	// a repository of any size.
	long := read(info("v1", set("vcs.revision", "0123456789abcdef0123456789abcdef01234567")))
	x.Equal("0123456789ab", long.Short())

	short := read(info("v1", set("vcs.revision", "abc")))
	x.Equal("abc", short.Short())

	x.Equal("v1 (0123456789ab)", long.String())
}

// TestGetReadsThisBinary is the one thing the rest cannot check: that what is
// stamped is actually reachable.
func TestGetReadsThisBinary(t *testing.T) {
	x := require.New(t)

	v := Get()
	x.NotEmpty(v.Version, "a version is always answered, even if it is %q", Unknown)
	x.NotEmpty(v.String())
}

// dep is a build in which `Module` is a dependency at `v`.
func dep(v string, replaced bool) *debug.BuildInfo {
	d := debug.Module{Path: Module, Version: v}
	if replaced {
		d.Replace = &debug.Module{Path: "/somewhere/payday"}
	}

	return &debug.BuildInfo{
		Main: debug.Module{Path: "github.com/acme/widget", Version: "v1.2.3"},
		Deps: []*debug.Module{{Path: "example.com/other", Version: "v9.9.9"}, &d},
	}
}

// TestOf.
//
// Every false here is a build somebody is working in, and the point of the test
// is that all four of them answer the same way. A comparison that fired in any
// of them would refuse `go test` in payday's own repository.
func TestOf(t *testing.T) {
	t.Run("a released dependency", func(t *testing.T) {
		x := require.New(t)

		v, ok := of(dep("v0.3.1", false), Module)
		x.True(ok)
		x.Equal("v0.3.1", v)
	})

	t.Run("says nothing about itself", func(t *testing.T) {
		x := require.New(t)

		// payday's own binaries: `pd` links no payday dependency because it is
		// the main module.
		_, ok := of(&debug.BuildInfo{Main: debug.Module{Path: Module, Version: "v0.3.1"}}, Module)
		x.False(ok)
	})

	t.Run("says nothing when it is not a dependency", func(t *testing.T) {
		x := require.New(t)

		_, ok := of(&debug.BuildInfo{
			Main: debug.Module{Path: "github.com/acme/widget"},
			Deps: []*debug.Module{{Path: "example.com/other", Version: "v9.9.9"}},
		}, Module)
		x.False(ok)
	})

	t.Run("says nothing about a development build", func(t *testing.T) {
		x := require.New(t)

		_, ok := of(dep("(devel)", false), Module)
		x.False(ok)

		_, ok = of(dep("", false), Module)
		x.False(ok)
	})

	t.Run("says nothing about one that was replaced", func(t *testing.T) {
		x := require.New(t)

		// The recorded version is the one that was *required*, and the code
		// compiled is whatever is in that directory. Both sides then agree on a
		// number describing neither, which is worse than not knowing -- so a
		// replace is silence rather than a false pass.
		_, ok := of(dep("v0.3.1", true), Module)
		x.False(ok)
	})
}

// TestSameIn is the comparison itself, through `sameIn` with the build handed
// in -- which is why the mismatch case is expressed as a table rather than by
// building a binary.
func TestSameIn(t *testing.T) {
	for _, tc := range []struct {
		what      string
		generated string
		info      *debug.BuildInfo
		stale     bool
	}{
		{"agreeing", "v0.3.1", dep("v0.3.1", false), false},
		{"an upgrade nobody regenerated after", "v0.3.0", dep("v0.3.1", false), true},
		{"a downgrade", "v0.4.0", dep("v0.3.1", false), true},
		{"generated in a workspace", "(devel)", dep("v0.3.1", false), false},
		{"generated before the stamp existed", "", dep("v0.3.1", false), false},
		{"linked from a checkout", "v0.3.0", dep("v0.3.1", true), false},
		{"payday's own binary", "v0.3.0", &debug.BuildInfo{Main: debug.Module{Path: Module}}, false},
	} {
		t.Run(tc.what, func(t *testing.T) {
			for _, pkg := range []string{"github.com/acme/widget/server/pd", "example.com/other/server/pd"} {
				err := sameIn(tc.info, tc.generated, pkg)
				if tc.stale {
					require.ErrorIs(t, err, ErrStale, pkg)
				} else {
					require.NoError(t, err, pkg)
				}
			}
		})
	}
}

// TestSameInSaysWhatToUpgradeFirst.
//
// A binary may hold another app's generated servers beside its own, and only
// the app's own is mended by its `pd gen`. So the refusal says whose package
// is behind, both paydays, and what moves first.
func TestSameInSaysWhatToUpgradeFirst(t *testing.T) {
	const (
		older  = "v0.0.0-20261201000000-aaaaaaaaaaaa"
		linked = "v0.0.0-20261214000000-cccccccccccc"
		later  = "v0.0.0-20270101000000-bbbbbbbbbbbb"
	)
	info := func(roster *debug.Module) *debug.BuildInfo {
		i := dep(linked, false)
		i.Deps = append(i.Deps, roster)
		return i
	}
	roster := &debug.Module{Path: "github.com/lesomnus/roster", Version: "v0.1.3"}

	t.Run("the app's own", func(t *testing.T) {
		err := sameIn(info(roster), older, "github.com/acme/widget/server/pd")
		require.ErrorIs(t, err, ErrStale)
		require.ErrorContains(t, err, "github.com/acme/widget/server/pd was generated by payday "+older+", and this binary links payday "+linked)
		require.ErrorContains(t, err, "generate it again with this payday: go tool pd gen")
	})
	t.Run("another app's, generated by an earlier payday", func(t *testing.T) {
		err := sameIn(info(roster), older, "github.com/lesomnus/roster/server/pd")
		require.ErrorIs(t, err, ErrStale)
		require.ErrorContains(t, err, "github.com/lesomnus/roster/server/pd was generated by payday "+older+", and this binary links payday "+linked)
		require.ErrorContains(t, err, "it is github.com/lesomnus/roster's (v0.1.3): upgrade github.com/lesomnus/roster first, to a version of it generated with payday "+linked)
	})
	t.Run("another app's, generated by a later payday", func(t *testing.T) {
		err := sameIn(info(roster), later, "github.com/lesomnus/roster/server/pd")
		require.ErrorContains(t, err, "generated by a later payday than this binary links: go get github.com/lesomnus/payday@"+later)
	})
	t.Run("another app's, replaced", func(t *testing.T) {
		r := *roster
		r.Replace = &debug.Module{Path: "../roster"}
		err := sameIn(info(&r), older, "github.com/lesomnus/roster/server/pd")
		require.ErrorContains(t, err, "it is github.com/lesomnus/roster's, replaced by ../roster: generate it again there with payday "+linked)
	})
	t.Run("the innermost module", func(t *testing.T) {
		// A nested module owns its packages, not the module it is under.
		inner := &debug.Module{Path: "github.com/lesomnus/roster/api", Version: "v0.0.2"}
		i := info(roster)
		// Listed before the module it is under, so that the order does not
		// decide it.
		i.Deps = append([]*debug.Module{inner}, i.Deps...)
		err := sameIn(i, older, "github.com/lesomnus/roster/api/server/pd")
		require.ErrorContains(t, err, "upgrade github.com/lesomnus/roster/api first")
	})
}

// TestSameInSaysNothingHere is the real [SameIn] against the binary this test runs
// in, which is payday's own -- so it must be silent.
func TestSameInSaysNothingHere(t *testing.T) {
	require.NoError(t, SameIn("v0.0.1-something-else", Module+"/internal/apptest/server/pd"))
}
