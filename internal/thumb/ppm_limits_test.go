package thumb

import (
	"image"
	"os"
	"path/filepath"
	"testing"
)

func TestPPMHeaderAndWholeFrame(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cut.ppm")
	for _, tc := range []struct {
		header string
		pixels int
		ok     bool
	}{
		{"P6\n2#comment\n3\n255\n", 18, true},
		{"P6\n2 3\n1\n", 18, false},
		{"P6\n2 3\n256\n", 36, false},
		{"P6\n2 3\n255\n", 17, false},
	} {
		if err := os.WriteFile(path, append([]byte(tc.header), make([]byte, tc.pixels)...), 0600); err != nil {
			t.Fatal(err)
		}
		size, err := Size(path, "ppm")
		if (err == nil) != tc.ok || tc.ok && size != image.Pt(2, 3) {
			t.Fatal(tc, size, err)
		}
		r := image.Rect(0, 1, 1, 2)
		if _, _, _, err = LoadRegionFrame(path, "ppm", &r, 0); (err == nil) != tc.ok {
			t.Fatal(tc, err)
		}
	}
}
