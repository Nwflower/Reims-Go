package window

import "testing"

func TestComputeWindowedTargetRect(t *testing.T) {
	for _, tc := range []struct {
		name               string
		window, work, want WindowRect
	}{
		{"center", WindowRect{80, 90, 880, 690}, WindowRect{0, 40, 1920, 1080}, WindowRect{560, 260, 1360, 860}},
		{"clamp width", WindowRect{0, 0, 2500, 600}, WindowRect{0, 40, 1920, 1080}, WindowRect{0, 260, 1920, 860}},
		{"clamp height on negative screen", WindowRect{0, 0, 800, 1440}, WindowRect{-1920, -1080, 0, -40}, WindowRect{-1360, -1080, -560, -40}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := computeWindowedTargetRect(tc.window, tc.work); got != tc.want {
				t.Fatalf("target rectangle = %+v, want %+v", got, tc.want)
			}
		})
	}
}
