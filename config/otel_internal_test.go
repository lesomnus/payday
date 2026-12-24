package config

import (
	"testing"

	"github.com/lesomnus/mkot"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/version"
)

// TestServiceVersion: what the app says, then what the build says, then
// nothing.
//
// The build is handed in, since a test binary is one that says nothing.
func TestServiceVersion(t *testing.T) {
	x := require.New(t)

	stamped, bare := version.Build{Version: "v1.2.3"}, version.Build{Version: version.Unknown}
	x.Equal("v9", Service{Version: "v9"}.version(stamped))
	x.Equal("v1.2.3", Service{}.version(stamped))
	x.Empty(Service{}.version(bare))
}

// TestBuildSendsTheServiceVersion is that Build asks it, about this binary.
func TestBuildSendsTheServiceVersion(t *testing.T) {
	sent := func(svc Service) string {
		var c OtelConfig
		_, _, err := c.Build(t.Context(), svc)
		require.NoError(t, err)

		for _, a := range c.Processors["resource/acme"].(*mkot.Resource).Attributes {
			if a.Key == "service.version" {
				return a.Value.AsString()
			}
		}

		return ""
	}

	require.Equal(t, "v9", sent(Service{Name: "acme", Version: "v9"}))

	// Under `-ldflags "-X .../version.version=v1.2.3"` this is v1.2.3.
	want := version.Get().Version
	if want == version.Unknown {
		want = ""
	}
	require.Equal(t, want, sent(Service{Name: "acme"}))
}
