package runtime

import "testing"

func TestBundledQEMUDir(t *testing.T) {
	for _, tc := range []struct {
		dir  string
		want bool
	}{
		{"abc1234/compat/wire2", true},
		{`ABC1234-p2\COMPAT\WIRE2`, true},
		{"abc1234/compat/other", false},
		{"abc1234/extra/wire2", false},
		{"other/compat/wire2", false},
		{"abc1234-p0/compat/wire2", false},
		{"abc1234/compat/wire2/nested", false},
		{"../abc1234/compat/wire2", false},
	} {
		if got := isBundledQEMUDir(tc.dir); got != tc.want {
			t.Errorf("isBundledQEMUDir(%q) = %v, want %v", tc.dir, got, tc.want)
		}
	}
}
