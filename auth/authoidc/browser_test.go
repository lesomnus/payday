//go:build !windows && !darwin

package authoidc_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/auth/authoidc"
)

// The opener is a script here: what a test opens is on nobody's desktop.
func TestOpenBrowserHandsTheAddressToTheSystemsOpener(t *testing.T) {
	x := require.New(t)
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	const at = "https://sso.example.com/device?user_code=BCDF-GHJK&x=1"
	x.Error(authoidc.OpenBrowser(at), "there is no opener")

	out := filepath.Join(dir, "opened")
	t.Setenv("OPENED", out)
	x.NoError(os.WriteFile(filepath.Join(dir, "xdg-open"), []byte("#!/bin/sh\nprintf '%s' \"$1\" > \"$OPENED\"\n"), 0o755))
	x.NoError(authoidc.OpenBrowser(at))
	x.Eventually(func() bool {
		b, err := os.ReadFile(out)
		return err == nil && string(b) == at
	}, 10*time.Second, 10*time.Millisecond)
}
