package asset

import "github.com/lesomnus/payday/pdpb"

// Pick is the variant of a `payday.EditableImage` to serve at `width` ×
// `height` pixels: the smallest at least that large, and where none is, the
// largest (payday#499). A `height` of zero asks for a width alone. It is the
// choice `pick` in `@lesomnus/payday/asset` makes for a page, here for a
// server that answers with a picture -- a route that redirects to the
// current one -- so that the two choose alike.
//
// The order of `vs` is not trusted, being the writer's. Of two as small, or
// as large, the smaller height, or the larger, and then the first. A variant
// whose width is zero says nothing of its size and is answered only when no
// variant says one, as the first of them; none at all is nil.
func Pick(vs []*pdpb.Image, width, height uint32) *pdpb.Image {
	var fit, largest *pdpb.Image
	for _, v := range vs {
		if v.GetWidth() == 0 {
			continue
		}
		if largest == nil || v.GetWidth() > largest.GetWidth() || (v.GetWidth() == largest.GetWidth() && v.GetHeight() > largest.GetHeight()) {
			largest = v
		}
		if v.GetWidth() < width || v.GetHeight() < height {
			continue
		}
		if fit == nil || v.GetWidth() < fit.GetWidth() || (v.GetWidth() == fit.GetWidth() && v.GetHeight() < fit.GetHeight()) {
			fit = v
		}
	}

	switch {
	case fit != nil:
		return fit
	case largest != nil:
		return largest
	case len(vs) > 0:
		return vs[0]
	}

	return nil
}
