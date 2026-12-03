//go:build windows

package appwindow

import "testing"

func TestViewerResizeHit(t *testing.T) {
	bounds := viewerRect{left: -900, top: -40, right: -500, bottom: 260}
	for _, tc := range []struct {
		name  string
		point viewerPoint
		want  uintptr
	}{
		{"top left", viewerPoint{-900, -40}, viewerHTTopLeft},
		{"top", viewerPoint{-700, -38}, viewerHTTop},
		{"top right", viewerPoint{-501, -38}, viewerHTTopRight},
		{"right", viewerPoint{-501, 100}, viewerHTRight},
		{"bottom right", viewerPoint{-501, 259}, viewerHTBottomRight},
		{"bottom", viewerPoint{-700, 259}, viewerHTBottom},
		{"bottom left", viewerPoint{-899, 259}, viewerHTBottomLeft},
		{"left", viewerPoint{-899, 100}, viewerHTLeft},
		{"guest title controls", viewerPoint{-879, -20}, viewerHTClient},
		{"outside", viewerPoint{-901, 100}, viewerHTClient},
	} {
		if got := viewerResizeHit(bounds, tc.point, 8); got != tc.want {
			t.Errorf("%s: got hit %d, want %d", tc.name, got, tc.want)
		}
	}
}
