package pluginproto

import "testing"

func TestSemVerPreReleaseCompare(t *testing.T) {
	// SemVer 2.0.0 §11.4 official precedence order plus multi-digit numeric segments.
	ordered := []string{
		"1.0.0-alpha",
		"1.0.0-alpha.1",
		"1.0.0-alpha.2",
		"1.0.0-alpha.10",
		"1.0.0-alpha.beta",
		"1.0.0-beta",
		"1.0.0-beta.2",
		"1.0.0-beta.11",
		"1.0.0-rc.1",
		"1.0.0",
	}
	for i := 0; i < len(ordered); i++ {
		vi, err := ParseSemVer(ordered[i])
		if err != nil {
			t.Fatalf("ParseSemVer(%q): %v", ordered[i], err)
		}
		if vi.Compare(vi) != 0 {
			t.Fatalf("%q.Compare(self) != 0", ordered[i])
		}
		for j := i + 1; j < len(ordered); j++ {
			vj, err := ParseSemVer(ordered[j])
			if err != nil {
				t.Fatalf("ParseSemVer(%q): %v", ordered[j], err)
			}
			if got := vi.Compare(vj); got >= 0 {
				t.Fatalf("expected %s < %s, got %d", ordered[i], ordered[j], got)
			}
			if got := vj.Compare(vi); got <= 0 {
				t.Fatalf("expected %s > %s, got %d", ordered[j], ordered[i], got)
			}
		}
	}

	if !MatchesRange("1.3.0-alpha.10", ">=1.3.0-alpha.2") {
		t.Fatal("1.3.0-alpha.10 must satisfy >=1.3.0-alpha.2")
	}
	if MatchesRange("1.3.0-alpha.2", ">=1.3.0-alpha.10") {
		t.Fatal("1.3.0-alpha.2 must not satisfy >=1.3.0-alpha.10")
	}
}

func TestMatchesRangePartialCaretAndTilde(t *testing.T) {
	cases := []struct {
		ver  string
		expr string
		want bool
	}{
		{"1.5.0", "~1", true},
		{"2.0.0", "~1", false},
		{"0.5.0", "~0", true},
		{"1.2.5", "~1.2", true},
		{"1.3.0", "~1.2", false},
		{"0.5.0", "^0", true},
		{"1.0.0", "^0", false},
		{"0.0.5", "^0.0", true},
		{"0.1.0", "^0.0", false},
		{"0.2.5", "^0.2", true},
		{"0.3.0", "^0.2", false},
		{"0.0.3", "^0.0.3", true},
		{"0.0.4", "^0.0.3", false},
	}
	for _, tc := range cases {
		if got := MatchesRange(tc.ver, tc.expr); got != tc.want {
			t.Errorf("MatchesRange(%q, %q) = %v, want %v", tc.ver, tc.expr, got, tc.want)
		}
	}
}
