package plugin

import "testing"

func TestRangeRequiresAtLeast(t *testing.T) {
	cases := []struct {
		expr string
		want bool
	}{
		{"", false},
		{"*", false},
		{"^1.1.0", false},
		{"^1.2.0", false},
		{"^1.3.0", true},
		{">=1.3.0", true},
		{">=1.3", true},
		{">1.3.0", true},
		{"=1.3.0", true},
		{"~1.3.0", true},
		{"1.3.x", true},
		{"1.x", false},
		{">=1.2.0 <2.0.0", false},
		{">=1.3.0 <2.0.0", true},
		{"^1.1.0 || ^1.3.0", false},
		{"^1.3.0 || ^2.0.0", true},
		{"<2.0.0", false},
		{"garbage", false},
	}
	for _, tc := range cases {
		if got := RangeRequiresAtLeast(tc.expr, "1.3.0"); got != tc.want {
			t.Errorf("RangeRequiresAtLeast(%q, 1.3.0) = %v, want %v", tc.expr, got, tc.want)
		}
	}
}
