package asset

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/pdpb"
)

// TestPick: the choice `pick` makes in `ts/src/asset/image.test.ts`, case by
// case, so that a server and a page answer the same variant.
func TestPick(t *testing.T) {
	image := func(w, h uint32) *pdpb.Image { return pdpb.Image_builder{Width: w, Height: h}.Build() }

	// Out of order: the field is the writer's.
	vs := []*pdpb.Image{image(512, 512), image(128, 128), image(1024, 1024)}
	for _, tt := range []struct {
		what  string
		width uint32
		want  *pdpb.Image
	}{
		{"smaller than the smallest", 64, vs[1]},
		{"the size of one exactly", 128, vs[1]},
		{"between two", 129, vs[0]},
		{"the largest exactly", 1024, vs[2]},
		{"larger than any", 4000, vs[2]},
		{"nothing", 0, vs[1]},
	} {
		require.Same(t, tt.want, Pick(vs, tt.width, 0), tt.what)
	}

	banner := []*pdpb.Image{image(1536, 512), image(768, 256), image(384, 128)}
	require.Same(t, banner[1], Pick(banner, 600, 0))
	require.Same(t, banner[0], Pick(banner, 600, 300))
	require.Same(t, banner[0], Pick(banner, 600, 600), "none tall enough: the largest")
	require.Same(t, banner[2], Pick(banner, 0, 100))

	equal := []*pdpb.Image{image(256, 300), image(256, 200), image(256, 200)}
	require.Same(t, equal[1], Pick(equal, 256, 0))
	require.Same(t, equal[0], Pick(equal, 256, 250))
	require.Same(t, equal[0], Pick(equal, 1000, 0))

	unknown := []*pdpb.Image{image(0, 0), image(0, 0)}
	require.Same(t, vs[1], Pick([]*pdpb.Image{unknown[0], vs[1]}, 0, 0))
	require.Same(t, vs[1], Pick([]*pdpb.Image{unknown[0], vs[1]}, 4000, 0))
	require.Same(t, unknown[0], Pick(unknown, 64, 0))

	require.Nil(t, Pick(nil, 128, 0))
	require.Nil(t, Pick((*pdpb.EditableImage)(nil).GetVariants(), 128, 0))
}
