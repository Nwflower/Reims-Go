package host

import "testing"

func TestComputeAspectSnappedRect(t *testing.T) {
	rect := func(x, y, w, h int32) WindowRect {
		return WindowRect{Left: x, Top: y, Right: x + w, Bottom: y + h}
	}
	client := rect(0, 0, 640, 400)
	window := rect(100, 100, 656, 439)
	work := rect(0, 0, 1500, 900)
	for _, tc := range []struct {
		name        string
		afterClient WindowRect
		afterWindow WindowRect
		work        WindowRect
		want        WindowRect
	}{
		{"move", client, rect(300, 200, 656, 439), work, WindowRect{}},
		{"within tolerance", rect(0, 0, 801, 501), rect(100, 100, 817, 540), work, WindowRect{}},
		{"right edge", rect(0, 0, 800, 400), rect(100, 100, 816, 439), work, rect(100, 100, 816, 539)},
		{"left edge", rect(0, 0, 720, 400), rect(20, 100, 736, 439), work, rect(20, 100, 736, 489)},
		{"top edge", rect(0, 0, 640, 480), rect(100, 20, 656, 519), work, rect(100, 20, 784, 519)},
		{"bottom edge", rect(0, 0, 640, 450), rect(100, 100, 656, 489), work, rect(100, 100, 736, 489)},
		{"top left corner", rect(0, 0, 720, 480), rect(20, 20, 736, 519), work, rect(0, 20, 784, 519)},
		{"bottom right corner", rect(0, 0, 800, 440), rect(100, 100, 816, 479), work, rect(100, 100, 816, 539)},
		{"minimum client", rect(0, 0, 400, 400), rect(100, 100, 416, 439), work, rect(100, 100, 496, 339)},
		{"limit work height", rect(0, 0, 1100, 400), rect(100, 100, 1116, 439), rect(0, 0, 1500, 489), rect(100, 0, 736, 489)},
		{"limit work width", rect(0, 0, 1100, 400), rect(-60, -30, 1116, 439), rect(-1000, -700, 896, 650), rect(-1000, -639, 896, 589)},
		{"minimum cannot fit", rect(0, 0, 800, 400), rect(100, 100, 816, 439), rect(0, 0, 900, 300), WindowRect{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, changed := ComputeAspectSnappedRect(client, tc.afterClient, window, tc.afterWindow, tc.work, 16, 10, 480, 300)
			if got != tc.want || changed != (tc.want != (WindowRect{})) {
				t.Fatalf("snapped rect = %+v, %t, want %+v", got, changed, tc.want)
			}
		})
	}
	if _, changed := ComputeAspectSnappedRect(client, rect(0, 0, 800, 400), window, rect(100, 100, 816, 439), work, 0, 10, 480, 300); changed {
		t.Fatal("invalid ratio requested a resize")
	}
}
