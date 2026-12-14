package compat_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/lesomnus/payday/internal/compat"
	"github.com/stretchr/testify/require"
)

// SurfaceFile is where the runtime's surface is recorded.
var surfaceFile = filepath.Join("testdata", "surface.txt")

// TestTheSurfaceIsRecorded.
//
// What the generated Go of the reference app imports of payday, and the
// exported API of each of those packages, as `testdata/surface.txt` holds it.
// It is recorded so that a change to it is a change to a file, which the
// contract guard reads against the main before it (`cmd/contractguard`):
// rewrite it with
//
//	PDTEST_UPDATE=1 go test ./internal/compat
func TestTheSurfaceIsRecorded(t *testing.T) {
	pkgs, err := compat.Imported(filepath.Join(root, "internal", "apptest"))
	require.NoError(t, err)
	require.Contains(t, pkgs, compat.Module+"/version", "the generated Check is in what is read")

	got, err := compat.Surface(root, pkgs)
	require.NoError(t, err)

	if os.Getenv("PDTEST_UPDATE") != "" {
		require.NoError(t, os.WriteFile(surfaceFile, []byte(got), 0o644))
		return
	}

	want, err := os.ReadFile(surfaceFile)
	require.NoError(t, err)
	require.Equal(t, string(want), got,
		"the runtime's surface is not what testdata/surface.txt records: rewrite it with `PDTEST_UPDATE=1 go test ./internal/compat`, "+
			"and see internal/compat/compatible.md for what the change asks")
}
